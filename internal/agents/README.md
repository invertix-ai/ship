# internal/agents, internal/credentials, internal/aiproxy: wiring guide

This is what shipd (internal/server, internal/core) calls and implements. All three
packages depend only on `pkg/api`, `pkg/agentapi`, `internal/agentclient` and each other.
Errors that map to HTTP implement:

```go
HTTPStatus() int
ErrorCode() string
ErrorDetails() map[string]any
```

(`*agents.Error` and `*credentials.Error`). Map any error with these methods to
`api.ErrorBody{Status, Code, Message: err.Error() minus the code prefix or e.Message, Error.Details}`.

## 1. internal/credentials

```go
sealer, err := credentials.NewAESGCMBase64(masterKeyB64) // 32-byte key; or NewAESGCM([]byte)
creds := credentials.NewService(store credentials.Store, sealer credentials.Sealer)
```

Implement `credentials.Store` in SQLite (or use `credentials.NewMemStore()` in tests). A profile
is one JSON blob (`credentials.MarshalProfile` / `UnmarshalProfile`); secrets inside are sealed.

```go
type Store interface {
	GetProfile(ctx context.Context, id string) (*Profile, error)          // ErrNotFound
	ListProfiles(ctx context.Context, ownerID string) ([]*Profile, error) // "" = all, oldest first
	PutProfile(ctx context.Context, p *Profile) error
	DeleteProfile(ctx context.Context, id string) error
	GetProxy(ctx context.Context, ownerID string) (*ProxySetting, error) // ErrNotFound when never set
	PutProxy(ctx context.Context, s *ProxySetting) error
}
```

Handlers (ownerID = user or org id that owns the profile; `ref` = profile id or name, "" or
"default" = the default profile; org access checks are the server's job):

| Endpoint | Call |
| - | - |
| GET /credential-profiles | `creds.List(ctx, ownerID) ([]api.CredentialProfile, error)` |
| POST /credential-profiles | `creds.Create(ctx, ownerID, api.CreateProfileRequest) (api.CredentialProfile, error)` |
| PUT /credential-profiles/{p} | `creds.Update(ctx, ownerID, ref, api.UpdateProfileRequest)` |
| DELETE /credential-profiles/{p} | `creds.Delete(ctx, ownerID, ref, inUse func(profileID string) bool) error` (409 is_default / in_use) |
| PUT /credential-profiles/{p}/keys/{credential} | `creds.SetKey(ctx, ownerID, ref, kind, api.ValueRequest)` (400 not_an_api_key for sign-ins) |
| DELETE .../keys/{credential} | `creds.DeleteKey(ctx, ownerID, ref, kind)` |
| GET .../accounts/{credential} | `creds.Accounts(ctx, ownerID, ref, kind) (profileID string, []api.CredentialAccount, error)` |
| POST .../accounts/{credential} | `creds.AddAccount(ctx, ownerID, ref, kind, api.ValueRequest)` (keepCurrent honored; also how sign-ins are stored: claude-subscription = setup-token, chatgpt-subscription = auth.json text, kimi-subscription = credentials JSON, bedrock = `{"accessKeyId","secretAccessKey","sessionToken","region"}` or `{"apiKey","region"}`) |
| PUT .../accounts/{credential}/{account}/active | `creds.SwitchAccount(ctx, ownerID, ref, kind, account)` (id, 1-based index, or label suffix like "…7f3a") |
| DELETE .../accounts/{credential}/{account} | `creds.ForgetAccount(ctx, ownerID, ref, kind, account)` |
| PUT .../custom-apis/{name} | `creds.SetCustomAPI(ctx, ownerID, ref, name, api.ValueRequest{Value, BaseURL})` |
| DELETE .../custom-apis/{name} | `creds.DeleteCustomAPI(ctx, ownerID, ref, name)` |
| GET/PUT /ai-proxy | `creds.Proxy(ctx, ownerID) (ProxySetting, error)`, `creds.SetProxy(ctx, ownerID, enabled)` |

Runtime lookups by profile id: `creds.ResolveID(ctx, ownerID, ref)`, `creds.Snapshot(ctx, profileID) (*Snapshot, error)`,
`creds.Connected(ctx, profileID) ([]string, error)`, `creds.Active / Failover / CustomAPI` (used by the proxy),
`creds.CheckProfileProvider(ctx, profileID, provider, proxied) error` and the pure
`credentials.CheckProvider(provider string, connected []string, proxied bool) error`, which returns
409 `provider_not_configured` with a setup hint (details: provider, credentials, getItAt, hint).
`credentials.ProviderCredentials(provider)` lists the kinds each harness can use.

## 2. internal/aiproxy

```go
proxy := aiproxy.New(resolver aiproxy.Resolver, creds /* *credentials.Service */, usage aiproxy.UsageRecorder)
mux.Handle("/ai/", proxy) // proxy.Prefix defaults to "/ai"
```

Routes: `/ai/anthropic/*`, `/ai/openai/*`, `/ai/chatgpt/*` (ChatGPT sign-in, Codex backend),
`/ai/openrouter/*`, `/ai/deepseek/*`, `/ai/moonshot/*`, `/ai/mistral/*`, `/ai/xai/*`,
`/ai/opencode/*`, `/ai/custom/<NAME>/*`. The token comes from `x-api-key` or
`Authorization: Bearer` (custom APIs: any header or query value). Errors: 401
`missing_proxy_token` / `invalid_proxy_token`, 403 `ai_access_blocked`, 409 `provider_not_configured`,
502 `upstream_error`. On 401/429 upstream with several accounts it switches the credential to the
next account (persisted) and retries (`proxy.Failover = false` to turn off).

Server implements:

```go
type Resolver interface {
	ResolveToken(ctx context.Context, token string) (aiproxy.Grant, error) // aiproxy.ErrUnknownToken if unknown
}
type Grant struct{ SandboxID, ProfileID, OwnerID string; Blocked bool }

type UsageRecorder interface {
	RecordUsage(ctx context.Context, rec aiproxy.UsageRecord) error // UPSERT adding counters per (sandbox, profile, owner, day, credential, model)
}
type UsageQuerier interface { // optional, for the read endpoints
	QueryUsage(ctx context.Context, f aiproxy.UsageFilter) ([]aiproxy.UsageRecord, error)
}
```

Token lifecycle: at each sandbox start, if the sandbox is proxied, `tok := aiproxy.NewToken()`,
store `aiproxy.HashToken(tok)` -> (sandbox, profile, owner); drop the sandbox's tokens on stop.
`aiproxy.NewMemResolver()` and `aiproxy.NewMemUsage()` are in-memory versions.

Read endpoints:

```go
since := aiproxy.SinceDays(time.Now(), days)                      // ?days=, default 30
recs, _ := usage.QueryUsage(ctx, aiproxy.UsageFilter{SandboxID: id, Since: since})
resp := aiproxy.SandboxUsage(id, blocked, proxied, since, recs)   // GET /sandboxes/{id}/ai-usage -> api.SandboxAIUsage
recs, _ = usage.QueryUsage(ctx, aiproxy.UsageFilter{OwnerID: owner, Since: since})
acct := aiproxy.AccountUsage(since, recs, func(sandboxID string) bool { return blocked })  // GET /ai-usage -> api.AIUsage
```

## 3. internal/agents

```go
svc := agents.NewService(store agents.Store, events agents.EventSink, host agents.Host, agents.Config{})
svc.Recover(ctx)   // once at startup: re-attaches running turns, re-queues queued ones
defer svc.Close()  // on shutdown: detaches without touching state (harnesses keep running)
```

Server implements (in-memory versions: `agents.NewMemStore()`, `agents.NewMemEvents()`):

```go
type Store interface {
	PutConversation(ctx context.Context, c *agents.ConversationRecord) error
	GetConversation(ctx context.Context, sandboxID, id string) (*agents.ConversationRecord, error) // agents.ErrNotFound
	ListConversations(ctx context.Context, sandboxID string) ([]*agents.ConversationRecord, error)
	PutRun(ctx context.Context, r *agents.RunRecord) error
	GetRun(ctx context.Context, sandboxID, promptID string) (*agents.RunRecord, error) // agents.ErrNotFound
	ListRuns(ctx context.Context, f agents.RunFilter) ([]*agents.RunRecord, error)       // oldest first; f.SandboxID "" = all
}
// Both records are plain JSON-serializable structs: store each as a blob keyed by
// (sandboxId, id) / (sandboxId, promptId), with an index on status for ListRuns{Active}.

type EventSink interface {
	// Assign Seq (per sandbox, increasing), ID ("evt_<seq>") and Timestamp if zero.
	AppendEvent(ctx context.Context, sandboxID string, ev api.Event) (api.Event, error)
}
type EventReader interface { // optional; svc.Events uses it
	ListEvents(ctx context.Context, sandboxID string, f agents.EventFilter) ([]api.Event, error)
}
// agents.EventFilter{Types, ConversationID, PromptID, AfterSeq, Limit} has Match(ev) for SQL-less filtering.
// The same sink can hold lifecycle events (sandbox.ready, ...); follow=1 is the server's job.

type Host interface {
	Guest(ctx context.Context, sandboxID string) (agents.Guest, error) // agents.ClientGuest{C: agentclient} adapts the guest client
	PrepareTurn(ctx context.Context, sandboxID, provider string) (agents.TurnContext, error)
	SetRunning(sandboxID string, running bool) // sandbox state running <-> ready/idle
	KeepAlive(sandboxID string)                // push the auto-stop deadline (called every Config.KeepAliveEvery)
}
type TurnContext struct {
	Env map[string]string // usually agents.HarnessEnv(setup) (fresh tokens/keys), may be nil if /etc/ship/env has it
	Cwd string            // first repo path, "" = /home/user
}
```

`PrepareTurn` is called at prompt time (to fail fast) and before each harness start. Suggested:
resolve the sandbox's credential profile and proxy state, then
`credentials.CheckProvider(provider, connected, proxied)`.

Handlers:

| Endpoint | Call |
| - | - |
| POST /sandboxes/{id}/prompt | `svc.Prompt(ctx, id, api.PromptRequest) (api.PromptRun, error)` -> wrap in `api.PromptResponse{type: "prompt.queued"}`, 202 |
| GET /sandboxes/{id}/prompts/{promptId} | `svc.GetPrompt(ctx, id, promptID) (api.PromptRun, error)` |
| POST /sandboxes/{id}/steer | `svc.Steer(ctx, id, api.SteerRequest) (api.SteerResponse, error)` (`?conversation=` -> req.Conversation); 409 no_running_turn |
| POST /sandboxes/{id}/interrupt?conversation= | `svc.Interrupt(ctx, id, conversation string) (stopped int, error)` -> LifecycleResponse type prompt.interrupted |
| GET /sandboxes/{id}/conversations | `svc.Conversations(ctx, id) (api.ConversationList, error)` |
| GET /sandboxes/{id}/events | `svc.Events(ctx, id, agents.EventFilter) ([]api.Event, error)` |
| GET /provider-models | `svc.ProviderModels(connected []string, proxied bool) api.ProviderModels` |

Lifecycle hooks: call `svc.SandboxStopped(ctx, id)` before stopping a sandbox (marks queued and
running prompts interrupted, keeps sessions so a later prompt resumes). `svc.Running(id)` reports
whether the sandbox has a running turn.

Config files and env for the guest `agentapi.Config` (at every configure):

```go
setup := agents.CredentialSetup{
	Snapshot:     snap,                       // creds.Snapshot(ctx, profileID); nil when the env passes no AI credentials
	Proxy:        proxied,                    // owner's or paying org's switch, or env proxyAiCredentials
	ProxyBaseURL: "https://api.<domain>/ai",  // as reachable from inside the sandbox
	ProxyToken:   tok,                        // aiproxy.NewToken() for this start
}
cfg.Files = append(cfg.Files, agents.HarnessFiles(env.Harness /* *api.HarnessCustomization, may be nil */, setup)...)
for k, v := range agents.HarnessEnv(setup) { cfg.Env[k] = v }
```

`HarnessFiles` writes house rules (~/AGENTS.md, ~/CLAUDE.md, ~/.claude/CLAUDE.md and each
harness's own rules file), MCP servers for every harness with the built-in `computer` server
(`ship-agent mcp-computer`, stdio) always first, skills (the built-in `ship` skill plus the
environment's) into every harness skills dir, and credential config (Codex model provider and
auth.json, OpenCode provider base URLs, pi models.json, Vibe provider, Kimi credentials).
Paths use `~/`; owner `user`. The guest must create parent directories.

## Harness invocations (internal/agents/harness_*.go)

| Provider (aliases) | Command | Steer |
| - | - | - |
| claude (claude-code) | `claude -p --output-format stream-json --input-format stream-json --verbose --replay-user-messages --dangerously-skip-permissions [--model] [--effort] [--settings '{"fastMode":true}'] [--resume S \| --session-id NEW]`, IS_SANDBOX=1; prompt and steers are stream-json user messages on stdin | native |
| codex | `codex exec --json --dangerously-bypass-approvals-and-sandbox --skip-git-repo-check [-m] [-c model_reasoning_effort=..] [-c service_tier=..] [resume S] -`, prompt on stdin | fallback |
| pi | `pi --mode rpc [--provider P --model M] [--thinking off..xhigh] [--session FILE]`, `{"type":"prompt"}` / `{"type":"steer"}` / `{"type":"get_state"}` on stdin; extension dialogs are auto-cancelled. npm `@earendil-works/pi-coding-agent` (`@mariozechner/pi-coding-agent` is deprecated) | native |
| prime (prime-agent) | `prime-agent --mode rpc [--provider P --model M] [--thinking off..max] [--resume FILE]`, same RPC protocol as pi, PRIME_AGENT_TELEMETRY=0. Release binaries from github.com/PrimeIntellect-ai/prime-agent | native |
| opencode | `opencode run --format json --auto --thinking --standalone [--model provider/model#variant] [--session S] -- PROMPT` | fallback |
| kimi (kimi-code) | `kimi --prompt PROMPT --output-format stream-json [--session S]` (npm `@moonshot-ai/kimi-code`; `kimi-cli` on PyPI is unmaintained). Moonshot key: KIMI_MODEL_API_KEY / KIMI_MODEL_BASE_URL / KIMI_MODEL_PROVIDER_TYPE from HarnessEnv, KIMI_MODEL_NAME per turn; effort in KIMI_MODEL_THINKING_EFFORT. Session id from the `session.resume_hint` line | fallback |
| mistral | `vibe --prompt PROMPT --output streaming --auto-approve --trust [--model ALIAS --thinking L \| --resume S]` (PyPI `mistral-vibe`) | fallback |

Verified on 2026-11-27 with `--help` and runs against a local fake model server (no provider credits):
pi 0.73.1, prime-agent 0.10.5, kimi-code 2.8.1, mistral-vibe 3.1.5; claude 2.1.332, codex 0.170, opencode 2.1.2 by `--help` only.

Fallback steer: SIGINT the process, then resume the same session with "Continue what you were
doing, with this new instruction ..." in the same prompt run (mode `fallback`). A steer that arrives
after the harness reported done runs right after (mode `late`, or `native-continued` for Claude).
Interrupt: SIGINT, then TERM, then KILL (InterruptGrace apart) to the process group.
Switching harness inside a conversation starts a new native session seeded with the transcript.

The model catalog is `catalog.yaml` (embedded); edit it to change models and defaults.

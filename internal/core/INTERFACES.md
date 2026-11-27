# Interfaces shipd expects from other packages

Core (`internal/core`) owns sandboxes, events, keys, orgs, environments and the lifecycle.
Other builders plug in through the interfaces below. All are defined in
`internal/core/interfaces.go`. Without an implementation core uses the stubs
`core.NoAgents{}` and `core.NoCredentials{}`, and the HTTP routes answer
`501 not_implemented`.

Current wiring: `internal/core/wire` adapts `internal/agents.Service`,
`internal/credentials.Service` and `internal/aiproxy.Proxy` to these interfaces. It stores their
data in the shipd SQLite kv table, and `cmd/shipd` (`wireServices`) calls it at startup through
`(*core.Core).SetAgents` / `SetCredentials`. When the signatures of those packages change, only
`internal/core/wire` has to follow.

Errors: return a `*core.Error` (`core.Errf(status, code, format, ...)`) or any error with
`HTTPStatus() int` and `ErrorCode() string` (optional `ErrorDetails() map[string]any`); the
server renders it as `api.ErrorBody`. Plain errors become `500 internal_error`.

## core.AgentService (internal/agents)

Routes: `POST /sandboxes/{id}/prompt`, `GET /sandboxes/{id}/prompts/{promptId}`,
`POST /sandboxes/{id}/steer`, `POST /sandboxes/{id}/interrupt?conversation=`,
`GET /sandboxes/{id}/conversations`, `GET /provider-models`. The server resolves the sandbox
and checks scopes (`agent.prompt` for prompt/steer/interrupt, `sandbox.read` otherwise)
before calling. The sandbox may still be starting: use `AgentHost.AgentClient`, which waits
up to 60 s and returns 409 `machine_not_running` / `sandbox_starting` as appropriate.

```go
type AgentService interface {
	Prompt(ctx context.Context, p *Principal, sb *store.Sandbox, req api.PromptRequest) (*api.PromptResponse, error)
	GetPrompt(ctx context.Context, p *Principal, sb *store.Sandbox, promptID string) (*api.PromptResponse, error)
	Steer(ctx context.Context, p *Principal, sb *store.Sandbox, req api.SteerRequest) (*api.SteerResponse, error)
	Interrupt(ctx context.Context, p *Principal, sb *store.Sandbox, conversation string) (*api.LifecycleResponse, error)
	Conversations(ctx context.Context, p *Principal, sb *store.Sandbox) (*api.ConversationList, error)
	ProviderModels(ctx context.Context, p *Principal) (*api.ProviderModels, error)
	// GuestConfig returns env vars and files merged into the agentapi.Config pushed at every
	// boot (harness customization from env.Harness, AI proxy base URLs and token). env may be nil.
	GuestConfig(ctx context.Context, sb *store.Sandbox, env *store.Environment) (GuestExtras, error)
	// SandboxStopped is called when a sandbox stops or is deleted (cancel running turns).
	SandboxStopped(ctx context.Context, sandboxID string)
}

type GuestExtras struct {
	Env   map[string]string
	Files []agentapi.GuestFile
}
```

The events endpoint (`GET /sandboxes/{id}/events`, including `follow=1` NDJSON) is served by
core from its store. The AgentService publishes agent events (`prompt.queued`,
`turn.started`, `message`, `message.delta`, `reasoning`, `tool.call`, `tool.result`,
`steer.accepted`, `turn.completed`, `turn.failed`, `turn.interrupted`) with
`AgentHost.Emit`, setting `TaskID` (prompt id) and `ConversationID` so the `prompt=` and
`conversation=` filters work. `Emit` assigns `ID`/`Seq`/`Timestamp`.

## core.AgentHost (implemented by *core.Core)

What agents/credentials implementations can call back into:

```go
type AgentHost interface {
	AgentClient(ctx context.Context, sandboxID string) (*agentclient.Client, error)
	Emit(ctx context.Context, sandboxID string, ev api.Event) (api.Event, error)
	// SetPromptRunning flips ready <-> running; while running the sandbox is not auto-stopped,
	// and when the prompt ends the auto-stop deadline is pushed out by the TTL.
	SetPromptRunning(ctx context.Context, sandboxID string, running bool) error
	GetSandbox(ctx context.Context, sandboxID string) (*store.Sandbox, error)
	Store() *store.Store     // KVPut/KVGet/KVList/KVDelete for your own persisted state
	Keyring() *Keyring       // Seal/Open (AES-256-GCM, master key); Master() for your own sealer
	PublicURL() string       // API base for clients
	SandboxAPIURL() string   // API base reachable from inside sandboxes
}
```

`internal/agents.Guest` (Exec detached, Stream, Stdin, Signal) can be adapted over
`*agentclient.Client` (`ExecDetached`, `Attach`, `WriteStdin`, `Signal`).

## core.CredentialService (internal/aiproxy + internal/credentials)

`ownerID` is always the org id: `p.OrgID()`. Scopes are checked by the server
(`credentials.read` for GETs, `credentials.write` for changes) before calling.

```go
type CredentialService interface {
	ListProfiles(ctx context.Context, p *Principal) (*api.CredentialProfileList, error)
	CreateProfile(ctx context.Context, p *Principal, req api.CreateProfileRequest) (*api.CredentialProfileResponse, error)
	UpdateProfile(ctx context.Context, p *Principal, profile string, req api.UpdateProfileRequest) (*api.CredentialProfileResponse, error)
	DeleteProfile(ctx context.Context, p *Principal, profile string) error
	ListAccounts(ctx context.Context, p *Principal, profile, credential string) (*api.CredentialAccountsResponse, error)
	AddAccount(ctx context.Context, p *Principal, profile, credential string, req api.ValueRequest) (*api.CredentialAccountsResponse, error)
	DeleteAccount(ctx context.Context, p *Principal, profile, credential, account string) (*api.CredentialAccountsResponse, error)
	ActivateAccount(ctx context.Context, p *Principal, profile, credential, account string) (*api.CredentialAccountsResponse, error)
	SetKey(ctx context.Context, p *Principal, profile, credential string, req api.ValueRequest) (*api.CredentialProfileResponse, error)
	DeleteKey(ctx context.Context, p *Principal, profile, credential string) (*api.CredentialProfileResponse, error)
	SetCustomAPI(ctx context.Context, p *Principal, profile, name string, req api.ValueRequest) (*api.CredentialProfileResponse, error)
	DeleteCustomAPI(ctx context.Context, p *Principal, profile, name string) (*api.CredentialProfileResponse, error)

	GetAIProxy(ctx context.Context, p *Principal) (*api.AIProxyInfo, error)
	SetAIProxy(ctx context.Context, p *Principal, req api.AIProxyRequest) (*api.AIProxyInfo, error)
	AIUsage(ctx context.Context, p *Principal, since time.Time) (*api.AIUsage, error)
	SandboxAIUsage(ctx context.Context, p *Principal, sb *store.Sandbox, since time.Time) (*api.SandboxAIUsage, error)
	// Called after PUT /sandboxes/{id}/ai-access; core already stored sb.AIBlocked.
	SetAIBlocked(ctx context.Context, sb *store.Sandbox, blocked bool) error

	SetGitHubToken(ctx context.Context, p *Principal, token string) error // PUT /github
	// GitHubToken is used by core to clone environment repos (passGithub). "" = none.
	GitHubToken(ctx context.Context, orgID, userID string) (string, error)
	ListRepos(ctx context.Context, p *Principal, q string) (*api.RepoList, error) // GET /repos

	// ProxyHandler serves the AI proxy for sandboxes, mounted at /ai/ on the API host
	// (auth by proxy token, not by Ship API keys). nil = not mounted (501).
	ProxyHandler() http.Handler
}
```

Routes: `/credential-profiles...`, `/ai-proxy`, `/ai-usage`, `/sandboxes/{id}/ai-usage`,
`/sandboxes/{id}/ai-access`, `/github`, `GET /repos`, and `/ai/*`.
`POST /repos` (add a repo to the default environment) and `/secrets` are served by core.

## core.Notifier (internal/webhooks, done)

```go
type Notifier interface {
	Notify(ctx context.Context, orgID, event string, sb api.Sandbox, data map[string]any)
}
```
`*webhooks.Dispatcher` implements it. Core calls it for sandbox.ready, sandbox.error,
sandbox.archived, sandbox.hydrated, sandbox.degraded, sandbox.recovered. An AgentService
that wants `prompt.finished` webhooks can call the same dispatcher.

## core.EventListener (internal/telemetry, done)

```go
type EventListener func(orgID, sandboxID string, ev api.Event)
```
Registered with `(*core.Core).AddEventListener`; telemetry exports lifecycle events as OTLP logs.

## core.Node (scheduler)

```go
type Node interface {
	Name() string
	Driver() runtime.Driver
}
```
`core.LocalNode{NodeName, D}` wraps an in-process `runtime.Driver`. A remote node can
implement `Node` with a `runtime.Driver` that talks to a node agent over the network.
Disks are node-local: a sandbox with a disk is always placed on its node.

## What core expects from the guest agent and drivers

* `runtime.Driver` exactly as in `internal/runtime/driver.go`. `Capabilities().MemoryKeep`
  decides whether stop pauses the machine and keeps it warm for `defaults.keepWarm`;
  `PeriodicSnapshots` enables the every-interval auto snapshots; `RawPorts` selects driver
  DNAT for tcp/udp hosted ports (otherwise shipd listens on `rawPortRange` and bridges
  through the agent).
* Guest agent (pkg/agentapi). For command logs of a stopped sandbox, core reads
  `/var/lib/ship-agent/processes/<commandId>/stdout.log` and `stderr.log` from the latest
  snapshot with `Driver.SnapshotRead`.

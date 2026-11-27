package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/agents"
	"github.com/VishiATChoudhary/ship/internal/aiproxy"
	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/credentials"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Services holds the wired implementations.
type Services struct {
	c     *core.Core
	Creds *credentials.Service
	Proxy *aiproxy.Proxy
	Agent *agents.Service
	usage *usageStore
	log   *slog.Logger
}

// New builds credentials, the AI proxy and the agents service on core's store and
// registers them with core. Call Close on shutdown.
func New(ctx context.Context, c *core.Core, log *slog.Logger) (*Services, error) {
	if log == nil {
		log = slog.Default()
	}
	sealer, err := credentials.NewAESGCM(c.Keyring().Master())
	if err != nil {
		return nil, err
	}
	s := &Services{c: c, usage: &usageStore{st: c.Store()}, log: log}
	s.Creds = credentials.NewService(credStore{st: c.Store()}, sealer)
	s.Proxy = aiproxy.New(resolver{c: c}, s.Creds, s.usage)
	s.Proxy.Log = log
	s.Agent = agents.NewService(agentStore{st: c.Store()}, eventSink{c: c}, host{s: s}, agents.Config{Log: log})
	c.SetAgents(agentService{s: s})
	c.SetCredentials(credService{s: s})
	if err := s.Agent.Recover(ctx); err != nil {
		log.Warn("agents recover", "err", err)
	}
	return s, nil
}

func (s *Services) Close() { s.Agent.Close() }

// proxyBase is the AI proxy root as seen from inside sandboxes.
func (s *Services) proxyBase() string { return strings.TrimRight(s.c.SandboxAPIURL(), "/") + "/ai" }

// sandboxCreds resolves the profile and proxy mode for a sandbox.
func (s *Services) sandboxCreds(ctx context.Context, sb *store.Sandbox, env *store.Environment) (profileID string, proxied, pass bool, err error) {
	ref := ""
	pass = true
	if env != nil {
		if env.CredentialProfileID != nil {
			ref = *env.CredentialProfileID
		}
		pass = env.PassAgentsCredentials || env.ProxyAICredentials
		proxied = env.ProxyAICredentials
	}
	if ps, perr := s.Creds.Proxy(ctx, sb.OrgID); perr == nil && ps.Enabled {
		proxied = true
	}
	if _, err := s.Creds.EnsureDefault(ctx, sb.OrgID); err != nil {
		return "", false, false, err
	}
	profileID, err = s.Creds.ResolveID(ctx, sb.OrgID, ref)
	return profileID, proxied, pass, err
}

func (s *Services) env(ctx context.Context, sb *store.Sandbox) *store.Environment {
	if sb.EnvironmentID == nil {
		return nil
	}
	e, err := s.c.Store().GetEnvironment(ctx, *sb.EnvironmentID)
	if err != nil {
		return nil
	}
	return e
}

// sandboxToken returns (creating) the AI proxy token of a sandbox.
func (s *Services) sandboxToken(ctx context.Context, sb *store.Sandbox, profileID string) (string, error) {
	st := s.c.Store()
	if b, err := st.KVGet(ctx, nsSbToken, sb.ID); err == nil {
		if tok, err := s.c.Keyring().Open(string(b)); err == nil && len(tok) > 0 {
			g, _ := json.Marshal(grantRec{SandboxID: sb.ID, ProfileID: profileID, OwnerID: sb.OrgID})
			_ = st.KVPut(ctx, nsToken, aiproxy.HashToken(string(tok)), g)
			return string(tok), nil
		}
	}
	tok := aiproxy.NewToken()
	sealed, err := s.c.Keyring().Seal([]byte(tok))
	if err != nil {
		return "", err
	}
	if err := st.KVPut(ctx, nsSbToken, sb.ID, []byte(sealed)); err != nil {
		return "", err
	}
	g, _ := json.Marshal(grantRec{SandboxID: sb.ID, ProfileID: profileID, OwnerID: sb.OrgID})
	return tok, st.KVPut(ctx, nsToken, aiproxy.HashToken(tok), g)
}

func (s *Services) dropToken(ctx context.Context, sandboxID string) {
	st := s.c.Store()
	if b, err := st.KVGet(ctx, nsSbToken, sandboxID); err == nil {
		if tok, err := s.c.Keyring().Open(string(b)); err == nil {
			_ = st.KVDelete(ctx, nsToken, aiproxy.HashToken(string(tok)))
		}
	}
	_ = st.KVDelete(ctx, nsSbToken, sandboxID)
}

// setup builds the credential setup for a sandbox's guest config and harness turns.
func (s *Services) setup(ctx context.Context, sb *store.Sandbox, env *store.Environment) (agents.CredentialSetup, string, error) {
	profileID, proxied, pass, err := s.sandboxCreds(ctx, sb, env)
	if err != nil {
		return agents.CredentialSetup{}, "", err
	}
	cs := agents.CredentialSetup{Proxy: proxied, ProxyBaseURL: s.proxyBase()}
	if pass || proxied {
		snap, err := s.Creds.Snapshot(ctx, profileID)
		if err == nil {
			cs.Snapshot = snap
		}
	}
	if proxied {
		if cs.ProxyToken, err = s.sandboxToken(ctx, sb, profileID); err != nil {
			return cs, profileID, err
		}
	}
	return cs, profileID, nil
}

// ---------- agents.Host ----------

type host struct{ s *Services }

func (h host) Guest(ctx context.Context, sandboxID string) (agents.Guest, error) {
	cl, err := h.s.c.AgentClient(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	return agents.ClientGuest{C: cl}, nil
}

func (h host) PrepareTurn(ctx context.Context, sandboxID, provider string) (agents.TurnContext, error) {
	sb, err := h.s.c.Store().GetSandbox(ctx, sandboxID)
	if err != nil {
		return agents.TurnContext{}, core.NotFound("sandbox")
	}
	env := h.s.env(ctx, sb)
	cs, profileID, err := h.s.setup(ctx, sb, env)
	if err != nil {
		return agents.TurnContext{}, err
	}
	if err := h.s.Creds.CheckProfileProvider(ctx, profileID, provider, cs.Proxy); err != nil {
		return agents.TurnContext{}, err
	}
	tc := agents.TurnContext{Env: agents.HarnessEnv(cs)}
	if env != nil && len(env.Repositories) > 0 {
		r := env.Repositories[0]
		tc.Cwd = r.Path
		if tc.Cwd == "" {
			n := r.FullName
			if n == "" {
				n = r.RepositoryID
			}
			if i := strings.LastIndex(n, "/"); i >= 0 {
				n = n[i+1:]
			}
			tc.Cwd = "/home/user/" + strings.TrimSuffix(n, ".git")
		}
	}
	return tc, nil
}

func (h host) SetRunning(sandboxID string, running bool) {
	if err := h.s.c.SetPromptRunning(context.Background(), sandboxID, running); err != nil {
		h.s.log.Warn("set prompt running", "sandbox", sandboxID, "err", err)
	}
}

func (h host) KeepAlive(sandboxID string) { h.s.c.KeepAlive(context.Background(), sandboxID) }

// ---------- core.AgentService ----------

type agentService struct{ s *Services }

func promptResponse(typ, sandboxID string, run api.PromptRun) *api.PromptResponse {
	return &api.PromptResponse{Envelope: api.Envelope{OK: true, Type: typ}, ID: sandboxID, PromptID: run.PromptID,
		ConversationID: run.ConversationID, PromptRun: run, Status: run.Status, Provider: run.Provider, Model: run.Model}
}

func (a agentService) Prompt(ctx context.Context, p *core.Principal, sb *store.Sandbox, req api.PromptRequest) (*api.PromptResponse, error) {
	run, err := a.s.Agent.Prompt(ctx, sb.ID, req)
	if err != nil {
		return nil, err
	}
	return promptResponse("prompt.queued", sb.ID, run), nil
}

func (a agentService) GetPrompt(ctx context.Context, p *core.Principal, sb *store.Sandbox, promptID string) (*api.PromptResponse, error) {
	run, err := a.s.Agent.GetPrompt(ctx, sb.ID, promptID)
	if errors.Is(err, agents.ErrNotFound) {
		return nil, core.NotFound("prompt")
	}
	if err != nil {
		return nil, err
	}
	return promptResponse("prompt.info", sb.ID, run), nil
}

func (a agentService) Steer(ctx context.Context, p *core.Principal, sb *store.Sandbox, req api.SteerRequest) (*api.SteerResponse, error) {
	out, err := a.s.Agent.Steer(ctx, sb.ID, req)
	if err != nil {
		return nil, err
	}
	out.Envelope = api.Envelope{OK: true, Type: "prompt.steered"}
	if out.ID == "" {
		out.ID = sb.ID
	}
	return &out, nil
}

func (a agentService) Interrupt(ctx context.Context, p *core.Principal, sb *store.Sandbox, conversation string) (*api.LifecycleResponse, error) {
	n, err := a.s.Agent.Interrupt(ctx, sb.ID, conversation)
	if err != nil {
		return nil, err
	}
	status := "interrupted"
	if n == 0 {
		status = "idle"
	}
	v := a.s.c.View(ctx, p, sb)
	return &api.LifecycleResponse{Envelope: api.Envelope{OK: true, Type: "prompt.interrupted"}, ID: sb.ID, Status: status, Sandbox: &v}, nil
}

func (a agentService) Conversations(ctx context.Context, p *core.Principal, sb *store.Sandbox) (*api.ConversationList, error) {
	l, err := a.s.Agent.Conversations(ctx, sb.ID)
	if err != nil {
		return nil, err
	}
	l.Envelope = api.Envelope{OK: true, Type: "conversation.list"}
	l.ID = sb.ID
	if l.Conversations == nil {
		l.Conversations = []api.Conversation{}
	}
	return &l, nil
}

func (a agentService) ProviderModels(ctx context.Context, p *core.Principal) (*api.ProviderModels, error) {
	var connected []string
	proxied := false
	if _, err := a.s.Creds.EnsureDefault(ctx, p.OrgID()); err == nil {
		if id, err := a.s.Creds.ResolveID(ctx, p.OrgID(), ""); err == nil {
			connected, _ = a.s.Creds.Connected(ctx, id)
		}
	}
	if ps, err := a.s.Creds.Proxy(ctx, p.OrgID()); err == nil {
		proxied = ps.Enabled
	}
	out := a.s.Agent.ProviderModels(connected, proxied)
	out.Envelope = api.Envelope{OK: true, Type: "provider.models"}
	return &out, nil
}

func (a agentService) GuestConfig(ctx context.Context, sb *store.Sandbox, env *store.Environment) (core.GuestExtras, error) {
	cs, _, err := a.s.setup(ctx, sb, env)
	if err != nil {
		return core.GuestExtras{}, err
	}
	var hc *api.HarnessCustomization
	if env != nil {
		hc = env.Harness
	}
	return core.GuestExtras{Env: agents.HarnessEnv(cs), Files: agents.HarnessFiles(hc, cs)}, nil
}

func (a agentService) SandboxStopped(ctx context.Context, sandboxID string) {
	a.s.Agent.SandboxStopped(ctx, sandboxID)
	if sb, err := a.s.c.Store().GetSandbox(ctx, sandboxID); err != nil || sb.Deleted {
		a.s.dropToken(ctx, sandboxID)
	}
}

// ---------- core.CredentialService ----------

type credService struct{ s *Services }

func profResp(pr api.CredentialProfile) *api.CredentialProfileResponse {
	return &api.CredentialProfileResponse{Envelope: api.Envelope{OK: true, Type: "credential_profile.info"}, Success: true, Profile: pr}
}

func acctResp(profileID, kind string, accts []api.CredentialAccount) *api.CredentialAccountsResponse {
	if accts == nil {
		accts = []api.CredentialAccount{}
	}
	return &api.CredentialAccountsResponse{Envelope: api.Envelope{OK: true, Type: "credential.accounts"}, Success: true, ProfileID: profileID, Credential: kind, Accounts: accts}
}

func (cs credService) ListProfiles(ctx context.Context, p *core.Principal) (*api.CredentialProfileList, error) {
	if _, err := cs.s.Creds.EnsureDefault(ctx, p.OrgID()); err != nil {
		return nil, err
	}
	l, err := cs.s.Creds.List(ctx, p.OrgID())
	if err != nil {
		return nil, err
	}
	if l == nil {
		l = []api.CredentialProfile{}
	}
	return &api.CredentialProfileList{Envelope: api.Envelope{OK: true, Type: "credential_profile.list"}, Profiles: l}, nil
}

func (cs credService) CreateProfile(ctx context.Context, p *core.Principal, req api.CreateProfileRequest) (*api.CredentialProfileResponse, error) {
	pr, err := cs.s.Creds.Create(ctx, p.OrgID(), req)
	if err != nil {
		return nil, err
	}
	return profResp(pr), nil
}

func (cs credService) UpdateProfile(ctx context.Context, p *core.Principal, ref string, req api.UpdateProfileRequest) (*api.CredentialProfileResponse, error) {
	pr, err := cs.s.Creds.Update(ctx, p.OrgID(), ref, req)
	if err != nil {
		return nil, err
	}
	return profResp(pr), nil
}

func (cs credService) DeleteProfile(ctx context.Context, p *core.Principal, ref string) error {
	envs, _ := cs.s.c.Store().ListEnvironments(ctx, p.OrgID())
	return cs.s.Creds.Delete(ctx, p.OrgID(), ref, func(id string) bool {
		for _, e := range envs {
			if e.CredentialProfileID != nil && *e.CredentialProfileID == id {
				return true
			}
		}
		return false
	})
}

func (cs credService) ListAccounts(ctx context.Context, p *core.Principal, ref, kind string) (*api.CredentialAccountsResponse, error) {
	id, l, err := cs.s.Creds.Accounts(ctx, p.OrgID(), ref, kind)
	if err != nil {
		return nil, err
	}
	return acctResp(id, kind, l), nil
}

func (cs credService) AddAccount(ctx context.Context, p *core.Principal, ref, kind string, req api.ValueRequest) (*api.CredentialAccountsResponse, error) {
	id, l, err := cs.s.Creds.AddAccount(ctx, p.OrgID(), ref, kind, req)
	if err != nil {
		return nil, err
	}
	return acctResp(id, kind, l), nil
}

func (cs credService) DeleteAccount(ctx context.Context, p *core.Principal, ref, kind, account string) (*api.CredentialAccountsResponse, error) {
	id, l, err := cs.s.Creds.ForgetAccount(ctx, p.OrgID(), ref, kind, account)
	if err != nil {
		return nil, err
	}
	return acctResp(id, kind, l), nil
}

func (cs credService) ActivateAccount(ctx context.Context, p *core.Principal, ref, kind, account string) (*api.CredentialAccountsResponse, error) {
	id, l, err := cs.s.Creds.SwitchAccount(ctx, p.OrgID(), ref, kind, account)
	if err != nil {
		return nil, err
	}
	return acctResp(id, kind, l), nil
}

func (cs credService) SetKey(ctx context.Context, p *core.Principal, ref, kind string, req api.ValueRequest) (*api.CredentialProfileResponse, error) {
	pr, err := cs.s.Creds.SetKey(ctx, p.OrgID(), ref, kind, req)
	if err != nil {
		return nil, err
	}
	return profResp(pr), nil
}

func (cs credService) DeleteKey(ctx context.Context, p *core.Principal, ref, kind string) (*api.CredentialProfileResponse, error) {
	pr, err := cs.s.Creds.DeleteKey(ctx, p.OrgID(), ref, kind)
	if err != nil {
		return nil, err
	}
	return profResp(pr), nil
}

func (cs credService) SetCustomAPI(ctx context.Context, p *core.Principal, ref, name string, req api.ValueRequest) (*api.CredentialProfileResponse, error) {
	pr, err := cs.s.Creds.SetCustomAPI(ctx, p.OrgID(), ref, name, req)
	if err != nil {
		return nil, err
	}
	return profResp(pr), nil
}

func (cs credService) DeleteCustomAPI(ctx context.Context, p *core.Principal, ref, name string) (*api.CredentialProfileResponse, error) {
	pr, err := cs.s.Creds.DeleteCustomAPI(ctx, p.OrgID(), ref, name)
	if err != nil {
		return nil, err
	}
	return profResp(pr), nil
}

func (cs credService) proxyInfo(ps credentials.ProxySetting) *api.AIProxyInfo {
	return &api.AIProxyInfo{Envelope: api.Envelope{OK: true, Type: "ai_proxy.info"}, Success: true, Enabled: ps.Enabled,
		EnabledAt: ps.EnabledAt, ProxyURL: strings.TrimRight(cs.s.c.PublicURL(), "/") + "/ai"}
}

func (cs credService) GetAIProxy(ctx context.Context, p *core.Principal) (*api.AIProxyInfo, error) {
	ps, err := cs.s.Creds.Proxy(ctx, p.OrgID())
	if err != nil {
		return nil, err
	}
	return cs.proxyInfo(ps), nil
}

func (cs credService) SetAIProxy(ctx context.Context, p *core.Principal, req api.AIProxyRequest) (*api.AIProxyInfo, error) {
	ps, err := cs.s.Creds.SetProxy(ctx, p.OrgID(), req.Enabled)
	if err != nil {
		return nil, err
	}
	return cs.proxyInfo(ps), nil
}

func (cs credService) AIUsage(ctx context.Context, p *core.Principal, since time.Time) (*api.AIUsage, error) {
	recs, err := cs.s.usage.QueryUsage(ctx, aiproxy.UsageFilter{OwnerID: p.OrgID(), Since: since})
	if err != nil {
		return nil, err
	}
	out := aiproxy.AccountUsage(since, recs, func(id string) bool {
		sb, err := cs.s.c.Store().GetSandbox(ctx, id)
		return err == nil && sb.AIBlocked
	})
	out.Envelope = api.Envelope{OK: true, Type: "ai_usage.account"}
	return &out, nil
}

func (cs credService) SandboxAIUsage(ctx context.Context, p *core.Principal, sb *store.Sandbox, since time.Time) (*api.SandboxAIUsage, error) {
	recs, err := cs.s.usage.QueryUsage(ctx, aiproxy.UsageFilter{OwnerID: sb.OrgID, SandboxID: sb.ID, Since: since})
	if err != nil {
		return nil, err
	}
	_, proxied, _, _ := cs.s.sandboxCreds(ctx, sb, cs.s.env(ctx, sb))
	out := aiproxy.SandboxUsage(sb.ID, sb.AIBlocked, proxied, since, recs)
	out.Envelope = api.Envelope{OK: true, Type: "ai_usage.sandbox"}
	return &out, nil
}

func (cs credService) SetAIBlocked(ctx context.Context, sb *store.Sandbox, blocked bool) error {
	return nil // the resolver reads sb.AIBlocked on every proxied request
}

func (cs credService) SetGitHubToken(ctx context.Context, p *core.Principal, token string) error {
	if token == "" {
		return cs.s.c.Store().KVDelete(ctx, nsGitHub, p.OrgID())
	}
	sealed, err := cs.s.c.Keyring().Seal([]byte(token))
	if err != nil {
		return err
	}
	return cs.s.c.Store().KVPut(ctx, nsGitHub, p.OrgID(), []byte(sealed))
}

func (cs credService) GitHubToken(ctx context.Context, orgID, userID string) (string, error) {
	b, err := cs.s.c.Store().KVGet(ctx, nsGitHub, orgID)
	if err != nil {
		return "", nil
	}
	tok, err := cs.s.c.Keyring().Open(string(b))
	return string(tok), err
}

// ListRepos queries GitHub with the org's token.
func (cs credService) ListRepos(ctx context.Context, p *core.Principal, q string) (*api.RepoList, error) {
	tok, _ := cs.GitHubToken(ctx, p.OrgID(), p.UserID())
	if tok == "" {
		return nil, core.Errf(409, "github_not_connected", "connect GitHub first: PUT /api/v1/github {token}")
	}
	u := "https://api.github.com/user/repos?per_page=100&sort=pushed"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, core.Errf(502, "github_error", "GitHub request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, core.Errf(502, "github_error", "GitHub answered %d", resp.StatusCode)
	}
	var raw []struct {
		ID          int64      `json:"id"`
		Name        string     `json:"name"`
		FullName    string     `json:"full_name"`
		Description *string    `json:"description"`
		HTMLURL     string     `json:"html_url"`
		Private     bool       `json:"private"`
		PushedAt    *time.Time `json:"pushed_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	out := &api.RepoList{Envelope: api.Envelope{OK: true, Type: "repo.list"}, Repositories: []api.Repo{}}
	for _, r := range raw {
		if q != "" && !strings.Contains(strings.ToLower(r.FullName), strings.ToLower(q)) {
			continue
		}
		out.Repositories = append(out.Repositories, api.Repo{ID: fmt.Sprint(r.ID), Name: r.Name, FullName: r.FullName,
			Description: r.Description, URL: r.HTMLURL, Private: r.Private, PushedAt: r.PushedAt})
	}
	out.PageInfo = api.PageInfo{Limit: 100}
	return out, nil
}

func (cs credService) ProxyHandler() http.Handler { return cs.s.Proxy }

var (
	_ core.AgentService      = agentService{}
	_ core.CredentialService = credService{}
	_ agents.Host            = host{}
	_ credentials.Store      = credStore{}
	_ aiproxy.Resolver       = resolver{}
	_ aiproxy.UsageRecorder  = (*usageStore)(nil)
	_ agents.Store           = agentStore{}
)

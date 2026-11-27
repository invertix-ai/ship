package core

import (
	"context"
	"net/http"
	"time"

	"github.com/VishiATChoudhary/ship/internal/agentclient"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// AgentService runs integrated coding agents (internal/agents). Core owns sandboxes and
// events; the AgentService drives harness processes inside a sandbox through AgentHost.
// All methods get a sandbox the caller is allowed to use and that is live (or starting).
type AgentService interface {
	Prompt(ctx context.Context, p *Principal, sb *store.Sandbox, req api.PromptRequest) (*api.PromptResponse, error)
	GetPrompt(ctx context.Context, p *Principal, sb *store.Sandbox, promptID string) (*api.PromptResponse, error)
	Steer(ctx context.Context, p *Principal, sb *store.Sandbox, req api.SteerRequest) (*api.SteerResponse, error)
	// Interrupt stops the running turn of a conversation ("" = current).
	Interrupt(ctx context.Context, p *Principal, sb *store.Sandbox, conversation string) (*api.LifecycleResponse, error)
	Conversations(ctx context.Context, p *Principal, sb *store.Sandbox) (*api.ConversationList, error)
	ProviderModels(ctx context.Context, p *Principal) (*api.ProviderModels, error)
	// GuestConfig returns env vars and files (harness customization, AI proxy base URLs and
	// token) added to the agentapi.Config pushed at every boot. env may be nil.
	GuestConfig(ctx context.Context, sb *store.Sandbox, env *store.Environment) (GuestExtras, error)
	// SandboxStopped is called after a sandbox stops or is deleted (cancel running turns).
	SandboxStopped(ctx context.Context, sandboxID string)
}

// GuestExtras is merged into the agentapi.Config of a sandbox.
type GuestExtras struct {
	Env   map[string]string
	Files []agentapi.GuestFile
}

// AgentHost is what core offers to AgentService and CredentialService implementations.
// *Core implements it.
type AgentHost interface {
	// AgentClient returns a client for the guest agent; waits up to 60 s while starting.
	AgentClient(ctx context.Context, sandboxID string) (*agentclient.Client, error)
	// Emit appends an event (agent types: turn.started, message, tool.call, ...).
	Emit(ctx context.Context, sandboxID string, ev api.Event) (api.Event, error)
	// SetPromptRunning flips the sandbox between ready and running and keeps it from
	// auto-stopping while a prompt runs.
	SetPromptRunning(ctx context.Context, sandboxID string, running bool) error
	GetSandbox(ctx context.Context, sandboxID string) (*store.Sandbox, error)
	Store() *store.Store
	Keyring() *Keyring
	// PublicURL is the API base reachable from clients; SandboxAPIURL from inside sandboxes.
	PublicURL() string
	SandboxAPIURL() string
}

// CredentialService manages AI credentials, the AI proxy and GitHub access
// (internal/aiproxy + internal/credentials). ownerID is always the org id.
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
	// SetAIBlocked is called after PUT /sandboxes/{id}/ai-access (core stores the flag too).
	SetAIBlocked(ctx context.Context, sb *store.Sandbox, blocked bool) error

	SetGitHubToken(ctx context.Context, p *Principal, token string) error
	// GitHubToken returns the token used to clone repos ("" when none).
	GitHubToken(ctx context.Context, orgID, userID string) (string, error)
	ListRepos(ctx context.Context, p *Principal, q string) (*api.RepoList, error)

	// ProxyHandler serves the AI proxy for sandboxes; mounted at /ai/ (nil = not mounted).
	ProxyHandler() http.Handler
}

// Notifier delivers lifecycle events to webhooks (internal/webhooks).
type Notifier interface {
	Notify(ctx context.Context, orgID, event string, sb api.Sandbox, data map[string]any)
}

// EventListener observes every event appended (telemetry logs).
type EventListener func(orgID, sandboxID string, ev api.Event)

// ---------- stubs ----------

// NoAgents is the AgentService used until internal/agents is wired: every call is 501.
type NoAgents struct{}

func (NoAgents) Prompt(context.Context, *Principal, *store.Sandbox, api.PromptRequest) (*api.PromptResponse, error) {
	return nil, ErrNotImplemented
}
func (NoAgents) GetPrompt(context.Context, *Principal, *store.Sandbox, string) (*api.PromptResponse, error) {
	return nil, ErrNotImplemented
}
func (NoAgents) Steer(context.Context, *Principal, *store.Sandbox, api.SteerRequest) (*api.SteerResponse, error) {
	return nil, ErrNotImplemented
}
func (NoAgents) Interrupt(context.Context, *Principal, *store.Sandbox, string) (*api.LifecycleResponse, error) {
	return nil, ErrNotImplemented
}
func (NoAgents) Conversations(context.Context, *Principal, *store.Sandbox) (*api.ConversationList, error) {
	return nil, ErrNotImplemented
}
func (NoAgents) ProviderModels(context.Context, *Principal) (*api.ProviderModels, error) {
	return nil, ErrNotImplemented
}
func (NoAgents) GuestConfig(context.Context, *store.Sandbox, *store.Environment) (GuestExtras, error) {
	return GuestExtras{}, nil
}
func (NoAgents) SandboxStopped(context.Context, string) {}

// NoCredentials is the CredentialService used until internal/aiproxy is wired.
type NoCredentials struct{}

func (NoCredentials) ListProfiles(context.Context, *Principal) (*api.CredentialProfileList, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) CreateProfile(context.Context, *Principal, api.CreateProfileRequest) (*api.CredentialProfileResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) UpdateProfile(context.Context, *Principal, string, api.UpdateProfileRequest) (*api.CredentialProfileResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) DeleteProfile(context.Context, *Principal, string) error {
	return ErrNotImplemented
}
func (NoCredentials) ListAccounts(context.Context, *Principal, string, string) (*api.CredentialAccountsResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) AddAccount(context.Context, *Principal, string, string, api.ValueRequest) (*api.CredentialAccountsResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) DeleteAccount(context.Context, *Principal, string, string, string) (*api.CredentialAccountsResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) ActivateAccount(context.Context, *Principal, string, string, string) (*api.CredentialAccountsResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) SetKey(context.Context, *Principal, string, string, api.ValueRequest) (*api.CredentialProfileResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) DeleteKey(context.Context, *Principal, string, string) (*api.CredentialProfileResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) SetCustomAPI(context.Context, *Principal, string, string, api.ValueRequest) (*api.CredentialProfileResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) DeleteCustomAPI(context.Context, *Principal, string, string) (*api.CredentialProfileResponse, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) GetAIProxy(context.Context, *Principal) (*api.AIProxyInfo, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) SetAIProxy(context.Context, *Principal, api.AIProxyRequest) (*api.AIProxyInfo, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) AIUsage(context.Context, *Principal, time.Time) (*api.AIUsage, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) SandboxAIUsage(context.Context, *Principal, *store.Sandbox, time.Time) (*api.SandboxAIUsage, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) SetAIBlocked(context.Context, *store.Sandbox, bool) error { return nil }
func (NoCredentials) SetGitHubToken(context.Context, *Principal, string) error {
	return ErrNotImplemented
}
func (NoCredentials) GitHubToken(context.Context, string, string) (string, error) { return "", nil }
func (NoCredentials) ListRepos(context.Context, *Principal, string) (*api.RepoList, error) {
	return nil, ErrNotImplemented
}
func (NoCredentials) ProxyHandler() http.Handler { return nil }

type noNotifier struct{}

func (noNotifier) Notify(context.Context, string, string, api.Sandbox, map[string]any) {}

package api

import "time"

// ---------- Integrated agents ----------
// Providers (harnesses): codex, claude-code (alias claude), pi, opencode, prime-agent (prime),
// kimi (kimi-code), mistral. GET /provider-models lists models.

// POST /sandboxes/{id}/prompt
type PromptRequest struct {
	Provider        string  `json:"provider,omitempty"`
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoningEffort,omitempty"` // none|low|medium|high|xhigh|max
	Fast            *bool   `json:"fast,omitempty"`
	Speed           string  `json:"speed,omitempty"` // standard | fast | ultrafast
	New             bool    `json:"new,omitempty"`   // start a new conversation
	ConversationID  *string `json:"conversationId,omitempty"`
	Prompt          string  `json:"prompt"`
	Cwd             string  `json:"cwd,omitempty"`
}

type PromptRun struct {
	ID              string      `json:"id"`
	PromptID        string      `json:"promptId"`
	SandboxID       string      `json:"sandboxId"`
	Status          string      `json:"status"` // queued | running | finished | failed | interrupted
	Done            bool        `json:"done"`
	CreatedAt       time.Time   `json:"createdAt"`
	FinishedAt      *time.Time  `json:"finishedAt,omitempty"`
	Provider        string      `json:"provider"`
	Model           *string     `json:"model"`
	ReasoningEffort *string     `json:"reasoningEffort"`
	Fast            *bool       `json:"fast"`
	Speed           string      `json:"speed,omitempty"`
	ConversationID  *string     `json:"conversationId"`
	Error           *string     `json:"error,omitempty"`
	Result          *string     `json:"result,omitempty"` // final assistant text
	Usage           *TokenUsage `json:"usage,omitempty"`
}

type TokenUsage struct {
	InputTokens      int64   `json:"inputTokens"`
	OutputTokens     int64   `json:"outputTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens"`
	CacheWriteTokens int64   `json:"cacheWriteTokens"`
	CostUSD          float64 `json:"costUsd,omitempty"`
}

type PromptResponse struct {
	Envelope                 // prompt.queued | prompt.info
	ID             string    `json:"id"` // sandbox id
	PromptID       string    `json:"promptId"`
	ConversationID *string   `json:"conversationId"`
	PromptRun      PromptRun `json:"promptRun"`
	Status         string    `json:"status"`
	Provider       string    `json:"provider"`
	Model          *string   `json:"model"`
}

// Event: one item of GET /sandboxes/{id}/events?type=&conversation=&prompt=&after=&follow=1&limit=
// With follow=1 the response is NDJSON (one Event per line) and never ends; a heartbeat
// event is sent every 15 s.
// Agent event types: prompt.queued, turn.started, message (assistant text, data.text),
// message.delta, reasoning, tool.call (data.name, data.input), tool.result, steer.accepted,
// turn.completed (data.usage, data.result), turn.failed (data.error), turn.interrupted.
// Lifecycle event types: sandbox.ready, sandbox.archived, sandbox.error, sandbox.hydrated,
// sandbox.degraded, sandbox.recovered, sandbox.resumed, sandbox.forked.
type Event struct {
	ID             string         `json:"id"` // monotonically increasing per sandbox ("evt_<seq>")
	Seq            int64          `json:"seq"`
	Type           string         `json:"type"`
	Timestamp      int64          `json:"timestamp"` // unix ms
	TaskID         *string        `json:"taskId"`    // prompt id
	ConversationID *string        `json:"conversationId"`
	Data           map[string]any `json:"data"`
}

type EventList struct {
	Envelope          // event.list
	ID       string   `json:"id"`
	Events   []Event  `json:"events"`
	PageInfo PageInfo `json:"pageInfo"`
}

type Conversation struct {
	ID                string     `json:"id"`
	CreatedAt         time.Time  `json:"createdAt"`
	LastPromptAt      *time.Time `json:"lastPromptAt"`
	Prompts           int        `json:"prompts"`
	Running           bool       `json:"running"`
	LastHarness       *string    `json:"lastHarness"`
	LastModel         *string    `json:"lastModel"`
	LastPromptPreview *string    `json:"lastPromptPreview"`
	Current           bool       `json:"current"`
}

type ConversationList struct {
	Envelope                     // conversation.list
	ID            string         `json:"id"`
	Conversations []Conversation `json:"conversations"`
}

// POST /sandboxes/{id}/steer {message, conversation}
type SteerRequest struct {
	Message      string  `json:"message"`
	Conversation *string `json:"conversation,omitempty"`
}

type SteerResponse struct {
	Envelope              // prompt.steered
	ID             string `json:"id"`
	ConversationID string `json:"conversationId"`
	PromptID       string `json:"promptId"`
	Native         bool   `json:"native"`
	Mode           string `json:"mode"` // native | fallback | late
	Status         string `json:"status"`
}

// POST /sandboxes/{id}/interrupt?conversation=  -> LifecycleResponse (type prompt.interrupted)

type ProviderModel struct {
	Provider         string   `json:"provider"`
	ID               string   `json:"id"`
	Label            string   `json:"label"`
	Default          bool     `json:"default"`
	ReasoningEfforts []string `json:"reasoningEfforts"`
	FastMode         bool     `json:"fastMode"`
	UltrafastMode    bool     `json:"ultrafastMode"`
}

type ProviderModels struct {
	Envelope                  // provider.models
	Providers []ProviderInfo  `json:"providers"`
	Models    []ProviderModel `json:"models"`
}

type ProviderInfo struct {
	ID          string   `json:"id"`
	Aliases     []string `json:"aliases"`
	Label       string   `json:"label"`
	Credentials []string `json:"credentials"` // credential kinds it can use
	Configured  bool     `json:"configured"`
}

// ---------- Snapshots ----------

type Snapshot struct {
	ID          string     `json:"id"`
	SandboxID   string     `json:"sandboxId"`
	Status      string     `json:"status"` // completed
	Kind        string     `json:"kind"`   // auto | stop | base
	Generation  int64      `json:"generation"`
	CreatedAt   time.Time  `json:"createdAt"`
	CompletedAt *time.Time `json:"completedAt"`
	SizeBytes   *int64     `json:"sizeBytes"`
	Origin      string     `json:"origin"` // captured | template
}

type SnapshotList struct {
	Envelope             // snapshot.list
	Snapshots []Snapshot `json:"snapshots"`
	PageInfo  PageInfo   `json:"pageInfo"`
}

type SnapshotResponse struct {
	Envelope           // snapshot.info
	Snapshot *Snapshot `json:"snapshot"`
}

type TreeEntry struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // file | dir | symlink
	Size int64  `json:"size,omitempty"`
}

// GET /snapshots/{snapshotId}/tree?path=/home/user&limit=
type SnapshotTree struct {
	Envelope                   // snapshot.tree
	SnapshotID     string      `json:"snapshotId"`
	SandboxID      string      `json:"sandboxId"`
	Generation     int64       `json:"generation"`
	TreeAvailable  bool        `json:"treeAvailable"`
	Truncated      bool        `json:"truncated"`
	FileCount      int         `json:"fileCount"`
	TotalSizeBytes int64       `json:"totalSizeBytes"`
	Entries        []TreeEntry `json:"entries"`
}

// GET /snapshots/{snapshotId}/files?path=   raw file, or a folder as .tar
// GET /snapshots/{snapshotId}/download      tar.gz of /home/user (whole=1: whole filesystem)
// POST /snapshots/{snapshotId}/restore {sandboxId?} -> new sandbox started from this older snapshot

type SavedSnapshot struct {
	Name            string    `json:"name"`
	Status          string    `json:"status"` // saving | ready | failed
	Error           string    `json:"error,omitempty"`
	SourceSandboxID string    `json:"sourceSandboxId"`
	SnapshotID      string    `json:"snapshotId"`
	Type            string    `json:"type"`
	SizeBytes       int64     `json:"sizeBytes"`
	CreatedAt       time.Time `json:"createdAt"`
	SharedFrom      string    `json:"sharedFrom,omitempty"`
}

type SavedSnapshotRequest struct {
	SandboxID string `json:"sandboxId"`
	Name      string `json:"name"`
}

type SavedSnapshotResponse struct {
	Envelope               // saved_snapshot.saving | saved_snapshot.info
	Status   string        `json:"status,omitempty"`
	Snapshot SavedSnapshot `json:"snapshot"`
}

type SavedSnapshotList struct {
	Envelope                  // saved_snapshot.list
	Snapshots []SavedSnapshot `json:"snapshots"`
	Allowance struct {
		Included int `json:"included"`
		Used     int `json:"used"`
		Extra    int `json:"extra"`
	} `json:"allowance"`
}

type SnapshotShare struct {
	ID         string     `json:"id"`
	CodePrefix string     `json:"codePrefix"`
	Status     string     `json:"status"` // active | revoked
	UseCount   int        `json:"useCount"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	RevokedAt  *time.Time `json:"revokedAt"`
	CreatedAt  time.Time  `json:"createdAt"`
}

type SnapshotShareResponse struct {
	Envelope                // saved_snapshot.share_created | saved_snapshot.share_revoked
	Name      string        `json:"name"`
	ShareCode string        `json:"shareCode,omitempty"` // shc_..., shown once
	Share     SnapshotShare `json:"share"`
}

type SnapshotShareList struct {
	Envelope                 // saved_snapshot.shares
	Name     string          `json:"name"`
	Shares   []SnapshotShare `json:"shares"`
}

// ---------- Environments ----------

type SecretFile struct {
	Path     string `json:"path"` // absolute, or relative to /home/user
	Contents string `json:"contents"`
}

type EnvRepository struct {
	RepositoryID  string `json:"repositoryId"` // "owner/repo" or a numeric GitHub id
	FullName      string `json:"fullName"`
	BaseBranch    string `json:"baseBranch,omitempty"`
	SetupScript   string `json:"setupScript,omitempty"`
	SetupBlocking bool   `json:"setupBlocking,omitempty"` // fail the start when setup fails
	Path          string `json:"path,omitempty"`          // clone path; default /home/user/<repo>
}

// HarnessCustomization: house rules, MCP servers and skills written into every harness.
type HarnessCustomization struct {
	Rules      string            `json:"rules,omitempty"`      // written to AGENTS.md / CLAUDE.md in $HOME
	MCPServers map[string]any    `json:"mcpServers,omitempty"` // name -> {command,args,env} or {url,headers}
	Skills     map[string]string `json:"skills,omitempty"`     // skill name -> SKILL.md contents
}

type Environment struct {
	ID                     string                `json:"id"`
	Name                   string                `json:"name"`
	IsDefault              bool                  `json:"isDefault"`
	LatestVersionID        string                `json:"latestVersionId"`
	LatestVersionNumber    int                   `json:"latestVersionNumber"`
	SafeForThirdParties    bool                  `json:"safeForThirdParties"`
	PassGithub             bool                  `json:"passGithub"`
	PassSecrets            bool                  `json:"passSecrets"`
	PassSandboxCredentials bool                  `json:"passSandboxCredentials"` // in-sandbox ship API key
	PassAgentsCredentials  bool                  `json:"passAgentsCredentials"`  // AI credentials for harnesses
	CredentialProfileID    *string               `json:"credentialProfileId"`
	ProxyAICredentials     bool                  `json:"proxyAiCredentials"`
	Network                *NetworkPolicyRequest `json:"network"`
	EnvContents            string                `json:"envContents"` // dotenv text
	Vars                   map[string]string     `json:"vars"`        // parsed envContents
	SecretFiles            []SecretFile          `json:"secretFiles"`
	Repositories           []EnvRepository       `json:"selectedRepositories"`
	SetupScript            string                `json:"setupScript"`
	Harness                *HarnessCustomization `json:"harness,omitempty"`
	CreatedAt              time.Time             `json:"createdAt"`
	UpdatedAt              time.Time             `json:"updatedAt"`
}

type EnvironmentList struct {
	Envelope                   // environment.list
	Environments []Environment `json:"environments"`
}

type CreateEnvironmentRequest struct {
	Name string `json:"name"`
}

// PUT /environments/{id}: every field optional; a save makes a new version.
type UpdateEnvironmentRequest struct {
	Name                   *string               `json:"name,omitempty"`
	IsDefault              *bool                 `json:"isDefault,omitempty"`
	SafeForThirdParties    *bool                 `json:"safeForThirdParties,omitempty"`
	PassGithub             *bool                 `json:"passGithub,omitempty"`
	PassSecrets            *bool                 `json:"passSecrets,omitempty"`
	PassSandboxCredentials *bool                 `json:"passSandboxCredentials,omitempty"`
	PassAgentsCredentials  *bool                 `json:"passAgentsCredentials,omitempty"`
	CredentialProfileID    *string               `json:"credentialProfileId,omitempty"`
	ProxyAICredentials     *bool                 `json:"proxyAiCredentials,omitempty"`
	Network                *NetworkPolicyRequest `json:"network,omitempty"`
	EnvContents            *string               `json:"envContents,omitempty"`
	SecretFiles            []SecretFile          `json:"secretFiles,omitempty"`
	Repositories           []EnvRepository       `json:"repositories,omitempty"`
	SetupScript            *string               `json:"setupScript,omitempty"`
	Harness                *HarnessCustomization `json:"harness,omitempty"`
}

type EnvironmentResponse struct {
	Envelope                  // environment.info | environment.updated
	Success       bool        `json:"success"`
	Environment   Environment `json:"environment"`
	VersionID     string      `json:"versionId,omitempty"`
	VersionNumber int         `json:"versionNumber,omitempty"`
}

// PUT /environments/{id}/vars/{key} {value}; DELETE same.
// PUT /environments/{id}/secret-files {path, contents}; DELETE ?path=
// POST /environments/{id}/repos {repositoryId, baseBranch, setupScript, setupBlocking}; DELETE /environments/{id}/repos/{repositoryId}
type ValueRequest struct {
	Value       string `json:"value"`
	KeepCurrent bool   `json:"keepCurrent,omitempty"`
	BaseURL     string `json:"baseUrl,omitempty"`
}

// POST /environments/{id}/upgrade {sandboxIds}
type UpgradeRequest struct {
	SandboxIDs []string `json:"sandboxIds,omitempty"`
}

type UpgradeResponse struct {
	Envelope               // environment.upgraded
	Success         bool   `json:"success"`
	Upgraded        int    `json:"upgraded"`
	UpgradedLive    int    `json:"upgradedLive"`
	UpgradedStopped int    `json:"upgradedStopped"`
	Failed          int    `json:"failed"`
	LatestVersionID string `json:"latestVersionId"`
}

// GET /repos?q=  (needs a GitHub token: PUT /github {token})
type Repo struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	FullName    string     `json:"fullName"`
	Description *string    `json:"description"`
	URL         string     `json:"url"`
	Private     bool       `json:"private"`
	PushedAt    *time.Time `json:"pushedAt"`
}

type RepoList struct {
	Envelope              // repo.list
	Repositories []Repo   `json:"repositories"`
	PageInfo     PageInfo `json:"pageInfo"`
}

// ---------- AI credentials ----------
// Credential kinds: anthropic-api-key, openai-api-key, openrouter-api-key, deepseek-api-key,
// moonshot-api-key, mistral-api-key, xai-api-key, opencode-api-key, claude-subscription
// (a `claude setup-token` OAuth token), chatgpt-subscription (a ~/.codex/auth.json),
// kimi-subscription, bedrock (AWS keys JSON).

type CredentialAccount struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"` // "...abcd"
	Active  bool      `json:"active"`
	AddedAt time.Time `json:"addedAt"`
}

type CredentialProfile struct {
	ID         string                         `json:"id"`
	Name       string                         `json:"name"`
	IsDefault  bool                           `json:"isDefault"`
	OwnerID    string                         `json:"ownerId"`
	Connected  []string                       `json:"connected"`
	Accounts   map[string][]CredentialAccount `json:"accounts"`
	CustomAPIs []string                       `json:"customApis"`
	CreatedAt  time.Time                      `json:"createdAt"`
	UpdatedAt  time.Time                      `json:"updatedAt"`
}

type CredentialProfileList struct {
	Envelope                     // credential_profile.list
	Profiles []CredentialProfile `json:"profiles"`
}

type CreateProfileRequest struct {
	Name     string `json:"name"`
	CopyFrom string `json:"copyFrom,omitempty"`
}

type UpdateProfileRequest struct {
	Name      *string `json:"name,omitempty"`
	IsDefault *bool   `json:"isDefault,omitempty"`
}

type CredentialProfileResponse struct {
	Envelope                   // credential_profile.info
	Success  bool              `json:"success"`
	Profile  CredentialProfile `json:"profile"`
}

type CredentialAccountsResponse struct {
	Envelope                       // credential.accounts
	Success    bool                `json:"success"`
	ProfileID  string              `json:"profileId"`
	Credential string              `json:"credential"`
	Accounts   []CredentialAccount `json:"accounts"`
}

type AIProxyInfo struct {
	Envelope             // ai_proxy.info
	Success   bool       `json:"success"`
	Enabled   bool       `json:"enabled"`
	EnabledAt *time.Time `json:"enabledAt"`
	ProxyURL  string     `json:"proxyUrl"`
}

type AIProxyRequest struct {
	Enabled bool `json:"enabled"`
}

type AIUsageRow struct {
	Day        string `json:"day"` // YYYY-MM-DD
	Credential string `json:"credential"`
	Model      string `json:"model"`
	AIUsageTotals
}

type AIUsageTotals struct {
	Requests         int64 `json:"requests"`
	Errors           int64 `json:"errors"`
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
}

type SandboxAIUsage struct {
	Envelope                // ai_usage.sandbox
	SandboxID string        `json:"sandboxId"`
	Blocked   bool          `json:"blocked"`
	Proxied   bool          `json:"proxied"`
	Since     time.Time     `json:"since"`
	Usage     []AIUsageRow  `json:"usage"`
	Totals    AIUsageTotals `json:"totals"`
}

type AIUsage struct {
	Envelope                   // ai_usage.account
	Since     time.Time        `json:"since"`
	Sandboxes []SandboxAIUsage `json:"sandboxes"`
	Usage     []AIUsageRow     `json:"usage"`
	Totals    AIUsageTotals    `json:"totals"`
}

// PUT /sandboxes/{id}/ai-access {blocked}
type AIAccessRequest struct {
	Blocked bool `json:"blocked"`
}

// ---------- Account, orgs, API keys ----------

type User struct {
	ID                string     `json:"id"`
	Login             string     `json:"login"`
	Email             *string    `json:"email"`
	DisplayName       string     `json:"displayName"`
	ConnectionMethod  string     `json:"connectionMethod"` // password | github | agent | service
	Admin             bool       `json:"admin"`
	AccountPlan       string     `json:"accountPlan"`
	AccountStatus     string     `json:"accountStatus"` // active | suspended | closed
	ZeroDataRetention bool       `json:"zeroDataRetention"`
	CreatedAt         time.Time  `json:"createdAt"`
	ClosedAt          *time.Time `json:"closedAt,omitempty"`
}

type MeResponse struct {
	Envelope          // user.info
	User      User    `json:"user"`
	ActiveOrg *OrgRef `json:"activeOrg"`
	APIKey    *APIKey `json:"apiKey,omitempty"` // the key used for this request
}

type OrgRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"` // personal | org
}

type Org struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Type                string `json:"type"`
	Role                string `json:"role"` // owner | member
	MemberCount         int    `json:"memberCount"`
	Active              bool   `json:"active"`
	NewSandboxesPrivate bool   `json:"newSandboxesPrivate"`
}

type OrgList struct {
	Envelope       // org.list
	Orgs     []Org `json:"orgs"`
}

// POST /orgs {name}; PATCH /orgs/active {org}; PATCH /orgs/{org} {name, newSandboxesPrivate}
// GET /orgs/{org}/members; POST /orgs/{org}/invites {email|login, role} -> {inviteCode}
// POST /orgs/join {inviteCode}; DELETE /orgs/{org}/members/{userId}
// PUT /orgs/{org}/members/{userId} {role, usageCapDollars}
type OrgRequest struct {
	Org                 *string `json:"org,omitempty"`
	Name                *string `json:"name,omitempty"`
	NewSandboxesPrivate *bool   `json:"newSandboxesPrivate,omitempty"`
}

type OrgMember struct {
	UserID          string    `json:"userId"`
	Login           string    `json:"login"`
	Role            string    `json:"role"`
	UsageCapDollars *float64  `json:"usageCapDollars"`
	JoinedAt        time.Time `json:"joinedAt"`
}

type OrgMembers struct {
	Envelope             // org.members
	Members  []OrgMember `json:"members"`
}

type InviteRequest struct {
	Login string `json:"login,omitempty"`
	Role  string `json:"role,omitempty"`
}

type InviteResponse struct {
	Envelope          // org.invite
	InviteCode string `json:"inviteCode"`
}

// Scope actions: sandbox.read, sandbox.create, sandbox.lifecycle (stop/resume/fork),
// sandbox.delete, sandbox.exec (commands, files, ssh, host, desktop), agent.prompt,
// network.write, snapshot.read, snapshot.write, environment.read, environment.write,
// credentials.read, credentials.write, keys.manage, webhooks.manage, account.read, *.
// Presets: full, ci (create+exec+lifecycle+delete+snapshot.read), readonly, agent (exec+prompt).
type APIKeyScope struct {
	ExpiresAt    *time.Time `json:"expiresAt"`
	Actions      []string   `json:"actions"`
	Sandboxes    []string   `json:"sandboxes"`    // ["*"] or ids
	Environments []string   `json:"environments"` // ["*"] or ids
}

type APIKey struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	KeyPrefix   string      `json:"keyPrefix"`
	KeyLastFour string      `json:"keyLastFour"`
	SandboxID   *string     `json:"sandboxId"` // set for sandbox-bound keys
	OrgID       *string     `json:"orgId,omitempty"`
	CreatedAt   time.Time   `json:"createdAt"`
	LastUsedAt  *time.Time  `json:"lastUsedAt"`
	Requests    int64       `json:"requests"`
	ExpiresAt   *time.Time  `json:"expiresAt"`
	Expired     bool        `json:"expired"`
	Scope       APIKeyScope `json:"scope"`
}

// POST /api-keys/scoped
type CreateAPIKeyRequest struct {
	Name           string   `json:"name"`
	Preset         string   `json:"preset,omitempty"`
	Actions        []string `json:"actions,omitempty"`
	SandboxIDs     []string `json:"sandboxIds,omitempty"`
	EnvironmentIDs []string `json:"environmentIds,omitempty"`
	TTL            string   `json:"ttl,omitempty"` // Go duration or "30d"; default 90d, "never" allowed for admins
}

type APIKeyResponse struct {
	Envelope          // api_key.created | api_key.rotated
	APIKey   APIKey   `json:"apiKey"`
	Secret   string   `json:"secret,omitempty"` // ship_..., shown once
	APIKeys  []APIKey `json:"apiKeys,omitempty"`
}

type APIKeyList struct {
	Envelope          // api_key.list
	APIKeys  []APIKey `json:"apiKeys"`
	Catalog  struct {
		Actions []string            `json:"actions"`
		Presets map[string][]string `json:"presets"`
	} `json:"catalog"`
}

type APIKeyUsage struct {
	Envelope                           // api_key.usage
	APIKey           APIKey            `json:"apiKey"`
	CreatedResources []CreatedResource `json:"createdResources"`
}

type CreatedResource struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"createdAt"`
}

// ---------- Auth: accounts, agent self-signup ----------
// POST /auth/signup {login, password, email}     (when open signup is on, or with an invite)
// POST /auth/login  {login, password} -> session cookie + {apiKey?}
// POST /auth/logout
// Agent self-signup (no pasted key):
// POST /agent-auth/start {agentName} -> {claimCode, claimUrl, pollToken, expiresAt, interval}
// POST /agent-auth/poll  {pollToken}  -> 202 {status:"pending"} | 200 {status:"claimed", secret:"ship_..."}
// POST /agent-auth/claim {claimCode}  (signed-in human approves)  -> {success}
type LoginRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
	Email    string `json:"email,omitempty"`
	Invite   string `json:"invite,omitempty"`
}

type LoginResponse struct {
	Envelope        // auth.session
	User     User   `json:"user"`
	Secret   string `json:"secret,omitempty"` // an API key when requested with ?apiKey=1
}

type AgentAuthStart struct {
	Envelope            // agent_auth.started
	ClaimCode string    `json:"claimCode"`
	ClaimURL  string    `json:"claimUrl"`
	PollToken string    `json:"pollToken"`
	ExpiresAt time.Time `json:"expiresAt"`
	Interval  int       `json:"interval"`
}

type AgentAuthRequest struct {
	AgentName string `json:"agentName,omitempty"`
	PollToken string `json:"pollToken,omitempty"`
	ClaimCode string `json:"claimCode,omitempty"`
}

type AgentAuthPoll struct {
	Envelope        // agent_auth.pending | agent_auth.claimed
	Status   string `json:"status"`
	Secret   string `json:"secret,omitempty"`
}

// ---------- Limits, usage ----------

type WindowLimit struct {
	Limit     int `json:"limit"`
	Used      int `json:"used"`
	Remaining int `json:"remaining"`
}

type LimitsResponse struct {
	Envelope                                  // limits.info
	Plan               string                 `json:"plan"`
	CanStart           bool                   `json:"canStart"`
	StartBlockedReason *string                `json:"startBlockedReason"`
	ActiveSandboxes    int                    `json:"activeSandboxes"`
	MaxActiveSandboxes int                    `json:"maxActiveSandboxes"`
	Starts             map[string]WindowLimit `json:"starts"` // minute | hour | day
	MachineTypes       []MachineType          `json:"machineTypes"`
	IncludedSeconds    int64                  `json:"includedSeconds"`
	UsedSeconds        int64                  `json:"usedSeconds"`
	// PricePerMonth of the plan in USD (0 for pay as you go).
	PricePerMonth float64 `json:"pricePerMonth,omitempty"`
	// OverageDollars is this month's usage past the included allowance.
	OverageDollars float64     `json:"overageDollars"`
	SavedSnapshots WindowLimit `json:"savedSnapshots"`
	WalletDollars  float64     `json:"walletDollars"`
	Capacity       *Capacity   `json:"capacity,omitempty"` // free capacity of the cluster
}

type MachineType struct {
	Type         string  `json:"type"`
	VCPU         int     `json:"vcpu"`
	MemoryGB     int     `json:"memoryGB"`
	DiskGB       int     `json:"diskGB"`
	PricePerHour float64 `json:"pricePerHour"`
	Available    bool    `json:"available"`
}

type Capacity struct {
	Nodes        int            `json:"nodes"`
	FreeVCPU     int            `json:"freeVcpu"`
	FreeMemoryGB int            `json:"freeMemoryGB"`
	FreeByType   map[string]int `json:"freeByType"`
}

// GET /usage?since=&until= (account)
type UsageResponse struct {
	Envelope                         // usage.info
	Since     time.Time              `json:"since"`
	Until     time.Time              `json:"until"`
	Seconds   int64                  `json:"seconds"`
	Dollars   float64                `json:"dollars"`
	Sandboxes []SandboxUsageResponse `json:"sandboxes"`
}

// ---------- Webhooks, telemetry ----------
// Events: sandbox.ready, sandbox.error, sandbox.archived, sandbox.hydrated, sandbox.degraded,
// sandbox.recovered (and the optional prompt.finished).
// Delivery: POST JSON WebhookDelivery with headers Ship-Event, Ship-Delivery,
// Ship-Signature: t=<unix>,v1=<hex hmac-sha256(secret, "<t>.<body>")>. Retries with backoff for 24h.
type Webhook struct {
	ID        string    `json:"id"`
	Name      *string   `json:"name"`
	URL       string    `json:"url"`
	Events    []string  `json:"events"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type WebhookRequest struct {
	Name   *string  `json:"name,omitempty"`
	URL    string   `json:"url,omitempty"`
	Events []string `json:"events,omitempty"`
}

type WebhookResponse struct {
	Envelope         // webhook.info | webhook.created | webhook.rotated
	Webhook  Webhook `json:"webhook"`
	Secret   string  `json:"secret,omitempty"` // whsec_..., shown on create and rotate
}

type WebhookList struct {
	Envelope           // webhook.list
	Webhooks []Webhook `json:"webhooks"`
}

type WebhookDelivery struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	CreatedAt time.Time      `json:"createdAt"`
	Sandbox   Sandbox        `json:"sandbox"`
	Data      map[string]any `json:"data,omitempty"`
}

type Telemetry struct {
	Endpoint     string     `json:"endpoint"` // OTLP/HTTP base, e.g. https://otlp.example.com
	Headers      []string   `json:"headers"`  // header names only
	LastExportAt *time.Time `json:"lastExportAt"`
	LastError    *struct {
		Message string    `json:"message"`
		Status  *int      `json:"status"`
		At      time.Time `json:"at"`
	} `json:"lastError"`
	CreatedAt time.Time `json:"createdAt"`
}

type TelemetryRequest struct {
	Endpoint string            `json:"endpoint"`
	Headers  map[string]string `json:"headers,omitempty"`
}

type TelemetryResponse struct {
	Envelope             // telemetry.info | telemetry.updated
	Telemetry *Telemetry `json:"telemetry"`
	Test      *struct {
		OK      bool    `json:"ok"`
		Status  *int    `json:"status"`
		Message *string `json:"message"`
	} `json:"test,omitempty"`
}

// ---------- Data retention ----------
// GET/PATCH /account/data-retention; PATCH needs {confirmation:"DELETE MY DATA"} to enable ZDR.
// GET /deletion-operations/{id}; POST /account/close; POST /account/reopen
type DataRetention struct {
	Envelope                   // data_retention.info | data_retention.updated
	Enabled         bool       `json:"enabled"` // zero data retention: delete data at each stop
	EnabledAt       *time.Time `json:"enabledAt"`
	SnapshotsOff    bool       `json:"snapshotsOff"`
	SnapshotsOffAt  *time.Time `json:"snapshotsOffAt"`
	MonitoringOff   bool       `json:"monitoringOff"`
	MonitoringOffAt *time.Time `json:"monitoringOffAt"`
	RetentionDays   int        `json:"retentionDays"` // stopped disks kept this long
}

type DataRetentionRequest struct {
	Enabled       *bool  `json:"enabled,omitempty"`
	SnapshotsOff  *bool  `json:"snapshotsOff,omitempty"`
	MonitoringOff *bool  `json:"monitoringOff,omitempty"`
	Confirmation  string `json:"confirmation,omitempty"`
}

// ---------- Misc ----------

// GET /caller-address
type CallerAddress struct {
	Envelope         // caller.address
	Address  *string `json:"address"`
}

// GET /health (no auth)
type Health struct {
	Envelope        // health
	Version  string `json:"version"`
	Driver   string `json:"driver"`
	Nodes    int    `json:"nodes"`
}

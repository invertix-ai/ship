package store

import (
	"time"

	"github.com/invertix-ai/ship/pkg/api"
)

// User is an account. Every user has a personal org (PersonalOrgID).
type User struct {
	ID               string     `json:"id"`
	Login            string     `json:"login"`
	Email            *string    `json:"email,omitempty"`
	DisplayName      string     `json:"displayName"`
	PasswordHash     string     `json:"passwordHash,omitempty"`
	ConnectionMethod string     `json:"connectionMethod"`
	Admin            bool       `json:"admin"`
	Status           string     `json:"status"` // active | suspended | closed
	PersonalOrgID    string     `json:"personalOrgId"`
	ActiveOrgID      string     `json:"activeOrgId"`
	CreatedAt        time.Time  `json:"createdAt"`
	ClosedAt         *time.Time `json:"closedAt,omitempty"`
}

// Org owns sandboxes, environments, keys, webhooks and limits. Personal orgs have one member.
type Org struct {
	ID                  string     `json:"id"`
	Name                string     `json:"name"`
	Type                string     `json:"type"` // personal | org
	OwnerID             string     `json:"ownerId"`
	Plan                string     `json:"plan"`
	NewSandboxesPrivate bool       `json:"newSandboxesPrivate"`
	ZDR                 bool       `json:"zdr"`
	ZDRAt               *time.Time `json:"zdrAt,omitempty"`
	SnapshotsOff        bool       `json:"snapshotsOff"`
	SnapshotsOffAt      *time.Time `json:"snapshotsOffAt,omitempty"`
	MonitoringOff       bool       `json:"monitoringOff"`
	MonitoringOffAt     *time.Time `json:"monitoringOffAt,omitempty"`
	AIProxyEnabled      bool       `json:"aiProxyEnabled"`
	AIProxyEnabledAt    *time.Time `json:"aiProxyEnabledAt,omitempty"`
	// Suspended orgs cannot start sandboxes; running ones are stopped (abuse handling).
	Suspended       bool       `json:"suspended,omitempty"`
	SuspendedAt     *time.Time `json:"suspendedAt,omitempty"`
	SuspendedReason string     `json:"suspendedReason,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
}

type Member struct {
	OrgID           string    `json:"orgId"`
	UserID          string    `json:"userId"`
	Role            string    `json:"role"` // owner | member
	UsageCapDollars *float64  `json:"usageCapDollars,omitempty"`
	JoinedAt        time.Time `json:"joinedAt"`
}

type Invite struct {
	Code      string    `json:"code"`
	OrgID     string    `json:"orgId"`
	Login     string    `json:"login,omitempty"`
	Role      string    `json:"role"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	UsedBy    string    `json:"usedBy,omitempty"`
}

type APIKey struct {
	ID          string          `json:"id"`
	Hash        string          `json:"hash"`
	Name        string          `json:"name"`
	UserID      string          `json:"userId"`
	OrgID       string          `json:"orgId"`
	SandboxID   *string         `json:"sandboxId,omitempty"` // sandbox-bound key
	Prefix      string          `json:"prefix"`
	LastFour    string          `json:"lastFour"`
	Scope       api.APIKeyScope `json:"scope"`
	CreatedAt   time.Time       `json:"createdAt"`
	LastUsedAt  *time.Time      `json:"lastUsedAt,omitempty"`
	Requests    int64           `json:"requests"`
	Revoked     bool            `json:"revoked"`
	RevokedAt   *time.Time      `json:"revokedAt,omitempty"`
	RotatedFrom string          `json:"rotatedFrom,omitempty"`
	// ClientID tags keys minted as OAuth access tokens (Sign in with Ship).
	ClientID string `json:"clientId,omitempty"`
}

// HostedPort is a port exposed on a public URL.
type HostedPort struct {
	Port        int    `json:"port"`
	Public      bool   `json:"public"`
	Localhost   bool   `json:"localhost"`
	Title       string `json:"title,omitempty"`
	Protocol    string `json:"protocol"` // http | tcp | udp
	RawEndpoint string `json:"rawEndpoint,omitempty"`
	Hidden      bool   `json:"hidden,omitempty"`
}

// Sandbox is the persisted state of one sandbox.
type Sandbox struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	OrgID        string            `json:"orgId"`
	CreatedByID  string            `json:"createdById"`
	CreatedBy    string            `json:"createdBy"` // login
	APIKeyID     string            `json:"apiKeyId,omitempty"`
	State        api.SandboxState  `json:"state"`
	Error        *string           `json:"error,omitempty"`
	Labels       map[string]string `json:"labels"`
	Health       string            `json:"health"`
	HealthReason *string           `json:"healthReason,omitempty"`
	DegradedAt   *time.Time        `json:"degradedAt,omitempty"`
	Hydrated     bool              `json:"hydrated"`
	HydratedAt   *time.Time        `json:"hydratedAt,omitempty"`
	Type         string            `json:"type"`
	Image        string            `json:"image"`
	Node         string            `json:"node"`
	Provider     string            `json:"provider"`
	Subdomain    string            `json:"subdomain"`
	IP           *string           `json:"ip,omitempty"`
	IPv6         *string           `json:"ipv6,omitempty"`
	SSHEndpoint  *string           `json:"sshEndpoint,omitempty"`
	CreatedAt    time.Time         `json:"createdAt"`
	UpdatedAt    time.Time         `json:"updatedAt"`
	StartedAt    *time.Time        `json:"startedAt,omitempty"`
	StoppedAt    *time.Time        `json:"stoppedAt,omitempty"`
	// WarmUntil: the paused machine is kept until then (quick resume keeps memory).
	WarmUntil     *time.Time `json:"warmUntil,omitempty"`
	ArchiveAfter  *time.Time `json:"archiveAfter,omitempty"`
	TTLSeconds    *int       `json:"ttlSeconds,omitempty"` // nil = never auto-stop
	DataExpiredAt *time.Time `json:"dataExpiredAt,omitempty"`
	Snapshots     bool       `json:"snapshots"`
	Monitoring    bool       `json:"monitoring"`
	// NetworkRequest is the sandbox-level policy (nil = follow the environment).
	NetworkRequest *api.NetworkPolicyRequest `json:"networkRequest,omitempty"`
	Network        api.NetworkPolicy         `json:"network"`
	// SourceSnapshot is the driver snapshot ref to boot from (latest snapshot).
	SourceSnapshot      string       `json:"sourceSnapshot,omitempty"`
	SnapshotCompletedAt *time.Time   `json:"snapshotCompletedAt,omitempty"`
	EnvironmentID       *string      `json:"environmentId,omitempty"`
	EnvironmentVersion  int          `json:"environmentVersion,omitempty"`
	NoEnv               bool         `json:"noEnv,omitempty"`
	ForkedFrom          *string      `json:"forkedFrom,omitempty"`
	FromSnapshot        *string      `json:"fromSnapshot,omitempty"`
	Visibility          string       `json:"visibility"` // private | shared
	HostedPorts         []HostedPort `json:"hostedPorts,omitempty"`
	// Secrets sealed with the master key (base64 of AES-GCM).
	AgentTokenSealed string     `json:"agentTokenSealed"`
	EnvSealed        string     `json:"envSealed,omitempty"`   // request env (JSON map)
	FilesSealed      string     `json:"filesSealed,omitempty"` // request files (JSON []api.FileSpec)
	SetupScript      string     `json:"setupScript,omitempty"`
	BoundKeyID       string     `json:"boundKeyId,omitempty"`
	BoundKeySealed   string     `json:"boundKeySealed,omitempty"`
	ConfigGeneration int64      `json:"configGeneration"`
	SSHKeys          []string   `json:"sshKeys,omitempty"`
	DesktopStarted   bool       `json:"desktopStarted,omitempty"`
	AIBlocked        bool       `json:"aiBlocked,omitempty"`
	Deleted          bool       `json:"deleted"`
	DeletedAt        *time.Time `json:"deletedAt,omitempty"`
	// LastStopID is the id of the last stop operation.
	LastStop *api.Operation `json:"lastStop,omitempty"`
}

// Snapshot is a driver snapshot of a sandbox disk.
type Snapshot struct {
	ID         string    `json:"id"` // snap_...
	Ref        string    `json:"ref"`
	SandboxID  string    `json:"sandboxId"`
	OrgID      string    `json:"orgId"`
	Kind       string    `json:"kind"`
	Generation int64     `json:"generation"`
	CreatedAt  time.Time `json:"createdAt"`
	SizeBytes  int64     `json:"sizeBytes"`
}

type SavedSnapshot struct {
	ID              string    `json:"id"`
	OrgID           string    `json:"orgId"`
	Name            string    `json:"name"`
	Status          string    `json:"status"`
	Error           string    `json:"error,omitempty"`
	SourceSandboxID string    `json:"sourceSandboxId"`
	SnapshotID      string    `json:"snapshotId"`
	Ref             string    `json:"ref"` // driver ref of the durable copy
	Type            string    `json:"type"`
	Image           string    `json:"image"`
	Node            string    `json:"node"`
	SizeBytes       int64     `json:"sizeBytes"`
	CreatedAt       time.Time `json:"createdAt"`
	SharedFrom      string    `json:"sharedFrom,omitempty"`
}

type Share struct {
	ID         string     `json:"id"`
	SavedID    string     `json:"savedId"`
	CodeHash   string     `json:"codeHash"`
	CodePrefix string     `json:"codePrefix"`
	Status     string     `json:"status"`
	UseCount   int        `json:"useCount"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// Environment keeps the current settings; Secrets are sealed.
type Environment struct {
	ID                     string                    `json:"id"`
	OrgID                  string                    `json:"orgId"`
	Name                   string                    `json:"name"`
	IsDefault              bool                      `json:"isDefault"`
	LatestVersionID        string                    `json:"latestVersionId"`
	LatestVersionNumber    int                       `json:"latestVersionNumber"`
	SafeForThirdParties    bool                      `json:"safeForThirdParties"`
	PassGithub             bool                      `json:"passGithub"`
	PassSecrets            bool                      `json:"passSecrets"`
	PassSandboxCredentials bool                      `json:"passSandboxCredentials"`
	PassAgentsCredentials  bool                      `json:"passAgentsCredentials"`
	CredentialProfileID    *string                   `json:"credentialProfileId,omitempty"`
	ProxyAICredentials     bool                      `json:"proxyAiCredentials"`
	Network                *api.NetworkPolicyRequest `json:"network,omitempty"`
	EnvContentsSealed      string                    `json:"envContentsSealed,omitempty"`
	SecretFilesSealed      string                    `json:"secretFilesSealed,omitempty"`
	Repositories           []api.EnvRepository       `json:"repositories,omitempty"`
	SetupScript            string                    `json:"setupScript,omitempty"`
	Harness                *api.HarnessCustomization `json:"harness,omitempty"`
	CreatedAt              time.Time                 `json:"createdAt"`
	UpdatedAt              time.Time                 `json:"updatedAt"`
}

type EnvVersion struct {
	ID        string      `json:"id"`
	EnvID     string      `json:"envId"`
	Number    int         `json:"number"`
	CreatedAt time.Time   `json:"createdAt"`
	Snapshot  Environment `json:"snapshot"`
}

type Webhook struct {
	ID           string    `json:"id"`
	OrgID        string    `json:"orgId"`
	Name         *string   `json:"name,omitempty"`
	URL          string    `json:"url"`
	Events       []string  `json:"events"`
	SecretSealed string    `json:"secretSealed"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type Delivery struct {
	ID         string    `json:"id"`
	WebhookID  string    `json:"webhookId"`
	Event      string    `json:"event"`
	Body       string    `json:"body"`
	Status     string    `json:"status"` // pending | delivered | failed
	Attempts   int       `json:"attempts"`
	LastError  string    `json:"lastError,omitempty"`
	LastStatus int       `json:"lastStatus,omitempty"`
	NextAt     time.Time `json:"nextAt"`
	CreatedAt  time.Time `json:"createdAt"`
}

type Telemetry struct {
	OrgID         string     `json:"orgId"`
	Endpoint      string     `json:"endpoint"`
	HeadersSealed string     `json:"headersSealed,omitempty"`
	HeaderNames   []string   `json:"headerNames"`
	LastExportAt  *time.Time `json:"lastExportAt,omitempty"`
	LastError     string     `json:"lastError,omitempty"`
	LastStatus    *int       `json:"lastStatus,omitempty"`
	LastErrorAt   *time.Time `json:"lastErrorAt,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
}

type AgentAuth struct {
	ID        string `json:"id"`
	ClaimCode string `json:"claimCode"`
	PollHash  string `json:"pollHash"`
	AgentName string `json:"agentName"`
	Status    string `json:"status"` // pending | claimed | delivered
	ClaimedBy string `json:"claimedBy,omitempty"`
	// SecretSealed holds the API key created on claim until the agent polls it once.
	SecretSealed string    `json:"secretSealed,omitempty"`
	ExpiresAt    time.Time `json:"expiresAt"`
	CreatedAt    time.Time `json:"createdAt"`
}

// Deletion wraps api.DeletionOperation with the org that requested it.
type Deletion struct {
	api.DeletionOperation
	OrgID string `json:"orgId"`
	Error string `json:"error,omitempty"`
}

// UsageInterval is one metered run of a sandbox machine.
type UsageInterval struct {
	SandboxID string
	OrgID     string
	Type      string
	Price     float64 // per hour
	Start     time.Time
	End       *time.Time
}

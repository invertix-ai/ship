package api

import (
	"encoding/json"
	"strings"
	"time"
)

// ---------- Ship CI (GitHub Actions runners on sandboxes) ----------
// GET  /ci?account=&repo=&state=all|active|failed&limit=   -> CIOverview
// POST /ci/connect {org, account, orgApp, token, repo}      -> CIConnectResponse
// POST /ci/public  {account, allow, users, dryRun, org}     -> CIPublicResponse
// GET  /ci/jobs/{jobId}                                     -> CIJobResponse
// GET  /ci/jobs/{jobId}/logs                                -> CILogResponse
// POST /ci/github/webhook (GitHub -> shipd, HMAC verified); GET /ci/github/setup (App install callback)

// CI job states.
const (
	CIQueued    = "queued"
	CIRunning   = "running"
	CISuccess   = "success"
	CIFailure   = "failure"
	CICancelled = "cancelled"
	CISkipped   = "skipped"
	CIFailed    = "failed" // Ship could not run it (sandbox or runner error)
	CIRefused   = "refused"
)

type CIJob struct {
	ID           string     `json:"id"`
	Repo         string     `json:"repo"` // owner/name
	RunID        string     `json:"runId"`
	JobName      string     `json:"jobName"`
	WorkflowName *string    `json:"workflowName"`
	HeadBranch   *string    `json:"headBranch"`
	HeadSHA      *string    `json:"headSha"`
	HTMLURL      *string    `json:"htmlUrl"`
	Label        string     `json:"label"`
	MachineClass string     `json:"machineClass"` // small | default | large | xlarge
	State        string     `json:"state"`
	Error        *string    `json:"error"`
	SandboxID    *string    `json:"sandboxId"`
	SandboxState *string    `json:"sandboxState"` // live | busy | kept | deleted
	QueuedAt     time.Time  `json:"queuedAt"`
	RunStartedAt *time.Time `json:"runStartedAt"`
	FinishedAt   *time.Time `json:"finishedAt"`
	WaitSeconds  *float64   `json:"waitSeconds"`
	RunSeconds   *float64   `json:"runSeconds"`
	CostDollars  *float64   `json:"costDollars"`
}

type CISetupStep struct {
	ID     string `json:"id"` // install | repositories | workflow | first-pass
	Title  string `json:"title"`
	Done   bool   `json:"done"`
	Detail string `json:"detail,omitempty"`
}

type CIProblem struct {
	JobID   string    `json:"jobId"`
	Repo    string    `json:"repo"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
	Count   int       `json:"count"`
}

type CISetup struct {
	Complete bool          `json:"complete"`
	Next     *string       `json:"next"`
	Steps    []CISetupStep `json:"steps"`
	Problems []CIProblem   `json:"problems"`
}

type CIRepository struct {
	FullName  string     `json:"fullName"`
	Private   bool       `json:"private"`
	HTMLURL   string     `json:"htmlUrl"`
	Status    string     `json:"status"` // ready | public-off | public-users
	Jobs7d    int        `json:"jobs7d"`
	LastState *string    `json:"lastState"`
	LastAt    *time.Time `json:"lastAt"`
	LastError *string    `json:"lastError"`
}

type CIInstallation struct {
	ID               string         `json:"id"`
	AccountLogin     string         `json:"accountLogin"`
	AccountType      string         `json:"accountType"` // Organization | User
	TeamID           *string        `json:"teamId"`
	AllowPublicRepos bool           `json:"allowPublicRepos"`
	PublicRepoUsers  []string       `json:"publicRepoUsers"`
	ManageURL        string         `json:"manageUrl"`
	Repositories     []CIRepository `json:"repositories"`
}

type CIFilter struct {
	Account *string `json:"account"`
	Repo    *string `json:"repo"`
	State   string  `json:"state"` // all | active | failed
}

type CICounts struct {
	All    int `json:"all"`
	Active int `json:"active"`
	Failed int `json:"failed"`
}

type CIDay struct {
	Day     string `json:"day"`
	Success int    `json:"success"`
	Failure int    `json:"failure"`
	Other   int    `json:"other"`
}

type CIStats struct {
	Jobs              int      `json:"jobs"`
	Running           int      `json:"running"`
	SuccessRate       *float64 `json:"successRate"`
	MedianWaitSeconds *float64 `json:"medianWaitSeconds"`
	MedianRunSeconds  *float64 `json:"medianRunSeconds"`
	CostDollars       float64  `json:"costDollars"`
	PerDay            []CIDay  `json:"perDay"`
}

type CIOverview struct {
	Envelope                       // ci.overview
	Setup         CISetup          `json:"setup"`
	Installations []CIInstallation `json:"installations"`
	Filter        CIFilter         `json:"filter"`
	Counts        CICounts         `json:"counts"`
	Stats         CIStats          `json:"stats"` // last 7 days
	Jobs          []CIJob          `json:"jobs"`
}

// CIConnectRequest: without Token, returns the GitHub App install URL. With Token (a
// fine-grained PAT with Administration and Webhooks write on Repo), connects that one repo.
type CIConnectRequest struct {
	Org     string `json:"org,omitempty"`
	Account string `json:"account,omitempty"`
	OrgApp  bool   `json:"orgApp,omitempty"`
	Token   string `json:"token,omitempty"`
	Repo    string `json:"repo,omitempty"` // owner/name, with Token
}

type CIConnectResponse struct {
	Envelope                     // ci.connect
	InstallURL   string          `json:"installUrl,omitempty"`
	Installation *CIInstallation `json:"installation,omitempty"`
}

// CIPublicRequest.Users accepts a list or a comma separated string ("me, @a-teammate").
type CIPublicRequest struct {
	Account string     `json:"account"`
	Allow   *bool      `json:"allow,omitempty"` // nil: only show the setting
	Users   CIUserList `json:"users,omitempty"`
	DryRun  bool       `json:"dryRun,omitempty"`
	Org     string     `json:"org,omitempty"`
}

type CIUserList []string

func (l *CIUserList) UnmarshalJSON(b []byte) error {
	var list []string
	if err := json.Unmarshal(b, &list); err == nil {
		*l = cleanLogins(list)
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	*l = cleanLogins(strings.Split(s, ","))
	return nil
}

func cleanLogins(in []string) []string {
	out := []string{}
	for _, x := range in {
		x = strings.TrimPrefix(strings.TrimSpace(x), "@")
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

type CIPublicUser struct {
	Login     string  `json:"login"`
	AvatarURL *string `json:"avatarUrl"`
}

type CIPublicResponse struct {
	Envelope                        // ci.public
	AllowPublicRepos bool           `json:"allowPublicRepos"`
	PublicRepoUsers  []CIPublicUser `json:"publicRepoUsers"`
}

type CIJobResponse struct {
	Envelope       // ci.job
	Job      CIJob `json:"job"`
}

type CILogResponse struct {
	Envelope        // ci.log
	Log      string `json:"log"`
}

// ---------- Sign in with Ship (OAuth 2.1) ----------
// GET  /oauth/authorize, POST /oauth/authorize (consent), POST /oauth/token, POST /oauth/revoke,
// POST /oauth/register (RFC 7591), GET /.well-known/oauth-authorization-server (RFC 8414),
// GET /.well-known/oauth-protected-resource[/mcp] (RFC 9728).
// Management (browser session): GET/POST /oauth-apps, PUT/DELETE /oauth-apps/{id},
// POST /oauth-apps/{id}/secret, GET /oauth-connections, DELETE /oauth-connections/{clientId}.

type OAuthApp struct {
	ClientID     string    `json:"clientId"` // shipapp_...
	Name         string    `json:"name"`
	RedirectURIs []string  `json:"redirectUris"`
	Public       bool      `json:"public"` // no secret (device / native / dynamic MCP clients)
	Dynamic      bool      `json:"dynamic"`
	OwnerID      *string   `json:"ownerId"`
	CreatedAt    time.Time `json:"createdAt"`
}

type CreateOAuthAppRequest struct {
	Name         string   `json:"name"`
	RedirectURIs []string `json:"redirectUris"`
	NoSecret     bool     `json:"noSecret,omitempty"`
}

type UpdateOAuthAppRequest struct {
	Name         *string  `json:"name,omitempty"`
	RedirectURIs []string `json:"redirectUris,omitempty"`
}

type OAuthAppResponse struct {
	Envelope              // oauth_app.created | oauth_app.info | oauth_app.secret
	App          OAuthApp `json:"app"`
	ClientSecret string   `json:"clientSecret,omitempty"` // shown once
}

type OAuthAppList struct {
	Envelope            // oauth_app.list
	Apps     []OAuthApp `json:"apps"`
}

type OAuthConnection struct {
	ClientID   string     `json:"clientId"`
	AppName    string     `json:"appName"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

type OAuthConnectionList struct {
	Envelope                      // oauth_connection.list
	Connections []OAuthConnection `json:"connections"`
}

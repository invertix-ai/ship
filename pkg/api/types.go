// Package api holds the public REST API types of Ship (base path /api/v1).
//
// Every JSON response carries `ok` and `type` (see Envelope). Field names are camelCase and
// follow boat.dev's v1 API where practical. Handlers embed Envelope in the response struct.
package api

import "time"

const BasePath = "/api/v1"

// Envelope is embedded in every response.
type Envelope struct {
	OK   bool   `json:"ok"`
	Type string `json:"type"`
}

// ErrorBody is the body of every non-2xx response.
type ErrorBody struct {
	OK        bool        `json:"ok"`   // false
	Type      string      `json:"type"` // "error"
	Status    int         `json:"status"`
	Code      string      `json:"code"`
	Message   string      `json:"message"`
	Error     ErrorDetail `json:"error"`
	RequestID string      `json:"requestId,omitempty"`
	// RetryAfterSeconds is set on 429 and 503.
	RetryAfterSeconds int `json:"retryAfterSeconds,omitempty"`
}

type ErrorDetail struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Status  int            `json:"status"`
	Details map[string]any `json:"details,omitempty"`
}

type PageInfo struct {
	NextCursor *string `json:"nextCursor"`
	HasMore    bool    `json:"hasMore"`
	Limit      int     `json:"limit"`
}

// ---------- Sandboxes ----------

// SandboxState: provisioning, provisioned, cloning -> ready, idle, running (live) ->
// archiving -> archived. A stopped sandbox is in state "archived" (there is no "stopped"
// state): wait for archived after POST /sandboxes/{id}/stop.
type SandboxState string

const (
	StateProvisioning SandboxState = "provisioning"
	StateProvisioned  SandboxState = "provisioned"
	StateCloning      SandboxState = "cloning"
	StateReady        SandboxState = "ready"
	StateIdle         SandboxState = "idle"
	StateRunning      SandboxState = "running" // an integrated agent prompt runs
	StateArchiving    SandboxState = "archiving"
	StateArchived     SandboxState = "archived" // stopped
	StateError        SandboxState = "error"
)

// Live reports whether the sandbox has a machine that accepts commands.
func (s SandboxState) Live() bool { return s == StateReady || s == StateIdle || s == StateRunning }

// Machine sizes.
const (
	TypeSmall   = "small"
	TypeDefault = "default"
	TypeLarge   = "large"
	TypeXLarge  = "xlarge"
)

type Sandbox struct {
	ID                  string            `json:"id"`
	Name                string            `json:"name"`
	State               SandboxState      `json:"state"`
	Error               *string           `json:"error"`
	Labels              map[string]string `json:"labels"`
	Health              string            `json:"health"` // ok | degraded
	HealthReason        *string           `json:"healthReason"`
	DegradedSince       *time.Time        `json:"degradedSince"`
	Hydrated            bool              `json:"hydrated"`
	HydratedAt          *time.Time        `json:"hydratedAt"`
	Type                string            `json:"type"`
	VCPU                int               `json:"vcpu"`
	MemoryGB            int               `json:"memoryGB"`
	DiskGB              int               `json:"diskGB"`
	BillingMultiplier   float64           `json:"billingMultiplier"`
	MachineProvider     string            `json:"machineProvider"` // driver name: cloudhypervisor | docker
	Node                string            `json:"node,omitempty"`
	Subdomain           string            `json:"subdomain"`
	URL                 *string           `json:"url"` // dashboard URL of the sandbox
	IP                  *string           `json:"ip"`  // private IPv4; null unless the caller can exec in the sandbox
	IPv6                *string           `json:"ipv6,omitempty"`
	SSHEndpoint         *string           `json:"sshEndpoint"` // host:port when reachable directly
	CreatedAt           time.Time         `json:"createdAt"`
	UpdatedAt           time.Time         `json:"updatedAt"`
	StoppedAt           *time.Time        `json:"stoppedAt"`
	ArchiveAfter        *time.Time        `json:"archiveAfter"` // auto-stop deadline
	TTLSeconds          *int              `json:"ttlSeconds"`
	DataExpiredAt       *time.Time        `json:"dataExpiredAt"`
	DesktopAvailable    bool              `json:"desktopAvailable"`
	DesktopURL          *string           `json:"desktopUrl"`
	Snapshots           bool              `json:"snapshots"`  // snapshots on
	Monitoring          bool              `json:"monitoring"` // monitoring on
	Network             NetworkPolicy     `json:"network"`
	SnapshotAvailable   bool              `json:"snapshotAvailable"`
	SnapshotCompletedAt *time.Time        `json:"snapshotCompletedAt"`
	EnvironmentID       *string           `json:"environmentId"`
	EnvironmentVersion  int               `json:"environmentVersion,omitempty"`
	ForkedFrom          *string           `json:"forkedFrom,omitempty"`
	FromSnapshot        *string           `json:"fromSnapshot,omitempty"` // saved snapshot name it started from
	Team                *TeamRef          `json:"team,omitempty"`
	CreatedBy           *string           `json:"createdBy"`
	CreatedByID         *string           `json:"createdById"`
	Access              string            `json:"access"`     // owner | use | view
	Visibility          string            `json:"visibility"` // private | shared
	HostedPorts         []HostedPort      `json:"hostedPorts,omitempty"`
	Cost                Cost              `json:"cost"`
}

type TeamRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Cost struct {
	Since   time.Time `json:"since"`
	Seconds int64     `json:"seconds"`
	Dollars float64   `json:"dollars"`
}

type FileSpec struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"` // utf8 (default) | base64
	Mode     string `json:"mode,omitempty"`     // octal, e.g. "0600"
}

type HostedPortSpec struct {
	Port      int    `json:"port"`
	Public    bool   `json:"public,omitempty"`
	Localhost bool   `json:"localhost,omitempty"`
	Title     string `json:"title,omitempty"`
}

// CreateSandboxRequest: POST /sandboxes. Header Idempotency-Key makes it safe to retry.
// TTLSeconds: absent = default (3600); explicit JSON null = never auto-stop.
type CreateSandboxRequest struct {
	Type        string                `json:"type,omitempty"`
	TTLSeconds  *int                  `json:"ttlSeconds,omitempty"`
	NoAutoStop  bool                  `json:"noAutoStop,omitempty"` // same as ttlSeconds: null
	Labels      map[string]string     `json:"labels,omitempty"`
	Env         map[string]string     `json:"env,omitempty"`
	Environment string                `json:"environment,omitempty"` // id or name
	NoEnv       bool                  `json:"noEnv,omitempty"`
	Snapshots   *bool                 `json:"snapshots,omitempty"`
	Monitoring  *bool                 `json:"monitoring,omitempty"`
	Network     *NetworkPolicyRequest `json:"network,omitempty"`
	FailFast    bool                  `json:"failFast,omitempty"`
	Count       int                   `json:"count,omitempty"` // create N copies (from must be set or base image)
	SetupScript string                `json:"setupScript,omitempty"`
	Name        string                `json:"name,omitempty"`
	Visibility  string                `json:"visibility,omitempty"`
	HostedPorts []HostedPortSpec      `json:"hostedPorts,omitempty"`
	Files       []FileSpec            `json:"files,omitempty"`
	Org         string                `json:"org,omitempty"`
	From        string                `json:"from,omitempty"`  // saved snapshot name or share code (shc_...)
	Image       string                `json:"image,omitempty"` // base image name; default "ubuntu-24.04"
}

// SandboxResponse: type sandbox.created | sandbox.info | sandbox.updated.
type SandboxResponse struct {
	Envelope
	Status     string    `json:"status,omitempty"` // provisioning | ready
	TTLSeconds *int      `json:"ttlSeconds,omitempty"`
	Sandbox    Sandbox   `json:"sandbox"`
	Sandboxes  []Sandbox `json:"sandboxes,omitempty"` // when count > 1
}

// GET /sandboxes?state=&name=&namePrefix=&label=k=v&limit=&cursor=&sort=&all=
type SandboxListResponse struct {
	Envelope              // sandbox.list
	Sandboxes   []Sandbox `json:"sandboxes"`
	PageInfo    PageInfo  `json:"pageInfo"`
	DeletedCost *Cost     `json:"deletedCost,omitempty"`
}

// PATCH /sandboxes/{id}
type UpdateSandboxRequest struct {
	Name       *string           `json:"name,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	TTLSeconds *int              `json:"ttlSeconds,omitempty"` // seconds from now; send noAutoStop to disable
	NoAutoStop *bool             `json:"noAutoStop,omitempty"`
	Subdomain  *string           `json:"subdomain,omitempty"`
}

// POST /sandboxes/{id}/stop
type StopRequest struct {
	Force bool `json:"force,omitempty"`
}

// POST /sandboxes/{id}/resume
type ResumeRequest struct {
	FailFast    bool              `json:"failFast,omitempty"`
	Type        string            `json:"type,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Environment string            `json:"environment,omitempty"`
	NoEnv       bool              `json:"noEnv,omitempty"`
	TTLSeconds  *int              `json:"ttlSeconds,omitempty"`
	NoAutoStop  bool              `json:"noAutoStop,omitempty"`
}

// POST /sandboxes/{id}/fork (Idempotency-Key supported)
type ForkRequest struct {
	Name        string                `json:"name,omitempty"`
	Labels      map[string]string     `json:"labels,omitempty"`
	FailFast    bool                  `json:"failFast,omitempty"`
	Monitoring  *bool                 `json:"monitoring,omitempty"`
	Network     *NetworkPolicyRequest `json:"network,omitempty"`
	Env         map[string]string     `json:"env,omitempty"`
	Environment string                `json:"environment,omitempty"`
	NoEnv       bool                  `json:"noEnv,omitempty"`
	Type        string                `json:"type,omitempty"`
	TTLSeconds  *int                  `json:"ttlSeconds,omitempty"`
	NoAutoStop  bool                  `json:"noAutoStop,omitempty"`
	Count       int                   `json:"count,omitempty"`
	// Cold forks boot from a disk snapshot even when the source runs. By default a running
	// source is forked live where the runtime supports it: memory, processes and open
	// programs are copied too.
	Cold bool `json:"cold,omitempty"`
}

type Operation struct {
	ID            string     `json:"id"`
	Status        string     `json:"status"` // pending | failing | completed | superseded
	RequestedAt   time.Time  `json:"requestedAt"`
	LastAttemptAt *time.Time `json:"lastAttemptAt"`
	Error         *string    `json:"error"`
	EndedAt       *time.Time `json:"endedAt"`
	Forced        bool       `json:"forced,omitempty"`
}

// LifecycleResponse: answer of stop/resume/fork/interrupt/recover.
// type: sandbox.stopping | sandbox.resuming | sandbox.forked | ...
type LifecycleResponse struct {
	Envelope
	ID        string     `json:"id"`                 // the sandbox acted on; for fork, the (first) new sandbox
	SourceID  string     `json:"sourceId,omitempty"` // fork: the sandbox it was forked from
	Status    string     `json:"status"`
	Sandbox   *Sandbox   `json:"sandbox"`
	Sandboxes []Sandbox  `json:"sandboxes,omitempty"`
	Forced    bool       `json:"forced,omitempty"`
	Operation *Operation `json:"operation"`
	StatusURL *string    `json:"statusUrl"`
}

// GET /sandboxes/{id}/stops/{stopId}
type StopStatusResponse struct {
	Envelope
	ID   string    `json:"id"`
	Stop Operation `json:"stop"`
}

// GET /sandboxes/{id}/usage?since=&until=
type SandboxUsageResponse struct {
	Envelope
	SandboxID         string    `json:"sandboxId"`
	SandboxType       string    `json:"sandboxType"`
	BillingMultiplier float64   `json:"billingMultiplier"`
	Since             time.Time `json:"since"`
	Until             time.Time `json:"until"`
	Seconds           int64     `json:"seconds"`
	Dollars           float64   `json:"dollars"`
	Running           bool      `json:"running"`
}

// DELETE /sandboxes/{id} requires header X-Ship-Confirm-Delete: <id>. Returns 202.
type DeletionOperation struct {
	ID           string     `json:"id"`
	Kind         string     `json:"kind"` // sandbox | snapshot | account
	TargetID     string     `json:"targetId"`
	Reason       string     `json:"reason"` // explicit | zdr | account | retention
	Status       string     `json:"status"` // pending | processing | blocked | completed
	Stage        string     `json:"stage,omitempty"`
	AttemptCount int        `json:"attemptCount"`
	RequestedAt  time.Time  `json:"requestedAt"`
	CompletedAt  *time.Time `json:"completedAt"`
}

type DeletionResponse struct {
	Envelope                       // deletion.operation | sandbox.deleting | snapshot.deleting
	Operation  *DeletionOperation  `json:"operation,omitempty"`
	Operations []DeletionOperation `json:"operations,omitempty"`
}

// ---------- Network policy ----------

type NetworkPolicy struct {
	Mode         string     `json:"mode"`    // open | deny | allow
	Allow        []string   `json:"allow"`   // domains (*.example.com ok), IPs, CIDRs
	Status       string     `json:"status"`  // enforced | pending | none
	Inbound      string     `json:"inbound"` // open | ship-only
	InboundAllow []string   `json:"inboundAllow"`
	APIBound     bool       `json:"apiBound"`
	Source       string     `json:"source"` // environment | sandbox | default | plan
	UpdatedAt    *time.Time `json:"updatedAt"`
}

// NetworkPolicyRequest: PUT /sandboxes/{id}/network. Mode "environment" = follow the environment.
type NetworkPolicyRequest struct {
	Mode            string   `json:"mode,omitempty"`
	Allow           []string `json:"allow,omitempty"`
	Inbound         string   `json:"inbound,omitempty"`
	InboundAllow    []string `json:"inboundAllow,omitempty"`
	InboundAllowAdd []string `json:"inboundAllowAdd,omitempty"`
}

type NetworkResponse struct {
	Envelope               // network.info | network.updated
	Network  NetworkPolicy `json:"network"`
	Access   struct {
		CanChange bool `json:"canChange"`
		Managed   bool `json:"managed"`
	} `json:"access"`
}

// ---------- Commands ----------

// POST /sandboxes/{id}/commands.
// sync (default): waits, returns CommandResult. timeoutSeconds default 30, max 600.
// stream: true -> NDJSON of CommandStreamEvent until "exit".
// detached: true -> DetachedCommand immediately; no time limit.
type CommandRequest struct {
	Command        string            `json:"command"` // run with bash -lc
	Cwd            string            `json:"cwd,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	User           string            `json:"user,omitempty"` // default "user"; "root" allowed
	Root           bool              `json:"root,omitempty"` // same as user: "root"
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
	Detached       bool              `json:"detached,omitempty"`
	Stream         bool              `json:"stream,omitempty"`
	Stdin          string            `json:"stdin,omitempty"`     // data written to stdin, then closed (unless keepStdin)
	KeepStdin      bool              `json:"keepStdin,omitempty"` // detached: keep stdin open for POST .../stdin
}

type CommandResult struct {
	Envelope                   // command.result
	Success         bool       `json:"success"`
	CommandID       string     `json:"commandId"`
	ExitCode        *int       `json:"exitCode"`
	Signal          *string    `json:"signal"`
	OOMKilled       bool       `json:"oomKilled"`
	Stdout          string     `json:"stdout"`
	Stderr          string     `json:"stderr"`
	StdoutTruncated bool       `json:"stdoutTruncated"`
	StderrTruncated bool       `json:"stderrTruncated"`
	TimedOut        bool       `json:"timedOut"`
	Cwd             string     `json:"cwd"`
	StartedAt       time.Time  `json:"startedAt"`
	FinishedAt      *time.Time `json:"finishedAt"`
}

type DetachedCommand struct {
	Envelope             // command.started
	Success    bool      `json:"success"`
	CommandID  string    `json:"commandId"`
	ProcessID  int       `json:"processId"`
	PID        int       `json:"pid"`
	Command    string    `json:"command"`
	Cwd        string    `json:"cwd"`
	StartedAt  time.Time `json:"startedAt"`
	LogPath    string    `json:"logPath"`
	ErrLogPath string    `json:"errLogPath"`
}

// CommandStreamEvent: NDJSON line of a streamed command or an attach stream
// (GET /sandboxes/{id}/commands/{processId}/stream?stdoutOffset=&stderrOffset=).
type CommandStreamEvent struct {
	Type         string  `json:"type"` // attached | stdout | stderr | heartbeat | exit | error
	ProcessID    int     `json:"processId,omitempty"`
	CommandID    string  `json:"commandId,omitempty"`
	Data         string  `json:"data,omitempty"`
	NextOffset   int64   `json:"nextOffset,omitempty"`
	StdoutOffset int64   `json:"stdoutOffset,omitempty"`
	StderrOffset int64   `json:"stderrOffset,omitempty"`
	Status       string  `json:"status,omitempty"` // running | exited | lost
	ExitCode     *int    `json:"exitCode,omitempty"`
	Signal       *string `json:"signal,omitempty"`
	TimedOut     bool    `json:"timedOut,omitempty"`
	Error        string  `json:"error,omitempty"`
	Message      string  `json:"message,omitempty"`
}

// GET /sandboxes/{id}/commands/{processId}?tailBytes=&stdoutOffset=&stderrOffset=
type CommandStatus struct {
	Envelope                    // command.status
	Success          bool       `json:"success"`
	ProcessID        int        `json:"processId"`
	PID              int        `json:"pid"`
	CommandID        string     `json:"commandId"`
	Status           string     `json:"status"` // running | exited | lost
	Running          bool       `json:"running"`
	ExitCode         *int       `json:"exitCode"`
	Signal           *string    `json:"signal"`
	OOMKilled        bool       `json:"oomKilled"`
	Command          string     `json:"command"`
	Cwd              string     `json:"cwd"`
	StartedAt        *time.Time `json:"startedAt"`
	FinishedAt       *time.Time `json:"finishedAt"`
	Stdout           string     `json:"stdout"`
	Stderr           string     `json:"stderr"`
	StdoutOffset     int64      `json:"stdoutOffset"`
	StderrOffset     int64      `json:"stderrOffset"`
	StdoutNextOffset int64      `json:"stdoutNextOffset"`
	StderrNextOffset int64      `json:"stderrNextOffset"`
	More             bool       `json:"more"`
	LogPath          string     `json:"logPath"`
	ErrLogPath       string     `json:"errLogPath"`
}

// POST /sandboxes/{id}/commands/{processId}/stdin  {data, encoding, close}
type StdinRequest struct {
	Data     string `json:"data"`
	Encoding string `json:"encoding,omitempty"`
	Close    bool   `json:"close,omitempty"`
}

// DELETE /sandboxes/{id}/commands/{processId}
type CommandStopped struct {
	Envelope                 // command.stopped
	ProcessID int            `json:"processId"`
	Running   bool           `json:"running"`
	Signaled  bool           `json:"signaled"`
	Command   *CommandRecord `json:"command"`
}

type CommandRecord struct {
	CommandID       string     `json:"commandId"`
	SandboxID       string     `json:"sandboxId"`
	Command         string     `json:"command"`
	Cwd             string     `json:"cwd"`
	Mode            string     `json:"mode"` // sync | stream | detached | process
	ProcessID       *int       `json:"processId"`
	Status          string     `json:"status"` // running | exited | timed_out | failed | killed | lost
	ExitCode        *int       `json:"exitCode"`
	Signal          *string    `json:"signal"`
	StdoutBytes     int64      `json:"stdoutBytes"`
	StderrBytes     int64      `json:"stderrBytes"`
	OutputTruncated bool       `json:"outputTruncated"`
	StartedAt       time.Time  `json:"startedAt"`
	FinishedAt      *time.Time `json:"finishedAt"`
}

// GET /sandboxes/{id}/command-history?mode=&q=&limit=&cursor=  (works when stopped too)
type CommandHistoryResponse struct {
	Envelope                   // command.list
	Commands   []CommandRecord `json:"commands"`
	NextCursor *string         `json:"nextCursor"`
}

type CommandRecordResponse struct {
	Envelope               // command.info
	Command  CommandRecord `json:"command"`
}

// GET /sandboxes/{id}/command-history/{commandId}/logs?stream=stdout|stderr&offset=&limit=&encoding=
type CommandLogs struct {
	Envelope          // command.logs
	CommandID  string `json:"commandId"`
	Stream     string `json:"stream"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"nextOffset"`
	Size       int64  `json:"size"`
	Encoding   string `json:"encoding"`
	Data       string `json:"data"`
	Done       bool   `json:"done"`
}

// GET /sandboxes/{id}/processes
type ProcessList struct {
	Envelope             // process.list
	Live      bool       `json:"live"`
	SampledAt *time.Time `json:"sampledAt"`
	Total     int        `json:"total"`
	Processes []Process  `json:"processes"`
}

type Process struct {
	PID        int       `json:"pid"`
	ParentPID  int       `json:"parentPid"`
	User       string    `json:"user"`
	CPUPercent float64   `json:"cpuPercent"`
	MemoryMB   float64   `json:"memoryMB"`
	StartedAt  time.Time `json:"startedAt"`
	Command    string    `json:"command"`
	CommandID  *string   `json:"commandId"`
}

// ---------- Files ----------
// GET    /sandboxes/{id}/files?path=&encoding=   -> FileContent (max 5 MiB, else 413 file_too_large)
// PUT    /sandboxes/{id}/files                   <- WriteFileRequest
// DELETE /sandboxes/{id}/files?path=&recursive=
// GET    /sandboxes/{id}/files/list?path=        -> FileList
// GET    /sandboxes/{id}/files/info?path=        -> FileInfoResponse
// GET    /sandboxes/{id}/files/search?path=&pattern=  (glob on names) -> FileSearch
// GET    /sandboxes/{id}/files/find?path=&pattern=&regex= (grep)      -> FileFind
// POST   /sandboxes/{id}/files/folder       {path, mode}
// POST   /sandboxes/{id}/files/move         {source, destination, overwrite}
// POST   /sandboxes/{id}/files/permissions  {path, mode}
// POST   /sandboxes/{id}/files/replace      {paths, pattern, newValue}
// POST   /sandboxes/{id}/files/download-url {path, ttlSeconds} -> SignedURL (GET, no auth needed)
// POST   /sandboxes/{id}/files/upload-url   {path, ttlSeconds} -> SignedURL (PUT raw body)
// GET    /sandboxes/{id}/artifacts?path=    raw bytes (a folder comes back as .tar)
// PUT    /sandboxes/{id}/artifacts?path=&extract=  raw body upload (extract=1: body is a tar)

type FileContent struct {
	Envelope        // file.content
	Success  bool   `json:"success"`
	Path     string `json:"path"`
	Encoding string `json:"encoding"`
	Size     int64  `json:"size"`
	Content  string `json:"content"`
}

type WriteFileRequest struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"`
	Mode     string `json:"mode,omitempty"`
}

type FileWritten struct {
	Envelope        // file.written
	Success  bool   `json:"success"`
	Path     string `json:"path"`
	Encoding string `json:"encoding"`
	Size     int64  `json:"size"`
}

type FileInfo struct {
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	IsDir      bool      `json:"isDir"`
	IsSymlink  bool      `json:"isSymlink"`
	Size       int64     `json:"size"`
	Mode       string    `json:"mode"` // e.g. "0644"
	ModifiedAt time.Time `json:"modifiedAt"`
}

type FileInfoResponse struct {
	Envelope      // file.info | folder.created | file.permissions_set
	Success  bool `json:"success"`
	FileInfo
}

type FileList struct {
	Envelope             // file.list
	Success   bool       `json:"success"`
	Path      string     `json:"path"`
	Files     []FileInfo `json:"files"`
	Truncated bool       `json:"truncated"`
}

type FileSearch struct {
	Envelope           // file.search
	Success   bool     `json:"success"`
	Files     []string `json:"files"`
	Truncated bool     `json:"truncated"`
	Errors    []string `json:"errors,omitempty"`
}

type FindMatch struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Content string `json:"content"`
}

type FileFind struct {
	Envelope              // file.find
	Success   bool        `json:"success"`
	Matches   []FindMatch `json:"matches"`
	Truncated bool        `json:"truncated"`
	Errors    []string    `json:"errors,omitempty"`
}

type PathRequest struct {
	Path string `json:"path"`
	Mode string `json:"mode,omitempty"`
}

type MoveRequest struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Overwrite   bool   `json:"overwrite,omitempty"`
}

type MoveResponse struct {
	Envelope           // file.moved
	Success     bool   `json:"success"`
	Path        string `json:"path"`
	Destination string `json:"destination"`
}

type ReplaceRequest struct {
	Paths    []string `json:"paths"`
	Pattern  string   `json:"pattern"` // literal text
	NewValue string   `json:"newValue"`
}

type ReplaceResult struct {
	File         string `json:"file"`
	Success      bool   `json:"success"`
	Replacements int    `json:"replacements"`
	Error        string `json:"error,omitempty"`
}

type ReplaceResponse struct {
	Envelope                 // file.replaced
	Success  bool            `json:"success"`
	Results  []ReplaceResult `json:"results"`
}

type SimpleResponse struct {
	Envelope
	Success bool   `json:"success"`
	Path    string `json:"path,omitempty"`
	ID      string `json:"id,omitempty"`
	Message string `json:"message,omitempty"`
}

type SignedURLRequest struct {
	Path       string `json:"path"`
	TTLSeconds int    `json:"ttlSeconds,omitempty"` // default 900, max 86400
}

type SignedURL struct {
	Envelope            // file.download_url | file.upload_url
	URL       string    `json:"url"`
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// ---------- Access: public URLs, desktop, SSH ----------

type HostedPort struct {
	Port        int     `json:"port"`
	URL         string  `json:"url"`     // includes ?_token= when protected
	BaseURL     string  `json:"baseUrl"` // without token
	Access      string  `json:"access"`  // private | public
	IsProtected bool    `json:"isProtected"`
	Localhost   bool    `json:"localhost"`
	Title       string  `json:"title,omitempty"`
	Protocol    string  `json:"protocol"`              // http | tcp | udp
	RawEndpoint *string `json:"rawEndpoint,omitempty"` // host:port for tcp/udp
}

// POST /sandboxes/{id}/host {port, public, localhost, title, protocol}
// GET  /sandboxes/{id}/host            -> HostListResponse
// DELETE /sandboxes/{id}/host/{port}   -> hide
type HostRequest struct {
	Port      int    `json:"port"`
	Public    bool   `json:"public,omitempty"`
	Localhost bool   `json:"localhost,omitempty"`
	Title     string `json:"title,omitempty"`
	Protocol  string `json:"protocol,omitempty"` // http (default) | tcp | udp
}

type HostResponse struct {
	Envelope      // host.exposed
	Success  bool `json:"success"`
	HostedPort
}

type HostListResponse struct {
	Envelope              // host.list
	Ports    []HostedPort `json:"ports"`
}

// POST /sandboxes/{id}/desktop?vnc=1  {publicAccess, browserOnly, chromeProfile, width, height}
type DesktopRequest struct {
	PublicAccess  bool   `json:"publicAccess,omitempty"`
	BrowserOnly   bool   `json:"browserOnly,omitempty"`
	ChromeProfile string `json:"chromeProfile,omitempty"`
	Width         int    `json:"width,omitempty"`
	Height        int    `json:"height,omitempty"`
	ViewOnly      bool   `json:"viewOnly,omitempty"`
}

type DesktopResponse struct {
	Envelope             // desktop.url
	Success      bool    `json:"success"`
	DesktopURL   *string `json:"desktopUrl"`
	VNCURL       *string `json:"vncUrl,omitempty"` // websocket URL for your own noVNC client
	IP           *string `json:"ip"`
	Mode         string  `json:"mode"` // desktop | browser
	Provisioning bool    `json:"provisioning"`
	Message      string  `json:"message,omitempty"`
}

// POST /sandboxes/{id}/sshkey {key}
type SSHKeyRequest struct {
	Key  string `json:"key"`
	User string `json:"user,omitempty"`
}

type SSHKeyResponse struct {
	Envelope            // ssh.key_added
	Success     bool    `json:"success"`
	MachineIP   *string `json:"machineIp"`
	SSHUser     string  `json:"sshUser"`
	SSHEndpoint *string `json:"sshEndpoint"` // direct host:port when available
	TunnelURL   string  `json:"tunnelUrl"`   // wss URL for `ship ssh-proxy` (works everywhere)
	HostKey     string  `json:"hostKey"`     // "ssh-ed25519 AAAA..."
}

// GET /sandboxes/{id}/ssh/tunnel   WebSocket; binary frames = raw TCP to sandbox port 22.
// GET /sandboxes/{id}/pty?cols=&rows=&cmd=   WebSocket terminal (binary = data, text JSON {"type":"resize","cols","rows"}).
// GET /sandboxes/{id}/forward?port=  WebSocket raw TCP to a port inside the sandbox.

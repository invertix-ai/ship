// Package agentapi defines the protocol between shipd and ship-agent (the guest agent).
//
// Transport: HTTP/1.1 over a stream (vsock port 1024 in VMs, TCP :7070 in containers).
// Every request carries "Authorization: Bearer <agent token>". The token is written to
// /etc/ship/agent-token by the driver before boot (or passed in SHIP_AGENT_TOKEN).
//
// Most request and response bodies reuse the public types in pkg/api so that shipd can pass
// them through unchanged. Endpoints (all under /v1):
//
//	GET    /v1/health                      -> Health
//	POST   /v1/configure                   <- Config            -> ConfigureResult
//	POST   /v1/exec                        <- api.CommandRequest -> api.CommandResult | NDJSON api.CommandStreamEvent | api.DetachedCommand
//	GET    /v1/processes/{pid}             ?tailBytes&stdoutOffset&stderrOffset -> api.CommandStatus
//	GET    /v1/processes/{pid}/stream      ?stdoutOffset&stderrOffset -> NDJSON api.CommandStreamEvent
//	POST   /v1/processes/{pid}/stdin       <- api.StdinRequest
//	POST   /v1/processes/{pid}/signal      <- {"signal":"TERM"}
//	DELETE /v1/processes/{pid}             -> api.CommandStopped (TERM, KILL after 5 s)
//	GET    /v1/history                     ?mode&q&limit&cursor -> api.CommandHistoryResponse
//	GET    /v1/history/{commandId}         -> api.CommandRecordResponse
//	GET    /v1/history/{commandId}/logs    ?stream&offset&limit&encoding -> api.CommandLogs
//	GET    /v1/ps                          -> api.ProcessList
//	GET    /v1/files ... (same query/body as the public files API, see pkg/api)
//	       /v1/files, /v1/files/list, /v1/files/info, /v1/files/search, /v1/files/find,
//	       /v1/files/folder, /v1/files/move, /v1/files/permissions, /v1/files/replace
//	GET    /v1/files/raw?path=             raw bytes; a directory is streamed as tar
//	PUT    /v1/files/raw?path=&mode=&extract=1  raw body (extract=1: body is a tar, extract into path)
//	GET    /v1/forward?port=&host=127.0.0.1   HTTP Upgrade "ship-tcp": raw TCP bridge after 101
//	GET    /v1/pty?cols&rows&cmd&user      HTTP Upgrade "ship-pty": stream of Frames (see below)
//	GET    /v1/ports                       -> Ports (listening TCP ports)
//	POST   /v1/sshkeys                     <- api.SSHKeyRequest -> SSHInfo
//	GET    /v1/sshkeys                     -> SSHInfo (host keys)
//	POST   /v1/sync                        flush filesystems (before a snapshot)
//	GET    /v1/metrics                     -> Metrics
//	POST   /v1/desktop/start               <- api.DesktopRequest -> DesktopInfo
//	GET    /v1/desktop/screenshot          -> image/png
//	POST   /v1/desktop/input               <- InputRequest (xdotool actions)
//	POST   /v1/desktop/record              <- {"action":"start"|"stop","path":...} -> {path}
//	POST   /v1/shutdown                    clean poweroff
//
// Errors use the public error body (api.ErrorBody) with codes such as not_found,
// invalid_path, file_too_large, process_not_found.
package agentapi

import "time"

const (
	VsockPort     = 1024
	TCPPort       = 7070
	TokenPath     = "/etc/ship/agent-token"
	ConfigPath    = "/etc/ship/config.json" // last applied Config
	StateDir      = "/var/lib/ship-agent"   // history, logs (inside the snapshot)
	DefaultUser   = "user"                  // uid 1000, passwordless sudo
	HomeDir       = "/home/user"
	UpgradePTY    = "ship-pty"
	UpgradeTCP    = "ship-tcp"
	MaxFileRead   = 5 << 20
	MaxSyncOutput = 1 << 20 // per stream, sync commands
)

type Health struct {
	OK               bool            `json:"ok"`
	Version          string          `json:"version"`
	BootID           string          `json:"bootId"`
	Uptime           float64         `json:"uptimeSeconds"`
	Hostname         string          `json:"hostname"`
	Ready            map[string]bool `json:"ready"` // agent, network, docker, desktop, setup
	Setup            *SetupStatus    `json:"setup,omitempty"`
	ConfigGeneration int64           `json:"configGeneration"`
}

type SetupStatus struct {
	State      string     `json:"state"` // pending | running | done | failed
	Error      string     `json:"error,omitempty"`
	LogPath    string     `json:"logPath"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// Config is pushed by shipd after boot and after resume/upgrade. Applying is idempotent;
// Generation increases on each change. RunSetup is honored once per Generation.
type Config struct {
	Generation           int64             `json:"generation"`
	SandboxID            string            `json:"sandboxId"`
	Hostname             string            `json:"hostname"`
	Network              *GuestNetwork     `json:"network,omitempty"` // VM drivers only
	Env                  map[string]string `json:"env"`               // written to /etc/ship/env and /etc/profile.d/ship.sh
	Files                []GuestFile       `json:"files"`             // secret files, harness config, etc.
	SSHAuthorizedKeys    []string          `json:"sshAuthorizedKeys"`
	Repos                []GuestRepo       `json:"repos"`
	SetupScript          string            `json:"setupScript"` // runs as user after repos, once per generation
	SetupBlocking        bool              `json:"setupBlocking"`
	RunSetup             bool              `json:"runSetup"`
	Hosts                map[string]string `json:"hosts"`                          // extra /etc/hosts entries (e.g. ship.internal)
	DesktopBackgroundPNG string            `json:"desktopBackgroundPng,omitempty"` // base64
	Timezone             string            `json:"timezone,omitempty"`
}

type GuestNetwork struct {
	Interface string   `json:"interface"` // usually eth0 / first non-lo
	IPv4CIDR  string   `json:"ipv4Cidr"`  // 10.88.0.2/30
	Gateway4  string   `json:"gateway4"`
	IPv6CIDR  string   `json:"ipv6Cidr,omitempty"`
	Gateway6  string   `json:"gateway6,omitempty"`
	DNS       []string `json:"dns"`
	MTU       int      `json:"mtu,omitempty"`
}

type GuestFile struct {
	Path    string `json:"path"`    // absolute; "~/" expands to /home/user
	Content string `json:"content"` // base64
	Mode    string `json:"mode"`    // "0600"
	Owner   string `json:"owner"`   // "user" (default) or "root"
}

type GuestRepo struct {
	CloneURL      string `json:"cloneUrl"` // https URL, may embed a token
	Path          string `json:"path"`
	Branch        string `json:"branch,omitempty"`
	SetupScript   string `json:"setupScript,omitempty"`
	SetupBlocking bool   `json:"setupBlocking,omitempty"`
}

type ConfigureResult struct {
	OK         bool   `json:"ok"`
	Generation int64  `json:"generation"`
	SetupState string `json:"setupState"`
}

// Frame is one message on the PTY upgrade stream: a 1-byte kind then a 4-byte big-endian
// length then payload. Kinds: 'd' data (both directions), 'r' resize (JSON {"cols","rows"}),
// 'x' exit (JSON {"exitCode"}).
const (
	FrameData   = 'd'
	FrameResize = 'r'
	FrameExit   = 'x'
)

type Ports struct {
	Ports []ListeningPort `json:"ports"`
}

type ListeningPort struct {
	Port    int    `json:"port"`
	Address string `json:"address"` // 0.0.0.0 | 127.0.0.1 | ::
	PID     int    `json:"pid,omitempty"`
	Process string `json:"process,omitempty"`
}

type SSHInfo struct {
	OK       bool     `json:"ok"`
	User     string   `json:"user"`
	HostKeys []string `json:"hostKeys"` // "ssh-ed25519 AAAA..."
}

type Metrics struct {
	CPUPercent    float64 `json:"cpuPercent"`
	LoadAvg1      float64 `json:"loadAvg1"`
	MemTotalMB    float64 `json:"memTotalMB"`
	MemUsedMB     float64 `json:"memUsedMB"`
	DiskTotalGB   float64 `json:"diskTotalGB"`
	DiskUsedGB    float64 `json:"diskUsedGB"`
	NetRxBytes    uint64  `json:"netRxBytes"`
	NetTxBytes    uint64  `json:"netTxBytes"`
	Processes     int     `json:"processes"`
	UptimeSeconds float64 `json:"uptimeSeconds"`
}

type DesktopInfo struct {
	OK        bool   `json:"ok"`
	Display   string `json:"display"`   // ":1"
	NoVNCPort int    `json:"novncPort"` // 6080 (serves /vnc.html and /websockify)
	VNCPort   int    `json:"vncPort"`   // 5901
	Mode      string `json:"mode"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Ready     bool   `json:"ready"`
}

// InputRequest drives the desktop (computer use).
type InputRequest struct {
	Actions []InputAction `json:"actions"`
}

type InputAction struct {
	Type   string `json:"type"` // move | click | double_click | right_click | drag | type | key | scroll | wait
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	ToX    int    `json:"toX,omitempty"`
	ToY    int    `json:"toY,omitempty"`
	Button int    `json:"button,omitempty"`
	Text   string `json:"text,omitempty"` // for type; for key: xdotool key spec, e.g. "ctrl+l"
	DeltaY int    `json:"deltaY,omitempty"`
	Ms     int    `json:"ms,omitempty"`
}

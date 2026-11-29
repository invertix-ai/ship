// Package runtime defines the machine driver interface used by shipd.
//
// A driver owns machines (VMs or containers), their disks, disk snapshots and the
// host-side network policy. Everything that happens inside a sandbox goes through the guest
// agent, which the driver only has to make dialable (DialAgent).
//
// Implementations: runtime/docker (development, macOS, CI) and runtime/cloudhypervisor
// (production on Linux with /dev/kvm). Drivers must be safe for concurrent use; calls for
// the same sandbox ID are serialized by the caller.
package runtime

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/invertix-ai/ship/pkg/api"
)

var (
	ErrNotFound    = errors.New("runtime: not found")
	ErrNoCapacity  = errors.New("runtime: no capacity") // maps to 503 no_ready_machine
	ErrNotRunning  = errors.New("runtime: machine not running")
	ErrUnsupported = errors.New("runtime: unsupported by this driver")
)

// Size is the hardware of one sandbox.
type Size struct {
	Name     string // small | default | large | xlarge
	VCPU     int
	MemoryMB int
	DiskGB   int
}

// Source is where a new disk comes from. Exactly one field is set.
type Source struct {
	Image    string // base image name, e.g. "ubuntu-24.04"
	Snapshot string // SnapshotRef.ID from this driver
	// Live is a LiveImage.ID (LiveForker drivers): start from the captured memory of a
	// running machine instead of booting. Snapshot is then the disk captured with it, and
	// is used for a normal boot when the live image is gone.
	Live string
}

// LiveImage is the memory, device state and disk of a running machine captured at one
// instant (LiveForker).
type LiveImage struct {
	ID       string
	Snapshot SnapshotRef // the disk at the same instant
}

// LiveForker is implemented by drivers that can copy a running machine with its memory
// (live fork). Start with Source.Live restores a copy and gives it the identity of the new
// spec (token, hostname, addresses) through the guest agent before returning.
// Prewarmer is implemented by drivers that can prepare fast starts of an image and size
// ahead of time (warm templates). Prewarm returns at once; the work runs in the background.
type Prewarmer interface {
	Prewarm(ctx context.Context, image string, size Size)
}

// CPUSampler is implemented by drivers that can report the host CPU time a machine has
// used (the CPU guard). It is measured on the host, so a guest cannot hide it. The counter
// may restart from zero when the machine restarts.
type CPUSampler interface {
	CPUTime(ctx context.Context, sandboxID string) (time.Duration, error)
}

type LiveForker interface {
	// CaptureLive pauses the machine briefly, captures memory and disk, and resumes it.
	CaptureLive(ctx context.Context, sandboxID string) (LiveImage, error)
	// ReleaseLive frees a capture once the copies started (they keep running).
	ReleaseLive(ctx context.Context, img LiveImage) error
}

type MachineSpec struct {
	SandboxID  string
	Size       Size
	Source     Source
	AgentToken string // written to agentapi.TokenPath inside the guest before boot
	Hostname   string
	Network    api.NetworkPolicy
	Labels     map[string]string
}

// Machine describes a running (or paused) machine.
type Machine struct {
	SandboxID   string
	State       string // running | paused | stopped
	IPv4        string // guest address reachable from the host, if any
	IPv6        string // public IPv6, if any
	SSHEndpoint string // host:port that reaches guest :22 directly, if any
	StartedAt   time.Time
	Size        Size
	// DiskReused is true when Start reused the sandbox's existing disk (fast resume).
	DiskReused bool
	// Live is true when Start restored the memory of a live capture (Source.Live).
	Live bool
	// Warm is true when Start copied a warm template instead of booting (Prewarmer).
	Warm bool
}

type SnapshotRef struct {
	ID        string // driver-specific, opaque to the caller (e.g. "tank/ship/sb/sb_x@auto-17..")
	SandboxID string
	Kind      string // auto | stop | saved | base
	CreatedAt time.Time
	SizeBytes int64
}

type Capabilities struct {
	MemoryKeep        bool   // Pause/Unpause keeps memory and processes
	NestedVirt        bool   // /dev/kvm inside sandboxes
	NetworkPolicy     string // enforced | best-effort | none
	DomainAllow       bool   // allow-lists by domain name
	PublicIPv6        bool
	RawPorts          bool // DNAT of raw tcp/udp ports
	PeriodicSnapshots bool // cheap enough to snapshot every minute
}

type Capacity struct {
	TotalVCPU, FreeVCPU         int
	TotalMemoryMB, FreeMemoryMB int
	TotalDiskGB, FreeDiskGB     int
	Machines                    int
}

// Driver is the node runtime. All methods take the sandbox ID as the stable key.
type Driver interface {
	Name() string
	Capabilities() Capabilities
	Capacity(ctx context.Context) (Capacity, error)

	// Start allocates a disk from spec.Source (or reuses the sandbox's existing disk when
	// spec.Source.Snapshot is that sandbox's latest snapshot and the disk is unchanged)
	// and boots the machine. It returns once the machine process runs; the caller waits
	// for the agent with DialAgent + /v1/health.
	Start(ctx context.Context, spec MachineSpec) (*Machine, error)

	// Inspect returns the machine of a sandbox, or ErrNotFound when none exists.
	Inspect(ctx context.Context, sandboxID string) (*Machine, error)

	// DialAgent opens a stream to the guest agent (vsock or TCP).
	DialAgent(ctx context.Context, sandboxID string) (net.Conn, error)

	// Snapshot captures the disk. kind "auto" may be crash consistent; "stop" is taken
	// by the caller after /v1/sync and Pause.
	Snapshot(ctx context.Context, sandboxID, kind string) (SnapshotRef, error)

	// Pause freezes the machine (memory kept); Unpause resumes it.
	Pause(ctx context.Context, sandboxID string) error
	Unpause(ctx context.Context, sandboxID string) error

	// Destroy removes the machine but keeps the disk and its snapshots.
	Destroy(ctx context.Context, sandboxID string) error

	// Restart hard-restarts the machine on the same disk (recover).
	Restart(ctx context.Context, sandboxID string) error

	// DeleteDisk removes the disk and every snapshot of the sandbox (not saved copies).
	DeleteDisk(ctx context.Context, sandboxID string) error

	// ListSnapshots lists snapshots of a sandbox, newest first.
	ListSnapshots(ctx context.Context, sandboxID string) ([]SnapshotRef, error)
	DeleteSnapshot(ctx context.Context, ref string) error

	// SaveSnapshot makes a durable copy of ref that is independent of the sandbox
	// (survives DeleteDisk), named name. Returns the new ref usable as Source.Snapshot.
	SaveSnapshot(ctx context.Context, ref, name string) (SnapshotRef, error)

	// SnapshotTree lists entries under root inside a snapshot (max entries).
	SnapshotTree(ctx context.Context, ref, root string, max int) ([]api.TreeEntry, bool, error)
	// SnapshotRead streams one file, or a directory as tar.
	SnapshotRead(ctx context.Context, ref, path string) (io.ReadCloser, bool /*isTar*/, error)

	// SetNetworkPolicy applies the policy on the host. Returns the status string
	// ("enforced", "pending" or "none").
	SetNetworkPolicy(ctx context.Context, sandboxID string, p api.NetworkPolicy) (string, error)

	// ExposeRawPort maps a public host port to a guest port (tcp|udp). Optional.
	ExposeRawPort(ctx context.Context, sandboxID string, guestPort int, proto string) (string /*host:port*/, error)
}

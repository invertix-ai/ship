package agents

import (
	"context"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Guest is the narrow slice of the guest agent client (internal/agentclient) that harness
// runs need. The server adapts its agentclient to this interface.
type Guest interface {
	// Exec starts a detached command (req.Detached and req.KeepStdin are set by the caller).
	Exec(ctx context.Context, req api.CommandRequest) (*api.DetachedCommand, error)
	// Stream attaches to a process output from saved byte offsets. It yields NDJSON
	// CommandStreamEvents (stdout, stderr, heartbeat, exit) until exit or ctx is done.
	Stream(ctx context.Context, pid int, stdoutOffset, stderrOffset int64) (CommandStream, error)
	// Stdin writes to (or closes) the stdin of a process started with KeepStdin.
	Stdin(ctx context.Context, pid int, req api.StdinRequest) error
	// Signal sends INT, TERM or KILL to the process group of pid.
	Signal(ctx context.Context, pid int, signal string) error
}

// CommandStream is an attach stream.
type CommandStream interface {
	Next() (api.CommandStreamEvent, error) // io.EOF after exit
	Close() error
}

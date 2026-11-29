package agents

import (
	"context"

	"github.com/invertix-ai/ship/internal/agentclient"
	"github.com/invertix-ai/ship/pkg/api"
)

// ClientGuest adapts *agentclient.Client to Guest.
type ClientGuest struct{ C *agentclient.Client }

func (g ClientGuest) Exec(ctx context.Context, req api.CommandRequest) (*api.DetachedCommand, error) {
	return g.C.ExecDetached(ctx, req)
}

func (g ClientGuest) Stream(ctx context.Context, pid int, stdoutOffset, stderrOffset int64) (CommandStream, error) {
	return g.C.Attach(ctx, pid, stdoutOffset, stderrOffset)
}

func (g ClientGuest) Stdin(ctx context.Context, pid int, req api.StdinRequest) error {
	return g.C.WriteStdin(ctx, pid, req)
}

func (g ClientGuest) Signal(ctx context.Context, pid int, sig string) error {
	return g.C.Signal(ctx, pid, sig)
}

var _ Guest = ClientGuest{}

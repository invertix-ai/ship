package client

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ExitTimedOut is the exit code RunCommand returns when the command hit its timeout.
const ExitTimedOut = 124

// WaitReady polls a sandbox until it accepts commands (ready, idle or running) and returns it.
// It fails when the sandbox goes to the error state or ctx ends.
func (c *Client) WaitReady(ctx context.Context, id string) (*api.Sandbox, error) {
	return c.WaitState(ctx, id, func(s api.SandboxState) bool { return s.Live() })
}

// WaitStopped polls until the sandbox is archived (stopped).
func (c *Client) WaitStopped(ctx context.Context, id string) (*api.Sandbox, error) {
	return c.WaitState(ctx, id, func(s api.SandboxState) bool { return s == api.StateArchived })
}

// WaitState polls until done(state) is true.
func (c *Client) WaitState(ctx context.Context, id string, done func(api.SandboxState) bool) (*api.Sandbox, error) {
	delay := 300 * time.Millisecond
	for {
		sb, err := c.GetSandbox(ctx, id)
		if err != nil {
			return nil, err
		}
		if done(sb.State) {
			return sb, nil
		}
		if sb.State == api.StateError {
			msg := "sandbox failed"
			if sb.Error != nil {
				msg = *sb.Error
			}
			return sb, &Error{Status: 409, Code: "sandbox_error", Message: msg}
		}
		select {
		case <-ctx.Done():
			return sb, ctx.Err()
		case <-time.After(delay):
		}
		if delay < 2*time.Second {
			delay = delay * 3 / 2
		}
	}
}

// RunResult is the outcome of RunCommandResult.
type RunResult struct {
	ProcessID int
	CommandID string
	ExitCode  int
	Signal    string
	TimedOut  bool
}

// RunCommand starts req detached and follows its output until it exits, writing stdout and
// stderr as they arrive (either may be nil). It survives dropped connections by reattaching
// from the last offsets. It returns the exit code (124 when req.TimeoutSeconds passed).
func (c *Client) RunCommand(ctx context.Context, id string, req *api.CommandRequest, stdout, stderr io.Writer) (int, error) {
	res, err := c.RunCommandResult(ctx, id, req, stdout, stderr)
	if res == nil {
		return -1, err
	}
	return res.ExitCode, err
}

// RunCommandResult is RunCommand with process details.
func (c *Client) RunCommandResult(ctx context.Context, id string, req *api.CommandRequest, stdout, stderr io.Writer) (*RunResult, error) {
	r := *req
	timeout := r.TimeoutSeconds
	r.TimeoutSeconds = 0
	d, err := c.ExecDetached(ctx, id, &r)
	if err != nil {
		return nil, err
	}
	actx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		defer cancel()
	}
	res, err := c.AttachUntilExit(actx, id, d.ProcessID, stdout, stderr)
	if res == nil {
		res = &RunResult{ProcessID: d.ProcessID, ExitCode: -1}
	}
	res.CommandID = firstNonEmpty(res.CommandID, d.CommandID)
	if timeout > 0 && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		kctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, _ = c.KillCommand(kctx, id, d.ProcessID)
		cancel()
		res.TimedOut, res.ExitCode = true, ExitTimedOut
		return res, nil
	}
	return res, err
}

// AttachUntilExit follows a detached command from its start until it exits.
func (c *Client) AttachUntilExit(ctx context.Context, id string, processID int, stdout, stderr io.Writer) (*RunResult, error) {
	res := &RunResult{ProcessID: processID, ExitCode: -1}
	var outOff, errOff int64
	failures := 0
	for {
		s, err := c.AttachCommand(ctx, id, processID, outOff, errOff)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			if e, ok := AsError(err); ok && e.Status < 500 && e.Status != 429 {
				return res, err
			}
			failures++
			if failures > 8 {
				return res, err
			}
			time.Sleep(time.Duration(failures) * 500 * time.Millisecond)
			continue
		}
		done, err := follow(s, res, &outOff, &errOff, stdout, stderr)
		s.Close()
		if done {
			return res, err
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		// The stream ended without an exit event: if the process is gone, read the rest
		// of its output from the status endpoint, else reattach.
		st, serr := c.CommandStatus(ctx, id, processID, &CommandStatusOptions{StdoutOffset: outOff, StderrOffset: errOff})
		if serr == nil && !st.Running {
			writeOut(stdout, st.Stdout)
			writeOut(stderr, st.Stderr)
			res.CommandID = st.CommandID
			if st.ExitCode != nil {
				res.ExitCode = *st.ExitCode
			}
			if st.Signal != nil {
				res.Signal = *st.Signal
			}
			if st.Status == "lost" {
				return res, &Error{Status: 410, Code: "command_lost", Message: "the command was lost (sandbox restarted?)"}
			}
			return res, nil
		}
		failures = 0
	}
}

// follow consumes one attach stream. It reports done=true when the exit event arrived.
func follow(s *Stream[api.CommandStreamEvent], res *RunResult, outOff, errOff *int64, stdout, stderr io.Writer) (bool, error) {
	for {
		ev, err := s.Next()
		if err != nil {
			return false, nil // EOF or a broken connection: the caller decides
		}
		switch ev.Type {
		case "attached":
			if ev.CommandID != "" {
				res.CommandID = ev.CommandID
			}
		case "stdout":
			writeOut(stdout, ev.Data)
			*outOff = advance(*outOff, ev)
		case "stderr":
			writeOut(stderr, ev.Data)
			*errOff = advance(*errOff, ev)
		case "exit":
			if ev.ExitCode != nil {
				res.ExitCode = *ev.ExitCode
			}
			if ev.Signal != nil {
				res.Signal = *ev.Signal
				if ev.ExitCode == nil {
					res.ExitCode = 128 + signalNumber(*ev.Signal)
				}
			}
			if ev.TimedOut {
				res.TimedOut, res.ExitCode = true, ExitTimedOut
			}
			if ev.Status == "lost" {
				return true, &Error{Status: 410, Code: "command_lost", Message: "the command was lost (sandbox restarted?)"}
			}
			return true, nil
		case "error":
			return true, &Error{Status: 500, Code: firstNonEmpty(ev.Error, "stream_error"), Message: firstNonEmpty(ev.Message, ev.Error)}
		}
	}
}

func advance(off int64, ev *api.CommandStreamEvent) int64 {
	if ev.NextOffset > 0 {
		return ev.NextOffset
	}
	return off + int64(len(ev.Data))
}

func writeOut(w io.Writer, s string) {
	if w != nil && s != "" {
		_, _ = io.WriteString(w, s)
	}
}

func signalNumber(sig string) int {
	switch sig {
	case "SIGHUP", "HUP":
		return 1
	case "SIGINT", "INT":
		return 2
	case "SIGQUIT", "QUIT":
		return 3
	case "SIGKILL", "KILL":
		return 9
	case "SIGSEGV", "SEGV":
		return 11
	case "SIGPIPE", "PIPE":
		return 13
	case "SIGTERM", "TERM":
		return 15
	}
	return 0
}

// ExitCodeOf returns the exit code of a sync CommandResult (124 on timeout, 128+n on signal).
func ExitCodeOf(r *api.CommandResult) int {
	switch {
	case r.TimedOut:
		return ExitTimedOut
	case r.ExitCode != nil:
		return *r.ExitCode
	case r.Signal != nil:
		return 128 + signalNumber(*r.Signal)
	}
	return -1
}

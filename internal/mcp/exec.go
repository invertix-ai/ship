package mcp

import (
	"bytes"
	"context"
	"errors"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

// maxOutput bounds the stdout/stderr returned to the model (the tail is kept).
const maxOutput = 32 * 1024

// tail keeps the last max bytes of s.
func tail(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	return "[... output truncated, showing the last part ...]\n" + s[len(s)-max:], true
}

type ExecIn struct {
	ID             string            `json:"id" jsonschema:"sandbox id"`
	Command        string            `json:"command" jsonschema:"shell command, run with bash -lc (pipes, &&, cd all work)"`
	Cwd            string            `json:"cwd,omitempty" jsonschema:"working directory, absolute or relative to /home/user. Default /home/user"`
	Env            map[string]string `json:"env,omitempty" jsonschema:"extra environment variables"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty" jsonschema:"stop the command after this many seconds (exit code 124). Default 120. Above 600 the command runs detached and is followed until it ends"`
	Root           bool              `json:"root,omitempty" jsonschema:"run as root instead of the user account (sudo also works)"`
	Stdin          string            `json:"stdin,omitempty" jsonschema:"data written to the command's stdin"`
}

type ExecOut struct {
	ExitCode        int    `json:"exitCode" jsonschema:"exit code; 124 = timed out"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	TimedOut        bool   `json:"timedOut,omitempty"`
	StdoutTruncated bool   `json:"stdoutTruncated,omitempty"`
	StderrTruncated bool   `json:"stderrTruncated,omitempty"`
	CommandID       string `json:"commandId,omitempty"`
}

type BackgroundOut struct {
	ProcessID int    `json:"processId" jsonschema:"pass to command_status, command_output and command_kill"`
	CommandID string `json:"commandId,omitempty"`
	LogPath   string `json:"logPath,omitempty" jsonschema:"stdout log file inside the sandbox"`
}

type ProcessIn struct {
	ID        string `json:"id" jsonschema:"sandbox id"`
	ProcessID int    `json:"processId" jsonschema:"processId from exec_background"`
}

type StatusOut struct {
	ProcessID int    `json:"processId"`
	Status    string `json:"status" jsonschema:"running, exited or lost"`
	Running   bool   `json:"running"`
	ExitCode  *int   `json:"exitCode,omitempty"`
	Signal    string `json:"signal,omitempty"`
	Command   string `json:"command,omitempty"`
	StartedAt string `json:"startedAt,omitempty"`
	EndedAt   string `json:"finishedAt,omitempty"`
}

type OutputIn struct {
	ID           string `json:"id" jsonschema:"sandbox id"`
	ProcessID    int    `json:"processId" jsonschema:"processId from exec_background"`
	TailBytes    int    `json:"tailBytes,omitempty" jsonschema:"only the last N bytes of each stream. Default 16384 when no offsets are given"`
	StdoutOffset int64  `json:"stdoutOffset,omitempty" jsonschema:"read stdout from this byte offset (use stdoutNextOffset of the previous call to get only new output)"`
	StderrOffset int64  `json:"stderrOffset,omitempty" jsonschema:"read stderr from this byte offset"`
}

type OutputOut struct {
	Status           string `json:"status"`
	Running          bool   `json:"running"`
	ExitCode         *int   `json:"exitCode,omitempty"`
	Stdout           string `json:"stdout"`
	Stderr           string `json:"stderr"`
	StdoutNextOffset int64  `json:"stdoutNextOffset"`
	StderrNextOffset int64  `json:"stderrNextOffset"`
	More             bool   `json:"more,omitempty" jsonschema:"more output is available past the next offsets"`
}

type KillOut struct {
	ProcessID int  `json:"processId"`
	Running   bool `json:"running"`
	Signaled  bool `json:"signaled"`
}

func (t *tools) addExecTools(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{Name: "exec", Description: "Run a shell command in a sandbox and wait for it to finish. Returns exit code, stdout and stderr (each trimmed to its last 32 KB). " +
		"Default timeout 120 s. For servers or very long jobs use exec_background instead."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ExecIn) (*sdk.CallToolResult, ExecOut, error) {
			if in.Command == "" {
				return nil, ExecOut{}, errors.New("command is required")
			}
			timeout := in.TimeoutSeconds
			if timeout <= 0 {
				timeout = 120
			}
			req := &api.CommandRequest{Command: in.Command, Cwd: in.Cwd, Env: in.Env, Stdin: in.Stdin, TimeoutSeconds: timeout}
			if in.Root {
				req.User = "root"
			}
			var out ExecOut
			if timeout <= 600 {
				res, err := t.c.Exec(ctx, in.ID, req)
				if err != nil {
					return nil, ExecOut{}, toolError(err)
				}
				out = ExecOut{ExitCode: client.ExitCodeOf(res), Stdout: res.Stdout, Stderr: res.Stderr, TimedOut: res.TimedOut,
					StdoutTruncated: res.StdoutTruncated, StderrTruncated: res.StderrTruncated, CommandID: res.CommandID}
			} else {
				var so, se bytes.Buffer
				res, err := t.c.RunCommandResult(ctx, in.ID, req, &so, &se)
				if err != nil {
					return nil, ExecOut{}, toolError(err)
				}
				out = ExecOut{ExitCode: res.ExitCode, Stdout: so.String(), Stderr: se.String(), TimedOut: res.TimedOut, CommandID: res.CommandID}
			}
			var tr bool
			out.Stdout, tr = tail(out.Stdout, maxOutput)
			out.StdoutTruncated = out.StdoutTruncated || tr
			out.Stderr, tr = tail(out.Stderr, maxOutput)
			out.StderrTruncated = out.StderrTruncated || tr
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "exec_background", Description: "Start a shell command in the background (dev servers, long builds, training jobs) and return its processId at once. " +
		"No time limit. Check it with command_status, read its output with command_output, stop it with command_kill."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ExecIn) (*sdk.CallToolResult, BackgroundOut, error) {
			if in.Command == "" {
				return nil, BackgroundOut{}, errors.New("command is required")
			}
			req := &api.CommandRequest{Command: in.Command, Cwd: in.Cwd, Env: in.Env, Stdin: in.Stdin}
			if in.Root {
				req.User = "root"
			}
			d, err := t.c.ExecDetached(ctx, in.ID, req)
			if err != nil {
				return nil, BackgroundOut{}, toolError(err)
			}
			return nil, BackgroundOut{ProcessID: d.ProcessID, CommandID: d.CommandID, LogPath: d.LogPath}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "command_status", Description: "Check whether a background command (from exec_background) is still running, and its exit code once it ended.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ProcessIn) (*sdk.CallToolResult, StatusOut, error) {
			st, err := t.c.CommandStatus(ctx, in.ID, in.ProcessID, &client.CommandStatusOptions{TailBytes: 1})
			if err != nil {
				return nil, StatusOut{}, toolError(err)
			}
			return nil, StatusOut{ProcessID: st.ProcessID, Status: st.Status, Running: st.Running, ExitCode: st.ExitCode, Signal: str(st.Signal),
				Command: st.Command, StartedAt: ts(st.StartedAt), EndedAt: ts(st.FinishedAt)}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "command_output", Description: "Read the output of a background command. By default returns the last 16 KB of stdout and stderr. " +
		"To follow new output, pass the stdoutNextOffset/stderrNextOffset of the previous call as stdoutOffset/stderrOffset.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *sdk.CallToolRequest, in OutputIn) (*sdk.CallToolResult, OutputOut, error) {
			o := &client.CommandStatusOptions{TailBytes: in.TailBytes, StdoutOffset: in.StdoutOffset, StderrOffset: in.StderrOffset}
			if o.TailBytes == 0 && o.StdoutOffset == 0 && o.StderrOffset == 0 {
				o.TailBytes = 16 * 1024
			}
			st, err := t.c.CommandStatus(ctx, in.ID, in.ProcessID, o)
			if err != nil {
				return nil, OutputOut{}, toolError(err)
			}
			so, t1 := tail(st.Stdout, maxOutput)
			se, t2 := tail(st.Stderr, maxOutput)
			return nil, OutputOut{Status: st.Status, Running: st.Running, ExitCode: st.ExitCode, Stdout: so, Stderr: se,
				StdoutNextOffset: st.StdoutNextOffset, StderrNextOffset: st.StderrNextOffset, More: st.More || t1 || t2}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "command_kill", Description: "Stop a background command and every process it started.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: true}},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ProcessIn) (*sdk.CallToolResult, KillOut, error) {
			res, err := t.c.KillCommand(ctx, in.ID, in.ProcessID)
			if err != nil {
				return nil, KillOut{}, toolError(err)
			}
			return nil, KillOut{ProcessID: in.ProcessID, Running: res.Running, Signaled: res.Signaled}, nil
		})
}

package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Exec runs a command and waits for it (sync mode, timeoutSeconds default 30, max 600).
func (c *Client) Exec(ctx context.Context, id string, req *api.CommandRequest) (*api.CommandResult, error) {
	r := *req
	r.Detached, r.Stream = false, false
	var out api.CommandResult
	return &out, c.do(ctx, &request{method: http.MethodPost, path: sbPath(id, "commands"), body: &r, noRetry: true}, &out)
}

// ExecDetached starts a command in the background and returns at once. No time limit.
func (c *Client) ExecDetached(ctx context.Context, id string, req *api.CommandRequest) (*api.DetachedCommand, error) {
	r := *req
	r.Detached, r.Stream = true, false
	var out api.DetachedCommand
	return &out, c.do(ctx, &request{method: http.MethodPost, path: sbPath(id, "commands"), body: &r, noRetry: true}, &out)
}

// ExecStream runs a command and streams its output as NDJSON events until "exit".
func (c *Client) ExecStream(ctx context.Context, id string, req *api.CommandRequest) (*Stream[api.CommandStreamEvent], error) {
	r := *req
	r.Stream, r.Detached = true, false
	resp, err := c.send(ctx, &request{method: http.MethodPost, path: sbPath(id, "commands"), body: &r, noRetry: true, accept: "application/x-ndjson"})
	if err != nil {
		return nil, err
	}
	return newStream[api.CommandStreamEvent](resp.Body), nil
}

// AttachCommand streams the output of a detached command from the given offsets
// (0, 0 = from its start) until it exits.
func (c *Client) AttachCommand(ctx context.Context, id string, processID int, stdoutOffset, stderrOffset int64) (*Stream[api.CommandStreamEvent], error) {
	q := query("stdoutOffset", fmt.Sprint(stdoutOffset), "stderrOffset", fmt.Sprint(stderrOffset))
	resp, err := c.send(ctx, &request{method: http.MethodGet, path: sbPath(id, "commands", fmt.Sprint(processID), "stream"), query: q, accept: "application/x-ndjson"})
	if err != nil {
		return nil, err
	}
	return newStream[api.CommandStreamEvent](resp.Body), nil
}

// CommandStatusOptions selects which output CommandStatus returns.
type CommandStatusOptions struct {
	TailBytes    int
	StdoutOffset int64
	StderrOffset int64
}

// CommandStatus returns the state and output of a detached command.
func (c *Client) CommandStatus(ctx context.Context, id string, processID int, o *CommandStatusOptions) (*api.CommandStatus, error) {
	if o == nil {
		o = &CommandStatusOptions{}
	}
	q := query("tailBytes", itoa(o.TailBytes), "stdoutOffset", i64(o.StdoutOffset), "stderrOffset", i64(o.StderrOffset))
	var out api.CommandStatus
	return &out, c.get(ctx, sbPath(id, "commands", fmt.Sprint(processID)), q, &out)
}

// WriteStdin writes to the stdin of a detached command started with KeepStdin.
func (c *Client) WriteStdin(ctx context.Context, id string, processID int, req *api.StdinRequest) error {
	return c.do(ctx, &request{method: http.MethodPost, path: sbPath(id, "commands", fmt.Sprint(processID), "stdin"), body: req, noRetry: true}, nil)
}

// KillCommand stops a detached command and every process it started.
func (c *Client) KillCommand(ctx context.Context, id string, processID int) (*api.CommandStopped, error) {
	var out api.CommandStopped
	return &out, c.del(ctx, sbPath(id, "commands", fmt.Sprint(processID)), nil, &out)
}

// HistoryOptions filters the command history.
type HistoryOptions struct {
	Mode   string // comma-separated: commands, process, sync, stream, detached
	Query  string
	Limit  int
	Cursor string
}

// CommandHistory lists past commands. It works on stopped sandboxes too.
func (c *Client) CommandHistory(ctx context.Context, id string, o *HistoryOptions) (*api.CommandHistoryResponse, error) {
	if o == nil {
		o = &HistoryOptions{}
	}
	q := query("mode", o.Mode, "q", o.Query, "limit", itoa(o.Limit), "cursor", o.Cursor)
	var out api.CommandHistoryResponse
	return &out, c.get(ctx, sbPath(id, "command-history"), q, &out)
}

// GetCommandRecord returns one entry of the history.
func (c *Client) GetCommandRecord(ctx context.Context, id, commandID string) (*api.CommandRecord, error) {
	var out api.CommandRecordResponse
	if err := c.get(ctx, sbPath(id, "command-history", esc(commandID)), nil, &out); err != nil {
		return nil, err
	}
	return &out.Command, nil
}

// LogsOptions selects a window of command logs.
type LogsOptions struct {
	Stream   string // stdout (default) | stderr
	Offset   int64
	Limit    int
	Encoding string // utf8 | base64
}

// CommandLogs reads stored output of a past command.
func (c *Client) CommandLogs(ctx context.Context, id, commandID string, o *LogsOptions) (*api.CommandLogs, error) {
	if o == nil {
		o = &LogsOptions{}
	}
	q := query("stream", o.Stream, "offset", i64(o.Offset), "limit", itoa(o.Limit), "encoding", o.Encoding)
	var out api.CommandLogs
	return &out, c.get(ctx, sbPath(id, "command-history", esc(commandID), "logs"), q, &out)
}

// Processes lists the processes of a sandbox (the last sample when stopped).
func (c *Client) Processes(ctx context.Context, id string) (*api.ProcessList, error) {
	var out api.ProcessList
	return &out, c.get(ctx, sbPath(id, "processes"), nil, &out)
}

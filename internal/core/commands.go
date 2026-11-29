package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/invertix-ai/ship/internal/agentclient"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/agentapi"
	"github.com/invertix-ai/ship/pkg/api"
)

// AgentError maps an agentclient error to a domain error (status and code pass through).
func AgentError(err error) error {
	if err == nil {
		return nil
	}
	var ae *agentclient.Error
	if errors.As(err, &ae) {
		code := ae.Code
		if code == "" {
			code = "agent_error"
		}
		return &Error{Status: ae.Status, Code: code, Message: ae.Message}
	}
	if e := AsError(err); e != nil {
		return e
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return upstreamError(http.StatusBadGateway, "agent_unreachable", "the sandbox agent did not answer", err)
}

// upstreamError logs err (it can hold internal addresses and paths: "dial tcp
// 10.0.3.7:7070: connection refused") and returns an API error with msg only.
func upstreamError(status int, code, msg string, err error) *Error {
	slog.Warn(msg, "code", code, "err", err)
	return Errf(status, code, "%s", msg)
}

// RecordCommand mirrors a command record into the store (best effort).
func (c *Core) RecordCommand(ctx context.Context, rec api.CommandRecord) {
	if rec.CommandID == "" {
		return
	}
	if err := c.st.PutCommand(context.WithoutCancel(ctx), &rec); err != nil {
		c.log.Warn("record command", "sandbox", rec.SandboxID, "err", err)
	}
}

// RecordResult mirrors a finished sync/stream command.
func (c *Core) RecordResult(ctx context.Context, sandboxID, mode string, req api.CommandRequest, r *api.CommandResult) {
	st := "exited"
	if r.TimedOut {
		st = "timed_out"
	} else if r.Signal != nil {
		st = "killed"
	}
	c.RecordCommand(ctx, api.CommandRecord{CommandID: r.CommandID, SandboxID: sandboxID, Command: req.Command, Cwd: r.Cwd,
		Mode: mode, Status: st, ExitCode: r.ExitCode, Signal: r.Signal, StdoutBytes: int64(len(r.Stdout)), StderrBytes: int64(len(r.Stderr)),
		OutputTruncated: r.StdoutTruncated || r.StderrTruncated, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt})
}

func (c *Core) RecordDetached(ctx context.Context, sandboxID string, d *api.DetachedCommand) {
	pid := d.ProcessID
	c.RecordCommand(ctx, api.CommandRecord{CommandID: d.CommandID, SandboxID: sandboxID, Command: d.Command, Cwd: d.Cwd,
		Mode: "detached", ProcessID: &pid, Status: "running", StartedAt: d.StartedAt})
}

// RecordStatus updates a mirrored record from a process status.
func (c *Core) RecordStatus(ctx context.Context, sandboxID string, s *api.CommandStatus) {
	rec, err := c.st.GetCommand(ctx, sandboxID, s.CommandID)
	if err != nil {
		return
	}
	if s.Running {
		return
	}
	rec.Status, rec.ExitCode, rec.Signal, rec.FinishedAt = s.Status, s.ExitCode, s.Signal, s.FinishedAt
	if rec.Status == "" {
		rec.Status = "exited"
	}
	rec.StdoutBytes, rec.StderrBytes = s.StdoutNextOffset, s.StderrNextOffset
	c.RecordCommand(ctx, *rec)
}

// CommandHistory lists commands: from the guest when live, from the store mirror otherwise.
func (c *Core) CommandHistory(ctx context.Context, sb *store.Sandbox, mode, q string, limit int, cursor string) (*api.CommandHistoryResponse, error) {
	if sb.State.Live() {
		if cl, err := c.rawClient(sb); err == nil {
			h, err := cl.History(ctx, agentclient.HistoryQuery{Mode: mode, Q: q, Limit: limit, Cursor: cursor})
			if err == nil {
				h.Envelope = api.Envelope{OK: true, Type: "command.list"}
				if h.Commands == nil {
					h.Commands = []api.CommandRecord{}
				}
				for i := range h.Commands {
					h.Commands[i].SandboxID = sb.ID
				}
				h.Commands = ownCommands(sb, h.Commands)
				return h, nil
			}
		}
	}
	cur, err := store.ParseCursor(cursor)
	if err != nil {
		return nil, BadRequest("invalid cursor")
	}
	if cursor == "" {
		c.importSnapshotHistory(ctx, sb)
	}
	if mode == "commands" {
		mode = "" // every mode except process; the mirror holds no process records
	}
	recs, next, err := c.st.ListCommands(ctx, sb.ID, mode, q, limit, cur)
	for i := range recs {
		staleRunning(&recs[i])
	}
	if err != nil {
		return nil, err
	}
	out := &api.CommandHistoryResponse{Envelope: api.Envelope{OK: true, Type: "command.list"}, Commands: ownCommands(sb, recs)}
	if out.Commands == nil {
		out.Commands = []api.CommandRecord{}
	}
	if next != "" {
		out.NextCursor = &next
	}
	return out, nil
}

func (c *Core) CommandRecordFor(ctx context.Context, sb *store.Sandbox, id string) (*api.CommandRecord, error) {
	if sb.State.Live() {
		if cl, err := c.rawClient(sb); err == nil {
			if r, err := cl.HistoryGet(ctx, id); err == nil {
				r.Command.SandboxID = sb.ID
				return &r.Command, nil
			}
		}
	}
	rec, err := c.st.GetCommand(ctx, sb.ID, id)
	if err != nil {
		c.importSnapshotHistory(ctx, sb)
		if rec, err = c.st.GetCommand(ctx, sb.ID, id); err != nil {
			return nil, NotFound("command")
		}
	}
	staleRunning(rec)
	return rec, nil
}

// GuestProcessDir is where ship-agent keeps a command's stdout.log and stderr.log.
func GuestProcessDir(commandID string) string {
	return path.Join(agentapi.StateDir, "processes", commandID)
}

// CommandLogs returns logs of a command: from the guest when live, else from the latest
// snapshot of the disk.
func (c *Core) CommandLogs(ctx context.Context, sb *store.Sandbox, id string, q agentclient.LogsQuery) (*api.CommandLogs, error) {
	if sb.State.Live() {
		cl, err := c.rawClient(sb)
		if err != nil {
			return nil, err
		}
		l, err := cl.HistoryLogs(ctx, id, q)
		if err != nil {
			return nil, AgentError(err)
		}
		return l, nil
	}
	if sb.SourceSnapshot == "" || sb.DataExpiredAt != nil {
		return nil, Conflict("machine_not_running", "the sandbox is stopped and has no snapshot to read logs from")
	}
	stream := q.Stream
	if stream == "" {
		stream = "stdout"
	}
	if stream != "stdout" && stream != "stderr" {
		return nil, BadRequest("stream must be stdout or stderr")
	}
	d, err := c.driverFor(sb)
	if err != nil {
		return nil, err
	}
	rc, _, err := d.SnapshotRead(ctx, sb.SourceSnapshot, path.Join(GuestProcessDir(id), stream+".log"))
	if err != nil {
		return nil, NotFound("logs of command " + id)
	}
	defer rc.Close()
	limit := q.Limit
	if limit <= 0 || limit > 1<<20 {
		limit = 1 << 20
	}
	if _, err := io.CopyN(io.Discard, rc, q.Offset); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	buf := make([]byte, limit+1)
	n, _ := io.ReadFull(rc, buf)
	done := n <= int(limit)
	if !done {
		n = int(limit)
	}
	data := buf[:n]
	enc := q.Encoding
	if enc == "" {
		enc = "utf8"
	}
	out := &api.CommandLogs{Envelope: api.Envelope{OK: true, Type: "command.logs"}, CommandID: id, Stream: stream, Offset: q.Offset,
		NextOffset: q.Offset + int64(n), Encoding: enc, Done: done}
	if enc == "base64" || !utf8.Valid(data) {
		out.Encoding, out.Data = "base64", base64.StdEncoding.EncodeToString(data)
	} else {
		out.Data = string(data)
	}
	out.Size = out.NextOffset
	return out, nil
}

// staleRunning: on a stopped sandbox a "running" record cannot be running any more (the
// agent marks it lost on its next start).
func staleRunning(r *api.CommandRecord) {
	if r.Status == "running" {
		r.Status = "lost"
	}
}

// GuestHistoryDir holds one <commandId>.json api.CommandRecord per command.
const GuestHistoryDir = agentapi.StateDir + "/history"

// importSnapshotHistory copies the guest history files of the latest snapshot into the
// store mirror (commands run through the PTY or before a shipd restart are only there).
// It runs at most once per snapshot.
func (c *Core) importSnapshotHistory(ctx context.Context, sb *store.Sandbox) {
	if sb.SourceSnapshot == "" || sb.DataExpiredAt != nil {
		return
	}
	key := sb.ID + "|" + sb.SourceSnapshot
	if _, err := c.st.KVGet(ctx, "history.imported", key); err == nil {
		return
	}
	d, err := c.driverFor(sb)
	if err != nil {
		return
	}
	entries, _, err := d.SnapshotTree(ctx, sb.SourceSnapshot, GuestHistoryDir, 2000)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Kind != "file" || !strings.HasSuffix(e.Path, ".json") {
			continue
		}
		rc, _, err := d.SnapshotRead(ctx, sb.SourceSnapshot, e.Path)
		if err != nil {
			continue
		}
		var rec api.CommandRecord
		err = json.NewDecoder(io.LimitReader(rc, 1<<20)).Decode(&rec)
		rc.Close()
		if err != nil || rec.CommandID == "" {
			continue
		}
		if _, err := c.st.GetCommand(ctx, sb.ID, rec.CommandID); err == nil {
			continue // the mirror already has it (possibly fresher)
		}
		rec.SandboxID = sb.ID
		_ = c.st.PutCommand(ctx, &rec)
	}
	_ = c.st.KVPut(ctx, "history.imported", key, []byte("1"))
}

// ownCommands drops records that started before sb existed. A sandbox started from a warm
// template is a copy of a machine that ran setup commands long before; those are not the
// user's. Forks and starts from a saved snapshot keep the history of their source.
func ownCommands(sb *store.Sandbox, recs []api.CommandRecord) []api.CommandRecord {
	if sb.ForkedFrom != nil || sb.FromSnapshot != nil || sb.CreatedAt.IsZero() {
		return recs
	}
	cut := sb.CreatedAt.Add(-5 * time.Second)
	out := recs[:0]
	for _, r := range recs {
		if r.StartedAt.IsZero() || !r.StartedAt.Before(cut) {
			out = append(out, r)
		}
	}
	return out
}

// CommandStarted and CommandFinished put commands run through the API on the sandbox's
// event stream, so a watcher (the dashboard playground) sees what an agent does live.
func (c *Core) CommandStarted(ctx context.Context, p *Principal, sandboxID string, req api.CommandRequest, mode, commandID string) {
	data := map[string]any{"command": req.Command, "mode": mode, "by": principalName(p)}
	if commandID != "" {
		data["commandId"] = commandID
	}
	if _, err := c.Emit(context.WithoutCancel(ctx), sandboxID, api.Event{Type: "command.started", Data: data}); err != nil {
		c.log.Warn("emit command.started", "sandbox", sandboxID, "err", err)
	}
}

func (c *Core) CommandFinished(ctx context.Context, p *Principal, sandboxID string, req api.CommandRequest, r *api.CommandResult, took time.Duration) {
	data := map[string]any{"command": req.Command, "commandId": r.CommandID, "by": principalName(p),
		"exitCode": r.ExitCode, "timedOut": r.TimedOut, "durationMs": took.Milliseconds(),
		"stdoutTail": tail(r.Stdout, 4096), "stderrTail": tail(r.Stderr, 4096)}
	if _, err := c.Emit(context.WithoutCancel(ctx), sandboxID, api.Event{Type: "command.finished", Data: data}); err != nil {
		c.log.Warn("emit command.finished", "sandbox", sandboxID, "err", err)
	}
}

func principalName(p *Principal) string {
	if p == nil {
		return ""
	}
	if p.Key != nil {
		if p.Key.Name != "" {
			return p.Key.Name
		}
		return "api key"
	}
	return "you"
}

// tail returns the last n bytes of s, cut at a rune boundary.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

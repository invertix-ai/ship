package guest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

const (
	defaultSyncTimeout = 30
	maxSyncTimeout     = 600
	heartbeatEvery     = 15 * time.Second
	reconnectAfter     = 10 * time.Minute
	streamChunk        = 64 << 10
)

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	var req api.CommandRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	switch {
	case req.Detached:
		s.execDetached(w, req)
	case req.Stream:
		s.execStream(w, r, req)
	default:
		s.execSync(w, r, req)
	}
}

func (s *Server) execDetached(w http.ResponseWriter, req api.CommandRequest) {
	p, err := s.startCommand(req, "detached")
	if err != nil {
		fail(w, err)
		return
	}
	rec, _ := s.history.Get(p.id)
	writeJSON(w, http.StatusOK, api.DetachedCommand{
		Envelope: okEnv("command.started"), Success: true, CommandID: p.id, ProcessID: p.pid, PID: p.pid,
		Command: req.Command, Cwd: rec.Cwd, StartedAt: rec.StartedAt, LogPath: p.stdoutPath, ErrLogPath: p.stderrPath,
	})
}

// armTimeout kills the process group after d and flags the command as timed out.
func armTimeout(p *proc, d time.Duration) *time.Timer {
	return time.AfterFunc(d, func() {
		if p.finished() {
			return
		}
		p.timedOut.Store(true)
		_ = signalGroup(p.pid, 9)
	})
}

func (s *Server) execSync(w http.ResponseWriter, r *http.Request, req api.CommandRequest) {
	timeout := req.TimeoutSeconds
	if timeout <= 0 {
		timeout = defaultSyncTimeout
	}
	if timeout > maxSyncTimeout {
		timeout = maxSyncTimeout
	}
	p, err := s.startCommand(req, "sync")
	if err != nil {
		fail(w, err)
		return
	}
	t := armTimeout(p, time.Duration(timeout)*time.Second)
	defer t.Stop()
	select {
	case <-p.done:
	case <-r.Context().Done():
		// Client went away: a sync command does not outlive its request.
		p.killedByUs.Store(true)
		_ = signalGroup(p.pid, 9)
		<-p.done
		return
	}
	rec, _ := s.history.Get(p.id)
	res := api.CommandResult{
		Envelope: okEnv("command.result"), CommandID: p.id, ExitCode: rec.ExitCode, Signal: rec.Signal,
		OOMKilled: rec.OOMKilled, TimedOut: rec.TimedOut, Cwd: rec.Cwd, StartedAt: rec.StartedAt, FinishedAt: rec.FinishedAt,
	}
	res.Stdout, res.StdoutTruncated = readHead(p.stdoutPath, agentapi.MaxSyncOutput)
	res.Stderr, res.StderrTruncated = readHead(p.stderrPath, agentapi.MaxSyncOutput)
	res.Success = rec.ExitCode != nil && *rec.ExitCode == 0 && !rec.TimedOut
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) execStream(w http.ResponseWriter, r *http.Request, req api.CommandRequest) {
	p, err := s.startCommand(req, "stream")
	if err != nil {
		fail(w, err)
		return
	}
	if req.TimeoutSeconds > 0 {
		t := armTimeout(p, time.Duration(req.TimeoutSeconds)*time.Second)
		defer t.Stop()
	}
	s.follow(r.Context(), w, p.pid, 0, 0, 0)
	if !p.finished() {
		p.killedByUs.Store(true)
		_ = signalGroup(p.pid, 9)
	}
}

// readHead returns up to max bytes of the file and whether it was longer.
func readHead(path string, max int64) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(b)) > max {
		return string(b[:max]), true
	}
	return string(b), false
}

// readAt reads up to n bytes at off.
func readAt(path string, off int64, n int) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, n)
	k, _ := f.ReadAt(buf, off)
	return buf[:k]
}

// trimPartialRune drops an incomplete UTF-8 sequence at the end of b so a multi-byte
// character is never split across two events. It keeps b unchanged if that would empty it.
func trimPartialRune(b []byte) []byte {
	for i := 1; i <= 3 && i <= len(b); i++ {
		c := b[len(b)-i]
		if c < 0x80 {
			return b // ASCII: complete
		}
		if utf8.RuneStart(c) {
			if !utf8.FullRune(b[len(b)-i:]) && len(b) > i {
				return b[:len(b)-i]
			}
			return b
		}
	}
	return b
}

// procView is what follow and status need about a command, live or historical.
type procView struct {
	p   *proc
	rec cmdRecord
}

func (s *Server) lookupProc(pid int) (procView, bool) {
	if p := s.procs.get(pid); p != nil {
		rec, _ := s.history.Get(p.id)
		return procView{p: p, rec: rec}, true
	}
	rec, ok := s.history.ByPID(pid)
	return procView{rec: rec}, ok
}

func (v procView) done() bool {
	if v.p != nil {
		return v.p.finished()
	}
	return true
}

func (v procView) doneCh() <-chan struct{} {
	if v.p != nil {
		return v.p.done
	}
	c := make(chan struct{})
	close(c)
	return c
}

func publicStatus(s string) string {
	switch s {
	case "running", "lost":
		return s
	default:
		return "exited"
	}
}

// follow writes NDJSON events for pid from the given offsets until the command ends
// (exit event), the client goes away, or maxDur passes (reconnect event).
func (s *Server) follow(ctx context.Context, w http.ResponseWriter, pid int, outOff, errOff int64, maxDur time.Duration) {
	v, ok := s.lookupProc(pid)
	if !ok {
		writeErr(w, http.StatusNotFound, "process_not_found", "no process "+strconv.Itoa(pid))
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	emit := func(ev api.CommandStreamEvent) bool {
		if err := enc.Encode(ev); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !emit(api.CommandStreamEvent{Type: "attached", ProcessID: pid, CommandID: v.rec.CommandID, StdoutOffset: outOff, StderrOffset: errOff, Status: "running"}) {
		return
	}
	start, last := time.Now(), time.Now()
	paths := [2]string{v.rec.StdoutPath, v.rec.StderrPath}
	offs := [2]*int64{&outOff, &errOff}
	names := [2]string{"stdout", "stderr"}
	for {
		doneBefore := v.done() // snapshot first: output written before exit is never missed
		progressed := false
		for i := range paths {
			b := readAt(paths[i], *offs[i], streamChunk)
			if len(b) == 0 {
				continue
			}
			if !doneBefore || len(b) == streamChunk {
				b = trimPartialRune(b)
			}
			*offs[i] += int64(len(b))
			progressed = true
			if !emit(api.CommandStreamEvent{Type: names[i], ProcessID: pid, Data: string(b), NextOffset: *offs[i]}) {
				return
			}
			last = time.Now()
		}
		if progressed {
			continue
		}
		if doneBefore {
			rec, _ := s.history.Get(v.rec.CommandID)
			emit(api.CommandStreamEvent{
				Type: "exit", ProcessID: pid, CommandID: rec.CommandID, Status: publicStatus(rec.Status),
				ExitCode: rec.ExitCode, Signal: rec.Signal, TimedOut: rec.TimedOut, StdoutOffset: outOff, StderrOffset: errOff,
			})
			return
		}
		if maxDur > 0 && time.Since(start) > maxDur {
			emit(api.CommandStreamEvent{Type: "reconnect", ProcessID: pid, StdoutOffset: outOff, StderrOffset: errOff, Status: "running"})
			return
		}
		if time.Since(last) >= heartbeatEvery {
			if !emit(api.CommandStreamEvent{Type: "heartbeat", ProcessID: pid, StdoutOffset: outOff, StderrOffset: errOff, Status: "running"}) {
				return
			}
			last = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-v.doneCh():
			// Re-read once more; the next loop iteration sees done.
			time.Sleep(10 * time.Millisecond)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func pidParam(w http.ResponseWriter, r *http.Request) (int, bool) {
	pid, err := strconv.Atoi(r.PathValue("pid"))
	if err != nil || pid <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request", "invalid process id")
		return 0, false
	}
	return pid, true
}

func int64Query(r *http.Request, name string) (int64, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (s *Server) handleProcStream(w http.ResponseWriter, r *http.Request) {
	pid, ok := pidParam(w, r)
	if !ok {
		return
	}
	outOff, _ := int64Query(r, "stdoutOffset")
	errOff, _ := int64Query(r, "stderrOffset")
	s.follow(r.Context(), w, pid, outOff, errOff, reconnectAfter)
}

func (s *Server) handleProcStatus(w http.ResponseWriter, r *http.Request) {
	pid, ok := pidParam(w, r)
	if !ok {
		return
	}
	v, ok := s.lookupProc(pid)
	if !ok {
		writeErr(w, http.StatusNotFound, "process_not_found", "no process "+strconv.Itoa(pid))
		return
	}
	running := !v.done()
	rec, _ := s.history.Get(v.rec.CommandID)
	st := api.CommandStatus{
		Envelope: okEnv("command.status"), Success: true, ProcessID: pid, PID: pid, CommandID: rec.CommandID,
		Status: publicStatus(rec.Status), Running: running, ExitCode: rec.ExitCode, Signal: rec.Signal, OOMKilled: rec.OOMKilled,
		Command: rec.Command, Cwd: rec.Cwd, StartedAt: &rec.StartedAt, FinishedAt: rec.FinishedAt,
		LogPath: rec.StdoutPath, ErrLogPath: rec.StderrPath,
	}
	if running {
		st.Status = "running"
	}
	outOff, hasOut := int64Query(r, "stdoutOffset")
	errOff, hasErr := int64Query(r, "stderrOffset")
	const pageMax = 1 << 20
	if hasOut || hasErr {
		var m1, m2 bool
		st.Stdout, st.StdoutOffset, st.StdoutNextOffset, m1 = readRange(rec.StdoutPath, outOff, pageMax)
		st.Stderr, st.StderrOffset, st.StderrNextOffset, m2 = readRange(rec.StderrPath, errOff, pageMax)
		st.More = m1 || m2
	} else {
		tail := int64(16 << 10)
		if n, ok := int64Query(r, "tailBytes"); ok {
			tail = min(n, pageMax)
		}
		st.Stdout, st.StdoutOffset, st.StdoutNextOffset = readTail(rec.StdoutPath, tail)
		st.Stderr, st.StderrOffset, st.StderrNextOffset = readTail(rec.StderrPath, tail)
	}
	writeJSON(w, http.StatusOK, st)
}

// readRange reads up to max bytes from off. It returns data, start, next offset and more.
func readRange(path string, off, max int64) (string, int64, int64, bool) {
	size := fileSize(path)
	if off > size {
		off = size
	}
	n := min(size-off, max)
	b := readAt(path, off, int(n))
	return string(b), off, off + int64(len(b)), off+int64(len(b)) < size
}

func readTail(path string, n int64) (string, int64, int64) {
	size := fileSize(path)
	off := max(size-n, 0)
	b := readAt(path, off, int(size-off))
	return string(b), off, off + int64(len(b))
}

func (s *Server) handleProcStdin(w http.ResponseWriter, r *http.Request) {
	pid, ok := pidParam(w, r)
	if !ok {
		return
	}
	var req api.StdinRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	p := s.procs.get(pid)
	if p == nil {
		writeErr(w, http.StatusNotFound, "process_not_found", "no running process "+strconv.Itoa(pid))
		return
	}
	data := []byte(req.Data)
	if req.Encoding == "base64" {
		var err error
		if data, err = base64.StdEncoding.DecodeString(req.Data); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", "invalid base64 data")
			return
		}
	}
	p.stdinMu.Lock()
	defer p.stdinMu.Unlock()
	if p.stdin == nil {
		writeErr(w, http.StatusConflict, "stdin_closed", "stdin is not open for this process (start it with keepStdin)")
		return
	}
	if len(data) > 0 {
		if _, err := p.stdin.Write(data); err != nil {
			writeErr(w, http.StatusConflict, "stdin_closed", err.Error())
			return
		}
	}
	if req.Close {
		p.stdin.Close()
		p.stdin = nil
	}
	writeJSON(w, http.StatusOK, api.SimpleResponse{Envelope: okEnv("command.stdin"), Success: true})
}

func (s *Server) handleProcSignal(w http.ResponseWriter, r *http.Request) {
	pid, ok := pidParam(w, r)
	if !ok {
		return
	}
	var req struct {
		Signal string `json:"signal"`
	}
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	sig, err := parseSignal(req.Signal)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_signal", err.Error())
		return
	}
	p := s.procs.get(pid)
	if p == nil || p.finished() {
		writeErr(w, http.StatusNotFound, "process_not_found", "no running process "+strconv.Itoa(pid))
		return
	}
	if err := signalGroup(pid, sig); err != nil {
		writeErr(w, http.StatusConflict, "signal_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, api.SimpleResponse{Envelope: okEnv("command.signaled"), Success: true, Message: signalName(sig)})
}

func (s *Server) handleProcKill(w http.ResponseWriter, r *http.Request) {
	pid, ok := pidParam(w, r)
	if !ok {
		return
	}
	v, ok := s.lookupProc(pid)
	if !ok {
		writeErr(w, http.StatusNotFound, "process_not_found", "no process "+strconv.Itoa(pid))
		return
	}
	signaled := false
	if v.p != nil && !v.p.finished() {
		v.p.killedByUs.Store(true)
		signaled = signalGroup(pid, 15) == nil
		select {
		case <-v.p.done:
		case <-time.After(5 * time.Second):
			_ = signalGroup(pid, 9)
			select {
			case <-v.p.done:
			case <-time.After(3 * time.Second):
			}
		}
	}
	rec, _ := s.history.Get(v.rec.CommandID)
	cr := rec.CommandRecord
	writeJSON(w, http.StatusOK, api.CommandStopped{
		Envelope: okEnv("command.stopped"), ProcessID: pid, Running: !v.done(), Signaled: signaled, Command: &cr,
	})
}

// ---------- history ----------

func (s *Server) handleHistoryList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	cmds, next := s.history.List(q.Get("mode"), q.Get("q"), limit, q.Get("cursor"))
	writeJSON(w, http.StatusOK, api.CommandHistoryResponse{Envelope: okEnv("command.list"), Commands: cmds, NextCursor: next})
}

func (s *Server) handleHistoryGet(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.history.Get(r.PathValue("commandId"))
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "no such command")
		return
	}
	s.refreshSizes(&rec)
	writeJSON(w, http.StatusOK, api.CommandRecordResponse{Envelope: okEnv("command.info"), Command: rec.CommandRecord})
}

// refreshSizes fills live byte counts for a running command.
func (s *Server) refreshSizes(rec *cmdRecord) {
	if rec.Status == "running" {
		rec.StdoutBytes, rec.StderrBytes = fileSize(rec.StdoutPath), fileSize(rec.StderrPath)
	}
}

func (s *Server) handleHistoryLogs(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.history.Get(r.PathValue("commandId"))
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "no such command")
		return
	}
	q := r.URL.Query()
	stream := q.Get("stream")
	if stream == "" {
		stream = "stdout"
	}
	path := rec.StdoutPath
	switch stream {
	case "stdout":
	case "stderr":
		path = rec.StderrPath
	default:
		writeErr(w, http.StatusBadRequest, "invalid_request", "stream must be stdout or stderr")
		return
	}
	enc := q.Get("encoding")
	if enc == "" {
		enc = "utf8"
	}
	if enc != "utf8" && enc != "base64" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "encoding must be utf8 or base64")
		return
	}
	off, _ := int64Query(r, "offset")
	limit, ok := int64Query(r, "limit")
	if !ok || limit <= 0 || limit > 1<<20 {
		limit = 1 << 20
	}
	data, start, next, _ := readRange(path, off, limit)
	if enc == "utf8" && next < fileSize(path) {
		// Do not split a character at the page boundary.
		b := trimPartialRune([]byte(data))
		data, next = string(b), start+int64(len(b))
	}
	if enc == "base64" {
		data = base64.StdEncoding.EncodeToString([]byte(data))
	}
	size := fileSize(path)
	writeJSON(w, http.StatusOK, api.CommandLogs{
		Envelope: okEnv("command.logs"), CommandID: rec.CommandID, Stream: stream, Offset: start, NextOffset: next,
		Size: size, Encoding: enc, Data: data, Done: rec.Status != "running" && next >= size,
	})
}

package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/invertix-ai/ship/internal/agentclient"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

// agentFor resolves a sandbox for exec-type actions and returns a live agent client.
func (s *Server) agentFor(r *http.Request, p *core.Principal, action string) (*store.Sandbox, *agentclient.Client, error) {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), action)
	if err != nil {
		return nil, nil, err
	}
	cl, err := s.c.AgentClient(r.Context(), sb.ID)
	if err != nil {
		return nil, nil, err
	}
	return sb, cl, nil
}

// copyResponse streams an agent response to the client, flushing as data arrives.
func copyResponse(w http.ResponseWriter, resp *http.Response) {
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Disposition", "Last-Modified"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	fl, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.CommandRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if req.Command == "" {
		return core.BadRequest("command is required")
	}
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > 600 {
		return core.BadRequest("timeoutSeconds must be between 1 and 600 (use detached for longer)")
	}
	if req.Root {
		if req.User != "" && req.User != "root" {
			return core.BadRequest("root: true conflicts with user %q", req.User)
		}
		req.User, req.Root = "root", false
	}
	if req.User != "" && req.User != "user" && req.User != "root" {
		return core.BadRequest("user must be user or root")
	}
	if err := core.ValidateEnv(req.Env); err != nil {
		return err
	}
	if req.Detached && req.Stream {
		return core.BadRequest("detached and stream are exclusive")
	}
	sb, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	t0 := time.Now()
	switch {
	case req.Detached:
		d, err := cl.ExecDetached(r.Context(), req)
		if err != nil {
			return core.AgentError(err)
		}
		d.Envelope = env("command.started")
		s.c.RecordDetached(r.Context(), sb.ID, d)
		s.c.CommandStarted(r.Context(), p, sb.ID, req, "detached", d.CommandID)
		writeJSON(w, 200, d)
	case req.Stream:
		s.c.CommandStarted(r.Context(), p, sb.ID, req, "stream", "")
		b, _ := json.Marshal(req)
		resp, err := cl.Raw(r.Context(), http.MethodPost, "/v1/exec", bytes.NewReader(b), "application/json")
		if err != nil {
			return core.AgentError(err)
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(200)
		fl, _ := w.(http.Flusher)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), 8<<20)
		res := &api.CommandResult{Cwd: req.Cwd}
		for sc.Scan() {
			line := sc.Bytes()
			var ev api.CommandStreamEvent
			if json.Unmarshal(line, &ev) == nil {
				switch ev.Type {
				case "attached":
					res.CommandID = ev.CommandID
				case "stdout":
					if len(res.Stdout) < 1<<16 {
						res.Stdout += ev.Data
					}
				case "stderr":
					if len(res.Stderr) < 1<<16 {
						res.Stderr += ev.Data
					}
				case "exit":
					res.ExitCode, res.Signal, res.TimedOut = ev.ExitCode, ev.Signal, ev.TimedOut
					if ev.CommandID != "" {
						res.CommandID = ev.CommandID
					}
				}
			}
			if _, err := w.Write(append(line, '\n')); err != nil {
				break
			}
			if fl != nil {
				fl.Flush()
			}
		}
		if res.CommandID != "" {
			now := s.c.Now()
			res.StartedAt, res.FinishedAt = now, &now
			if h, err := cl.HistoryGet(r.Context(), res.CommandID); err == nil {
				res.StartedAt, res.FinishedAt, res.Cwd = h.Command.StartedAt, h.Command.FinishedAt, h.Command.Cwd
			}
			s.c.RecordResult(r.Context(), sb.ID, "stream", req, res)
			s.c.CommandFinished(r.Context(), p, sb.ID, req, res, time.Since(t0))
		}
	default:
		s.c.CommandStarted(r.Context(), p, sb.ID, req, "sync", "")
		res, err := cl.Exec(r.Context(), req)
		if err != nil {
			s.c.CommandFinished(r.Context(), p, sb.ID, req, &api.CommandResult{Stderr: err.Error()}, time.Since(t0))
			return core.AgentError(err)
		}
		res.Envelope = env("command.result")
		s.c.RecordResult(r.Context(), sb.ID, "sync", req, res)
		s.c.CommandFinished(r.Context(), p, sb.ID, req, res, time.Since(t0))
		writeJSON(w, 200, res)
	}
	return nil
}

func pid(r *http.Request) (int, error) {
	n, err := strconv.Atoi(r.PathValue("pid"))
	if err != nil || n <= 0 {
		return 0, core.BadRequest("processId must be a positive number")
	}
	return n, nil
}

func qInt64(r *http.Request, k string) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get(k), 10, 64)
	return n
}

func (s *Server) handleCommandStatus(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	n, err := pid(r)
	if err != nil {
		return err
	}
	sb, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	o := agentclient.StatusOptions{TailBytes: qInt64(r, "tailBytes")}
	if r.URL.Query().Has("stdoutOffset") {
		v := qInt64(r, "stdoutOffset")
		o.StdoutOffset = &v
	}
	if r.URL.Query().Has("stderrOffset") {
		v := qInt64(r, "stderrOffset")
		o.StderrOffset = &v
	}
	st, err := cl.ProcessStatus(r.Context(), n, o)
	if err != nil {
		return core.AgentError(err)
	}
	st.Envelope = env("command.status")
	s.c.RecordStatus(r.Context(), sb.ID, st)
	writeJSON(w, 200, st)
	return nil
}

func (s *Server) handleCommandAttach(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	n, err := pid(r)
	if err != nil {
		return err
	}
	_, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	q := url.Values{}
	for _, k := range []string{"stdoutOffset", "stderrOffset"} {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	path := "/v1/processes/" + strconv.Itoa(n) + "/stream"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	resp, err := cl.Raw(r.Context(), http.MethodGet, path, nil, "")
	if err != nil {
		return core.AgentError(err)
	}
	w.Header().Set("X-Accel-Buffering", "no")
	copyResponse(w, resp)
	return nil
}

func (s *Server) handleCommandStdin(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	n, err := pid(r)
	if err != nil {
		return err
	}
	var req api.StdinRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	_, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	if err := cl.WriteStdin(r.Context(), n, req); err != nil {
		return core.AgentError(err)
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("command.stdin"), Success: true})
	return nil
}

func (s *Server) handleCommandKill(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	n, err := pid(r)
	if err != nil {
		return err
	}
	sb, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	out, err := cl.Kill(r.Context(), n)
	if err != nil {
		return core.AgentError(err)
	}
	out.Envelope = env("command.stopped")
	if out.Command != nil {
		rec := *out.Command
		rec.SandboxID = sb.ID
		s.c.RecordCommand(r.Context(), rec)
	}
	writeJSON(w, 200, out)
	return nil
}

// ---------- history (works while stopped) ----------

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	limit, err := qLimit(r, 50, 500)
	if err != nil {
		return err
	}
	h, err := s.c.CommandHistory(r.Context(), sb, q.Get("mode"), q.Get("q"), limit, q.Get("cursor"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, h)
	return nil
}

func (s *Server) handleHistoryGet(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	rec, err := s.c.CommandRecordFor(r.Context(), sb, r.PathValue("cid"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.CommandRecordResponse{Envelope: env("command.info"), Command: *rec})
	return nil
}

func (s *Server) handleHistoryLogs(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	l, err := s.c.CommandLogs(r.Context(), sb, r.PathValue("cid"), agentclient.LogsQuery{Stream: q.Get("stream"), Offset: qInt64(r, "offset"),
		Limit: qInt64(r, "limit"), Encoding: q.Get("encoding")})
	if err != nil {
		return err
	}
	l.Envelope = env("command.logs")
	writeJSON(w, 200, l)
	return nil
}

func (s *Server) handleProcesses(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	if !sb.State.Live() {
		writeJSON(w, 200, api.ProcessList{Envelope: env("process.list"), Processes: []api.Process{}})
		return nil
	}
	cl, err := s.c.AgentClient(r.Context(), sb.ID)
	if err != nil {
		return err
	}
	pl, err := cl.PS(r.Context())
	if err != nil {
		return core.AgentError(err)
	}
	pl.Envelope = env("process.list")
	writeJSON(w, 200, pl)
	return nil
}

// ---------- files ----------

// filesProxy passes a files call through to the agent (same method, query and body).
func (s *Server) filesProxy(agentPath string) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		action := core.ActSandboxExec
		_, cl, err := s.agentFor(r, p, action)
		if err != nil {
			return err
		}
		path := agentPath
		if r.URL.RawQuery != "" {
			q := r.URL.Query()
			q.Del("access_token")
			path += "?" + q.Encode()
		}
		var body io.Reader
		ct := ""
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			b, err := rawJSON(r)
			if err != nil {
				return err
			}
			body, ct = bytes.NewReader(b), "application/json"
		}
		resp, err := cl.Raw(r.Context(), r.Method, path, body, ct)
		if err != nil {
			return core.AgentError(err)
		}
		copyResponse(w, resp)
		return nil
	}
}

func (s *Server) handleArtifactGet(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	path := r.URL.Query().Get("path")
	if path == "" {
		return core.BadRequest("path is required")
	}
	_, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	resp, err := cl.DownloadRaw(r.Context(), path)
	if err != nil {
		return core.AgentError(err)
	}
	copyResponse(w, resp)
	return nil
}

func (s *Server) handleArtifactPut(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	path := r.URL.Query().Get("path")
	if path == "" {
		return core.BadRequest("path is required")
	}
	_, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	return s.putRaw(w, r, cl, path, r.URL.Query().Get("mode"), qBool(r, "extract"))
}

// maxUploadBytes caps one raw file upload (PUT .../artifacts and signed upload URLs).
const maxUploadBytes = 5 << 30

func uploadTooLarge() error {
	return core.Errf(http.StatusRequestEntityTooLarge, "body_too_large", "upload is larger than %d GiB", maxUploadBytes>>30)
}

func (s *Server) putRaw(w http.ResponseWriter, r *http.Request, cl *agentclient.Client, path, mode string, extract bool) error {
	q := url.Values{"path": {path}}
	if mode != "" {
		q.Set("mode", mode)
	}
	if extract {
		q.Set("extract", "1")
	}
	if r.ContentLength > maxUploadBytes {
		return uploadTooLarge()
	}
	body := http.MaxBytesReader(w, r.Body, maxUploadBytes)
	resp, err := cl.Raw(r.Context(), http.MethodPut, "/v1/files/raw?"+q.Encode(), body, "application/octet-stream")
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return uploadTooLarge()
		}
		return core.AgentError(err)
	}
	copyResponse(w, resp)
	return nil
}

func (s *Server) handleSignURL(method string) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		var req api.SignedURLRequest
		if err := decode(r, &req); err != nil {
			return err
		}
		sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxExec)
		if err != nil {
			return err
		}
		u, err := s.c.SignURL(r.Context(), sb, method, req.Path, req.TTLSeconds)
		if err != nil {
			return err
		}
		writeJSON(w, 200, u)
		return nil
	}
}

func (s *Server) handleSignedGet(w http.ResponseWriter, r *http.Request) error {
	id, path, err := s.c.VerifySignedURL(r.PathValue("token"), r.Method)
	if err != nil {
		return err
	}
	cl, err := s.c.AgentClient(r.Context(), id)
	if err != nil {
		return err
	}
	resp, err := cl.DownloadRaw(r.Context(), path)
	if err != nil {
		return core.AgentError(err)
	}
	if resp.Header.Get("Content-Disposition") == "" {
		resp.Header.Set("Content-Disposition", "attachment; filename=\""+baseName(path)+"\"")
	}
	copyResponse(w, resp)
	return nil
}

func (s *Server) handleSignedPut(w http.ResponseWriter, r *http.Request) error {
	id, path, err := s.c.VerifySignedURL(r.PathValue("token"), r.Method)
	if err != nil {
		return err
	}
	cl, err := s.c.AgentClient(r.Context(), id)
	if err != nil {
		return err
	}
	return s.putRaw(w, r, cl, path, "", false)
}

func baseName(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}

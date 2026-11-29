package coretest

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/invertix-ai/ship/pkg/agentapi"
	"github.com/invertix-ai/ship/pkg/api"
)

// FakeAgent speaks enough of the agentapi protocol for core and server tests. Commands
// understood: "echo ...", "cat <path>", "exit N", "true", "false", "sleep N" (detached),
// "printf", and "write <path> <text>". Everything else prints nothing and exits 0.
type FakeAgent struct {
	token string
	ln    net.Listener
	srv   *http.Server
	files map[string][]byte
	fmu   *sync.Mutex

	mu      sync.Mutex
	Configs []agentapi.Config
	history []api.CommandRecord
	procs   map[int]*fakeProc
	nextPID int
	keys    []string
	Synced  int
	Healthy bool
	// NoStream makes /v1/desktop/start answer like an image without Selkies.
	NoStream bool
	// Desktops records the /v1/desktop/start requests.
	Desktops []agentapi.DesktopStartRequest
}

type fakeProc struct {
	rec    api.CommandRecord
	stdout string
	done   chan struct{}
}

func StartFakeAgent(token string, files map[string][]byte, fmu *sync.Mutex) (*FakeAgent, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	a := &FakeAgent{token: token, ln: ln, files: files, fmu: fmu, procs: map[int]*fakeProc{}, nextPID: 100, Healthy: true}
	a.srv = &http.Server{Handler: a.routes()}
	go a.srv.Serve(ln)
	return a, nil
}

func (a *FakeAgent) Addr() string { return a.ln.Addr().String() }
func (a *FakeAgent) Close()       { a.srv.Close() }

// SetHealthy makes /v1/health fail (false) or succeed.
func (a *FakeAgent) SetHealthy(ok bool) {
	a.mu.Lock()
	a.Healthy = ok
	a.mu.Unlock()
}

func (a *FakeAgent) LastConfig() *agentapi.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.Configs) == 0 {
		return nil
	}
	c := a.Configs[len(a.Configs)-1]
	return &c
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func agentErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, api.ErrorBody{Type: "error", Status: status, Code: code, Message: msg,
		Error: api.ErrorDetail{Code: code, Message: msg, Status: status}})
}

func (a *FakeAgent) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		ok, gen := a.Healthy, int64(0)
		if len(a.Configs) > 0 {
			gen = a.Configs[len(a.Configs)-1].Generation
		}
		a.mu.Unlock()
		if !ok {
			agentErr(w, 503, "unhealthy", "unhealthy")
			return
		}
		writeJSON(w, 200, agentapi.Health{OK: true, Version: "fake", BootID: "boot", Hostname: "fake",
			Ready: map[string]bool{"agent": true}, ConfigGeneration: gen, Setup: &agentapi.SetupStatus{State: "done"}})
	})
	m.HandleFunc("POST /v1/configure", func(w http.ResponseWriter, r *http.Request) {
		var c agentapi.Config
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			agentErr(w, 400, "invalid_request", err.Error())
			return
		}
		a.mu.Lock()
		a.Configs = append(a.Configs, c)
		a.mu.Unlock()
		a.fmu.Lock()
		for _, f := range c.Files {
			b, _ := base64.StdEncoding.DecodeString(f.Content)
			a.files[expand(f.Path)] = b
		}
		a.fmu.Unlock()
		writeJSON(w, 200, agentapi.ConfigureResult{OK: true, Generation: c.Generation, SetupState: "done"})
	})
	m.HandleFunc("POST /v1/exec", a.exec)
	m.HandleFunc("GET /v1/processes/{pid}", func(w http.ResponseWriter, r *http.Request) {
		p := a.proc(w, r)
		if p == nil {
			return
		}
		writeJSON(w, 200, a.status(p))
	})
	m.HandleFunc("GET /v1/processes/{pid}/stream", func(w http.ResponseWriter, r *http.Request) {
		p := a.proc(w, r)
		if p == nil {
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		enc := json.NewEncoder(w)
		_ = enc.Encode(api.CommandStreamEvent{Type: "attached", ProcessID: *p.rec.ProcessID, CommandID: p.rec.CommandID, Status: "running"})
		w.(http.Flusher).Flush()
		<-p.done
		_ = enc.Encode(api.CommandStreamEvent{Type: "stdout", Data: p.stdout, NextOffset: int64(len(p.stdout))})
		_ = enc.Encode(api.CommandStreamEvent{Type: "exit", ExitCode: p.rec.ExitCode, Status: "exited"})
	})
	m.HandleFunc("DELETE /v1/processes/{pid}", func(w http.ResponseWriter, r *http.Request) {
		p := a.proc(w, r)
		if p == nil {
			return
		}
		a.finish(p, 143)
		rec := p.rec
		writeJSON(w, 200, api.CommandStopped{Envelope: api.Envelope{OK: true, Type: "command.stopped"}, ProcessID: *p.rec.ProcessID, Signaled: true, Command: &rec})
	})
	m.HandleFunc("POST /v1/processes/{pid}/stdin", func(w http.ResponseWriter, r *http.Request) {
		if a.proc(w, r) != nil {
			writeJSON(w, 200, map[string]any{"ok": true})
		}
	})
	m.HandleFunc("GET /v1/history", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		recs := []api.CommandRecord{}
		for i := len(a.history) - 1; i >= 0; i-- {
			recs = append(recs, a.history[i])
		}
		a.mu.Unlock()
		writeJSON(w, 200, api.CommandHistoryResponse{Envelope: api.Envelope{OK: true, Type: "command.list"}, Commands: recs})
	})
	m.HandleFunc("GET /v1/history/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, h := range a.history {
			if h.CommandID == r.PathValue("id") {
				writeJSON(w, 200, api.CommandRecordResponse{Envelope: api.Envelope{OK: true, Type: "command.info"}, Command: h})
				return
			}
		}
		agentErr(w, 404, "not_found", "no such command")
	})
	m.HandleFunc("GET /v1/history/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		a.fmu.Lock()
		b, ok := a.files["/var/lib/ship-agent/processes/"+r.PathValue("id")+"/stdout.log"]
		a.fmu.Unlock()
		if !ok {
			agentErr(w, 404, "not_found", "no logs")
			return
		}
		writeJSON(w, 200, api.CommandLogs{Envelope: api.Envelope{OK: true, Type: "command.logs"}, CommandID: r.PathValue("id"), Stream: "stdout",
			NextOffset: int64(len(b)), Size: int64(len(b)), Encoding: "utf8", Data: string(b), Done: true})
	})
	m.HandleFunc("GET /v1/ps", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		writeJSON(w, 200, api.ProcessList{Envelope: api.Envelope{OK: true, Type: "process.list"}, Live: true, SampledAt: &now, Total: 1,
			Processes: []api.Process{{PID: 1, User: "root", Command: "/sbin/init", StartedAt: now}}})
	})
	m.HandleFunc("GET /v1/files", func(w http.ResponseWriter, r *http.Request) {
		p := expand(r.URL.Query().Get("path"))
		a.fmu.Lock()
		b, ok := a.files[p]
		a.fmu.Unlock()
		if !ok {
			agentErr(w, 404, "not_found", "no such file: "+p)
			return
		}
		writeJSON(w, 200, api.FileContent{Envelope: api.Envelope{OK: true, Type: "file.content"}, Success: true, Path: p, Encoding: "utf8", Size: int64(len(b)), Content: string(b)})
	})
	m.HandleFunc("PUT /v1/files", func(w http.ResponseWriter, r *http.Request) {
		var req api.WriteFileRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			agentErr(w, 400, "invalid_request", err.Error())
			return
		}
		b := []byte(req.Content)
		if req.Encoding == "base64" {
			b, _ = base64.StdEncoding.DecodeString(req.Content)
		}
		p := expand(req.Path)
		a.fmu.Lock()
		a.files[p] = b
		a.fmu.Unlock()
		writeJSON(w, 200, api.FileWritten{Envelope: api.Envelope{OK: true, Type: "file.written"}, Success: true, Path: p, Encoding: "utf8", Size: int64(len(b))})
	})
	m.HandleFunc("GET /v1/files/raw", func(w http.ResponseWriter, r *http.Request) {
		p := expand(r.URL.Query().Get("path"))
		a.fmu.Lock()
		b, ok := a.files[p]
		a.fmu.Unlock()
		if !ok {
			agentErr(w, 404, "not_found", "no such file")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(b)
	})
	m.HandleFunc("PUT /v1/files/raw", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p := expand(r.URL.Query().Get("path"))
		a.fmu.Lock()
		a.files[p] = b
		a.fmu.Unlock()
		writeJSON(w, 200, api.FileWritten{Envelope: api.Envelope{OK: true, Type: "file.written"}, Success: true, Path: p, Size: int64(len(b))})
	})
	m.HandleFunc("GET /v1/files/info", func(w http.ResponseWriter, r *http.Request) {
		p := expand(r.URL.Query().Get("path"))
		a.fmu.Lock()
		b, ok := a.files[p]
		isDir := false
		if !ok {
			for k := range a.files {
				if strings.HasPrefix(k, strings.TrimRight(p, "/")+"/") {
					isDir = true
					break
				}
			}
		}
		a.fmu.Unlock()
		if !ok && !isDir {
			agentErr(w, 404, "not_found", "no such file: "+p)
			return
		}
		name := p[strings.LastIndex(p, "/")+1:]
		writeJSON(w, 200, api.FileInfoResponse{Envelope: api.Envelope{OK: true, Type: "file.info"}, Success: true,
			FileInfo: api.FileInfo{Name: name, Path: p, IsDir: isDir, Size: int64(len(b)), Mode: "0644", ModifiedAt: time.Now()}})
	})
	m.HandleFunc("GET /v1/files/list", func(w http.ResponseWriter, r *http.Request) {
		dir := strings.TrimRight(expand(r.URL.Query().Get("path")), "/") + "/"
		a.fmu.Lock()
		var fs []api.FileInfo
		for p, b := range a.files {
			if strings.HasPrefix(p, dir) && !strings.Contains(p[len(dir):], "/") {
				fs = append(fs, api.FileInfo{Name: p[len(dir):], Path: p, Size: int64(len(b)), Mode: "0644"})
			}
		}
		a.fmu.Unlock()
		writeJSON(w, 200, api.FileList{Envelope: api.Envelope{OK: true, Type: "file.list"}, Success: true, Path: dir, Files: fs})
	})
	m.HandleFunc("POST /v1/sync", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.Synced++
		a.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	m.HandleFunc("POST /v1/sshkeys", func(w http.ResponseWriter, r *http.Request) {
		var req api.SSHKeyRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		a.mu.Lock()
		a.keys = append(a.keys, req.Key)
		a.mu.Unlock()
		writeJSON(w, 200, agentapi.SSHInfo{OK: true, User: "user", HostKeys: []string{"ssh-ed25519 AAAAfakehostkey"}})
	})
	m.HandleFunc("GET /v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, agentapi.Metrics{CPUPercent: 12.5, MemTotalMB: 4096, MemUsedMB: 512, DiskTotalGB: 50, DiskUsedGB: 2, Processes: 42, UptimeSeconds: 10})
	})
	m.HandleFunc("POST /v1/desktop/start", func(w http.ResponseWriter, r *http.Request) {
		var req agentapi.DesktopStartRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		a.mu.Lock()
		a.Desktops = append(a.Desktops, req)
		noStream := a.NoStream
		a.mu.Unlock()
		info := agentapi.DesktopStreamInfo{DesktopInfo: agentapi.DesktopInfo{OK: true, Display: ":1", NoVNCPort: 6080, VNCPort: 5901,
			Mode: "desktop", Width: 1920, Height: 1080, Ready: true}, Stream: agentapi.StreamVNC}
		if !noStream {
			info.Stream, info.StreamPort, info.StreamReady = agentapi.StreamSelkies, agentapi.StreamPort, true
		}
		writeJSON(w, 200, info)
	})
	m.HandleFunc("GET /v1/forward", func(w http.ResponseWriter, r *http.Request) {
		port, _ := strconv.Atoi(r.URL.Query().Get("port"))
		up, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			agentErr(w, 502, "connect_failed", err.Error())
			return
		}
		conn, brw := hijack(w, agentapi.UpgradeTCP)
		if conn == nil {
			up.Close()
			return
		}
		go func() { io.Copy(up, brw); up.(*net.TCPConn).CloseWrite() }()
		io.Copy(conn, up)
		conn.Close()
		up.Close()
	})
	m.HandleFunc("GET /v1/pty", func(w http.ResponseWriter, r *http.Request) {
		conn, brw := hijack(w, agentapi.UpgradePTY)
		if conn == nil {
			return
		}
		defer conn.Close()
		_ = agentapi.WriteFrame(conn, agentapi.FrameData, []byte("$ "))
		for {
			kind, payload, err := agentapi.ReadFrame(brw)
			if err != nil {
				return
			}
			if kind != agentapi.FrameData {
				continue
			}
			if strings.Contains(string(payload), "exit") {
				_ = agentapi.WriteFrame(conn, agentapi.FrameExit, agentapi.ExitPayload(0))
				return
			}
			_ = agentapi.WriteFrame(conn, agentapi.FrameData, payload)
		}
	})
	return a.auth(m)
}

func (a *FakeAgent) auth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+a.token {
			agentErr(w, 401, "unauthorized", "bad agent token")
			return
		}
		h.ServeHTTP(w, r)
	})
}

func hijack(w http.ResponseWriter, proto string) (net.Conn, *bufio.ReadWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, nil
	}
	fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n", proto)
	return conn, brw
}

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		return agentapi.HomeDir + p[1:]
	}
	return p
}

func (a *FakeAgent) proc(w http.ResponseWriter, r *http.Request) *fakeProc {
	pid, _ := strconv.Atoi(r.PathValue("pid"))
	a.mu.Lock()
	p := a.procs[pid]
	a.mu.Unlock()
	if p == nil {
		agentErr(w, 404, "process_not_found", "no such process")
	}
	return p
}

func (a *FakeAgent) status(p *fakeProc) api.CommandStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	running := p.rec.Status == "running"
	return api.CommandStatus{Envelope: api.Envelope{OK: true, Type: "command.status"}, Success: !running && p.rec.ExitCode != nil && *p.rec.ExitCode == 0,
		ProcessID: *p.rec.ProcessID, PID: *p.rec.ProcessID, CommandID: p.rec.CommandID, Status: p.rec.Status, Running: running,
		ExitCode: p.rec.ExitCode, Command: p.rec.Command, StartedAt: &p.rec.StartedAt, FinishedAt: p.rec.FinishedAt,
		Stdout: p.stdout, StdoutNextOffset: int64(len(p.stdout))}
}

func (a *FakeAgent) finish(p *fakeProc, code int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.rec.Status != "running" {
		return
	}
	now := time.Now().UTC()
	p.rec.Status, p.rec.ExitCode, p.rec.FinishedAt = "exited", &code, &now
	for i := range a.history {
		if a.history[i].CommandID == p.rec.CommandID {
			a.history[i] = p.rec
		}
	}
	close(p.done)
}

// run interprets the tiny command language.
func (a *FakeAgent) run(cmd string) (string, string, int) {
	f := strings.Fields(cmd)
	if len(f) == 0 {
		return "", "", 0
	}
	switch f[0] {
	case "echo":
		return strings.Join(f[1:], " ") + "\n", "", 0
	case "printf":
		return strings.Join(f[1:], " "), "", 0
	case "cat":
		if len(f) < 2 {
			return "", "", 0
		}
		a.fmu.Lock()
		b, ok := a.files[expand(f[1])]
		a.fmu.Unlock()
		if !ok {
			return "", "cat: " + f[1] + ": No such file or directory\n", 1
		}
		return string(b), "", 0
	case "write":
		if len(f) < 3 {
			return "", "usage: write path text\n", 2
		}
		a.fmu.Lock()
		a.files[expand(f[1])] = []byte(strings.Join(f[2:], " "))
		a.fmu.Unlock()
		return "", "", 0
	case "exit":
		n := 0
		if len(f) > 1 {
			n, _ = strconv.Atoi(f[1])
		}
		return "", "", n
	case "false":
		return "", "", 1
	}
	return "", "", 0
}

func (a *FakeAgent) exec(w http.ResponseWriter, r *http.Request) {
	var req api.CommandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		agentErr(w, 400, "invalid_request", err.Error())
		return
	}
	if req.Command == "whoami" { // reports the user the command runs as
		u := req.User
		if u == "" {
			u = "user"
		}
		req.Command = "echo " + u
	}
	now := time.Now().UTC()
	a.mu.Lock()
	a.nextPID++
	pid := a.nextPID
	id := fmt.Sprintf("cmd_%d", pid)
	a.mu.Unlock()
	cwd := req.Cwd
	if cwd == "" {
		cwd = agentapi.HomeDir
	}
	mode := "sync"
	if req.Stream {
		mode = "stream"
	}
	if req.Detached {
		mode = "detached"
	}
	rec := api.CommandRecord{CommandID: id, Command: req.Command, Cwd: cwd, Mode: mode, Status: "running", StartedAt: now, ProcessID: &pid}
	if req.Detached {
		p := &fakeProc{rec: rec, done: make(chan struct{})}
		a.mu.Lock()
		a.procs[pid] = p
		a.history = append(a.history, rec)
		a.mu.Unlock()
		go func() {
			f := strings.Fields(req.Command)
			if len(f) == 2 && f[0] == "sleep" {
				n, _ := strconv.ParseFloat(f[1], 64)
				time.Sleep(time.Duration(n * float64(time.Second)))
			}
			out, _, code := a.run(req.Command)
			a.mu.Lock()
			p.stdout = out
			a.mu.Unlock()
			a.fmu.Lock()
			a.files["/var/lib/ship-agent/processes/"+id+"/stdout.log"] = []byte(out)
			a.fmu.Unlock()
			a.finish(p, code)
		}()
		writeJSON(w, 200, api.DetachedCommand{Envelope: api.Envelope{OK: true, Type: "command.started"}, Success: true, CommandID: id,
			ProcessID: pid, PID: pid, Command: req.Command, Cwd: cwd, StartedAt: now})
		return
	}
	out, errOut, code := a.run(req.Command)
	fin := time.Now().UTC()
	rec.Status, rec.ExitCode, rec.FinishedAt = "exited", &code, &fin
	rec.StdoutBytes, rec.StderrBytes = int64(len(out)), int64(len(errOut))
	a.mu.Lock()
	a.history = append(a.history, rec)
	a.mu.Unlock()
	a.fmu.Lock()
	a.files["/var/lib/ship-agent/processes/"+id+"/stdout.log"] = []byte(out)
	a.fmu.Unlock()
	if req.Stream {
		w.Header().Set("Content-Type", "application/x-ndjson")
		enc := json.NewEncoder(w)
		_ = enc.Encode(api.CommandStreamEvent{Type: "attached", ProcessID: pid, CommandID: id, Status: "running"})
		if out != "" {
			_ = enc.Encode(api.CommandStreamEvent{Type: "stdout", Data: out, NextOffset: int64(len(out))})
		}
		if errOut != "" {
			_ = enc.Encode(api.CommandStreamEvent{Type: "stderr", Data: errOut, NextOffset: int64(len(errOut))})
		}
		_ = enc.Encode(api.CommandStreamEvent{Type: "exit", ProcessID: pid, CommandID: id, ExitCode: &code, Status: "exited"})
		return
	}
	writeJSON(w, 200, api.CommandResult{Envelope: api.Envelope{OK: true, Type: "command.result"}, Success: code == 0, CommandID: id,
		ExitCode: &code, Stdout: out, Stderr: errOut, Cwd: cwd, StartedAt: now, FinishedAt: &fin})
}

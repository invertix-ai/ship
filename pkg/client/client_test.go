package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

func newTestClient(t *testing.T, h http.Handler) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(srv.URL, "ship_test", WithRetries(3, time.Millisecond, 5*time.Millisecond))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, status int, code, msg string, retry int) {
	writeJSON(w, status, api.ErrorBody{Type: "error", Status: status, Code: code, Message: msg, RetryAfterSeconds: retry,
		Error: api.ErrorDetail{Code: code, Message: msg, Status: status}})
}

func TestCreateRetriesWithSameIdempotencyKey(t *testing.T) {
	var calls atomic.Int32
	var keys []string
	var mu sync.Mutex
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/sandboxes" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer ship_test" {
			t.Errorf("auth header %q", got)
		}
		mu.Lock()
		keys = append(keys, r.Header.Get(api.HeaderIdempotencyKey))
		mu.Unlock()
		if calls.Add(1) < 3 {
			apiError(w, 503, "unavailable", "busy", 0)
			return
		}
		var req api.CreateSandboxRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeJSON(w, 201, api.SandboxResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.created"},
			Sandbox: api.Sandbox{ID: "sb_abc123", Type: req.Type, State: api.StateProvisioning}})
	}))
	resp, err := c.CreateSandbox(context.Background(), &api.CreateSandboxRequest{Type: "small"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Sandbox.ID != "sb_abc123" || resp.Sandbox.Type != "small" {
		t.Fatalf("bad response %+v", resp.Sandbox)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
	if keys[0] == "" || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatalf("idempotency keys differ or empty: %v", keys)
	}
}

func TestNoRetryForNonIdempotentPost(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		apiError(w, 503, "unavailable", "busy", 0)
	}))
	_, err := c.Exec(context.Background(), "sb_1", &api.CommandRequest{Command: "true"})
	if err == nil || calls.Load() != 1 {
		t.Fatalf("err=%v calls=%d, want an error after 1 call", err, calls.Load())
	}
}

func TestTypedErrors(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sandboxes/missing":
			w.Header().Set("X-Request-Id", "req_1")
			apiError(w, 404, "not_found", "no sandbox missing", 0)
		case "/api/v1/limits":
			apiError(w, 429, "rate_limited", "slow down", 7)
		default:
			w.WriteHeader(500)
			io.WriteString(w, "plain failure")
		}
	}))
	c.maxRetries = 0
	ctx := context.Background()
	_, err := c.GetSandbox(ctx, "missing")
	e, ok := AsError(err)
	if !ok || e.Status != 404 || e.Code != "not_found" || e.Message != "no sandbox missing" || e.RequestID != "req_1" || !IsNotFound(err) {
		t.Fatalf("bad error %#v", err)
	}
	_, err = c.Limits(ctx)
	if e, _ := AsError(err); e == nil || e.RetryAfter != 7*time.Second || !IsRateLimited(err) {
		t.Fatalf("bad 429 error %#v", err)
	}
	_, err = c.Me(ctx)
	if e, _ := AsError(err); e == nil || e.Code != "server_error" || e.Message != "plain failure" {
		t.Fatalf("bad 500 error %#v", err)
	}
}

func TestRetry429ThenSuccess(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			apiError(w, 429, "rate_limited", "slow down", 0)
			return
		}
		writeJSON(w, 200, api.LimitsResponse{Plan: "free", CanStart: true})
	}))
	l, err := c.Limits(context.Background())
	if err != nil || l.Plan != "free" || calls.Load() != 2 {
		t.Fatalf("l=%+v err=%v calls=%d", l, err, calls.Load())
	}
}

func TestDeleteSendsConfirmHeaderAndOrg(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.Header.Get(api.HeaderConfirmDelete) != "sb_x" || r.Header.Get(api.HeaderOrg) != "acme" {
			apiError(w, 400, "bad", "missing headers", 0)
			return
		}
		writeJSON(w, 202, api.DeletionResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.deleting"}, Operation: &api.DeletionOperation{ID: "del_1"}})
	}))
	c.org = "acme"
	r, err := c.DeleteSandbox(context.Background(), "sb_x")
	if err != nil || r.Operation.ID != "del_1" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}

func TestBaseURLForms(t *testing.T) {
	for _, in := range []string{"https://api.example.com", "https://api.example.com/", "https://api.example.com/api/v1", "api.example.com"} {
		c := New(in, "")
		if got := c.url(&request{path: "/me"}); got != "https://api.example.com/api/v1/me" {
			t.Errorf("%q -> %q", in, got)
		}
	}
	c := New("http://localhost:8080", "")
	if got := c.url(&request{path: "/llms.txt", raw: true}); got != "http://localhost:8080/llms.txt" {
		t.Errorf("raw path -> %q", got)
	}
}

func TestExecStreamNDJSON(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.CommandRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream || req.Command != "echo hi" {
			t.Errorf("bad request %+v", req)
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		zero := 0
		for _, ev := range []api.CommandStreamEvent{{Type: "stdout", Data: "hi\n"}, {Type: "heartbeat"}, {Type: "exit", ExitCode: &zero}} {
			b, _ := json.Marshal(ev)
			w.Write(append(b, '\n'))
			w.(http.Flusher).Flush()
		}
	}))
	s, err := c.ExecStream(context.Background(), "sb_1", &api.CommandRequest{Command: "echo hi"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var types []string
	for {
		ev, err := s.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
	}
	if strings.Join(types, ",") != "stdout,heartbeat,exit" {
		t.Fatalf("types %v", types)
	}
}

// TestRunCommandReattaches checks that RunCommand resumes from offsets after a dropped stream.
func TestRunCommandReattaches(t *testing.T) {
	var attaches atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/sandboxes/sb_1/commands", func(w http.ResponseWriter, r *http.Request) {
		var req api.CommandRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Detached {
			t.Errorf("RunCommand must start detached")
		}
		writeJSON(w, 200, api.DetachedCommand{CommandID: "cmd_1", ProcessID: 7})
	})
	mux.HandleFunc("GET /api/v1/sandboxes/sb_1/commands/7/stream", func(w http.ResponseWriter, r *http.Request) {
		n := attaches.Add(1)
		enc := json.NewEncoder(w)
		if n == 1 {
			if r.URL.Query().Get("stdoutOffset") != "0" {
				t.Errorf("first attach offset %q", r.URL.Query().Get("stdoutOffset"))
			}
			enc.Encode(api.CommandStreamEvent{Type: "attached", CommandID: "cmd_1"})
			enc.Encode(api.CommandStreamEvent{Type: "stdout", Data: "part1 ", NextOffset: 6})
			return // drop without exit
		}
		if got := r.URL.Query().Get("stdoutOffset"); got != "6" {
			t.Errorf("reattach stdoutOffset = %q, want 6", got)
		}
		three := 3
		enc.Encode(api.CommandStreamEvent{Type: "stdout", Data: "part2", NextOffset: 11})
		enc.Encode(api.CommandStreamEvent{Type: "stderr", Data: "oops"})
		enc.Encode(api.CommandStreamEvent{Type: "exit", ExitCode: &three})
	})
	mux.HandleFunc("GET /api/v1/sandboxes/sb_1/commands/7", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, api.CommandStatus{ProcessID: 7, Running: true, Status: "running"})
	})
	c := newTestClient(t, mux)
	var out, errOut bytes.Buffer
	code, err := c.RunCommand(context.Background(), "sb_1", &api.CommandRequest{Command: "x"}, &out, &errOut)
	if err != nil {
		t.Fatal(err)
	}
	if code != 3 || out.String() != "part1 part2" || errOut.String() != "oops" {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

func TestRunCommandTimeoutKills(t *testing.T) {
	var killed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/sandboxes/sb_1/commands", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, api.DetachedCommand{CommandID: "cmd_1", ProcessID: 9})
	})
	mux.HandleFunc("GET /api/v1/sandboxes/sb_1/commands/9/stream", func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("DELETE /api/v1/sandboxes/sb_1/commands/9", func(w http.ResponseWriter, r *http.Request) {
		killed.Store(true)
		writeJSON(w, 200, api.CommandStopped{ProcessID: 9, Signaled: true})
	})
	c := newTestClient(t, mux)
	res, err := c.RunCommandResult(context.Background(), "sb_1", &api.CommandRequest{Command: "sleep 100", TimeoutSeconds: 1}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.ExitCode != ExitTimedOut || !killed.Load() {
		t.Fatalf("res=%+v killed=%v", res, killed.Load())
	}
}

func TestWaitReady(t *testing.T) {
	var n atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := api.StateProvisioning
		if n.Add(1) >= 3 {
			st = api.StateReady
		}
		writeJSON(w, 200, api.SandboxResponse{Sandbox: api.Sandbox{ID: "sb_1", State: st}})
	}))
	sb, err := c.WaitReady(context.Background(), "sb_1")
	if err != nil || sb.State != api.StateReady {
		t.Fatalf("sb=%+v err=%v", sb, err)
	}
}

func TestWaitReadyError(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg := "no capacity"
		writeJSON(w, 200, api.SandboxResponse{Sandbox: api.Sandbox{ID: "sb_1", State: api.StateError, Error: &msg}})
	}))
	_, err := c.WaitReady(context.Background(), "sb_1")
	if e, ok := AsError(err); !ok || e.Code != "sandbox_error" || e.Message != "no capacity" {
		t.Fatalf("err=%v", err)
	}
}

// TestUploadDownloadDir round-trips a folder through a fake artifacts endpoint.
func TestUploadDownloadDir(t *testing.T) {
	var stored []byte
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/sandboxes/sb_1/artifacts", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("extract") != "1" || r.URL.Query().Get("path") != "/home/user/proj" {
			t.Errorf("bad query %s", r.URL.RawQuery)
		}
		stored, _ = io.ReadAll(r.Body)
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /api/v1/sandboxes/sb_1/artifacts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-tar")
		w.Write(stored)
	})
	c := newTestClient(t, mux)
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "sub", "deep"), 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644)
	os.WriteFile(filepath.Join(src, "sub", "deep", "b.sh"), []byte("#!/bin/sh\necho b"), 0o755)
	os.MkdirAll(filepath.Join(src, "node_modules"), 0o755)
	os.WriteFile(filepath.Join(src, "node_modules", "x"), []byte("skip"), 0o644)
	ctx := context.Background()
	err := c.UploadDir(ctx, "sb_1", src, "/home/user/proj", &UploadOptions{Exclude: func(rel string, _ os.DirEntry) bool { return rel == "node_modules" }})
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := c.DownloadDir(ctx, "sb_1", "/home/user/proj", dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "sub", "deep", "b.sh")); string(b) != "#!/bin/sh\necho b" {
		t.Fatalf("b.sh = %q", b)
	}
	if st, err := os.Stat(filepath.Join(dst, "sub", "deep", "b.sh")); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("mode lost: %v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("excluded folder was uploaded")
	}
}

func TestExtractTarContainsDotDot(t *testing.T) {
	evil := tarWith(t, "../evil.txt", "x")
	parent := t.TempDir()
	dst := filepath.Join(parent, "out")
	if err := ExtractTar(bytes.NewReader(evil), dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parent, "evil.txt")); !os.IsNotExist(err) {
		t.Fatal("entry escaped the destination folder")
	}
	if b, err := os.ReadFile(filepath.Join(dst, "evil.txt")); err != nil || string(b) != "x" {
		t.Fatalf("contained entry missing: %q %v", b, err)
	}
}

func tarWith(t *testing.T, name, content string) []byte {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "f"), []byte(content), 0o644)
	var buf bytes.Buffer
	if err := WriteTar(&buf, dir, nil); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	copy(b[0:100], append([]byte(name), make([]byte, 100-len(name))...))
	// Fix the header checksum after renaming the entry.
	var sum int64
	for i := 0; i < 512; i++ {
		if i >= 148 && i < 156 {
			sum += ' '
		} else {
			sum += int64(b[i])
		}
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

func TestFollowEventsAndPromptAndWait(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/sandboxes/sb_1/prompt", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, api.PromptResponse{PromptID: "pr_1", Status: "queued"})
	})
	mux.HandleFunc("GET /api/v1/sandboxes/sb_1/events", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("follow") != "1" || r.URL.Query().Get("prompt") != "pr_1" {
			t.Errorf("bad query %s", r.URL.RawQuery)
		}
		enc := json.NewEncoder(w)
		task := "pr_1"
		enc.Encode(api.Event{Type: "heartbeat"})
		enc.Encode(api.Event{Type: "message", TaskID: &task, Data: map[string]any{"text": "working"}})
		enc.Encode(api.Event{Type: "turn.completed", TaskID: &task})
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/sandboxes/sb_1/prompts/pr_1", func(w http.ResponseWriter, r *http.Request) {
		res := "done!"
		writeJSON(w, 200, api.PromptResponse{PromptID: "pr_1", PromptRun: api.PromptRun{PromptID: "pr_1", Status: "finished", Done: true, Result: &res}})
	})
	c := newTestClient(t, mux)
	var seen []string
	_, run, err := c.PromptAndWait(context.Background(), "sb_1", &api.PromptRequest{Prompt: "go"}, func(e *api.Event) { seen = append(seen, e.Type) })
	if err != nil {
		t.Fatal(err)
	}
	if *run.Result != "done!" || strings.Join(seen, ",") != "message,turn.completed" {
		t.Fatalf("run=%+v seen=%v", run, seen)
	}
}

func TestDialForwardWebSocket(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sandboxes/sb_1/forward", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ship_test" || r.URL.Query().Get("port") != "8080" {
			http.Error(w, "bad", 401)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		typ, b, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		conn.Write(r.Context(), typ, append([]byte("echo:"), b...))
	})
	c := newTestClient(t, mux)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	nc, err := c.DialForward(ctx, "sb_1", 8080)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	nc.Write([]byte("ping"))
	buf := make([]byte, 64)
	n, err := nc.Read(buf)
	if err != nil || string(buf[:n]) != "echo:ping" {
		t.Fatalf("got %q err=%v", buf[:n], err)
	}
	// A refused upgrade surfaces as a typed error.
	if _, err := c.DialForward(ctx, "sb_1", 1); err == nil {
		t.Fatal("expected an error")
	} else if e, ok := AsError(err); !ok || e.Status != 401 {
		t.Fatalf("err = %#v", err)
	}
}

func TestDocs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /llms.txt", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "# Ship\n- [CLI](/docs/cli.md)\n") })
	mux.HandleFunc("GET /docs/cli.md", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "# CLI\n") })
	c := newTestClient(t, mux)
	idx, err := c.DocsIndex(context.Background())
	if err != nil || !strings.Contains(idx, "/docs/cli.md") {
		t.Fatalf("idx=%q err=%v", idx, err)
	}
	for _, p := range []string{"cli", "/docs/cli.md", "docs/cli"} {
		if page, err := c.DocsPage(context.Background(), p); err != nil || page != "# CLI\n" {
			t.Fatalf("%s: page=%q err=%v", p, page, err)
		}
	}
}

func TestAgentAuthWait(t *testing.T) {
	var polls atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if polls.Add(1) < 2 {
			writeJSON(w, 202, api.AgentAuthPoll{Status: "pending"})
			return
		}
		writeJSON(w, 200, api.AgentAuthPoll{Status: "claimed", Secret: "ship_new"})
	}))
	start := &api.AgentAuthStart{PollToken: "pt", Interval: 0}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	key, err := c.AgentAuthWait(ctx, start)
	if err != nil || key != "ship_new" {
		t.Fatalf("key=%q err=%v", key, err)
	}
}

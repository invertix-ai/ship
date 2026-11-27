package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// fake is a tiny Ship API that records the requests it gets.
type fake struct {
	t    *testing.T
	mux  *http.ServeMux
	srv  *httptest.Server
	mu   sync.Mutex
	reqs map[string][]byte // "METHOD path" -> last body
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, mux: http.NewServeMux(), reqs: map[string][]byte{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		buf.ReadFrom(r.Body)
		f.mu.Lock()
		f.reqs[r.Method+" "+r.URL.Path] = buf.Bytes()
		f.mu.Unlock()
		r.Body = readCloser{bytes.NewReader(buf.Bytes())}
		f.mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	f.handle("GET /api/v1/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ship_good" {
			apiErr(w, 401, "unauthorized", "bad key")
			return
		}
		reply(w, 200, api.MeResponse{Envelope: api.Envelope{OK: true, Type: "user.info"}, User: api.User{ID: "usr_1", Login: "alice"}})
	})
	return f
}

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }

func (f *fake) handle(pattern string, h http.HandlerFunc) { f.mux.HandleFunc(pattern, h) }

func (f *fake) body(key string, v any) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.reqs[key]
	if !ok {
		f.t.Fatalf("no request %s (got %v)", key, keys(f.reqs))
	}
	if err := json.Unmarshal(b, v); err != nil {
		f.t.Fatalf("decode %s body %q: %v", key, b, err)
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func apiErr(w http.ResponseWriter, status int, code, msg string) {
	reply(w, status, api.ErrorBody{Type: "error", Status: status, Code: code, Message: msg})
}

type run struct {
	code   int
	stdout string
	stderr string
}

// lines decodes stdout as JSON Lines.
func (r run) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(r.stdout), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %q (%v)", l, err)
		}
		out = append(out, m)
	}
	return out
}

type env struct {
	t     *testing.T
	f     *fake
	dir   string
	tty   bool
	stdin string
	vars  map[string]string
}

func newEnv(t *testing.T) *env {
	f := newFake(t)
	dir := t.TempDir()
	return &env{t: t, f: f, dir: dir, vars: map[string]string{
		"SHIP_CONFIG_DIR": dir, "SHIP_API_URL": f.srv.URL, "SHIP_API_KEY": "ship_good",
	}}
}

func (e *env) run(args ...string) run {
	var out, errb bytes.Buffer
	app := &App{Stdin: strings.NewReader(e.stdin), Stdout: &out, Stderr: &errb, IsTTY: e.tty, Version: "test",
		Getenv: func(k string) string { return e.vars[k] }}
	code := app.Main(context.Background(), args)
	return run{code, out.String(), errb.String()}
}

func (e *env) config() *Config {
	b, err := os.ReadFile(filepath.Join(e.dir, "config.json"))
	if err != nil {
		e.t.Fatal(err)
	}
	var c Config
	json.Unmarshal(b, &c)
	return &c
}

func sandbox(id string, st api.SandboxState) api.Sandbox {
	return api.Sandbox{ID: id, Name: "box", State: st, Type: "small", VCPU: 2, MemoryGB: 4}
}

func TestNewPrintsCreatedThenReadyAndSetsCurrent(t *testing.T) {
	e := newEnv(t)
	e.f.handle("POST /api/v1/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.HeaderIdempotencyKey) == "" {
			t.Error("missing Idempotency-Key")
		}
		reply(w, 201, api.SandboxResponse{Sandbox: sandbox("sb_abc123", api.StateProvisioning)})
	})
	e.f.handle("GET /api/v1/sandboxes/sb_abc123", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, api.SandboxResponse{Sandbox: sandbox("sb_abc123", api.StateReady)})
	})
	r := e.run("new", "--type", "small", "--label", "team=core", "-e", "A=1", "--ttl", "2h", "--allow", "github.com")
	if r.code != 0 {
		t.Fatalf("exit %d: %s %s", r.code, r.stdout, r.stderr)
	}
	ls := r.lines(t)
	if len(ls) != 2 || ls[0]["event"] != "created" || ls[1]["event"] != "ready" || ls[1]["id"] != "sb_abc123" {
		t.Fatalf("lines %v", ls)
	}
	var req api.CreateSandboxRequest
	e.f.body("POST /api/v1/sandboxes", &req)
	if req.Type != "small" || req.Labels["team"] != "core" || req.Env["A"] != "1" || *req.TTLSeconds != 7200 ||
		req.Network == nil || req.Network.Mode != "allow" || req.Network.Allow[0] != "github.com" {
		t.Fatalf("request %+v", req)
	}
	if e.config().Current != "sb_abc123" {
		t.Fatal("current not saved")
	}
}

func TestExecExitCodeAndCurrent(t *testing.T) {
	e := newEnv(t)
	os.WriteFile(filepath.Join(e.dir, "config.json"), []byte(`{"current":"sb_cur1234"}`), 0o600)
	e.f.handle("POST /api/v1/sandboxes/sb_cur1234/commands", func(w http.ResponseWriter, r *http.Request) {
		three := 3
		reply(w, 200, api.CommandResult{Envelope: api.Envelope{OK: true, Type: "command.result"}, ExitCode: &three, Stdout: "out"})
	})
	r := e.run("exec", "ls -la")
	if r.code != 3 {
		t.Fatalf("exit %d, want 3 (%s)", r.code, r.stderr)
	}
	var req api.CommandRequest
	e.f.body("POST /api/v1/sandboxes/sb_cur1234/commands", &req)
	if req.Command != "ls -la" || req.TimeoutSeconds != 30 {
		t.Fatalf("request %+v", req)
	}
	if ls := r.lines(t); ls[0]["stdout"] != "out" {
		t.Fatalf("output %v", ls)
	}
	// Explicit id, argv quoting, root and cwd.
	e.f.handle("POST /api/v1/sandboxes/sb_other99/commands", func(w http.ResponseWriter, r *http.Request) {
		zero := 0
		reply(w, 200, api.CommandResult{ExitCode: &zero})
	})
	r = e.run("exec", "sb_other99", "--root", "--cwd", "app", "--", "echo", "it's", "a b")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	e.f.body("POST /api/v1/sandboxes/sb_other99/commands", &req)
	if req.Command != `echo 'it'\''s' 'a b'` || req.User != "root" || req.Cwd != "app" {
		t.Fatalf("request %+v", req)
	}
}

func TestJSONErrorLine(t *testing.T) {
	e := newEnv(t)
	e.f.handle("GET /api/v1/sandboxes/sb_missing", func(w http.ResponseWriter, r *http.Request) {
		apiErr(w, 404, "not_found", "no such sandbox")
	})
	r := e.run("info", "sb_missing")
	if r.code != 1 {
		t.Fatalf("exit %d", r.code)
	}
	ls := r.lines(t)
	last := ls[len(ls)-1]
	if last["event"] != "error" || last["code"] != "not_found" || last["status"] != float64(404) || last["error"] != "no such sandbox" {
		t.Fatalf("error line %v", last)
	}
	// Human mode: message on stderr, nothing on stdout.
	e.tty = true
	r = e.run("info", "sb_missing")
	if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, "no such sandbox") {
		t.Fatalf("human error: %+v", r)
	}
}

func TestUsageErrors(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{{"exec", "--nope"}, {"delete", "sb_abc123"}, {"rename", "only-one"}, {"bogus-command"}} {
		if r := e.run(args...); r.code != 2 {
			t.Errorf("%v: exit %d, want 2 (stderr %q)", args, r.code, r.stderr)
		}
	}
}

func TestLoginKeyStdin(t *testing.T) {
	e := newEnv(t)
	delete(e.vars, "SHIP_API_KEY")
	e.stdin = "ship_good\n"
	r := e.run("login", "--key-stdin")
	if r.code != 0 {
		t.Fatalf("exit %d: %s %s", r.code, r.stdout, r.stderr)
	}
	if c := e.config(); c.Token != "ship_good" {
		t.Fatalf("token not saved: %+v", c)
	}
	st, _ := os.Stat(filepath.Join(e.dir, "config.json"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", st.Mode().Perm())
	}
	e.stdin = "ship_bad"
	if r := e.run("login", "--key-stdin"); r.code != 1 || !strings.Contains(r.stdout, `"code":"unauthorized"`) {
		t.Fatalf("bad key accepted: %+v", r)
	}
	if r := e.run("status"); r.code != 0 || !strings.Contains(r.stdout, `"login":"alice"`) {
		t.Fatalf("status: %+v", r)
	}
}

func TestAgentLoginNoWaitThenWait(t *testing.T) {
	e := newEnv(t)
	delete(e.vars, "SHIP_API_KEY")
	e.f.handle("POST /api/v1/agent-auth/start", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, api.AgentAuthStart{ClaimCode: "ABCD-1234", ClaimURL: "https://ship.example/claim/ABCD-1234", PollToken: "pt_1", Interval: 1})
	})
	e.f.handle("POST /api/v1/agent-auth/poll", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, api.AgentAuthPoll{Status: "claimed", Secret: "ship_good"})
	})
	r := e.run("login", "--no-wait")
	if r.code != 0 || !strings.Contains(r.stdout, `"event":"claim"`) || !strings.Contains(r.stdout, "ABCD-1234") {
		t.Fatalf("no-wait: %+v", r)
	}
	if e.config().PendingLogin == nil {
		t.Fatal("pending login not saved")
	}
	r = e.run("login", "--wait")
	if r.code != 0 || !strings.Contains(r.stdout, `"event":"logged_in"`) {
		t.Fatalf("wait: %+v", r)
	}
	if c := e.config(); c.Token != "ship_good" || c.PendingLogin != nil {
		t.Fatalf("config %+v", c)
	}
}

func TestListHumanTable(t *testing.T) {
	e := newEnv(t)
	e.tty = true
	e.f.handle("GET /api/v1/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != "ready" || r.URL.Query().Get("label") != "team=core" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		reply(w, 200, api.SandboxListResponse{Sandboxes: []api.Sandbox{sandbox("sb_aaaa1111", api.StateReady)}})
	})
	r := e.run("list", "--state", "ready", "--label", "team=core")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "ID") || !strings.Contains(r.stdout, "sb_aaaa1111") || !strings.Contains(r.stdout, "ready") {
		t.Fatalf("table:\n%s\n%s", r.stdout, r.stderr)
	}
}

func TestNetworkSetAndDeleteYes(t *testing.T) {
	e := newEnv(t)
	e.f.handle("PUT /api/v1/sandboxes/sb_net12345/network", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, api.NetworkResponse{Network: api.NetworkPolicy{Mode: "allow", Status: "enforced"}})
	})
	e.f.handle("GET /api/v1/caller-address", func(w http.ResponseWriter, r *http.Request) {
		ip := "203.0.113.9"
		reply(w, 200, api.CallerAddress{Address: &ip})
	})
	r := e.run("network", "set", "sb_net12345", "allow", "--allow", "github.com", "--allow-from", "me")
	if r.code != 0 {
		t.Fatalf("exit %d: %s %s", r.code, r.stdout, r.stderr)
	}
	var req api.NetworkPolicyRequest
	e.f.body("PUT /api/v1/sandboxes/sb_net12345/network", &req)
	if req.Mode != "allow" || req.Allow[0] != "github.com" || req.Inbound != "ship-only" || req.InboundAllow[0] != "203.0.113.9" {
		t.Fatalf("request %+v", req)
	}
	e.f.handle("DELETE /api/v1/sandboxes/sb_net12345", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.HeaderConfirmDelete) != "sb_net12345" {
			apiErr(w, 400, "confirm", "missing confirm")
			return
		}
		reply(w, 202, api.DeletionResponse{Operation: &api.DeletionOperation{ID: "del_1"}})
	})
	if r := e.run("delete", "sb_net12345", "--yes"); r.code != 0 || !strings.Contains(r.stdout, `"event":"deleted"`) {
		t.Fatalf("delete: %+v", r)
	}
}

func TestSelfAlias(t *testing.T) {
	e := newEnv(t)
	e.vars["SHIP_SANDBOX_ID"] = "sb_self9999"
	e.f.handle("GET /api/v1/sandboxes/sb_self9999", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, api.SandboxResponse{Sandbox: sandbox("sb_self9999", api.StateReady)})
	})
	if r := e.run("info", "self"); r.code != 0 || !strings.Contains(r.stdout, "sb_self9999") {
		t.Fatalf("%+v", r)
	}
	delete(e.vars, "SHIP_SANDBOX_ID")
	if r := e.run("info", "self"); r.code != 2 {
		t.Fatalf("self outside a sandbox: %+v", r)
	}
}

// TestEveryCommandHasExample keeps --help useful for agents.
func TestEveryCommandHasExample(t *testing.T) {
	app := &App{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if !c.Hidden && c.Name() != "help" && c.Name() != "completion" && c.Parent() != nil && c.Parent().Name() != "completion" {
			if strings.TrimSpace(c.Example) == "" {
				t.Errorf("%q has no Example", c.CommandPath())
			}
			if c.Short == "" {
				t.Errorf("%q has no Short", c.CommandPath())
			}
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(app.NewRoot())
}

func TestHelpers(t *testing.T) {
	if got := shellJoin([]string{"npm test"}); got != "npm test" {
		t.Errorf("single arg: %q", got)
	}
	if got := shellJoin([]string{"bash", "-lc", "echo $HOME"}); got != `bash -lc 'echo $HOME'` {
		t.Errorf("argv: %q", got)
	}
	for in, want := range map[string]int{"3600": 3600, "90m": 5400, "2h": 7200, "7d": 604800} {
		if got, err := parseTTL(in); err != nil || got != want {
			t.Errorf("parseTTL(%q) = %d, %v", in, got, err)
		}
	}
	for in, want := range map[string][2]string{"sb_1:/tmp/x": {"sb_1", "/tmp/x"}, "./a:b": {"", "./a:b"}, "C:\\x": {"", "C:\\x"}, "file.txt": {"", "file.txt"}, "current:": {"current", ""}} {
		id, p := splitRemote(in)
		if id != want[0] || p != want[1] {
			t.Errorf("splitRemote(%q) = %q %q", in, id, p)
		}
	}
	if !looksLikeID("sb_f7k2q9hd") || looksLikeID("ls") || looksLikeID("npm_test now") {
		t.Error("looksLikeID")
	}
	if remotePath("app") != "/home/user/app" || remotePath("~/x") != "/home/user/x" || remotePath("/etc") != "/etc" {
		t.Error("remotePath")
	}
}

func TestSnapshotRmYes(t *testing.T) {
	e := newEnv(t)
	e.f.handle("DELETE /api/v1/saved-snapshots/web-stack", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 202, api.DeletionResponse{Envelope: api.Envelope{OK: true, Type: "snapshot.deleting"}})
	})
	if r := e.run("snapshot", "rm", "web-stack", "--yes"); r.code != 0 {
		t.Fatalf("with --yes: %+v", r)
	}
	if r := e.run("snapshot", "rm", "web-stack"); r.code != 2 {
		t.Fatalf("without --yes, not interactive: exit %d", r.code)
	}
	for _, args := range [][]string{{"env", "rm", "x", "--yes", "--help"}, {"webhook", "remove", "x", "-y", "--help"}, {"api-key", "revoke", "x", "--yes", "--help"}, {"ai", "profile", "rm", "x", "--yes", "--help"}} {
		if r := e.run(args...); r.code != 0 {
			t.Errorf("%v: --yes not accepted: %s", args, r.stderr)
		}
	}
}

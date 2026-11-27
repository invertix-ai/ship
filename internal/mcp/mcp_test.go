package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

var allTools = []string{
	"sandbox_create", "sandbox_list", "sandbox_get", "sandbox_stop", "sandbox_resume", "sandbox_fork",
	"sandbox_delete", "sandbox_extend", "exec", "exec_background", "command_status", "command_output",
	"command_kill", "read_file", "write_file", "list_files", "search_files", "find_in_files",
	"replace_in_files", "upload_url", "download_url", "expose_port", "desktop_url", "desktop_screenshot",
	"snapshot_save", "snapshot_list", "saved_snapshot_list", "network_set", "agent_prompt", "agent_events",
	"agent_steer", "agent_interrupt", "environment_list", "limits", "docs_search", "docs_read",
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// fakeShip is a minimal Ship API for the tools under test.
func fakeShip(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	sb := func(state api.SandboxState) api.Sandbox {
		return api.Sandbox{ID: "sb_1", Name: "test", State: state, Type: "small", VCPU: 2, MemoryGB: 4, CreatedAt: time.Unix(1700000000, 0)}
	}
	mux.HandleFunc("POST /api/v1/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ship_test" {
			writeJSON(w, 401, api.ErrorBody{Status: 401, Code: "unauthorized", Message: "bad key"})
			return
		}
		var req api.CreateSandboxRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		s := sb(api.StateProvisioning)
		s.Type = req.Type
		writeJSON(w, 201, api.SandboxResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.created"}, Sandbox: s})
	})
	mux.HandleFunc("GET /api/v1/sandboxes/sb_1", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, api.SandboxResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.info"}, Sandbox: sb(api.StateReady)})
	})
	mux.HandleFunc("GET /api/v1/sandboxes/missing", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 404, api.ErrorBody{Type: "error", Status: 404, Code: "sandbox_not_found", Message: "no sandbox missing"})
	})
	mux.HandleFunc("POST /api/v1/sandboxes/sb_1/commands", func(w http.ResponseWriter, r *http.Request) {
		var req api.CommandRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		code := 0
		writeJSON(w, 200, api.CommandResult{Envelope: api.Envelope{OK: true, Type: "command.result"}, Success: true, CommandID: "cmd_1",
			ExitCode: &code, Stdout: "ran: " + req.Command + " as " + req.User + "\n", Stderr: ""})
	})
	mux.HandleFunc("GET /llms.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("# Ship\n\n## Guides\n- [Public URLs](https://ship.example/docs/hosting.md): expose a port on a URL\n- [Forks](https://ship.example/docs/forks.md): copy a sandbox\n"))
	})
	return httptest.NewServer(mux)
}

func connect(t *testing.T, s *sdk.Server) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	st, ct := sdk.NewInMemoryTransports()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func structured[T any](t *testing.T, res *sdk.CallToolResult) T {
	t.Helper()
	var out T
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("decode structured content %s: %v", b, err)
	}
	return out
}

func TestTools(t *testing.T) {
	srv := fakeShip(t)
	defer srv.Close()
	cs := connect(t, NewServer(client.New(srv.URL, "ship_test")))

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tool := range list.Tools {
		have[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("tool %s has no description", tool.Name)
		}
	}
	for _, name := range allTools {
		if !have[name] {
			t.Errorf("missing tool %s", name)
		}
	}

	t.Run("sandbox_create waits for ready", func(t *testing.T) {
		res := call(t, cs, "sandbox_create", map[string]any{"type": "small"})
		if res.IsError {
			t.Fatalf("error: %+v", res.Content)
		}
		out := structured[SandboxOut](t, res)
		if out.Sandbox.ID != "sb_1" || out.Sandbox.State != "ready" {
			t.Fatalf("got %+v", out.Sandbox)
		}
	})

	t.Run("exec", func(t *testing.T) {
		res := call(t, cs, "exec", map[string]any{"id": "sb_1", "command": "echo hi", "root": true})
		if res.IsError {
			t.Fatalf("error: %+v", res.Content)
		}
		out := structured[ExecOut](t, res)
		if out.ExitCode != 0 || out.Stdout != "ran: echo hi as root\n" {
			t.Fatalf("got %+v", out)
		}
	})

	t.Run("api error is a tool error", func(t *testing.T) {
		res := call(t, cs, "sandbox_get", map[string]any{"id": "missing"})
		if !res.IsError {
			t.Fatal("want IsError")
		}
		text := res.Content[0].(*sdk.TextContent).Text
		if !strings.Contains(text, "sandbox_not_found") || !strings.Contains(text, "404") {
			t.Fatalf("message lacks code/status: %s", text)
		}
	})

	t.Run("docs_search", func(t *testing.T) {
		res := call(t, cs, "docs_search", map[string]any{"query": "expose port"})
		out := structured[DocsSearchOut](t, res)
		if len(out.Results) == 0 || out.Results[0].Page != "hosting" {
			t.Fatalf("got %+v", out)
		}
	})
}

func TestDocsServerHasOnlyDocs(t *testing.T) {
	cs := connect(t, NewDocsServer(client.New("http://127.0.0.1:1", "x")))
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 2 {
		t.Fatalf("want 2 docs tools, got %d", len(list.Tools))
	}
}

func TestHTTPHandler(t *testing.T) {
	srv := fakeShip(t)
	defer srv.Close()
	h := httptest.NewServer(NewHTTPHandler(srv.URL, nil))
	defer h.Close()

	resp, err := http.Post(h.URL, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", resp.StatusCode)
	}

	// With a token, a real MCP client can list and call tools over streamable HTTP.
	hc := &http.Client{Transport: bearerRT{token: "ship_test"}}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).
		Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: h.URL, HTTPClient: hc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res := call(t, cs, "sandbox_create", map[string]any{"wait": false})
	if res.IsError {
		t.Fatalf("error: %+v", res.Content[0])
	}
}

type bearerRT struct{ token string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestSearchIndex(t *testing.T) {
	idx := "## CLI\n- [CLI reference](/docs/cli.md): every command\n- [Snapshots](/docs/snapshots.md): save and fork\n"
	hits := searchIndex(idx, "snapshots fork", 5)
	if len(hits) != 1 || hits[0].Page != "snapshots" {
		t.Fatalf("got %+v", hits)
	}
	if got := docPage("https://x/docs/api/sandboxes.md"); got != "api/sandboxes" {
		t.Fatalf("docPage = %q", got)
	}
}

func TestTail(t *testing.T) {
	s, tr := tail(strings.Repeat("a", 10), 4)
	if !tr || !strings.HasSuffix(s, "aaaa") {
		t.Fatalf("tail = %q %v", s, tr)
	}
}

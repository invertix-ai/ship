package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/invertix-ai/ship/pkg/api"
)

// raw sends body bytes as is.
func (c *client) raw(method, path, body string) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestStrictRequestBodies(t *testing.T) {
	c := setup(t)
	var before api.SandboxListResponse
	c.json("GET", "/sandboxes", nil, 200, &before)
	for _, tc := range []struct{ body, want string }{
		{`null`, "not null"},
		{`{"nmae":"x"}`, `unknown field \"nmae\"`},
		{`{"ttlSeconds":"soon"}`, "ttlSeconds must be an integer, not string"},
		{`{"name":"a"} {"name":"b"}`, "unexpected data"},
		{`{"name":`, "unexpected end"},
		{`{"name":"` + strings.Repeat("n", 129) + `"}`, "at most 128"},
	} {
		st, b := c.raw("POST", "/sandboxes", tc.body)
		if st != 400 || !strings.Contains(string(b), tc.want) {
			t.Errorf("create %s: %d %s", tc.body, st, b)
		}
		if strings.Contains(string(b), "Go struct") || strings.Contains(string(b), "api.") {
			t.Errorf("create %s leaks Go types: %s", tc.body, b)
		}
	}
	var after api.SandboxListResponse
	c.json("GET", "/sandboxes", nil, 200, &after)
	if len(after.Sandboxes) != len(before.Sandboxes) {
		t.Fatalf("rejected creates made sandboxes: %d -> %d", len(before.Sandboxes), len(after.Sandboxes))
	}
	// An empty body still creates a default sandbox.
	if st, b := c.raw("POST", "/sandboxes", ""); st != 201 {
		t.Fatalf("empty body: %d %s", st, b)
	}
	// Labels are bounded.
	labels := map[string]string{"k": strings.Repeat("v", 257)}
	if st, _, b := c.do("POST", "/sandboxes", api.CreateSandboxRequest{Labels: labels}, nil); st != 400 {
		t.Fatalf("long label: %d %s", st, b)
	}
}

func TestExecRootDetachAndEnv(t *testing.T) {
	c := setup(t)
	sb := c.create(api.CreateSandboxRequest{Name: "exec"})
	path := "/sandboxes/" + sb.ID + "/commands"
	for body, want := range map[string]string{
		`{"command":"whoami"}`:                           "user\n",
		`{"command":"whoami","root":true}`:               "root\n",
		`{"command":"whoami","user":"root"}`:             "root\n",
		`{"command":"whoami","root":true,"user":"root"}`: "root\n",
	} {
		st, b := c.raw("POST", path, body)
		var res api.CommandResult
		_ = json.Unmarshal(b, &res)
		if st != 200 || res.Stdout != want {
			t.Errorf("%s: %d stdout %q want %q (%s)", body, st, res.Stdout, want, b)
		}
	}
	for body, want := range map[string]string{
		`{"command":"whoami","root":true,"user":"user"}`: "conflicts",
		`{"command":"sleep 1","detach":true}`:            `unknown field \"detach\"`,
		`{"command":"echo","env":{"1BAD":"x"}}`:          "invalid env var name",
	} {
		if st, b := c.raw("POST", path, body); st != 400 || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %s", body, st, b)
		}
	}
	big, _ := json.Marshal(api.CommandRequest{Command: "echo", Env: map[string]string{"BIG": strings.Repeat("x", 1<<20)}})
	if st, b := c.raw("POST", path, string(big)); st != 400 || !strings.Contains(string(b), "at most") {
		t.Fatalf("1 MB env: %d %.200s", st, b)
	}
}

func TestLimitParam(t *testing.T) {
	c := setup(t)
	for _, q := range []string{"abc", "0", "-5", "201", "1.5"} {
		if st, _, b := c.do("GET", "/sandboxes?limit="+q, nil, nil); st != 400 || !strings.Contains(string(b), "limit must be") {
			t.Errorf("limit=%s: %d %s", q, st, b)
		}
	}
	c.json("GET", "/sandboxes?limit=200", nil, 200, nil)
}

func TestForkResponseIDs(t *testing.T) {
	c := setup(t)
	sb := c.create(api.CreateSandboxRequest{Name: "src"})
	var lr api.LifecycleResponse
	c.json("POST", "/sandboxes/"+sb.ID+"/fork?wait=1", api.ForkRequest{Name: "f"}, 201, &lr)
	if lr.Sandbox == nil || lr.ID != lr.Sandbox.ID || lr.ID == sb.ID || lr.SourceID != sb.ID {
		t.Fatalf("fork ids: id=%s sourceId=%s sandbox=%+v (source %s)", lr.ID, lr.SourceID, lr.Sandbox, sb.ID)
	}
}

func TestReadonlyKeySeesOnlyItself(t *testing.T) {
	c := setup(t)
	var other, ro api.APIKeyResponse
	c.json("POST", "/api-keys/scoped", api.CreateAPIKeyRequest{Name: "other", Preset: "ci", TTL: "1d"}, 201, &other)
	c.json("POST", "/api-keys/scoped", api.CreateAPIKeyRequest{Name: "ro", Preset: "readonly", TTL: "1d"}, 201, &ro)
	c.key = ro.Secret
	var l struct {
		APIKeys []api.APIKey `json:"apiKeys"`
	}
	st, _, b := c.do("GET", "/api-keys", nil, nil)
	if st != 200 {
		t.Fatalf("list as readonly: %d %s", st, b)
	}
	_ = json.Unmarshal(b, &l)
	if len(l.APIKeys) != 1 || l.APIKeys[0].ID != ro.APIKey.ID {
		t.Fatalf("readonly key listed %s", b)
	}
}

func TestRemoteMCPBehindProxyHost(t *testing.T) {
	c := setup(t)
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}}})
	req, _ := http.NewRequest("POST", c.srv.URL+"/mcp", bytes.NewReader(b))
	req.Host = "ship.example.com" // as forwarded by the edge proxy to the loopback listener
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(out), "serverInfo") {
		t.Fatalf("mcp with public Host: %d %s", resp.StatusCode, out)
	}
}

func TestPrivateIPOnlyForExec(t *testing.T) {
	c := setup(t)
	sb := c.create(api.CreateSandboxRequest{Name: "ip"})
	if sb.IP == nil || *sb.IP == "" {
		t.Fatalf("admin view has no ip: %+v", sb)
	}
	var ro api.APIKeyResponse
	c.json("POST", "/api-keys/scoped", api.CreateAPIKeyRequest{Name: "ro", Preset: "readonly", TTL: "1d"}, 201, &ro)
	c.key = ro.Secret
	var got api.SandboxResponse
	c.json("GET", "/sandboxes/"+sb.ID, nil, 200, &got)
	if got.Sandbox.IP != nil {
		t.Fatalf("readonly key sees ip %q", *got.Sandbox.IP)
	}
	var list api.SandboxListResponse
	c.json("GET", "/sandboxes", nil, 200, &list)
	for _, s := range list.Sandboxes {
		if s.IP != nil {
			t.Fatalf("readonly list shows ip for %s", s.ID)
		}
	}
}

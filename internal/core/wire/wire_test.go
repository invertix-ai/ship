package wire_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/VishiATChoudhary/ship/internal/core/coretest"
	"github.com/VishiATChoudhary/ship/internal/core/wire"
	"github.com/VishiATChoudhary/ship/internal/server"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func TestWiredCredentialsAndAgents(t *testing.T) {
	e := coretest.New(t)
	s, err := wire.New(context.Background(), e.Core, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := httptest.NewServer(server.New(server.Options{Core: e.Core}).Handler())
	defer srv.Close()
	do := func(method, path string, body any) (int, string) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, srv.URL+api.BasePath+path, rd)
		req.Header.Set("Authorization", "Bearer "+e.AdminKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	st, b := do("GET", "/credential-profiles", nil)
	if st != 200 || !strings.Contains(b, `"isDefault":true`) {
		t.Fatalf("profiles %d %s", st, b)
	}
	st, b = do("PUT", "/credential-profiles/default/keys/anthropic-api-key", api.ValueRequest{Value: "sk-ant-api03-" + strings.Repeat("x", 40)})
	if st != 200 || !strings.Contains(b, "anthropic-api-key") {
		t.Fatalf("set key %d %s", st, b)
	}
	st, b = do("PUT", "/ai-proxy", api.AIProxyRequest{Enabled: true})
	if st != 200 || !strings.Contains(b, `"enabled":true`) {
		t.Fatalf("ai proxy %d %s", st, b)
	}
	st, b = do("GET", "/provider-models", nil)
	if st != 200 || !strings.Contains(b, `"provider.models"`) {
		t.Fatalf("models %d %s", st, b)
	}
	// A sandbox gets a proxy token and harness files, never the real key.
	st, b = do("POST", "/sandboxes?wait=1", api.CreateSandboxRequest{})
	var cr api.SandboxResponse
	json.Unmarshal([]byte(b), &cr)
	if st != 201 || cr.Sandbox.State != api.StateReady {
		t.Fatalf("create %d %s", st, b)
	}
	cfg := e.Driver.Agent(cr.Sandbox.ID).LastConfig()
	raw, _ := json.Marshal(cfg)
	if strings.Contains(string(raw), "sk-ant-api03-") {
		t.Fatal("real API key leaked into the guest config")
	}
	if !strings.Contains(string(raw), "shipai_") && !strings.Contains(string(raw), "/ai/") {
		t.Fatalf("no proxy config in guest env: %v", cfg.Env)
	}
	// The AI proxy rejects unknown tokens.
	resp, _ := http.Post(srv.URL+"/ai/anthropic/v1/messages", "application/json", strings.NewReader("{}"))
	if resp.StatusCode != 401 {
		t.Fatalf("proxy with no token: %d", resp.StatusCode)
	}
	st, b = do("GET", "/sandboxes/"+cr.Sandbox.ID+"/conversations", nil)
	if st != 200 || !strings.Contains(b, "conversation.list") {
		t.Fatalf("conversations %d %s", st, b)
	}
	st, b = do("GET", "/sandboxes/"+cr.Sandbox.ID+"/ai-usage", nil)
	if st != 200 || !strings.Contains(b, "ai_usage.sandbox") {
		t.Fatalf("ai usage %d %s", st, b)
	}
}

package wire_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/internal/ci"
	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/core/coretest"
	"github.com/VishiATChoudhary/ship/internal/core/wire"
	"github.com/VishiATChoudhary/ship/internal/server"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

type harness struct {
	t   *testing.T
	e   *coretest.Env
	srv *httptest.Server
}

func (h *harness) call(method, path, key string, body any, hdr map[string]string) (int, http.Header, []byte) {
	h.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case string:
		rd = strings.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, h.srv.URL+path, rd)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, out
}

func TestShipCIOverHTTP(t *testing.T) {
	e := coretest.New(t)
	var mu sync.Mutex
	var jit []string
	gh := http.NewServeMux()
	gh.HandleFunc("GET /repos/{o}/{r}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token ghp_pat" {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"full_name": r.PathValue("o") + "/" + r.PathValue("r"), "private": true, "html_url": "https://github.com/x"})
	})
	gh.HandleFunc("POST /repos/{o}/{r}/hooks", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		io.WriteString(w, "{}")
	})
	gh.HandleFunc("POST /repos/{o}/{r}/actions/runners/generate-jitconfig", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		jit = append(jit, b["name"].(string))
		mu.Unlock()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"encoded_jit_config": "JIT"})
	})
	fgh := httptest.NewServer(gh)
	defer fgh.Close()
	svc, routes, err := wire.NewCI(e.Core, wire.CIOptions{WebhookSecret: "whsec_ci", GitHubAPIURL: fgh.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, e: e, srv: httptest.NewServer(server.New(server.Options{Core: e.Core, Routes: routes}).Handler())}
	defer h.srv.Close()

	if st, _, b := h.call("POST", "/api/v1/ci/connect", e.AdminKey, api.CIConnectRequest{Token: "ghp_pat", Repo: "acme/api"}, nil); st != 200 || !strings.Contains(string(b), "pat:acme/api") {
		t.Fatalf("connect %d %s", st, b)
	}
	ev, _ := json.Marshal(map[string]any{"action": "queued",
		"workflow_job": map[string]any{"id": 7, "run_id": 1, "name": "test", "workflow_name": "CI", "head_branch": "main", "head_sha": "abc",
			"html_url": "https://github.com/acme/api/runs/1", "labels": []string{"ship-small"}},
		"repository": map[string]any{"full_name": "acme/api", "private": true, "owner": map[string]any{"login": "acme"}},
		"sender":     map[string]any{"login": "dev"}})
	if st, _, b := h.call("POST", "/api/v1/ci/github/webhook", "", ev, map[string]string{"X-GitHub-Event": "workflow_job", "X-Hub-Signature-256": "sha256=bad"}); st == 200 || st == 202 {
		t.Fatalf("bad signature accepted: %d %s", st, b)
	}
	st, _, b := h.call("POST", "/api/v1/ci/github/webhook", "", ev, map[string]string{"X-GitHub-Event": "workflow_job", "X-Hub-Signature-256": ci.Sign("whsec_ci", ev)})
	if st/100 != 2 {
		t.Fatalf("webhook %d %s", st, b)
	}
	svc.Wait()
	// The job got a real (fake-driver) sandbox: no environment, ci labels, runner started.
	sbs, _, _ := e.Core.List(context.Background(), e.Admin, core.ListOptions{})
	if len(sbs) != 1 || sbs[0].Labels["ship.ci.repo"] != "acme/api" || sbs[0].EnvironmentID != nil || len(jit) != 1 {
		t.Fatalf("ci sandbox %+v jit %v", sbs, jit)
	}
	hist, _ := e.Core.CommandHistory(context.Background(), mustSB(t, e, sbs[0].ID), "", "", 10, "")
	if len(hist.Commands) == 0 || !strings.Contains(hist.Commands[0].Command, "actions-runner") {
		t.Fatalf("runner not started: %+v", hist.Commands)
	}
	st, _, b = h.call("GET", "/api/v1/ci", e.AdminKey, nil, nil)
	if st != 200 || !strings.Contains(string(b), "acme/api") {
		t.Fatalf("overview %d %s", st, b)
	}
	// account.admin is needed to connect.
	k, secret, _ := e.Core.MintKey(context.Background(), e.Admin.UserID(), "ro", "", []string{"account.read"}, time.Hour)
	_ = k
	if st, _, _ := h.call("POST", "/api/v1/ci/connect", secret, api.CIConnectRequest{}, nil); st != 403 {
		t.Fatalf("connect with read-only key: %d", st)
	}
}

func mustSB(t *testing.T, e *coretest.Env, id string) *store.Sandbox {
	sb, err := e.Store.GetSandbox(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return sb
}

func TestSignInWithShipOAuth(t *testing.T) {
	e := coretest.New(t)
	osrv, routes := wire.NewOAuth(e.Core, nil)
	h := &harness{t: t, e: e}
	h.srv = httptest.NewServer(server.New(server.Options{Core: e.Core, Routes: routes, MCPAuthenticate: osrv.WWWAuthenticate()}).Handler())
	defer h.srv.Close()

	// /mcp without a token points clients at the OAuth metadata.
	st, hdr, _ := h.call("POST", "/mcp", "", "{}", nil)
	if st != 401 || !strings.Contains(hdr.Get("WWW-Authenticate"), "resource_metadata") {
		t.Fatalf("mcp 401: %d %q", st, hdr.Get("WWW-Authenticate"))
	}
	if st, _, b := h.call("GET", "/.well-known/oauth-authorization-server", "", nil, nil); st != 200 || !strings.Contains(string(b), "authorization_endpoint") {
		t.Fatalf("metadata %d %s", st, b)
	}
	// Dynamic client registration (RFC 7591), as MCP clients do.
	st, _, b := h.call("POST", "/oauth/register", "", map[string]any{"client_name": "Test MCP", "redirect_uris": []string{"http://127.0.0.1:9999/cb"},
		"token_endpoint_auth_method": "none"}, map[string]string{"Content-Type": "application/json"})
	if st != 201 && st != 200 {
		t.Fatalf("register %d %s", st, b)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	json.Unmarshal(b, &reg)

	// The signed-in user (dashboard session cookie) consents.
	if err := e.Core.SetPassword(context.Background(), e.Admin.UserID(), "password123"); err != nil {
		t.Fatal(err)
	}
	_, tok, err := e.Core.Login(context.Background(), "admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	cookie := map[string]string{"Cookie": server.SessionCookie + "=" + tok}
	verifier := "verifier-0123456789-0123456789-0123456789-abcdef"
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {"http://127.0.0.1:9999/cb"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"scope": {"sandbox.read sandbox.exec"}, "state": {"xyz"}}
	// Not signed in: redirect to the dashboard sign-in.
	if st, hdr, _ := h.call("GET", "/oauth/authorize?"+q.Encode(), "", nil, nil); st != 302 || !strings.HasPrefix(hdr.Get("Location"), "/signin?next=") {
		t.Fatalf("authorize signed out %d %s", st, hdr.Get("Location"))
	}
	st, _, page := h.call("GET", "/oauth/authorize?"+q.Encode(), "", nil, cookie)
	if st != 200 {
		t.Fatalf("consent page %d %s", st, page)
	}
	form := url.Values{}
	for _, name := range []string{"csrf", "request", "client_id", "redirect_uri", "code_challenge", "code_challenge_method", "state", "scope", "resource"} {
		if v := hiddenValue(string(page), name); v != "" {
			form.Set(name, v)
		}
	}
	for k, v := range q {
		if form.Get(k) == "" {
			form.Set(k, v[0])
		}
	}
	for _, s := range []string{"sandbox.read", "sandbox.exec"} {
		form.Add("grant", s) // the consent page checkboxes
	}
	form.Set("decision", "allow")
	st, hdr, b = h.call("POST", "/oauth/authorize", "", form.Encode(), map[string]string{"Cookie": cookie["Cookie"], "Content-Type": "application/x-www-form-urlencoded"})
	loc, _ := url.Parse(hdr.Get("Location"))
	if st != 302 || loc == nil || loc.Query().Get("code") == "" {
		t.Fatalf("consent %d %s %s", st, hdr.Get("Location"), b)
	}
	// Code exchange with PKCE.
	tf := url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "redirect_uri": {"http://127.0.0.1:9999/cb"},
		"client_id": {reg.ClientID}, "code_verifier": {verifier}}
	st, _, b = h.call("POST", "/oauth/token", "", tf.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	var tr struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	json.Unmarshal(b, &tr)
	if st != 200 || !strings.HasPrefix(tr.AccessToken, "ship_") {
		t.Fatalf("token %d %s", st, b)
	}
	// The access token is a scoped Ship key: sandbox.read works, create does not.
	if st, _, b := h.call("GET", "/api/v1/sandboxes", tr.AccessToken, nil, nil); st != 200 {
		t.Fatalf("list with oauth token %d %s", st, b)
	}
	if st, _, _ := h.call("POST", "/api/v1/sandboxes", tr.AccessToken, map[string]any{}, nil); st != 403 {
		t.Fatalf("create with read/exec token: %d", st)
	}
	if st, _, b := h.call("GET", "/api/v1/oauth-connections", e.AdminKey, nil, nil); st != 200 || !strings.Contains(string(b), "Test MCP") {
		t.Fatalf("connections %d %s", st, b)
	}
}

// hiddenValue extracts <input type="hidden" name="NAME" value="..."> from the consent page.
func hiddenValue(page, name string) string {
	i := strings.Index(page, `name="`+name+`"`)
	if i < 0 {
		return ""
	}
	rest := page[i:]
	j := strings.Index(rest, `value="`)
	if j < 0 || j > 200 {
		return ""
	}
	rest = rest[j+7:]
	k := strings.Index(rest, `"`)
	if k < 0 {
		return ""
	}
	return htmlUnescape(rest[:k])
}

func htmlUnescape(s string) string {
	return strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&#34;", `"`, "&#39;", "'", "&quot;", `"`).Replace(s)
}

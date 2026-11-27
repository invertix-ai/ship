package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/VishiATChoudhary/ship/internal/core/coretest"
	"github.com/VishiATChoudhary/ship/internal/server"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

type client struct {
	t    *testing.T
	base string
	key  string
	srv  *httptest.Server
	env  *coretest.Env
}

func setup(t *testing.T) *client {
	e := coretest.New(t)
	srv := httptest.NewServer(server.New(server.Options{Core: e.Core}).Handler())
	t.Cleanup(srv.Close)
	return &client{t: t, base: srv.URL + api.BasePath, key: e.AdminKey, srv: srv, env: e}
}

func (c *client) do(method, path string, body any, hdr map[string]string) (int, http.Header, []byte) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

func (c *client) json(method, path string, body any, want int, out any) {
	c.t.Helper()
	st, _, b := c.do(method, path, body, nil)
	if st != want {
		c.t.Fatalf("%s %s: status %d want %d: %s", method, path, st, want, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatalf("decode %s: %v", b, err)
		}
	}
}

func (c *client) create(req api.CreateSandboxRequest) api.Sandbox {
	var out api.SandboxResponse
	c.json("POST", "/sandboxes?wait=1", req, 201, &out)
	if out.Sandbox.State != api.StateReady || !out.OK || out.Type != "sandbox.created" {
		c.t.Fatalf("create: %+v", out)
	}
	return out.Sandbox
}

func TestErrorsAuthAndHeaders(t *testing.T) {
	c := setup(t)
	key := c.key
	c.key = ""
	st, _, b := c.do("GET", "/sandboxes", nil, nil)
	var eb api.ErrorBody
	json.Unmarshal(b, &eb)
	if st != 401 || eb.OK || eb.Type != "error" || eb.Code != "unauthorized" || eb.RequestID == "" || eb.Error.Status != 401 {
		t.Fatalf("401 body %s", b)
	}
	c.key = key
	st, h, _ := c.do("GET", "/sandboxes", nil, nil)
	if st != 200 || h.Get("RateLimit-Limit") == "" || h.Get("RateLimit-Remaining") == "" || h.Get("X-Request-Id") == "" {
		t.Fatalf("headers %v", h)
	}
	st, _, b = c.do("GET", "/nope", nil, nil)
	if st != 404 || !strings.Contains(string(b), `"not_found"`) {
		t.Fatalf("%d %s", st, b)
	}
	c.env.Core.SetRequestLimit(2)
	c.do("GET", "/me", nil, nil)
	st, h, b = c.do("GET", "/me", nil, nil)
	if st != 429 || h.Get("Retry-After") == "" || !strings.Contains(string(b), "retryAfterSeconds") {
		t.Fatalf("429: %d %v %s", st, h, b)
	}
	c.env.Core.SetRequestLimit(10000)
	var health api.Health
	resp, _ := http.Get(c.srv.URL + "/health")
	json.NewDecoder(resp.Body).Decode(&health)
	if !health.OK || health.Driver != "fake" || health.Nodes != 1 {
		t.Fatalf("health %+v", health)
	}
}

func TestSandboxLifecycleOverHTTP(t *testing.T) {
	c := setup(t)
	sb := c.create(api.CreateSandboxRequest{Name: "web", Labels: map[string]string{"team": "a"}})

	// Idempotent create replays.
	hdr := map[string]string{"Idempotency-Key": "k1"}
	st1, _, b1 := c.do("POST", "/sandboxes", map[string]any{"name": "idem"}, hdr)
	st2, h2, b2 := c.do("POST", "/sandboxes", map[string]any{"name": "idem"}, hdr)
	if st1 != 201 || st2 != 201 || !bytes.Equal(b1, b2) || h2.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("idempotency %d %d %s", st1, st2, h2)
	}
	st3, _, _ := c.do("POST", "/sandboxes", map[string]any{"name": "other"}, hdr)
	if st3 != 422 {
		t.Fatalf("reused key with other body: %d", st3)
	}

	// List with label filter and pagination.
	var list api.SandboxListResponse
	c.json("GET", "/sandboxes?label=team=a", nil, 200, &list)
	if len(list.Sandboxes) != 1 || list.Sandboxes[0].ID != sb.ID {
		t.Fatalf("list %+v", list)
	}
	c.json("GET", "/sandboxes?limit=1", nil, 200, &list)
	if !list.PageInfo.HasMore || list.PageInfo.NextCursor == nil {
		t.Fatalf("paging %+v", list.PageInfo)
	}

	// PATCH: ttl null disables auto-stop; subdomain rename.
	var upd api.SandboxResponse
	c.json("PATCH", "/sandboxes/"+sb.ID, json.RawMessage(`{"ttlSeconds":null,"subdomain":"myapp"}`), 200, &upd)
	if upd.Sandbox.ArchiveAfter != nil || upd.Sandbox.TTLSeconds != nil || upd.Sandbox.Subdomain != "myapp" {
		t.Fatalf("patch %+v", upd.Sandbox)
	}

	// Commands: sync, stream, detached + attach + status.
	var res api.CommandResult
	c.json("POST", "/sandboxes/"+sb.ID+"/commands", api.CommandRequest{Command: "echo hi there"}, 200, &res)
	if res.Stdout != "hi there\n" || *res.ExitCode != 0 || res.Type != "command.result" {
		t.Fatalf("sync %+v", res)
	}
	st, h, b := c.do("POST", "/sandboxes/"+sb.ID+"/commands", api.CommandRequest{Command: "echo streamed", Stream: true}, nil)
	if st != 200 || !strings.Contains(h.Get("Content-Type"), "ndjson") || !strings.Contains(string(b), `"type":"exit"`) || !strings.Contains(string(b), "streamed") {
		t.Fatalf("stream %d %s", st, b)
	}
	var det api.DetachedCommand
	c.json("POST", "/sandboxes/"+sb.ID+"/commands", api.CommandRequest{Command: "sleep 0.2", Detached: true}, 200, &det)
	st, _, b = c.do("GET", fmt.Sprintf("/sandboxes/%s/commands/%d/stream", sb.ID, det.ProcessID), nil, nil)
	if st != 200 || !strings.Contains(string(b), `"exit"`) {
		t.Fatalf("attach %d %s", st, b)
	}
	var cs api.CommandStatus
	c.json("GET", fmt.Sprintf("/sandboxes/%s/commands/%d", sb.ID, det.ProcessID), nil, 200, &cs)
	if cs.Running || cs.Status != "exited" {
		t.Fatalf("status %+v", cs)
	}

	// Files.
	c.json("PUT", "/sandboxes/"+sb.ID+"/files", api.WriteFileRequest{Path: "/home/user/x.txt", Content: "content!"}, 200, nil)
	var fc api.FileContent
	c.json("GET", "/sandboxes/"+sb.ID+"/files?path=/home/user/x.txt", nil, 200, &fc)
	if fc.Content != "content!" {
		t.Fatalf("file %+v", fc)
	}
	st, _, b = c.do("GET", "/sandboxes/"+sb.ID+"/files?path=/nope", nil, nil)
	if st != 404 || !strings.Contains(string(b), "not_found") {
		t.Fatalf("missing file %d %s", st, b)
	}
	// Signed download URL works without auth.
	var su api.SignedURL
	c.json("POST", "/sandboxes/"+sb.ID+"/files/download-url", api.SignedURLRequest{Path: "/home/user/x.txt"}, 200, &su)
	su.URL = strings.Replace(su.URL, "http://ship.test", c.srv.URL, 1)
	resp, err := http.Get(su.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(got) != "content!" {
		t.Fatalf("signed get %d %s", resp.StatusCode, got)
	}
	bad, _ := http.Get(su.URL + "x")
	if bad.StatusCode != 403 {
		t.Fatalf("tampered signed URL: %d", bad.StatusCode)
	}

	// Stop, history while stopped, resume, fork.
	var lr api.LifecycleResponse
	c.json("POST", "/sandboxes/"+sb.ID+"/stop?wait=1", nil, 200, &lr)
	if lr.Sandbox.State != api.StateArchived || lr.Operation.Status != "completed" || lr.StatusURL == nil {
		t.Fatalf("stop %+v", lr)
	}
	st, _, b = c.do("POST", "/sandboxes/"+sb.ID+"/commands", api.CommandRequest{Command: "echo"}, nil)
	if st != 409 || !strings.Contains(string(b), "machine_not_running") {
		t.Fatalf("exec on stopped %d %s", st, b)
	}
	var hist api.CommandHistoryResponse
	c.json("GET", "/sandboxes/"+sb.ID+"/command-history", nil, 200, &hist)
	if len(hist.Commands) < 3 {
		t.Fatalf("history while stopped %+v", hist)
	}
	var logs api.CommandLogs
	c.json("GET", "/sandboxes/"+sb.ID+"/command-history/"+res.CommandID+"/logs", nil, 200, &logs)
	if logs.Data != "hi there\n" {
		t.Fatalf("logs from snapshot %+v", logs)
	}
	c.json("POST", "/sandboxes/"+sb.ID+"/resume?wait=1", nil, 200, &lr)
	if lr.Sandbox.State != api.StateReady {
		t.Fatalf("resume %+v", lr)
	}
	c.json("POST", "/sandboxes/"+sb.ID+"/fork?wait=1", api.ForkRequest{Name: "f"}, 201, &lr)
	if lr.Sandbox == nil || lr.Sandbox.ForkedFrom == nil || *lr.Sandbox.ForkedFrom != sb.ID {
		t.Fatalf("fork %+v", lr)
	}
	c.json("GET", "/sandboxes/"+lr.Sandbox.ID+"/files?path=/home/user/x.txt", nil, 200, &fc)
	if fc.Content != "content!" {
		t.Fatal("fork lost file")
	}

	// Events list.
	var evs api.EventList
	c.json("GET", "/sandboxes/"+sb.ID+"/events?type=sandbox.*", nil, 200, &evs)
	if len(evs.Events) < 3 || evs.Events[0].ID != "evt_1" {
		t.Fatalf("events %+v", evs)
	}

	// Delete needs the confirm header.
	st, _, _ = c.do("DELETE", "/sandboxes/"+sb.ID, nil, nil)
	if st != 428 {
		t.Fatalf("delete without confirm %d", st)
	}
	var dr api.DeletionResponse
	st, _, b = c.do("DELETE", "/sandboxes/"+sb.ID, nil, map[string]string{"X-Ship-Confirm-Delete": sb.ID})
	json.Unmarshal(b, &dr)
	if st != 202 || dr.Operation == nil || dr.Type != "sandbox.deleting" {
		t.Fatalf("delete %d %s", st, b)
	}
	st, _, _ = c.do("GET", "/sandboxes/"+sb.ID, nil, nil)
	if st != 404 {
		t.Fatalf("deleted sandbox visible %d", st)
	}
	// Agent endpoints are wired but not implemented yet.
	st, _, b = c.do("POST", "/sandboxes/"+lr.Sandbox.ID+"/prompt", api.PromptRequest{Prompt: "hi"}, nil)
	if st != 501 || !strings.Contains(string(b), "not_implemented") {
		t.Fatalf("prompt %d %s", st, b)
	}
}

func TestEdgeProxyAndPTY(t *testing.T) {
	c := setup(t)
	// An "app" listening on a host port; the fake agent forwards to 127.0.0.1:<port>.
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "app path=%s q=%s cookie=%q", r.URL.Path, r.URL.RawQuery, r.Header.Get("Cookie"))
	}))
	defer app.Close()
	_, portStr, _ := net.SplitHostPort(app.Listener.Addr().String())
	sb := c.create(api.CreateSandboxRequest{})
	var hr api.HostResponse
	c.json("POST", "/sandboxes/"+sb.ID+"/host", map[string]any{"port": mustAtoi(portStr)}, 200, &hr)
	if !hr.IsProtected || !strings.Contains(hr.URL, "_token=") || !strings.HasPrefix(hr.BaseURL, "http://"+sb.Subdomain+"-"+portStr+".on.ship.test/") {
		t.Fatalf("host %+v", hr)
	}
	u, _ := url.Parse(hr.URL)
	edgeGet := func(path, cookie string) *http.Response {
		req, _ := http.NewRequest("GET", c.srv.URL+path, nil)
		req.Host = u.Host
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if r := edgeGet("/hello", ""); r.StatusCode != 401 {
		t.Fatalf("no token: %d", r.StatusCode)
	}
	r := edgeGet("/hello?a=1&"+u.RawQuery, "")
	if r.StatusCode != 302 || r.Header.Get("Location") != "/hello?a=1" {
		t.Fatalf("token redirect %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	var ck string
	for _, x := range r.Cookies() {
		if x.Name == "ship_edge" {
			ck = x.Name + "=" + x.Value
		}
	}
	r = edgeGet("/hello?a=1", ck+"; other=1")
	body, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || !strings.Contains(string(body), "app path=/hello q=a=1") || strings.Contains(string(body), "ship_edge") {
		t.Fatalf("proxied %d %s", r.StatusCode, body)
	}
	// Public port needs no token.
	c.json("POST", "/sandboxes/"+sb.ID+"/host", map[string]any{"port": mustAtoi(portStr), "public": true}, 200, &hr)
	if r := edgeGet("/x", ""); r.StatusCode != 200 {
		t.Fatalf("public %d", r.StatusCode)
	}

	// PTY over websocket.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := strings.Replace(c.base, "http", "ws", 1) + "/sandboxes/" + sb.ID + "/pty?access_token=" + c.key
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, prompt, _ := ws.Read(ctx)
	if string(prompt) != "$ " {
		t.Fatalf("prompt %q", prompt)
	}
	ws.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":100,"rows":30}`))
	ws.Write(ctx, websocket.MessageBinary, []byte("ls\r"))
	_, echo, _ := ws.Read(ctx)
	if string(echo) != "ls\r" {
		t.Fatalf("echo %q", echo)
	}
	ws.Write(ctx, websocket.MessageBinary, []byte("exit\r"))
	typ, exit, _ := ws.Read(ctx)
	if typ != websocket.MessageText || !strings.Contains(string(exit), `"exit"`) {
		t.Fatalf("exit %v %q", typ, exit)
	}
	ws.CloseNow()

	// Forward websocket reaches the app port.
	fws, _, err := websocket.Dial(ctx, strings.Replace(c.base, "http", "ws", 1)+"/sandboxes/"+sb.ID+"/forward?port="+portStr+"&access_token="+c.key, nil)
	if err != nil {
		t.Fatal(err)
	}
	nc := websocket.NetConn(ctx, fws, websocket.MessageBinary)
	fmt.Fprintf(nc, "GET /fw HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	line, _ := bufio.NewReader(nc).ReadString('\n')
	if !strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatalf("forward %q", line)
	}
	nc.Close()

	// Events follow streams the backlog then live events.
	req, _ := http.NewRequestWithContext(ctx, "GET", c.base+"/sandboxes/"+sb.ID+"/events?follow=1", nil)
	req.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Scan()
	var first api.Event
	json.Unmarshal(sc.Bytes(), &first)
	if first.Type != "sandbox.ready" {
		t.Fatalf("follow first %s", sc.Text())
	}
	go c.do("POST", "/sandboxes/"+sb.ID+"/stop", nil, nil)
	for sc.Scan() {
		var ev api.Event
		json.Unmarshal(sc.Bytes(), &ev)
		if ev.Type == "sandbox.archived" {
			break
		}
	}
	resp.Body.Close()
}

func TestKeysScopesAndAgentAuth(t *testing.T) {
	c := setup(t)
	var kr api.APIKeyResponse
	c.json("POST", "/api-keys/scoped", api.CreateAPIKeyRequest{Name: "ro", Preset: "readonly", TTL: "1d"}, 201, &kr)
	if !strings.HasPrefix(kr.Secret, "ship_") || kr.APIKey.KeyLastFour != kr.Secret[len(kr.Secret)-4:] {
		t.Fatalf("key %+v", kr)
	}
	admin := c.key
	c.key = kr.Secret
	st, _, b := c.do("POST", "/sandboxes", api.CreateSandboxRequest{}, nil)
	if st != 403 || !strings.Contains(string(b), "insufficient_scope") {
		t.Fatalf("readonly create %d %s", st, b)
	}
	c.json("GET", "/sandboxes", nil, 200, nil)
	c.key = admin
	var rot api.APIKeyResponse
	c.json("POST", "/api-keys/"+kr.APIKey.ID+"/rotate", nil, 200, &rot)
	c.key = kr.Secret
	if st, _, _ := c.do("GET", "/me", nil, nil); st != 401 {
		t.Fatalf("old secret after rotate: %d", st)
	}
	c.key = admin

	// Agent self-signup: start (no auth), claim (human), poll returns key once.
	c.key = ""
	var start api.AgentAuthStart
	c.json("POST", "/agent-auth/start", api.AgentAuthRequest{AgentName: "bot"}, 201, &start)
	c.json("POST", "/agent-auth/poll", api.AgentAuthRequest{PollToken: start.PollToken}, 202, nil)
	c.key = admin
	c.json("POST", "/agent-auth/claim", api.AgentAuthRequest{ClaimCode: start.ClaimCode}, 200, nil)
	c.key = ""
	var poll api.AgentAuthPoll
	c.json("POST", "/agent-auth/poll", api.AgentAuthRequest{PollToken: start.PollToken}, 200, &poll)
	if poll.Status != "claimed" || !strings.HasPrefix(poll.Secret, "ship_") {
		t.Fatalf("poll %+v", poll)
	}
	c.json("POST", "/agent-auth/poll", api.AgentAuthRequest{PollToken: start.PollToken}, 410, nil)
	c.key = poll.Secret
	var me api.MeResponse
	c.json("GET", "/me", nil, 200, &me)
	if me.User.Login != "admin" || me.APIKey == nil {
		t.Fatalf("me %+v", me)
	}

	// Password login sets a session cookie usable instead of a key.
	c.key = admin
	if err := c.env.Core.SetPassword(context.Background(), me.User.ID, "hunter2hunter2"); err != nil {
		t.Fatal(err)
	}
	resp, _ := http.Post(c.base+"/auth/login", "application/json", strings.NewReader(`{"login":"admin","password":"hunter2hunter2"}`))
	var sess *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == server.SessionCookie {
			sess = ck
		}
	}
	if resp.StatusCode != 200 || sess == nil {
		t.Fatalf("login %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("GET", c.base+"/me", nil)
	req.AddCookie(sess)
	r2, _ := http.DefaultClient.Do(req)
	if r2.StatusCode != 200 {
		t.Fatalf("session me %d", r2.StatusCode)
	}
}

func TestEnvironmentsWebhooksSnapshots(t *testing.T) {
	c := setup(t)
	var er api.EnvironmentResponse
	c.json("POST", "/environments", api.CreateEnvironmentRequest{Name: "dev"}, 201, &er)
	if !er.Environment.IsDefault || er.VersionNumber != 1 {
		t.Fatalf("env %+v", er)
	}
	c.json("PUT", "/environments/dev/vars/TOKEN", api.ValueRequest{Value: "a b"}, 200, &er)
	if er.Environment.Vars["TOKEN"] != "a b" || er.VersionNumber != 2 {
		t.Fatalf("var %+v", er.Environment)
	}
	sb := c.create(api.CreateSandboxRequest{})
	if sb.EnvironmentID == nil || *sb.EnvironmentID != er.Environment.ID {
		t.Fatalf("default env not applied %+v", sb.EnvironmentID)
	}
	if cfg := c.env.Driver.Agent(sb.ID).LastConfig(); cfg.Env["TOKEN"] != "a b" {
		t.Fatalf("guest env %v", cfg.Env)
	}
	c.json("PUT", "/environments/dev/vars/TOKEN", api.ValueRequest{Value: "v3"}, 200, &er)
	var up api.UpgradeResponse
	c.json("POST", "/environments/dev/upgrade", api.UpgradeRequest{}, 200, &up)
	if up.UpgradedLive != 1 || c.env.Driver.Agent(sb.ID).LastConfig().Env["TOKEN"] != "v3" {
		t.Fatalf("upgrade %+v", up)
	}

	var wr api.WebhookResponse
	c.json("POST", "/webhooks", api.WebhookRequest{URL: "https://example.com/hook", Events: []string{"sandbox.ready"}}, 201, &wr)
	if !strings.HasPrefix(wr.Secret, "whsec_") {
		t.Fatalf("webhook %+v", wr)
	}
	c.json("POST", "/webhooks", api.WebhookRequest{URL: "ftp://x"}, 400, nil)

	var snaps api.SnapshotList
	c.json("POST", "/sandboxes/"+sb.ID+"/stop?wait=1", nil, 200, nil)
	c.json("GET", "/sandboxes/"+sb.ID+"/snapshots", nil, 200, &snaps)
	if len(snaps.Snapshots) != 1 || snaps.Snapshots[0].Kind != "stop" {
		t.Fatalf("snapshots %+v", snaps)
	}
	var sr api.SavedSnapshotResponse
	c.json("POST", "/saved-snapshots", api.SavedSnapshotRequest{SandboxID: sb.ID, Name: "base"}, 202, &sr)
	deadline := time.Now().Add(3 * time.Second)
	for sr.Snapshot.Status != "ready" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		c.json("GET", "/saved-snapshots/base", nil, 200, &sr)
	}
	if sr.Snapshot.Status != "ready" {
		t.Fatalf("saved %+v", sr)
	}
	from := c.create(api.CreateSandboxRequest{From: "base"})
	if from.FromSnapshot == nil || *from.FromSnapshot != "base" {
		t.Fatalf("from %+v", from)
	}
	var limits api.LimitsResponse
	c.json("GET", "/limits", nil, 200, &limits)
	if len(limits.MachineTypes) != 4 || limits.SavedSnapshots.Used != 1 {
		t.Fatalf("limits %+v", limits)
	}
}

func mustAtoi(s string) int {
	var n int
	fmt.Sscan(s, &n)
	return n
}

func TestTLSAsk(t *testing.T) {
	c := setup(t)
	sb := c.create(api.CreateSandboxRequest{})
	for q, want := range map[string]int{
		"ship.test":                         200,
		sb.Subdomain + "-8080.on.ship.test": 200,
		"nosuch-8080.on.ship.test":          404,
		"evil.example.com":                  404,
	} {
		resp, err := http.Get(c.srv.URL + "/internal/tls-ask?domain=" + q)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d want %d", q, resp.StatusCode, want)
		}
	}
}

func TestDocsAndRemoteMCP(t *testing.T) {
	c := setup(t)
	for path, want := range map[string]string{"/llms.txt": "text/plain", "/docs/": "text/plain", "/docs/cli": "text/markdown", "/docs/cli.md": "text/markdown"} {
		resp, err := http.Get(c.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), want) || len(b) == 0 {
			t.Errorf("%s: %d %s %d bytes", path, resp.StatusCode, resp.Header.Get("Content-Type"), len(b))
		}
	}
	for _, p := range []string{"/docs/../../etc/passwd", "/docs/..%2f..%2fetc/passwd", "/docs/%2e%2e/%2e%2e/etc/passwd"} {
		resp, _ := http.Get(c.srv.URL + p)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(b), "root:") {
			t.Errorf("path traversal via %s", p)
		}
	}
	sb := c.create(api.CreateSandboxRequest{Name: "mcp-remote"})
	rpc := func(key string, id int, method string, params any) (int, string) {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		req, _ := http.NewRequest("POST", c.srv.URL+"/mcp", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}
	if st, _ := rpc("", 1, "tools/list", map[string]any{}); st != 401 {
		t.Fatalf("mcp without key: %d", st)
	}
	init := map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}}
	if st, b := rpc(c.key, 1, "initialize", init); st != 200 || !strings.Contains(b, "serverInfo") {
		t.Fatalf("initialize %d %s", st, b)
	}
	st, b := rpc(c.key, 2, "tools/call", map[string]any{"name": "sandbox_list", "arguments": map[string]any{}})
	if st != 200 || !strings.Contains(b, sb.ID) {
		t.Fatalf("sandbox_list %d %s", st, b)
	}
	st, b = rpc(c.key, 3, "tools/call", map[string]any{"name": "exec", "arguments": map[string]any{"id": sb.ID, "command": "echo remote-mcp"}})
	if st != 200 || !strings.Contains(b, "remote-mcp") {
		t.Fatalf("exec %d %s", st, b)
	}
}

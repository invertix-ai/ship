package aiproxy

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/internal/credentials"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

type fixture struct {
	proxy *Proxy
	srv   *httptest.Server
	creds *credentials.Service
	res   *MemResolver
	usage *MemUsage
	pid   string
	tok   string
}

func setup(t *testing.T, upstream http.Handler) *fixture {
	t.Helper()
	sealer, _ := credentials.NewAESGCM(bytes.Repeat([]byte{3}, 32))
	cs := credentials.NewService(credentials.NewMemStore(), sealer)
	ctx := context.Background()
	pid, err := cs.ResolveID(ctx, "u1", "")
	if err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	res := NewMemResolver()
	tok := NewToken()
	res.Add(tok, Grant{SandboxID: "sb1", ProfileID: pid, OwnerID: "u1"})
	usage := NewMemUsage()
	p := New(res, cs, usage)
	for k, r := range p.Routes {
		r.Upstream = up.URL + "/" + k
		p.Routes[k] = r
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return &fixture{p, srv, cs, res, usage, pid, tok}
}

func (f *fixture) setKey(t *testing.T, kind, v string) {
	t.Helper()
	if _, _, err := f.creds.AddAccount(context.Background(), "u1", "", kind, api.ValueRequest{Value: v, KeepCurrent: true}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) usageRows(t *testing.T) []UsageRecord {
	t.Helper()
	recs, _ := f.usage.QueryUsage(context.Background(), UsageFilter{SandboxID: "sb1"})
	return recs
}

func TestAnthropicJSONKeySwap(t *testing.T) {
	var gotKey, gotAuth, gotPath, gotQuery, gotEnc string
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotAuth, gotPath, gotQuery, gotEnc = r.Header.Get("x-api-key"), r.Header.Get("Authorization"), r.URL.Path, r.URL.RawQuery, r.Header.Get("X-Test")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","model":"claude-sonnet-5-5","usage":{"input_tokens":12,"output_tokens":34,"cache_read_input_tokens":5,"cache_creation_input_tokens":6}}`)
	}))
	f.setKey(t, credentials.AnthropicAPIKey, "sk-ant-real")
	req, _ := http.NewRequest("POST", f.srv.URL+"/ai/anthropic/v1/messages?beta=true", strings.NewReader(`{"model":"claude-sonnet-5-5"}`))
	req.Header.Set("x-api-key", f.tok)
	req.Header.Set("X-Test", "kept")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "msg_1") {
		t.Fatalf("status %d body %s", resp.StatusCode, b)
	}
	if gotKey != "sk-ant-real" || gotAuth != "" || gotPath != "/anthropic/v1/messages" || gotQuery != "beta=true" || gotEnc != "kept" {
		t.Fatalf("upstream saw key=%q auth=%q path=%q q=%q x=%q", gotKey, gotAuth, gotPath, gotQuery, gotEnc)
	}
	rs := f.usageRows(t)
	if len(rs) != 1 || rs[0].Input != 12 || rs[0].Output != 34 || rs[0].CacheRead != 5 || rs[0].CacheWrite != 6 ||
		rs[0].Model != "claude-sonnet-5-5" || rs[0].Credential != credentials.AnthropicAPIKey || rs[0].Requests != 1 {
		t.Fatalf("usage %+v", rs)
	}
}

func TestAnthropicSSEStreamingSubscription(t *testing.T) {
	release := make(chan struct{})
	var gotAuth, gotBeta string
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotBeta = r.Header.Get("Authorization"), r.Header.Get("anthropic-beta")
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":100,\"output_tokens\":1,\"cache_read_input_tokens\":40}}}\n\n")
		fl.Flush()
		<-release // the client must see the first event before the rest exists
		io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\n\n")
		io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":77}}\n\n")
		io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	f.setKey(t, credentials.AnthropicAPIKey, "sk-ant-real")
	f.setKey(t, credentials.ClaudeSubscription, "sk-ant-oat01-real")
	req, _ := http.NewRequest("POST", f.srv.URL+"/ai/anthropic/v1/messages", strings.NewReader(`{"model":"x","stream":true}`))
	req.Header.Set("Authorization", "Bearer "+f.tok)
	req.Header.Set("anthropic-beta", "fine-grained-tool-streaming-2025-05-14")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	done := make(chan string)
	go func() {
		l, _ := br.ReadString('\n')
		done <- l
	}()
	select {
	case l := <-done:
		if !strings.Contains(l, "message_start") {
			t.Fatalf("first line %q", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy buffered the stream")
	}
	close(release)
	rest, _ := io.ReadAll(br)
	if !strings.Contains(string(rest), "message_stop") {
		t.Fatalf("rest %s", rest)
	}
	if gotAuth != "Bearer sk-ant-oat01-real" || !strings.Contains(gotBeta, oauthBeta) || !strings.Contains(gotBeta, "fine-grained") {
		t.Fatalf("auth %q beta %q", gotAuth, gotBeta)
	}
	time.Sleep(50 * time.Millisecond) // record happens after the body is copied
	rs := f.usageRows(t)
	if len(rs) != 1 || rs[0].Input != 100 || rs[0].Output != 77 || rs[0].CacheRead != 40 || rs[0].Model != "claude-opus-5-5" ||
		rs[0].Credential != credentials.ClaudeSubscription {
		t.Fatalf("usage %+v", rs)
	}
}

func TestOpenAIUsageShapes(t *testing.T) {
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-openai-real" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/openai/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"model\":\"gpt-6.2-sol\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")
			io.WriteString(w, "data: {\"model\":\"gpt-6.2-sol\",\"choices\":[],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":9,\"prompt_tokens_details\":{\"cached_tokens\":20}}}\n\n")
			io.WriteString(w, "data: [DONE]\n\n")
		case "/openai/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-6.1-sol\"}}\n\n")
			io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.1-sol\",\"usage\":{\"input_tokens\":30,\"output_tokens\":4,\"input_tokens_details\":{\"cached_tokens\":10}}}}\n\n")
		}
	}))
	f.setKey(t, credentials.OpenAIAPIKey, "sk-openai-real")
	for _, p := range []string{"/ai/openai/v1/chat/completions", "/ai/openai/v1/responses"} {
		req, _ := http.NewRequest("POST", f.srv.URL+p, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+f.tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	time.Sleep(50 * time.Millisecond)
	got := map[string]UsageRecord{}
	for _, r := range f.usageRows(t) {
		got[r.Model] = r
	}
	if c := got["gpt-6.2-sol"]; c.Input != 30 || c.CacheRead != 20 || c.Output != 9 {
		t.Fatalf("chat usage %+v", c)
	}
	if c := got["gpt-6.1-sol"]; c.Input != 20 || c.CacheRead != 10 || c.Output != 4 {
		t.Fatalf("responses usage %+v", c)
	}
}

func TestAuthErrorsAndBlock(t *testing.T) {
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("upstream must not be called") }))
	f.setKey(t, credentials.OpenAIAPIKey, "sk-openai-real")
	do := func(tok string) int {
		req, _ := http.NewRequest("POST", f.srv.URL+"/ai/openai/v1/responses", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if s := do(""); s != 401 {
		t.Fatalf("no token: %d", s)
	}
	if s := do(NewToken()); s != 401 {
		t.Fatalf("unknown token: %d", s)
	}
	f.res.SetBlocked("sb1", true)
	if s := do(f.tok); s != 403 {
		t.Fatalf("blocked: %d", s)
	}
}

func TestFailoverOn429(t *testing.T) {
	var keys []string
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k := r.Header.Get("Authorization")
		keys = append(keys, k)
		if k == "Bearer sk-first" {
			w.WriteHeader(429)
			io.WriteString(w, `{"error":"rate"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"m","usage":{"prompt_tokens":1,"completion_tokens":2}}`)
	}))
	f.setKey(t, credentials.OpenAIAPIKey, "sk-first")
	f.setKey(t, credentials.OpenAIAPIKey, "sk-second")
	req, _ := http.NewRequest("POST", f.srv.URL+"/ai/openai/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
	req.Header.Set("Authorization", "Bearer "+f.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(keys) != 2 || keys[1] != "Bearer sk-second" {
		t.Fatalf("status %d keys %v", resp.StatusCode, keys)
	}
	sec, _ := f.creds.Active(context.Background(), f.pid, credentials.OpenAIAPIKey)
	if sec.Value != "sk-second" {
		t.Fatal("failover did not switch the active account")
	}
	var reqs, errs int64
	for _, r := range f.usageRows(t) {
		reqs += r.Requests
		errs += r.Errors
	}
	if reqs != 2 || errs != 1 {
		t.Fatalf("requests %d errors %d", reqs, errs)
	}
}

func TestCustomAPI(t *testing.T) {
	var gotHeader, gotQuery, gotPath string
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader, gotQuery, gotPath = r.Header.Get("Authorization"), r.URL.Query().Get("key"), r.URL.Path
		io.WriteString(w, "ok")
	}))
	// The stored base URL must be public https; the test overrides it below.
	if _, err := f.creds.SetCustomAPI(context.Background(), "u1", "", "STRIPE_KEY", api.ValueRequest{Value: "sk_live_x", BaseURL: "https://api.stripe.com/v1"}); err != nil {
		t.Fatal(err)
	}
	// point the custom API at the upstream test server
	f.proxy.Creds = customOverride{f.creds, upstreamOf(f)}
	req, _ := http.NewRequest("GET", f.srv.URL+"/ai/custom/STRIPE_KEY/charges?key="+f.tok, nil)
	req.Header.Set("Authorization", "Bearer "+f.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotHeader != "Bearer sk_live_x" || gotQuery != "sk_live_x" || gotPath != "/custom/charges" {
		t.Fatalf("header %q query %q path %q", gotHeader, gotQuery, gotPath)
	}
	if rs := f.usageRows(t); len(rs) != 1 || rs[0].Credential != "custom:STRIPE_KEY" {
		t.Fatalf("usage %+v", rs)
	}
}

// upstreamOf recovers the upstream test server URL from a route.
func upstreamOf(f *fixture) string {
	return strings.TrimSuffix(f.proxy.Routes["openai"].Upstream, "/openai") + "/custom"
}

type customOverride struct {
	*credentials.Service
	base string
}

func (c customOverride) CustomAPI(ctx context.Context, pid, name string) (credentials.CustomSecret, error) {
	s, err := c.Service.CustomAPI(ctx, pid, name)
	s.BaseURL = c.base
	return s, err
}

func TestAggregation(t *testing.T) {
	m := NewMemUsage()
	ctx := context.Background()
	m.RecordUsage(ctx, UsageRecord{SandboxID: "a", Day: "2026-11-26", Credential: "anthropic-api-key", Model: "x", Requests: 1, Usage: Usage{Input: 10}})
	m.RecordUsage(ctx, UsageRecord{SandboxID: "a", Day: "2026-11-26", Credential: "anthropic-api-key", Model: "x", Requests: 1, Errors: 1, Usage: Usage{Input: 5, Output: 2}})
	m.RecordUsage(ctx, UsageRecord{SandboxID: "b", Day: "2026-11-27", Credential: "openai-api-key", Model: "y", Requests: 1, Usage: Usage{Output: 7}})
	m.RecordUsage(ctx, UsageRecord{SandboxID: "b", Day: "2026-10-01", Credential: "openai-api-key", Model: "y", Requests: 1})
	now := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)
	since := SinceDays(now, 7)
	recs, _ := m.QueryUsage(ctx, UsageFilter{Since: since})
	acc := AccountUsage(since, recs, func(id string) bool { return id == "b" })
	if acc.Totals.Requests != 3 || acc.Totals.InputTokens != 15 || acc.Totals.OutputTokens != 9 || acc.Totals.Errors != 1 {
		t.Fatalf("totals %+v", acc.Totals)
	}
	if len(acc.Sandboxes) != 2 || !acc.Sandboxes[1].Blocked || acc.Sandboxes[0].Totals.Requests != 2 {
		t.Fatalf("sandboxes %+v", acc.Sandboxes)
	}
	if len(acc.Usage) != 2 || acc.Usage[0].Day != "2026-11-27" {
		t.Fatalf("rows %+v", acc.Usage)
	}
	sb := SandboxUsage("a", false, true, since, recs)
	if sb.Type != "ai_usage.sandbox" || len(sb.Usage) != 1 || sb.Usage[0].Requests != 2 {
		t.Fatalf("sandbox %+v", sb)
	}
}

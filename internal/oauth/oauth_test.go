package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

type fakeSessions struct{}

func (fakeSessions) User(r *http.Request) (string, string, bool) {
	u := r.Header.Get("X-Test-User")
	return u, "Test " + u, u != ""
}
func (fakeSessions) LoginURL(next string) string { return "/login?next=" + url.QueryEscape(next) }

type fakeMinter struct {
	mu      sync.Mutex
	n       int
	keys    map[string]MintRequest
	revoked map[string]bool
}

func (m *fakeMinter) Mint(_ context.Context, user string, req MintRequest) (MintedKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n++
	id := fmt.Sprintf("key%d", m.n)
	if m.keys == nil {
		m.keys, m.revoked = map[string]MintRequest{}, map[string]bool{}
	}
	m.keys[id] = req
	return MintedKey{ID: id, Secret: "ship_" + id + "_" + user, ExpiresAt: time.Now().Add(req.TTL)}, nil
}

func (m *fakeMinter) Revoke(_ context.Context, id string) error {
	m.mu.Lock()
	m.revoked[id] = true
	m.mu.Unlock()
	return nil
}

func (m *fakeMinter) isRevoked(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.revoked[id]
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type fx struct {
	t    *testing.T
	srv  *Server
	ts   *httptest.Server
	keys *fakeMinter
	clk  *clock
	hc   *http.Client
}

func setup(t *testing.T) *fx {
	clk := &clock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	keys := &fakeMinter{}
	s := NewServer(NewMemStore(), fakeSessions{}, keys, Config{Issuer: "https://ship.test", Now: clk.Now})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &fx{t, s, ts, keys, clk, hc}
}

func pkce() (verifier, challenge string) {
	verifier = strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func (f *fx) register(body string) map[string]any {
	f.t.Helper()
	resp, err := http.Post(f.ts.URL+"/oauth/register", "application/json", strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 201 {
		f.t.Fatalf("register %d %v", resp.StatusCode, out)
	}
	return out
}

var hiddenRe = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// consent loads the consent page as user and submits it with the given decision and grants.
func (f *fx) consent(user string, q url.Values, decision string, grants ...string) *http.Response {
	f.t.Helper()
	req, _ := http.NewRequest("GET", f.ts.URL+"/oauth/authorize?"+q.Encode(), nil)
	req.Header.Set("X-Test-User", user)
	resp, err := f.hc.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		f.t.Fatalf("consent page %d: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		f.t.Fatal("consent page can be framed")
	}
	form := url.Values{}
	for _, m := range hiddenRe.FindAllStringSubmatch(string(body), -1) {
		form.Add(m[1], htmlUnescape(m[2]))
	}
	form.Set("decision", decision)
	for _, g := range grants {
		form.Add("grant", g)
	}
	req, _ = http.NewRequest("POST", f.ts.URL+"/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Test-User", user)
	resp, err = f.hc.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

func htmlUnescape(s string) string {
	r := strings.NewReplacer("&amp;", "&", "&#43;", "+", "&#34;", `"`, "&#39;", "'", "&lt;", "<", "&gt;", ">")
	return r.Replace(s)
}

func (f *fx) tokenReq(form url.Values, basicID, basicSecret string) (int, map[string]any) {
	f.t.Helper()
	req, _ := http.NewRequest("POST", f.ts.URL+"/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basicID != "" {
		req.SetBasicAuth(basicID, basicSecret)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestMetadata(t *testing.T) {
	f := setup(t)
	for path, key := range map[string]string{
		"/.well-known/oauth-authorization-server":   "token_endpoint",
		"/.well-known/oauth-protected-resource/mcp": "resource",
	} {
		resp, err := http.Get(f.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		resp.Body.Close()
		if resp.Header.Get("Access-Control-Allow-Origin") != "*" || m[key] == nil {
			t.Fatalf("%s: %v", path, m)
		}
	}
	md := f.srv.Metadata()
	if md["token_endpoint"] != "https://ship.test/oauth/token" || md["code_challenge_methods_supported"].([]string)[0] != "S256" {
		t.Fatal(md)
	}
	if rm := f.srv.ResourceMetadata(); rm["resource"] != "https://ship.test/mcp" {
		t.Fatal(rm)
	}
	if !strings.Contains(f.srv.WWWAuthenticate(), `resource_metadata="https://ship.test/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatal(f.srv.WWWAuthenticate())
	}
}

func TestDynamicClientFullFlow(t *testing.T) {
	f := setup(t)
	reg := f.register(`{"client_name":"Claude","redirect_uris":["http://localhost/callback"]}`)
	clientID := reg["client_id"].(string)
	if reg["client_secret"] != nil || reg["token_endpoint_auth_method"] != "none" {
		t.Fatalf("dynamic clients are public by default: %v", reg)
	}
	verifier, challenge := pkce()
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"http://localhost:53682/callback"},
		"state": {"st8"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "resource": {"https://ship.test/mcp"}}

	// no session: off to the login page, coming back here
	resp, _ := f.hc.Get(f.ts.URL + "/oauth/authorize?" + q.Encode())
	if resp.StatusCode != 302 || !strings.HasPrefix(resp.Header.Get("Location"), "/login?next=") {
		t.Fatalf("no session: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp = f.consent("u1", q, "allow", "account.read", "sandbox.exec", "keys.manage")
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != 302 || loc.Host != "localhost:53682" || loc.Query().Get("state") != "st8" || loc.Query().Get("iss") != "https://ship.test" {
		t.Fatalf("redirect %d %s", resp.StatusCode, loc)
	}
	code := loc.Query().Get("code")

	st, bad := f.tokenReq(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"code_verifier": {strings.Repeat("x", 50)}}, "", "")
	if st != 400 || bad["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", st, bad)
	}
	// the code was burned by the failed attempt; start again
	resp = f.consent("u1", q, "allow", "account.read", "sandbox.exec")
	loc, _ = url.Parse(resp.Header.Get("Location"))
	code = loc.Query().Get("code")
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"code_verifier": {verifier}, "redirect_uri": {"http://localhost:53682/callback"}}
	st, tok := f.tokenReq(form, "", "")
	if st != 200 || tok["token_type"] != "Bearer" || tok["scope"] != "account.read sandbox.exec" || tok["expires_in"].(float64) != 3600 {
		t.Fatalf("token %d %v", st, tok)
	}
	if k := f.keys.keys["key1"]; strings.Join(k.Actions, ",") != "account.read,sandbox.exec" || k.Name != "OAuth: Claude" || k.TTL != time.Hour {
		t.Fatalf("minted %+v", k)
	}

	// refresh rotates; the old access key stops
	rt := tok["refresh_token"].(string)
	st, tok2 := f.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {clientID}}, "", "")
	if st != 200 || tok2["refresh_token"] == rt || !f.keys.isRevoked("key1") {
		t.Fatalf("refresh %d %v", st, tok2)
	}
	// the old refresh token inside the grace minute: refused, connection kept
	st, _ = f.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {clientID}}, "", "")
	if st != 400 || f.keys.isRevoked("key2") {
		t.Fatal("grace reuse ended the connection")
	}
	// after the grace minute: reuse ends the connection
	f.clk.Add(2 * time.Minute)
	f.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {clientID}}, "", "")
	if !f.keys.isRevoked("key2") {
		t.Fatal("late reuse did not end the connection")
	}
	st, _ = f.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok2["refresh_token"].(string)}, "client_id": {clientID}}, "", "")
	if st != 400 {
		t.Fatal("ended connection still refreshes")
	}

	// replaying the code ends nothing new but is refused
	st, _ = f.tokenReq(form, "", "")
	if st != 400 {
		t.Fatal("code reused")
	}
}

func TestCodeReplayRevokes(t *testing.T) {
	f := setup(t)
	clientID := f.register(`{"client_name":"x","redirect_uris":["https://app.example/cb"]}`)["client_id"].(string)
	verifier, challenge := pkce()
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"https://app.example/cb"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "scope": {"sandbox.read"}}
	loc, _ := url.Parse(f.consent("u1", q, "allow", "sandbox.read").Header.Get("Location"))
	form := url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "client_id": {clientID}, "code_verifier": {verifier}}
	if st, _ := f.tokenReq(form, "", ""); st != 200 {
		t.Fatal(st)
	}
	if st, _ := f.tokenReq(form, "", ""); st != 400 || !f.keys.isRevoked("key1") {
		t.Fatal("code replay did not revoke the tokens it produced")
	}
}

func TestConfidentialClientDenyAndErrors(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	app, err := f.srv.CreateApp(ctx, "owner1", api.CreateOAuthAppRequest{Name: "Acme", RedirectURIs: []string{"https://acme.example/cb"}})
	if err != nil || app.ClientSecret == "" || app.App.Public {
		t.Fatalf("%+v %v", app, err)
	}
	if _, err := f.srv.CreateApp(ctx, "o", api.CreateOAuthAppRequest{Name: "Bad", RedirectURIs: []string{"http://evil.example/cb"}}); err == nil {
		t.Fatal("plain http redirect accepted")
	}
	id := app.App.ClientID
	verifier, challenge := pkce()
	base := url.Values{"response_type": {"code"}, "client_id": {id}, "redirect_uri": {"https://acme.example/cb"},
		"state": {"s"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "scope": {"account.read sandbox.read"}}

	// deny
	loc, _ := url.Parse(f.consent("u9", base, "deny").Header.Get("Location"))
	if loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "s" {
		t.Fatal(loc)
	}
	// unregistered redirect: error page, never a redirect
	bad := url.Values{}
	for k, v := range base {
		bad[k] = v
	}
	bad.Set("redirect_uri", "https://evil.example/cb")
	req, _ := http.NewRequest("GET", f.ts.URL+"/oauth/authorize?"+bad.Encode(), nil)
	req.Header.Set("X-Test-User", "u9")
	resp, _ := f.hc.Do(req)
	if resp.StatusCode != 400 || resp.Header.Get("Location") != "" {
		t.Fatal("bad redirect_uri was followed")
	}
	// unknown scope and missing PKCE go back to the app
	for k, v := range map[string]string{"scope": "*", "code_challenge_method": "plain"} {
		q := url.Values{}
		for a, b := range base {
			q[a] = b
		}
		q.Set(k, v)
		req, _ := http.NewRequest("GET", f.ts.URL+"/oauth/authorize?"+q.Encode(), nil)
		req.Header.Set("X-Test-User", "u9")
		resp, _ := f.hc.Do(req)
		l, _ := url.Parse(resp.Header.Get("Location"))
		if e := l.Query().Get("error"); e != "invalid_scope" && e != "invalid_request" {
			t.Fatalf("%s=%s: %s", k, v, l)
		}
	}
	// tampered CSRF
	form := url.Values{}
	for k, v := range base {
		form[k] = v
	}
	form.Set("csrf", "nope")
	form.Set("decision", "allow")
	form.Add("grant", "account.read")
	req, _ = http.NewRequest("POST", f.ts.URL+"/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Test-User", "u9")
	if resp, _ := f.hc.Do(req); resp.StatusCode != 400 {
		t.Fatal("bad csrf accepted")
	}

	loc, _ = url.Parse(f.consent("u9", base, "allow", "account.read").Header.Get("Location"))
	tf := url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "code_verifier": {verifier}}
	if st, out := f.tokenReq(tf, id, "wrong"); st != 401 || out["error"] != "invalid_client" {
		t.Fatalf("wrong secret %d %v", st, out)
	}
	st, tok := f.tokenReq(tf, id, app.ClientSecret)
	if st != 200 || tok["scope"] != "account.read" {
		t.Fatalf("%d %v", st, tok)
	}

	conns, _ := f.srv.Connections(ctx, "u9")
	if len(conns.Connections) != 1 || conns.Connections[0].AppName != "Acme" {
		t.Fatalf("%+v", conns)
	}
	// revoke with the access token, authenticated
	rf := url.Values{"token": {tok["access_token"].(string)}}
	req, _ = http.NewRequest("POST", f.ts.URL+"/oauth/revoke", strings.NewReader(rf.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Fatal("unauthenticated revoke of a confidential client's token")
	}
	req, _ = http.NewRequest("POST", f.ts.URL+"/oauth/revoke", strings.NewReader(rf.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(id, app.ClientSecret)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 200 || !f.keys.isRevoked("key1") {
		t.Fatal("revoke failed")
	}
	if conns, _ := f.srv.Connections(ctx, "u9"); len(conns.Connections) != 0 {
		t.Fatal("connection survived revoke")
	}

	// rotate secret and delete
	rot, err := f.srv.RotateSecret(ctx, "owner1", id)
	if err != nil || rot.ClientSecret == app.ClientSecret {
		t.Fatal(err)
	}
	if err := f.srv.DeleteApp(ctx, "someone-else", id); err == nil {
		t.Fatal("other owner deleted the app")
	}
	if err := f.srv.DeleteApp(ctx, "owner1", id); err != nil {
		t.Fatal(err)
	}
	if l, _ := f.srv.ListApps(ctx, "owner1"); len(l.Apps) != 0 {
		t.Fatal("app not deleted")
	}
}

func TestRedirectRules(t *testing.T) {
	for _, u := range []string{"https://a.example/cb", "http://localhost:8080/cb", "http://127.0.0.1/cb", "cursor://anysphere.cursor-retrieval/oauth", "com.example.app:/cb"} {
		if err := ValidateRedirectURI(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"http://a.example/cb", "javascript:alert(1)", "https://a.example/cb#x", "/relative"} {
		if ValidateRedirectURI(u) == nil {
			t.Errorf("%s accepted", u)
		}
	}
	c := &Client{RedirectURIs: []string{"http://127.0.0.1/cb", "https://a.example/cb"}}
	if !redirectAllowed(c, "http://127.0.0.1:9999/cb") || redirectAllowed(c, "http://127.0.0.1:9999/other") || redirectAllowed(c, "https://a.example/cb2") {
		t.Fatal("loopback port rule")
	}
}

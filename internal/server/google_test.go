package server_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/internal/config"
	"github.com/VishiATChoudhary/ship/internal/core/coretest"
	"github.com/VishiATChoudhary/ship/internal/server"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// fakeGoogle answers the token endpoint with an unsigned ID token carrying claims, with
// the nonce of the last authorization request filled in.
type fakeGoogle struct {
	mu     sync.Mutex
	claims map[string]any
	nonce  string
}

func (g *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if r.Form.Get("code") != "good-code" || r.Form.Get("client_secret") != "sec" {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	g.mu.Lock()
	c := map[string]any{"nonce": g.nonce}
	for k, v := range g.claims {
		c[k] = v
	}
	g.mu.Unlock()
	b, _ := json.Marshal(c)
	tok := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
	_ = json.NewEncoder(w).Encode(map[string]string{"id_token": tok})
}

func googleFlow(t *testing.T, srv *httptest.Server, g *fakeGoogle, claims map[string]any) (*http.Response, []*http.Cookie) {
	t.Helper()
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(srv.URL + api.BasePath + "/auth/google?next=/ci")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("start: status %d", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	q := loc.Query()
	if q.Get("hd") != "invertix.ai" || q.Get("client_id") != "cid" || q.Get("redirect_uri") != "http://ship.test/api/v1/auth/google/callback" {
		t.Fatalf("authorize url: %s", loc)
	}
	g.mu.Lock()
	g.nonce, g.claims = q.Get("nonce"), claims
	g.mu.Unlock()
	req, _ := http.NewRequest("GET", srv.URL+api.BasePath+"/auth/google/callback?code=good-code&state="+url.QueryEscape(q.Get("state")), nil)
	for _, c := range resp.Cookies() {
		req.AddCookie(c)
	}
	cb, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cb.Body.Close()
	return cb, cb.Cookies()
}

func TestGoogleSignInDomain(t *testing.T) {
	g := &fakeGoogle{}
	gs := httptest.NewServer(g)
	defer gs.Close()
	defer server.SetGoogleTokenURL(gs.URL)()
	e := coretest.New(t, func(c *config.Config) {
		c.Google = config.Google{ClientID: "cid", ClientSecret: "sec"}
		c.AllowedEmailDomains = []string{"invertix.ai"}
	})
	srv := httptest.NewServer(server.New(server.Options{Core: e.Core}).Handler())
	defer srv.Close()
	exp := time.Now().Add(time.Hour).Unix()
	base := func(email, hd string) map[string]any {
		return map[string]any{"iss": "https://accounts.google.com", "aud": "cid", "sub": "123", "exp": exp,
			"email": email, "email_verified": true, "hd": hd, "name": "Ada L"}
	}

	// Allowed domain: account created, session set, redirected to next.
	resp, cookies := googleFlow(t, srv, g, base("Ada.L@invertix.ai", "invertix.ai"))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/ci" {
		t.Fatalf("allowed: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	var sess *http.Cookie
	for _, c := range cookies {
		if c.Name == server.SessionCookie && c.Value != "" {
			sess = c
		}
	}
	if sess == nil {
		t.Fatal("no session cookie")
	}
	req, _ := http.NewRequest("GET", srv.URL+api.BasePath+"/me", nil)
	req.AddCookie(sess)
	me, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var mr api.MeResponse
	_ = json.NewDecoder(me.Body).Decode(&mr)
	me.Body.Close()
	if mr.User.Login != "ada.l" || mr.User.ConnectionMethod != "google" || mr.User.DisplayName != "Ada L" {
		t.Fatalf("me: %+v", mr.User)
	}

	// Same person again: same account.
	googleFlow(t, srv, g, base("ada.l@invertix.ai", "invertix.ai"))
	if users, _ := e.Store.ListUsers(t.Context()); len(users) != 2 { // admin + ada.l
		t.Fatalf("users: %d", len(users))
	}

	// Refused: other domain, consumer account claiming the domain, unverified, wrong audience.
	for name, c := range map[string]map[string]any{
		"other domain":  base("eve@example.com", "example.com"),
		"no hd":         base("eve@invertix.ai", ""),
		"unverified":    func() map[string]any { m := base("eve@invertix.ai", "invertix.ai"); m["email_verified"] = false; return m }(),
		"wrong aud":     func() map[string]any { m := base("eve@invertix.ai", "invertix.ai"); m["aud"] = "other"; return m }(),
		"expired token": func() map[string]any { m := base("eve@invertix.ai", "invertix.ai"); m["exp"] = 1; return m }(),
	} {
		resp, cookies := googleFlow(t, srv, g, c)
		if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/signin?error=") {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, resp.Header.Get("Location"))
		}
		for _, ck := range cookies {
			if ck.Name == server.SessionCookie && ck.Value != "" {
				t.Fatalf("%s: got a session", name)
			}
		}
	}
	if users, _ := e.Store.ListUsers(t.Context()); len(users) != 2 {
		t.Fatalf("refused sign-ins created users: %d", len(users))
	}

	// Bad state is refused.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r2, _ := noRedirect.Get(srv.URL + api.BasePath + "/auth/google/callback?code=good-code&state=x")
	if r2.StatusCode != http.StatusFound || !strings.HasPrefix(r2.Header.Get("Location"), "/signin?error=") {
		t.Fatalf("no cookie: %d %s", r2.StatusCode, r2.Header.Get("Location"))
	}

	// Methods endpoint.
	m, _ := http.Get(srv.URL + api.BasePath + "/auth/methods")
	var mm map[string]any
	_ = json.NewDecoder(m.Body).Decode(&mm)
	m.Body.Close()
	if mm["google"] != true || mm["allowedEmailDomains"].([]any)[0] != "invertix.ai" {
		t.Fatalf("methods: %v", mm)
	}
}

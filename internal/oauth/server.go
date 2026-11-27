package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Sessions finds the signed-in Ship user of a browser request (the dashboard session).
type Sessions interface {
	User(r *http.Request) (userID, displayName string, ok bool)
	// LoginURL is where to send a browser without a session; next is the URL to come back to.
	LoginURL(next string) string
}

// MintRequest describes the API key an access token is.
type MintRequest struct {
	Name     string        // "OAuth: <app name>"
	ClientID string        // to list keys of an app
	Actions  []string      // api.APIKeyScope.Actions
	TTL      time.Duration // 1 h
}

// MintedKey is a new API key.
type MintedKey struct {
	ID        string
	Secret    string // ship_..., the access token
	ExpiresAt time.Time
}

// KeyMinter makes and revokes the scoped Ship API keys behind access tokens.
type KeyMinter interface {
	Mint(ctx context.Context, userID string, req MintRequest) (MintedKey, error)
	Revoke(ctx context.Context, keyID string) error
}

// Config tunes the server.
type Config struct {
	Issuer      string        // https://api.example.com (no trailing slash); metadata and endpoints hang off it
	Prefix      string        // "/oauth": /oauth/authorize, /oauth/token, /oauth/revoke, /oauth/register
	MCPPath     string        // "/mcp": the protected resource
	AccessTTL   time.Duration // 1 h
	CodeTTL     time.Duration // 5 min
	ReuseGrace  time.Duration // an old refresh token seen after this ends the connection; 1 min
	CSRFSecret  []byte        // random if empty
	ProductName string        // "Ship"
	Now         func() time.Time
	Log         *slog.Logger
}

// Server is the authorization server. Handler serves the protocol endpoints; the
// management methods back the dashboard API.
type Server struct {
	store Store
	sess  Sessions
	keys  KeyMinter
	cfg   Config
	mu    sync.Mutex // serializes code and refresh token use
}

func NewServer(store Store, sess Sessions, keys KeyMinter, cfg Config) *Server {
	cfg.Issuer = strings.TrimRight(cfg.Issuer, "/")
	if cfg.Prefix == "" {
		cfg.Prefix = "/oauth"
	}
	if cfg.MCPPath == "" {
		cfg.MCPPath = "/mcp"
	}
	if cfg.AccessTTL <= 0 {
		cfg.AccessTTL = time.Hour
	}
	if cfg.CodeTTL <= 0 {
		cfg.CodeTTL = 5 * time.Minute
	}
	if cfg.ReuseGrace <= 0 {
		cfg.ReuseGrace = time.Minute
	}
	if len(cfg.CSRFSecret) == 0 {
		cfg.CSRFSecret = make([]byte, 32)
		_, _ = rand.Read(cfg.CSRFSecret)
	}
	if cfg.ProductName == "" {
		cfg.ProductName = "Ship"
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Server{store: store, sess: sess, keys: keys, cfg: cfg}
}

func randToken(prefix string, n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

func hashTok(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// ---------- metadata ----------

func (s *Server) url(p string) string { return s.cfg.Issuer + s.cfg.Prefix + p }

// Metadata is the RFC 8414 document.
func (s *Server) Metadata() map[string]any {
	return map[string]any{
		"issuer":                                         s.cfg.Issuer,
		"authorization_endpoint":                         s.url("/authorize"),
		"token_endpoint":                                 s.url("/token"),
		"revocation_endpoint":                            s.url("/revoke"),
		"registration_endpoint":                          s.url("/register"),
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"client_secret_basic", "client_secret_post", "none"},
		"revocation_endpoint_auth_methods_supported":     []string{"client_secret_basic", "client_secret_post", "none"},
		"scopes_supported":                               ScopeNames(),
		"authorization_response_iss_parameter_supported": true,
	}
}

// ResourceMetadata is the RFC 9728 document of the MCP endpoint.
func (s *Server) ResourceMetadata() map[string]any {
	return map[string]any{
		"resource":                 s.cfg.Issuer + s.cfg.MCPPath,
		"authorization_servers":    []string{s.cfg.Issuer},
		"scopes_supported":         ScopeNames(),
		"bearer_methods_supported": []string{"header"},
		"resource_name":            s.cfg.ProductName + " MCP",
	}
}

// WWWAuthenticate is the header value for a 401 from the MCP endpoint, pointing clients at
// the protected resource metadata (RFC 9728 section 5.1).
func (s *Server) WWWAuthenticate() string {
	return fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource%s"`, s.cfg.Issuer, s.cfg.MCPPath)
}

// Handler serves:
//
//	GET  /.well-known/oauth-authorization-server
//	GET  /.well-known/oauth-protected-resource and /.well-known/oauth-protected-resource<MCPPath>
//	GET  <Prefix>/authorize (consent page), POST <Prefix>/authorize (consent form)
//	POST <Prefix>/token, POST <Prefix>/revoke, POST <Prefix>/register
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.cors(s.json(s.Metadata)))
	mux.HandleFunc("GET /.well-known/oauth-authorization-server"+s.cfg.Prefix, s.cors(s.json(s.Metadata)))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.cors(s.json(s.ResourceMetadata)))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource"+s.cfg.MCPPath, s.cors(s.json(s.ResourceMetadata)))
	mux.HandleFunc("GET "+s.cfg.Prefix+"/authorize", s.authorizeGet)
	mux.HandleFunc("POST "+s.cfg.Prefix+"/authorize", s.authorizePost)
	mux.HandleFunc("POST "+s.cfg.Prefix+"/token", s.cors(s.token))
	mux.HandleFunc("POST "+s.cfg.Prefix+"/revoke", s.cors(s.revoke))
	mux.HandleFunc("POST "+s.cfg.Prefix+"/register", s.cors(s.register))
	for _, p := range []string{"/token", "/revoke", "/register"} {
		mux.HandleFunc("OPTIONS "+s.cfg.Prefix+p, s.cors(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	}
	return mux
}

func (s *Server) cors(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, MCP-Protocol-Version")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		h(w, r)
	}
}

func (s *Server) json(f func() map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, f()) }
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthErr(w http.ResponseWriter, status int, code, desc string) {
	if status == 401 {
		w.Header().Set("WWW-Authenticate", `Basic realm="oauth"`)
	}
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

// ---------- redirect URIs ----------

func isLoopback(u *url.URL) bool {
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ValidateRedirectURI accepts https URLs, http on loopback (any port), and private-use
// schemes of native apps (RFC 8252). No fragments.
func ValidateRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Fragment != "" {
		return errors.New("a redirect URI is an absolute URL without a fragment")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		if u.Host == "" {
			return errors.New("an https redirect URI needs a host")
		}
	case "http":
		if !isLoopback(u) {
			return errors.New("http redirect URIs must use localhost or a loopback IP")
		}
	case "javascript", "data", "file", "vbscript":
		return fmt.Errorf("scheme %s is not allowed", u.Scheme)
	}
	return nil
}

// redirectAllowed matches exactly, except that loopback redirects match on any port
// (RFC 8252 section 7.3).
func redirectAllowed(c *Client, raw string) bool {
	if slices.Contains(c.RedirectURIs, raw) {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || !isLoopback(u) {
		return false
	}
	for _, reg := range c.RedirectURIs {
		r, err := url.Parse(reg)
		if err == nil && r.Scheme == "http" && isLoopback(r) && r.Hostname() == u.Hostname() && r.Path == u.Path {
			return true
		}
	}
	return false
}

// ---------- authorize ----------

type authzReq struct {
	client      *Client
	redirectURI string
	state       string
	challenge   string
	resource    string
	scopes      []string // requested (validated)
	askedNone   bool
}

// parseAuthz validates the request. A nil *authzReq with a message means: show an error
// page (never redirect to an unverified URI). A non-empty redirect error means: send the
// error to the client's redirect URI.
func (s *Server) parseAuthz(ctx context.Context, q url.Values) (*authzReq, string, string) {
	c, err := s.store.GetClient(ctx, q.Get("client_id"))
	if err != nil {
		return nil, "Unknown app (client_id).", ""
	}
	ru := q.Get("redirect_uri")
	if ru == "" && len(c.RedirectURIs) == 1 {
		ru = c.RedirectURIs[0]
	}
	if !redirectAllowed(c, ru) {
		return nil, "This redirect URI is not registered for the app.", ""
	}
	a := &authzReq{client: c, redirectURI: ru, state: q.Get("state"), challenge: q.Get("code_challenge"), resource: q.Get("resource")}
	if q.Get("response_type") != "code" {
		return a, "", "unsupported_response_type"
	}
	if a.challenge == "" || q.Get("code_challenge_method") != "S256" || len(a.challenge) < 43 || len(a.challenge) > 128 {
		return a, "", "invalid_request" // PKCE S256 is required
	}
	scopes, ok := parseScopes(q.Get("scope"))
	if !ok {
		return a, "", "invalid_scope"
	}
	if len(scopes) == 0 {
		scopes, a.askedNone = ScopeNames(), true
	}
	a.scopes = scopes
	return a, "", ""
}

func (s *Server) redirectErr(w http.ResponseWriter, r *http.Request, a *authzReq, code string) {
	q := url.Values{"error": {code}, "iss": {s.cfg.Issuer}}
	if a.state != "" {
		q.Set("state", a.state)
	}
	http.Redirect(w, r, addQuery(a.redirectURI, q), http.StatusFound)
}

func addQuery(raw string, q url.Values) string {
	sep := "?"
	if strings.Contains(raw, "?") {
		sep = "&"
	}
	return raw + sep + q.Encode()
}

func (s *Server) csrf(userID string, q url.Values) string {
	m := hmac.New(sha256.New, s.cfg.CSRFSecret)
	for _, k := range []string{"client_id", "redirect_uri", "state", "code_challenge", "scope", "resource"} {
		m.Write([]byte(k + "=" + q.Get(k) + "\x00"))
	}
	m.Write([]byte(userID))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Server) authorizeGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a, page, rerr := s.parseAuthz(r.Context(), q)
	if a == nil {
		s.errorPage(w, page)
		return
	}
	if rerr != "" {
		s.redirectErr(w, r, a, rerr)
		return
	}
	userID, name, ok := s.sess.User(r)
	if !ok {
		http.Redirect(w, r, s.sess.LoginURL(r.URL.RequestURI()), http.StatusFound)
		return
	}
	checked := a.scopes
	if a.askedNone {
		checked = defaultScopes()
	}
	s.consentPage(w, consentData{App: a.client.Name, ClientID: a.client.ClientID, User: name, Redirect: hostOf(a.redirectURI),
		Dynamic: a.client.Dynamic, Scopes: a.scopes, Checked: checked, Query: q, CSRF: s.csrf(userID, q), Action: s.cfg.Prefix + "/authorize",
		Product: s.cfg.ProductName})
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return raw
}

func (s *Server) authorizePost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.errorPage(w, "Bad form.")
		return
	}
	q := r.PostForm
	a, page, rerr := s.parseAuthz(r.Context(), q)
	if a == nil {
		s.errorPage(w, page)
		return
	}
	if rerr != "" {
		s.redirectErr(w, r, a, rerr)
		return
	}
	userID, _, ok := s.sess.User(r)
	if !ok {
		s.errorPage(w, "Your session ended. Sign in and try again.")
		return
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("csrf")), []byte(s.csrf(userID, q))) != 1 {
		s.errorPage(w, "This form expired. Go back to the app and start again.")
		return
	}
	if q.Get("decision") != "allow" {
		s.redirectErr(w, r, a, "access_denied")
		return
	}
	scopes := subset(q["grant"], a.scopes)
	if len(scopes) == 0 {
		s.redirectErr(w, r, a, "access_denied")
		return
	}
	code := randToken("shipcode_", 32)
	err := s.store.PutCode(r.Context(), &Code{Hash: hashTok(code), ClientID: a.client.ClientID, UserID: userID,
		RedirectURI: a.redirectURI, Scopes: scopes, Challenge: a.challenge, Resource: a.resource,
		ExpiresAt: s.cfg.Now().Add(s.cfg.CodeTTL)})
	if err != nil {
		s.errorPage(w, "Could not save the authorization. Try again.")
		return
	}
	out := url.Values{"code": {code}, "iss": {s.cfg.Issuer}}
	if a.state != "" {
		out.Set("state", a.state)
	}
	http.Redirect(w, r, addQuery(a.redirectURI, out), http.StatusFound)
}

// ---------- token ----------

func (s *Server) authClient(r *http.Request) (*Client, string, string) {
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	c, err := s.store.GetClient(r.Context(), id)
	if err != nil {
		return nil, "invalid_client", "unknown client"
	}
	if c.Public {
		if secret != "" {
			return nil, "invalid_client", "this app has no secret"
		}
		return c, "", ""
	}
	if secret == "" || subtle.ConstantTimeCompare([]byte(hashTok(secret)), []byte(c.SecretHash)) != 1 {
		return nil, "invalid_client", "wrong client secret"
	}
	return c, "", ""
}

func pkceOK(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthErr(w, 400, "invalid_request", "bad form body")
		return
	}
	c, code, desc := s.authClient(r)
	if c == nil {
		oauthErr(w, 401, code, desc)
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.exchangeCode(w, r, c)
	case "refresh_token":
		s.refresh(w, r, c)
	default:
		oauthErr(w, 400, "unsupported_grant_type", "use authorization_code or refresh_token")
	}
}

func (s *Server) exchangeCode(w http.ResponseWriter, r *http.Request, c *Client) {
	ctx := r.Context()
	s.mu.Lock()
	defer s.mu.Unlock()
	code, err := s.store.GetCode(ctx, hashTok(r.PostForm.Get("code")))
	if err != nil || code.ClientID != c.ClientID {
		oauthErr(w, 400, "invalid_grant", "unknown code")
		return
	}
	if code.Used { // a replayed code ends what it produced (OAuth 2.1 section 4.1.3)
		if code.GrantID != "" {
			_ = s.revokeGrant(ctx, code.GrantID)
		}
		oauthErr(w, 400, "invalid_grant", "the code was already used")
		return
	}
	code.Used = true
	_ = s.store.PutCode(ctx, code)
	if s.cfg.Now().After(code.ExpiresAt) {
		oauthErr(w, 400, "invalid_grant", "the code expired")
		return
	}
	if ru := r.PostForm.Get("redirect_uri"); ru != "" && ru != code.RedirectURI {
		oauthErr(w, 400, "invalid_grant", "redirect_uri does not match")
		return
	}
	if !pkceOK(r.PostForm.Get("code_verifier"), code.Challenge) {
		oauthErr(w, 400, "invalid_grant", "code_verifier does not match")
		return
	}
	now := s.cfg.Now().UTC()
	g := &Grant{ID: randToken("grant_", 12), ClientID: c.ClientID, UserID: code.UserID, Scopes: code.Scopes,
		Resource: code.Resource, CreatedAt: now}
	resp, err := s.issue(ctx, c, g)
	if err != nil {
		oauthErr(w, 500, "server_error", "could not issue tokens")
		return
	}
	code.GrantID = g.ID
	_ = s.store.PutCode(ctx, code)
	writeJSON(w, 200, resp)
}

// issue mints a new access key and refresh token for a grant and saves it.
func (s *Server) issue(ctx context.Context, c *Client, g *Grant) (map[string]any, error) {
	key, err := s.keys.Mint(ctx, g.UserID, MintRequest{Name: "OAuth: " + c.Name, ClientID: c.ClientID, Actions: g.Scopes, TTL: s.cfg.AccessTTL})
	if err != nil {
		return nil, err
	}
	refresh := randToken("shiprt_", 32)
	g.KeyID, g.AccessHash = key.ID, hashTok(key.Secret)
	g.PrevRefreshHash, g.RefreshHash, g.RotatedAt = g.RefreshHash, hashTok(refresh), s.cfg.Now()
	if err := s.store.PutGrant(ctx, g); err != nil {
		_ = s.keys.Revoke(ctx, key.ID)
		return nil, err
	}
	return map[string]any{"access_token": key.Secret, "token_type": "Bearer", "expires_in": int(s.cfg.AccessTTL.Seconds()),
		"refresh_token": refresh, "scope": strings.Join(g.Scopes, " ")}, nil
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request, c *Client) {
	ctx := r.Context()
	s.mu.Lock()
	defer s.mu.Unlock()
	h := hashTok(r.PostForm.Get("refresh_token"))
	g, err := s.store.FindGrant(ctx, h)
	if err != nil || g.ClientID != c.ClientID || (g.RefreshHash != h && g.PrevRefreshHash != h) {
		oauthErr(w, 400, "invalid_grant", "unknown refresh token")
		return
	}
	if g.RefreshHash != h { // an old refresh token
		if s.cfg.Now().Sub(g.RotatedAt) > s.cfg.ReuseGrace {
			_ = s.revokeGrant(ctx, g.ID) // reuse: the token leaked or two workers raced
			oauthErr(w, 400, "invalid_grant", "the refresh token was already used; the connection is ended")
			return
		}
		oauthErr(w, 400, "invalid_grant", "the refresh token was just rotated; use the newest one")
		return
	}
	if sc := r.PostForm.Get("scope"); sc != "" { // narrowing is allowed
		want, ok := parseScopes(sc)
		if !ok || len(subset(want, g.Scopes)) != len(want) {
			oauthErr(w, 400, "invalid_scope", "a refresh cannot add scopes")
			return
		}
		g.Scopes = subset(want, g.Scopes)
	}
	old := g.KeyID
	resp, err := s.issue(ctx, c, g)
	if err != nil {
		oauthErr(w, 500, "server_error", "could not issue tokens")
		return
	}
	if old != "" {
		_ = s.keys.Revoke(ctx, old) // the old access token stops at once
	}
	writeJSON(w, 200, resp)
}

func (s *Server) revokeGrant(ctx context.Context, id string) error {
	g, err := s.store.GetGrant(ctx, id)
	if err != nil {
		return err
	}
	if g.KeyID != "" {
		_ = s.keys.Revoke(ctx, g.KeyID)
	}
	return s.store.DeleteGrant(ctx, id)
}

// revoke implements RFC 7009: a refresh or an access token ends the whole connection.
func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthErr(w, 400, "invalid_request", "bad form body")
		return
	}
	tok := r.PostForm.Get("token")
	if tok == "" {
		oauthErr(w, 400, "invalid_request", "token is required")
		return
	}
	g, err := s.store.FindGrant(r.Context(), hashTok(tok))
	if err == nil {
		// A confidential client must authenticate to revoke; public clients may not.
		if c, cerr := s.store.GetClient(r.Context(), g.ClientID); cerr == nil && !c.Public {
			if ac, _, _ := s.authClient(r); ac == nil || ac.ClientID != c.ClientID {
				oauthErr(w, 401, "invalid_client", "authenticate the app to revoke its tokens")
				return
			}
		}
		s.mu.Lock()
		_ = s.revokeGrant(r.Context(), g.ID)
		s.mu.Unlock()
	}
	w.WriteHeader(200) // unknown tokens are not an error (RFC 7009 section 2.2)
}

// ---------- registration ----------

// register implements RFC 7591 dynamic client registration (public clients by default).
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		Scope                   string   `json:"scope"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		oauthErr(w, 400, "invalid_client_metadata", "send JSON client metadata")
		return
	}
	method := req.TokenEndpointAuthMethod
	if method == "" {
		method = "none"
	}
	if method != "none" && method != "client_secret_basic" && method != "client_secret_post" {
		oauthErr(w, 400, "invalid_client_metadata", "unsupported token_endpoint_auth_method")
		return
	}
	for _, gt := range req.GrantTypes {
		if gt != "authorization_code" && gt != "refresh_token" {
			oauthErr(w, 400, "invalid_client_metadata", "unsupported grant type "+gt)
			return
		}
	}
	if req.Scope != "" {
		if _, ok := parseScopes(req.Scope); !ok {
			oauthErr(w, 400, "invalid_client_metadata", "unknown scope")
			return
		}
	}
	c, secret, err := s.newClient(r.Context(), "", api.CreateOAuthAppRequest{Name: firstNonEmpty(req.ClientName, "MCP client"),
		RedirectURIs: req.RedirectURIs, NoSecret: method == "none"}, true)
	if err != nil {
		oauthErr(w, 400, "invalid_redirect_uri", err.Error())
		return
	}
	resp := map[string]any{"client_id": c.ClientID, "client_id_issued_at": c.CreatedAt.Unix(), "client_name": c.Name,
		"redirect_uris": c.RedirectURIs, "token_endpoint_auth_method": method,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}}
	if secret != "" {
		resp["client_secret"], resp["client_secret_expires_at"] = secret, 0
	}
	writeJSON(w, 201, resp)
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

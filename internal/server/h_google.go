package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/pkg/api"
)

// "Sign in with Google" (OpenID Connect authorization code flow).
//
//	GET /api/v1/auth/google?next=/sandboxes   redirects to Google
//	GET /api/v1/auth/google/callback          back from Google: sets the session cookie
//	GET /api/v1/auth/methods                  what the sign-in page should offer
//
// The ID token comes straight from Google's token endpoint over TLS in exchange for the
// code and the client secret, so its claims are trusted without checking the signature
// (OpenID Connect Core 3.1.3.7). State and nonce are bound to the browser by a cookie.

var (
	googleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenURL = "https://oauth2.googleapis.com/token"
	googleHTTP     = &http.Client{Timeout: 15 * time.Second}
)

const googleCookie = "ship_google"

func (s *Server) googleRedirectURI() string {
	return s.c.PublicURL() + api.BasePath + "/auth/google/callback"
}

func (s *Server) handleAuthMethods(w http.ResponseWriter, r *http.Request) error {
	cfg := s.c.Config()
	writeJSON(w, 200, map[string]any{
		"ok": true, "type": "auth.methods",
		"google":              cfg.Google.ClientID != "",
		"restricted":          len(cfg.AllowedEmailDomains) > 0, // which domains is not public
		"openSignup":          cfg.OpenSignup,
	})
	return nil
}

func safeNext(next string) string {
	if next == "" || next[0] != '/' || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/playground"
	}
	return next
}

func (s *Server) handleGoogleStart(w http.ResponseWriter, r *http.Request) error {
	cfg := s.c.Config()
	if cfg.Google.ClientID == "" {
		return core.NotFound("Google sign-in (not configured on this server)")
	}
	state, nonce := core.RandomString(32), core.RandomString(32)
	next := safeNext(r.URL.Query().Get("next"))
	http.SetCookie(w, &http.Cookie{Name: googleCookie, Path: api.BasePath + "/auth/google",
		Value:    state + "." + nonce + "." + base64.RawURLEncoding.EncodeToString([]byte(next)),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
	q := url.Values{
		"client_id":     {cfg.Google.ClientID},
		"redirect_uri":  {s.googleRedirectURI()},
		"response_type": {"code"},
		"scope":         {"openid email profile"},
		"state":         {state},
		"nonce":         {nonce},
		"prompt":        {"select_account"},
	}
	if len(cfg.AllowedEmailDomains) == 1 {
		q.Set("hd", cfg.AllowedEmailDomains[0]) // a hint for the account chooser; checked on return
	}
	http.Redirect(w, r, googleAuthURL+"?"+q.Encode(), http.StatusFound)
	return nil
}

func (s *Server) handleGoogleCallback(w http.ResponseWriter, r *http.Request) error {
	fail := func(code, msg string) error {
		s.log.Info("google sign-in refused", "code", code, "msg", msg)
		http.Redirect(w, r, "/signin?"+url.Values{"error": {msg}}.Encode(), http.StatusFound)
		return nil
	}
	cfg := s.c.Config()
	if cfg.Google.ClientID == "" {
		return core.NotFound("Google sign-in (not configured on this server)")
	}
	ck, err := r.Cookie(googleCookie)
	http.SetCookie(w, &http.Cookie{Name: googleCookie, Path: api.BasePath + "/auth/google", MaxAge: -1, HttpOnly: true})
	if err != nil {
		return fail("no_state", "The sign-in took too long or cookies are blocked. Try again.")
	}
	parts := strings.Split(ck.Value, ".")
	if len(parts) != 3 || parts[0] == "" || r.URL.Query().Get("state") != parts[0] {
		return fail("bad_state", "The sign-in could not be verified. Try again.")
	}
	nb, _ := base64.RawURLEncoding.DecodeString(parts[2])
	next := safeNext(string(nb))
	if e := r.URL.Query().Get("error"); e != "" {
		return fail("google_"+e, "Google sign-in was cancelled.")
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		return fail("no_code", "Google returned no code. Try again.")
	}
	claims, err := googleExchange(r.Context(), cfg.Google.ClientID, cfg.Google.ClientSecret, code, s.googleRedirectURI())
	if err != nil {
		s.log.Warn("google sign-in: token exchange", "err", err)
		return fail("exchange", "Google sign-in failed. Try again.")
	}
	if err := claims.check(cfg.Google.ClientID, parts[1], time.Now()); err != nil {
		s.log.Warn("google sign-in: id token", "err", err)
		return fail("id_token", "Google sign-in could not be verified. Try again.")
	}
	u, tok, err := s.c.GoogleSignIn(r.Context(), core.GoogleIdentity{Subject: claims.Sub, Email: claims.Email,
		EmailVerified: claims.verified(), HostedDomain: claims.HD, Name: claims.Name})
	if err != nil {
		if e, ok := err.(*core.Error); ok && e.Status < 500 {
			return fail(e.Code, e.Message)
		}
		return err
	}
	s.setSession(w, r, tok)
	s.log.Info("google sign-in", "user", u.Login)
	http.Redirect(w, r, next, http.StatusFound)
	return nil
}

type googleClaims struct {
	Iss           string          `json:"iss"`
	Aud           string          `json:"aud"`
	Sub           string          `json:"sub"`
	Exp           int64           `json:"exp"`
	Nonce         string          `json:"nonce"`
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"` // bool, sometimes "true"
	HD            string          `json:"hd"`
	Name          string          `json:"name"`
}

func (c *googleClaims) verified() bool {
	v := strings.Trim(string(c.EmailVerified), `"`)
	return v == "true"
}

func (c *googleClaims) check(clientID, nonce string, now time.Time) error {
	switch {
	case c.Iss != "https://accounts.google.com" && c.Iss != "accounts.google.com":
		return fmt.Errorf("issuer %q", c.Iss)
	case c.Aud != clientID:
		return fmt.Errorf("audience %q", c.Aud)
	case c.Sub == "":
		return fmt.Errorf("no subject")
	case now.Unix() > c.Exp:
		return fmt.Errorf("expired")
	case c.Nonce != nonce:
		return fmt.Errorf("nonce mismatch")
	}
	return nil
}

func googleExchange(ctx context.Context, clientID, secret, code, redirect string) (*googleClaims, error) {
	form := url.Values{"code": {code}, "client_id": {clientID}, "client_secret": {secret},
		"redirect_uri": {redirect}, "grant_type": {"authorization_code"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, googleTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := googleHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token endpoint: %s", resp.Status)
	}
	var tr struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.IDToken == "" {
		return nil, fmt.Errorf("token endpoint: no id_token")
	}
	seg := strings.Split(tr.IDToken, ".")
	if len(seg) != 3 {
		return nil, fmt.Errorf("id_token: not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(seg[1], "="))
	if err != nil {
		return nil, fmt.Errorf("id_token: %w", err)
	}
	var c googleClaims
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, fmt.Errorf("id_token: %w", err)
	}
	return &c, nil
}

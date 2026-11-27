package aiproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/credentials"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Credentials resolves real secrets for a profile. *credentials.Service implements it.
type Credentials interface {
	Active(ctx context.Context, profileID, kind string) (credentials.Secret, error)
	Failover(ctx context.Context, profileID, kind, failedAccountID string) (credentials.Secret, bool, error)
	CustomAPI(ctx context.Context, profileID, name string) (credentials.CustomSecret, error)
}

// Proxy is the http.Handler mounted at Prefix (default "/ai").
type Proxy struct {
	Resolver Resolver
	Creds    Credentials
	Usage    UsageRecorder // optional
	Routes   map[string]Route
	Client   *http.Client
	Prefix   string
	// Failover retries a request on the next account of the credential when the upstream
	// answers 401 or 429 and the credential has more than one account.
	Failover    bool
	MaxBodySize int64
	Now         func() time.Time
	Log         *slog.Logger
}

// New returns a Proxy with the default routes, failover on, and a streaming-safe client.
func New(res Resolver, creds Credentials, usage UsageRecorder) *Proxy {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 10 * time.Minute
	return &Proxy{Resolver: res, Creds: creds, Usage: usage, Routes: DefaultRoutes(),
		Client: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		Prefix: "/ai", Failover: true, MaxBodySize: 64 << 20, Now: time.Now, Log: slog.Default()}
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.ErrorBody{OK: false, Type: "error", Status: status, Code: code, Message: msg,
		Error: api.ErrorDetail{Code: code, Message: msg, Status: status}})
}

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, strings.TrimRight(p.Prefix, "/"))
	rest = strings.TrimPrefix(rest, "/")
	name, rest, _ := strings.Cut(rest, "/")
	if name == "" {
		writeErr(w, 404, "not_found", "unknown AI proxy route")
		return
	}
	custom := ""
	if name == "custom" {
		custom, rest, _ = strings.Cut(rest, "/")
		if custom == "" {
			writeErr(w, 404, "not_found", "missing custom API name")
			return
		}
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." || seg == "." {
			writeErr(w, 400, "invalid_path", "dot segments are not allowed")
			return
		}
	}
	route, ok := p.Routes[name]
	if custom == "" && !ok {
		writeErr(w, 404, "not_found", "unknown AI proxy route "+name)
		return
	}

	var tok string
	bearer := false
	if custom != "" {
		tok = anyToken(r)
	} else {
		tok, bearer = authToken(r)
	}
	if tok == "" {
		writeErr(w, 401, "missing_proxy_token", "send the sandbox AI proxy token in x-api-key or Authorization: Bearer")
		return
	}
	grant, err := p.Resolver.ResolveToken(r.Context(), tok)
	if err != nil {
		if errors.Is(err, ErrUnknownToken) {
			writeErr(w, 401, "invalid_proxy_token", "unknown or expired AI proxy token")
		} else {
			writeErr(w, 500, "internal", "token lookup failed")
		}
		return
	}
	if grant.Blocked {
		writeErr(w, 403, "ai_access_blocked", "AI access is blocked for this sandbox")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, p.MaxBodySize+1))
	if err != nil {
		writeErr(w, 400, "bad_request", "cannot read request body")
		return
	}
	if int64(len(body)) > p.MaxBodySize {
		writeErr(w, 413, "body_too_large", "request body too large")
		return
	}
	reqModel := modelOf(body)

	if custom != "" {
		p.serveCustom(w, r, grant, tok, custom, rest, body, reqModel)
		return
	}

	kinds := route.Kinds
	if route.Auth == AuthAnthropicAuto && bearer {
		kinds = []string{credentials.ClaudeSubscription, credentials.AnthropicAPIKey}
	}
	var sec credentials.Secret
	for _, k := range kinds {
		if sec, err = p.Creds.Active(r.Context(), grant.ProfileID, k); err == nil {
			break
		}
	}
	if sec.Value == "" {
		writeErr(w, 409, "provider_not_configured", "the credential profile has no credential for "+name)
		return
	}

	target := route.Upstream + "/" + rest
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	tried := map[string]bool{}
	for {
		tried[sec.AccountID] = true
		out, err := p.newUpstream(r, target, body)
		if err != nil {
			writeErr(w, 400, "bad_request", err.Error())
			return
		}
		if err := setAuth(out, route.Auth, sec); err != nil {
			writeErr(w, 500, "invalid_credential", err.Error())
			return
		}
		resp, err := p.Client.Do(out)
		if err != nil {
			p.record(r.Context(), grant, sec.Kind, Usage{Model: reqModel}, true)
			writeErr(w, 502, "upstream_error", "the provider did not answer")
			return
		}
		if p.Failover && (resp.StatusCode == 401 || resp.StatusCode == 429) {
			next, ok, ferr := p.Creds.Failover(r.Context(), grant.ProfileID, sec.Kind, sec.AccountID)
			if ferr == nil && ok && !tried[next.AccountID] {
				p.Log.Info("aiproxy: failover to next account", "sandbox", grant.SandboxID, "credential", sec.Kind, "status", resp.StatusCode)
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				p.record(r.Context(), grant, sec.Kind, Usage{Model: reqModel}, true)
				sec = next
				continue
			}
		}
		u := p.stream(w, resp)
		if u.Model == "" {
			u.Model = reqModel
		}
		p.record(r.Context(), grant, sec.Kind, u, resp.StatusCode >= 400)
		return
	}
}

func (p *Proxy) serveCustom(w http.ResponseWriter, r *http.Request, g Grant, tok, name, rest string, body []byte, model string) {
	c, err := p.Creds.CustomAPI(r.Context(), g.ProfileID, name)
	if err != nil {
		writeErr(w, 404, "not_found", "no custom API "+name)
		return
	}
	// The secret replaces the placeholder in any header and in the query, never in the path.
	q := r.URL.Query()
	for k, vs := range q {
		for i, v := range vs {
			vs[i] = strings.ReplaceAll(v, tok, c.Value)
		}
		q[k] = vs
	}
	target := c.BaseURL
	if rest != "" {
		target += "/" + rest
	}
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	out, err := p.newUpstream(r, target, body)
	if err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	for k, vs := range r.Header {
		if isHop(k) {
			continue
		}
		out.Header.Del(k)
		for _, v := range vs {
			out.Header.Add(k, strings.ReplaceAll(v, tok, c.Value))
		}
	}
	out.Header.Del("Accept-Encoding")
	resp, err := p.Client.Do(out)
	if err != nil {
		p.record(r.Context(), g, "custom:"+name, Usage{Model: model}, true)
		writeErr(w, 502, "upstream_error", "the API did not answer")
		return
	}
	u := p.stream(w, resp)
	if u.Model == "" {
		u.Model = model
	}
	p.record(r.Context(), g, "custom:"+name, u, resp.StatusCode >= 400)
}

func isHop(k string) bool {
	for _, h := range hopHeaders {
		if strings.EqualFold(k, h) {
			return true
		}
	}
	return false
}

// newUpstream copies the client request minus hop-by-hop, auth and forwarding headers.
func (p *Proxy) newUpstream(r *http.Request, target string, body []byte) (*http.Request, error) {
	if _, err := url.Parse(target); err != nil {
		return nil, err
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, vs := range r.Header {
		switch {
		case isHop(k), strings.EqualFold(k, "Authorization"), strings.EqualFold(k, "X-Api-Key"),
			strings.EqualFold(k, "Accept-Encoding"), strings.EqualFold(k, "Host"),
			strings.HasPrefix(strings.ToLower(k), "x-forwarded-"), strings.EqualFold(k, "Forwarded"):
			continue
		}
		out.Header[k] = append([]string(nil), vs...)
	}
	out.ContentLength = int64(len(body))
	return out, nil
}

const oauthBeta = "oauth-2025-04-20"

// setAuth puts the real credential on the upstream request, only in Authorization or x-api-key.
func setAuth(out *http.Request, style AuthStyle, sec credentials.Secret) error {
	switch style {
	case AuthXAPIKey:
		out.Header.Set("x-api-key", sec.Value)
	case AuthAnthropicAuto:
		if sec.Kind == credentials.ClaudeSubscription {
			out.Header.Set("Authorization", "Bearer "+sec.Value)
			beta := out.Header.Get("anthropic-beta")
			if !strings.Contains(beta, oauthBeta) {
				if beta != "" {
					beta += ","
				}
				out.Header.Set("anthropic-beta", beta+oauthBeta)
			}
		} else {
			out.Header.Set("x-api-key", sec.Value)
		}
	case AuthChatGPT:
		var auth struct {
			Tokens struct {
				AccessToken string `json:"access_token"`
				AccountID   string `json:"account_id"`
			} `json:"tokens"`
		}
		if err := json.Unmarshal([]byte(sec.Value), &auth); err != nil || auth.Tokens.AccessToken == "" {
			return errors.New("the ChatGPT sign-in has no access token")
		}
		out.Header.Set("Authorization", "Bearer "+auth.Tokens.AccessToken)
		if auth.Tokens.AccountID != "" {
			out.Header.Set("chatgpt-account-id", auth.Tokens.AccountID)
		}
	default:
		out.Header.Set("Authorization", "Bearer "+sec.Value)
	}
	return nil
}

// stream copies the upstream response to the client, flushing every chunk (SSE friendly),
// and returns the usage found in it.
func (p *Proxy) stream(w http.ResponseWriter, resp *http.Response) Usage {
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		if isHop(k) || strings.EqualFold(k, "Content-Length") {
			continue
		}
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.StatusCode)
	m := newMeter(resp.Header.Get("Content-Type"))
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			_, _ = m.Write(buf[:n])
			if _, werr := w.Write(buf[:n]); werr != nil {
				break
			}
			_ = rc.Flush()
		}
		if err != nil {
			break
		}
	}
	return m.Finish()
}

func (p *Proxy) record(ctx context.Context, g Grant, cred string, u Usage, isErr bool) {
	if p.Usage == nil {
		return
	}
	rec := UsageRecord{SandboxID: g.SandboxID, ProfileID: g.ProfileID, OwnerID: g.OwnerID,
		Day: p.Now().UTC().Format(time.DateOnly), Credential: cred, Model: u.Model, Requests: 1, Usage: u}
	if isErr {
		rec.Errors = 1
	}
	// Record even when the client went away mid-stream.
	if err := p.Usage.RecordUsage(context.WithoutCancel(ctx), rec); err != nil {
		p.Log.Warn("aiproxy: record usage", "err", err)
	}
}

func modelOf(body []byte) string {
	var b struct {
		Model string `json:"model"`
	}
	if len(body) > 0 && body[0] == '{' {
		_ = json.Unmarshal(body, &b)
	}
	return b.Model
}

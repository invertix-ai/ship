// Package server is the HTTP layer of shipd: the /api/v1 REST API (envelope, errors,
// auth, scopes, rate limits, idempotency), WebSockets (pty, forward, ssh tunnel), signed
// file URLs, docs, the dashboard, and host-based dispatch to the edge proxy.
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/invertix-ai/ship/docs"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/edge"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

// TelemetryTester sends a test export (implemented by *telemetry.Exporter).
type TelemetryTester interface {
	Test(ctx context.Context, t *store.Telemetry) (ok bool, status *int, message *string)
}

type Options struct {
	Core      *core.Core
	Logger    *slog.Logger
	Dashboard http.Handler // web.Handler(); nil = none
	Telemetry TelemetryTester
	DocsDir   string
	// Routes are extra endpoints from integrations (Ship CI, OAuth).
	Routes []Route
	// MCPAuthenticate, when set, is the WWW-Authenticate value of a 401 from /mcp (OAuth
	// resource metadata, so MCP clients can sign in).
	MCPAuthenticate string
}

// Route is an extra endpoint. Exactly one of Public (no Ship auth) and Authed is set.
// Pattern is a ServeMux pattern such as "GET /api/v1/ci".
type Route struct {
	Pattern string
	Public  http.Handler
	Authed  func(w http.ResponseWriter, r *http.Request, p *core.Principal) error
}

// WriteJSON writes v with status (for Route handlers).
func WriteJSON(w http.ResponseWriter, status int, v any) { writeJSON(w, status, v) }

type Server struct {
	c       *core.Core
	log     *slog.Logger
	mux     *http.ServeMux
	edge    *edge.Proxy
	web     http.Handler
	tel     TelemetryTester
	docsDir string
	extra   []Route
	mcpAuth string
}

func New(o Options) *Server {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	s := &Server{c: o.Core, log: o.Logger, mux: http.NewServeMux(), edge: edge.New(o.Core, o.Logger), web: o.Dashboard, tel: o.Telemetry, docsDir: o.DocsDir, extra: o.Routes, mcpAuth: o.MCPAuthenticate}
	s.routes()
	return s
}

// Handler is the root handler: edge hosts go to the public URL proxy, the rest to the API.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.edge.Match(r.Host) {
			s.edge.ServeHTTP(w, r)
			return
		}
		s.serveAPI(w, r)
	})
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	rid := r.Header.Get("X-Request-Id")
	if rid == "" || len(rid) > 64 {
		b := make([]byte, 8)
		rand.Read(b)
		rid = "req_" + hex.EncodeToString(b)
	}
	w.Header().Set("X-Request-Id", rid)
	r = r.WithContext(context.WithValue(r.Context(), ridKey{}, rid))
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: 200}
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				panic(v)
			}
			s.log.Error("handler panic", "path", r.URL.Path, "panic", v, "requestId", rid)
			if !rec.wrote {
				s.writeErr(rec, r, core.Errf(500, "internal_error", "internal error"))
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.log.Debug("request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "dur", time.Since(start), "requestId", rid)
		}
	}()
	s.mux.ServeHTTP(rec, r)
}

type ridKey struct{}
type principalKey struct{}

func requestID(r *http.Request) string {
	v, _ := r.Context().Value(ridKey{}).(string)
	return v
}

// statusRecorder remembers the status; it keeps Flusher/Hijacker working.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// ---------- responses ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func env(typ string) api.Envelope { return api.Envelope{OK: true, Type: typ} }

type httpError interface {
	HTTPStatus() int
	ErrorCode() string
}

// writeErr renders any error as api.ErrorBody.
func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	status, code, msg := 500, "internal_error", "internal error"
	var details map[string]any
	retry := 0
	var he httpError
	switch {
	case errors.As(err, &he):
		status, code, msg = he.HTTPStatus(), he.ErrorCode(), err.Error()
		if ce := core.AsError(err); ce != nil {
			msg, details, retry = ce.Message, ce.Details, ce.RetryAfter
		} else {
			if d, ok := err.(interface{ ErrorDetails() map[string]any }); ok {
				details = d.ErrorDetails()
			}
			if m, ok := err.(interface{ ErrorMessage() string }); ok {
				msg = m.ErrorMessage()
			}
		}
	case errors.Is(err, store.ErrNotFound):
		status, code, msg = 404, "not_found", "not found"
	case errors.Is(err, context.Canceled):
		status, code, msg = 499, "canceled", "request canceled"
	case errors.Is(err, context.DeadlineExceeded):
		status, code, msg = 504, "timeout", "operation timed out"
	default:
		s.log.Error("request failed", "path", r.URL.Path, "err", err, "requestId", requestID(r))
	}
	if status == 0 {
		status = 500
	}
	if status == 429 || status == 503 {
		if retry <= 0 {
			retry = 5
		}
		w.Header().Set("Retry-After", strconv.Itoa(retry))
	}
	body := api.ErrorBody{OK: false, Type: "error", Status: status, Code: code, Message: msg,
		Error: api.ErrorDetail{Code: code, Message: msg, Status: status, Details: details}, RequestID: requestID(r)}
	if status == 429 || status == 503 {
		body.RetryAfterSeconds = retry
	}
	writeJSON(w, status, body)
}

// ---------- auth ----------

// SessionCookie is the dashboard session cookie.
const SessionCookie = "ship_session"

func bearer(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if t, ok := strings.CutPrefix(h, "Bearer "); ok {
			return strings.TrimSpace(t)
		}
	}
	if k := r.Header.Get("X-API-Key"); k != "" {
		return k
	}
	return ""
}

// authenticate resolves the caller from a key (header, or access_token query for
// websockets and downloads) or the session cookie.
func (s *Server) authenticate(r *http.Request) (*core.Principal, error) {
	tok := bearer(r)
	if tok == "" {
		tok = r.URL.Query().Get("access_token")
	}
	if tok != "" {
		return s.c.AuthenticateKey(r.Context(), tok)
	}
	if ck, err := r.Cookie(SessionCookie); err == nil && ck.Value != "" {
		return s.c.AuthenticateSession(r.Context(), ck.Value)
	}
	return nil, core.Errf(401, "unauthorized", "missing credentials: send Authorization: Bearer <api key>")
}

type handler func(w http.ResponseWriter, r *http.Request, p *core.Principal) error

// authed wraps a handler with authentication, account status checks and rate limiting.
func (s *Server) authed(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.authenticate(r)
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		if p.User.Status == "suspended" {
			s.writeErr(w, r, core.Forbidden("account_suspended", "account is suspended"))
			return
		}
		if p.User.Status == "closed" && !(r.URL.Path == api.BasePath+"/me" || r.URL.Path == api.BasePath+"/account/reopen") {
			s.writeErr(w, r, core.Forbidden("account_closed", "account is closed; POST /account/reopen to reopen it"))
			return
		}
		rk := "u:" + p.UserID()
		if p.Key != nil {
			rk = "k:" + p.Key.ID
		}
		rl := s.c.RateLimit(rk)
		w.Header().Set("RateLimit-Limit", strconv.Itoa(rl.Limit))
		w.Header().Set("RateLimit-Remaining", strconv.Itoa(rl.Remaining))
		w.Header().Set("RateLimit-Reset", strconv.Itoa(int(rl.Reset.Seconds()+0.999)))
		if !rl.Allowed {
			s.writeErr(w, r, core.RateLimited("rate_limited", int(rl.Reset.Seconds()+0.999), "too many requests; slow down"))
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
		if err := h(w, r, p); err != nil {
			s.writeErr(w, r, err)
		}
	}
}

// public wraps an unauthenticated handler (still rate limited by client address).
func (s *Server) public(h func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rl := s.c.RateLimit("ip:" + s.clientIP(r))
		if !rl.Allowed {
			s.writeErr(w, r, core.RateLimited("rate_limited", int(rl.Reset.Seconds()+0.999), "too many requests; slow down"))
			return
		}
		if err := h(w, r); err != nil {
			s.writeErr(w, r, err)
		}
	}
}

func (s *Server) clientIP(r *http.Request) string {
	if s.c.Config().TrustProxy {
		if xf := r.Header.Get("X-Forwarded-For"); xf != "" {
			ip, _, _ := strings.Cut(xf, ",")
			return strings.TrimSpace(ip)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ---------- request helpers ----------

const maxJSONBody = 16 << 20

// decode reads a JSON body into v; an empty body is allowed (v keeps zero values).
func decode(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBody+1))
	if err != nil {
		return core.BadRequest("reading body: %v", err)
	}
	if len(b) > maxJSONBody {
		return core.Errf(413, "body_too_large", "request body too large")
	}
	return decodeBytes(b, v)
}

// decodeBytes strictly decodes a JSON request body into v (see core.DecodeJSON).
func decodeBytes(b []byte, v any) error { return core.DecodeJSON(b, v) }

// rawJSON reads the body keeping the bytes (to detect explicit nulls).
func rawJSON(r *http.Request) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBody+1))
	if err != nil {
		return nil, core.BadRequest("reading body: %v", err)
	}
	if len(b) > maxJSONBody {
		return nil, core.Errf(413, "body_too_large", "request body too large")
	}
	return b, nil
}

// hasNull reports whether the top-level JSON object has key set to null.
func hasNull(b []byte, key string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return false
	}
	v, ok := m[key]
	return ok && strings.TrimSpace(string(v)) == "null"
}

func qInt(r *http.Request, k string, def int) int {
	if v := r.URL.Query().Get(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// qLimit reads the "limit" query parameter: def when absent, a 400 when it is not an
// integer from 1 to max (rather than silently using the default or a clamped value).
func qLimit(r *http.Request, def, max int) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > max {
		return 0, core.BadRequest("limit must be an integer from 1 to %d", max)
	}
	return n, nil
}

func qBool(r *http.Request, k string) bool {
	switch strings.ToLower(r.URL.Query().Get(k)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func qTime(r *http.Request, k string) (time.Time, error) {
	v := r.URL.Query().Get(k)
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t, nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n > 1e12 {
			return time.UnixMilli(n), nil
		}
		return time.Unix(n, 0), nil
	}
	return time.Time{}, core.BadRequest("%s must be RFC 3339, YYYY-MM-DD or unix seconds", k)
}

func pageInfo(next string, limit int) api.PageInfo {
	pi := api.PageInfo{Limit: limit}
	if next != "" {
		pi.NextCursor, pi.HasMore = &next, true
	}
	return pi
}

// ---------- docs ----------

// serveDocs serves /llms.txt and /docs/* from DocsDir when set (development), else from the
// copy embedded in the binary. /docs/ is llms.txt; /docs/cli and /docs/cli.md are cli.md.
func (s *Server) serveDocs(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/docs")
	if r.URL.Path == "/llms.txt" || rel == "" || rel == "/" {
		rel = "/llms.txt"
	}
	rel = strings.TrimPrefix(path.Clean("/"+rel), "/")
	var fsys fs.FS = docs.FS
	if s.docsDir != "" {
		fsys = os.DirFS(s.docsDir)
	}
	name := rel
	if st, err := fs.Stat(fsys, name); err != nil || st.IsDir() {
		if _, err := fs.Stat(fsys, name+".md"); err == nil {
			name += ".md"
		} else if _, err := fs.Stat(fsys, path.Join(name, "index.md")); err == nil {
			name = path.Join(name, "index.md")
		} else {
			s.writeErr(w, r, core.NotFound("page "+rel))
			return
		}
	}
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		s.writeErr(w, r, core.NotFound("page "+rel))
		return
	}
	if strings.HasSuffix(name, ".md") {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(b)
}

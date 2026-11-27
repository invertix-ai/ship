// Package client is the Go client for the Ship public REST API (pkg/api).
//
//	c := client.New("https://api.ship.example", os.Getenv("SHIP_API_KEY"))
//	sb, err := c.CreateSandbox(ctx, &api.CreateSandboxRequest{Type: "small"})
//	sb, err = c.WaitReady(ctx, sb.Sandbox.ID)
//	code, err := c.RunCommand(ctx, sb.ID, &api.CommandRequest{Command: "make test"}, os.Stdout, os.Stderr)
//
// Every method returns *Error for non-2xx answers. Idempotent calls (GET, PUT, DELETE and
// POSTs that carry an Idempotency-Key) are retried on 429 and 503 with jittered backoff.
package client

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Version is sent in the User-Agent header.
var Version = "dev"

// Client talks to one Ship API server. It is safe for concurrent use.
type Client struct {
	base       *url.URL // scheme://host[/prefix], without /api/v1
	token      string
	org        string
	http       *http.Client
	userAgent  string
	maxRetries int
	minBackoff time.Duration
	maxBackoff time.Duration
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient sets the underlying HTTP client (default: a client without timeout, so
// streams can stay open; use contexts for deadlines).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithOrg sends X-Ship-Org on every request (the CLI's --org).
func WithOrg(org string) Option { return func(c *Client) { c.org = org } }

// WithUserAgent overrides the User-Agent header.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

// WithRetries sets how many times a retryable call is retried (default 4) and the backoff range.
func WithRetries(n int, min, max time.Duration) Option {
	return func(c *Client) { c.maxRetries, c.minBackoff, c.maxBackoff = n, min, max }
}

// New returns a client for baseURL (for example "https://api.ship.example" or
// "http://localhost:8080"; a trailing /api/v1 is accepted) authenticating with token.
func New(baseURL, token string, opts ...Option) *Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	baseURL = strings.TrimSuffix(baseURL, api.BasePath)
	if baseURL == "" {
		baseURL = "http://localhost:8080"
	}
	if !strings.Contains(baseURL, "://") {
		baseURL = "https://" + baseURL
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		u = &url.URL{Scheme: "http", Host: "localhost:8080"}
	}
	c := &Client{
		base:       u,
		token:      token,
		http:       &http.Client{},
		userAgent:  "ship-go/" + Version,
		maxRetries: 4,
		minBackoff: 250 * time.Millisecond,
		maxBackoff: 8 * time.Second,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// BaseURL returns the server root URL (without /api/v1).
func (c *Client) BaseURL() string { return c.base.String() }

// Token returns the bearer token the client uses.
func (c *Client) Token() string { return c.token }

// Org returns the organization sent with each request, if any.
func (c *Client) Org() string { return c.org }

// WithToken returns a copy of the client that uses another token.
func (c *Client) WithToken(token string) *Client {
	cp := *c
	cp.token = token
	return &cp
}

// request describes one API call.
type request struct {
	method      string
	path        string // below /api/v1 unless raw is set
	raw         bool   // path is from the server root (e.g. /llms.txt)
	query       url.Values
	body        any       // JSON encoded unless bodyReader is set
	bodyReader  io.Reader // raw body (not retried)
	contentType string
	header      http.Header
	idempotent  bool // force retry eligibility (POST with Idempotency-Key)
	noRetry     bool
	accept      string
}

func (c *Client) url(r *request) string {
	u := *c.base
	p := r.path
	if !r.raw {
		p = api.BasePath + p
	}
	u.Path = strings.TrimRight(u.Path, "/") + p
	if len(r.query) > 0 {
		u.RawQuery = r.query.Encode()
	}
	return u.String()
}

// send performs the request with retries and returns the response when it is 2xx.
// The caller must close the body.
func (c *Client) send(ctx context.Context, r *request) (*http.Response, error) {
	var payload []byte
	if r.body != nil && r.bodyReader == nil {
		b, err := json.Marshal(r.body)
		if err != nil {
			return nil, fmt.Errorf("ship: encode request: %w", err)
		}
		payload = b
	}
	retryable := !r.noRetry && r.bodyReader == nil && (r.idempotent || isIdempotentMethod(r.method))
	for attempt := 0; ; attempt++ {
		var body io.Reader
		switch {
		case r.bodyReader != nil:
			body = r.bodyReader
		case payload != nil:
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, r.method, c.url(r), body)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req.Header)
		for k, vs := range r.header {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if r.contentType != "" {
			req.Header.Set("Content-Type", r.contentType)
		}
		if r.accept != "" {
			req.Header.Set("Accept", r.accept)
		} else {
			req.Header.Set("Accept", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Network errors are retried only for safe methods.
			if retryable && isSafeMethod(r.method) && attempt < c.maxRetries {
				if werr := c.sleep(ctx, attempt, 0); werr != nil {
					return nil, werr
				}
				continue
			}
			return nil, err
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		apiErr := decodeError(resp)
		resp.Body.Close()
		if retryable && attempt < c.maxRetries && (apiErr.Status == http.StatusTooManyRequests || apiErr.Status == http.StatusServiceUnavailable) {
			if werr := c.sleep(ctx, attempt, apiErr.RetryAfter); werr != nil {
				return nil, werr
			}
			continue
		}
		return nil, apiErr
	}
}

func (c *Client) setHeaders(h http.Header) {
	if c.token != "" {
		h.Set("Authorization", "Bearer "+c.token)
	}
	if c.org != "" {
		h.Set(api.HeaderOrg, c.org)
	}
	h.Set("User-Agent", c.userAgent)
}

// sleep waits for the backoff of attempt (full jitter), or at least retryAfter.
func (c *Client) sleep(ctx context.Context, attempt int, retryAfter time.Duration) error {
	d := c.minBackoff << attempt
	if d > c.maxBackoff || d <= 0 {
		d = c.maxBackoff
	}
	d = d/2 + rand.N(d/2+1)
	if retryAfter > d {
		d = retryAfter + rand.N(c.minBackoff+1)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func isSafeMethod(m string) bool { return m == http.MethodGet || m == http.MethodHead }

func isIdempotentMethod(m string) bool {
	return isSafeMethod(m) || m == http.MethodPut || m == http.MethodDelete
}

// do sends r and decodes the JSON answer into out (when non-nil).
func (c *Client) do(ctx context.Context, r *request, out any) error {
	resp, err := c.send(ctx, r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil && err != io.EOF {
		return fmt.Errorf("ship: decode %s %s: %w", r.method, r.path, err)
	}
	return nil
}

// Helpers for the common shapes.

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.do(ctx, &request{method: http.MethodGet, path: path, query: q}, out)
}

func (c *Client) post(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, &request{method: http.MethodPost, path: path, body: body}, out)
}

func (c *Client) put(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, &request{method: http.MethodPut, path: path, body: body}, out)
}

func (c *Client) patch(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, &request{method: http.MethodPatch, path: path, body: body}, out)
}

func (c *Client) del(ctx context.Context, path string, q url.Values, out any) error {
	return c.do(ctx, &request{method: http.MethodDelete, path: path, query: q}, out)
}

// esc escapes one path segment.
func esc(s string) string { return url.PathEscape(s) }

// sbPath builds /sandboxes/{id}/<rest...>.
func sbPath(id string, rest ...string) string {
	p := "/sandboxes/" + esc(id)
	for _, r := range rest {
		p += "/" + r
	}
	return p
}

// NewIdempotencyKey returns a random key for the Idempotency-Key header.
func NewIdempotencyKey() string {
	var b [16]byte
	_, _ = crand.Read(b[:])
	return "idk_" + hex.EncodeToString(b[:])
}

// idemHeader returns a header with the given or a fresh Idempotency-Key.
func idemHeader(key string) http.Header {
	if key == "" {
		key = NewIdempotencyKey()
	}
	return http.Header{api.HeaderIdempotencyKey: []string{key}}
}

// query builds url.Values skipping empty values.
func query(kv ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Set(kv[i], kv[i+1])
		}
	}
	return q
}

func itoa(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint(n)
}

func i64(n int64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint(n)
}

func boolq(b bool) string {
	if b {
		return "1"
	}
	return ""
}

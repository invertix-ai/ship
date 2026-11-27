package aiproxy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
)

// TokenPrefix starts every sandbox proxy token.
const TokenPrefix = "shipai_"

// NewToken returns a fresh random proxy token. Issue a new one on every sandbox start so a
// copied token dies with the run it was issued for.
func NewToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// HashToken is the form to store at rest (sha256 hex).
func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// Grant is what a proxy token resolves to.
type Grant struct {
	SandboxID string
	ProfileID string
	OwnerID   string
	Blocked   bool // PUT /sandboxes/{id}/ai-access {blocked:true}
}

// ErrUnknownToken is returned by a Resolver for a token it does not know (or a stale one).
var ErrUnknownToken = errors.New("aiproxy: unknown token")

// Resolver maps a proxy token to its sandbox and credential profile.
type Resolver interface {
	ResolveToken(ctx context.Context, token string) (Grant, error)
}

// MemResolver is an in-memory Resolver keyed by token hash.
type MemResolver struct {
	mu     sync.Mutex
	grants map[string]Grant
}

func NewMemResolver() *MemResolver { return &MemResolver{grants: map[string]Grant{}} }

func (m *MemResolver) Add(token string, g Grant) {
	m.mu.Lock()
	m.grants[HashToken(token)] = g
	m.mu.Unlock()
}

func (m *MemResolver) SetBlocked(sandboxID string, blocked bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, g := range m.grants {
		if g.SandboxID == sandboxID {
			g.Blocked = blocked
			m.grants[k] = g
		}
	}
}

// Revoke drops every token of a sandbox (call it on stop).
func (m *MemResolver) Revoke(sandboxID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, g := range m.grants {
		if g.SandboxID == sandboxID {
			delete(m.grants, k)
		}
	}
}

func (m *MemResolver) ResolveToken(_ context.Context, token string) (Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[HashToken(token)]
	if !ok {
		return Grant{}, ErrUnknownToken
	}
	return g, nil
}

// authToken finds the proxy token in x-api-key or Authorization: Bearer. bearer reports
// which header carried it (Claude Code sends a sign-in token as Bearer, an API key as x-api-key).
func authToken(r *http.Request) (tok string, bearer bool) {
	if v := strings.TrimSpace(r.Header.Get("x-api-key")); strings.HasPrefix(v, TokenPrefix) {
		return v, false
	}
	if v := r.Header.Get("Authorization"); len(v) > 7 && strings.EqualFold(v[:7], "bearer ") {
		if t := strings.TrimSpace(v[7:]); strings.HasPrefix(t, TokenPrefix) {
			return t, true
		}
	}
	return "", false
}

// anyToken finds a proxy token in any header or query value (custom APIs put their secret
// wherever the API wants it).
func anyToken(r *http.Request) string {
	if t, _ := authToken(r); t != "" {
		return t
	}
	find := func(v string) string {
		i := strings.Index(v, TokenPrefix)
		if i < 0 {
			return ""
		}
		end := i + len(TokenPrefix)
		for end < len(v) && isTokenChar(v[end]) {
			end++
		}
		return v[i:end]
	}
	for _, vs := range r.Header {
		for _, v := range vs {
			if t := find(v); t != "" {
				return t
			}
		}
	}
	for _, vs := range r.URL.Query() {
		for _, v := range vs {
			if t := find(v); t != "" {
				return t
			}
		}
	}
	return ""
}

func isTokenChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

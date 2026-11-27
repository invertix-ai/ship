// Package oauth implements "Sign in with Ship": an OAuth 2.1 authorization server
// (authorization code + PKCE S256, refresh token rotation, revocation, RFC 7591 dynamic
// client registration, RFC 8414 and RFC 9728 metadata) that issues scoped Ship API keys,
// so third-party apps and MCP clients can act for a user.
package oauth

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// ErrNotFound is returned by Store implementations for a missing record.
var ErrNotFound = errors.New("oauth: not found")

// Client is a registered OAuth app.
type Client struct {
	ClientID     string    `json:"clientId"` // shipapp_...
	Name         string    `json:"name"`
	RedirectURIs []string  `json:"redirectUris"`
	SecretHash   string    `json:"secretHash,omitempty"` // sha256 hex; empty for public clients
	Public       bool      `json:"public"`
	Dynamic      bool      `json:"dynamic"` // self-registered (RFC 7591)
	OwnerID      string    `json:"ownerId"` // "" for dynamic clients
	CreatedAt    time.Time `json:"createdAt"`
}

// Code is an authorization code (stored by hash, single use, 5 minutes).
type Code struct {
	Hash        string    `json:"hash"`
	ClientID    string    `json:"clientId"`
	UserID      string    `json:"userId"`
	RedirectURI string    `json:"redirectUri"`
	Scopes      []string  `json:"scopes"`
	Challenge   string    `json:"challenge"`
	Resource    string    `json:"resource,omitempty"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Used        bool      `json:"used"`
	GrantID     string    `json:"grantId,omitempty"` // set at exchange (reuse revokes it)
}

// Grant is one app's connection to one user: the current access key and refresh token.
type Grant struct {
	ID              string     `json:"id"`
	ClientID        string     `json:"clientId"`
	UserID          string     `json:"userId"`
	Scopes          []string   `json:"scopes"`
	Resource        string     `json:"resource,omitempty"`
	KeyID           string     `json:"keyId"`      // the minted API key of the current access token
	AccessHash      string     `json:"accessHash"` // sha256 of the access token
	RefreshHash     string     `json:"refreshHash"`
	PrevRefreshHash string     `json:"prevRefreshHash,omitempty"`
	RotatedAt       time.Time  `json:"rotatedAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	LastUsedAt      *time.Time `json:"lastUsedAt,omitempty"`
}

// Store persists clients, codes and grants. Store records as JSON blobs; index grants by
// refreshHash, prevRefreshHash, accessHash, userId and clientId.
type Store interface {
	PutClient(ctx context.Context, c *Client) error
	GetClient(ctx context.Context, clientID string) (*Client, error)
	ListClients(ctx context.Context, ownerID string) ([]*Client, error)
	DeleteClient(ctx context.Context, clientID string) error

	PutCode(ctx context.Context, c *Code) error
	GetCode(ctx context.Context, hash string) (*Code, error)

	PutGrant(ctx context.Context, g *Grant) error
	GetGrant(ctx context.Context, id string) (*Grant, error)
	// FindGrant looks a grant up by a token hash: refreshHash, prevRefreshHash or accessHash.
	FindGrant(ctx context.Context, tokenHash string) (*Grant, error)
	ListGrants(ctx context.Context, userID, clientID string) ([]*Grant, error) // "" matches all
	DeleteGrant(ctx context.Context, id string) error
}

// MemStore is an in-memory Store.
type MemStore struct {
	mu      sync.Mutex
	clients map[string]Client
	codes   map[string]Code
	grants  map[string]Grant
}

func NewMemStore() *MemStore {
	return &MemStore{clients: map[string]Client{}, codes: map[string]Code{}, grants: map[string]Grant{}}
}

func (m *MemStore) PutClient(_ context.Context, c *Client) error {
	m.mu.Lock()
	cp := *c
	cp.RedirectURIs = append([]string(nil), c.RedirectURIs...)
	m.clients[c.ClientID] = cp
	m.mu.Unlock()
	return nil
}

func (m *MemStore) GetClient(_ context.Context, id string) (*Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &c, nil
}

func (m *MemStore) ListClients(_ context.Context, ownerID string) ([]*Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Client
	for _, c := range m.clients {
		if c.OwnerID == ownerID {
			cp := c
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) DeleteClient(_ context.Context, id string) error {
	m.mu.Lock()
	delete(m.clients, id)
	m.mu.Unlock()
	return nil
}

func (m *MemStore) PutCode(_ context.Context, c *Code) error {
	m.mu.Lock()
	m.codes[c.Hash] = *c
	m.mu.Unlock()
	return nil
}

func (m *MemStore) GetCode(_ context.Context, hash string) (*Code, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.codes[hash]
	if !ok {
		return nil, ErrNotFound
	}
	return &c, nil
}

func (m *MemStore) PutGrant(_ context.Context, g *Grant) error {
	m.mu.Lock()
	cp := *g
	cp.Scopes = append([]string(nil), g.Scopes...)
	m.grants[g.ID] = cp
	m.mu.Unlock()
	return nil
}

func (m *MemStore) GetGrant(_ context.Context, id string) (*Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &g, nil
}

func (m *MemStore) FindGrant(_ context.Context, h string) (*Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range m.grants {
		if h != "" && (g.RefreshHash == h || g.PrevRefreshHash == h || g.AccessHash == h) {
			cp := g
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) ListGrants(_ context.Context, userID, clientID string) ([]*Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Grant
	for _, g := range m.grants {
		if (userID == "" || g.UserID == userID) && (clientID == "" || g.ClientID == clientID) {
			cp := g
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) DeleteGrant(_ context.Context, id string) error {
	m.mu.Lock()
	delete(m.grants, id)
	m.mu.Unlock()
	return nil
}

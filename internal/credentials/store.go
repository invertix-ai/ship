package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"
)

// ErrNotFound is returned by Store implementations for a missing record.
var ErrNotFound = errors.New("credentials: not found")

// Profile is the stored form of a credential profile. Secrets are sealed.
type Profile struct {
	ID         string                 `json:"id"`
	Name       string                 `json:"name"`
	OwnerID    string                 `json:"ownerId"` // user or org id
	IsDefault  bool                   `json:"isDefault"`
	Creds      map[string]*Credential `json:"creds"` // kind -> accounts
	CustomAPIs map[string]*CustomAPI  `json:"customApis"`
	CreatedAt  time.Time              `json:"createdAt"`
	UpdatedAt  time.Time              `json:"updatedAt"`
}

// Credential holds the accounts of one kind; Active is the id of the account in use.
type Credential struct {
	Active   string    `json:"active"`
	Accounts []Account `json:"accounts"`
}

// Account is one key or sign-in.
type Account struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"`
	Sealed  []byte    `json:"sealed"`
	AddedAt time.Time `json:"addedAt"`
}

// CustomAPI is a named secret for any HTTPS API.
type CustomAPI struct {
	Name    string `json:"name"`
	BaseURL string `json:"baseUrl"`
	Sealed  []byte `json:"sealed"`
}

// ProxySetting is the AI proxy switch of one owner account (user or org).
type ProxySetting struct {
	OwnerID   string     `json:"ownerId"`
	Enabled   bool       `json:"enabled"`
	EnabledAt *time.Time `json:"enabledAt"`
}

// Store persists profiles and proxy switches. A SQL implementation can store each Profile
// as one JSON blob (see MarshalProfile) keyed by id, with an index on (owner, name).
type Store interface {
	GetProfile(ctx context.Context, id string) (*Profile, error)
	ListProfiles(ctx context.Context, ownerID string) ([]*Profile, error)
	PutProfile(ctx context.Context, p *Profile) error
	DeleteProfile(ctx context.Context, id string) error
	GetProxy(ctx context.Context, ownerID string) (*ProxySetting, error) // ErrNotFound when never set
	PutProxy(ctx context.Context, s *ProxySetting) error
}

// MarshalProfile and UnmarshalProfile are helpers for blob storage.
func MarshalProfile(p *Profile) ([]byte, error) { return json.Marshal(p) }

func UnmarshalProfile(b []byte) (*Profile, error) {
	var p Profile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// MemStore is an in-memory Store for tests and development.
type MemStore struct {
	mu       sync.Mutex
	profiles map[string][]byte
	proxy    map[string]ProxySetting
}

func NewMemStore() *MemStore {
	return &MemStore{profiles: map[string][]byte{}, proxy: map[string]ProxySetting{}}
}

func (m *MemStore) GetProfile(_ context.Context, id string) (*Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.profiles[id]
	if !ok {
		return nil, ErrNotFound
	}
	return UnmarshalProfile(b)
}

func (m *MemStore) ListProfiles(_ context.Context, ownerID string) ([]*Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Profile
	for _, b := range m.profiles {
		p, err := UnmarshalProfile(b)
		if err != nil {
			return nil, err
		}
		if ownerID == "" || p.OwnerID == ownerID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) PutProfile(_ context.Context, p *Profile) error {
	b, err := MarshalProfile(p)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.profiles[p.ID] = b
	m.mu.Unlock()
	return nil
}

func (m *MemStore) DeleteProfile(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.profiles[id]; !ok {
		return ErrNotFound
	}
	delete(m.profiles, id)
	return nil
}

func (m *MemStore) GetProxy(_ context.Context, ownerID string) (*ProxySetting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.proxy[ownerID]
	if !ok {
		return nil, ErrNotFound
	}
	return &s, nil
}

func (m *MemStore) PutProxy(_ context.Context, s *ProxySetting) error {
	m.mu.Lock()
	m.proxy[s.OwnerID] = *s
	m.mu.Unlock()
	return nil
}

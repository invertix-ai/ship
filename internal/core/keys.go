package core

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

func (c *Core) createKey(ctx context.Context, u *store.User, orgID, name string, actions, sandboxes, envs []string, expires *time.Time, bound *string) (*store.APIKey, string, error) {
	secret := KeyPrefix + RandomString(40)
	if sandboxes == nil {
		sandboxes = []string{"*"}
	}
	if envs == nil {
		envs = []string{"*"}
	}
	k := &store.APIKey{
		ID: NewID("key"), Hash: HashSecret(secret), Name: name, UserID: u.ID, OrgID: orgID, SandboxID: bound,
		Prefix: secret[:len(KeyPrefix)+4], LastFour: secret[len(secret)-4:],
		Scope:     api.APIKeyScope{ExpiresAt: expires, Actions: actions, Sandboxes: sandboxes, Environments: envs},
		CreatedAt: c.now(),
	}
	if err := c.st.PutAPIKey(ctx, k); err != nil {
		return nil, "", err
	}
	return k, secret, nil
}

func (c *Core) APIKeyView(k *store.APIKey) api.APIKey {
	out := api.APIKey{ID: k.ID, Name: k.Name, KeyPrefix: k.Prefix, KeyLastFour: k.LastFour, SandboxID: k.SandboxID,
		CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt, Requests: k.Requests, ExpiresAt: k.Scope.ExpiresAt, Scope: k.Scope}
	org := k.OrgID
	out.OrgID = &org
	if k.Scope.ExpiresAt != nil && c.now().After(*k.Scope.ExpiresAt) {
		out.Expired = true
	}
	if out.Scope.Actions == nil {
		out.Scope.Actions = []string{}
	}
	return out
}

// CreateAPIKey: POST /api-keys/scoped.
func (c *Core) CreateAPIKey(ctx context.Context, p *Principal, req api.CreateAPIKeyRequest) (*store.APIKey, string, error) {
	if err := p.Require(ActKeysManage); err != nil {
		return nil, "", err
	}
	if p.BoundSandbox() != "" {
		return nil, "", Forbidden("sandbox_bound", "sandbox-bound keys cannot create keys")
	}
	if strings.TrimSpace(req.Name) == "" {
		return nil, "", BadRequest("name is required")
	}
	actions := req.Actions
	if req.Preset != "" {
		pa, ok := Presets[req.Preset]
		if !ok {
			return nil, "", BadRequest("unknown preset %q (full, ci, readonly, agent)", req.Preset)
		}
		actions = append(slices.Clone(pa), actions...)
	}
	if len(actions) == 0 {
		actions = Presets["full"]
	}
	for _, a := range actions {
		if a != ActAll && !slices.Contains(AllActions, a) {
			return nil, "", BadRequest("unknown action %q", a)
		}
		// A key cannot grant more than the key that creates it.
		if !p.Can(a) {
			return nil, "", Forbidden("insufficient_scope", "cannot grant %s", a)
		}
	}
	var expires *time.Time
	switch strings.TrimSpace(req.TTL) {
	case "":
		t := c.now().Add(90 * 24 * time.Hour)
		expires = &t
	case "never":
		if !p.User.Admin {
			return nil, "", Forbidden("forbidden", "only admins can create keys that never expire")
		}
	default:
		d, err := config.ParseDuration(req.TTL)
		if err != nil || d <= 0 {
			return nil, "", BadRequest("invalid ttl %q (use 30d, 12h, or never)", req.TTL)
		}
		t := c.now().Add(d)
		expires = &t
	}
	if p.Key != nil && p.Key.Scope.ExpiresAt != nil && (expires == nil || expires.After(*p.Key.Scope.ExpiresAt)) {
		expires = p.Key.Scope.ExpiresAt
	}
	return c.createKey(ctx, p.User, p.OrgID(), req.Name, dedupe(actions), nilIfEmpty(req.SandboxIDs), nilIfEmpty(req.EnvironmentIDs), expires, nil)
}

func (c *Core) ListAPIKeys(ctx context.Context, p *Principal) ([]store.APIKey, error) {
	if err := p.Require(ActKeysManage); err != nil {
		// Without keys.manage a key may see itself (its expiry and usage), not the
		// user's other keys.
		if p.Require(ActAccountRead) != nil || p.Key == nil {
			return nil, err
		}
		k, gerr := c.st.GetAPIKey(ctx, p.Key.ID)
		if gerr != nil || k.Revoked {
			return []store.APIKey{}, nil
		}
		return []store.APIKey{*k}, nil
	}
	return c.st.ListAPIKeys(ctx, p.UserID(), p.OrgID(), false)
}

func (c *Core) ownKey(ctx context.Context, p *Principal, id string) (*store.APIKey, error) {
	if err := p.Require(ActKeysManage); err != nil {
		return nil, err
	}
	k, err := c.st.GetAPIKey(ctx, id)
	if err != nil || k.Revoked || (k.UserID != p.UserID() && !p.IsAdmin()) {
		return nil, NotFound("API key")
	}
	return k, nil
}

func (c *Core) RevokeAPIKey(ctx context.Context, p *Principal, id string) (*store.APIKey, error) {
	k, err := c.ownKey(ctx, p, id)
	if err != nil {
		return nil, err
	}
	now := c.now()
	k.Revoked, k.RevokedAt = true, &now
	return k, c.st.PutAPIKey(ctx, k)
}

// RotateAPIKey replaces the secret, keeping id, name and scope.
func (c *Core) RotateAPIKey(ctx context.Context, p *Principal, id string) (*store.APIKey, string, error) {
	k, err := c.ownKey(ctx, p, id)
	if err != nil {
		return nil, "", err
	}
	secret := KeyPrefix + RandomString(40)
	k.Hash, k.Prefix, k.LastFour = HashSecret(secret), secret[:len(KeyPrefix)+4], secret[len(secret)-4:]
	return k, secret, c.st.PutAPIKey(ctx, k)
}

// APIKeyUsage returns the key and the sandboxes it created.
func (c *Core) APIKeyUsage(ctx context.Context, p *Principal, id string) (*api.APIKeyUsage, error) {
	k, err := c.ownKey(ctx, p, id)
	if err != nil {
		return nil, err
	}
	sbs, _, err := c.st.ListSandboxes(ctx, store.SandboxFilter{APIKeyID: k.ID, Limit: 500})
	if err != nil {
		return nil, err
	}
	out := &api.APIKeyUsage{Envelope: api.Envelope{OK: true, Type: "api_key.usage"}, APIKey: c.APIKeyView(k), CreatedResources: []api.CreatedResource{}}
	for _, sb := range sbs {
		out.CreatedResources = append(out.CreatedResources, api.CreatedResource{Kind: "sandbox", ID: sb.ID, Name: sb.Name, State: string(sb.State), CreatedAt: sb.CreatedAt})
	}
	return out, nil
}

// AdminCreateKey creates a full key for a user (shipd admin create-key).
func (c *Core) AdminCreateKey(ctx context.Context, login, name string, ttl time.Duration) (string, error) {
	u, err := c.st.GetUserByLogin(ctx, login)
	if err != nil {
		return "", NotFound("user " + login)
	}
	var exp *time.Time
	if ttl > 0 {
		t := c.now().Add(ttl)
		exp = &t
	}
	if name == "" {
		name = "admin-created"
	}
	_, secret, err := c.createKey(ctx, u, u.PersonalOrgID, name, Presets["full"], nil, nil, exp, nil)
	return secret, err
}

func dedupe(l []string) []string {
	var out []string
	for _, s := range l {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if slices.Contains(out, ActAll) {
		return []string{ActAll}
	}
	return out
}

func nilIfEmpty(l []string) []string {
	if len(l) == 0 {
		return nil
	}
	return l
}

package credentials

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// DefaultProfileName is the name of the profile every owner gets.
const DefaultProfileName = "default"

// Service implements credential profiles on top of a Store and a Sealer.
// Mutations are serialized in-process so read-modify-write of a profile is safe.
type Service struct {
	store  Store
	sealer Sealer
	Now    func() time.Time
	mu     sync.Mutex
}

func NewService(store Store, sealer Sealer) *Service {
	return &Service{store: store, sealer: sealer, Now: time.Now}
}

// Secret is one resolved (decrypted) credential value.
type Secret struct {
	Kind      string
	AccountID string
	Value     string
}

// CustomSecret is a resolved custom API.
type CustomSecret struct {
	Name    string
	BaseURL string
	Value   string
}

// Snapshot is the decrypted active state of a profile, used to build sandbox env and files.
type Snapshot struct {
	ProfileID  string
	OwnerID    string
	Keys       map[string]Secret // kind -> active account
	CustomAPIs []CustomSecret
}

// Has reports whether the snapshot holds a credential kind.
func (s *Snapshot) Has(kind string) bool {
	if s == nil {
		return false
	}
	_, ok := s.Keys[kind]
	return ok
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// ---------- profiles ----------

// EnsureDefault returns the owner's default profile, creating it when the owner has none.
func (s *Service) EnsureDefault(ctx context.Context, ownerID string) (*Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureDefault(ctx, ownerID)
}

func (s *Service) ensureDefault(ctx context.Context, ownerID string) (*Profile, error) {
	ps, err := s.store.ListProfiles(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.IsDefault {
			return p, nil
		}
	}
	if len(ps) > 0 { // repair: promote the oldest
		ps[0].IsDefault = true
		return ps[0], s.store.PutProfile(ctx, ps[0])
	}
	now := s.Now().UTC()
	p := &Profile{ID: newID("cp_"), Name: DefaultProfileName, OwnerID: ownerID, IsDefault: true,
		Creds: map[string]*Credential{}, CustomAPIs: map[string]*CustomAPI{}, CreatedAt: now, UpdatedAt: now}
	return p, s.store.PutProfile(ctx, p)
}

// resolve finds a profile of the owner by id or name; "" or "default" means the default profile.
func (s *Service) resolve(ctx context.Context, ownerID, ref string) (*Profile, error) {
	if ref == "" {
		return s.ensureDefault(ctx, ownerID)
	}
	if p, err := s.store.GetProfile(ctx, ref); err == nil && p.OwnerID == ownerID {
		return norm(p), nil
	}
	ps, err := s.store.ListProfiles(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.Name == ref {
			return norm(p), nil
		}
	}
	if ref == DefaultProfileName {
		return s.ensureDefault(ctx, ownerID)
	}
	return nil, errf(404, "not_found", "credential profile %q not found", ref)
}

func norm(p *Profile) *Profile {
	if p.Creds == nil {
		p.Creds = map[string]*Credential{}
	}
	if p.CustomAPIs == nil {
		p.CustomAPIs = map[string]*CustomAPI{}
	}
	return p
}

// View converts a stored profile into its public form (no secrets).
func View(p *Profile) api.CredentialProfile {
	out := api.CredentialProfile{ID: p.ID, Name: p.Name, IsDefault: p.IsDefault, OwnerID: p.OwnerID,
		Connected: []string{}, Accounts: map[string][]api.CredentialAccount{}, CustomAPIs: []string{},
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}
	for kind, c := range p.Creds {
		if len(c.Accounts) == 0 {
			continue
		}
		out.Connected = append(out.Connected, kind)
		out.Accounts[kind] = accountViews(c)
	}
	sort.Strings(out.Connected)
	for name := range p.CustomAPIs {
		out.CustomAPIs = append(out.CustomAPIs, name)
	}
	sort.Strings(out.CustomAPIs)
	return out
}

func accountViews(c *Credential) []api.CredentialAccount {
	out := make([]api.CredentialAccount, 0, len(c.Accounts))
	for _, a := range c.Accounts {
		out = append(out, api.CredentialAccount{ID: a.ID, Label: a.Label, Active: a.ID == c.Active, AddedAt: a.AddedAt})
	}
	return out
}

// List returns every profile of an owner (creating the default one if needed).
func (s *Service) List(ctx context.Context, ownerID string) ([]api.CredentialProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.ensureDefault(ctx, ownerID); err != nil {
		return nil, err
	}
	ps, err := s.store.ListProfiles(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	out := make([]api.CredentialProfile, 0, len(ps))
	for _, p := range ps {
		out = append(out, View(norm(p)))
	}
	return out, nil
}

// Get returns one profile by id or name.
func (s *Service) Get(ctx context.Context, ownerID, ref string) (api.CredentialProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.resolve(ctx, ownerID, ref)
	if err != nil {
		return api.CredentialProfile{}, err
	}
	return View(p), nil
}

// ResolveID maps an id or name (or "" for the default) to a profile id.
func (s *Service) ResolveID(ctx context.Context, ownerID, ref string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.resolve(ctx, ownerID, ref)
	if err != nil {
		return "", err
	}
	return p.ID, nil
}

// Create makes a new profile, optionally copying API keys and custom APIs of another
// profile of the same owner. Sign-ins are never copied (a renewal would sign the other out).
func (s *Service) Create(ctx context.Context, ownerID string, req api.CreateProfileRequest) (api.CredentialProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 64 {
		return api.CredentialProfile{}, errf(400, "invalid_name", "a profile name is 1 to 64 characters")
	}
	if _, err := s.ensureDefault(ctx, ownerID); err != nil {
		return api.CredentialProfile{}, err
	}
	ps, err := s.store.ListProfiles(ctx, ownerID)
	if err != nil {
		return api.CredentialProfile{}, err
	}
	for _, p := range ps {
		if p.Name == name {
			return api.CredentialProfile{}, errf(409, "name_taken", "a profile named %q exists", name)
		}
	}
	now := s.Now().UTC()
	p := &Profile{ID: newID("cp_"), Name: name, OwnerID: ownerID, Creds: map[string]*Credential{},
		CustomAPIs: map[string]*CustomAPI{}, CreatedAt: now, UpdatedAt: now}
	if req.CopyFrom != "" {
		src, err := s.resolve(ctx, ownerID, req.CopyFrom)
		if err != nil {
			return api.CredentialProfile{}, err
		}
		for kind, c := range src.Creds {
			if isSignIn(kind) {
				continue
			}
			cp := *c
			cp.Accounts = append([]Account(nil), c.Accounts...)
			p.Creds[kind] = &cp
		}
		for n, c := range src.CustomAPIs {
			cp := *c
			p.CustomAPIs[n] = &cp
		}
	}
	if err := s.store.PutProfile(ctx, p); err != nil {
		return api.CredentialProfile{}, err
	}
	return View(p), nil
}

func isSignIn(kind string) bool {
	return kind == ClaudeSubscription || kind == ChatGPTSubscription || kind == KimiSubscription
}

// Update renames a profile or makes it the default.
func (s *Service) Update(ctx context.Context, ownerID, ref string, req api.UpdateProfileRequest) (api.CredentialProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.resolve(ctx, ownerID, ref)
	if err != nil {
		return api.CredentialProfile{}, err
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || len(name) > 64 {
			return api.CredentialProfile{}, errf(400, "invalid_name", "a profile name is 1 to 64 characters")
		}
		ps, err := s.store.ListProfiles(ctx, ownerID)
		if err != nil {
			return api.CredentialProfile{}, err
		}
		for _, o := range ps {
			if o.Name == name && o.ID != p.ID {
				return api.CredentialProfile{}, errf(409, "name_taken", "a profile named %q exists", name)
			}
		}
		p.Name = name
	}
	if req.IsDefault != nil && *req.IsDefault && !p.IsDefault {
		ps, err := s.store.ListProfiles(ctx, ownerID)
		if err != nil {
			return api.CredentialProfile{}, err
		}
		for _, o := range ps {
			if o.IsDefault && o.ID != p.ID {
				o.IsDefault = false
				if err := s.store.PutProfile(ctx, o); err != nil {
					return api.CredentialProfile{}, err
				}
			}
		}
		p.IsDefault = true
	}
	p.UpdatedAt = s.Now().UTC()
	return View(p), s.store.PutProfile(ctx, p)
}

// Delete removes a profile. inUse (optional) reports whether an environment names it.
func (s *Service) Delete(ctx context.Context, ownerID, ref string, inUse func(profileID string) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.resolve(ctx, ownerID, ref)
	if err != nil {
		return err
	}
	if p.IsDefault {
		return errf(409, "is_default", "the default profile cannot be deleted")
	}
	if inUse != nil && inUse(p.ID) {
		return errf(409, "in_use", "an environment uses profile %q", p.Name)
	}
	return s.store.DeleteProfile(ctx, p.ID)
}

// ---------- keys and accounts ----------

// ValidateAPIKey checks the shape of a pasted key: one token of up to 8192 printable characters.
func ValidateAPIKey(v string) error {
	if v == "" || len(v) > 8192 {
		return errf(400, "invalid_key", "a key is 1 to 8192 characters")
	}
	for _, r := range v {
		if r <= ' ' || r > '~' {
			return errf(400, "invalid_key", "a key is one token of printable characters, without spaces or line breaks")
		}
	}
	return nil
}

func validateValue(kind, v string) error {
	info, ok := Kind(kind)
	if !ok {
		return errf(400, "unknown_credential", "unknown credential %q", kind)
	}
	if info.APIKey || kind == ClaudeSubscription {
		return ValidateAPIKey(v)
	}
	if strings.TrimSpace(v) == "" || len(v) > 64<<10 {
		return errf(400, "invalid_value", "the value is empty or too large")
	}
	return nil
}

func (s *Service) newAccount(kind, value string) (Account, error) {
	sealed, err := s.sealer.Seal([]byte(value))
	if err != nil {
		return Account{}, err
	}
	return Account{ID: newID("acct_"), Label: accountLabel(kind, value), Sealed: sealed, AddedAt: s.Now().UTC()}, nil
}

func (s *Service) mutate(ctx context.Context, ownerID, ref string, fn func(p *Profile) error) (*Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.resolve(ctx, ownerID, ref)
	if err != nil {
		return nil, err
	}
	if err := fn(p); err != nil {
		return nil, err
	}
	p.UpdatedAt = s.Now().UTC()
	return p, s.store.PutProfile(ctx, p)
}

// SetKey sets an API key. It replaces the active account's key, or with keepCurrent adds
// the key as another account and keeps the current one in use. Sign-ins return 400 not_an_api_key.
func (s *Service) SetKey(ctx context.Context, ownerID, ref, kind string, req api.ValueRequest) (api.CredentialProfile, error) {
	info, ok := Kind(kind)
	if !ok {
		return api.CredentialProfile{}, errf(400, "unknown_credential", "unknown credential %q", kind)
	}
	if !info.APIKey {
		return api.CredentialProfile{}, errf(400, "not_an_api_key", "%s is a sign-in, not an API key: add it as an account", kind)
	}
	if err := ValidateAPIKey(req.Value); err != nil {
		return api.CredentialProfile{}, err
	}
	p, err := s.mutate(ctx, ownerID, ref, func(p *Profile) error {
		acct, err := s.newAccount(kind, req.Value)
		if err != nil {
			return err
		}
		c := p.Creds[kind]
		if c == nil || len(c.Accounts) == 0 {
			p.Creds[kind] = &Credential{Active: acct.ID, Accounts: []Account{acct}}
			return nil
		}
		if req.KeepCurrent {
			c.Accounts = append(c.Accounts, acct)
			return nil
		}
		for i := range c.Accounts {
			if c.Accounts[i].ID == c.Active {
				acct.ID = c.Active
				c.Accounts[i] = acct
				return nil
			}
		}
		c.Accounts = append(c.Accounts, acct)
		c.Active = acct.ID
		return nil
	})
	if err != nil {
		return api.CredentialProfile{}, err
	}
	return View(p), nil
}

// DeleteKey removes a credential (every account of it) from a profile.
func (s *Service) DeleteKey(ctx context.Context, ownerID, ref, kind string) (api.CredentialProfile, error) {
	p, err := s.mutate(ctx, ownerID, ref, func(p *Profile) error {
		if _, ok := p.Creds[kind]; !ok {
			return errf(404, "not_found", "profile has no %s", kind)
		}
		delete(p.Creds, kind)
		return nil
	})
	if err != nil {
		return api.CredentialProfile{}, err
	}
	return View(p), nil
}

// Accounts lists the accounts of one credential.
func (s *Service) Accounts(ctx context.Context, ownerID, ref, kind string) (profileID string, accts []api.CredentialAccount, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.resolve(ctx, ownerID, ref)
	if err != nil {
		return "", nil, err
	}
	if _, ok := Kind(kind); !ok {
		return "", nil, errf(400, "unknown_credential", "unknown credential %q", kind)
	}
	c := p.Creds[kind]
	if c == nil {
		return p.ID, []api.CredentialAccount{}, nil
	}
	return p.ID, accountViews(c), nil
}

// AddAccount adds a key or sign-in as a new account. It becomes the one in use unless
// keepCurrent is set (or it is the first one).
func (s *Service) AddAccount(ctx context.Context, ownerID, ref, kind string, req api.ValueRequest) (string, []api.CredentialAccount, error) {
	if err := validateValue(kind, req.Value); err != nil {
		return "", nil, err
	}
	p, err := s.mutate(ctx, ownerID, ref, func(p *Profile) error {
		acct, err := s.newAccount(kind, req.Value)
		if err != nil {
			return err
		}
		c := p.Creds[kind]
		if c == nil {
			c = &Credential{}
			p.Creds[kind] = c
		}
		c.Accounts = append(c.Accounts, acct)
		if !req.KeepCurrent || c.Active == "" {
			c.Active = acct.ID
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return p.ID, accountViews(p.Creds[kind]), nil
}

// findAccount matches an account by id, by 1-based position, or by the end of its label.
func findAccount(c *Credential, ref string) int {
	for i, a := range c.Accounts {
		if a.ID == ref {
			return i
		}
	}
	if n, err := strconv.Atoi(ref); err == nil && n >= 1 && n <= len(c.Accounts) {
		return n - 1
	}
	suffix := strings.TrimLeft(ref, ".…")
	if suffix != "" {
		for i, a := range c.Accounts {
			if strings.HasSuffix(a.Label, suffix) {
				return i
			}
		}
	}
	return -1
}

// SwitchAccount makes another account of a credential the one in use.
func (s *Service) SwitchAccount(ctx context.Context, ownerID, ref, kind, account string) (string, []api.CredentialAccount, error) {
	p, err := s.mutate(ctx, ownerID, ref, func(p *Profile) error {
		c := p.Creds[kind]
		if c == nil {
			return errf(404, "not_found", "profile has no %s", kind)
		}
		i := findAccount(c, account)
		if i < 0 {
			return errf(404, "account_not_found", "no account %q for %s", account, kind)
		}
		c.Active = c.Accounts[i].ID
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return p.ID, accountViews(p.Creds[kind]), nil
}

// ForgetAccount removes an account. Forgetting the one in use switches to the next first.
func (s *Service) ForgetAccount(ctx context.Context, ownerID, ref, kind, account string) (string, []api.CredentialAccount, error) {
	p, err := s.mutate(ctx, ownerID, ref, func(p *Profile) error {
		c := p.Creds[kind]
		if c == nil {
			return errf(404, "not_found", "profile has no %s", kind)
		}
		i := findAccount(c, account)
		if i < 0 {
			return errf(404, "account_not_found", "no account %q for %s", account, kind)
		}
		removed := c.Accounts[i].ID
		c.Accounts = append(c.Accounts[:i], c.Accounts[i+1:]...)
		if len(c.Accounts) == 0 {
			delete(p.Creds, kind)
			return nil
		}
		if c.Active == removed {
			c.Active = c.Accounts[i%len(c.Accounts)].ID
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	c := p.Creds[kind]
	if c == nil {
		return p.ID, []api.CredentialAccount{}, nil
	}
	return p.ID, accountViews(c), nil
}

// ---------- custom APIs ----------

var reservedPrefixes = []string{"ANTHROPIC_", "OPENAI_", "AWS_", "OPENROUTER_", "DEEPSEEK_", "MOONSHOT_",
	"MISTRAL_", "XAI_", "OPENCODE_", "CLAUDE_", "CODEX_", "KIMI_", "GEMINI_", "SHIP_", "LLMGATEWAY_"}

// ValidateCustomAPIName checks an env-var style name that is not reserved.
func ValidateCustomAPIName(name string) error {
	if name == "" || len(name) > 64 {
		return errf(400, "invalid_name", "a custom API name is 1 to 64 characters")
	}
	for _, r := range name {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return errf(400, "invalid_name", "a custom API name uses A-Z, 0-9 and _")
		}
	}
	if name[0] >= '0' && name[0] <= '9' {
		return errf(400, "invalid_name", "a custom API name cannot start with a digit")
	}
	if strings.HasSuffix(name, "_BASE_URL") {
		return errf(400, "reserved_name", "names that end in _BASE_URL are reserved")
	}
	for _, p := range reservedPrefixes {
		if strings.HasPrefix(name, p) {
			return errf(400, "reserved_name", "names that start with %s are reserved", p)
		}
	}
	return nil
}

// SetCustomAPI creates or replaces a custom API.
func (s *Service) SetCustomAPI(ctx context.Context, ownerID, ref, name string, req api.ValueRequest) (api.CredentialProfile, error) {
	if err := ValidateCustomAPIName(name); err != nil {
		return api.CredentialProfile{}, err
	}
	if err := ValidateAPIKey(req.Value); err != nil {
		return api.CredentialProfile{}, err
	}
	base, err := ValidateBaseURL(req.BaseURL)
	if err != nil {
		return api.CredentialProfile{}, err
	}
	p, err := s.mutate(ctx, ownerID, ref, func(p *Profile) error {
		sealed, err := s.sealer.Seal([]byte(req.Value))
		if err != nil {
			return err
		}
		p.CustomAPIs[name] = &CustomAPI{Name: name, BaseURL: base, Sealed: sealed}
		return nil
	})
	if err != nil {
		return api.CredentialProfile{}, err
	}
	return View(p), nil
}

// DeleteCustomAPI removes a custom API.
func (s *Service) DeleteCustomAPI(ctx context.Context, ownerID, ref, name string) (api.CredentialProfile, error) {
	p, err := s.mutate(ctx, ownerID, ref, func(p *Profile) error {
		if _, ok := p.CustomAPIs[name]; !ok {
			return errf(404, "not_found", "no custom API %q", name)
		}
		delete(p.CustomAPIs, name)
		return nil
	})
	if err != nil {
		return api.CredentialProfile{}, err
	}
	return View(p), nil
}

// ---------- proxy switch ----------

// Proxy returns the AI proxy switch of an owner.
func (s *Service) Proxy(ctx context.Context, ownerID string) (ProxySetting, error) {
	ps, err := s.store.GetProxy(ctx, ownerID)
	if errors.Is(err, ErrNotFound) {
		return ProxySetting{OwnerID: ownerID}, nil
	}
	if err != nil {
		return ProxySetting{}, err
	}
	return *ps, nil
}

// SetProxy turns the AI proxy on or off for an owner.
func (s *Service) SetProxy(ctx context.Context, ownerID string, enabled bool) (ProxySetting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.Proxy(ctx, ownerID)
	if err != nil {
		return ProxySetting{}, err
	}
	if enabled && !cur.Enabled {
		now := s.Now().UTC()
		cur.EnabledAt = &now
	}
	if !enabled {
		cur.EnabledAt = nil
	}
	cur.Enabled = enabled
	return cur, s.store.PutProxy(ctx, &cur)
}

// ---------- runtime lookups (by profile id, no owner check) ----------

func (s *Service) profile(ctx context.Context, profileID string) (*Profile, error) {
	p, err := s.store.GetProfile(ctx, profileID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, errf(404, "not_found", "credential profile %q not found", profileID)
		}
		return nil, err
	}
	return norm(p), nil
}

func (s *Service) open(kind string, a Account) (Secret, error) {
	v, err := s.sealer.Open(a.Sealed)
	if err != nil {
		return Secret{}, err
	}
	return Secret{Kind: kind, AccountID: a.ID, Value: string(v)}, nil
}

// Active returns the decrypted account in use for a credential.
func (s *Service) Active(ctx context.Context, profileID, kind string) (Secret, error) {
	p, err := s.profile(ctx, profileID)
	if err != nil {
		return Secret{}, err
	}
	c := p.Creds[kind]
	if c == nil || len(c.Accounts) == 0 {
		return Secret{}, errf(404, "not_configured", "profile has no %s", kind)
	}
	for _, a := range c.Accounts {
		if a.ID == c.Active {
			return s.open(kind, a)
		}
	}
	return s.open(kind, c.Accounts[0])
}

// Failover switches a credential away from failedAccountID to the next account and returns
// it. ok is false when there is no other account. If another caller already switched, the
// current active account is returned.
func (s *Service) Failover(ctx context.Context, profileID, kind, failedAccountID string) (Secret, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.profile(ctx, profileID)
	if err != nil {
		return Secret{}, false, err
	}
	c := p.Creds[kind]
	if c == nil || len(c.Accounts) < 2 {
		return Secret{}, false, nil
	}
	if c.Active != failedAccountID {
		for _, a := range c.Accounts {
			if a.ID == c.Active {
				sec, err := s.open(kind, a)
				return sec, err == nil, err
			}
		}
	}
	idx := 0
	for i, a := range c.Accounts {
		if a.ID == failedAccountID {
			idx = i
		}
	}
	next := c.Accounts[(idx+1)%len(c.Accounts)]
	c.Active = next.ID
	p.UpdatedAt = s.Now().UTC()
	if err := s.store.PutProfile(ctx, p); err != nil {
		return Secret{}, false, err
	}
	sec, err := s.open(kind, next)
	return sec, err == nil, err
}

// CustomAPI returns a decrypted custom API.
func (s *Service) CustomAPI(ctx context.Context, profileID, name string) (CustomSecret, error) {
	p, err := s.profile(ctx, profileID)
	if err != nil {
		return CustomSecret{}, err
	}
	c := p.CustomAPIs[name]
	if c == nil {
		return CustomSecret{}, errf(404, "not_found", "no custom API %q", name)
	}
	v, err := s.sealer.Open(c.Sealed)
	if err != nil {
		return CustomSecret{}, err
	}
	return CustomSecret{Name: name, BaseURL: c.BaseURL, Value: string(v)}, nil
}

// Snapshot decrypts the active account of every credential and every custom API.
func (s *Service) Snapshot(ctx context.Context, profileID string) (*Snapshot, error) {
	p, err := s.profile(ctx, profileID)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{ProfileID: p.ID, OwnerID: p.OwnerID, Keys: map[string]Secret{}}
	for kind, c := range p.Creds {
		for _, a := range c.Accounts {
			if a.ID == c.Active {
				sec, err := s.open(kind, a)
				if err != nil {
					return nil, err
				}
				snap.Keys[kind] = sec
			}
		}
	}
	names := make([]string, 0, len(p.CustomAPIs))
	for n := range p.CustomAPIs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		c := p.CustomAPIs[n]
		v, err := s.sealer.Open(c.Sealed)
		if err != nil {
			return nil, err
		}
		snap.CustomAPIs = append(snap.CustomAPIs, CustomSecret{Name: n, BaseURL: c.BaseURL, Value: string(v)})
	}
	return snap, nil
}

// Connected lists the credential kinds a profile holds.
func (s *Service) Connected(ctx context.Context, profileID string) ([]string, error) {
	p, err := s.profile(ctx, profileID)
	if err != nil {
		return nil, err
	}
	return View(p).Connected, nil
}

package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/VishiATChoudhary/ship/internal/config"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Scope actions.
const (
	ActSandboxRead      = "sandbox.read"
	ActSandboxCreate    = "sandbox.create"
	ActSandboxLifecycle = "sandbox.lifecycle"
	ActSandboxDelete    = "sandbox.delete"
	ActSandboxExec      = "sandbox.exec"
	ActAgentPrompt      = "agent.prompt"
	ActNetworkWrite     = "network.write"
	ActSnapshotRead     = "snapshot.read"
	ActSnapshotWrite    = "snapshot.write"
	ActEnvRead          = "environment.read"
	ActEnvWrite         = "environment.write"
	ActCredRead         = "credentials.read"
	ActCredWrite        = "credentials.write"
	ActKeysManage       = "keys.manage"
	ActWebhooksManage   = "webhooks.manage"
	ActAccountRead      = "account.read"
	ActAccountAdmin     = "account.admin" // account-wide settings (Ship CI connect, public repos)
	ActAll              = "*"
)

var AllActions = []string{ActSandboxRead, ActSandboxCreate, ActSandboxLifecycle, ActSandboxDelete, ActSandboxExec,
	ActAgentPrompt, ActNetworkWrite, ActSnapshotRead, ActSnapshotWrite, ActEnvRead, ActEnvWrite, ActCredRead,
	ActCredWrite, ActKeysManage, ActWebhooksManage, ActAccountRead, ActAccountAdmin}

var Presets = map[string][]string{
	"full":     {ActAll},
	"ci":       {ActSandboxRead, ActSandboxCreate, ActSandboxExec, ActSandboxLifecycle, ActSandboxDelete, ActSnapshotRead},
	"readonly": {ActSandboxRead, ActSnapshotRead, ActEnvRead, ActCredRead, ActAccountRead},
	"agent":    {ActSandboxRead, ActSandboxExec, ActAgentPrompt},
}

// boundActions are granted to the sandbox-bound key given to every sandbox.
var boundActions = []string{ActSandboxRead, ActSandboxExec, ActSandboxLifecycle, ActAgentPrompt, ActSnapshotRead}

// Principal is the authenticated caller of a request.
type Principal struct {
	User      *store.User
	Org       *store.Org
	Role      string        // owner | member (in Org)
	Key       *store.APIKey // nil for session auth
	SessionID string
}

func (p *Principal) UserID() string { return p.User.ID }
func (p *Principal) OrgID() string  { return p.Org.ID }

// BoundSandbox returns the sandbox id of a sandbox-bound key ("" otherwise).
func (p *Principal) BoundSandbox() string {
	if p.Key != nil && p.Key.SandboxID != nil {
		return *p.Key.SandboxID
	}
	return ""
}

// Can reports whether the principal's scope allows action.
func (p *Principal) Can(action string) bool {
	if p.Key == nil {
		return true
	}
	return slices.Contains(p.Key.Scope.Actions, ActAll) || slices.Contains(p.Key.Scope.Actions, action)
}

// Require returns a 403 when action is not allowed.
func (p *Principal) Require(action string) error {
	if !p.Can(action) {
		return Forbidden("insufficient_scope", "this API key does not allow %s", action)
	}
	return nil
}

// sandboxInScope checks key scoping (bound keys, sandbox lists) for one sandbox.
func (p *Principal) sandboxInScope(sb *store.Sandbox) error {
	if p.Key == nil {
		return nil
	}
	if b := p.BoundSandbox(); b != "" {
		if b != sb.ID {
			return Forbidden("sandbox_bound", "this key can only access sandbox %s", b)
		}
		return nil
	}
	l := p.Key.Scope.Sandboxes
	if len(l) == 0 || slices.Contains(l, "*") || slices.Contains(l, sb.ID) || sb.APIKeyID == p.Key.ID {
		return nil
	}
	return Forbidden("insufficient_scope", "this API key cannot access sandbox %s", sb.ID)
}

func (p *Principal) envInScope(id string) bool {
	if p.Key == nil {
		return true
	}
	l := p.Key.Scope.Environments
	return len(l) == 0 || slices.Contains(l, "*") || slices.Contains(l, id)
}

func (p *Principal) IsAdmin() bool { return p.User.Admin && (p.Key == nil || p.Can(ActAll)) }

// ---------- authentication ----------

const KeyPrefix = "ship_"

func (c *Core) AuthenticateKey(ctx context.Context, secret string) (*Principal, error) {
	if !strings.HasPrefix(secret, KeyPrefix) {
		return nil, unauthorized("invalid API key")
	}
	k, err := c.st.GetAPIKeyByHash(ctx, HashSecret(secret))
	if errors.Is(err, store.ErrNotFound) {
		return nil, unauthorized("invalid API key")
	}
	if err != nil {
		return nil, err
	}
	if k.Scope.ExpiresAt != nil && c.now().After(*k.Scope.ExpiresAt) {
		return nil, Errf(http.StatusUnauthorized, "api_key_expired", "API key expired at %s", k.Scope.ExpiresAt.Format(time.RFC3339))
	}
	u, err := c.st.GetUser(ctx, k.UserID)
	if err != nil {
		return nil, unauthorized("invalid API key")
	}
	org, role, err := c.orgFor(ctx, u, k.OrgID)
	if err != nil {
		return nil, err
	}
	_ = c.st.TouchAPIKey(ctx, k.ID, c.now())
	return &Principal{User: u, Org: org, Role: role, Key: k}, nil
}

func (c *Core) AuthenticateSession(ctx context.Context, token string) (*Principal, error) {
	hash := HashSecret(token)
	uid, err := c.st.SessionUser(ctx, hash)
	if err != nil {
		return nil, unauthorized("session expired")
	}
	u, err := c.st.GetUser(ctx, uid)
	if err != nil {
		return nil, unauthorized("session expired")
	}
	org, role, err := c.orgFor(ctx, u, u.ActiveOrgID)
	if err != nil {
		return nil, err
	}
	return &Principal{User: u, Org: org, Role: role, SessionID: hash}, nil
}

// orgFor loads the org the request acts in, falling back to the personal org.
func (c *Core) orgFor(ctx context.Context, u *store.User, orgID string) (*store.Org, string, error) {
	if orgID == "" {
		orgID = u.PersonalOrgID
	}
	m, err := c.st.GetMember(ctx, orgID, u.ID)
	if err != nil {
		orgID = u.PersonalOrgID
		if m, err = c.st.GetMember(ctx, orgID, u.ID); err != nil {
			return nil, "", unauthorized("account has no organization")
		}
	}
	org, err := c.st.GetOrg(ctx, orgID)
	if err != nil {
		return nil, "", err
	}
	return org, m.Role, nil
}

func unauthorized(msg string) *Error { return Errf(http.StatusUnauthorized, "unauthorized", "%s", msg) }

// ---------- users and sessions ----------

type CreateUserOptions struct {
	Login    string
	Password string
	Email    string
	Admin    bool
	Method   string // password | agent | service
	Plan     string
}

var loginRe = func(s string) bool {
	if len(s) < 2 || len(s) > 39 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// CreateUser creates a user, a personal org and the owner membership.
func (c *Core) CreateUser(ctx context.Context, o CreateUserOptions) (*store.User, error) {
	if !loginRe(o.Login) {
		return nil, BadRequest("login must be 2-39 chars of letters, digits, '-', '_' or '.'")
	}
	if o.Password != "" && len(o.Password) < 8 {
		return nil, BadRequest("password must be at least 8 characters")
	}
	now := c.now()
	u := &store.User{ID: NewID("usr"), Login: o.Login, DisplayName: o.Login, Admin: o.Admin, Status: "active",
		ConnectionMethod: o.Method, CreatedAt: now}
	if u.ConnectionMethod == "" {
		u.ConnectionMethod = "password"
	}
	if o.Email != "" {
		e := o.Email
		u.Email = &e
	}
	if o.Password != "" {
		h, err := bcrypt.GenerateFromPassword([]byte(o.Password), bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		u.PasswordHash = string(h)
	}
	plan := o.Plan
	if plan == "" {
		plan = c.cfg.Defaults.Plan
	}
	org := &store.Org{ID: NewID("org"), Name: o.Login, Type: "personal", OwnerID: u.ID, Plan: plan, CreatedAt: now}
	u.PersonalOrgID, u.ActiveOrgID = org.ID, org.ID
	if err := c.st.CreateUser(ctx, u); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, Conflict("login_taken", "login %q is already taken", o.Login)
		}
		return nil, err
	}
	if err := c.st.PutOrg(ctx, org); err != nil {
		return nil, err
	}
	if err := c.st.PutMember(ctx, &store.Member{OrgID: org.ID, UserID: u.ID, Role: "owner", JoinedAt: now}); err != nil {
		return nil, err
	}
	return u, nil
}

// Signup creates a password account (open signup or with an org invite).
func (c *Core) Signup(ctx context.Context, req api.LoginRequest) (*store.User, error) {
	var inv *store.Invite
	if req.Invite != "" {
		i, err := c.st.GetInvite(ctx, req.Invite)
		if err != nil || i.UsedBy != "" || c.now().After(i.ExpiresAt) {
			return nil, BadRequest("invalid or expired invite")
		}
		inv = i
	} else if !c.cfg.OpenSignup {
		return nil, Forbidden("signup_closed", "signup is disabled on this server; ask an admin for an invite")
	}
	if req.Password == "" {
		return nil, BadRequest("password is required")
	}
	u, err := c.CreateUser(ctx, CreateUserOptions{Login: req.Login, Password: req.Password, Email: req.Email})
	if err != nil {
		return nil, err
	}
	if inv != nil {
		if err := c.acceptInvite(ctx, u, inv); err != nil {
			return nil, err
		}
	}
	return u, nil
}

// Login checks a password and creates a session. Returns the session token.
func (c *Core) Login(ctx context.Context, login, password string) (*store.User, string, error) {
	u, err := c.st.GetUserByLogin(ctx, login)
	if err != nil || u.PasswordHash == "" || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return nil, "", unauthorized("invalid login or password")
	}
	if u.Status == "suspended" {
		return nil, "", Forbidden("account_suspended", "account is suspended")
	}
	tok := "sess_" + RandomString(40)
	if err := c.st.CreateSession(ctx, HashSecret(tok), u.ID, c.now().Add(30*24*time.Hour)); err != nil {
		return nil, "", err
	}
	return u, tok, nil
}

func (c *Core) Logout(ctx context.Context, p *Principal) error {
	if p.SessionID == "" {
		return nil
	}
	return c.st.DeleteSession(ctx, p.SessionID)
}

func (c *Core) SetPassword(ctx context.Context, userID, password string) error {
	if len(password) < 8 {
		return BadRequest("password must be at least 8 characters")
	}
	u, err := c.st.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	u.PasswordHash = string(h)
	return c.st.UpdateUser(ctx, u)
}

func (c *Core) APIUser(u *store.User, org *store.Org) api.User {
	out := api.User{ID: u.ID, Login: u.Login, Email: u.Email, DisplayName: u.DisplayName, ConnectionMethod: u.ConnectionMethod,
		Admin: u.Admin, AccountStatus: u.Status, CreatedAt: u.CreatedAt, ClosedAt: u.ClosedAt}
	if org != nil {
		out.AccountPlan = org.Plan
		out.ZeroDataRetention = org.ZDR
	}
	return out
}

// ---------- bootstrap ----------

// Bootstrap creates the first admin on an empty database: it prints a one-time admin API key
// to the log and writes it to <dataDir>/admin-key.
func (c *Core) Bootstrap(ctx context.Context) error {
	n, err := c.st.CountUsers(ctx)
	if err != nil || n > 0 {
		return err
	}
	u, err := c.CreateUser(ctx, CreateUserOptions{Login: c.cfg.Admin.Login, Password: c.cfg.Admin.Password, Admin: true, Plan: unlimitedPlan(c.cfg)})
	if err != nil {
		return fmt.Errorf("bootstrap admin: %w", err)
	}
	_, secret, err := c.createKey(ctx, u, u.PersonalOrgID, "bootstrap admin key", Presets["full"], nil, nil, nil, nil)
	if err != nil {
		return err
	}
	path := filepath.Join(c.cfg.DataDir, "admin-key")
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		c.log.Warn("could not write admin key file", "path", path, "err", err)
	}
	c.log.Warn("created admin account; save this API key, it is shown once", "login", u.Login, "apiKey", secret, "file", path)
	return nil
}

func unlimitedPlan(cfg *config.Config) string {
	if _, ok := cfg.Plans["unlimited"]; ok {
		return "unlimited"
	}
	return cfg.Defaults.Plan
}

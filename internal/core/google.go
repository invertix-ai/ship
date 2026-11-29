package core

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/invertix-ai/ship/internal/store"
)

// GoogleIdentity is a verified identity from "Sign in with Google" (an ID token received
// from Google's token endpoint over TLS).
type GoogleIdentity struct {
	Subject       string
	Email         string
	EmailVerified bool
	HostedDomain  string // Google Workspace domain ("hd"), empty for consumer accounts
	Name          string
}

// GoogleAllowed reports whether id may sign in under Config.AllowedEmailDomains: with a
// list, the account must belong to one of those Workspace domains (hd claim and email
// domain both match); without one, any verified Google account may.
func (c *Core) GoogleAllowed(id GoogleIdentity) error {
	if !id.EmailVerified || id.Email == "" {
		return Forbidden("email_unverified", "the Google account has no verified email")
	}
	doms := c.cfg.AllowedEmailDomains
	if len(doms) == 0 {
		return nil
	}
	_, emailDom, _ := strings.Cut(strings.ToLower(id.Email), "@")
	hd := strings.ToLower(id.HostedDomain)
	for _, d := range doms {
		if hd == d && emailDom == d {
			return nil
		}
	}
	return Forbidden("domain_not_allowed", "this account is not part of the private beta")
}

// GoogleSignIn signs in the account linked to a verified Google identity, creating it
// when allowed, and returns a new session token. Only accounts created by Google sign-in
// are matched by email, so a password account that claims the same email is never taken.
func (c *Core) GoogleSignIn(ctx context.Context, id GoogleIdentity) (*store.User, string, error) {
	if err := c.GoogleAllowed(id); err != nil {
		return nil, "", err
	}
	email := strings.ToLower(id.Email)
	u, err := c.googleUser(ctx, email)
	if err != nil {
		return nil, "", err
	}
	if u == nil {
		if len(c.cfg.AllowedEmailDomains) == 0 && !c.cfg.OpenSignup {
			return nil, "", Forbidden("signup_closed", "signup is disabled on this server; ask an admin for an invite")
		}
		if u, err = c.createGoogleUser(ctx, email, id.Name); err != nil {
			return nil, "", err
		}
	}
	switch u.Status {
	case "suspended":
		return nil, "", Forbidden("account_suspended", "account is suspended")
	}
	c.applyDomainPlan(ctx, u, id)
	tok, err := c.NewSession(ctx, u)
	if err != nil {
		return nil, "", err
	}
	return u, tok, nil
}

// domainPlan returns the plan of Config.EmailDomainPlans for a verified Workspace identity.
func (c *Core) domainPlan(id GoogleIdentity) string {
	if !id.EmailVerified || len(c.cfg.EmailDomainPlans) == 0 {
		return ""
	}
	_, emailDom, _ := strings.Cut(strings.ToLower(id.Email), "@")
	if emailDom == "" || strings.ToLower(id.HostedDomain) != emailDom {
		return ""
	}
	return c.cfg.EmailDomainPlans[emailDom]
}

// applyDomainPlan moves the personal org of u to its domain plan while it is on the default
// plan (an admin's explicit set-plan to another plan is kept).
func (c *Core) applyDomainPlan(ctx context.Context, u *store.User, id GoogleIdentity) {
	plan := c.domainPlan(id)
	if plan == "" {
		return
	}
	org, err := c.st.GetOrg(ctx, u.PersonalOrgID)
	if err != nil || org.Plan == plan || org.Plan != c.cfg.Defaults.Plan {
		return
	}
	org.Plan = plan
	if err := c.st.PutOrg(ctx, org); err != nil {
		c.log.Warn("domain plan", "user", u.Login, "err", err)
		return
	}
	c.log.Info("account moved to its domain plan", "user", u.Login, "plan", plan)
}

func (c *Core) googleUser(ctx context.Context, email string) (*store.User, error) {
	users, err := c.st.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range users {
		u := &users[i]
		if u.ConnectionMethod == "google" && u.Email != nil && strings.EqualFold(*u.Email, email) {
			return u, nil
		}
	}
	return nil, nil
}

// createGoogleUser creates an account with a login derived from the email ("ada.l" for
// ada.l@example.com, then "ada.l-2", ...).
func (c *Core) createGoogleUser(ctx context.Context, email, name string) (*store.User, error) {
	local, _, _ := strings.Cut(email, "@")
	base := make([]rune, 0, len(local))
	for _, r := range local {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			base = append(base, r)
		}
	}
	login := string(base)
	if len(login) > 34 {
		login = login[:34]
	}
	if len(login) < 2 {
		login = "user"
	}
	for n := 1; n < 100; n++ {
		try := login
		if n > 1 {
			try = login + "-" + strconv.Itoa(n)
		}
		u, err := c.CreateUser(ctx, CreateUserOptions{Login: try, Email: email, Method: "google"})
		if err != nil {
			if e, ok := err.(*Error); ok && e.Code == "login_taken" {
				continue
			}
			return nil, err
		}
		if name = strings.TrimSpace(name); name != "" && len(name) <= 100 {
			u.DisplayName = name
			if err := c.st.UpdateUser(ctx, u); err != nil {
				return nil, err
			}
		}
		return u, nil
	}
	return nil, Conflict("login_taken", "no free login for %s", email)
}

// NewSession creates a 30-day session for u and returns its token.
func (c *Core) NewSession(ctx context.Context, u *store.User) (string, error) {
	tok := "sess_" + RandomString(40)
	if err := c.st.CreateSession(ctx, HashSecret(tok), u.ID, c.now().Add(30*24*time.Hour)); err != nil {
		return "", err
	}
	return tok, nil
}

package core

import (
	"context"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func (c *Core) ListOrgs(ctx context.Context, p *Principal) ([]api.Org, error) {
	ms, err := c.st.ListMemberships(ctx, p.UserID())
	if err != nil {
		return nil, err
	}
	out := []api.Org{}
	for _, m := range ms {
		o, err := c.st.GetOrg(ctx, m.OrgID)
		if err != nil {
			continue
		}
		members, _ := c.st.ListMembers(ctx, o.ID)
		out = append(out, api.Org{ID: o.ID, Name: o.Name, Type: o.Type, Role: m.Role, MemberCount: len(members),
			Active: o.ID == p.OrgID(), NewSandboxesPrivate: o.NewSandboxesPrivate})
	}
	return out, nil
}

// resolveOrg finds an org of the user by id or name.
func (c *Core) resolveOrg(ctx context.Context, p *Principal, ref string) (*store.Org, *store.Member, error) {
	ms, err := c.st.ListMemberships(ctx, p.UserID())
	if err != nil {
		return nil, nil, err
	}
	for _, m := range ms {
		o, err := c.st.GetOrg(ctx, m.OrgID)
		if err != nil {
			continue
		}
		if o.ID == ref || strings.EqualFold(o.Name, ref) || (ref == "personal" && o.Type == "personal") {
			mm := m
			return o, &mm, nil
		}
	}
	return nil, nil, NotFound("org " + ref)
}

func (c *Core) CreateOrg(ctx context.Context, p *Principal, name string) (*store.Org, error) {
	if p.Key != nil && !p.Can(ActAll) {
		return nil, Forbidden("insufficient_scope", "creating orgs needs a full key")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, BadRequest("name is required")
	}
	now := c.now()
	o := &store.Org{ID: NewID("org"), Name: name, Type: "org", OwnerID: p.UserID(), Plan: p.Org.Plan, CreatedAt: now}
	if err := c.st.PutOrg(ctx, o); err != nil {
		return nil, err
	}
	return o, c.st.PutMember(ctx, &store.Member{OrgID: o.ID, UserID: p.UserID(), Role: "owner", JoinedAt: now})
}

// SetActiveOrg switches the org used by session requests (and returns it). "" = personal.
func (c *Core) SetActiveOrg(ctx context.Context, p *Principal, ref string) (*store.Org, error) {
	var o *store.Org
	if ref == "" {
		var err error
		if o, err = c.st.GetOrg(ctx, p.User.PersonalOrgID); err != nil {
			return nil, err
		}
	} else {
		var err error
		if o, _, err = c.resolveOrg(ctx, p, ref); err != nil {
			return nil, err
		}
	}
	u, err := c.st.GetUser(ctx, p.UserID())
	if err != nil {
		return nil, err
	}
	u.ActiveOrgID = o.ID
	return o, c.st.UpdateUser(ctx, u)
}

func (c *Core) requireOrgOwner(ctx context.Context, p *Principal, ref string) (*store.Org, error) {
	o, m, err := c.resolveOrg(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	if m.Role != "owner" {
		return nil, Forbidden("forbidden", "only org owners can do this")
	}
	return o, nil
}

func (c *Core) UpdateOrg(ctx context.Context, p *Principal, ref string, req api.OrgRequest) (*store.Org, error) {
	o, err := c.requireOrgOwner(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		o.Name = strings.TrimSpace(*req.Name)
	}
	if req.NewSandboxesPrivate != nil {
		o.NewSandboxesPrivate = *req.NewSandboxesPrivate
	}
	return o, c.st.PutOrg(ctx, o)
}

func (c *Core) OrgMembers(ctx context.Context, p *Principal, ref string) ([]api.OrgMember, error) {
	o, _, err := c.resolveOrg(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	ms, err := c.st.ListMembers(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	out := []api.OrgMember{}
	for _, m := range ms {
		login := m.UserID
		if u, err := c.st.GetUser(ctx, m.UserID); err == nil {
			login = u.Login
		}
		out = append(out, api.OrgMember{UserID: m.UserID, Login: login, Role: m.Role, UsageCapDollars: m.UsageCapDollars, JoinedAt: m.JoinedAt})
	}
	return out, nil
}

func (c *Core) CreateInvite(ctx context.Context, p *Principal, ref string, req api.InviteRequest) (string, error) {
	o, err := c.requireOrgOwner(ctx, p, ref)
	if err != nil {
		return "", err
	}
	if o.Type == "personal" {
		return "", BadRequest("personal orgs cannot have members; create an org first")
	}
	role := req.Role
	if role == "" {
		role = "member"
	}
	if role != "member" && role != "owner" {
		return "", BadRequest("role must be member or owner")
	}
	inv := &store.Invite{Code: "inv_" + RandomString(24), OrgID: o.ID, Login: req.Login, Role: role, CreatedBy: p.UserID(),
		CreatedAt: c.now(), ExpiresAt: c.now().Add(7 * 24 * time.Hour)}
	return inv.Code, c.st.PutInvite(ctx, inv)
}

func (c *Core) JoinOrg(ctx context.Context, p *Principal, code string) (*store.Org, error) {
	inv, err := c.st.GetInvite(ctx, code)
	if err != nil || inv.UsedBy != "" || c.now().After(inv.ExpiresAt) {
		return nil, BadRequest("invalid or expired invite")
	}
	if inv.Login != "" && !strings.EqualFold(inv.Login, p.User.Login) {
		return nil, Forbidden("forbidden", "this invite is for another user")
	}
	if err := c.acceptInvite(ctx, p.User, inv); err != nil {
		return nil, err
	}
	return c.st.GetOrg(ctx, inv.OrgID)
}

func (c *Core) acceptInvite(ctx context.Context, u *store.User, inv *store.Invite) error {
	inv.UsedBy = u.ID
	if err := c.st.PutInvite(ctx, inv); err != nil {
		return err
	}
	return c.st.PutMember(ctx, &store.Member{OrgID: inv.OrgID, UserID: u.ID, Role: inv.Role, JoinedAt: c.now()})
}

func (c *Core) RemoveMember(ctx context.Context, p *Principal, ref, userID string) error {
	o, m, err := c.resolveOrg(ctx, p, ref)
	if err != nil {
		return err
	}
	if userID != p.UserID() && m.Role != "owner" {
		return Forbidden("forbidden", "only org owners can remove members")
	}
	if userID == o.OwnerID {
		return BadRequest("the org creator cannot be removed")
	}
	return c.st.DeleteMember(ctx, o.ID, userID)
}

func (c *Core) UpdateMember(ctx context.Context, p *Principal, ref, userID, role string, usageCap *float64) error {
	o, err := c.requireOrgOwner(ctx, p, ref)
	if err != nil {
		return err
	}
	m, err := c.st.GetMember(ctx, o.ID, userID)
	if err != nil {
		return NotFound("member")
	}
	if role != "" {
		if role != "member" && role != "owner" {
			return BadRequest("role must be member or owner")
		}
		m.Role = role
	}
	if usageCap != nil {
		m.UsageCapDollars = usageCap
	}
	return c.st.PutMember(ctx, m)
}

func (c *Core) OrgRef(o *store.Org) *api.OrgRef {
	return &api.OrgRef{ID: o.ID, Name: o.Name, Type: o.Type}
}

package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/invertix-ai/ship/internal/store"
)

// OrgForLogin returns the personal org of a user, or the org with this id.
func (c *Core) OrgForLogin(ctx context.Context, loginOrOrg string) (*store.Org, error) {
	if strings.HasPrefix(loginOrOrg, "org_") {
		return c.st.GetOrg(ctx, loginOrOrg)
	}
	u, err := c.st.GetUserByLogin(ctx, loginOrOrg)
	if err != nil {
		return nil, fmt.Errorf("user %s not found", loginOrOrg)
	}
	return c.st.GetOrg(ctx, u.PersonalOrgID)
}

// SuspendOrg blocks (or with on=false, unblocks) starts for an org. The reconcile loop of
// the running shipd stops the org's live sandboxes, so this also works from `shipd admin`,
// which only opens the database.
func (c *Core) SuspendOrg(ctx context.Context, orgID, reason string, on bool) (*store.Org, error) {
	org, err := c.st.GetOrg(ctx, orgID)
	if err != nil {
		return nil, err
	}
	org.Suspended = on
	if on {
		now := c.now()
		org.SuspendedAt, org.SuspendedReason = &now, reason
		if org.SuspendedReason == "" {
			org.SuspendedReason = "abuse report"
		}
	} else {
		org.SuspendedAt, org.SuspendedReason = nil, ""
	}
	if err := c.st.PutOrg(ctx, org); err != nil {
		return nil, err
	}
	c.log.Warn("org suspension changed", "org", org.ID, "suspended", on, "reason", reason)
	return org, nil
}

// SetOrgPlan moves an org to another plan (new limits apply to the next request; network
// policies are recomputed on the next start or policy change).
func (c *Core) SetOrgPlan(ctx context.Context, orgID, plan string) (*store.Org, error) {
	if _, ok := c.cfg.Plans[plan]; !ok {
		names := make([]string, 0, len(c.cfg.Plans))
		for n := range c.cfg.Plans {
			names = append(names, n)
		}
		return nil, fmt.Errorf("unknown plan %q (have %s)", plan, strings.Join(names, ", "))
	}
	org, err := c.st.GetOrg(ctx, orgID)
	if err != nil {
		return nil, err
	}
	org.Plan = plan
	return org, c.st.PutOrg(ctx, org)
}

// stopSuspended stops live sandboxes of suspended orgs (called from reconcile).
func (c *Core) stopSuspended(ctx context.Context, sbs []store.Sandbox) {
	suspended := map[string]bool{}
	for i := range sbs {
		sb := &sbs[i]
		if !sb.State.Live() {
			continue
		}
		s, ok := suspended[sb.OrgID]
		if !ok {
			org, err := c.st.GetOrg(ctx, sb.OrgID)
			s = err == nil && org.Suspended
			suspended[sb.OrgID] = s
		}
		if s {
			c.log.Warn("stopping sandbox of suspended org", "sandbox", sb.ID, "org", sb.OrgID)
			if _, _, err := c.stop(ctx, sb.ID, false, "suspended"); err != nil {
				c.log.Warn("stop suspended", "sandbox", sb.ID, "err", err)
			}
		}
	}
}

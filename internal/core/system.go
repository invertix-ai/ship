package core

import (
	"context"
	"time"

	"github.com/VishiATChoudhary/ship/internal/store"
)

// Calls for integrations that act on behalf of an org or user without an incoming request
// (Ship CI, OAuth). They bypass key scoping but still use the normal lifecycle.

// SystemPrincipal returns a principal acting as the owner of orgID (or of the personal org
// of user orgID, for integrations keyed by user id).
func (c *Core) SystemPrincipal(ctx context.Context, ownerID string) (*Principal, error) {
	org, err := c.st.GetOrg(ctx, ownerID)
	if err != nil {
		u, uerr := c.st.GetUser(ctx, ownerID)
		if uerr != nil {
			return nil, NotFound("account " + ownerID)
		}
		if org, err = c.st.GetOrg(ctx, u.PersonalOrgID); err != nil {
			return nil, err
		}
	}
	u, err := c.st.GetUser(ctx, org.OwnerID)
	if err != nil {
		return nil, err
	}
	return &Principal{User: u, Org: org, Role: "owner"}, nil
}

// DeleteSandboxAs queues deletion of a sandbox for an integration (reason names it).
func (c *Core) DeleteSandboxAs(ctx context.Context, id, reason string) error {
	sb, err := c.st.GetSandbox(ctx, id)
	if err != nil || sb.Deleted {
		return nil
	}
	_, err = c.queueDeletion(ctx, sb, reason)
	return err
}

// MintKey creates a scoped key for a user in their active org (OAuth access tokens).
func (c *Core) MintKey(ctx context.Context, userID, name, clientID string, actions []string, ttl time.Duration) (*store.APIKey, string, error) {
	u, err := c.st.GetUser(ctx, userID)
	if err != nil {
		return nil, "", NotFound("user")
	}
	if u.Status != "active" {
		return nil, "", Forbidden("account_"+u.Status, "account is %s", u.Status)
	}
	org, _, err := c.orgFor(ctx, u, u.ActiveOrgID)
	if err != nil {
		return nil, "", err
	}
	exp := c.now().Add(ttl)
	k, secret, err := c.createKey(ctx, u, org.ID, name, dedupe(actions), nil, nil, &exp, nil)
	if err != nil {
		return nil, "", err
	}
	if clientID != "" {
		k.ClientID = clientID
		if err := c.st.PutAPIKey(ctx, k); err != nil {
			return nil, "", err
		}
	}
	return k, secret, nil
}

// RevokeKeyID revokes a key by id (no ownership check: integrations only).
func (c *Core) RevokeKeyID(ctx context.Context, id string) error {
	k, err := c.st.GetAPIKey(ctx, id)
	if err != nil {
		return nil
	}
	now := c.now()
	k.Revoked, k.RevokedAt = true, &now
	return c.st.PutAPIKey(ctx, k)
}

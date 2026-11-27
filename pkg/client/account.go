package client

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Me returns the caller, its active org and the key in use.
func (c *Client) Me(ctx context.Context) (*api.MeResponse, error) {
	var out api.MeResponse
	return &out, c.get(ctx, "/me", nil, &out)
}

// CallerAddress returns the public IP the server sees the caller from.
func (c *Client) CallerAddress(ctx context.Context) (*api.CallerAddress, error) {
	var out api.CallerAddress
	return &out, c.get(ctx, "/caller-address", nil, &out)
}

// Health checks the server (no auth needed).
func (c *Client) Health(ctx context.Context) (*api.Health, error) {
	var out api.Health
	return &out, c.get(ctx, "/health", nil, &out)
}

// ---------- Orgs ----------

// ListOrgs lists the orgs you belong to (your personal account included).
func (c *Client) ListOrgs(ctx context.Context) (*api.OrgList, error) {
	var out api.OrgList
	return &out, c.get(ctx, "/orgs", nil, &out)
}

// CreateOrg creates an org you own.
func (c *Client) CreateOrg(ctx context.Context, name string) (*api.OrgResponse, error) {
	var out api.OrgResponse
	return &out, c.post(ctx, "/orgs", &api.OrgRequest{Name: &name}, &out)
}

// SetActiveOrg makes an org (id or name, "personal" for your own account) the sticky scope.
func (c *Client) SetActiveOrg(ctx context.Context, org string) (*api.ActiveOrgResponse, error) {
	var out api.ActiveOrgResponse
	return &out, c.patch(ctx, "/orgs/active", &api.OrgRequest{Org: &org}, &out)
}

// UpdateOrg renames an org or sets the default visibility of new sandboxes.
func (c *Client) UpdateOrg(ctx context.Context, org string, req *api.OrgRequest) (*api.OrgResponse, error) {
	var out api.OrgResponse
	return &out, c.patch(ctx, "/orgs/"+esc(org), req, &out)
}

// OrgMembers lists the members of an org.
func (c *Client) OrgMembers(ctx context.Context, org string) (*api.OrgMembers, error) {
	var out api.OrgMembers
	return &out, c.get(ctx, "/orgs/"+esc(org)+"/members", nil, &out)
}

// InviteMember creates an invite code for a login or email.
func (c *Client) InviteMember(ctx context.Context, org string, req *api.InviteRequest) (*api.InviteResponse, error) {
	var out api.InviteResponse
	return &out, c.post(ctx, "/orgs/"+esc(org)+"/invites", req, &out)
}

// JoinOrg accepts an invite code.
func (c *Client) JoinOrg(ctx context.Context, inviteCode string) (*api.OrgResponse, error) {
	var out api.OrgResponse
	return &out, c.post(ctx, "/orgs/join", map[string]string{"inviteCode": inviteCode}, &out)
}

// RemoveMember removes a member from an org.
func (c *Client) RemoveMember(ctx context.Context, org, userID string) error {
	return c.del(ctx, "/orgs/"+esc(org)+"/members/"+esc(userID), nil, nil)
}

// UpdateMember changes the role or usage cap of a member.
func (c *Client) UpdateMember(ctx context.Context, org, userID, role string, usageCapDollars *float64) error {
	body := map[string]any{}
	if role != "" {
		body["role"] = role
	}
	if usageCapDollars != nil {
		body["usageCapDollars"] = *usageCapDollars
	}
	return c.put(ctx, "/orgs/"+esc(org)+"/members/"+esc(userID), body, nil)
}

// ---------- API keys ----------

// ListAPIKeys lists keys with their scopes and the action catalog.
func (c *Client) ListAPIKeys(ctx context.Context, all bool) (*api.APIKeyList, error) {
	var out api.APIKeyList
	return &out, c.get(ctx, "/api-keys", query("all", boolq(all)), &out)
}

// CreateAPIKey creates a scoped key. The secret is in the answer only.
func (c *Client) CreateAPIKey(ctx context.Context, req *api.CreateAPIKeyRequest) (*api.APIKeyResponse, error) {
	var out api.APIKeyResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/api-keys/scoped", body: req, noRetry: true}, &out)
}

// RotateAPIKey replaces the secret of a key.
func (c *Client) RotateAPIKey(ctx context.Context, keyID string) (*api.APIKeyResponse, error) {
	var out api.APIKeyResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/api-keys/" + esc(keyID) + "/rotate", body: struct{}{}, noRetry: true}, &out)
}

// RevokeAPIKey revokes a key.
func (c *Client) RevokeAPIKey(ctx context.Context, keyID string) error {
	return c.del(ctx, "/api-keys/"+esc(keyID), nil, nil)
}

// APIKeyUsage returns 30-day requests and created resources of a key.
func (c *Client) APIKeyUsage(ctx context.Context, keyID string) (*api.APIKeyUsage, error) {
	var out api.APIKeyUsage
	return &out, c.get(ctx, "/api-keys/"+esc(keyID)+"/usage", nil, &out)
}

// ---------- Webhooks ----------

// ListWebhooks lists webhooks.
func (c *Client) ListWebhooks(ctx context.Context) (*api.WebhookList, error) {
	var out api.WebhookList
	return &out, c.get(ctx, "/webhooks", nil, &out)
}

// CreateWebhook registers a webhook; the signing secret is in the answer only.
func (c *Client) CreateWebhook(ctx context.Context, req *api.WebhookRequest) (*api.WebhookResponse, error) {
	var out api.WebhookResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/webhooks", body: req, noRetry: true}, &out)
}

// GetWebhook returns one webhook.
func (c *Client) GetWebhook(ctx context.Context, id string) (*api.WebhookResponse, error) {
	var out api.WebhookResponse
	return &out, c.get(ctx, "/webhooks/"+esc(id), nil, &out)
}

// UpdateWebhook changes a webhook.
func (c *Client) UpdateWebhook(ctx context.Context, id string, req *api.WebhookRequest) (*api.WebhookResponse, error) {
	var out api.WebhookResponse
	return &out, c.patch(ctx, "/webhooks/"+esc(id), req, &out)
}

// DeleteWebhook removes a webhook.
func (c *Client) DeleteWebhook(ctx context.Context, id string) error {
	return c.del(ctx, "/webhooks/"+esc(id), nil, nil)
}

// RotateWebhookSecret replaces the signing secret.
func (c *Client) RotateWebhookSecret(ctx context.Context, id string) (*api.WebhookResponse, error) {
	var out api.WebhookResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/webhooks/" + esc(id) + "/rotate", body: struct{}{}, noRetry: true}, &out)
}

// ---------- Telemetry ----------

// Telemetry returns the OpenTelemetry export.
func (c *Client) Telemetry(ctx context.Context) (*api.TelemetryResponse, error) {
	var out api.TelemetryResponse
	return &out, c.get(ctx, "/telemetry", nil, &out)
}

// SetTelemetry replaces the export and sends a test export.
func (c *Client) SetTelemetry(ctx context.Context, req *api.TelemetryRequest) (*api.TelemetryResponse, error) {
	var out api.TelemetryResponse
	return &out, c.put(ctx, "/telemetry", req, &out)
}

// DeleteTelemetry removes the export.
func (c *Client) DeleteTelemetry(ctx context.Context) error {
	return c.del(ctx, "/telemetry", nil, nil)
}

// ---------- Limits, usage, data retention, deletion ----------

// Limits returns plan limits, start windows, machine types and free capacity.
func (c *Client) Limits(ctx context.Context) (*api.LimitsResponse, error) {
	var out api.LimitsResponse
	return &out, c.get(ctx, "/limits", nil, &out)
}

// Usage returns account compute usage. Zero times are omitted.
func (c *Client) Usage(ctx context.Context, since, until time.Time) (*api.UsageResponse, error) {
	var out api.UsageResponse
	return &out, c.get(ctx, "/usage", timeRange(since, until), &out)
}

// DataRetention returns the data-retention policy.
func (c *Client) DataRetention(ctx context.Context) (*api.DataRetention, error) {
	var out api.DataRetention
	return &out, c.get(ctx, "/account/data-retention", nil, &out)
}

// SetDataRetention changes the policy. Enabling zero data retention needs
// Confirmation "DELETE MY DATA".
func (c *Client) SetDataRetention(ctx context.Context, req *api.DataRetentionRequest) (*api.DataRetention, error) {
	var out api.DataRetention
	return &out, c.patch(ctx, "/account/data-retention", req, &out)
}

// DeletionOperation returns the state of a deletion.
func (c *Client) DeletionOperation(ctx context.Context, id string) (*api.DeletionResponse, error) {
	var out api.DeletionResponse
	return &out, c.get(ctx, "/deletion-operations/"+esc(id), nil, &out)
}

// ---------- Auth ----------

// Login signs in with a password and asks for an API key (LoginResponse.Secret).
func (c *Client) Login(ctx context.Context, login, password string) (*api.LoginResponse, error) {
	var out api.LoginResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/auth/login", query: query("apiKey", "1"),
		body: &api.LoginRequest{Login: login, Password: password}, noRetry: true}, &out)
}

// Signup creates an account (when open signup is on, or with an invite).
func (c *Client) Signup(ctx context.Context, req *api.LoginRequest) (*api.LoginResponse, error) {
	var out api.LoginResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/auth/signup", query: query("apiKey", "1"), body: req, noRetry: true}, &out)
}

// AgentAuthStart begins agent self-signup: show ClaimURL to a human, then poll.
func (c *Client) AgentAuthStart(ctx context.Context, agentName string) (*api.AgentAuthStart, error) {
	var out api.AgentAuthStart
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/agent-auth/start", body: &api.AgentAuthRequest{AgentName: agentName}, noRetry: true}, &out)
}

// AgentAuthPoll checks once whether the claim was approved (Status "claimed" with Secret).
func (c *Client) AgentAuthPoll(ctx context.Context, pollToken string) (*api.AgentAuthPoll, error) {
	var out api.AgentAuthPoll
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/agent-auth/poll", body: &api.AgentAuthRequest{PollToken: pollToken}, idempotent: true}, &out)
}

// AgentAuthClaim approves a claim code as the signed-in human.
func (c *Client) AgentAuthClaim(ctx context.Context, claimCode string) error {
	return c.do(ctx, &request{method: http.MethodPost, path: "/agent-auth/claim", body: &api.AgentAuthRequest{ClaimCode: claimCode}, noRetry: true}, nil)
}

// AgentAuthWait polls until the claim is approved and returns the API key, or fails when
// ctx ends or the server says the claim expired.
func (c *Client) AgentAuthWait(ctx context.Context, start *api.AgentAuthStart) (string, error) {
	interval := time.Duration(start.Interval) * time.Second
	if interval <= 0 {
		interval = 3 * time.Second
	}
	for {
		p, err := c.AgentAuthPoll(ctx, start.PollToken)
		if err != nil {
			return "", err
		}
		if p.Secret != "" {
			return p.Secret, nil
		}
		if p.Status != "" && p.Status != "pending" {
			return "", &Error{Status: 410, Code: "agent_auth_" + p.Status, Message: "sign-in " + p.Status}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(interval):
		}
	}
}

// ---------- Docs ----------

// DocsIndex returns /llms.txt: the index of the documentation served by the server.
func (c *Client) DocsIndex(ctx context.Context) (string, error) {
	return c.text(ctx, "/llms.txt")
}

// DocsPage returns one documentation page as markdown (page like "cli" or "/docs/cli.md").
func (c *Client) DocsPage(ctx context.Context, page string) (string, error) {
	page = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(page, "/"), "docs/"), ".md")
	return c.text(ctx, "/docs/"+page+".md")
}

func (c *Client) text(ctx context.Context, path string) (string, error) {
	resp, err := c.send(ctx, &request{method: http.MethodGet, path: path, raw: true, accept: "text/markdown, text/plain, */*"})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

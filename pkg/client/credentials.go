package client

import (
	"context"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

func profPath(profile string, rest ...string) string {
	p := "/credential-profiles/" + esc(profile)
	for _, r := range rest {
		p += "/" + esc(r)
	}
	return p
}

// ListCredentialProfiles lists AI credential profiles.
func (c *Client) ListCredentialProfiles(ctx context.Context) (*api.CredentialProfileList, error) {
	var out api.CredentialProfileList
	return &out, c.get(ctx, "/credential-profiles", nil, &out)
}

// CreateCredentialProfile creates a profile, optionally copying another.
func (c *Client) CreateCredentialProfile(ctx context.Context, req *api.CreateProfileRequest) (*api.CredentialProfileResponse, error) {
	var out api.CredentialProfileResponse
	return &out, c.post(ctx, "/credential-profiles", req, &out)
}

// UpdateCredentialProfile renames a profile or makes it the default.
func (c *Client) UpdateCredentialProfile(ctx context.Context, profile string, req *api.UpdateProfileRequest) (*api.CredentialProfileResponse, error) {
	var out api.CredentialProfileResponse
	return &out, c.put(ctx, profPath(profile), req, &out)
}

// DeleteCredentialProfile deletes a profile.
func (c *Client) DeleteCredentialProfile(ctx context.Context, profile string) error {
	return c.del(ctx, profPath(profile), nil, nil)
}

// SetCredential sets an API key or sign-in token (kind e.g. anthropic-api-key) on a profile.
func (c *Client) SetCredential(ctx context.Context, profile, kind, value string) (*api.CredentialProfileResponse, error) {
	var out api.CredentialProfileResponse
	return &out, c.put(ctx, profPath(profile, "keys", kind), &api.ValueRequest{Value: value}, &out)
}

// DeleteCredential removes a credential from a profile.
func (c *Client) DeleteCredential(ctx context.Context, profile, kind string) (*api.CredentialProfileResponse, error) {
	var out api.CredentialProfileResponse
	return &out, c.del(ctx, profPath(profile, "keys", kind), nil, &out)
}

// CredentialAccounts lists the accounts of one credential.
func (c *Client) CredentialAccounts(ctx context.Context, profile, kind string) (*api.CredentialAccountsResponse, error) {
	var out api.CredentialAccountsResponse
	return &out, c.get(ctx, profPath(profile, "accounts", kind), nil, &out)
}

// AddCredentialAccount adds another key to a credential, ready to switch to.
func (c *Client) AddCredentialAccount(ctx context.Context, profile, kind, value string) (*api.CredentialAccountsResponse, error) {
	var out api.CredentialAccountsResponse
	return &out, c.post(ctx, profPath(profile, "accounts", kind), &api.ValueRequest{Value: value}, &out)
}

// SwitchCredentialAccount makes an account the active one of a credential.
func (c *Client) SwitchCredentialAccount(ctx context.Context, profile, kind, account string) (*api.CredentialAccountsResponse, error) {
	var out api.CredentialAccountsResponse
	return &out, c.put(ctx, profPath(profile, "accounts", kind, account, "active"), struct{}{}, &out)
}

// ForgetCredentialAccount deletes an account of a credential.
func (c *Client) ForgetCredentialAccount(ctx context.Context, profile, kind, account string) (*api.CredentialAccountsResponse, error) {
	var out api.CredentialAccountsResponse
	return &out, c.del(ctx, profPath(profile, "accounts", kind, account), nil, &out)
}

// SetCustomAPI sets a custom API (the sandbox gets NAME and NAME_BASE_URL).
func (c *Client) SetCustomAPI(ctx context.Context, profile, name, baseURL, value string) (*api.CredentialProfileResponse, error) {
	var out api.CredentialProfileResponse
	return &out, c.put(ctx, profPath(profile, "custom-apis", name), &api.ValueRequest{Value: value, BaseURL: baseURL}, &out)
}

// DeleteCustomAPI removes a custom API.
func (c *Client) DeleteCustomAPI(ctx context.Context, profile, name string) (*api.CredentialProfileResponse, error) {
	var out api.CredentialProfileResponse
	return &out, c.del(ctx, profPath(profile, "custom-apis", name), nil, &out)
}

// AIProxy returns the AI credentials proxy state.
func (c *Client) AIProxy(ctx context.Context) (*api.AIProxyInfo, error) {
	var out api.AIProxyInfo
	return &out, c.get(ctx, "/ai-proxy", nil, &out)
}

// SetAIProxy turns the AI credentials proxy on or off.
func (c *Client) SetAIProxy(ctx context.Context, enabled bool) (*api.AIProxyInfo, error) {
	var out api.AIProxyInfo
	return &out, c.put(ctx, "/ai-proxy", &api.AIProxyRequest{Enabled: enabled}, &out)
}

// AIUsage returns proxied AI usage of the account for the last days (0 = server default).
func (c *Client) AIUsage(ctx context.Context, days int, profile string) (*api.AIUsage, error) {
	var out api.AIUsage
	return &out, c.get(ctx, "/ai-usage", query("days", itoa(days), "profile", profile), &out)
}

// SandboxAIUsage returns proxied AI usage of one sandbox.
func (c *Client) SandboxAIUsage(ctx context.Context, id string, days int) (*api.SandboxAIUsage, error) {
	var out api.SandboxAIUsage
	return &out, c.get(ctx, sbPath(id, "ai-usage"), query("days", itoa(days)), &out)
}

// SetAIAccess blocks or unblocks the AI placeholders of a sandbox.
func (c *Client) SetAIAccess(ctx context.Context, id string, blocked bool) error {
	return c.put(ctx, sbPath(id, "ai-access"), &api.AIAccessRequest{Blocked: blocked}, nil)
}

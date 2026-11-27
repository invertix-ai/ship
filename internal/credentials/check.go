package credentials

import (
	"context"
	"fmt"
	"strings"
)

// UsableKinds filters connected kinds to those a sandbox can use: while the proxy is on,
// kinds the proxy cannot swap (Bedrock, Kimi sign-in) are withheld.
func UsableKinds(connected []string, proxied bool) []string {
	var out []string
	for _, k := range connected {
		info, ok := Kind(k)
		if !ok || (proxied && !info.Proxied) {
			continue
		}
		out = append(out, k)
	}
	return out
}

// CheckProvider returns a 409 provider_not_configured error with a setup hint when none of
// the credential kinds the provider (canonical id) needs is connected and usable.
func CheckProvider(provider string, connected []string, proxied bool) error {
	need := ProviderCredentials(provider)
	have := map[string]bool{}
	for _, k := range UsableKinds(connected, proxied) {
		have[k] = true
	}
	for _, k := range need {
		if have[k] {
			return nil
		}
	}
	var hints []string
	links := map[string]string{}
	for _, k := range need {
		info, _ := Kind(k)
		if proxied && !info.Proxied {
			continue
		}
		hints = append(hints, info.Label)
		links[k] = info.GetItAt
	}
	msg := fmt.Sprintf("%s has no credential: connect one of %s", provider, strings.Join(hints, ", "))
	if proxied {
		msg += " (Bedrock and the Kimi sign-in are withheld while the AI proxy is on)"
	}
	return &Error{Status: 409, Code: "provider_not_configured", Message: msg, Details: map[string]any{
		"provider":    provider,
		"credentials": need,
		"getItAt":     links,
		"hint":        "add a key with PUT /credential-profiles/{profile}/keys/{credential} or an account with POST /credential-profiles/{profile}/accounts/{credential}",
	}}
}

// CheckProfileProvider runs CheckProvider against a stored profile.
func (s *Service) CheckProfileProvider(ctx context.Context, profileID, provider string, proxied bool) error {
	conn, err := s.Connected(ctx, profileID)
	if err != nil {
		return err
	}
	return CheckProvider(provider, conn, proxied)
}

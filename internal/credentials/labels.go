package credentials

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"strings"
)

// accountLabel makes a label that never shows a secret: an email when a sign-in carries one,
// else the last four characters.
func accountLabel(kind, value string) string {
	switch kind {
	case ChatGPTSubscription:
		var auth struct {
			Tokens struct {
				IDToken   string `json:"id_token"`
				AccountID string `json:"account_id"`
			} `json:"tokens"`
		}
		if json.Unmarshal([]byte(value), &auth) == nil {
			if email := jwtEmail(auth.Tokens.IDToken); email != "" {
				return email
			}
			if auth.Tokens.AccountID != "" {
				return "…" + last4(auth.Tokens.AccountID)
			}
		}
	case Bedrock:
		var b struct {
			AccessKeyID string `json:"accessKeyId"`
			APIKey      string `json:"apiKey"`
		}
		if json.Unmarshal([]byte(value), &b) == nil {
			if b.AccessKeyID != "" {
				return "…" + last4(b.AccessKeyID)
			}
			if b.APIKey != "" {
				return "…" + last4(b.APIKey)
			}
		}
	case KimiSubscription:
		var k struct {
			Email string `json:"email"`
		}
		if json.Unmarshal([]byte(value), &k) == nil && k.Email != "" {
			return k.Email
		}
	}
	return "…" + last4(strings.TrimSpace(value))
}

func last4(s string) string {
	if len(s) <= 4 {
		return s
	}
	return s[len(s)-4:]
}

func jwtEmail(tok string) string {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email string `json:"email"`
	}
	if json.Unmarshal(b, &claims) != nil {
		return ""
	}
	return claims.Email
}

// ValidateBaseURL checks a custom API base URL: https, default port, a public DNS name.
// It returns the URL without a trailing slash.
func ValidateBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", errf(400, "invalid_base_url", "the base URL must be an https URL")
	}
	if p := u.Port(); p != "" && p != "443" {
		return "", errf(400, "invalid_base_url", "the base URL must use the default https port")
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") || host == "localhost" ||
		strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return "", errf(400, "invalid_base_url", "the base URL needs a public DNS name")
	}
	u.RawQuery, u.Fragment = "", ""
	u.Host = host
	return strings.TrimRight(u.String(), "/"), nil
}

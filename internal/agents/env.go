package agents

import (
	"encoding/json"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/aiproxy"
	"github.com/VishiATChoudhary/ship/internal/credentials"
)

// CredentialSetup is how a sandbox gets AI credentials.
type CredentialSetup struct {
	// Snapshot holds the active credentials of the sandbox's profile (nil: none passed).
	Snapshot *credentials.Snapshot
	// Proxy on: the sandbox gets ProxyToken and proxy base URLs instead of real keys.
	Proxy bool
	// ProxyBaseURL is the AI proxy root as seen from inside the sandbox, for example
	// "https://api.example.com/ai" (no trailing slash).
	ProxyBaseURL string
	ProxyToken   string // shipai_...
}

func (cs CredentialSetup) proxyURL(route string) string {
	return strings.TrimRight(cs.ProxyBaseURL, "/") + aiproxy.SandboxBasePaths[route]
}

func (cs CredentialSetup) has(kind string) bool {
	if !cs.Snapshot.Has(kind) {
		return false
	}
	info, _ := credentials.Kind(kind)
	return !cs.Proxy || info.Proxied
}

// value is the real secret, or the proxy token when the proxy is on.
func (cs CredentialSetup) value(kind string) string {
	if cs.Proxy {
		return cs.ProxyToken
	}
	return cs.Snapshot.Keys[kind].Value
}

// ClaudeCredential returns the one credential Claude Code uses, in preference order
// (sign-in, API key, DeepSeek, OpenRouter, Bedrock), or "".
func (cs CredentialSetup) ClaudeCredential() string {
	for _, k := range credentials.ProviderCredentials("claude") {
		if cs.has(k) {
			return k
		}
	}
	return ""
}

// HarnessEnv returns the environment variables that point every harness at its credentials:
// the real values when the proxy is off, the proxy token and proxy base URLs when it is on.
// Credentials the proxy cannot swap (Bedrock, Kimi sign-in) are withheld while it is on.
func HarnessEnv(cs CredentialSetup) map[string]string {
	env := map[string]string{}
	if cs.Snapshot == nil {
		return env
	}
	if cs.Proxy {
		env["SHIP_AI_PROXY_URL"] = strings.TrimRight(cs.ProxyBaseURL, "/")
		env["SHIP_AI_TOKEN"] = cs.ProxyToken
	}

	// Claude Code: only the selected credential is in the sandbox, so an unselected API key
	// is never billed.
	switch cs.ClaudeCredential() {
	case credentials.ClaudeSubscription:
		env["CLAUDE_CODE_OAUTH_TOKEN"] = cs.value(credentials.ClaudeSubscription)
		if cs.Proxy {
			env["ANTHROPIC_BASE_URL"] = cs.proxyURL("anthropic")
		}
	case credentials.AnthropicAPIKey:
		env["ANTHROPIC_API_KEY"] = cs.value(credentials.AnthropicAPIKey)
		if cs.Proxy {
			env["ANTHROPIC_BASE_URL"] = cs.proxyURL("anthropic")
		}
	case credentials.DeepSeekAPIKey:
		env["ANTHROPIC_AUTH_TOKEN"] = cs.value(credentials.DeepSeekAPIKey)
		env["ANTHROPIC_BASE_URL"] = "https://api.deepseek.com/anthropic"
		if cs.Proxy {
			env["ANTHROPIC_BASE_URL"] = cs.proxyURL("deepseek") + "/anthropic"
		}
	case credentials.OpenRouterAPIKey:
		env["ANTHROPIC_AUTH_TOKEN"] = cs.value(credentials.OpenRouterAPIKey)
		env["ANTHROPIC_BASE_URL"] = "https://openrouter.ai/api"
		if cs.Proxy {
			env["ANTHROPIC_BASE_URL"] = strings.TrimSuffix(cs.proxyURL("openrouter"), "/v1")
		}
	case credentials.Bedrock:
		env["CLAUDE_CODE_USE_BEDROCK"] = "1"
	}

	simple := []struct{ kind, route string }{
		{credentials.OpenAIAPIKey, "openai"},
		{credentials.OpenRouterAPIKey, "openrouter"},
		{credentials.DeepSeekAPIKey, "deepseek"},
		{credentials.MoonshotAPIKey, "moonshot"},
		{credentials.MistralAPIKey, "mistral"},
		{credentials.XAIAPIKey, "xai"},
		{credentials.OpenCodeAPIKey, "opencode"},
	}
	for _, s := range simple {
		if !cs.has(s.kind) {
			continue
		}
		info, _ := credentials.Kind(s.kind)
		env[info.EnvVar] = cs.value(s.kind)
		if cs.Proxy {
			env[strings.TrimSuffix(info.EnvVar, "_API_KEY")+"_BASE_URL"] = cs.proxyURL(s.route)
		}
	}
	if cs.has(credentials.OpenAIAPIKey) {
		env["CODEX_API_KEY"] = env["OPENAI_API_KEY"]
	}
	if cs.has(credentials.MoonshotAPIKey) {
		// Kimi Code CLI env-defined model provider; the harness sets KIMI_MODEL_NAME per turn.
		env["KIMI_MODEL_API_KEY"] = env["MOONSHOT_API_KEY"]
		env["KIMI_MODEL_BASE_URL"] = firstNonEmpty(env["MOONSHOT_BASE_URL"], "https://api.moonshot.ai/v1")
		env["KIMI_MODEL_PROVIDER_TYPE"] = "kimi"
	}
	if cs.has(credentials.Bedrock) {
		var b struct {
			AccessKeyID     string `json:"accessKeyId"`
			SecretAccessKey string `json:"secretAccessKey"`
			SessionToken    string `json:"sessionToken"`
			Region          string `json:"region"`
			APIKey          string `json:"apiKey"`
		}
		if json.Unmarshal([]byte(cs.Snapshot.Keys[credentials.Bedrock].Value), &b) == nil {
			set := func(k, v string) {
				if v != "" {
					env[k] = v
				}
			}
			set("AWS_ACCESS_KEY_ID", b.AccessKeyID)
			set("AWS_SECRET_ACCESS_KEY", b.SecretAccessKey)
			set("AWS_SESSION_TOKEN", b.SessionToken)
			set("AWS_REGION", b.Region)
			set("AWS_BEARER_TOKEN_BEDROCK", b.APIKey)
		}
	}
	for _, c := range cs.Snapshot.CustomAPIs {
		if cs.Proxy {
			env[c.Name] = cs.ProxyToken
			env[c.Name+"_BASE_URL"] = strings.TrimRight(cs.ProxyBaseURL, "/") + "/custom/" + c.Name
		} else {
			env[c.Name] = c.Value
			env[c.Name+"_BASE_URL"] = c.BaseURL
		}
	}
	return env
}

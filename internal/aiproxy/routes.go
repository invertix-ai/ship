// Package aiproxy is the AI credentials proxy mounted by shipd at /ai/. Sandboxes get a
// placeholder token (shipai_...) and proxy base URLs instead of real provider keys; the proxy
// authenticates the token, swaps in the active real credential, streams the response and
// meters token usage.
package aiproxy

import "github.com/VishiATChoudhary/ship/internal/credentials"

// AuthStyle is how a real credential is put on the upstream request.
type AuthStyle int

const (
	AuthBearer        AuthStyle = iota // Authorization: Bearer <key>
	AuthXAPIKey                        // x-api-key: <key>
	AuthAnthropicAuto                  // x-api-key for API keys, Bearer + oauth beta for sign-ins
	AuthChatGPT                        // Bearer access token + chatgpt-account-id from auth.json
)

// Route maps /ai/<Name>/* to an upstream base URL using credential kinds in order.
type Route struct {
	Name     string
	Upstream string   // no trailing slash
	Kinds    []string // credential kinds the route can use, in default preference order
	Auth     AuthStyle
}

// DefaultRoutes are the built-in provider routes. Custom APIs are /ai/custom/<NAME>/*.
func DefaultRoutes() map[string]Route {
	rs := []Route{
		{"anthropic", "https://api.anthropic.com", []string{credentials.AnthropicAPIKey, credentials.ClaudeSubscription}, AuthAnthropicAuto},
		{"openai", "https://api.openai.com", []string{credentials.OpenAIAPIKey}, AuthBearer},
		{"chatgpt", "https://chatgpt.com/backend-api/codex", []string{credentials.ChatGPTSubscription}, AuthChatGPT},
		{"openrouter", "https://openrouter.ai/api", []string{credentials.OpenRouterAPIKey}, AuthBearer},
		{"deepseek", "https://api.deepseek.com", []string{credentials.DeepSeekAPIKey}, AuthBearer},
		{"moonshot", "https://api.moonshot.ai", []string{credentials.MoonshotAPIKey}, AuthBearer},
		{"mistral", "https://api.mistral.ai", []string{credentials.MistralAPIKey}, AuthBearer},
		{"xai", "https://api.x.ai", []string{credentials.XAIAPIKey}, AuthBearer},
		{"opencode", "https://opencode.ai/zen", []string{credentials.OpenCodeAPIKey}, AuthBearer},
	}
	out := make(map[string]Route, len(rs))
	for _, r := range rs {
		out[r.Name] = r
	}
	return out
}

// Base URL suffixes that the sandbox env should use for each route, relative to the proxy
// base (for example <shipd>/ai). OpenAI-compatible SDKs expect the /v1 in the base URL.
var SandboxBasePaths = map[string]string{
	"anthropic":  "/anthropic",
	"openai":     "/openai/v1",
	"chatgpt":    "/chatgpt",
	"openrouter": "/openrouter/v1",
	"deepseek":   "/deepseek",
	"moonshot":   "/moonshot/v1",
	"mistral":    "/mistral/v1",
	"xai":        "/xai/v1",
	"opencode":   "/opencode/v1",
}

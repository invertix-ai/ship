// Package credentials manages AI credential profiles: named sets of provider API keys,
// subscription sign-ins and custom APIs, with several accounts per credential (one active),
// encrypted at rest through an injected Sealer.
package credentials

import "sort"

// Credential kinds.
const (
	AnthropicAPIKey     = "anthropic-api-key"
	OpenAIAPIKey        = "openai-api-key"
	OpenRouterAPIKey    = "openrouter-api-key"
	DeepSeekAPIKey      = "deepseek-api-key"
	MoonshotAPIKey      = "moonshot-api-key"
	MistralAPIKey       = "mistral-api-key"
	XAIAPIKey           = "xai-api-key"
	OpenCodeAPIKey      = "opencode-api-key"
	ClaudeSubscription  = "claude-subscription"  // a `claude setup-token` OAuth token
	ChatGPTSubscription = "chatgpt-subscription" // the contents of ~/.codex/auth.json
	KimiSubscription    = "kimi-subscription"    // the Kimi Code CLI credentials file
	Bedrock             = "bedrock"              // AWS keys JSON
)

// KindInfo describes one credential kind.
type KindInfo struct {
	Kind      string
	Label     string
	APIKey    bool   // a plain key accepted by PUT .../keys/{credential}
	Proxied   bool   // the AI proxy can swap it in (otherwise withheld while the proxy is on)
	GetItAt   string // setup hint URL
	EnvVar    string // variable that carries it inside a sandbox (API keys)
	ProxyPath string // path segment under /ai/ for proxied kinds
}

var kinds = map[string]KindInfo{
	AnthropicAPIKey:     {AnthropicAPIKey, "Anthropic API key", true, true, "https://platform.claude.com/settings/keys", "ANTHROPIC_API_KEY", "anthropic"},
	OpenAIAPIKey:        {OpenAIAPIKey, "OpenAI API key", true, true, "https://platform.openai.com/api-keys", "OPENAI_API_KEY", "openai"},
	OpenRouterAPIKey:    {OpenRouterAPIKey, "OpenRouter API key", true, true, "https://openrouter.ai/settings/keys", "OPENROUTER_API_KEY", "openrouter"},
	DeepSeekAPIKey:      {DeepSeekAPIKey, "DeepSeek API key", true, true, "https://platform.deepseek.com/api_keys", "DEEPSEEK_API_KEY", "deepseek"},
	MoonshotAPIKey:      {MoonshotAPIKey, "Kimi (Moonshot) API key", true, true, "https://platform.kimi.ai/console/api-keys", "MOONSHOT_API_KEY", "moonshot"},
	MistralAPIKey:       {MistralAPIKey, "Mistral API key", true, true, "https://console.mistral.ai/api-keys", "MISTRAL_API_KEY", "mistral"},
	XAIAPIKey:           {XAIAPIKey, "xAI API key", true, true, "https://console.x.ai", "XAI_API_KEY", "xai"},
	OpenCodeAPIKey:      {OpenCodeAPIKey, "OpenCode key", true, true, "https://opencode.ai/console", "OPENCODE_API_KEY", "opencode"},
	ClaudeSubscription:  {ClaudeSubscription, "Claude subscription", false, true, "https://claude.ai/upgrade", "CLAUDE_CODE_OAUTH_TOKEN", "anthropic"},
	ChatGPTSubscription: {ChatGPTSubscription, "ChatGPT subscription", false, true, "https://chatgpt.com/#pricing", "", "chatgpt"},
	KimiSubscription:    {KimiSubscription, "Kimi Code subscription", false, false, "https://www.kimi.ai/membership/pricing", "", ""},
	Bedrock:             {Bedrock, "Amazon Bedrock", false, false, "https://console.aws.amazon.com/bedrock/home#/api-keys", "", ""},
}

// Kind returns the description of a credential kind.
func Kind(kind string) (KindInfo, bool) {
	k, ok := kinds[kind]
	return k, ok
}

// Kinds lists every credential kind, sorted.
func Kinds() []string {
	out := make([]string, 0, len(kinds))
	for k := range kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// providerCreds lists, per harness, the credential kinds it can run on, in preference order.
var providerCreds = map[string][]string{
	"claude":   {ClaudeSubscription, AnthropicAPIKey, DeepSeekAPIKey, OpenRouterAPIKey, Bedrock},
	"codex":    {ChatGPTSubscription, OpenAIAPIKey, DeepSeekAPIKey, Bedrock},
	"pi":       {AnthropicAPIKey, OpenAIAPIKey, OpenRouterAPIKey, MistralAPIKey, XAIAPIKey, OpenCodeAPIKey, DeepSeekAPIKey},
	"opencode": {AnthropicAPIKey, OpenAIAPIKey, OpenRouterAPIKey, MistralAPIKey, XAIAPIKey, OpenCodeAPIKey, DeepSeekAPIKey},
	"prime":    {AnthropicAPIKey, OpenAIAPIKey, OpenRouterAPIKey, MistralAPIKey, XAIAPIKey, OpenCodeAPIKey, DeepSeekAPIKey},
	"kimi":     {KimiSubscription, MoonshotAPIKey},
	"mistral":  {MistralAPIKey},
}

// ProviderCredentials returns the credential kinds a provider (canonical id) can use.
func ProviderCredentials(provider string) []string {
	return append([]string(nil), providerCreds[provider]...)
}

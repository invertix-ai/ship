package agents

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/credentials"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ComputerServer is the built-in computer-use MCP server registered for every harness.
const ComputerServer = "computer"

// HouseRulesPreamble opens every rules file.
const HouseRulesPreamble = `# Ship sandbox

You run headless inside a Ship sandbox: an Ubuntu machine, user "user" with passwordless sudo,
home /home/user. Nobody watches the terminal, so never wait for interactive input.
The Linux desktop is available through the "computer" MCP tools (screenshots, clicks, typing).
The "ship" CLI is installed and can act on this sandbox.
`

const shipSkill = `---
name: ship
description: Use the ship CLI to inspect and manage this Ship sandbox (ports, public URLs, desktop, snapshots).
---

# ship

You are inside a Ship sandbox. Useful commands:

- ship host <port>: print the public URL of a port served in this sandbox.
- ship desktop: desktop stream details; the computer MCP tools drive the same screen.
- ship snapshot: save the disk.
- ship --help: everything else.
`

// mcpServer is a normalized MCP server entry.
type mcpServer struct {
	Command string
	Args    []string
	Env     map[string]string
	URL     string
	Headers map[string]string
}

func normalizeMCP(v any) (mcpServer, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return mcpServer{}, false
	}
	var s mcpServer
	s.Command, _ = m["command"].(string)
	s.URL, _ = m["url"].(string)
	switch a := m["args"].(type) {
	case []any:
		for _, x := range a {
			s.Args = append(s.Args, fmt.Sprint(x))
		}
	case []string:
		s.Args = append(s.Args, a...)
	}
	strMap := func(v any) map[string]string {
		out := map[string]string{}
		switch mm := v.(type) {
		case map[string]any:
			for k, x := range mm {
				out[k] = fmt.Sprint(x)
			}
		case map[string]string:
			for k, x := range mm {
				out[k] = x
			}
		}
		return out
	}
	s.Env, s.Headers = strMap(m["env"]), strMap(m["headers"])
	return s, s.Command != "" || s.URL != ""
}

func validName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for _, r := range n {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// servers returns the MCP servers to register: computer first, then the user's (the user
// cannot replace computer).
func servers(c *api.HarnessCustomization) ([]string, map[string]mcpServer) {
	all := map[string]mcpServer{ComputerServer: {Command: "ship-agent", Args: []string{"mcp-computer"}, Env: map[string]string{}}}
	names := []string{ComputerServer}
	if c != nil {
		var user []string
		for n, v := range c.MCPServers {
			if n == ComputerServer || !validName(n) {
				continue
			}
			if s, ok := normalizeMCP(v); ok {
				all[n] = s
				user = append(user, n)
			}
		}
		sort.Strings(user)
		names = append(names, user...)
	}
	return names, all
}

func jsonFile(path string, v any, mode string) agentapi.GuestFile {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return file(path, b.String(), mode)
}

func file(path, content, mode string) agentapi.GuestFile {
	if mode == "" {
		mode = "0644"
	}
	return agentapi.GuestFile{Path: path, Content: base64.StdEncoding.EncodeToString([]byte(content)), Mode: mode, Owner: agentapi.DefaultUser}
}

// tomlStr quotes a TOML basic string (JSON string escapes are valid TOML).
func tomlStr(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(b.String())
}

func tomlArr(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = tomlStr(x)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

func tomlInline(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = tomlStr(k) + " = " + tomlStr(m[k])
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

// skillFile adds frontmatter when the SKILL.md has none.
func skillFile(name, body string) string {
	if strings.HasPrefix(strings.TrimSpace(body), "---") {
		return body
	}
	desc := strings.TrimSpace(strings.SplitN(strings.TrimSpace(body), "\n", 2)[0])
	desc = strings.TrimLeft(desc, "# ")
	if desc == "" {
		desc = name
	}
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s", name, strings.ReplaceAll(desc, "\n", " "), body)
}

var skillDirs = []string{"~/.claude/skills", "~/.codex/skills", "~/.pi/agent/skills", "~/.config/opencode/skills",
	"~/.prime/agent/skills", "~/.kimi-code/skills", "~/.vibe/skills", "~/.agents/skills"}

var rulesFiles = []string{"~/AGENTS.md", "~/CLAUDE.md", "~/.claude/CLAUDE.md", "~/.codex/AGENTS.md", "~/.pi/agent/AGENTS.md",
	"~/.config/opencode/AGENTS.md", "~/.prime/agent/AGENTS.md", "~/.kimi-code/AGENTS.md"}

// HarnessFiles returns the config files written into the sandbox home at every configure:
// house rules, MCP servers (always with the computer server), skills, and harness
// credential and base-URL config (proxy or real credentials). Paths start with "~/".
func HarnessFiles(c *api.HarnessCustomization, cs CredentialSetup) []agentapi.GuestFile {
	var out []agentapi.GuestFile

	rules := HouseRulesPreamble
	if c != nil && strings.TrimSpace(c.Rules) != "" {
		rules += "\n# House rules\n\n" + strings.TrimSpace(c.Rules) + "\n"
	}
	for _, p := range rulesFiles {
		out = append(out, file(p, rules, ""))
	}

	names, srv := servers(c)
	out = append(out, claudeFiles(names, srv)...)
	out = append(out, codexFiles(names, srv, cs)...)
	out = append(out, piFiles(names, srv, cs)...)
	out = append(out, opencodeFile(names, srv, cs))
	out = append(out, kimiFiles(names, srv, cs)...)
	out = append(out, vibeFile(names, srv, cs))

	skills := map[string]string{"ship": shipSkill}
	if strings.TrimSpace(rulesFromCustom(c)) != "" { // Mistral Vibe reads no home AGENTS.md: carry rules as a skill
		skills["house-rules"] = "---\nname: house-rules\ndescription: House rules that apply to every task in this sandbox. Read before starting any task.\n---\n\n" + rules
	}
	if c != nil {
		for n, body := range c.Skills {
			if validName(n) {
				skills[n] = skillFile(n, body)
			}
		}
	}
	skillNames := make([]string, 0, len(skills))
	for n := range skills {
		skillNames = append(skillNames, n)
	}
	sort.Strings(skillNames)
	for _, n := range skillNames {
		for _, d := range skillDirs {
			out = append(out, file(d+"/"+n+"/SKILL.md", skills[n], ""))
		}
	}
	return out
}

func rulesFromCustom(c *api.HarnessCustomization) string {
	if c == nil {
		return ""
	}
	return c.Rules
}

func claudeFiles(names []string, srv map[string]mcpServer) []agentapi.GuestFile {
	mcp := map[string]any{}
	for _, n := range names {
		s := srv[n]
		if s.URL != "" {
			mcp[n] = map[string]any{"type": "http", "url": s.URL, "headers": s.Headers}
		} else {
			mcp[n] = map[string]any{"type": "stdio", "command": s.Command, "args": nonNil(s.Args), "env": s.Env}
		}
	}
	return []agentapi.GuestFile{
		jsonFile("~/.claude.json", map[string]any{"hasCompletedOnboarding": true, "bypassPermissionsModeAccepted": true, "mcpServers": mcp}, "0600"),
		jsonFile("~/.claude/settings.json", map[string]any{"permissions": map[string]any{"defaultMode": "bypassPermissions"},
			"skipDangerousModePermissionPrompt": true}, ""),
	}
}

func nonNil(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

func codexFiles(names []string, srv map[string]mcpServer, cs CredentialSetup) []agentapi.GuestFile {
	var b strings.Builder
	b.WriteString("# Written by Ship at sandbox start. Edits here are replaced at the next start;\n")
	b.WriteString("# add MCP servers through the environment harness settings instead.\n")
	var auth any
	switch {
	case cs.has(credentials.ChatGPTSubscription) && cs.Proxy:
		b.WriteString("model_provider = \"ship-chatgpt\"\n")
	case cs.has(credentials.OpenAIAPIKey) && cs.Proxy:
		b.WriteString("model_provider = \"ship-openai\"\n")
		auth = map[string]any{"OPENAI_API_KEY": cs.ProxyToken}
	case cs.has(credentials.ChatGPTSubscription):
		auth = cs.Snapshot.Keys[credentials.ChatGPTSubscription].Value // the auth.json, verbatim
	case cs.has(credentials.OpenAIAPIKey):
		auth = map[string]any{"OPENAI_API_KEY": cs.Snapshot.Keys[credentials.OpenAIAPIKey].Value}
	}
	b.WriteString("\n[projects.\"/home/user\"]\ntrust_level = \"trusted\"\n")
	if cs.Proxy && cs.has(credentials.ChatGPTSubscription) {
		fmt.Fprintf(&b, "\n[model_providers.ship-chatgpt]\nname = \"ChatGPT via Ship\"\nbase_url = %s\nenv_key = \"SHIP_AI_TOKEN\"\nwire_api = \"responses\"\n", tomlStr(cs.proxyURL("chatgpt")))
	}
	if cs.Proxy && cs.has(credentials.OpenAIAPIKey) {
		fmt.Fprintf(&b, "\n[model_providers.ship-openai]\nname = \"OpenAI via Ship\"\nbase_url = %s\nenv_key = \"OPENAI_API_KEY\"\nwire_api = \"responses\"\n", tomlStr(cs.proxyURL("openai")))
	}
	b.WriteString("\n# >>> ship mcp servers\n")
	for _, n := range names {
		s := srv[n]
		fmt.Fprintf(&b, "[mcp_servers.%s]\n", tomlStr(n))
		if s.URL != "" {
			fmt.Fprintf(&b, "url = %s\n", tomlStr(s.URL))
			if len(s.Headers) > 0 {
				fmt.Fprintf(&b, "http_headers = %s\n", tomlInline(s.Headers))
			}
		} else {
			fmt.Fprintf(&b, "command = %s\nargs = %s\n", tomlStr(s.Command), tomlArr(nonNil(s.Args)))
			if len(s.Env) > 0 {
				fmt.Fprintf(&b, "env = %s\n", tomlInline(s.Env))
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("# <<< ship mcp servers\n")
	out := []agentapi.GuestFile{file("~/.codex/config.toml", b.String(), "0600")}
	if raw, ok := auth.(string); ok {
		out = append(out, file("~/.codex/auth.json", raw, "0600"))
	} else if auth != nil {
		out = append(out, jsonFile("~/.codex/auth.json", auth, "0600"))
	}
	return out
}

func piFiles(names []string, srv map[string]mcpServer, cs CredentialSetup) []agentapi.GuestFile {
	mcp := map[string]any{}
	for _, n := range names {
		s := srv[n]
		if s.URL != "" {
			mcp[n] = map[string]any{"transport": "http", "url": s.URL, "headers": s.Headers, "lifecycle": "eager"}
		} else {
			mcp[n] = map[string]any{"transport": "stdio", "command": s.Command, "args": nonNil(s.Args), "env": s.Env, "lifecycle": "eager"}
		}
	}
	out := []agentapi.GuestFile{
		jsonFile("~/.pi/agent/mcp.json", map[string]any{"mcpServers": mcp}, ""),
		jsonFile("~/.prime/agent/settings.json", map[string]any{"mcpServers": primeMCP(names, srv)}, "0600"),
	}
	if cs.Proxy {
		// Point pi's built-in providers at the proxy (the env carries the token as the key).
		prov := map[string]any{}
		for _, p := range []struct{ name, route, kind string }{
			{"anthropic", "anthropic", credentials.AnthropicAPIKey}, {"openai", "openai", credentials.OpenAIAPIKey},
			{"openrouter", "openrouter", credentials.OpenRouterAPIKey}, {"mistral", "mistral", credentials.MistralAPIKey},
			{"xai", "xai", credentials.XAIAPIKey}, {"opencode", "opencode", credentials.OpenCodeAPIKey},
			{"deepseek", "deepseek", credentials.DeepSeekAPIKey},
		} {
			if cs.has(p.kind) {
				prov[p.name] = map[string]any{"baseUrl": cs.proxyURL(p.route)}
			}
		}
		if len(prov) > 0 {
			out = append(out, jsonFile("~/.pi/agent/models.json", map[string]any{"providers": prov}, ""),
				jsonFile("~/.prime/agent/models.json", map[string]any{"providers": prov}, ""))
		}
	}
	return out
}

// primeMCP is Prime Agent's settings.json format: {"type":"stdio","command","args"} or
// {"type":"http","url","headers"}. Its env values must name a parent variable
// ({"K":{"env":"SRC"}}), so literal env goes in through an `env K=V cmd ...` wrapper.
func primeMCP(names []string, srv map[string]mcpServer) map[string]any {
	out := map[string]any{}
	for _, n := range names {
		s := srv[n]
		if s.URL != "" {
			e := map[string]any{"type": "http", "url": s.URL}
			if len(s.Headers) > 0 {
				e["headers"] = s.Headers
			}
			out[n] = e
			continue
		}
		cmd, args := s.Command, nonNil(s.Args)
		if len(s.Env) > 0 {
			keys := make([]string, 0, len(s.Env))
			for k := range s.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			wrapped := []string{}
			for _, k := range keys {
				wrapped = append(wrapped, k+"="+s.Env[k])
			}
			cmd, args = "env", append(append(wrapped, s.Command), s.Args...)
		}
		out[n] = map[string]any{"type": "stdio", "command": cmd, "args": args}
	}
	return out
}

func opencodeFile(names []string, srv map[string]mcpServer, cs CredentialSetup) agentapi.GuestFile {
	mcp := map[string]any{}
	for _, n := range names {
		s := srv[n]
		if s.URL != "" {
			mcp[n] = map[string]any{"type": "remote", "url": s.URL, "headers": s.Headers, "enabled": true}
		} else {
			mcp[n] = map[string]any{"type": "local", "command": append([]string{s.Command}, s.Args...), "environment": s.Env, "enabled": true}
		}
	}
	cfg := map[string]any{
		"$schema":    "https://opencode.ai/config.json",
		"mcp":        mcp,
		"permission": map[string]any{"edit": "allow", "bash": "allow", "webfetch": "allow"},
		// The Anthropic API rejects the schema of this tool, which OpenCode forwards unchanged.
		"tools": map[string]any{ComputerServer + "_browser_prepare": false},
	}
	if cs.Proxy {
		prov := map[string]any{}
		for _, p := range []struct{ name, route, kind string }{
			{"anthropic", "anthropic", credentials.AnthropicAPIKey}, {"openai", "openai", credentials.OpenAIAPIKey},
			{"openrouter", "openrouter", credentials.OpenRouterAPIKey}, {"mistral", "mistral", credentials.MistralAPIKey},
			{"xai", "xai", credentials.XAIAPIKey}, {"opencode", "opencode", credentials.OpenCodeAPIKey},
			{"deepseek", "deepseek", credentials.DeepSeekAPIKey},
		} {
			if !cs.has(p.kind) {
				continue
			}
			base := cs.proxyURL(p.route)
			if p.name == "anthropic" || p.name == "deepseek" {
				base += "/v1"
			}
			prov[p.name] = map[string]any{"options": map[string]any{"baseURL": base, "apiKey": cs.ProxyToken}}
		}
		if len(prov) > 0 {
			cfg["provider"] = prov
		}
	}
	return jsonFile("~/.config/opencode/opencode.json", cfg, "0600")
}

func kimiFiles(names []string, srv map[string]mcpServer, cs CredentialSetup) []agentapi.GuestFile {
	mcp := map[string]any{}
	for _, n := range names {
		s := srv[n]
		if s.URL != "" {
			mcp[n] = map[string]any{"url": s.URL, "headers": s.Headers}
		} else {
			mcp[n] = map[string]any{"command": s.Command, "args": nonNil(s.Args), "env": s.Env}
		}
	}
	out := []agentapi.GuestFile{jsonFile("~/.kimi-code/mcp.json", map[string]any{"mcpServers": mcp}, "")}
	if cs.has(credentials.KimiSubscription) { // proxy off only (withheld behind the proxy)
		out = append(out, file("~/.kimi-code/credentials/kimi-code.json", cs.Snapshot.Keys[credentials.KimiSubscription].Value, "0600"))
	}
	return out
}

func vibeFile(names []string, srv map[string]mcpServer, cs CredentialSetup) agentapi.GuestFile {
	var b strings.Builder
	b.WriteString("# Written by Ship at sandbox start.\nenable_update_checks = false\nenable_auto_update = false\n")
	if cs.Proxy && cs.has(credentials.MistralAPIKey) {
		fmt.Fprintf(&b, "\n[[providers]]\nname = \"mistral\"\napi_base = %s\napi_key_env_var = \"MISTRAL_API_KEY\"\nbackend = \"mistral\"\n", tomlStr(cs.proxyURL("mistral")))
	}
	for _, n := range names {
		s := srv[n]
		fmt.Fprintf(&b, "\n[[mcp_servers]]\nname = %s\n", tomlStr(n))
		if s.URL != "" {
			fmt.Fprintf(&b, "transport = \"streamable-http\"\nurl = %s\n", tomlStr(s.URL))
			if len(s.Headers) > 0 {
				fmt.Fprintf(&b, "auth = { type = \"static\", headers = %s }\n", tomlInline(s.Headers))
			}
		} else {
			fmt.Fprintf(&b, "transport = \"stdio\"\ncommand = %s\nargs = %s\n", tomlStr(s.Command), tomlArr(nonNil(s.Args)))
			if len(s.Env) > 0 {
				fmt.Fprintf(&b, "env = %s\n", tomlInline(s.Env))
			}
		}
	}
	return file("~/.vibe/config.toml", b.String(), "0600")
}

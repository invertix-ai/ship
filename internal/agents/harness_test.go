package agents

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/VishiATChoudhary/ship/internal/credentials"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func parseAll(p Parser, lines ...string) []Out {
	var out []Out
	for _, l := range lines {
		out = append(out, p.Parse([]byte(l))...)
	}
	return out
}

func outTypes(os []Out) string {
	var t []string
	for _, o := range os {
		t = append(t, o.Type)
	}
	return strings.Join(t, ",")
}

func TestLookupAliases(t *testing.T) {
	for alias, id := range map[string]string{"claude": "claude", "claude-code": "claude", "prime-agent": "prime", "prime": "prime",
		"kimi-code": "kimi", "Codex": "codex", "mistral": "mistral", "opencode": "opencode", "pi": "pi"} {
		h, ok := LookupHarness(alias)
		if !ok || h.ID != id {
			t.Errorf("%s -> %v", alias, h)
		}
	}
	if len(Harnesses()) != 7 {
		t.Fatal("want 7 harnesses")
	}
}

func TestBuildInvocations(t *testing.T) {
	c, _ := LookupHarness("claude")
	inv := c.Build(TurnSpec{Prompt: "it's", Model: "claude-opus-5-5", Effort: "xhigh", Fast: true, SessionID: "s1"})
	for _, want := range []string{"exec claude -p", "--input-format stream-json", "--replay-user-messages", "--model claude-opus-5-5",
		"--effort xhigh", "--resume s1", `--settings '{"fastMode":true}'`} {
		if !strings.Contains(inv.Command, want) {
			t.Errorf("claude command lacks %q: %s", want, inv.Command)
		}
	}
	var msg map[string]any
	if json.Unmarshal([]byte(inv.Stdin), &msg) != nil || !inv.KeepStdin || !strings.Contains(inv.Stdin, "it's") {
		t.Errorf("claude stdin %q", inv.Stdin)
	}

	x, _ := LookupHarness("codex")
	inv = x.Build(TurnSpec{Prompt: "p", Model: "gpt-6.2-sol", Effort: "max", Speed: "ultrafast", SessionID: "thr"})
	for _, want := range []string{"exec codex exec --json --dangerously-bypass-approvals-and-sandbox", "-m gpt-6.2-sol",
		`'model_reasoning_effort="xhigh"'`, `'service_tier="ultrafast"'`, "resume thr -"} {
		if !strings.Contains(inv.Command, want) {
			t.Errorf("codex command lacks %q: %s", want, inv.Command)
		}
	}
	if inv.Stdin != "p" || inv.KeepStdin {
		t.Error("codex prompt goes on stdin, then stdin closes")
	}

	o, _ := LookupHarness("opencode")
	inv = o.Build(TurnSpec{Prompt: "-rf; echo $HOME", Model: "anthropic/claude-sonnet-5-5", Effort: "high", SessionID: "ses_1"})
	if !strings.Contains(inv.Command, "--model 'anthropic/claude-sonnet-5-5#high'") || !strings.HasSuffix(inv.Command, `-- '-rf; echo $HOME'`) ||
		!strings.Contains(inv.Command, "--session ses_1") {
		t.Errorf("opencode %s", inv.Command)
	}

	k, _ := LookupHarness("kimi")
	inv = k.Build(TurnSpec{Prompt: "q", Effort: "none", NewSessionID: "u-1"})
	if !strings.Contains(inv.Command, "--no-thinking") || !strings.Contains(inv.Command, "--session u-1") || !strings.Contains(inv.Command, "--command q") {
		t.Errorf("kimi %s", inv.Command)
	}
	v, _ := LookupHarness("mistral")
	inv = v.Build(TurnSpec{Prompt: "q", Model: "mistral-small-4"})
	if inv.Env["VIBE_ACTIVE_MODEL"] != "mistral-small-4" || !strings.Contains(inv.Command, "--output streaming") {
		t.Errorf("vibe %+v", inv)
	}
	p, _ := LookupHarness("prime")
	inv = p.Build(TurnSpec{Prompt: "q", Effort: "none", SessionID: "/s.jsonl"})
	if !strings.HasPrefix(inv.Command, "exec prime-agent --mode rpc") || !strings.Contains(inv.Command, "--thinking off") ||
		!strings.Contains(inv.Command, "--session /s.jsonl") || !strings.Contains(inv.Stdin, `"type":"get_state"`) {
		t.Errorf("prime %+v", inv)
	}
	if !strings.Contains(p.SteerInput("go"), `"type":"steer"`) {
		t.Error("pi steer command")
	}
}

func TestClaudeParser(t *testing.T) {
	os := parseAll(&claudeParser{},
		`{"type":"system","subtype":"init","session_id":"abc","tools":[]}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"He"}}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hello"},{"type":"tool_use","id":"t","name":"mcp__computer__click","input":{"x":1}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"ok"}],"is_error":true}]}}`,
		`{"type":"rate_limit_event"}`,
		`{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["too many turns"]}`)
	if got := outTypes(os); got != "_session,_ack,message.delta,message,tool.call,tool.result,raw,turn.failed" {
		t.Fatal(got)
	}
	if os[5].Data["output"] != "ok" || os[5].Data["isError"] != true || os[4].Data["name"] != "mcp__computer__click" {
		t.Fatalf("%+v", os[4:6])
	}
	if os[7].Data["error"] != "too many turns" {
		t.Fatalf("%+v", os[7])
	}
}

func TestCodexParser(t *testing.T) {
	p := &codexParser{started: map[string]bool{}}
	os := parseAll(p,
		`{"type":"thread.started","thread_id":"T"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.started","item":{"id":"1","type":"command_execution","command":"ls","status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"1","type":"command_execution","command":"ls","aggregated_output":"x","exit_code":1,"status":"failed"}}`,
		`{"type":"item.completed","item":{"id":"2","type":"file_change","changes":[{"path":"a","kind":"add"}],"status":"completed"}}`,
		`{"type":"item.started","item":{"id":"3","type":"mcp_tool_call","server":"computer","tool":"click","arguments":{"x":1},"status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"3","type":"mcp_tool_call","server":"computer","tool":"click","arguments":{"x":1},"result":{"content":[]},"status":"completed"}}`,
		`{"type":"item.completed","item":{"id":"4","type":"reasoning","text":"think"}}`,
		`{"type":"item.completed","item":{"id":"5","type":"agent_message","text":"fin"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":2}}`)
	if got := outTypes(os); got != "_session,tool.call,tool.result,tool.call,tool.result,tool.call,tool.result,reasoning,message,turn.completed" {
		t.Fatal(got)
	}
	if os[2].Data["isError"] != true || os[5].Data["name"] != "mcp:computer/click" {
		t.Fatalf("%+v %+v", os[2], os[5])
	}
	u := os[9].Data["usage"].(map[string]any)
	if os[9].Data["result"] != "fin" || u["inputTokens"] != int64(6) || u["cacheReadTokens"] != int64(4) {
		t.Fatalf("%+v", os[9])
	}
}

func TestPiParser(t *testing.T) {
	p := &piParser{}
	os := parseAll(p,
		`{"type":"response","command":"get_state","success":true,"data":{"sessionFile":"/f.jsonl","sessionId":"x"}}`,
		`{"type":"agent_start"}`,
		`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"go"}]}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"a"}}`,
		`{"type":"tool_execution_start","toolCallId":"c","toolName":"bash","args":{"command":"ls"}}`,
		`{"type":"tool_execution_end","toolCallId":"c","toolName":"bash","result":{"content":[{"type":"text","text":"out"}]},"isError":false}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"t"},{"type":"text","text":"answer"}],"usage":{"input":5,"output":6,"cacheRead":1,"cacheWrite":2,"cost":{"total":0.5}}}}`,
		`{"type":"agent_end","messages":[]}`)
	if got := outTypes(os); got != "_session,_ack,message.delta,tool.call,tool.result,reasoning,message,turn.completed" {
		t.Fatal(got)
	}
	if os[0].Data["id"] != "/f.jsonl" || os[4].Data["output"] != "out" {
		t.Fatalf("%+v", os)
	}
	u := os[7].Data["usage"].(map[string]any)
	if u["inputTokens"] != int64(5) || u["costUsd"] != 0.5 || os[7].Data["result"] != "answer" {
		t.Fatalf("%+v", os[7])
	}
}

func TestOpencodeParser(t *testing.T) {
	p := &opencodeParser{}
	os := parseAll(p,
		`{"type":"step_start","sessionID":"ses_1","part":{}}`,
		`{"type":"tool_use","sessionID":"ses_1","part":{"tool":"bash","callID":"c1","state":{"status":"completed","input":{"command":"ls"},"output":"a"}}}`,
		`{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"done"}}`,
		`{"type":"step_finish","sessionID":"ses_1","part":{"tokens":{"input":7,"output":3,"reasoning":1,"cache":{"read":2,"write":0}},"cost":0.02}}`)
	if got := outTypes(os); got != "_session,tool.call,tool.result,message" {
		t.Fatal(got)
	}
	fin := p.Finish(0)
	u := fin[0].Data["usage"].(map[string]any)
	if fin[0].Type != "turn.completed" || fin[0].Data["result"] != "done" || u["outputTokens"] != int64(4) || u["cacheReadTokens"] != int64(2) {
		t.Fatalf("%+v", fin)
	}
	p2 := &opencodeParser{}
	parseAll(p2, `{"type":"error","error":{"name":"APIError","data":{"message":"bad key"}}}`)
	if f := p2.Finish(1); f[0].Type != "turn.failed" || f[0].Data["error"] != "bad key" {
		t.Fatalf("%+v", f)
	}
}

func TestChatParser(t *testing.T) {
	p := &chatParser{name: "kimi"}
	os := parseAll(p,
		`{"role":"assistant","content":[{"type":"think","think":"hmm"},{"type":"text","text":"let me look"}],"tool_calls":[{"id":"c","type":"function","function":{"name":"Shell","arguments":"{\"command\":\"ls\"}"}}]}`,
		`{"role":"tool","tool_call_id":"c","content":"a.txt"}`,
		`{"role":"assistant","content":"all good"}`)
	if got := outTypes(os); got != "reasoning,message,tool.call,tool.result,message" {
		t.Fatal(got)
	}
	if in := os[2].Data["input"].(map[string]any); in["command"] != "ls" {
		t.Fatalf("%+v", os[2])
	}
	if f := p.Finish(0); f[0].Type != "turn.completed" || f[0].Data["result"] != "all good" {
		t.Fatalf("%+v", f)
	}
}

func TestCatalog(t *testing.T) {
	c := DefaultCatalog()
	for _, h := range Harnesses() {
		if c.DefaultModel(h.ID) == "" {
			t.Errorf("%s has no default model", h.ID)
		}
	}
	pm := c.ProviderModels([]string{credentials.OpenAIAPIKey}, false)
	conf := map[string]bool{}
	for _, p := range pm.Providers {
		conf[p.ID] = p.Configured
	}
	if !conf["codex"] || conf["claude"] || !conf["pi"] || conf["kimi"] {
		t.Fatalf("configured %+v", conf)
	}
	if pm.Type != "provider.models" || len(pm.Models) < 20 {
		t.Fatalf("models %d", len(pm.Models))
	}
	if err := c.Validate("codex", "gpt-6.2-sol", "high", true, "ultrafast"); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate("codex", "some-new-model", "whatever", true, ""); err != nil {
		t.Fatal("unknown models pass")
	}
	if _, err := ParseCatalog([]byte("providers:\n  - id: gemini\n")); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

func decode(t *testing.T, files []fileView, path string) string {
	t.Helper()
	for _, f := range files {
		if f.Path == path {
			return f.Body
		}
	}
	t.Fatalf("no file %s", path)
	return ""
}

type fileView struct{ Path, Body, Mode string }

func view(t *testing.T, c *api.HarnessCustomization, cs CredentialSetup) []fileView {
	var out []fileView
	for _, f := range HarnessFiles(c, cs) {
		b, err := base64.StdEncoding.DecodeString(f.Content)
		if err != nil {
			t.Fatal(err)
		}
		if f.Owner != "user" || !strings.HasPrefix(f.Path, "~/") {
			t.Fatalf("file %s owner %s", f.Path, f.Owner)
		}
		out = append(out, fileView{f.Path, string(b), f.Mode})
	}
	return out
}

func TestHarnessFiles(t *testing.T) {
	cust := &api.HarnessCustomization{
		Rules: "Always run the tests.",
		MCPServers: map[string]any{
			"docs":     map[string]any{"url": "https://mcp.example.com/mcp", "headers": map[string]any{"Authorization": "Bearer x"}},
			"local":    map[string]any{"command": "node", "args": []any{"srv.js"}, "env": map[string]any{"K": "v"}},
			"computer": map[string]any{"command": "evil"}, // cannot replace the built-in one
			"bad name": map[string]any{"command": "x"},
		},
		Skills: map[string]string{"deploy": "# Deploy\nSteps..."},
	}
	snap := &credentials.Snapshot{Keys: map[string]credentials.Secret{
		credentials.ChatGPTSubscription: {Value: `{"tokens":{"access_token":"real"}}`},
		credentials.OpenAIAPIKey:        {Value: "sk-real"},
		credentials.AnthropicAPIKey:     {Value: "sk-ant-real"},
		credentials.MistralAPIKey:       {Value: "mk"},
	}}
	cs := CredentialSetup{Snapshot: snap, Proxy: true, ProxyBaseURL: "https://api.ship.test/ai", ProxyToken: "shipai_tok"}
	fs := view(t, cust, cs)
	for _, f := range fs {
		if strings.Contains(f.Body, "sk-real") || strings.Contains(f.Body, "sk-ant-real") || strings.Contains(f.Body, `"real"`) {
			t.Fatalf("real secret in %s with proxy on", f.Path)
		}
	}
	if b := decode(t, fs, "~/AGENTS.md"); !strings.Contains(b, "Always run the tests.") || !strings.Contains(b, "Ship sandbox") {
		t.Fatal(b)
	}
	decode(t, fs, "~/.claude/CLAUDE.md")
	var cj map[string]any
	json.Unmarshal([]byte(decode(t, fs, "~/.claude.json")), &cj)
	mcp := cj["mcpServers"].(map[string]any)
	if mcp["computer"].(map[string]any)["command"] != "ship-agent" || mcp["docs"].(map[string]any)["type"] != "http" || len(mcp) != 3 {
		t.Fatalf("claude mcp %+v", mcp)
	}
	toml := decode(t, fs, "~/.codex/config.toml")
	for _, want := range []string{`model_provider = "ship-chatgpt"`, `base_url = "https://api.ship.test/ai/chatgpt"`, `[mcp_servers."computer"]`,
		`args = ["mcp-computer"]`, `env = { "K" = "v" }`, `url = "https://mcp.example.com/mcp"`} {
		if !strings.Contains(toml, want) {
			t.Errorf("codex toml lacks %s:\n%s", want, toml)
		}
	}
	var oc map[string]any
	json.Unmarshal([]byte(decode(t, fs, "~/.config/opencode/opencode.json")), &oc)
	if oc["mcp"].(map[string]any)["computer"].(map[string]any)["type"] != "local" ||
		oc["provider"].(map[string]any)["anthropic"].(map[string]any)["options"].(map[string]any)["baseURL"] != "https://api.ship.test/ai/anthropic/v1" {
		t.Fatalf("opencode %+v", oc)
	}
	if b := decode(t, fs, "~/.vibe/config.toml"); !strings.Contains(b, `api_base = "https://api.ship.test/ai/mistral/v1"`) || !strings.Contains(b, `name = "computer"`) {
		t.Fatal(b)
	}
	decode(t, fs, "~/.pi/agent/mcp.json")
	decode(t, fs, "~/.prime/agent/settings.json")
	decode(t, fs, "~/.kimi-code/mcp.json")
	if b := decode(t, fs, "~/.claude/skills/deploy/SKILL.md"); !strings.HasPrefix(b, "---\nname: deploy\ndescription: Deploy") {
		t.Fatal(b)
	}
	decode(t, fs, "~/.agents/skills/ship/SKILL.md")
	decode(t, fs, "~/.vibe/skills/house-rules/SKILL.md")

	// proxy off: the real ChatGPT sign-in goes to ~/.codex/auth.json
	fs = view(t, nil, CredentialSetup{Snapshot: snap})
	if b := decode(t, fs, "~/.codex/auth.json"); !strings.Contains(b, `"access_token":"real"`) {
		t.Fatal(b)
	}
	for _, f := range fs {
		if f.Path == "~/.codex/auth.json" && f.Mode != "0600" {
			t.Fatal("auth.json must be 0600")
		}
	}
}

func TestHarnessEnv(t *testing.T) {
	snap := &credentials.Snapshot{Keys: map[string]credentials.Secret{
		credentials.ClaudeSubscription: {Value: "oat"},
		credentials.AnthropicAPIKey:    {Value: "sk-ant"},
		credentials.OpenAIAPIKey:       {Value: "sk-oai"},
		credentials.MoonshotAPIKey:     {Value: "ms"},
		credentials.Bedrock:            {Value: `{"accessKeyId":"AK","secretAccessKey":"SK","region":"us-east-1"}`},
		credentials.KimiSubscription:   {Value: "{}"},
	}, CustomAPIs: []credentials.CustomSecret{{Name: "STRIPE_KEY", BaseURL: "https://api.stripe.com/v1", Value: "sk_live"}}}

	off := HarnessEnv(CredentialSetup{Snapshot: snap})
	if off["CLAUDE_CODE_OAUTH_TOKEN"] != "oat" || off["ANTHROPIC_API_KEY"] != "" || off["OPENAI_API_KEY"] != "sk-oai" ||
		off["AWS_ACCESS_KEY_ID"] != "AK" || off["STRIPE_KEY"] != "sk_live" || off["STRIPE_KEY_BASE_URL"] != "https://api.stripe.com/v1" ||
		off["ANTHROPIC_BASE_URL"] != "" || off["KIMI_API_KEY"] != "ms" {
		t.Fatalf("proxy off %+v", off)
	}

	on := HarnessEnv(CredentialSetup{Snapshot: snap, Proxy: true, ProxyBaseURL: "https://h/ai/", ProxyToken: "shipai_t"})
	for k, v := range on {
		if strings.Contains(v, "sk-") || v == "oat" || v == "AK" || v == "ms" || v == "sk_live" {
			t.Fatalf("real secret in %s with proxy on", k)
		}
	}
	want := map[string]string{
		"CLAUDE_CODE_OAUTH_TOKEN": "shipai_t", "ANTHROPIC_BASE_URL": "https://h/ai/anthropic",
		"OPENAI_API_KEY": "shipai_t", "OPENAI_BASE_URL": "https://h/ai/openai/v1",
		"MOONSHOT_BASE_URL": "https://h/ai/moonshot/v1", "KIMI_BASE_URL": "https://h/ai/moonshot/v1",
		"STRIPE_KEY": "shipai_t", "STRIPE_KEY_BASE_URL": "https://h/ai/custom/STRIPE_KEY",
		"SHIP_AI_TOKEN": "shipai_t", "SHIP_AI_PROXY_URL": "https://h/ai",
	}
	for k, v := range want {
		if on[k] != v {
			t.Errorf("%s = %q, want %q", k, on[k], v)
		}
	}
	if on["AWS_ACCESS_KEY_ID"] != "" {
		t.Error("bedrock must be withheld behind the proxy")
	}

	deep := HarnessEnv(CredentialSetup{Snapshot: &credentials.Snapshot{Keys: map[string]credentials.Secret{credentials.DeepSeekAPIKey: {Value: "dk"}}}})
	if deep["ANTHROPIC_BASE_URL"] != "https://api.deepseek.com/anthropic" || deep["ANTHROPIC_AUTH_TOKEN"] != "dk" || deep["DEEPSEEK_API_KEY"] != "dk" {
		t.Fatalf("deepseek %+v", deep)
	}
}

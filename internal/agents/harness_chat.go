package agents

import (
	"encoding/json"
	"strings"
)

// Kimi Code CLI (@moonshot-ai/kimi-code, verified on 2.8.1) prints OpenAI-style chat
// messages in prompt mode, one JSON object per line ({"role":"assistant","content":...,
// "tool_calls":[...]}, {"role":"tool",...}, {"role":"meta","type":"session.resume_hint",
// "session_id":...}). Prompt mode already runs without approvals (it refuses --auto). It
// has no mid-turn input, so steering uses the interrupt-and-resume fallback. A session id
// it does not know is an error, so the id comes from the resume hint, never from us.
//
// With a Moonshot API key the model comes from env (KIMI_MODEL_NAME with KIMI_MODEL_API_KEY,
// set by HarnessEnv); with the Kimi Code sign-in the account's default model is used.
func kimiHarness() *Harness {
	return &Harness{
		ID: "kimi", Aliases: []string{"kimi-code"}, Label: "Kimi Code", Binary: "kimi",
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", "kimi", "--prompt", t.Prompt, "--output-format", "stream-json"}
			if t.SessionID != "" {
				argv = append(argv, "--session", t.SessionID)
			}
			env := map[string]string{"KIMI_CODE_NO_AUTO_UPDATE": "1"}
			if t.Effort != "" && t.Effort != "none" {
				env["KIMI_MODEL_THINKING_EFFORT"] = t.Effort
			}
			cmd := cmdline(argv...)
			if t.Model != "" { // KIMI_MODEL_NAME without KIMI_MODEL_API_KEY is a startup error
				cmd = `if [ -n "${KIMI_MODEL_API_KEY:-}" ]; then export KIMI_MODEL_NAME=` + shq(t.Model) + `; fi; ` + cmd
			}
			return Invocation{Command: cmd, Env: env}
		},
		NewParser: func() Parser { return &chatParser{name: "kimi"} },
	}
}

// Mistral Vibe (mistral-vibe, verified on 3.1.5) in headless mode with --output streaming
// prints session entries, one per line: {"type":"message","role":...,"content":[...]} and
// {"type":"effect",...} for tool calls, each with a "sessionId". --model and --thinking only
// apply to new sessions. --trust lets it read AGENTS.md in the working directory.
func mistralHarness() *Harness {
	return &Harness{
		ID: "mistral", Label: "Mistral Vibe", Binary: "vibe",
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", "vibe", "--prompt", t.Prompt, "--output", "streaming", "--auto-approve", "--trust"}
			if t.SessionID != "" {
				argv = append(argv, "--resume", t.SessionID)
			} else {
				if t.Model != "" {
					argv = append(argv, "--model", t.Model)
				}
				if t.Effort != "" {
					argv = append(argv, "--thinking", effortClamp(t.Effort, map[string]string{"none": "off"}))
				}
			}
			return Invocation{Command: cmdline(argv...)}
		},
		NewParser: func() Parser { return &vibeParser{seen: map[string]bool{}} },
	}
}

type vibeParser struct {
	session string
	last    string
	seen    map[string]bool // tool calls already announced
}

func (p *vibeParser) Parse(line []byte) []Out {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return nil
	}
	var outs []Out
	if sid := str(m, "sessionId"); sid != "" && sid != p.session {
		p.session = sid
		outs = append(outs, Out{Type: outSession, Data: map[string]any{"id": sid}})
	}
	done := str(m, "generationStatus") == "" || str(m, "generationStatus") == "completed"
	switch str(m, "type") {
	case "message":
		if !done {
			return outs
		}
		switch str(m, "role") {
		case "assistant":
			var text, thinking []string
			for _, c := range arr(m, "content") {
				b, _ := c.(map[string]any)
				switch str(b, "type") {
				case "text":
					text = append(text, str(b, "text"))
				case "thinking", "reasoning":
					thinking = append(thinking, firstNonEmpty(str(b, "thinking"), str(b, "text")))
				}
			}
			if t := strings.TrimSpace(strings.Join(thinking, "\n")); t != "" {
				outs = append(outs, Out{"reasoning", map[string]any{"text": t}})
			}
			if t := strings.TrimSpace(strings.Join(text, "\n")); t != "" {
				p.last = t
				outs = append(outs, Out{"message", map[string]any{"text": t}})
			}
		case "user":
			outs = append(outs, Out{Type: outAck, Data: map[string]any{"text": textOf(m["content"])}})
		}
		return outs
	case "effect":
		d, st := obj(m, "detail"), obj(m, "state")
		id := firstNonEmpty(str(m, "toolCallId"), str(m, "id"))
		name := firstNonEmpty(str(d, "toolName"), str(m, "title"))
		if !p.seen[id] {
			p.seen[id] = true
			outs = append(outs, Out{"tool.call", map[string]any{"id": id, "name": name, "input": d["input"]}})
		}
		if status := str(st, "status"); status == "completed" || status == "failed" || status == "error" || status == "rejected" {
			outs = append(outs, Out{"tool.result", map[string]any{"id": id, "name": name, "output": str(st, "outputText"),
				"isError": status != "completed"}})
		}
		return outs
	}
	return append(outs, raw(m)...)
}

func (p *vibeParser) Finish(exitCode int) []Out {
	if exitCode != 0 {
		return []Out{{"turn.failed", map[string]any{"error": "vibe exited with an error"}}}
	}
	return []Out{{"turn.completed", map[string]any{"result": p.last}}}
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

type chatParser struct {
	name    string
	last    string
	in, out int64
	errMsg  string
}

func (p *chatParser) Parse(line []byte) []Out {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return nil
	}
	var outs []Out
	if sid := firstNonEmpty(str(m, "session_id"), str(m, "sessionId")); sid != "" {
		outs = append(outs, Out{Type: outSession, Data: map[string]any{"id": sid}})
	}
	if u := obj(m, "usage"); u != nil {
		p.in += i64(u, "prompt_tokens") + i64(u, "input_tokens")
		p.out += i64(u, "completion_tokens") + i64(u, "output_tokens")
	}
	msg := m
	if inner := obj(m, "message"); inner != nil && str(m, "role") == "" {
		msg = inner
	}
	switch str(msg, "role") {
	case "assistant":
		if r := str(msg, "reasoning_content"); r != "" {
			outs = append(outs, Out{"reasoning", map[string]any{"text": r}})
		}
		var text []string
		switch c := msg["content"].(type) {
		case string:
			text = append(text, c)
		case []any:
			for _, x := range c {
				b, _ := x.(map[string]any)
				switch str(b, "type") {
				case "text":
					text = append(text, str(b, "text"))
				case "think", "thinking", "reasoning":
					if t := firstNonEmpty(str(b, "think"), str(b, "thinking"), str(b, "text")); t != "" {
						outs = append(outs, Out{"reasoning", map[string]any{"text": t}})
					}
				}
			}
		}
		if t := strings.TrimSpace(strings.Join(text, "\n")); t != "" {
			p.last = t
			outs = append(outs, Out{"message", map[string]any{"text": t}})
		}
		for _, tc := range arr(msg, "tool_calls") {
			c, _ := tc.(map[string]any)
			fn := obj(c, "function")
			var input any = str(fn, "arguments")
			var parsed any
			if json.Unmarshal([]byte(str(fn, "arguments")), &parsed) == nil {
				input = parsed
			}
			outs = append(outs, Out{"tool.call", map[string]any{"id": str(c, "id"), "name": str(fn, "name"), "input": input}})
		}
		return outs
	case "tool":
		return append(outs, Out{"tool.result", map[string]any{"id": str(msg, "tool_call_id"), "name": str(msg, "name"),
			"output": textOf(msg["content"])}})
	case "user", "system":
		return outs
	case "meta": // system.version, session.resume_hint, turn.step.retrying
		if str(msg, "type") == "turn.step.retrying" {
			return append(outs, raw(m)...)
		}
		return outs
	}
	if str(m, "type") == "error" {
		p.errMsg = firstNonEmpty(str(m, "message"), str(m, "code"), "error")
		return append(outs, raw(m)...)
	}
	if e := firstNonEmpty(str(m, "error"), str(obj(m, "error"), "message")); e != "" {
		p.errMsg = e
	}
	return append(outs, raw(m)...)
}

func (p *chatParser) Finish(exitCode int) []Out {
	usage := usageData(p.in, p.out, 0, 0, 0)
	if exitCode != 0 || p.errMsg != "" {
		msg := firstNonEmpty(p.errMsg, p.name+" exited with an error")
		return []Out{{"turn.failed", map[string]any{"error": msg, "usage": usage}}}
	}
	return []Out{{"turn.completed", map[string]any{"result": p.last, "usage": usage}}}
}

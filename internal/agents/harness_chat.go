package agents

import (
	"encoding/json"
	"strings"
)

// Kimi Code CLI and Mistral Vibe print OpenAI-style chat messages, one JSON object per line
// ({"role":"assistant","content":...,"tool_calls":[...]}, {"role":"tool",...}). Neither has
// mid-turn input, so steering uses the interrupt-and-resume fallback.

func kimiHarness() *Harness {
	return &Harness{
		ID: "kimi", Aliases: []string{"kimi-code"}, Label: "Kimi Code", Binary: "kimi", ChosenSession: true,
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", "kimi", "--print", "--output-format", "stream-json", "--mcp-config-file", "/home/user/.kimi-code/mcp.json"}
			if t.Model != "" {
				argv = append(argv, "--model", t.Model)
			}
			switch t.Effort {
			case "":
			case "none":
				argv = append(argv, "--no-thinking")
			default:
				argv = append(argv, "--thinking")
			}
			if sid := firstNonEmpty(t.SessionID, t.NewSessionID); sid != "" {
				argv = append(argv, "--session", sid)
			}
			argv = append(argv, "--command", t.Prompt)
			return Invocation{Command: cmdline(argv...)}
		},
		NewParser: func() Parser { return &chatParser{name: "kimi"} },
	}
}

func mistralHarness() *Harness {
	return &Harness{
		ID: "mistral", Label: "Mistral Vibe", Binary: "vibe",
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", "vibe", "--prompt", t.Prompt, "--output", "streaming", "--auto-approve"}
			if t.SessionID != "" {
				argv = append(argv, "--resume", t.SessionID)
			}
			env := map[string]string{}
			if t.Model != "" {
				env["VIBE_ACTIVE_MODEL"] = t.Model
			}
			return Invocation{Command: cmdline(argv...), Env: env}
		},
		NewParser: func() Parser { return &chatParser{name: "vibe"} },
	}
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

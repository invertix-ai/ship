package agents

import "encoding/json"

// OpenCode: `opencode run --format json`, one process per turn, prompt as the message
// argument. It has no mid-turn input, so steering uses the interrupt-and-resume fallback.
// The run emits no final event, so the parser finishes the turn at process exit.
func opencodeHarness() *Harness {
	return &Harness{
		ID: "opencode", Label: "OpenCode", Binary: "opencode",
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", "opencode", "run", "--format", "json", "--auto", "--thinking", "--standalone"}
			if t.Model != "" {
				m := t.Model
				if t.Effort != "" && t.Effort != "none" {
					m += "#" + t.Effort // provider/model#variant
				}
				argv = append(argv, "--model", m)
			}
			if t.SessionID != "" {
				argv = append(argv, "--session", t.SessionID)
			}
			argv = append(argv, "--", t.Prompt)
			return Invocation{Command: cmdline(argv...)}
		},
		NewParser: func() Parser { return &opencodeParser{} },
	}
}

type opencodeParser struct {
	session         string
	in, out, cr, cw int64
	cost            float64
	last            string
	errMsg          string
}

func (p *opencodeParser) Parse(line []byte) []Out {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return nil
	}
	var outs []Out
	if sid := str(m, "sessionID"); sid != "" && sid != p.session {
		p.session = sid
		outs = append(outs, Out{Type: outSession, Data: map[string]any{"id": sid}})
	}
	part := obj(m, "part")
	switch str(m, "type") {
	case "text":
		if t := str(part, "text"); t != "" {
			p.last = t
			outs = append(outs, Out{"message", map[string]any{"text": t}})
		}
	case "reasoning":
		if t := str(part, "text"); t != "" {
			outs = append(outs, Out{"reasoning", map[string]any{"text": t}})
		}
	case "tool_use":
		st := obj(part, "state")
		id := str(part, "callID")
		outs = append(outs, Out{"tool.call", map[string]any{"id": id, "name": str(part, "tool"), "input": st["input"]}})
		if s := str(st, "status"); s == "completed" || s == "error" {
			res := map[string]any{"id": id, "name": str(part, "tool"), "output": st["output"], "isError": s == "error"}
			if e := st["error"]; e != nil {
				res["error"] = e
			}
			outs = append(outs, Out{"tool.result", res})
		}
	case "step_start":
	case "step_finish":
		tk := obj(part, "tokens")
		p.in += i64(tk, "input")
		p.out += i64(tk, "output") + i64(tk, "reasoning")
		p.cr += i64(obj(tk, "cache"), "read")
		p.cw += i64(obj(tk, "cache"), "write")
		if c, ok := part["cost"].(float64); ok {
			p.cost += c
		}
	case "error":
		e := obj(m, "error")
		p.errMsg = str(obj(e, "data"), "message")
		if p.errMsg == "" {
			p.errMsg = str(e, "name")
		}
		outs = append(outs, Out{"raw", m})
	default:
		outs = append(outs, raw(m)...)
	}
	return outs
}

func (p *opencodeParser) Finish(exitCode int) []Out {
	usage := usageData(p.in, p.out, p.cr, p.cw, p.cost)
	if p.errMsg != "" || exitCode != 0 {
		msg := p.errMsg
		if msg == "" {
			msg = "opencode exited with an error"
		}
		return []Out{{"turn.failed", map[string]any{"error": msg, "usage": usage}}}
	}
	return []Out{{"turn.completed", map[string]any{"result": p.last, "usage": usage}}}
}

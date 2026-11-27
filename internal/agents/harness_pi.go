package agents

import (
	"encoding/json"
	"strings"
)

// pi (and Prime Agent, a pi derivative with the same protocol) in RPC mode: JSON commands
// on stdin ({"type":"prompt"}, {"type":"steer"}, {"type":"get_state"}), JSON events on
// stdout. A steer is native: pi delivers it at the next model call of the turn. The process
// stays up until stdin closes.
func piHarness(id string, al []string, label, binary string) *Harness {
	return &Harness{
		ID: id, Aliases: al, Label: label, Binary: binary,
		NativeSteer: true, CloseOnDone: true,
		SteerInput: func(text string) string { return piCmd(map[string]any{"type": "steer", "message": text}) },
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", binary, "--mode", "rpc"}
			if t.Model != "" {
				if prov, model, ok := strings.Cut(t.Model, "/"); ok {
					argv = append(argv, "--provider", prov, "--model", model)
				} else {
					argv = append(argv, "--model", t.Model)
				}
			}
			if t.Effort != "" {
				argv = append(argv, "--thinking", effortClamp(t.Effort, map[string]string{"none": "off", "max": "xhigh"}))
			}
			if t.SessionID != "" {
				argv = append(argv, "--session", t.SessionID)
			}
			stdin := piCmd(map[string]any{"type": "prompt", "message": t.Prompt}) + piCmd(map[string]any{"type": "get_state"})
			return Invocation{Command: cmdline(argv...), Stdin: stdin, KeepStdin: true}
		},
		NewParser: func() Parser { return &piParser{} },
	}
}

func piCmd(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

type piParser struct {
	in, out, cr, cw int64
	cost            float64
	last            string
	errMsg          string
}

func (p *piParser) Parse(line []byte) []Out {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return nil
	}
	switch str(m, "type") {
	case "response":
		ok, _ := m["success"].(bool)
		if !ok {
			return []Out{{"turn.failed", map[string]any{"error": str(m, "error")}}}
		}
		if str(m, "command") == "get_state" {
			d := obj(m, "data")
			id := str(d, "sessionFile")
			if id == "" {
				id = str(d, "sessionId")
			}
			if id != "" {
				return []Out{{Type: outSession, Data: map[string]any{"id": id}}}
			}
		}
		return nil
	case "message_update":
		ev := obj(m, "assistantMessageEvent")
		if str(ev, "type") == "text_delta" {
			return []Out{{"message.delta", map[string]any{"text": str(ev, "delta")}}}
		}
		return nil
	case "message_end":
		msg := obj(m, "message")
		switch str(msg, "role") {
		case "user":
			return []Out{{Type: outAck, Data: map[string]any{"text": textOf(msg["content"])}}}
		case "assistant":
		default:
			return nil
		}
		var outs []Out
		var text []string
		for _, c := range arr(msg, "content") {
			b, _ := c.(map[string]any)
			switch str(b, "type") {
			case "text":
				text = append(text, str(b, "text"))
			case "thinking":
				if t := str(b, "thinking"); t != "" {
					outs = append(outs, Out{"reasoning", map[string]any{"text": t}})
				}
			}
		}
		if t := strings.Join(text, "\n"); t != "" {
			p.last = t
			outs = append(outs, Out{"message", map[string]any{"text": t}})
		}
		if u := obj(msg, "usage"); u != nil {
			p.in += i64(u, "input")
			p.out += i64(u, "output")
			p.cr += i64(u, "cacheRead")
			p.cw += i64(u, "cacheWrite")
			if c, ok := obj(u, "cost")["total"].(float64); ok {
				p.cost += c
			}
		}
		if sr := str(msg, "stopReason"); sr == "error" {
			p.errMsg = str(msg, "errorMessage")
		}
		return outs
	case "tool_execution_start":
		return []Out{{"tool.call", map[string]any{"id": str(m, "toolCallId"), "name": str(m, "toolName"), "input": m["args"]}}}
	case "tool_execution_end":
		isErr, _ := m["isError"].(bool)
		return []Out{{"tool.result", map[string]any{"id": str(m, "toolCallId"), "name": str(m, "toolName"),
			"output": textOf(m["result"]), "isError": isErr}}}
	case "agent_end":
		usage := usageData(p.in, p.out, p.cr, p.cw, p.cost)
		if p.errMsg != "" {
			return []Out{{"turn.failed", map[string]any{"error": p.errMsg, "usage": usage}}}
		}
		return []Out{{"turn.completed", map[string]any{"result": p.last, "usage": usage}}}
	case "agent_start", "turn_start", "turn_end", "message_start", "tool_execution_update", "auto_compaction_start",
		"auto_compaction_end", "auto_retry_start", "auto_retry_end", "queue_update":
		return nil
	}
	return raw(m)
}

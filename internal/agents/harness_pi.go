package agents

import (
	"encoding/json"
	"strings"
)

// pi (@earendil-works/pi-coding-agent, verified on 0.73/1.x) and Prime Agent
// (PrimeIntellect-ai/prime-agent, verified on 0.10.5) share the same RPC protocol: JSON
// commands on stdin ({"type":"prompt"}, {"type":"steer"}, {"type":"get_state"}), JSON events
// on stdout. A steer is native: it is delivered at the next model call of the turn. The
// process exits when stdin closes. They differ in flags: pi resumes with --session <file|id>,
// Prime Agent with --resume <file|id>; Prime Agent also accepts --thinking max.
type piFlavor struct {
	id, label, binary string
	aliases           []string
	resumeFlag        string
	efforts           map[string]string
	env               map[string]string
}

var (
	piFlavorPi    = piFlavor{id: "pi", label: "pi", binary: "pi", resumeFlag: "--session", efforts: map[string]string{"none": "off", "max": "xhigh"}}
	piFlavorPrime = piFlavor{id: "prime", label: "Prime Agent", binary: "prime-agent", aliases: []string{"prime-agent"}, resumeFlag: "--resume",
		efforts: map[string]string{"none": "off"}, env: map[string]string{"PRIME_AGENT_TELEMETRY": "0"}}
)

func piHarness(f piFlavor) *Harness {
	return &Harness{
		ID: f.id, Aliases: f.aliases, Label: f.label, Binary: f.binary,
		NativeSteer: true, CloseOnDone: true,
		SteerInput: func(text string) string { return piCmd(map[string]any{"type": "steer", "message": text}) },
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", f.binary, "--mode", "rpc"}
			if t.Model != "" {
				if prov, model, ok := strings.Cut(t.Model, "/"); ok {
					argv = append(argv, "--provider", prov, "--model", model)
				} else {
					argv = append(argv, "--model", t.Model)
				}
			}
			if t.Effort != "" {
				argv = append(argv, "--thinking", effortClamp(t.Effort, f.efforts))
			}
			if t.SessionID != "" {
				argv = append(argv, f.resumeFlag, t.SessionID)
			}
			stdin := piCmd(map[string]any{"type": "prompt", "message": t.Prompt}) + piCmd(map[string]any{"type": "get_state"})
			env := map[string]string{}
			for k, v := range f.env {
				env[k] = v
			}
			return Invocation{Command: cmdline(argv...), Env: env, Stdin: stdin, KeepStdin: true}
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
	case "extension_ui_request":
		// Dialogs block until answered; nobody is there in a sandbox, so cancel them.
		// Fire-and-forget UI methods (notify, setStatus, ...) need no answer.
		switch str(m, "method") {
		case "select", "confirm", "input", "editor":
			return []Out{{Type: outReply, Data: map[string]any{"stdin": piCmd(map[string]any{
				"type": "extension_ui_response", "id": str(m, "id"), "cancelled": true})}}}
		}
		return nil
	case "agent_start", "turn_start", "turn_end", "message_start", "tool_execution_update", "queue_update",
		"compaction_start", "compaction_end", "auto_compaction_start", "auto_compaction_end", "auto_retry_start", "auto_retry_end":
		return nil
	}
	return raw(m)
}

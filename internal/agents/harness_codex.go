package agents

import "encoding/json"

// Codex in exec mode: one process per turn, prompt on stdin, JSONL events on stdout.
// codex exec has no mid-turn input, so steering uses the interrupt-and-resume fallback.
func codexHarness() *Harness {
	return &Harness{
		ID: "codex", Label: "OpenAI Codex", Binary: "codex",
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", "codex", "exec", "--json", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check"}
			if t.Model != "" {
				argv = append(argv, "-m", t.Model)
			}
			if t.Effort != "" {
				argv = append(argv, "-c", `model_reasoning_effort="`+effortClamp(t.Effort, map[string]string{"none": "minimal", "max": "xhigh"})+`"`)
			}
			switch {
			case t.Speed == "ultrafast":
				argv = append(argv, "-c", `service_tier="ultrafast"`)
			case t.Fast || t.Speed == "fast":
				argv = append(argv, "-c", `service_tier="fast"`)
			}
			if t.SessionID != "" {
				argv = append(argv, "resume", t.SessionID)
			}
			argv = append(argv, "-")
			return Invocation{Command: cmdline(argv...), Stdin: t.Prompt}
		},
		NewParser: func() Parser { return &codexParser{started: map[string]bool{}} },
	}
}

type codexParser struct {
	started map[string]bool
	last    string
}

func (p *codexParser) Parse(line []byte) []Out {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return nil
	}
	switch str(m, "type") {
	case "thread.started":
		return []Out{{Type: outSession, Data: map[string]any{"id": str(m, "thread_id")}}}
	case "turn.started":
		return nil
	case "item.started", "item.updated":
		it := obj(m, "item")
		if str(m, "type") == "item.updated" || p.started[str(it, "id")] {
			return nil
		}
		if c := codexCall(it); c != nil {
			p.started[str(it, "id")] = true
			return []Out{*c}
		}
		return nil
	case "item.completed":
		it := obj(m, "item")
		id := str(it, "id")
		switch str(it, "type") {
		case "agent_message":
			p.last = str(it, "text")
			return []Out{{"message", map[string]any{"text": p.last}}}
		case "reasoning":
			return []Out{{"reasoning", map[string]any{"text": str(it, "text")}}}
		case "error":
			return []Out{{"raw", m}}
		}
		var outs []Out
		if !p.started[id] {
			if c := codexCall(it); c != nil {
				outs = append(outs, *c)
			}
		}
		res := map[string]any{"id": id, "name": codexToolName(it)}
		switch str(it, "type") {
		case "command_execution":
			res["output"] = str(it, "aggregated_output")
			res["exitCode"] = it["exit_code"]
			code, _ := it["exit_code"].(float64)
			res["isError"] = code != 0 || str(it, "status") == "failed"
		case "file_change":
			res["output"] = it["changes"]
			res["isError"] = str(it, "status") == "failed"
		case "mcp_tool_call":
			res["output"] = it["result"]
			if e := it["error"]; e != nil {
				res["error"] = e
				res["isError"] = true
			} else {
				res["isError"] = str(it, "status") == "failed"
			}
		case "web_search":
			res["output"] = it["action"]
		default:
			return append(outs, Out{"raw", m})
		}
		return append(outs, Out{"tool.result", res})
	case "turn.completed":
		u := obj(m, "usage")
		cached := i64(u, "cached_input_tokens")
		return []Out{{"turn.completed", map[string]any{"result": p.last,
			"usage": usageData(i64(u, "input_tokens")-cached, i64(u, "output_tokens"), cached, 0, 0)}}}
	case "turn.failed":
		return []Out{{"turn.failed", map[string]any{"error": str(obj(m, "error"), "message")}}}
	}
	return raw(m)
}

func codexToolName(it map[string]any) string {
	switch str(it, "type") {
	case "command_execution":
		return "shell"
	case "file_change":
		return "apply_patch"
	case "mcp_tool_call":
		return "mcp:" + str(it, "server") + "/" + str(it, "tool")
	case "web_search":
		return "web_search"
	}
	return str(it, "type")
}

func codexCall(it map[string]any) *Out {
	var input any
	switch str(it, "type") {
	case "command_execution":
		input = map[string]any{"command": it["command"]}
	case "file_change":
		input = map[string]any{"changes": it["changes"]}
	case "mcp_tool_call":
		input = it["arguments"]
	case "web_search":
		input = map[string]any{"query": it["query"]}
	default:
		return nil
	}
	return &Out{"tool.call", map[string]any{"id": str(it, "id"), "name": codexToolName(it), "input": input}}
}

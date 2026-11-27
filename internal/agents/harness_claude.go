package agents

import (
	"encoding/json"
	"strings"
)

// Claude Code in print mode with stream-json on both sides. stdin stays open: the prompt is
// the first user message, a steer is another user message written mid-turn (native), and
// --replay-user-messages echoes each message once Claude takes it in (our ack). Claude keeps
// running until stdin closes, so the service closes stdin when the turn is done.
func claudeHarness() *Harness {
	return &Harness{
		ID: "claude", Aliases: []string{"claude-code"}, Label: "Claude Code", Binary: "claude",
		NativeSteer: true, CloseOnDone: true, ChosenSession: true,
		SteerInput: claudeUserMessage,
		Build: func(t TurnSpec) Invocation {
			argv := []string{"exec", "claude", "-p", "--output-format", "stream-json", "--input-format", "stream-json",
				"--verbose", "--replay-user-messages", "--dangerously-skip-permissions"}
			if t.Model != "" {
				argv = append(argv, "--model", t.Model)
			}
			env := map[string]string{"IS_SANDBOX": "1"}
			switch t.Effort {
			case "":
			case "none":
				env["MAX_THINKING_TOKENS"] = "0"
			default: // low, medium, high, xhigh, max
				argv = append(argv, "--effort", t.Effort)
			}
			if t.Fast || t.Speed == "fast" {
				argv = append(argv, "--settings", `{"fastMode":true}`)
			}
			if t.SessionID != "" {
				argv = append(argv, "--resume", t.SessionID)
			} else if t.NewSessionID != "" {
				argv = append(argv, "--session-id", t.NewSessionID)
			}
			return Invocation{Command: cmdline(argv...), Env: env, Stdin: claudeUserMessage(t.Prompt), KeepStdin: true}
		},
		NewParser: func() Parser { return &claudeParser{} },
	}
}

func claudeUserMessage(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{
		"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}}})
	return string(b) + "\n"
}

type claudeParser struct{}

func (p *claudeParser) Parse(line []byte) []Out {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return nil
	}
	var outs []Out
	switch str(m, "type") {
	case "system":
		if str(m, "subtype") == "init" && str(m, "session_id") != "" {
			return []Out{{Type: outSession, Data: map[string]any{"id": str(m, "session_id")}}}
		}
		return raw(m)
	case "assistant":
		msg := obj(m, "message")
		for _, c := range arr(msg, "content") {
			b, _ := c.(map[string]any)
			switch str(b, "type") {
			case "text":
				if t := str(b, "text"); t != "" {
					outs = append(outs, Out{"message", map[string]any{"text": t}})
				}
			case "thinking":
				if t := str(b, "thinking"); t != "" {
					outs = append(outs, Out{"reasoning", map[string]any{"text": t}})
				}
			case "tool_use", "server_tool_use", "mcp_tool_use":
				outs = append(outs, Out{"tool.call", map[string]any{"id": str(b, "id"), "name": str(b, "name"), "input": b["input"]}})
			}
		}
		return outs
	case "user":
		msg := obj(m, "message")
		content := msg["content"]
		if s, ok := content.(string); ok { // replayed user message as a plain string
			return []Out{{Type: outAck, Data: map[string]any{"text": s}}}
		}
		replay := false
		for _, c := range arr(msg, "content") {
			b, _ := c.(map[string]any)
			switch str(b, "type") {
			case "tool_result":
				isErr, _ := b["is_error"].(bool)
				outs = append(outs, Out{"tool.result", map[string]any{"id": str(b, "tool_use_id"), "output": textOf(b["content"]), "isError": isErr}})
			case "text":
				replay = true
			}
		}
		if replay {
			outs = append(outs, Out{Type: outAck, Data: map[string]any{"text": textOf(content)}})
		}
		return outs
	case "stream_event":
		ev := obj(m, "event")
		if str(ev, "type") == "content_block_delta" {
			d := obj(ev, "delta")
			if str(d, "type") == "text_delta" {
				return []Out{{"message.delta", map[string]any{"text": str(d, "text")}}}
			}
		}
		return nil
	case "result":
		u := obj(m, "usage")
		cost, _ := m["total_cost_usd"].(float64)
		usage := usageData(i64(u, "input_tokens"), i64(u, "output_tokens"), i64(u, "cache_read_input_tokens"), i64(u, "cache_creation_input_tokens"), cost)
		isErr, _ := m["is_error"].(bool)
		if isErr || (str(m, "subtype") != "" && str(m, "subtype") != "success") {
			msg := str(m, "result")
			if msg == "" {
				var errs []string
				for _, e := range arr(m, "errors") {
					errs = append(errs, textOf(e))
				}
				msg = strings.Join(errs, "; ")
			}
			if msg == "" {
				msg = str(m, "subtype")
			}
			return []Out{{"turn.failed", map[string]any{"error": msg, "usage": usage}}}
		}
		return []Out{{"turn.completed", map[string]any{"result": str(m, "result"), "usage": usage,
			"numTurns": m["num_turns"], "durationMs": m["duration_ms"]}}}
	}
	return raw(m)
}

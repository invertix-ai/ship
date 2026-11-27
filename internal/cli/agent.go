package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

// agentEvent is a JSON line of `ship prompt` / `ship events`: the event with "event":"agent".
type agentEvent struct {
	Kind string `json:"event"`
	api.Event
}

// splitIDAndText reads `[id] text`: with two args the first is the id.
func (a *App) splitIDAndText(args []string) (string, string, error) {
	if len(args) >= 2 {
		id, err := a.sandboxID(args[0])
		return id, strings.Join(args[1:], " "), err
	}
	id, err := a.sandboxID("")
	return id, first(args), err
}

// conversation resolves "current" to the last conversation prompted on this computer.
func (a *App) conversation(id, conv string) *string {
	if conv == "current" {
		conv = a.cfg.Conversations[id]
	}
	if conv == "" {
		return nil
	}
	return &conv
}

func (a *App) cmdPrompt() *cobra.Command {
	var provider, model, effort, conv, cwd string
	var fast, ultrafast, newConv, follow, noFollow bool
	cmd := &cobra.Command{
		Use:   "prompt [id] <prompt>",
		Short: "Give a task to the coding agent inside a sandbox and print its work live",
		Long: `Queue a prompt for an integrated coding agent (claude, codex, pi, opencode, prime, kimi,
mistral) running inside the sandbox, print its messages and tool calls as they happen, and
print the final result. The exit code is 0 when the turn finished, 1 when it failed.
Prompts continue the sandbox's current conversation unless --new or --conversation.
With --json: JSON Lines {"event":"queued",...}, {"event":"agent","type":"message",...}, then
{"event":"result","status":...,"result":...}. --no-follow returns after queued.`,
		Example: example(`ship prompt sb_f7k2q9hd "Fix the failing tests and commit"`,
			`ship prompt --provider claude --model claude-opus-5-5 "Refactor the auth module"`,
			`ship prompt sb_f7k2q9hd --provider codex --effort high --new "Investigate the flaky test"`,
			`ship prompt sb_f7k2q9hd --no-follow "Long task" && ship events sb_f7k2q9hd --follow`),
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, text, err := a.splitIDAndText(args)
			if err != nil {
				return err
			}
			if text == "-" {
				b, err := io.ReadAll(a.Stdin)
				if err != nil {
					return err
				}
				text = string(b)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if fast && ultrafast {
				return usagef("--fast and --ultrafast cannot be used together")
			}
			req := &api.PromptRequest{Provider: provider, Prompt: text, New: newConv, Cwd: cwd, ConversationID: a.conversation(id, conv)}
			if model != "" {
				req.Model = &model
			}
			if effort != "" {
				req.ReasoningEffort = &effort
			}
			if fast {
				req.Fast = &fast
			}
			if ultrafast {
				req.Speed = "ultrafast"
			}
			ctx := cmd.Context()
			p, err := c.Prompt(ctx, id, req)
			if err != nil {
				return err
			}
			if p.ConversationID != nil {
				if a.cfg.Conversations == nil {
					a.cfg.Conversations = map[string]string{}
				}
				a.cfg.Conversations[id] = *p.ConversationID
				_ = a.saveConfig()
			}
			a.out(map[string]any{"event": "queued", "id": id, "promptId": p.PromptID, "conversationId": p.ConversationID, "provider": p.Provider, "model": p.Model}, func() {
				a.info("prompt %s queued on %s (%s)\n", p.PromptID, id, firstNonEmpty(p.Provider, "default agent"))
			})
			if noFollow || !follow {
				return nil
			}
			if s, err := c.FollowEvents(ctx, id, &client.EventsOptions{Prompt: p.PromptID}); err == nil {
				for {
					ev, err := s.Next()
					if err != nil {
						break
					}
					if ev.Type == "heartbeat" || (ev.TaskID != nil && *ev.TaskID != p.PromptID) {
						continue
					}
					a.printEvent(ev, false)
					if ev.Type == "turn.completed" || ev.Type == "turn.failed" || ev.Type == "turn.interrupted" {
						break
					}
				}
				s.Close()
			}
			run, err := c.WaitPrompt(ctx, id, p.PromptID)
			if err != nil {
				return err
			}
			a.out(map[string]any{"event": "result", "id": id, "promptId": run.PromptID, "conversationId": run.ConversationID,
				"status": run.Status, "result": run.Result, "error": run.Error, "usage": run.Usage}, func() {
				if run.Result != nil {
					a.printf("\n%s\n", strings.TrimSpace(*run.Result))
				}
				if run.Error != nil {
					fmt.Fprintf(a.Stderr, "agent error: %s\n", *run.Error)
				}
				if run.Usage != nil {
					a.info("[%s] %d in / %d out tokens, $%.4f\n", run.Status, run.Usage.InputTokens, run.Usage.OutputTokens, run.Usage.CostUSD)
				}
			})
			switch run.Status {
			case "finished":
				return nil
			case "interrupted":
				return exitWith(130)
			}
			return exitWith(1)
		},
	}
	f := cmd.Flags()
	f.StringVar(&provider, "provider", "", "agent harness: claude, codex, pi, opencode, prime, kimi, mistral")
	f.StringVar(&model, "model", "", "model id (see ship models)")
	f.StringVar(&effort, "effort", "", "reasoning effort: none, low, medium, high, xhigh, max")
	f.StringVar(&effort, "reasoning-effort", "", "alias of --effort")
	f.BoolVar(&fast, "fast", false, "fast mode (faster output, higher price; fast-capable models only)")
	f.BoolVar(&ultrafast, "ultrafast", false, "ultrafast tier (Codex)")
	f.BoolVar(&newConv, "new", false, "start a new conversation")
	f.StringVar(&conv, "conversation", "", "continue this conversation id (or current)")
	f.StringVar(&conv, "resume", "", "alias of --conversation")
	f.StringVar(&cwd, "cwd", "", "working directory of the agent")
	f.BoolVar(&follow, "follow", true, "print events live and wait for the result")
	f.BoolVar(&noFollow, "no-follow", false, "return once the prompt is queued")
	_ = f.MarkHidden("reasoning-effort")
	_ = f.MarkHidden("resume")
	return cmd
}

// printEvent prints one agent or lifecycle event (JSON line, or a compact human line).
func (a *App) printEvent(ev *api.Event, showType bool) {
	if a.json {
		a.emit(agentEvent{Kind: "agent", Event: *ev})
		return
	}
	text := func(k string) string {
		if v, ok := ev.Data[k].(string); ok {
			return v
		}
		return ""
	}
	switch ev.Type {
	case "message":
		a.printf("%s\n", strings.TrimSpace(text("text")))
	case "message.delta", "reasoning":
		// Too chatty for humans; the full message follows.
	case "tool.call":
		in, _ := json.Marshal(ev.Data["input"])
		a.printf("> %s %s\n", text("name"), truncate(string(in), 160))
	case "tool.result":
		if out := text("output"); out != "" {
			a.printf("  %s\n", truncate(out, 160))
		}
	case "turn.failed":
		fmt.Fprintf(a.Stderr, "turn failed: %s\n", text("error"))
	default:
		if showType || strings.HasPrefix(ev.Type, "sandbox.") || ev.Type == "steer.accepted" || ev.Type == "turn.interrupted" {
			a.printf("[%s] %s\n", ev.Type, compactData(ev.Data))
		}
	}
}

func compactData(d map[string]any) string {
	if len(d) == 0 {
		return ""
	}
	b, _ := json.Marshal(d)
	return truncate(string(b), 160)
}

func (a *App) cmdSteer() *cobra.Command {
	var conv string
	cmd := &cobra.Command{
		Use:   "steer [id] <message>",
		Short: "Add a message to the agent's running turn",
		Example: example(`ship steer "Skip the integration tests, the unit tests are enough"`,
			`ship steer sb_f7k2q9hd --conversation conv_123 "Focus on the auth module first"`),
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, text, err := a.splitIDAndText(args)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			r, err := c.Steer(cmd.Context(), id, &api.SteerRequest{Message: text, Conversation: a.conversation(id, conv)})
			if err != nil {
				return err
			}
			a.out(r, func() { a.printf("steered %s (%s)\n", r.PromptID, r.Mode) })
			return nil
		},
	}
	cmd.Flags().StringVar(&conv, "conversation", "", "conversation id (or current)")
	return cmd
}

func (a *App) cmdInterrupt() *cobra.Command {
	var conv string
	cmd := &cobra.Command{
		Use:     "interrupt [id]",
		Short:   "Stop the agent's running turn",
		Example: example("ship interrupt sb_f7k2q9hd", "ship interrupt sb_f7k2q9hd --conversation conv_123"),
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			r, err := c.Interrupt(cmd.Context(), id, str(a.conversation(id, conv)))
			if err != nil {
				return err
			}
			a.out(r, func() { a.printf("interrupted %s\n", id) })
			return nil
		},
	}
	cmd.Flags().StringVar(&conv, "conversation", "", "only this conversation (or current)")
	return cmd
}

func (a *App) cmdEvents() *cobra.Command {
	var follow bool
	var types []string
	var conv, after string
	var limit int
	cmd := &cobra.Command{
		Use:   "events [id]",
		Short: "Print agent and lifecycle events of a sandbox (JSON Lines with --json)",
		Example: example("ship events sb_f7k2q9hd", "ship events sb_f7k2q9hd --follow",
			"ship events sb_f7k2q9hd --type tool.call --type message --json", "ship events --conversation current -f"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			opts := &client.EventsOptions{Types: types, Conversation: str(a.conversation(id, conv)), After: after, Limit: limit}
			ctx := cmd.Context()
			if follow {
				s, err := c.FollowEvents(ctx, id, opts)
				if err != nil {
					return err
				}
				defer s.Close()
				for {
					ev, err := s.Next()
					if err != nil {
						if ctx.Err() != nil || err == io.EOF {
							return nil
						}
						return err
					}
					if ev.Type != "heartbeat" {
						a.printEvent(ev, true)
					}
				}
			}
			l, err := c.Events(ctx, id, opts)
			if err != nil {
				return err
			}
			for i := range l.Events {
				a.printEvent(&l.Events[i], true)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&follow, "follow", "f", false, "keep printing new events until Ctrl-C")
	f.StringArrayVar(&types, "type", nil, "only this event type (repeatable)")
	f.StringVar(&conv, "conversation", "", "only this conversation (or current)")
	f.StringVar(&after, "after", "", "only events after this event id")
	f.IntVar(&limit, "limit", 0, "max events")
	return cmd
}

func (a *App) cmdConversations() *cobra.Command {
	return &cobra.Command{
		Use:     "conversations [id]",
		Aliases: []string{"convos"},
		Short:   "List agent conversations of a sandbox (JSON Lines with --json)",
		Example: example("ship conversations sb_f7k2q9hd", "ship conversations --json | jq -r .id"),
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			l, err := c.Conversations(cmd.Context(), id)
			if err != nil {
				return err
			}
			if a.json {
				for _, cv := range l.Conversations {
					a.emit(cv)
				}
				return nil
			}
			rows := [][]string{}
			for _, cv := range l.Conversations {
				mark := ""
				if cv.Current {
					mark = "current"
				}
				if a.cfg.Conversations[id] == cv.ID {
					mark = strings.TrimSpace(mark + " last")
				}
				state := "idle"
				if cv.Running {
					state = "running"
				}
				rows = append(rows, []string{cv.ID, mark, state, fmt.Sprint(cv.Prompts), str(cv.LastHarness), truncate(str(cv.LastPromptPreview), 50)})
			}
			a.table([]string{"CONVERSATION", "", "STATE", "PROMPTS", "AGENT", "LAST PROMPT"}, rows)
			return nil
		},
	}
}

func (a *App) cmdModels() *cobra.Command {
	var provider string
	cmd := &cobra.Command{
		Use:     "models",
		Short:   "List the agent harnesses and their models",
		Example: example("ship models", "ship models --provider codex --json"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			m, err := c.ProviderModels(cmd.Context())
			if err != nil {
				return err
			}
			if provider != "" {
				var keep []api.ProviderModel
				for _, x := range m.Models {
					if x.Provider == provider {
						keep = append(keep, x)
					}
				}
				m.Models = keep
			}
			a.out(m, func() {
				rows := [][]string{}
				for _, x := range m.Models {
					def := ""
					if x.Default {
						def = "default"
					}
					rows = append(rows, []string{x.Provider, x.ID, def, strings.Join(x.ReasoningEfforts, ","), yesno(x.FastMode)})
				}
				a.table([]string{"PROVIDER", "MODEL", "", "EFFORTS", "FAST"}, rows)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&provider, "provider", "", "only this provider")
	return cmd
}

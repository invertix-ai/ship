package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

// splitIDAndCommand reads `[id] command...`. The first word is the id when it is followed by
// "--", or when it looks like an id (sb_xxxx, current, self) and a command follows it.
func (a *App) splitIDAndCommand(args []string, dashAt int) (string, []string, error) {
	if dashAt == 1 || (dashAt != 0 && len(args) >= 2 && looksLikeID(args[0])) {
		id, err := a.sandboxID(args[0])
		return id, args[1:], err
	}
	id, err := a.sandboxID("")
	return id, args, err
}

// shellJoin joins argv into one bash command line. One argument is used as is.
func shellJoin(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	out := make([]string, len(args))
	for i, s := range args {
		out[i] = shellQuote(s)
	}
	return strings.Join(out, " ")
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,+@%", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// jsonWriter turns writes into {"event":"stdout","data":...} lines.
type jsonWriter struct {
	a      *App
	stream string
}

func (w jsonWriter) Write(p []byte) (int, error) {
	w.a.emit(map[string]any{"event": w.stream, "data": string(p)})
	return len(p), nil
}

// outputs returns the writers for remote stdout and stderr.
func (a *App) outputs() (io.Writer, io.Writer) {
	if a.json {
		return jsonWriter{a, "stdout"}, jsonWriter{a, "stderr"}
	}
	return a.Stdout, a.Stderr
}

func (a *App) cmdExec() *cobra.Command {
	var (
		detach, root, stream, stdin bool
		attach, status, kill        int
		timeout                     int
		cwd                         string
		envs                        []string
	)
	cmd := &cobra.Command{
		Use:   "exec [id] [--] <command...>",
		Short: "Run a command in a sandbox and exit with its exit code",
		Long: `Run a command with bash -lc as user "user" (or --root) in /home/user, and exit with its
exit code (124 on timeout). The id may be omitted to use "current".

--timeout 30 is the default; --timeout 0 runs without a limit (detached + attached, output
streams live and survives reconnects). --detach returns at once with a processId; follow it
with --attach, inspect it with --status, stop it with --kill.

With --json: a sync run prints one command.result object; a streamed run prints
{"event":"stdout","data":...} / {"event":"stderr",...} lines and a final {"event":"exit","exitCode":N}.`,
		Example: example(
			`ship exec sb_f7k2q9hd "npm test"`,
			`ship exec sb_f7k2q9hd --cwd my-repo --timeout 600 -- npm run build`,
			`ship exec "ls -la"                      # uses the current sandbox`,
			`ship exec sb_f7k2q9hd --timeout 0 -- make -j16 test`,
			`pid=$(ship exec sb_f7k2q9hd --detach --json "./serve.sh" | jq .processId)`,
			`ship exec sb_f7k2q9hd --attach $pid`,
			`ship exec sb_f7k2q9hd --status $pid`,
			`ship exec sb_f7k2q9hd --kill $pid`,
			`ship exec sb_f7k2q9hd --root -- apt-get install -y ripgrep`,
			`ship exec sb_f7k2q9hd --stdin "python3 -" < script.py`,
		),
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			var id string
			var rest []string
			var err error
			if status > 0 || kill > 0 || attach > 0 {
				if len(args) > 1 {
					return usagef("--status, --kill and --attach take only the sandbox id")
				}
				id, err = a.sandboxID(first(args))
			} else {
				id, rest, err = a.splitIDAndCommand(args, cmd.ArgsLenAtDash())
			}
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			switch {
			case status > 0:
				st, err := c.CommandStatus(ctx, id, status, &client.CommandStatusOptions{TailBytes: 64 * 1024})
				if err != nil {
					return err
				}
				a.out(st, func() {
					code := ""
					if st.ExitCode != nil {
						code = strconv.Itoa(*st.ExitCode)
					}
					a.kv("process", strconv.Itoa(st.ProcessID), "command", st.Command, "status", st.Status, "exit code", code, "started", ago(deref(st.StartedAt)))
					if st.Stdout != "" {
						a.printf("--- stdout (tail) ---\n%s\n", strings.TrimRight(st.Stdout, "\n"))
					}
					if st.Stderr != "" {
						a.printf("--- stderr (tail) ---\n%s\n", strings.TrimRight(st.Stderr, "\n"))
					}
				})
				return nil
			case kill > 0:
				st, err := c.KillCommand(ctx, id, kill)
				if err != nil {
					return err
				}
				a.out(st, func() { a.printf("stopped process %d\n", kill) })
				return nil
			case attach > 0:
				return a.follow(ctx, c, id, func(ctx context.Context, so, se io.Writer) (*client.RunResult, error) {
					return c.AttachUntilExit(ctx, id, attach, so, se)
				})
			}
			if len(rest) == 0 {
				return usagef("missing command: ship exec [id] -- <command>")
			}
			req := &api.CommandRequest{Command: shellJoin(rest), Cwd: cwd}
			if req.Env, err = parseKV(envs); err != nil {
				return err
			}
			if root {
				req.User = "root"
			}
			if stdin {
				b, err := io.ReadAll(a.Stdin)
				if err != nil {
					return err
				}
				req.Stdin = string(b)
			}
			if detach {
				d, err := c.ExecDetached(ctx, id, req)
				if err != nil {
					return err
				}
				a.out(d, func() {
					a.printf("%d\n", d.ProcessID)
					a.info("started process %d (%s); follow: ship exec %s --attach %d\n", d.ProcessID, d.CommandID, id, d.ProcessID)
				})
				return nil
			}
			if stream || timeout == 0 || timeout > 600 {
				req.TimeoutSeconds = timeout
				return a.follow(ctx, c, id, func(ctx context.Context, so, se io.Writer) (*client.RunResult, error) {
					return c.RunCommandResult(ctx, id, req, so, se)
				})
			}
			req.TimeoutSeconds = timeout
			res, err := c.Exec(ctx, id, req)
			if err != nil {
				return err
			}
			code := client.ExitCodeOf(res)
			if a.json {
				a.emit(res)
			} else {
				io.WriteString(a.Stdout, res.Stdout)
				io.WriteString(a.Stderr, res.Stderr)
				if res.TimedOut {
					fmt.Fprintf(a.Stderr, "ship: timed out after %ds (use --timeout 0 for no limit)\n", timeout)
				}
				if res.StdoutTruncated || res.StderrTruncated {
					fmt.Fprintf(a.Stderr, "ship: output truncated; see `ship history %s %s`\n", id, res.CommandID)
				}
			}
			return exitWith(code)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&detach, "detach", false, "run in the background and print the processId")
	f.IntVar(&attach, "attach", 0, "follow the output of a detached process until it exits")
	f.IntVar(&status, "status", 0, "show the status and output tail of a detached process")
	f.IntVar(&kill, "kill", 0, "stop a detached process and its children")
	f.IntVar(&timeout, "timeout", 30, "seconds before the command is stopped (exit 124); 0 = no limit")
	f.StringVar(&cwd, "cwd", "", "working directory, relative to /home/user")
	f.StringArrayVarP(&envs, "env", "e", nil, "variable KEY=VALUE (repeatable)")
	f.BoolVar(&root, "root", false, "run as root")
	f.BoolVar(&stream, "stream", false, "print output as it is written")
	f.BoolVar(&stdin, "stdin", false, "send local stdin to the command")
	return cmd
}

func deref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// follow runs a streaming command, prints the exit event in JSON mode, kills the remote
// process on Ctrl-C, and exits with the remote exit code.
func (a *App) follow(ctx context.Context, c *client.Client, id string, run func(context.Context, io.Writer, io.Writer) (*client.RunResult, error)) error {
	so, se := a.outputs()
	res, err := run(ctx, so, se)
	if ctx.Err() != nil {
		if res != nil && res.ProcessID > 0 {
			kctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_, _ = c.KillCommand(kctx, id, res.ProcessID)
			cancel()
		}
		return exitWith(130)
	}
	if err != nil {
		return err
	}
	if a.json {
		a.emit(map[string]any{"event": "exit", "exitCode": res.ExitCode, "processId": res.ProcessID, "commandId": res.CommandID, "timedOut": res.TimedOut, "signal": res.Signal})
	} else if res.TimedOut {
		fmt.Fprintf(a.Stderr, "ship: timed out (exit 124)\n")
	}
	return exitWith(res.ExitCode)
}

func (a *App) cmdHistory() *cobra.Command {
	var limit int
	var mode string
	var stderr, follow bool
	cmd := &cobra.Command{
		Use:   "history [id] [command-id]",
		Short: "List past commands, or print the output of one",
		Example: example("ship history sb_f7k2q9hd", "ship history sb_f7k2q9hd --mode commands --limit 50",
			"ship history sb_f7k2q9hd cmd_k3v9x2mq --stderr", "ship history sb_f7k2q9hd cmd_k3v9x2mq --follow"),
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if len(args) == 1 && !looksLikeID(args[0]) && strings.HasPrefix(args[0], "cmd_") {
				args = []string{"", args[0]}
			}
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			if len(args) == 2 {
				stream := "stdout"
				if stderr {
					stream = "stderr"
				}
				var off int64
				for {
					logs, err := c.CommandLogs(ctx, id, args[1], &client.LogsOptions{Stream: stream, Offset: off})
					if err != nil {
						return err
					}
					if a.json {
						a.emit(logs)
					} else {
						io.WriteString(a.Stdout, logs.Data)
					}
					off = logs.NextOffset
					if logs.Done && logs.NextOffset >= logs.Size {
						return nil
					}
					if logs.NextOffset >= logs.Size {
						if !follow {
							return nil
						}
						select {
						case <-ctx.Done():
							return nil
						case <-time.After(time.Second):
						}
					}
				}
			}
			h, err := c.CommandHistory(ctx, id, &client.HistoryOptions{Mode: mode, Limit: limit})
			if err != nil {
				return err
			}
			a.out(h, func() {
				rows := [][]string{}
				for _, r := range h.Commands {
					code := ""
					if r.ExitCode != nil {
						code = strconv.Itoa(*r.ExitCode)
					}
					rows = append(rows, []string{r.CommandID, r.Mode, r.Status, code, ago(r.StartedAt), truncate(r.Command, 60)})
				}
				a.table([]string{"COMMAND-ID", "MODE", "STATUS", "EXIT", "STARTED", "COMMAND"}, rows)
			})
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "how many commands (max 100)")
	cmd.Flags().StringVar(&mode, "mode", "", "only these modes, comma-separated: commands, process, sync, stream, detached")
	cmd.Flags().BoolVar(&stderr, "stderr", false, "print stderr instead of stdout")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new output until the command ends")
	return cmd
}

func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

func (a *App) cmdPs() *cobra.Command {
	return &cobra.Command{
		Use:     "ps [id]",
		Short:   "List the processes of a sandbox",
		Example: example("ship ps sb_f7k2q9hd", "ship ps --json | jq '.processes[] | select(.cpuPercent > 50)'"),
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			pl, err := c.Processes(cmd.Context(), id)
			if err != nil {
				return err
			}
			a.out(pl, func() {
				rows := [][]string{}
				for _, p := range pl.Processes {
					rows = append(rows, []string{strconv.Itoa(p.PID), p.User, fmt.Sprintf("%.1f", p.CPUPercent), fmt.Sprintf("%.0f", p.MemoryMB), truncate(p.Command, 70)})
				}
				a.table([]string{"PID", "USER", "CPU%", "MEM MB", "COMMAND"}, rows)
				if !pl.Live {
					a.info("(last sample, the sandbox is not running)\n")
				}
			})
			return nil
		},
	}
}

func first(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

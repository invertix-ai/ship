// Package cli implements the `ship` command line.
//
// Output rules (agents rely on them):
//   - --json (automatic when stdout is not a terminal) prints one JSON object per command,
//     or JSON Lines for streaming commands (new, fork, prompt, events, conversations, exec streams).
//   - On failure in JSON mode the last line is {"event":"error","error":...,"code":...,"status":...}
//     and the exit code is non-zero. exec and run exit with the exit code of the remote command.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/VishiATChoudhary/ship/pkg/client"
)

// DefaultAPIURL is used when neither --api-url, SHIP_API_URL nor the config set one.
const DefaultAPIURL = "http://localhost:8080"

// App holds the process environment of one CLI run. Tests build their own.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Getenv reads the environment (os.Getenv by default).
	Getenv func(string) string
	// IsTTY reports whether stdout is a terminal (decides the default of --json).
	IsTTY bool
	// StdinTTY reports whether stdin is a terminal.
	StdinTTY bool
	Version  string

	cfg    *Config
	apiURL string
	org    string
	json   bool
	cl     *client.Client
}

// NewApp returns an App wired to the real process.
func NewApp(version string) *App {
	return &App{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Getenv:   os.Getenv,
		IsTTY:    term.IsTerminal(int(os.Stdout.Fd())),
		StdinTTY: term.IsTerminal(int(os.Stdin.Fd())),
		Version:  version,
	}
}

func (a *App) getenv(k string) string {
	if a.Getenv == nil {
		return os.Getenv(k)
	}
	return a.Getenv(k)
}

// Main runs the CLI with args (without the program name) and returns the exit code.
func (a *App) Main(ctx context.Context, args []string) int {
	root := a.NewRoot()
	root.SetArgs(args)
	root.SetIn(a.Stdin)
	root.SetOut(a.Stdout)
	root.SetErr(a.Stderr)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	var ec *exitCode
	if errors.As(err, &ec) {
		return ec.code
	}
	var ue *usageError
	if errors.As(err, &ue) || isCobraUsageError(err) {
		fmt.Fprintf(a.Stderr, "error: %v\nRun 'ship %s --help' for usage.\n", err, strings.TrimSpace(strings.Join(firstWords(args), " ")))
		return 2
	}
	a.printError(err)
	return 1
}

func firstWords(args []string) []string {
	var out []string
	for _, s := range args {
		if strings.HasPrefix(s, "-") || len(out) == 2 {
			break
		}
		out = append(out, s)
	}
	return out
}

// exitCode ends the process with a code and no message (the remote command's exit code).
type exitCode struct{ code int }

func (e *exitCode) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// exitWith returns an error that makes the CLI exit with code (nil for 0).
func exitWith(code int) error {
	if code == 0 {
		return nil
	}
	if code < 0 || code > 255 {
		code = 1
	}
	return &exitCode{code}
}

// usageError is a mistake in the arguments: exit 2, message on stderr.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return &usageError{fmt.Sprintf(format, args...)} }

var cobraUsage = regexp.MustCompile(`^(unknown (command|flag|shorthand flag)|accepts |requires at least|requires at most|invalid argument|flag needs an argument|bad flag syntax|if any flags in the group)`)

func isCobraUsageError(err error) bool { return cobraUsage.MatchString(err.Error()) }

// printError prints err as a human message on stderr, or as the JSON error line on stdout.
func (a *App) printError(err error) {
	if a.json {
		line := map[string]any{"event": "error", "error": err.Error()}
		var ue *url.Error
		if errors.As(err, &ue) {
			line["code"] = "unreachable"
		}
		if e, ok := client.AsError(err); ok {
			line["error"] = e.Message
			line["code"] = e.Code
			line["status"] = e.Status
			if e.RequestID != "" {
				line["requestId"] = e.RequestID
			}
			if e.RetryAfter > 0 {
				line["retryAfterSeconds"] = int(e.RetryAfter.Seconds())
			}
		}
		a.emit(line)
		return
	}
	if e, ok := client.AsError(err); ok {
		fmt.Fprintf(a.Stderr, "error: %s (%s, HTTP %d)\n", e.Message, e.Code, e.Status)
		if hint := hintFor(e); hint != "" {
			fmt.Fprintf(a.Stderr, "hint: %s\n", hint)
		}
		return
	}
	fmt.Fprintf(a.Stderr, "error: %v\n", err)
}

func hintFor(e *client.Error) string {
	switch {
	case e.Status == 401:
		return "sign in with `ship login` (or set SHIP_API_KEY)"
	case e.Code == "sandbox_stopped" || e.Code == "not_running" || e.Code == "sandbox_not_running":
		return "resume it first: `ship resume <id>`"
	case e.Status == 429 && e.RetryAfter > 0:
		return fmt.Sprintf("retry after %s", e.RetryAfter)
	}
	return ""
}

// client returns the API client (built once per run).
func (a *App) client() (*client.Client, error) {
	if a.cl != nil {
		return a.cl, nil
	}
	token := a.getenv("SHIP_API_KEY")
	if token == "" {
		token = a.cfg.Token
	}
	if token == "" {
		return nil, &client.Error{Status: 401, Code: "not_signed_in", Message: "not signed in: run `ship login` or set SHIP_API_KEY"}
	}
	a.cl = a.newClient(token)
	return a.cl, nil
}

func (a *App) newClient(token string) *client.Client {
	client.Version = a.Version
	opts := []client.Option{client.WithUserAgent("ship-cli/" + a.Version)}
	if a.org != "" {
		opts = append(opts, client.WithOrg(a.org))
	}
	return client.New(a.apiURL, token, opts...)
}

// resolveAPIURL applies flag > SHIP_API_URL > config > default.
func (a *App) resolveAPIURL(flag string) {
	switch {
	case flag != "":
		a.apiURL = flag
	case a.getenv("SHIP_API_URL") != "":
		a.apiURL = a.getenv("SHIP_API_URL")
	case a.cfg.APIURL != "":
		a.apiURL = a.cfg.APIURL
	default:
		a.apiURL = DefaultAPIURL
	}
}

// sandboxID resolves the `current` and `self` aliases ("" means current).
func (a *App) sandboxID(arg string) (string, error) {
	switch arg {
	case "", "current":
		if a.cfg.Current == "" {
			if self := a.getenv("SHIP_SANDBOX_ID"); self != "" && arg == "" {
				return self, nil
			}
			return "", usagef("no current sandbox: pass a sandbox id (or create one with `ship new`)")
		}
		return a.cfg.Current, nil
	case "self":
		self := a.getenv("SHIP_SANDBOX_ID")
		if self == "" {
			return "", usagef("`self` works only inside a sandbox (SHIP_SANDBOX_ID is not set)")
		}
		return self, nil
	}
	return arg, nil
}

// setCurrent remembers id as the `current` sandbox.
func (a *App) setCurrent(id string) {
	if id == "" || a.cfg.Current == id {
		return
	}
	a.cfg.Current = id
	_ = a.saveConfig()
}

var idLike = regexp.MustCompile(`^[a-z]{1,8}_[A-Za-z0-9]{4,}$`)

// looksLikeID reports whether s should be read as a sandbox id (or alias) rather than a command.
func looksLikeID(s string) bool { return s == "current" || s == "self" || idLike.MatchString(s) }

// ---------- output ----------

// emit prints v as one compact JSON line.
func (a *App) emit(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(a.Stderr, "error: encode json: %v\n", err)
		return
	}
	a.Stdout.Write(append(b, '\n'))
}

// out prints v as JSON in JSON mode, else calls human.
func (a *App) out(v any, human func()) {
	if a.json {
		a.emit(v)
		return
	}
	human()
}

// printf writes human text to stdout.
func (a *App) printf(format string, args ...any) { fmt.Fprintf(a.Stdout, format, args...) }

// info writes progress to stderr (never mixed into stdout, so pipes stay clean).
func (a *App) info(format string, args ...any) {
	if a.json {
		return
	}
	fmt.Fprintf(a.Stderr, format, args...)
}

// table prints aligned columns.
func (a *App) table(headers []string, rows [][]string) {
	tw := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(headers, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
}

// kv prints aligned "key  value" lines, skipping empty values.
func (a *App) kv(pairs ...string) {
	tw := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			fmt.Fprintf(tw, "%s\t%s\n", pairs[i], pairs[i+1])
		}
	}
	tw.Flush()
}

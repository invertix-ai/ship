package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

func (a *App) cmdLogin() *cobra.Command {
	var keyStdin, agent, wait, noWait, newLink bool
	var name, user string
	cmd := &cobra.Command{
		Use:   "login [key]",
		Short: "Sign in with an API key, or let an agent sign up and a human approve it",
		Long: `Save an API key (checked against the server) in ~/.config/ship/config.json (mode 0600).

Without a key the CLI starts an agent sign-in: it prints a claim URL and code for a human
to open and approve, then waits and saves the key. Agents without a terminal can split it:
"ship login --no-wait --json" prints {"event":"claim","claimUrl":...} and exits;
"ship login --wait" resumes waiting for the same claim later.`,
		Example: example(`ship login --key-stdin <<< "$SHIP_API_KEY"`, "ship login ship_abc123...",
			"ship login                      # agent sign-in: prints a claim URL, waits for approval",
			"ship login --no-wait --json     # print the claim URL and exit", "ship login --wait",
			"ship --api-url https://api.ship.example login --key-stdin < key.txt",
			"ship login --user alice         # password from the terminal or stdin"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			key := first(args)
			if keyStdin {
				if key != "" {
					return usagef("give the key as an argument or with --key-stdin, not both")
				}
				b, err := io.ReadAll(a.Stdin)
				if err != nil {
					return err
				}
				key = strings.TrimSpace(string(b))
				if key == "" {
					return usagef("no key on stdin")
				}
			}
			if user != "" {
				pw, err := a.readPassword()
				if err != nil {
					return err
				}
				r, err := a.newClient("").Login(ctx, user, pw)
				if err != nil {
					return err
				}
				if r.Secret == "" {
					return fmt.Errorf("the server did not return an API key")
				}
				key = r.Secret
			}
			if key == "" {
				var err error
				if key, err = a.agentLogin(ctx, name, wait, noWait, newLink); err != nil || key == "" {
					return err
				}
			}
			return a.saveKey(ctx, key)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&keyStdin, "key-stdin", false, "read the key from stdin (keeps it out of the process list)")
	f.BoolVar(&agent, "agent", false, "agent sign-in (the default without a key): print a claim URL for a human to approve")
	f.StringVar(&name, "name", "", "agent name shown to the human (default: ship-cli@<hostname>)")
	f.BoolVar(&wait, "wait", false, "resume waiting for a claim started with --no-wait")
	f.BoolVar(&noWait, "no-wait", false, "print the claim URL and exit")
	f.BoolVar(&newLink, "new", false, "start a new claim even if one is pending")
	f.StringVar(&user, "user", "", "sign in with this login and a password (from the terminal or stdin)")
	return cmd
}

func (a *App) readPassword() (string, error) {
	if a.StdinTTY {
		fmt.Fprint(a.Stderr, "password: ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(a.Stderr)
		return string(b), err
	}
	b, err := io.ReadAll(a.Stdin)
	return strings.TrimRight(string(b), "\r\n"), err
}

// agentLogin runs (or resumes) the agent self-signup claim flow and returns the key ("" when
// --no-wait printed the claim and returned).
func (a *App) agentLogin(ctx context.Context, name string, wait, noWait, newLink bool) (string, error) {
	c := a.newClient("")
	pending := a.cfg.PendingLogin
	if pending != nil && (newLink || pending.APIURL != a.apiURL) {
		if newLink {
			a.out(map[string]any{"event": "login_replaced", "claimUrl": pending.ClaimURL}, func() { a.info("replacing the pending sign-in\n") })
		}
		pending = nil
	}
	if pending != nil {
		if exp, err := time.Parse(time.RFC3339, pending.ExpiresAt); err == nil && !exp.IsZero() && time.Now().After(exp) {
			pending = nil
		}
	}
	if pending == nil {
		if wait {
			return "", usagef("no pending sign-in: run `ship login` first")
		}
		if name == "" {
			h, _ := os.Hostname()
			name = "ship-cli@" + h
		}
		st, err := c.AgentAuthStart(ctx, name)
		if err != nil {
			return "", err
		}
		pending = &PendingLogin{APIURL: a.apiURL, PollToken: st.PollToken, ClaimURL: st.ClaimURL, ClaimCode: st.ClaimCode,
			ExpiresAt: st.ExpiresAt.Format(time.RFC3339), Interval: st.Interval}
		a.cfg.PendingLogin = pending
		if err := a.saveConfig(); err != nil {
			return "", err
		}
	}
	a.out(map[string]any{"event": "claim", "claimUrl": pending.ClaimURL, "claimCode": pending.ClaimCode, "expiresAt": pending.ExpiresAt}, func() {
		a.printf("Ask a human to open this URL and approve code %s:\n\n  %s\n\n", pending.ClaimCode, pending.ClaimURL)
	})
	if noWait {
		a.info("then run: ship login --wait\n")
		return "", nil
	}
	a.info("waiting for approval (Ctrl-C to stop; resume with ship login --wait)...\n")
	exp, _ := time.Parse(time.RFC3339, pending.ExpiresAt)
	wctx := ctx
	if !exp.IsZero() {
		var cancel context.CancelFunc
		wctx, cancel = context.WithDeadline(ctx, exp)
		defer cancel()
	}
	key, err := c.AgentAuthWait(wctx, &api.AgentAuthStart{PollToken: pending.PollToken, Interval: pending.Interval})
	if err != nil {
		if wctx.Err() != nil && ctx.Err() == nil {
			a.cfg.PendingLogin = nil
			_ = a.saveConfig()
			return "", &client.Error{Status: 410, Code: "claim_expired", Message: "the claim expired: run `ship login --new`"}
		}
		return "", err
	}
	return key, nil
}

// saveKey checks the key against the server and stores it.
func (a *App) saveKey(ctx context.Context, key string) error {
	c := a.newClient(key)
	me, err := c.Me(ctx)
	if err != nil {
		return err
	}
	a.cfg.Token = key
	a.cfg.PendingLogin = nil
	if a.apiURL != DefaultAPIURL {
		a.cfg.APIURL = a.apiURL
	}
	if err := a.saveConfig(); err != nil {
		return err
	}
	a.out(map[string]any{"event": "logged_in", "user": me.User, "activeOrg": me.ActiveOrg, "apiUrl": a.apiURL, "config": a.configPath()}, func() {
		a.printf("signed in as %s on %s\n", me.User.Login, a.apiURL)
	})
	return nil
}

func (a *App) cmdLogout() *cobra.Command {
	return &cobra.Command{
		Use:     "logout",
		Short:   "Forget the saved API key",
		Example: example("ship logout"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a.cfg.Token = ""
			a.cfg.PendingLogin = nil
			if err := a.saveConfig(); err != nil {
				return err
			}
			a.out(map[string]any{"event": "logged_out"}, func() { a.printf("signed out\n") })
			if a.getenv("SHIP_API_KEY") != "" {
				a.info("note: SHIP_API_KEY is still set in your environment\n")
			}
			return nil
		},
	}
}

func (a *App) cmdStatus() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:     "status",
		Aliases: []string{"whoami"},
		Short:   "Show who you are signed in as, and where",
		Example: example("ship status", "ship whoami --json", "ship status --check || ship login"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				if check {
					return exitWith(1)
				}
				return err
			}
			me, err := c.Me(cmd.Context())
			if err != nil {
				if check {
					return exitWith(1)
				}
				return err
			}
			if check {
				return nil
			}
			src := "config"
			if a.getenv("SHIP_API_KEY") != "" {
				src = "SHIP_API_KEY"
			}
			a.out(map[string]any{"ok": true, "type": "user.info", "user": me.User, "activeOrg": me.ActiveOrg, "apiKey": me.APIKey,
				"apiUrl": a.apiURL, "tokenSource": src, "current": a.cfg.Current}, func() {
				org := ""
				if me.ActiveOrg != nil {
					org = me.ActiveOrg.Name + " (" + me.ActiveOrg.Type + ")"
				}
				key := ""
				if me.APIKey != nil {
					key = me.APIKey.KeyPrefix + "..." + me.APIKey.KeyLastFour + " " + me.APIKey.Name
				}
				a.kv("user", me.User.Login, "email", str(me.User.Email), "plan", me.User.AccountPlan, "org", org,
					"api", a.apiURL, "key", key, "token from", src, "current sandbox", a.cfg.Current)
			})
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "print nothing; exit 1 when not signed in")
	return cmd
}

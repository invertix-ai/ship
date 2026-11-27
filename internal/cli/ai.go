package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

func readAll(r io.Reader) ([]byte, error) { return io.ReadAll(r) }

// secretArg returns args[i], or stdin when it is missing or "-" (keeps secrets out of argv).
func (a *App) secretArg(args []string, i int) (string, error) {
	if len(args) > i && args[i] != "-" {
		return args[i], nil
	}
	if a.StdinTTY {
		fmt.Fprint(a.Stderr, "value: ")
	}
	b, err := io.ReadAll(a.Stdin)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", usagef("empty value on stdin")
	}
	return v, nil
}

// profileID resolves --profile (empty = the default profile).
func profileID(ctx context.Context, c *client.Client, p string) (string, error) {
	if p != "" && p != "default" {
		return p, nil
	}
	l, err := c.ListCredentialProfiles(ctx)
	if err != nil {
		return "", err
	}
	for _, pr := range l.Profiles {
		if pr.IsDefault {
			return pr.ID, nil
		}
	}
	if len(l.Profiles) > 0 {
		return l.Profiles[0].ID, nil
	}
	return "default", nil
}

// accountID resolves an account given as its number in the list, its id, or the end of its label.
func accountID(accts []api.CredentialAccount, ref string) (string, error) {
	if n, err := strconv.Atoi(ref); err == nil && n >= 1 && n <= len(accts) {
		return accts[n-1].ID, nil
	}
	for _, ac := range accts {
		if ac.ID == ref || strings.HasSuffix(ac.Label, ref) {
			return ac.ID, nil
		}
	}
	return "", usagef("no account %q (see ship ai accounts)", ref)
}

func (a *App) cmdAI() *cobra.Command {
	var profile string
	cmd := &cobra.Command{
		Use:   "ai",
		Short: "AI credentials for the coding agents: profiles, accounts, proxy, usage",
		Long: `Manage the AI credentials that integrated agents use. Credential kinds: anthropic-api-key,
openai-api-key, openrouter-api-key, deepseek-api-key, moonshot-api-key, mistral-api-key,
xai-api-key, opencode-api-key, claude-subscription, chatgpt-subscription, kimi-subscription,
bedrock. With the proxy on, sandboxes get placeholders and real keys never enter them.`,
		Example: example("ship ai profiles", "ship ai profile set-key default anthropic-api-key - <<< \"$ANTHROPIC_API_KEY\"",
			"ship ai accounts chatgpt-subscription", "ship ai switch chatgpt-subscription 2", "ship ai proxy on",
			"ship ai usage sb_f7k2q9hd --days 7", "ship ai block sb_f7k2q9hd"),
	}
	cmd.PersistentFlags().StringVar(&profile, "profile", "", "credential profile id or name (default: your default profile)")
	run := func(use, short, ex string, args cobra.PositionalArgs, fn func(ctx context.Context, c *client.Client, args []string) (any, func(), error)) *cobra.Command {
		return &cobra.Command{Use: use, Short: short, Example: example(ex), Args: args, RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			v, human, err := fn(cmd.Context(), c, args)
			if err != nil {
				return err
			}
			a.out(v, human)
			return nil
		}}
	}
	printProfile := func(r *api.CredentialProfileResponse, what string) func() {
		return func() {
			a.printf("%s: %s (connected: %s)\n", r.Profile.Name, what, strings.Join(r.Profile.Connected, ", "))
		}
	}

	profiles := run("profiles", "List credential profiles", "ship ai profiles", cobra.NoArgs, func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
		l, err := c.ListCredentialProfiles(ctx)
		if err != nil {
			return nil, nil, err
		}
		return l, func() {
			rows := [][]string{}
			for _, p := range l.Profiles {
				def := ""
				if p.IsDefault {
					def = "default"
				}
				rows = append(rows, []string{p.Name, p.ID, def, strings.Join(p.Connected, ", ")})
			}
			a.table([]string{"NAME", "ID", "", "CONNECTED"}, rows)
		}, nil
	})

	prof := &cobra.Command{Use: "profile", Short: "Create, change and delete credential profiles",
		Example: example("ship ai profile new work --copy-from default", "ship ai profile set-key work openai-api-key - < key.txt", "ship ai profile default work")}
	var copyFrom, baseURL, value string
	pnew := run("new <name>", "Create a profile", "ship ai profile new work --copy-from default", cobra.ExactArgs(1), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		r, err := c.CreateCredentialProfile(ctx, &api.CreateProfileRequest{Name: args[0], CopyFrom: copyFrom})
		if err != nil {
			return nil, nil, err
		}
		return r, printProfile(r, "created"), nil
	})
	pnew.Flags().StringVar(&copyFrom, "copy-from", "", "copy the credentials of this profile")
	prm := run("rm <profile>", "Delete a profile", "ship ai profile rm work", cobra.ExactArgs(1), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		if err := c.DeleteCredentialProfile(ctx, args[0]); err != nil {
			return nil, nil, err
		}
		return map[string]any{"event": "deleted", "profile": args[0]}, func() { a.printf("deleted %s\n", args[0]) }, nil
	})
	prm.Flags().BoolP("yes", "y", false, "accepted for scripts; this command does not ask")
	pdef := run("default <profile>", "Make a profile the default", "ship ai profile default work", cobra.ExactArgs(1), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		t := true
		r, err := c.UpdateCredentialProfile(ctx, args[0], &api.UpdateProfileRequest{IsDefault: &t})
		if err != nil {
			return nil, nil, err
		}
		return r, printProfile(r, "is the default"), nil
	})
	pren := run("rename <profile> <new-name>", "Rename a profile", "ship ai profile rename work team", cobra.ExactArgs(2), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		r, err := c.UpdateCredentialProfile(ctx, args[0], &api.UpdateProfileRequest{Name: &args[1]})
		if err != nil {
			return nil, nil, err
		}
		return r, printProfile(r, "renamed"), nil
	})
	psetKey := run("set-key <profile> <credential> [value|-]", "Set an API key or sign-in token (reads stdin without a value)",
		"ship ai profile set-key default anthropic-api-key - <<< \"$ANTHROPIC_API_KEY\"", cobra.RangeArgs(2, 3), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			v, err := a.secretArg(args, 2)
			if err != nil {
				return nil, nil, err
			}
			r, err := c.SetCredential(ctx, args[0], args[1], v)
			if err != nil {
				return nil, nil, err
			}
			return r, printProfile(r, "set "+args[1]), nil
		})
	prmKey := run("rm-key <profile> <credential>", "Remove a credential", "ship ai profile rm-key default claude-subscription", cobra.ExactArgs(2), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		r, err := c.DeleteCredential(ctx, args[0], args[1])
		if err != nil {
			return nil, nil, err
		}
		return r, printProfile(r, "removed "+args[1]), nil
	})
	psetAPI := run("set-api <profile> <NAME> --base-url <url>", "Set a custom API (sandboxes get NAME and NAME_BASE_URL)",
		"ship ai profile set-api default MYLLM --base-url https://llm.example.com/v1 --value - < key.txt", cobra.ExactArgs(2), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			v := value
			if v == "" || v == "-" {
				var err error
				if v, err = a.secretArg(nil, 0); err != nil {
					return nil, nil, err
				}
			}
			r, err := c.SetCustomAPI(ctx, args[0], args[1], baseURL, v)
			if err != nil {
				return nil, nil, err
			}
			return r, printProfile(r, "set API "+args[1]), nil
		})
	psetAPI.Flags().StringVar(&baseURL, "base-url", "", "base URL of the API (required)")
	psetAPI.Flags().StringVar(&value, "value", "", "the key (default: stdin)")
	prmAPI := run("rm-api <profile> <NAME>", "Remove a custom API", "ship ai profile rm-api default MYLLM", cobra.ExactArgs(2), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		r, err := c.DeleteCustomAPI(ctx, args[0], args[1])
		if err != nil {
			return nil, nil, err
		}
		return r, printProfile(r, "removed API "+args[1]), nil
	})
	prof.AddCommand(pnew, prm, pdef, pren, psetKey, prmKey, psetAPI, prmAPI)

	printAccounts := func(r *api.CredentialAccountsResponse) func() {
		return func() {
			rows := [][]string{}
			for i, ac := range r.Accounts {
				use := ""
				if ac.Active {
					use = "in use"
				}
				rows = append(rows, []string{strconv.Itoa(i + 1), ac.Label, use, ac.ID})
			}
			a.table([]string{"#", "ACCOUNT", "", "ID"}, rows)
		}
	}
	accounts := run("accounts <credential>", "List the accounts of a credential, numbered", "ship ai accounts chatgpt-subscription", cobra.ExactArgs(1), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		p, err := profileID(ctx, c, profile)
		if err != nil {
			return nil, nil, err
		}
		r, err := c.CredentialAccounts(ctx, p, args[0])
		if err != nil {
			return nil, nil, err
		}
		return r, printAccounts(r), nil
	})
	addAccount := run("add-account <credential> [value|-]", "Add another key to a credential, ready to switch to", "ship ai add-account openai-api-key - < second-key.txt", cobra.RangeArgs(1, 2), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		v, err := a.secretArg(args, 1)
		if err != nil {
			return nil, nil, err
		}
		p, err := profileID(ctx, c, profile)
		if err != nil {
			return nil, nil, err
		}
		r, err := c.AddCredentialAccount(ctx, p, args[0], v)
		if err != nil {
			return nil, nil, err
		}
		return r, printAccounts(r), nil
	})
	withAccount := func(use, short, ex string, fn func(ctx context.Context, c *client.Client, p, kind, acct string) (*api.CredentialAccountsResponse, error)) *cobra.Command {
		return run(use, short, ex, cobra.ExactArgs(2), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			p, err := profileID(ctx, c, profile)
			if err != nil {
				return nil, nil, err
			}
			l, err := c.CredentialAccounts(ctx, p, args[0])
			if err != nil {
				return nil, nil, err
			}
			acct, err := accountID(l.Accounts, args[1])
			if err != nil {
				return nil, nil, err
			}
			r, err := fn(ctx, c, p, args[0], acct)
			if err != nil {
				return nil, nil, err
			}
			return r, printAccounts(r), nil
		})
	}
	switchAcct := withAccount("switch <credential> <account>", "Use another account of a credential (number, id or last key characters)",
		"ship ai switch chatgpt-subscription 2", func(ctx context.Context, c *client.Client, p, kind, acct string) (*api.CredentialAccountsResponse, error) {
			return c.SwitchCredentialAccount(ctx, p, kind, acct)
		})
	forget := withAccount("forget-account <credential> <account>", "Delete an account of a credential",
		"ship ai forget-account openai-api-key 2", func(ctx context.Context, c *client.Client, p, kind, acct string) (*api.CredentialAccountsResponse, error) {
			return c.ForgetCredentialAccount(ctx, p, kind, acct)
		})
	proxy := run("proxy [on|off]", "Show or turn the AI credentials proxy on or off", "ship ai proxy on", cobra.MaximumNArgs(1), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		var r *api.AIProxyInfo
		var err error
		switch first(args) {
		case "":
			r, err = c.AIProxy(ctx)
		case "on":
			r, err = c.SetAIProxy(ctx, true)
		case "off":
			r, err = c.SetAIProxy(ctx, false)
		default:
			return nil, nil, usagef("want on or off")
		}
		if err != nil {
			return nil, nil, err
		}
		return r, func() { a.printf("proxy %s %s\n", map[bool]string{true: "on", false: "off"}[r.Enabled], r.ProxyURL) }, nil
	})
	var days int
	usage := run("usage [id]", "Proxied AI usage of the account, or of one sandbox", "ship ai usage sb_f7k2q9hd --days 7", cobra.MaximumNArgs(1), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
		rowsOf := func(us []api.AIUsageRow) [][]string {
			rows := [][]string{}
			for _, u := range us {
				rows = append(rows, []string{u.Day, u.Credential, u.Model, strconv.FormatInt(u.Requests, 10), strconv.FormatInt(u.InputTokens, 10), strconv.FormatInt(u.OutputTokens, 10)})
			}
			return rows
		}
		hdr := []string{"DAY", "CREDENTIAL", "MODEL", "REQUESTS", "IN", "OUT"}
		if len(args) == 1 {
			id, err := a.sandboxID(args[0])
			if err != nil {
				return nil, nil, err
			}
			r, err := c.SandboxAIUsage(ctx, id, days)
			if err != nil {
				return nil, nil, err
			}
			return r, func() { a.table(hdr, rowsOf(r.Usage)) }, nil
		}
		r, err := c.AIUsage(ctx, days, profile)
		if err != nil {
			return nil, nil, err
		}
		return r, func() {
			rows := [][]string{}
			for _, s := range r.Sandboxes {
				rows = append(rows, []string{s.SandboxID, strconv.FormatInt(s.Totals.Requests, 10), strconv.FormatInt(s.Totals.InputTokens, 10), strconv.FormatInt(s.Totals.OutputTokens, 10), yesno(s.Blocked)})
			}
			a.table([]string{"SANDBOX", "REQUESTS", "IN", "OUT", "BLOCKED"}, rows)
		}, nil
	})
	usage.Flags().IntVar(&days, "days", 0, "last N days (default 30)")
	block := func(b bool) *cobra.Command {
		use := map[bool]string{true: "block", false: "unblock"}[b]
		return run(use+" <id>", map[bool]string{true: "Refuse the AI placeholders of a sandbox", false: "Accept the AI placeholders of a sandbox again"}[b],
			"ship ai "+use+" sb_f7k2q9hd", cobra.ExactArgs(1), func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
				id, err := a.sandboxID(args[0])
				if err != nil {
					return nil, nil, err
				}
				if err := c.SetAIAccess(ctx, id, b); err != nil {
					return nil, nil, err
				}
				return map[string]any{"event": use + "ed", "id": id, "blocked": b}, func() { a.printf("%s: AI access %sed\n", id, use) }, nil
			})
	}
	cmd.AddCommand(profiles, prof, accounts, addAccount, switchAcct, forget, proxy, usage, block(true), block(false))
	return cmd
}

package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

// simpleCmd builds a leaf command that calls fn and prints its value (JSON) or human output.
func (a *App) simpleCmd(use, short string, args cobra.PositionalArgs, ex []string, fn func(ctx context.Context, c *client.Client, args []string) (any, func(), error)) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Example: example(ex...), Args: args, RunE: func(cmd *cobra.Command, args []string) error {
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

func (a *App) cmdAPIKey() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "api-key",
		Short: "Create and manage scoped API keys (for CI, SDKs, other agents)",
		Example: example("ship api-key create ci --preset ci --ttl 90d", "ship api-key create bot --action sandbox.read --action sandbox.exec --sandbox sb_f7k2q9hd --ttl 7d",
			"ship api-key list", "ship api-key rotate key_123", "ship api-key revoke key_123"),
	}
	var preset, ttl string
	var actions, sandboxes, envs []string
	create := a.simpleCmd("create <name>", "Create a key (the secret is shown once)", cobra.ExactArgs(1),
		[]string{"ship api-key create ci --preset ci", "ship api-key create bot --action sandbox.exec --sandbox sb_f7k2q9hd --ttl 7d"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			if preset != "" && len(actions) > 0 {
				return nil, nil, usagef("use --preset or --action, not both")
			}
			var acts []string
			for _, x := range actions {
				acts = append(acts, strings.Split(x, ",")...)
			}
			for i, s := range sandboxes {
				id, err := a.sandboxID(s)
				if err != nil {
					return nil, nil, err
				}
				sandboxes[i] = id
			}
			r, err := c.CreateAPIKey(ctx, &api.CreateAPIKeyRequest{Name: args[0], Preset: preset, Actions: acts, SandboxIDs: sandboxes, EnvironmentIDs: envs, TTL: ttl})
			if err != nil {
				return nil, nil, err
			}
			return r, func() {
				a.printf("%s\n", r.Secret)
				a.info("key %s created; the secret above is shown once\n", r.APIKey.ID)
			}, nil
		})
	f := create.Flags()
	f.StringVar(&preset, "preset", "", "full, ci, readonly or agent")
	f.StringArrayVar(&actions, "action", nil, "allowed action, e.g. sandbox.exec (repeatable or comma-separated)")
	f.StringArrayVar(&actions, "actions", nil, "alias of --action")
	f.StringArrayVar(&sandboxes, "sandbox", nil, "only this sandbox (repeatable)")
	f.StringArrayVar(&envs, "env", nil, "only this environment id (repeatable)")
	f.StringVar(&ttl, "ttl", "", "lifetime: 7d, 90d (default), 720h, or never")
	_ = f.MarkHidden("actions")
	var all bool
	list := a.simpleCmd("list", "List keys with scope, expiry and last use", cobra.NoArgs, []string{"ship api-key list", "ship api-key list --all --json"},
		func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
			l, err := c.ListAPIKeys(ctx, all)
			if err != nil {
				return nil, nil, err
			}
			return l, func() {
				rows := [][]string{}
				for _, k := range l.APIKeys {
					exp := "never"
					if k.ExpiresAt != nil {
						exp = k.ExpiresAt.Local().Format("2006-01-02")
					}
					last := ""
					if k.LastUsedAt != nil {
						last = ago(*k.LastUsedAt)
					}
					rows = append(rows, []string{k.ID, k.Name, k.KeyPrefix + "..." + k.KeyLastFour, strings.Join(k.Scope.Actions, ","), exp, last, strconv.FormatInt(k.Requests, 10)})
				}
				a.table([]string{"ID", "NAME", "KEY", "ACTIONS", "EXPIRES", "LAST USED", "REQUESTS"}, rows)
			}, nil
		})
	list.Flags().BoolVar(&all, "all", false, "also the per-sandbox machine keys")
	rotate := a.simpleCmd("rotate <id>", "Replace the secret of a key (shown once)", cobra.ExactArgs(1), []string{"ship api-key rotate key_123"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			r, err := c.RotateAPIKey(ctx, args[0])
			if err != nil {
				return nil, nil, err
			}
			return r, func() { a.printf("%s\n", r.Secret) }, nil
		})
	revoke := a.simpleCmd("revoke <id>", "Revoke a key", cobra.ExactArgs(1), []string{"ship api-key revoke key_123"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			if err := c.RevokeAPIKey(ctx, args[0]); err != nil {
				return nil, nil, err
			}
			return map[string]any{"event": "revoked", "id": args[0]}, func() { a.printf("revoked %s\n", args[0]) }, nil
		})
	revoke.Flags().BoolP("yes", "y", false, "accepted for scripts; this command does not ask")
	usage := a.simpleCmd("usage <id>", "30-day requests and resources created by a key", cobra.ExactArgs(1), []string{"ship api-key usage key_123"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			u, err := c.APIKeyUsage(ctx, args[0])
			if err != nil {
				return nil, nil, err
			}
			return u, func() {
				a.kv("key", u.APIKey.Name, "requests (30d)", strconv.FormatInt(u.APIKey.Requests, 10))
				rows := [][]string{}
				for _, r := range u.CreatedResources {
					rows = append(rows, []string{r.Kind, r.ID, r.Name, r.State, ago(r.CreatedAt)})
				}
				if len(rows) > 0 {
					a.table([]string{"KIND", "ID", "NAME", "STATE", "CREATED"}, rows)
				}
			}, nil
		})
	cmd.AddCommand(create, list, rotate, revoke, usage)
	return cmd
}

func (a *App) cmdWebhook() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "webhook",
		Short: "Get signed POSTs when sandboxes become ready, fail, stop...",
		Example: example("ship webhook create https://example.com/hooks/ship --name prod --event ready --event error",
			"ship webhook list", "ship webhook rotate wh_123", "ship webhook remove wh_123"),
	}
	var name string
	var events []string
	create := a.simpleCmd("create <url>", "Register a webhook (the signing secret is shown once)", cobra.ExactArgs(1),
		[]string{"ship webhook create https://example.com/hooks/ship --event ready,error,archived"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			var evs []string
			for _, e := range events {
				for _, x := range strings.Split(e, ",") {
					if x = strings.TrimSpace(x); x != "" && !strings.Contains(x, ".") {
						x = "sandbox." + x
					}
					if x != "" {
						evs = append(evs, x)
					}
				}
			}
			req := &api.WebhookRequest{URL: args[0], Events: evs}
			if name != "" {
				req.Name = &name
			}
			r, err := c.CreateWebhook(ctx, req)
			if err != nil {
				return nil, nil, err
			}
			return r, func() {
				a.printf("%s\n", r.Secret)
				a.info("webhook %s created; the signing secret above is shown once\n", r.Webhook.ID)
			}, nil
		})
	create.Flags().StringVar(&name, "name", "", "display name")
	create.Flags().StringArrayVar(&events, "event", nil, "ready, error, archived, hydrated, degraded, recovered, prompt.finished (default: all lifecycle events)")
	list := a.simpleCmd("list", "List webhooks", cobra.NoArgs, []string{"ship webhook list"},
		func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
			l, err := c.ListWebhooks(ctx)
			if err != nil {
				return nil, nil, err
			}
			return l, func() {
				rows := [][]string{}
				for _, w := range l.Webhooks {
					rows = append(rows, []string{w.ID, str(w.Name), w.URL, strings.Join(w.Events, ",")})
				}
				a.table([]string{"ID", "NAME", "URL", "EVENTS"}, rows)
			}, nil
		})
	remove := a.simpleCmd("remove <id>", "Delete a webhook", cobra.ExactArgs(1), []string{"ship webhook remove wh_123"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			if err := c.DeleteWebhook(ctx, args[0]); err != nil {
				return nil, nil, err
			}
			return map[string]any{"event": "deleted", "id": args[0]}, func() { a.printf("deleted %s\n", args[0]) }, nil
		})
	remove.Aliases = []string{"rm", "delete"}
	remove.Flags().BoolP("yes", "y", false, "accepted for scripts; this command does not ask")
	rotate := a.simpleCmd("rotate <id>", "Replace the signing secret (shown once)", cobra.ExactArgs(1), []string{"ship webhook rotate wh_123"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			r, err := c.RotateWebhookSecret(ctx, args[0])
			if err != nil {
				return nil, nil, err
			}
			return r, func() { a.printf("%s\n", r.Secret) }, nil
		})
	cmd.AddCommand(create, list, remove, rotate)
	return cmd
}

func (a *App) cmdTelemetry() *cobra.Command {
	show := func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
		t, err := c.Telemetry(ctx)
		if err != nil {
			return nil, nil, err
		}
		return t, func() { a.printTelemetry(t) }, nil
	}
	cmd := a.simpleCmd("telemetry", "Export metrics and lifecycle events to an OTLP/HTTP endpoint", cobra.NoArgs,
		[]string{"ship telemetry", "ship telemetry set https://otlp.example.com -H api-key=$KEY", "ship telemetry unset"}, show)
	get := a.simpleCmd("get", "Show the export and its last result", cobra.NoArgs, []string{"ship telemetry get"}, show)
	var headers []string
	set := a.simpleCmd("set <endpoint>", "Replace the export and send a test export", cobra.ExactArgs(1),
		[]string{"ship telemetry set https://otlp.datadoghq.com -H dd-api-key=$DD_API_KEY"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			h, err := parseKV(headers)
			if err != nil {
				return nil, nil, err
			}
			t, err := c.SetTelemetry(ctx, &api.TelemetryRequest{Endpoint: args[0], Headers: h})
			if err != nil {
				return nil, nil, err
			}
			return t, func() { a.printTelemetry(t) }, nil
		})
	set.Flags().StringArrayVarP(&headers, "header", "H", nil, "header KEY=VALUE (repeatable; stored encrypted)")
	unset := a.simpleCmd("unset", "Remove the export", cobra.NoArgs, []string{"ship telemetry unset"},
		func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
			if err := c.DeleteTelemetry(ctx); err != nil {
				return nil, nil, err
			}
			return map[string]any{"event": "telemetry_removed"}, func() { a.printf("telemetry export removed\n") }, nil
		})
	cmd.AddCommand(get, set, unset)
	return cmd
}

func (a *App) printTelemetry(t *api.TelemetryResponse) {
	if t.Telemetry == nil {
		a.printf("no telemetry export\n")
		return
	}
	last, lastErr := "", ""
	if t.Telemetry.LastExportAt != nil {
		last = ago(*t.Telemetry.LastExportAt)
	}
	if t.Telemetry.LastError != nil {
		lastErr = t.Telemetry.LastError.Message
	}
	test := ""
	if t.Test != nil {
		test = map[bool]string{true: "ok", false: "failed " + str(t.Test.Message)}[t.Test.OK]
	}
	a.kv("endpoint", t.Telemetry.Endpoint, "headers", strings.Join(t.Telemetry.Headers, ", "), "last export", last, "last error", lastErr, "test", test)
}

func (a *App) cmdOrg() *cobra.Command {
	status := func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
		me, err := c.Me(ctx)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"ok": true, "type": "org.active", "active": me.ActiveOrg}, func() {
			if me.ActiveOrg == nil {
				a.printf("personal account\n")
				return
			}
			a.printf("%s (%s, %s)\n", me.ActiveOrg.Name, me.ActiveOrg.ID, me.ActiveOrg.Type)
		}, nil
	}
	cmd := a.simpleCmd("org", "Organizations: which wallet new sandboxes bill, members, invites", cobra.NoArgs,
		[]string{"ship org", "ship org list", "ship org switch acme", "ship org switch personal", "ship --org acme new",
			"ship org invite dana", "ship org default-visibility private"}, status)
	list := a.simpleCmd("list", "List your organizations", cobra.NoArgs, []string{"ship org list"},
		func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
			l, err := c.ListOrgs(ctx)
			if err != nil {
				return nil, nil, err
			}
			return l, func() {
				rows := [][]string{}
				for _, o := range l.Orgs {
					act := ""
					if o.Active {
						act = "active"
					}
					rows = append(rows, []string{o.ID, o.Name, o.Type, o.Role, strconv.Itoa(o.MemberCount), act})
				}
				a.table([]string{"ID", "NAME", "TYPE", "ROLE", "MEMBERS", ""}, rows)
			}, nil
		})
	newOrg := a.simpleCmd("new <name>", "Create an organization", cobra.ExactArgs(1), []string{`ship org new "Acme"`},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			r, err := c.CreateOrg(ctx, args[0])
			if err != nil {
				return nil, nil, err
			}
			return r, func() { a.printf("created %s (%s)\n", r.Org.Name, r.Org.ID) }, nil
		})
	newOrg.Aliases = []string{"create"}
	sw := a.simpleCmd("switch <org|personal>", "Bill new sandboxes to this org from now on", cobra.ExactArgs(1), []string{"ship org switch acme", "ship org switch personal"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			r, err := c.SetActiveOrg(ctx, args[0])
			if err != nil {
				return nil, nil, err
			}
			return r, func() { a.printf("active: %s (%s)\n", r.Active.Name, r.Active.Type) }, nil
		})
	orgArg := func(ctx context.Context, c *client.Client) (string, error) {
		if a.org != "" {
			return a.org, nil
		}
		me, err := c.Me(ctx)
		if err != nil {
			return "", err
		}
		if me.ActiveOrg == nil {
			return "", usagef("no active org: pass --org")
		}
		return me.ActiveOrg.ID, nil
	}
	members := a.simpleCmd("members", "List the members of the org in scope", cobra.NoArgs, []string{"ship org members", "ship --org acme org members"},
		func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
			org, err := orgArg(ctx, c)
			if err != nil {
				return nil, nil, err
			}
			m, err := c.OrgMembers(ctx, org)
			if err != nil {
				return nil, nil, err
			}
			return m, func() {
				rows := [][]string{}
				for _, x := range m.Members {
					capd := ""
					if x.UsageCapDollars != nil {
						capd = fmt.Sprintf("$%.2f", *x.UsageCapDollars)
					}
					rows = append(rows, []string{x.UserID, x.Login, x.Role, capd, ago(x.JoinedAt)})
				}
				a.table([]string{"USER-ID", "LOGIN", "ROLE", "CAP", "JOINED"}, rows)
			}, nil
		})
	var role string
	invite := a.simpleCmd("invite <login|email>", "Invite someone (owner only); prints an invite code", cobra.ExactArgs(1), []string{"ship org invite dana", "ship org invite dana@example.com --role owner"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			org, err := orgArg(ctx, c)
			if err != nil {
				return nil, nil, err
			}
			r, err := c.InviteMember(ctx, org, &api.InviteRequest{Login: args[0], Role: role})
			if err != nil {
				return nil, nil, err
			}
			return r, func() {
				a.printf("%s\n", r.InviteCode)
				a.info("they join with: ship org join %s\n", r.InviteCode)
			}, nil
		})
	invite.Flags().StringVar(&role, "role", "", "member (default) or owner")
	join := a.simpleCmd("join <invite-code>", "Join an organization", cobra.ExactArgs(1), []string{"ship org join inv_123"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			r, err := c.JoinOrg(ctx, args[0])
			if err != nil {
				return nil, nil, err
			}
			return r, func() { a.printf("joined %s\n", r.Org.Name) }, nil
		})
	vis := a.simpleCmd("default-visibility [private|shared]", "Show or set whether new org sandboxes are private", cobra.MaximumNArgs(1),
		[]string{"ship org default-visibility", "ship org default-visibility private"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			org, err := orgArg(ctx, c)
			if err != nil {
				return nil, nil, err
			}
			if len(args) == 0 {
				l, err := c.ListOrgs(ctx)
				if err != nil {
					return nil, nil, err
				}
				for _, o := range l.Orgs {
					if o.ID == org || o.Name == org {
						v := map[bool]string{true: "private", false: "shared"}[o.NewSandboxesPrivate]
						return map[string]any{"org": o.ID, "defaultVisibility": v}, func() { a.printf("%s\n", v) }, nil
					}
				}
				return nil, nil, usagef("org %s not found", org)
			}
			var private bool
			switch args[0] {
			case "private":
				private = true
			case "shared":
			default:
				return nil, nil, usagef("want private or shared")
			}
			r, err := c.UpdateOrg(ctx, org, &api.OrgRequest{NewSandboxesPrivate: &private})
			if err != nil {
				return nil, nil, err
			}
			return r, func() { a.printf("new sandboxes are %s\n", args[0]) }, nil
		})
	cmd.AddCommand(list, newOrg, sw, members, invite, join, vis)
	return cmd
}

func (a *App) cmdLimits() *cobra.Command {
	return a.simpleCmd("limits", "Show plan limits, start windows, machine types and free capacity", cobra.NoArgs,
		[]string{"ship limits", "ship limits --json | jq .canStart"},
		func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
			l, err := c.Limits(ctx)
			if err != nil {
				return nil, nil, err
			}
			return l, func() {
				a.kv("plan", l.Plan, "can start", yesno(l.CanStart), "blocked", str(l.StartBlockedReason),
					"active", fmt.Sprintf("%d of %d sandboxes", l.ActiveSandboxes, l.MaxActiveSandboxes),
					"usage", fmt.Sprintf("%s of %s included", human(time.Duration(l.UsedSeconds)*time.Second), human(time.Duration(l.IncludedSeconds)*time.Second)),
					"saved snapshots", fmt.Sprintf("%d of %d", l.SavedSnapshots.Used, l.SavedSnapshots.Limit),
					"wallet", fmt.Sprintf("$%.2f", l.WalletDollars))
				for _, w := range []string{"minute", "hour", "day"} {
					if s, ok := l.Starts[w]; ok {
						a.kv("starts/"+w, fmt.Sprintf("%d of %d", s.Used, s.Limit))
					}
				}
				rows := [][]string{}
				for _, m := range l.MachineTypes {
					rows = append(rows, []string{m.Type, strconv.Itoa(m.VCPU), strconv.Itoa(m.MemoryGB), strconv.Itoa(m.DiskGB), fmt.Sprintf("$%.3f", m.PricePerHour), yesno(m.Available)})
				}
				a.printf("\n")
				a.table([]string{"TYPE", "VCPU", "RAM GB", "DISK GB", "PER HOUR", "AVAILABLE"}, rows)
			}, nil
		})
}

func (a *App) cmdUsage() *cobra.Command {
	var since, untilS string
	cmd := a.simpleCmd("usage [id]", "Compute usage and cost of the account or of one sandbox", cobra.MaximumNArgs(1),
		[]string{"ship usage", "ship usage sb_f7k2q9hd", "ship usage --since 2026-09-01 --until 2026-10-01 --json"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			s, err := parseTime(since)
			if err != nil {
				return nil, nil, err
			}
			u, err := parseTime(untilS)
			if err != nil {
				return nil, nil, err
			}
			if len(args) == 1 {
				id, err := a.sandboxID(args[0])
				if err != nil {
					return nil, nil, err
				}
				r, err := c.SandboxUsage(ctx, id, s, u)
				if err != nil {
					return nil, nil, err
				}
				return r, func() {
					a.kv("sandbox", r.SandboxID, "type", r.SandboxType, "time", human(time.Duration(r.Seconds)*time.Second), "cost", money(r.Dollars), "running", yesno(r.Running))
				}, nil
			}
			r, err := c.Usage(ctx, s, u)
			if err != nil {
				return nil, nil, err
			}
			return r, func() {
				a.kv("since", r.Since.Local().Format(time.DateOnly), "time", human(time.Duration(r.Seconds)*time.Second), "cost", money(r.Dollars))
				rows := [][]string{}
				for _, x := range r.Sandboxes {
					rows = append(rows, []string{x.SandboxID, x.SandboxType, human(time.Duration(x.Seconds) * time.Second), money(x.Dollars)})
				}
				if len(rows) > 0 {
					a.printf("\n")
					a.table([]string{"SANDBOX", "TYPE", "TIME", "COST"}, rows)
				}
			}, nil
		})
	cmd.Flags().StringVar(&since, "since", "", "from (2026-09-01, RFC 3339 or Unix seconds)")
	cmd.Flags().StringVar(&untilS, "until", "", "until (default now)")
	return cmd
}

func (a *App) cmdDataRetention() *cobra.Command {
	show := func(r *api.DataRetention) func() {
		return func() {
			a.kv("zero data retention", yesno(r.Enabled), "snapshots off", yesno(r.SnapshotsOff), "monitoring off", yesno(r.MonitoringOff),
				"stopped disks kept", fmt.Sprintf("%d days", r.RetentionDays))
		}
	}
	status := func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
		r, err := c.DataRetention(ctx)
		if err != nil {
			return nil, nil, err
		}
		return r, show(r), nil
	}
	cmd := a.simpleCmd("data-retention", "Show or tighten what Ship keeps (zero data retention)", cobra.NoArgs,
		[]string{"ship data-retention status", "ship data-retention enable --yes", "ship data-retention snapshots-off"}, status)
	st := a.simpleCmd("status", "Show the policy", cobra.NoArgs, []string{"ship data-retention status"}, status)
	var yes bool
	set := func(use, short string, req func() *api.DataRetentionRequest) *cobra.Command {
		return a.simpleCmd(use, short, cobra.NoArgs, []string{"ship data-retention " + use + " --yes"},
			func(ctx context.Context, c *client.Client, _ []string) (any, func(), error) {
				if !yes {
					return nil, nil, usagef("this deletes data and cannot be undone: pass --yes")
				}
				r, err := c.SetDataRetention(ctx, req())
				if err != nil {
					return nil, nil, err
				}
				return r, show(r), nil
			})
	}
	t := true
	enable := set("enable", "Delete every sandbox's data at each stop (cannot be undone)", func() *api.DataRetentionRequest {
		return &api.DataRetentionRequest{Enabled: &t, Confirmation: "DELETE MY DATA"}
	})
	snapOff := set("snapshots-off", "Stop taking snapshots of your sandboxes", func() *api.DataRetentionRequest {
		return &api.DataRetentionRequest{SnapshotsOff: &t}
	})
	monOff := set("monitoring-off", "Stop keeping command output, process lists and metrics", func() *api.DataRetentionRequest {
		return &api.DataRetentionRequest{MonitoringOff: &t}
	})
	for _, c := range []*cobra.Command{enable, snapOff, monOff} {
		c.Flags().BoolVarP(&yes, "yes", "y", false, "confirm")
	}
	cmd.AddCommand(st, enable, snapOff, monOff)
	return cmd
}

func (a *App) cmdDeletion() *cobra.Command {
	cmd := &cobra.Command{Use: "deletion", Short: "Follow deletion operations", Example: example("ship deletion status del_0123")}
	cmd.AddCommand(a.simpleCmd("status <operation-id>", "Show the state of a deletion", cobra.ExactArgs(1), []string{"ship deletion status del_0123"},
		func(ctx context.Context, c *client.Client, args []string) (any, func(), error) {
			r, err := c.DeletionOperation(ctx, args[0])
			if err != nil {
				return nil, nil, err
			}
			return r, func() {
				if op := r.Operation; op != nil {
					a.kv("operation", op.ID, "kind", op.Kind, "target", op.TargetID, "status", op.Status, "stage", op.Stage, "requested", ago(op.RequestedAt))
				}
			}, nil
		}))
	return cmd
}

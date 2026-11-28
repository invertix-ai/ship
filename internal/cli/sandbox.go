package cli

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

// sandboxEvent is one JSON line of `ship new` and `ship fork`.
type sandboxEvent struct {
	Event   string       `json:"event"` // created | ready | error
	ID      string       `json:"id"`
	Name    string       `json:"name,omitempty"`
	State   string       `json:"state,omitempty"`
	Error   string       `json:"error,omitempty"`
	Code    string       `json:"code,omitempty"`
	Sandbox *api.Sandbox `json:"sandbox,omitempty"`
}

func (a *App) cmdNew() *cobra.Command {
	var (
		typ, from, name, envName, ttl, setup, visibility, image string
		labels, envs, files, hosts                              []string
		noEnv, noAutoStop, failFast, wait, noWait               bool
		noSnapshots, noMonitoring                               bool
		count                                                   int
		nf                                                      netFlags
	)
	cmd := &cobra.Command{
		Use:   "new",
		Short: "Create a sandbox (waits until it is ready)",
		Long: `Create a sandbox and wait until it accepts commands. With --json it prints JSON Lines:
{"event":"created",...} then {"event":"ready",...} for each sandbox. The new id becomes
"current". Sandboxes stop automatically 1 hour after start unless --ttl or --no-auto-stop.`,
		Example: example(
			"ship new",
			"ship new --type large --name api-worker --label team=core",
			"ship new --from web-stack --count 5",
			"ship new --env NODE_ENV=test --ttl 2h --network allow --allow github.com",
			"ship new --setup ./setup.sh --file /home/user/.npmrc=./.npmrc",
			`id=$(ship new --json | jq -r 'select(.event=="ready") | .id')`,
		),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			req := &api.CreateSandboxRequest{
				Type: typ, From: from, Name: name, Environment: envName, NoEnv: noEnv, NoAutoStop: noAutoStop,
				FailFast: failFast, Count: count, Visibility: visibility, Image: image, Org: a.org,
			}
			if req.Labels, err = parseKV(labels); err != nil {
				return err
			}
			if req.Env, err = parseKV(envs); err != nil {
				return err
			}
			if ttl != "" {
				n, err := parseTTL(ttl)
				if err != nil {
					return err
				}
				req.TTLSeconds = &n
			}
			if noSnapshots {
				f := false
				req.Snapshots = &f
			}
			if noMonitoring {
				f := false
				req.Monitoring = &f
			}
			if setup != "" {
				b, err := os.ReadFile(setup)
				if err != nil {
					return err
				}
				req.SetupScript = string(b)
			}
			for _, f := range files {
				remote, local, ok := strings.Cut(f, "=")
				if !ok {
					return usagef("--file wants REMOTE_PATH=LOCAL_FILE, got %q", f)
				}
				b, err := os.ReadFile(local)
				if err != nil {
					return err
				}
				req.Files = append(req.Files, api.FileSpec{Path: remote, Content: string(b)})
			}
			for _, h := range hosts {
				p, opt, _ := strings.Cut(h, ":")
				port, err := strconv.Atoi(p)
				if err != nil {
					return usagef("--host wants PORT or PORT:public, got %q", h)
				}
				req.HostedPorts = append(req.HostedPorts, api.HostedPortSpec{Port: port, Public: opt == "public"})
			}
			if req.Network, err = nf.request(ctx, c); err != nil {
				return err
			}
			resp, err := c.CreateSandbox(ctx, req)
			if err != nil {
				return err
			}
			sbs := resp.Sandboxes
			if len(sbs) == 0 {
				sbs = []api.Sandbox{resp.Sandbox}
			}
			a.setCurrent(sbs[len(sbs)-1].ID)
			return a.announce(ctx, c, sbs, wait && !noWait)
		},
	}
	f := cmd.Flags()
	f.StringVar(&typ, "type", "", "machine size: small, default, large, xlarge")
	f.StringVar(&from, "from", "", "start from a saved snapshot name or a share code (shc_...)")
	f.StringVar(&name, "name", "", "display name")
	f.StringArrayVar(&labels, "label", nil, "label KEY=VALUE (repeatable)")
	f.StringArrayVarP(&envs, "env", "e", nil, "environment variable KEY=VALUE (repeatable)")
	f.StringVar(&envName, "environment", "", "environment (name or id) to start from; default: your default environment")
	f.BoolVar(&noEnv, "no-env", false, "inject none of your stored secrets")
	f.BoolVar(&noAutoStop, "no-auto-stop", false, "never stop automatically")
	f.StringVar(&ttl, "ttl", "", "auto-stop after this long (seconds, or 30m, 2h, 7d); default 1h")
	f.StringVar(&setup, "setup", "", "run this local script file as root on first boot")
	f.StringArrayVar(&files, "file", nil, "write a file: REMOTE_PATH=LOCAL_FILE (repeatable)")
	f.StringArrayVar(&hosts, "host", nil, "expose a port at start: PORT or PORT:public (repeatable)")
	f.IntVar(&count, "count", 0, "create this many sandboxes")
	f.BoolVar(&failFast, "fail-fast", false, "fail at once (no_ready_machine) unless a machine is free now")
	f.BoolVar(&wait, "wait", true, "wait until ready")
	f.BoolVar(&noWait, "no-wait", false, "return after the created event")
	f.BoolVar(&noSnapshots, "no-snapshots", false, "never snapshot (stopping erases it)")
	f.BoolVar(&noMonitoring, "no-monitoring", false, "keep no command output, process list or metrics")
	f.StringVar(&visibility, "visibility", "", "org sandboxes: private or shared")
	f.StringVar(&image, "image", "", "base image name (default ubuntu-24.04)")
	addNetFlags(cmd, &nf, false)
	return cmd
}

func addNetFlags(cmd *cobra.Command, nf *netFlags, withMode bool) {
	f := cmd.Flags()
	if !withMode {
		f.StringVar(&nf.mode, "network", "", "outbound policy: open, deny, allow or environment")
	}
	f.StringArrayVar(&nf.allow, "allow", nil, "allowed destination: domain (*.example.com ok), IP or CIDR (repeatable; implies allow)")
	f.StringVar(&nf.inbound, "inbound", "", "who can connect in: open or ship-only")
	f.StringArrayVar(&nf.allowFrom, "allow-from", nil, "address that keeps SSH and raw ports: IP, CIDR or me (repeatable; implies --inbound ship-only)")
}

// announce prints created events, then waits for each sandbox and prints ready events.
func (a *App) announce(ctx context.Context, c *client.Client, sbs []api.Sandbox, wait bool) error {
	for i := range sbs {
		sb := &sbs[i]
		a.out(sandboxEvent{Event: "created", ID: sb.ID, Name: sb.Name, State: string(sb.State), Sandbox: sb}, func() {
			a.printf("created  %s  %s  (%s)\n", sb.ID, sb.Name, sb.State)
		})
	}
	if !wait {
		return nil
	}
	if len(sbs) > 1 {
		a.info("waiting for %d sandboxes...\n", len(sbs))
	} else {
		a.info("waiting for %s to be ready...\n", sbs[0].ID)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	for i := range sbs {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			sb, err := c.WaitReady(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				ev := sandboxEvent{Event: "error", ID: id, Error: err.Error()}
				if e, ok := client.AsError(err); ok {
					ev.Error, ev.Code = e.Message, e.Code
				}
				a.out(ev, func() { fmt.Fprintf(a.Stderr, "failed   %s  %s\n", id, ev.Error) })
				return
			}
			a.out(sandboxEvent{Event: "ready", ID: sb.ID, Name: sb.Name, State: string(sb.State), Sandbox: sb}, func() {
				a.printf("ready    %s  %s  %s, %d vCPU, %d GB  auto-stop %s\n", sb.ID, sb.Name, sb.Type, sb.VCPU, sb.MemoryGB, until(sb.ArchiveAfter))
			})
		}(sbs[i].ID)
	}
	wg.Wait()
	if firstErr != nil {
		return exitWith(1)
	}
	if !a.json && len(sbs) == 1 {
		a.info("next: ship exec %s \"uname -a\"   |   ship ssh %s\n", sbs[0].ID, sbs[0].ID)
	}
	return nil
}

func (a *App) cmdList() *cobra.Command {
	var all bool
	var state string
	var labels []string
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List sandboxes",
		Example: example("ship list", "ship list --state ready,idle", "ship list --label team=core --json", "ship list --all"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			lbl, err := parseKV(labels)
			if err != nil {
				return err
			}
			sbs, err := c.ListAllSandboxes(cmd.Context(), &client.ListSandboxesOptions{State: state, Labels: lbl, All: all})
			if err != nil {
				return err
			}
			a.out(map[string]any{"ok": true, "type": "sandbox.list", "sandboxes": nonNil(sbs)}, func() {
				if len(sbs) == 0 {
					a.printf("no sandboxes (create one with `ship new`)\n")
					return
				}
				sort.Slice(sbs, func(i, j int) bool { return sbs[i].CreatedAt.After(sbs[j].CreatedAt) })
				rows := make([][]string, 0, len(sbs))
				for _, s := range sbs {
					cur := ""
					if s.ID == a.cfg.Current {
						cur = "*"
					}
					stop := until(s.ArchiveAfter)
					if !s.State.Live() {
						stop = "-"
					}
					rows = append(rows, []string{s.ID + cur, s.Name, string(s.State), s.Type, ago(s.CreatedAt), stop, money(s.Cost.Dollars)})
				}
				a.table([]string{"ID", "NAME", "STATE", "TYPE", "CREATED", "AUTO-STOP", "COST"}, rows)
			})
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "every sandbox you can see in the org, not only yours")
	cmd.Flags().StringVar(&state, "state", "", "only these states, comma-separated (ready, idle, running, archived, error, provisioning)")
	cmd.Flags().StringArrayVar(&labels, "label", nil, "only sandboxes with label KEY=VALUE (repeatable)")
	return cmd
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (a *App) cmdInfo() *cobra.Command {
	return &cobra.Command{
		Use:     "info [id]",
		Short:   "Show a sandbox",
		Example: example("ship info sb_f7k2q9hd", "ship info current --json | jq .sandbox.state"),
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			sb, err := c.GetSandbox(cmd.Context(), id)
			if err != nil {
				return err
			}
			a.out(api.SandboxResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.info"}, Sandbox: *sb}, func() { a.printSandbox(sb) })
			return nil
		},
	}
}

func (a *App) printSandbox(sb *api.Sandbox) {
	labels := make([]string, 0, len(sb.Labels))
	for k, v := range sb.Labels {
		labels = append(labels, k+"="+v)
	}
	sort.Strings(labels)
	var ports []string
	for _, p := range sb.HostedPorts {
		ports = append(ports, fmt.Sprintf("%d %s", p.Port, p.URL))
	}
	a.kv(
		"id", sb.ID, "name", sb.Name, "state", string(sb.State), "error", str(sb.Error),
		"health", sb.Health+" "+str(sb.HealthReason),
		"machine", fmt.Sprintf("%s (%d vCPU, %d GB RAM, %d GB disk)", sb.Type, sb.VCPU, sb.MemoryGB, sb.DiskGB),
		"created", sb.CreatedAt.Local().Format(time.DateTime)+" ("+ago(sb.CreatedAt)+")",
		"auto-stop", until(sb.ArchiveAfter),
		"labels", strings.Join(labels, " "),
		"network", sb.Network.Mode+" "+strings.Join(sb.Network.Allow, ","),
		"ip", str(sb.IP), "url", str(sb.URL), "desktop", str(sb.DesktopURL),
		"ports", strings.Join(ports, ", "),
		"forked from", str(sb.ForkedFrom), "from snapshot", str(sb.FromSnapshot),
		"cost", fmt.Sprintf("%s (%s)", money(sb.Cost.Dollars), human(time.Duration(sb.Cost.Seconds)*time.Second)),
	)
}

// clientAndID returns the client and the sandbox id from args[0] (or current).
func (a *App) clientAndID(args []string) (*client.Client, string, error) {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	id, err := a.sandboxID(arg)
	if err != nil {
		return nil, "", err
	}
	c, err := a.client()
	return c, id, err
}

func (a *App) cmdRename() *cobra.Command {
	return &cobra.Command{
		Use:     "rename <id> <name>",
		Short:   "Rename a sandbox",
		Example: example(`ship rename sb_f7k2q9hd "api worker"`),
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			sb, err := c.UpdateSandbox(cmd.Context(), id, &api.UpdateSandboxRequest{Name: &args[1]})
			if err != nil {
				return err
			}
			a.out(api.SandboxResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.updated"}, Sandbox: *sb}, func() {
				a.printf("renamed %s to %q\n", sb.ID, sb.Name)
			})
			return nil
		},
	}
}

func (a *App) cmdExtend() *cobra.Command {
	var hours, minutes int
	var ttl string
	var noAutoStop bool
	cmd := &cobra.Command{
		Use:   "extend [id]",
		Short: "Push back the auto-stop of a sandbox",
		Long:  "Set the auto-stop deadline to now plus the given time (default 1 hour), or turn auto-stop off.",
		Example: example("ship extend sb_f7k2q9hd --hours 12", "ship extend --minutes 30",
			"ship extend sb_f7k2q9hd --ttl 7d", "ship extend sb_f7k2q9hd --no-auto-stop"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			req := &api.UpdateSandboxRequest{}
			if noAutoStop {
				t := true
				req.NoAutoStop = &t
			} else {
				secs := hours*3600 + minutes*60
				if ttl != "" {
					if secs, err = parseTTL(ttl); err != nil {
						return err
					}
				}
				if secs == 0 {
					secs = 3600
				}
				req.TTLSeconds = &secs
			}
			sb, err := c.UpdateSandbox(cmd.Context(), id, req)
			if err != nil {
				return err
			}
			a.out(api.SandboxResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.updated"}, Sandbox: *sb}, func() {
				a.printf("%s auto-stop %s\n", sb.ID, until(sb.ArchiveAfter))
			})
			return nil
		},
	}
	cmd.Flags().IntVar(&hours, "hours", 0, "hours from now")
	cmd.Flags().IntVar(&minutes, "minutes", 0, "minutes from now")
	cmd.Flags().StringVar(&ttl, "ttl", "", "time from now (seconds, or 30m, 2h, 7d)")
	cmd.Flags().BoolVar(&noAutoStop, "no-auto-stop", false, "never stop automatically")
	return cmd
}

func (a *App) cmdStop() *cobra.Command {
	var wait, force bool
	var status string
	cmd := &cobra.Command{
		Use:   "stop [id...]",
		Short: "Stop sandboxes (the disk is kept; resume later)",
		Long: `Stop a sandbox. Its disk stays (14 days by default) and ` + "`ship resume`" + ` starts it again;
a quick resume (within about 10 minutes) also keeps memory and processes.`,
		Example: example("ship stop sb_f7k2q9hd", "ship stop sb_a sb_b --wait", "ship stop sb_f7k2q9hd --force",
			"ship stop sb_f7k2q9hd --status stop_3f9a1c2e"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if len(args) == 0 {
				args = []string{""}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			for _, arg := range args {
				id, err := a.sandboxID(arg)
				if err != nil {
					return err
				}
				if status != "" {
					st, err := c.StopStatus(ctx, id, status)
					if err != nil {
						return err
					}
					a.out(st, func() { a.printf("%s  %s  stop %s\n", id, st.Stop.Status, st.Stop.ID) })
					continue
				}
				resp, err := c.StopSandbox(ctx, id, force)
				if err != nil {
					return err
				}
				if wait {
					a.info("waiting for %s to stop...\n", id)
					sb, err := c.WaitStopped(ctx, id)
					if err != nil {
						return err
					}
					resp.Sandbox, resp.Status = sb, string(sb.State)
				}
				a.out(resp, func() { a.printf("%s  %s\n", id, firstNonEmpty(resp.Status, "stopping")) })
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", false, "wait until it is stopped")
	cmd.Flags().BoolVar(&force, "force", false, "stop now, without the final sync and snapshot")
	cmd.Flags().StringVar(&status, "status", "", "show the state of a stop operation instead")
	return cmd
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func (a *App) cmdResume() *cobra.Command {
	var typ, envName, ttl string
	var envs []string
	var noEnv, noAutoStop, failFast, noWait bool
	cmd := &cobra.Command{
		Use:   "resume [id]",
		Short: "Start a stopped sandbox again",
		Example: example("ship resume sb_f7k2q9hd", "ship resume sb_f7k2q9hd --type large --ttl 2h",
			"ship resume --no-wait sb_f7k2q9hd && ship exec sb_f7k2q9hd 'npm test'"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			req := &api.ResumeRequest{Type: typ, Environment: envName, NoEnv: noEnv, NoAutoStop: noAutoStop, FailFast: failFast}
			if req.Env, err = parseKV(envs); err != nil {
				return err
			}
			if ttl != "" {
				n, err := parseTTL(ttl)
				if err != nil {
					return err
				}
				req.TTLSeconds = &n
			}
			ctx := cmd.Context()
			resp, err := c.ResumeSandbox(ctx, id, req)
			if err != nil {
				return err
			}
			if !noWait {
				a.info("waiting for %s to be ready...\n", id)
				sb, err := c.WaitReady(ctx, id)
				if err != nil {
					return err
				}
				resp.Sandbox, resp.Status = sb, string(sb.State)
			}
			a.out(resp, func() { a.printf("%s  %s\n", id, firstNonEmpty(resp.Status, "resuming")) })
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&typ, "type", "", "resume on another machine size")
	f.StringArrayVarP(&envs, "env", "e", nil, "per-sandbox variable KEY=VALUE (replaces the current set)")
	f.StringVar(&envName, "environment", "", "move to this environment")
	f.BoolVar(&noEnv, "no-env", false, "remove stored secrets (cannot be undone)")
	f.StringVar(&ttl, "ttl", "", "auto-stop after this long")
	f.BoolVar(&noAutoStop, "no-auto-stop", false, "never stop automatically")
	f.BoolVar(&failFast, "fail-fast", false, "fail at once unless a machine is free now")
	f.BoolVar(&noWait, "no-wait", false, "return when the resume is accepted")
	return cmd
}

func (a *App) cmdFork() *cobra.Command {
	var typ, name, envName, ttl string
	var envs, labels []string
	var count int
	var noEnv, noAutoStop, failFast, wait, noWait, noMonitoring, cold bool
	var nf netFlags
	cmd := &cobra.Command{
		Use:   "fork [id]",
		Short: "Copy a sandbox into new ones (disk, and memory state when live)",
		Long: `Fork a sandbox. A running source is forked live: memory, running processes, open
programs and the desktop are copied too, and the forks are ready in about a second. The
source pauses for about 2 seconds. A stopped source (or --cold) forks from its disk and
the forks boot. The source is never changed otherwise.
With --json it prints the same JSON Lines as ship new (created, then ready). The last fork becomes "current".
Use forks to run tests in parallel from one prepared sandbox.`,
		Example: example("ship fork sb_f7k2q9hd", "ship fork sb_f7k2q9hd --count 4 --json",
			"ship fork sb_f7k2q9hd --type small -e TENANT=acme --ttl 10m"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			req := &api.ForkRequest{Type: typ, Name: name, Environment: envName, NoEnv: noEnv, NoAutoStop: noAutoStop, FailFast: failFast, Count: count, Cold: cold}
			if req.Env, err = parseKV(envs); err != nil {
				return err
			}
			if req.Labels, err = parseKV(labels); err != nil {
				return err
			}
			if ttl != "" {
				n, err := parseTTL(ttl)
				if err != nil {
					return err
				}
				req.TTLSeconds = &n
			}
			if noMonitoring {
				f := false
				req.Monitoring = &f
			}
			if req.Network, err = nf.request(ctx, c); err != nil {
				return err
			}
			resp, err := c.ForkSandbox(ctx, id, req)
			if err != nil {
				return err
			}
			sbs := resp.Sandboxes
			if len(sbs) == 0 && resp.Sandbox != nil {
				sbs = []api.Sandbox{*resp.Sandbox}
			}
			if len(sbs) == 0 {
				a.out(resp, func() { a.printf("forked %s\n", resp.ID) })
				return nil
			}
			a.setCurrent(sbs[len(sbs)-1].ID)
			return a.announce(ctx, c, sbs, wait && !noWait)
		},
	}
	f := cmd.Flags()
	f.IntVar(&count, "count", 0, "number of forks")
	f.BoolVar(&cold, "cold", false, "copy only the disk and boot (default: copy memory too when the source runs)")
	f.StringVar(&typ, "type", "", "machine size of the forks (another size forks from the disk)")
	f.StringVar(&name, "name", "", "display name")
	f.StringArrayVar(&labels, "label", nil, "label KEY=VALUE (repeatable)")
	f.StringArrayVarP(&envs, "env", "e", nil, "per-sandbox variable KEY=VALUE")
	f.StringVar(&envName, "environment", "", "put the forks on this environment")
	f.BoolVar(&noEnv, "no-env", false, "no stored secrets")
	f.StringVar(&ttl, "ttl", "", "auto-stop after this long")
	f.BoolVar(&noAutoStop, "no-auto-stop", false, "never stop automatically")
	f.BoolVar(&failFast, "fail-fast", false, "fail at once unless machines are free now")
	f.BoolVar(&noMonitoring, "no-monitoring", false, "keep no command output or metrics")
	f.BoolVar(&wait, "wait", true, "wait until ready")
	f.BoolVar(&noWait, "no-wait", false, "return after the created events")
	addNetFlags(cmd, &nf, false)
	return cmd
}

func (a *App) cmdDelete() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id...>",
		Aliases: []string{"rm"},
		Short:   "Delete sandboxes and their disks (cannot be undone)",
		Example: example("ship delete sb_f7k2q9hd --yes", "ship delete self --yes   # from inside a sandbox",
			`ship list --json | jq -r '.sandboxes[].id' | xargs ship delete --yes`),
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.confirm(yes, "Delete "+strings.Join(args, ", ")+" and its disk?"); err != nil {
				return err
			}
			failed := false
			for _, arg := range args {
				id, err := a.sandboxID(arg)
				if err != nil {
					return err
				}
				resp, err := c.DeleteSandbox(cmd.Context(), id)
				if err != nil {
					failed = true
					a.printError(err)
					continue
				}
				if a.cfg.Current == id {
					a.cfg.Current = ""
					_ = a.saveConfig()
				}
				a.out(map[string]any{"event": "deleted", "id": id, "operation": resp.Operation}, func() { a.printf("deleted  %s\n", id) })
			}
			if failed {
				return exitWith(1)
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask")
	return cmd
}

func (a *App) cmdRecover() *cobra.Command {
	return &cobra.Command{
		Use:     "recover [id]",
		Short:   "Restart the machine of a degraded or failed sandbox from its disk",
		Example: example("ship recover sb_f7k2q9hd"),
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			resp, err := c.RecoverSandbox(cmd.Context(), id)
			if err != nil {
				return err
			}
			a.out(resp, func() { a.printf("%s  %s\n", id, firstNonEmpty(resp.Status, "recovering")) })
			return nil
		},
	}
}

func (a *App) cmdShare(share bool) *cobra.Command {
	use, short := "share", "Let every member of the org use a sandbox"
	if !share {
		use, short = "unshare", "Make a sandbox private to you again"
	}
	return &cobra.Command{
		Use:     use + " [id]",
		Short:   short,
		Example: example("ship " + use + " sb_f7k2q9hd"),
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			var resp *api.SandboxResponse
			if share {
				resp, err = c.ShareSandbox(cmd.Context(), id)
			} else {
				resp, err = c.UnshareSandbox(cmd.Context(), id)
			}
			if err != nil {
				return err
			}
			a.out(resp, func() {
				a.printf("%s  visibility %s\n", id, firstNonEmpty(resp.Sandbox.Visibility, map[bool]string{true: "shared", false: "private"}[share]))
			})
			return nil
		},
	}
}

// confirm asks on a terminal unless yes; without a terminal (or in JSON mode) it needs --yes.
func (a *App) confirm(yes bool, question string) error {
	if yes {
		return nil
	}
	if !a.StdinTTY || a.json {
		return usagef("this deletes data: pass --yes when not interactive")
	}
	fmt.Fprintf(a.Stderr, "%s Type yes: ", question)
	var answer string
	fmt.Fscanln(a.Stdin, &answer)
	if answer != "yes" && answer != "y" {
		return fmt.Errorf("aborted")
	}
	return nil
}

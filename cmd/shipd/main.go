// Command shipd is the Ship control plane: REST API, scheduler, lifecycle, edge proxy,
// webhooks, telemetry and dashboard, plus the node runtime driving machines.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/core/wire"
	"github.com/invertix-ai/ship/internal/server"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/internal/telemetry"
	"github.com/invertix-ai/ship/internal/webhooks"
	"github.com/invertix-ai/ship/web"
)

// version is set with -ldflags "-X main.version=..."
var version = "dev"

func main() {
	var cfgPath, logLevel string
	root := &cobra.Command{Use: "shipd", Short: "Ship control plane and node runtime", SilenceUsage: true}
	root.PersistentFlags().StringVar(&cfgPath, "config", "", "config file (default "+config.DefaultPath+")")
	root.PersistentFlags().StringVar(&logLevel, "log-level", "info", "debug | info | warn | error")

	loadCfg := func() (*config.Config, error) { return config.Load(cfgPath) }

	serve := &cobra.Command{Use: "serve", Short: "Run the API server and node runtime (all-in-one)", RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadCfg()
		if err != nil {
			return err
		}
		return runServe(cmd.Context(), cfg, newLogger(logLevel))
	}}

	admin := &cobra.Command{Use: "admin", Short: "Administrative commands (run on the server host)"}
	var login, password, email, name, ttl string
	var isAdmin bool
	createUser := &cobra.Command{Use: "create-user", Short: "Create a user account", RunE: func(cmd *cobra.Command, args []string) error {
		return withCore(cmd.Context(), loadCfg, logLevel, func(ctx context.Context, c *core.Core) error {
			u, err := c.CreateUser(ctx, core.CreateUserOptions{Login: login, Password: password, Email: email, Admin: isAdmin})
			if err != nil {
				return err
			}
			fmt.Printf("created user %s (%s)\n", u.Login, u.ID)
			return nil
		})
	}}
	createUser.Flags().StringVar(&login, "login", "", "login name (required)")
	createUser.Flags().StringVar(&password, "password", "", "password (optional; at least 8 chars)")
	createUser.Flags().StringVar(&email, "email", "", "email")
	createUser.Flags().BoolVar(&isAdmin, "admin", false, "make the user an admin")
	_ = createUser.MarkFlagRequired("login")

	createKey := &cobra.Command{Use: "create-key", Short: "Create a full-scope API key for a user and print it", RunE: func(cmd *cobra.Command, args []string) error {
		var d time.Duration
		if ttl != "" && ttl != "never" {
			var err error
			if d, err = config.ParseDuration(ttl); err != nil {
				return err
			}
		}
		return withCore(cmd.Context(), loadCfg, logLevel, func(ctx context.Context, c *core.Core) error {
			secret, err := c.AdminCreateKey(ctx, login, name, d)
			if err != nil {
				return err
			}
			fmt.Println(secret)
			return nil
		})
	}}
	createKey.Flags().StringVar(&login, "login", "", "login of the user (required)")
	createKey.Flags().StringVar(&name, "name", "admin-created", "key name")
	createKey.Flags().StringVar(&ttl, "ttl", "90d", "lifetime (e.g. 30d, 12h, never)")
	_ = createKey.MarkFlagRequired("login")

	setPassword := &cobra.Command{Use: "set-password", Short: "Set the password of a user", RunE: func(cmd *cobra.Command, args []string) error {
		return withCore(cmd.Context(), loadCfg, logLevel, func(ctx context.Context, c *core.Core) error {
			u, err := c.Store().GetUserByLogin(ctx, login)
			if err != nil {
				return fmt.Errorf("user %s not found", login)
			}
			return c.SetPassword(ctx, u.ID, password)
		})
	}}
	setPassword.Flags().StringVar(&login, "login", "", "login (required)")
	setPassword.Flags().StringVar(&password, "password", "", "new password (required)")
	_ = setPassword.MarkFlagRequired("login")
	_ = setPassword.MarkFlagRequired("password")
	var reason string
	suspend := &cobra.Command{Use: "suspend <login|org_id>", Short: "Suspend an account: block starts and stop its running sandboxes (abuse)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withCore(cmd.Context(), loadCfg, logLevel, func(ctx context.Context, c *core.Core) error {
				org, err := c.OrgForLogin(ctx, args[0])
				if err != nil {
					return err
				}
				if _, err := c.SuspendOrg(ctx, org.ID, reason, true); err != nil {
					return err
				}
				fmt.Printf("suspended %s (%s); the running shipd stops its sandboxes within seconds\n", org.Name, org.ID)
				return nil
			})
		}}
	suspend.Flags().StringVar(&reason, "reason", "", "reason shown to the account (e.g. \"abuse report 2026-11-29: port scan\")")
	unsuspend := &cobra.Command{Use: "unsuspend <login|org_id>", Short: "Lift a suspension", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withCore(cmd.Context(), loadCfg, logLevel, func(ctx context.Context, c *core.Core) error {
				org, err := c.OrgForLogin(ctx, args[0])
				if err != nil {
					return err
				}
				if _, err := c.SuspendOrg(ctx, org.ID, "", false); err != nil {
					return err
				}
				fmt.Printf("unsuspended %s (%s)\n", org.Name, org.ID)
				return nil
			})
		}}
	setPlan := &cobra.Command{Use: "set-plan <login|org_id> <plan>", Short: "Move an account to another plan (e.g. lift the free plan's network and CPU limits)", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withCore(cmd.Context(), loadCfg, logLevel, func(ctx context.Context, c *core.Core) error {
				org, err := c.OrgForLogin(ctx, args[0])
				if err != nil {
					return err
				}
				if _, err := c.SetOrgPlan(ctx, org.ID, args[1]); err != nil {
					return err
				}
				fmt.Printf("%s (%s) is now on plan %s\n", org.Name, org.ID, args[1])
				return nil
			})
		}}
	admin.AddCommand(createUser, createKey, setPassword, suspend, unsuspend, setPlan)

	ver := &cobra.Command{Use: "version", Short: "Print the version", Run: func(cmd *cobra.Command, args []string) {
		fmt.Println("shipd", version)
	}}

	doctor := &cobra.Command{Use: "doctor", Short: "Check driver prerequisites and configuration", RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadCfg()
		if err != nil {
			fmt.Println("FAIL config:", err)
			return err
		}
		return runDoctor(cmd.Context(), cfg)
	}}

	// `shipd --config X` with no subcommand runs serve (deploy/ systemd units use it).
	root.RunE = serve.RunE
	root.AddCommand(serve, admin, ver, doctor, nodeCmd(loadCfg, &logLevel))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := root.ExecuteContext(ctx); err != nil {
		os.Exit(1)
	}
}

func newLogger(level string) *slog.Logger {
	var l slog.Level
	_ = l.UnmarshalText([]byte(level))
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: l}))
}

// openCore builds the store, keyring, driver and core from cfg.
func openCore(ctx context.Context, cfg *config.Config, log *slog.Logger) (*core.Core, *store.Store, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("data dir: %w", err)
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "ship.db"))
	if err != nil {
		return nil, nil, fmt.Errorf("open database: %w", err)
	}
	mk, err := core.LoadOrCreateMasterKey(cfg.MasterKeyFile)
	if err != nil {
		st.Close()
		return nil, nil, fmt.Errorf("master key: %w", err)
	}
	kr, err := core.NewKeyring(mk)
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	nodes, err := buildNodes(ctx, cfg, log)
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	c, err := core.New(core.Options{Config: cfg, Store: st, Keyring: kr, Nodes: nodes, Logger: log, Version: version})
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	return c, st, nil
}

func withCore(ctx context.Context, load func() (*config.Config, error), level string, fn func(context.Context, *core.Core) error) error {
	cfg, err := load()
	if err != nil {
		return err
	}
	// Admin commands only touch the database. They never open the real driver: a second
	// driver instance next to a running shipd would fight over host networking and VMs.
	log := newLogger(level)
	cfg.Driver = "fake"
	cfg.Nodes = nil
	c, st, err := openCore(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer st.Close()
	defer c.Close()
	return fn(ctx, c)
}

func runServe(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	c, st, err := openCore(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer st.Close()
	wh := webhooks.New(st, c.WebhookSecret, log)
	c.SetNotifier(wh)
	tel := telemetry.New(c, log)
	closeServices := wireServices(ctx, c, log)
	defer closeServices()
	if err := c.Start(ctx); err != nil {
		return err
	}
	wh.Start()
	tel.Start()
	// Docs come from the copy embedded in the binary; docsDir (SHIP_DOCS_DIR) overrides it
	// for development.
	oauthSrv, routes := wire.NewOAuth(c, log)
	ciSvc, ciRoutes, err := wire.NewCI(c, wire.CIOptions{AppID: cfg.CI.GitHubAppID, AppSlug: cfg.CI.GitHubAppSlug,
		PrivateKeyFile: cfg.CI.GitHubAppPrivateKeyFile, WebhookSecret: cfg.CI.WebhookSecret}, log)
	if err != nil {
		return err
	}
	routes = append(routes, ciRoutes...)
	go ciSvc.Run(ctx)
	srv := server.New(server.Options{Core: c, Logger: log, Dashboard: web.Handler(), Telemetry: tel, DocsDir: cfg.DocsDir,
		Routes: routes, MCPAuthenticate: oauthSrv.WWWAuthenticate()})
	hs := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 30 * time.Second, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	errCh := make(chan error, 1)
	go func() { errCh <- hs.ListenAndServe() }()
	log.Info("shipd listening", "addr", cfg.Listen, "publicURL", cfg.PublicURL, "hostDomain", cfg.HostDomain, "driver", cfg.Driver, "version", version)
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("shutting down")
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = hs.Shutdown(sctx)
	tel.Close()
	wh.Close()
	c.Close()
	return nil
}

// remarshal converts driverOptions (a YAML map) into a driver config struct.
func remarshal(in map[string]any, out any) error {
	if len(in) == 0 {
		return nil
	}
	b, err := yaml.Marshal(in)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(b, out)
}

func check(ok bool, what, detail string) bool {
	mark := "ok  "
	if !ok {
		mark = "FAIL"
	}
	if detail != "" {
		what += ": " + detail
	}
	fmt.Println(mark, what)
	return ok
}

func runDoctor(ctx context.Context, cfg *config.Config) error {
	good := true
	good = check(true, "config", fmt.Sprintf("listen %s, publicURL %s, hostDomain %s, driver %s", cfg.Listen, cfg.PublicURL, cfg.HostDomain, cfg.Driver)) && good
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		good = check(false, "data dir "+cfg.DataDir, err.Error()) && good
	} else {
		f := filepath.Join(cfg.DataDir, ".doctor")
		err := os.WriteFile(f, []byte("x"), 0o600)
		os.Remove(f)
		good = check(err == nil, "data dir "+cfg.DataDir+" writable", errStr(err)) && good
	}
	if strings.HasPrefix(cfg.PublicURL, "http://") && !strings.Contains(cfg.PublicURL, "localhost") && !strings.Contains(cfg.PublicURL, "127.0.0.1") {
		check(true, "warning", "publicURL is plain http; put shipd behind TLS (Caddy) in production")
	}
	good = nodesDoctor(ctx, cfg) && good
	if cfg.Driver == "none" {
		check(true, "driver none", "no local sandboxes; this host is a control plane only")
		if !good {
			return errors.New("doctor found problems")
		}
		return nil
	}
	good = driverDoctor(ctx, cfg) && good
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if d, err := newDriver(ctx, cfg, log); err != nil {
		good = check(false, "driver "+cfg.Driver+" init", err.Error()) && good
	} else {
		capa, err := d.Capacity(ctx)
		good = check(err == nil, "driver capacity", fmt.Sprintf("%+v %s", capa, errStr(err))) && good
		caps := d.Capabilities()
		check(true, "driver capabilities", fmt.Sprintf("%+v", caps))
	}
	if !good {
		return errors.New("doctor found problems")
	}
	return nil
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

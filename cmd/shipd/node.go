package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/power"
	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/runtime/remote"
)

// nodeCmd is `shipd node`: run this host as a sandbox node of a remote control plane.
func nodeCmd(loadCfg func() (*config.Config, error), logLevel *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "node",
		Short: "Run this host as a sandbox node for a remote control plane",
		Long: `Runs the machine driver of this host (cloudhypervisor or docker) and serves it to a
Ship control plane over HTTPS on node.listen (default :7070). The control plane lists the
node under nodes: in its shipd.yaml; ` + "`shipd node info`" + ` prints that entry.

The node creates a random token and a self-signed TLS certificate in its data dir on first
start. The control plane pins the certificate fingerprint, so no CA is needed.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadCfg()
			if err != nil {
				return err
			}
			return runNode(cmd.Context(), cfg, newLogger(*logLevel))
		},
	}
	var publicHost string
	info := &cobra.Command{
		Use:   "info",
		Short: "Print the nodes: entry to add to the control plane's shipd.yaml",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadCfg()
			if err != nil {
				return err
			}
			name, token, cert, err := nodeIdentity(cfg)
			if err != nil {
				return err
			}
			if publicHost == "" {
				publicHost = name
			}
			_, port, _ := net.SplitHostPort(cfg.Node.Listen)
			if port == "" {
				port = "7070"
			}
			fmt.Printf(`# Add to nodes: in the control plane's shipd.yaml (keep the token secret).
nodes:
  - name: %s
    url: https://%s
    token: %s
    fingerprint: %s
`, name, net.JoinHostPort(publicHost, port), token, remote.Fingerprint(cert))
			return nil
		},
	}
	info.Flags().StringVar(&publicHost, "host", "", "address the control plane uses to reach this node (default: node name)")
	cmd.AddCommand(info)
	return cmd
}

func nodeName(cfg *config.Config) string {
	if cfg.Node.Name != "" {
		return cfg.Node.Name
	}
	h, _ := os.Hostname()
	if h == "" {
		h = "node"
	}
	return h
}

func nodeIdentity(cfg *config.Config) (name, token string, cert tls.Certificate, err error) {
	name = nodeName(cfg)
	if err = os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return
	}
	if token, err = remote.LoadOrCreateToken(cfg.Node.TokenFile); err != nil {
		err = fmt.Errorf("node token: %w", err)
		return
	}
	if cert, err = remote.LoadOrCreateCert(cfg.Node.CertFile, cfg.Node.KeyFile, name); err != nil {
		err = fmt.Errorf("node certificate: %w", err)
	}
	return
}

func runNode(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	if cfg.Driver == "none" {
		return errors.New("shipd node needs a machine driver (driver: cloudhypervisor or docker)")
	}
	name, token, cert, err := nodeIdentity(cfg)
	if err != nil {
		return err
	}
	d, err := newDriver(ctx, cfg, log)
	if err != nil {
		return fmt.Errorf("driver %s: %w", cfg.Driver, err)
	}
	defer func() {
		if cl, ok := d.(interface{ Close() error }); ok {
			_ = cl.Close()
		}
	}()
	ns, err := remote.NewServer(d, remote.ServerOptions{Name: name, Version: version, Token: token, Logger: log})
	if err != nil {
		return err
	}
	hs := &http.Server{
		Addr:              cfg.Node.Listen,
		Handler:           ns.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
		// HTTP/1.1 only: the agent tunnel hijacks the connection.
		TLSConfig:    &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}},
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ErrorLog:     slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	errCh := make(chan error, 2)
	go func() { errCh <- hs.ListenAndServeTLS("", "") }()

	var gs *http.Server
	if cfg.Node.ControlPlaneURL != "" {
		gs, err = guestProxy(cfg.Node.GuestListen, cfg.Node.ControlPlaneURL, log)
		if err != nil {
			return err
		}
		go func() { errCh <- gs.ListenAndServe() }()
	}
	log.Info("shipd node listening", "name", name, "addr", cfg.Node.Listen, "driver", d.Name(),
		"fingerprint", remote.Fingerprint(cert), "guestProxy", cfg.Node.ControlPlaneURL, "version", version)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("node shutting down")
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ns.Close()
	_ = hs.Shutdown(sctx)
	if gs != nil {
		_ = gs.Shutdown(sctx)
	}
	return nil
}

// guestProxy forwards what sandboxes on this node send to ship.internal (the Ship API and
// the AI proxy) to the control plane.
func guestProxy(listen, target string, log *slog.Logger) (*http.Server, error) {
	u, err := url.Parse(strings.TrimRight(target, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("node.controlPlaneURL %q: want http(s)://host", target)
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(u)
			r.SetXForwarded()
		},
		FlushInterval: -1, // stream SSE and AI responses as they come
		ErrorLog:      slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	return &http.Server{Addr: listen, Handler: rp, ReadHeaderTimeout: 30 * time.Second}, nil
}

// buildNodes returns the local node (unless driver: none) and one node per nodes: entry.
func buildNodes(ctx context.Context, cfg *config.Config, log *slog.Logger) ([]core.Node, error) {
	var nodes []core.Node
	if cfg.Driver != "none" {
		d, err := newDriver(ctx, cfg, log)
		if err != nil {
			return nil, fmt.Errorf("driver %s: %w", cfg.Driver, err)
		}
		host, _ := os.Hostname()
		if host == "" {
			host = "local"
		}
		nodes = append(nodes, &core.LocalNode{NodeName: host, D: d})
	}
	for _, ref := range cfg.Nodes {
		for _, n := range nodes {
			if n.Name() == ref.Name {
				return nil, fmt.Errorf("nodes: %q is also the name of the local node; rename it", ref.Name)
			}
		}
		o := remote.ClientOptions{Name: ref.Name, URL: ref.URL, Token: ref.Token, Fingerprint: ref.Fingerprint, Insecure: ref.Insecure, Logger: log}
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c, err := remote.Dial(dctx, o)
		cancel()
		if err != nil && ref.OnDemand != nil {
			log.Info("on-demand node is asleep; it powers on when a sandbox needs it", "node", ref.Name)
			if c, err = remote.New(o); err != nil {
				return nil, fmt.Errorf("nodes[%s]: %w", ref.Name, err)
			}
		} else if err != nil {
			// A node that is down must not keep the control plane from starting: its
			// sandboxes show as degraded and the client reconnects in the background.
			log.Error("node unreachable at startup; retrying in the background", "node", ref.Name, "url", ref.URL, "err", err)
			if c, err = remote.New(o); err != nil {
				return nil, fmt.Errorf("nodes[%s]: %w", ref.Name, err)
			}
		} else {
			in, _ := c.Info()
			log.Info("node connected", "node", ref.Name, "driver", in.Driver, "version", in.Version,
				"freeVCPU", in.Capacity.FreeVCPU, "freeMemoryMB", in.Capacity.FreeMemoryMB)
		}
		var n core.Node = &core.LocalNode{NodeName: ref.Name, D: c}
		if od := ref.OnDemand; od != nil {
			p, err := power.New(ctx, od)
			if err != nil {
				return nil, fmt.Errorf("nodes[%s].onDemand: %w", ref.Name, err)
			}
			n = &core.OnDemandNode{Node: n, Power: p, IdleAfter: od.IdleAfter, StartTimeout: od.StartTimeout}
			log.Info("on-demand node", "node", ref.Name, "provider", od.Provider, "idleAfter", n.(*core.OnDemandNode).IdleAfter)
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

// nodesDoctor checks every remote node.
func nodesDoctor(ctx context.Context, cfg *config.Config) bool {
	ok := true
	for _, ref := range cfg.Nodes {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c, err := remote.Dial(dctx, remote.ClientOptions{Name: ref.Name, URL: ref.URL, Token: ref.Token, Fingerprint: ref.Fingerprint, Insecure: ref.Insecure})
		cancel()
		if err != nil && ref.OnDemand != nil {
			check(true, "node "+ref.Name, "asleep (on-demand via "+ref.OnDemand.Provider+"); it powers on when a sandbox needs it")
			continue
		}
		if err != nil {
			ok = check(false, "node "+ref.Name, err.Error()) && ok
			continue
		}
		in, _ := c.Info()
		c.Close()
		check(true, "node "+ref.Name, fmt.Sprintf("driver %s, version %s, free %d vCPU / %d MB, %d machines",
			in.Driver, in.Version, in.Capacity.FreeVCPU, in.Capacity.FreeMemoryMB, in.Capacity.Machines))
	}
	return ok
}

var _ runtime.Driver = (*remote.Client)(nil)

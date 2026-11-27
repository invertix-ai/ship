// Command ship-agent is the guest agent that runs inside every Ship sandbox.
//
//	ship-agent [serve] [--listen auto|vsock|tcp|vsock,tcp] [--tcp-addr :7070] [--vsock-port 1024]
//	ship-agent version
//	ship-agent mcp-computer            stdio MCP server with computer-use tools (DISPLAY :1)
//	ship-agent host <port> [--public] [--localhost] [--title T] [--protocol http|tcp|udp]
//	ship-agent self                    print this sandbox as JSON
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/VishiATChoudhary/ship/internal/guest"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch cmd {
	case "serve":
		err = serve(ctx, args)
	case "version", "--version":
		fmt.Println("ship-agent", guest.Version)
	case "mcp-computer":
		err = guest.RunComputerMCP(ctx)
	case "host":
		err = host(ctx, args)
	case "self":
		err = self(ctx)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "ship-agent: unknown command %q\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ship-agent:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  ship-agent [serve] [--listen auto|vsock|tcp|vsock,tcp] [--tcp-addr :7070] [--vsock-port 1024]
  ship-agent version
  ship-agent mcp-computer
  ship-agent host <port> [--public] [--localhost] [--title T] [--protocol http|tcp|udp]
  ship-agent self
`)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", envOr("SHIP_AGENT_LISTEN", "auto"), "transports: auto, vsock, tcp or a comma list")
	tcpAddr := fs.String("tcp-addr", envOr("SHIP_AGENT_TCP_ADDR", ":7070"), "TCP listen address")
	vport := fs.Uint("vsock-port", 1024, "vsock port")
	_ = fs.Parse(args)

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg := guest.DefaultConfig()
	if v := os.Getenv("SHIP_AGENT_STATE_DIR"); v != "" {
		cfg.StateDir = v
	}
	srv, err := guest.New(cfg, log)
	if err != nil {
		return err
	}
	return srv.Serve(ctx, guest.ListenOptions{Listen: *listen, TCPAddr: *tcpAddr, VsockPort: uint32(*vport)})
}

// splitFlags lets flags follow positional arguments ("host 3000 --public").
func splitFlags(args []string) (pos, flags []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			if (a == "--title" || a == "-title" || a == "--protocol" || a == "-protocol") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return pos, flags
}

func host(ctx context.Context, args []string) error {
	pos, flags := splitFlags(args)
	fs := flag.NewFlagSet("host", flag.ExitOnError)
	public := fs.Bool("public", false, "make the URL public (no token)")
	localhost := fs.Bool("localhost", false, "the server listens on localhost only")
	title := fs.String("title", "", "title shown in the dashboard")
	proto := fs.String("protocol", "", "http (default), tcp or udp")
	_ = fs.Parse(flags)
	if len(pos) != 1 {
		return fmt.Errorf("usage: ship-agent host <port> [--public]")
	}
	port, err := strconv.Atoi(pos[0])
	if err != nil || port <= 0 || port > 65535 {
		return fmt.Errorf("invalid port %q", pos[0])
	}
	cp, err := guest.ControlPlaneFromEnv()
	if err != nil {
		return err
	}
	res, err := cp.Host(ctx, api.HostRequest{Port: port, Public: *public, Localhost: *localhost, Title: *title, Protocol: *proto})
	if err != nil {
		return err
	}
	if res.RawEndpoint != nil {
		fmt.Println(*res.RawEndpoint)
		return nil
	}
	fmt.Println(res.URL)
	return nil
}

func self(ctx context.Context) error {
	cp, err := guest.ControlPlaneFromEnv()
	if err != nil {
		return err
	}
	raw, err := cp.Self(ctx)
	if err != nil {
		return err
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	_, err = os.Stdout.Write(raw)
	return err
}

package cli

import (
	"context"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

func (a *App) cmdHost() *cobra.Command {
	var public, localhost, list bool
	var hide int
	var title, protocol string
	cmd := &cobra.Command{
		Use:   "host [id] <port>",
		Short: "Expose a port of the sandbox on a URL",
		Long: `Give a port of the sandbox a URL. URLs carry a ?_token= unless --public. --localhost is for
servers that listen only on 127.0.0.1. --protocol tcp|udp returns a raw host:port endpoint instead.`,
		Example: example("ship host sb_f7k2q9hd 3000", "ship host sb_f7k2q9hd 3000 --public --title preview",
			"ship host sb_f7k2q9hd 5173 --localhost", "ship host sb_f7k2q9hd 5432 --protocol tcp",
			"ship host sb_f7k2q9hd --list", "ship host sb_f7k2q9hd --hide 3000",
			`url=$(ship host sb_f7k2q9hd 3000 --json | jq -r .url)`),
		Args: cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			var portArg string
			if len(args) > 0 {
				if _, err := strconv.Atoi(args[len(args)-1]); err == nil {
					portArg, args = args[len(args)-1], args[:len(args)-1]
				}
			}
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			switch {
			case list || (portArg == "" && hide == 0):
				hl, err := c.ListHosts(ctx, id)
				if err != nil {
					return err
				}
				a.out(hl, func() {
					rows := [][]string{}
					for _, p := range hl.Ports {
						rows = append(rows, []string{strconv.Itoa(p.Port), p.Protocol, p.Access, firstNonEmpty(str(p.RawEndpoint), p.URL), p.Title})
					}
					a.table([]string{"PORT", "PROTOCOL", "ACCESS", "URL", "TITLE"}, rows)
				})
				return nil
			case hide > 0:
				if err := c.HideHost(ctx, id, hide); err != nil {
					return err
				}
				a.out(map[string]any{"event": "hidden", "id": id, "port": hide}, func() { a.printf("port %d hidden\n", hide) })
				return nil
			}
			port, _ := strconv.Atoi(portArg)
			h, err := c.Host(ctx, id, &api.HostRequest{Port: port, Public: public, Localhost: localhost, Title: title, Protocol: protocol})
			if err != nil {
				return err
			}
			a.out(h, func() {
				if h.RawEndpoint != nil {
					a.printf("%s\n", *h.RawEndpoint)
					return
				}
				a.printf("%s\n", h.URL)
			})
			return nil
		},
	}
	f := cmd.Flags()
	f.BoolVar(&public, "public", false, "no access token in the URL")
	f.BoolVar(&localhost, "localhost", false, "the server listens on localhost only")
	f.StringVar(&title, "title", "", "display title")
	f.StringVar(&protocol, "protocol", "", "http (default), tcp or udp")
	f.BoolVar(&list, "list", false, "list exposed ports")
	f.IntVar(&hide, "hide", 0, "remove the URL of this port")
	return cmd
}

func (a *App) cmdDesktop() *cobra.Command {
	var open, browserOnly, public, vnc, viewOnly bool
	var width, height int
	var stream string
	var resize bool
	cmd := &cobra.Command{
		Use:   "desktop [id]",
		Short: "Start the desktop and print its URL",
		Long: `Start the desktop and print its URL.

The default stream is Selkies: H.264 video over a WebSocket on the sandbox's HTTPS URL,
with the pointer drawn by your browser, clipboard and audio. The desktop keeps its size
(1920x1080 by default) and the page scales it to your window; --resize makes the desktop
follow your window instead. --stream vnc opens the older noVNC page instead (it always runs as a
fallback; its URL is "novncUrl" in --json output).`,
		Example: example("ship desktop sb_f7k2q9hd", "ship desktop sb_f7k2q9hd --open",
			"ship desktop sb_f7k2q9hd --view-only", "ship desktop sb_f7k2q9hd --stream vnc",
			"ship desktop sb_f7k2q9hd --browser-only --width 1440 --height 900", "ship desktop sb_f7k2q9hd --vnc --json | jq -r .vncUrl"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := api.NormalizeDesktopStream(stream); err != nil {
				return err
			}
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			d, err := c.DesktopStream(cmd.Context(), id, &api.DesktopStreamRequest{Stream: stream, Resize: resize,
				DesktopRequest: api.DesktopRequest{BrowserOnly: browserOnly, PublicAccess: public, Width: width, Height: height, ViewOnly: viewOnly}}, vnc)
			if err != nil {
				return err
			}
			a.out(d, func() {
				a.printf("%s\n", str(d.DesktopURL))
				if d.VNCURL != nil {
					a.printf("vnc: %s\n", *d.VNCURL)
				}
				if d.Provisioning {
					a.info("the desktop is still starting; the page connects when it is up\n")
				}
			})
			if open && d.DesktopURL != nil {
				openBrowser(*d.DesktopURL)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.BoolVar(&open, "open", false, "open the URL in your browser")
	f.BoolVar(&browserOnly, "browser-only", false, "only a Chrome window, no full desktop")
	f.BoolVar(&public, "public", false, "URL without access token")
	f.BoolVar(&vnc, "vnc", false, "also return a websocket URL for your own noVNC client")
	f.BoolVar(&viewOnly, "view-only", false, "watch without input (a link safe to share)")
	f.StringVar(&stream, "stream", "", `stream: "selkies" (default, H.264) or "vnc" (noVNC)`)
	f.BoolVar(&resize, "resize", false, "let the browser resize the desktop to its window (default: fixed size, scaled to fit)")
	f.IntVar(&width, "width", 0, "screen width")
	f.IntVar(&height, "height", 0, "screen height")
	return cmd
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func (a *App) cmdNetwork() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "network",
		Short: "Show or set the network policy of a sandbox",
		Example: example("ship network get sb_f7k2q9hd", "ship network set sb_f7k2q9hd deny",
			"ship network set sb_f7k2q9hd allow --allow github.com --allow '*.npmjs.org'",
			"ship network set sb_f7k2q9hd --inbound ship-only --allow-from me"),
	}
	get := &cobra.Command{
		Use:     "get [id]",
		Short:   "Show the network policy",
		Example: example("ship network get sb_f7k2q9hd"),
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			n, err := c.GetNetwork(cmd.Context(), id)
			if err != nil {
				return err
			}
			a.out(n, func() { a.printNetwork(&n.Network) })
			return nil
		},
	}
	var nf netFlags
	var wait bool
	var timeout int
	set := &cobra.Command{
		Use:   "set [id] [open|deny|allow|environment]",
		Short: "Change the network policy (enforced on the host, outside the sandbox)",
		Long: `Set what the sandbox can connect to (open, deny, allow + --allow list) and who can connect in
(--inbound open|ship-only, --allow-from addresses that keep SSH and raw ports; "me" = your IP).
"environment" removes the sandbox policy so it follows its environment again.`,
		Example: example("ship network set sb_f7k2q9hd deny", "ship network set sb_f7k2q9hd allow --allow github.com --allow 192.0.43.0/24",
			"ship network set sb_f7k2q9hd --allow-from me", "ship network set sb_f7k2q9hd environment",
			"ship network set sb_f7k2q9hd deny --wait --timeout 60"),
		Args: cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if n := len(args); n > 0 {
				switch args[n-1] {
				case "open", "deny", "allow", "environment":
					nf.mode, args = args[n-1], args[:n-1]
				}
			}
			c, id, err := a.clientAndID(args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			req, err := nf.request(ctx, c)
			if err != nil {
				return err
			}
			if req == nil {
				return usagef("nothing to set: give a mode, --allow, --inbound or --allow-from")
			}
			n, err := c.SetNetwork(ctx, id, req)
			if err != nil {
				return err
			}
			if wait {
				n, err = waitEnforced(ctx, c, id, n, time.Duration(timeout)*time.Second)
				if err != nil {
					return err
				}
			}
			a.out(n, func() { a.printNetwork(&n.Network) })
			return nil
		},
	}
	addNetFlags(set, &nf, true)
	set.Flags().StringArrayVar(&nf.addAllowFrom, "add-allow-from", nil, "add one address to the inbound list (repeatable)")
	set.Flags().BoolVar(&wait, "wait", false, "wait until the host enforces the policy")
	set.Flags().IntVar(&timeout, "timeout", 120, "seconds to wait with --wait")
	cmd.AddCommand(get, set)
	return cmd
}

func waitEnforced(ctx context.Context, c *client.Client, id string, n *api.NetworkResponse, max time.Duration) (*api.NetworkResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	for n.Network.Status == "pending" {
		select {
		case <-ctx.Done():
			return n, &client.Error{Status: 504, Code: "network_pending", Message: "the policy is not enforced yet"}
		case <-time.After(time.Second):
		}
		var err error
		if n, err = c.GetNetwork(ctx, id); err != nil {
			return nil, err
		}
	}
	return n, nil
}

func (a *App) printNetwork(n *api.NetworkPolicy) {
	a.kv("outbound", n.Mode, "allow", strings.Join(n.Allow, ", "), "inbound", n.Inbound,
		"allow from", strings.Join(n.InboundAllow, ", "), "status", n.Status, "source", n.Source)
}

package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

type ExposeIn struct {
	ID        string `json:"id" jsonschema:"sandbox id"`
	Port      int    `json:"port" jsonschema:"port a server listens on inside the sandbox"`
	Public    bool   `json:"public,omitempty" jsonschema:"URL works without the access token. Default false (the URL carries a _token query parameter)"`
	Localhost bool   `json:"localhost,omitempty" jsonschema:"the server listens on 127.0.0.1 only (not 0.0.0.0)"`
	Title     string `json:"title,omitempty" jsonschema:"display title"`
	Protocol  string `json:"protocol,omitempty" jsonschema:"http (default), tcp or udp (raw endpoint host:port)"`
}

type DesktopIn struct {
	ID          string `json:"id" jsonschema:"sandbox id"`
	BrowserOnly bool   `json:"browserOnly,omitempty" jsonschema:"show only a Chrome window instead of the full desktop"`
	Public      bool   `json:"public,omitempty" jsonschema:"URL works without signing in"`
	ViewOnly    bool   `json:"viewOnly,omitempty" jsonschema:"viewers cannot control the mouse and keyboard"`
}

type DesktopOut struct {
	URL          string `json:"url,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Provisioning bool   `json:"provisioning,omitempty" jsonschema:"the desktop is still starting; try again in a few seconds"`
	Message      string `json:"message,omitempty"`
}

type NetworkIn struct {
	ID           string   `json:"id" jsonschema:"sandbox id"`
	Mode         string   `json:"mode,omitempty" jsonschema:"outbound policy: open, deny, allow (only the allow list) or environment (follow the environment)"`
	Allow        []string `json:"allow,omitempty" jsonschema:"domains (*.example.com ok), IPs or CIDRs for mode allow"`
	Inbound      string   `json:"inbound,omitempty" jsonschema:"open, or ship-only (only Ship's proxy can connect in)"`
	InboundAllow []string `json:"inboundAllow,omitempty" jsonschema:"IPs/CIDRs that keep direct SSH and raw ports with inbound ship-only"`
}

type NetworkOut struct {
	Mode         string   `json:"mode"`
	Allow        []string `json:"allow"`
	Status       string   `json:"status" jsonschema:"enforced, pending or none"`
	Inbound      string   `json:"inbound,omitempty"`
	InboundAllow []string `json:"inboundAllow,omitempty"`
	Source       string   `json:"source,omitempty"`
}

// screenshotPath is where the exec fallback writes the PNG inside the sandbox.
const screenshotPath = "/tmp/.ship-mcp-screenshot.png"

const screenshotCmd = `export DISPLAY="${DISPLAY:-:0}"; rm -f ` + screenshotPath + `; ` +
	`(command -v import >/dev/null && import -window root ` + screenshotPath + `) || ` +
	`(command -v scrot >/dev/null && scrot -o ` + screenshotPath + `) || ` +
	`{ echo "no screenshot tool (install imagemagick or scrot), or no desktop running: call desktop_url first" >&2; exit 3; }`

func (t *tools) addAccessTools(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{Name: "expose_port", Description: "Publish a port of a sandbox on a URL, e.g. to preview a web app (start the server first with exec_background, listening on 0.0.0.0). " +
		"Returns the URL; private URLs include an access token, so share them as is."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ExposeIn) (*sdk.CallToolResult, PortInfo, error) {
			h, err := t.c.Host(ctx, in.ID, &api.HostRequest{Port: in.Port, Public: in.Public, Localhost: in.Localhost, Title: in.Title, Protocol: in.Protocol})
			if err != nil {
				return nil, PortInfo{}, toolError(err)
			}
			return nil, portInfo(&h.HostedPort), nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "desktop_url", Description: "Start the graphical desktop of a sandbox (or a browser-only session) and return a URL a human can open to watch or control it."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in DesktopIn) (*sdk.CallToolResult, DesktopOut, error) {
			d, err := t.c.Desktop(ctx, in.ID, &api.DesktopRequest{BrowserOnly: in.BrowserOnly, PublicAccess: in.Public, ViewOnly: in.ViewOnly}, false)
			if err != nil {
				return nil, DesktopOut{}, toolError(err)
			}
			return nil, DesktopOut{URL: str(d.DesktopURL), Mode: d.Mode, Provisioning: d.Provisioning, Message: d.Message}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "desktop_screenshot", Description: "Take a PNG screenshot of the sandbox desktop and return it as an image. Start the desktop with desktop_url first.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *sdk.CallToolRequest, in SandboxID) (*sdk.CallToolResult, any, error) {
			png, err := t.screenshot(ctx, in.ID)
			if err != nil {
				return nil, nil, err
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.ImageContent{Data: png, MIMEType: "image/png"}}}, nil, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "network_set", Description: "Change what a sandbox can connect to (outbound: open, deny, or allow only listed domains/IPs) and who can connect in. " +
		"Use deny or allow to run untrusted code safely. Returns the policy now in force."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in NetworkIn) (*sdk.CallToolResult, NetworkOut, error) {
			mode := in.Mode
			if mode == "" && len(in.Allow) > 0 {
				mode = "allow"
			}
			r, err := t.c.SetNetwork(ctx, in.ID, &api.NetworkPolicyRequest{Mode: mode, Allow: in.Allow, Inbound: in.Inbound, InboundAllow: in.InboundAllow})
			if err != nil {
				return nil, NetworkOut{}, toolError(err)
			}
			n := r.Network
			if n.Allow == nil {
				n.Allow = []string{}
			}
			return nil, NetworkOut{Mode: n.Mode, Allow: n.Allow, Status: n.Status, Inbound: n.Inbound, InboundAllow: n.InboundAllow, Source: n.Source}, nil
		})
}

// screenshot uses the server endpoint, and falls back to taking one with exec.
func (t *tools) screenshot(ctx context.Context, id string) ([]byte, error) {
	png, err := t.c.DesktopScreenshot(ctx, id)
	if err == nil {
		return png, nil
	}
	if e, ok := client.AsError(err); !ok || (e.Status != http.StatusNotFound && e.Status != http.StatusMethodNotAllowed && e.Status != http.StatusNotImplemented) {
		return nil, toolError(err)
	}
	if client.HasCode(err, "sandbox_not_found") {
		return nil, toolError(err)
	}
	res, err := t.c.Exec(ctx, id, &api.CommandRequest{Command: screenshotCmd, TimeoutSeconds: 30})
	if err != nil {
		return nil, toolError(err)
	}
	if code := client.ExitCodeOf(res); code != 0 {
		return nil, fmt.Errorf("screenshot failed (exit %d): %s", code, res.Stderr)
	}
	png, err = t.c.ReadFileBytes(ctx, id, screenshotPath)
	if err != nil {
		return nil, toolError(err)
	}
	if len(png) < 8 || string(png[1:4]) != "PNG" {
		return nil, errors.New("screenshot failed: the capture is not a PNG")
	}
	return png, nil
}

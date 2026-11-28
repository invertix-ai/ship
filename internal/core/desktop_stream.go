package core

import (
	"context"
	"net/url"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// The desktop has two streams, both reached through the edge proxy on the sandbox's
// HTTPS URLs:
//
//   - Selkies on StreamPort (default): H.264 over one WebSocket, browser drawn cursor,
//     clipboard, audio, resize. Its URL carries a Selkies session token (?token=) that
//     sets the role: controller, or viewer for view-only links. The tokens are derived
//     from the keyring, so a URL can be rebuilt at any time without asking the guest.
//   - noVNC on NoVNCPort (fallback).
//
// Which one a sandbox shows (desktopUrl in the sandbox view) follows the hosted ports:
// StreamPort is hosted only while Selkies is the chosen stream.

// StreamPort is the guest port of the Selkies stream.
const StreamPort = agentapi.StreamPort

// StreamTokens returns the Selkies session tokens of a sandbox.
func (c *Core) StreamTokens(sb *store.Sandbox) agentapi.StreamTokens {
	return agentapi.StreamTokens{
		Control: c.keys.MAC("desktop-stream", sb.ID, "controller")[:32],
		View:    c.keys.MAC("desktop-stream", sb.ID, "viewer")[:32],
	}
}

// streamURL is the Selkies page: https://<sub>-6100.<hostDomain>/?token=...[&_token=...].
func (c *Core) streamURL(sb *store.Sandbox, viewOnly bool) string {
	t := c.StreamTokens(sb)
	q := url.Values{"token": {t.Control}}
	if viewOnly {
		q.Set("token", t.View)
	}
	if hp := FindHostedPort(sb, StreamPort); hp == nil || !hp.Public {
		q.Set("_token", c.PortToken(sb, StreamPort))
	}
	return c.PortBaseURL(sb, StreamPort) + "?" + q.Encode()
}

// desktopURL is the URL of the stream the sandbox's desktop was last opened with.
func (c *Core) desktopURL(sb *store.Sandbox, viewOnly bool) string {
	if FindHostedPort(sb, StreamPort) != nil {
		return c.streamURL(sb, viewOnly)
	}
	return c.noVNCURL(sb, viewOnly)
}

// dashboardOrigin is the origin allowed to embed the stream in a frame (the dashboard
// is served from the public API URL).
func (c *Core) dashboardOrigin() string {
	u, err := url.Parse(c.cfg.PublicURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// setDesktopPorts records the hosted ports of the desktop: noVNC always, the stream
// only when it is the chosen one.
func setDesktopPorts(cur *store.Sandbox, stream string, public bool) {
	out := cur.HostedPorts[:0]
	for _, x := range cur.HostedPorts {
		if x.Port != NoVNCPort && x.Port != StreamPort {
			out = append(out, x)
		}
	}
	vncTitle := "desktop"
	if stream == api.DesktopStreamSelkies {
		vncTitle = "desktop (vnc)"
		out = append(out, store.HostedPort{Port: StreamPort, Public: public, Title: "desktop", Protocol: "http"})
	}
	cur.HostedPorts = append(out, store.HostedPort{Port: NoVNCPort, Public: public, Title: vncTitle, Protocol: "http"})
}

// DesktopStream starts the desktop in the guest and returns the URL of the asked stream
// (Selkies by default, noVNC when asked or when the image has no Selkies).
func (c *Core) DesktopStream(ctx context.Context, p *Principal, ref string, req api.DesktopStreamRequest) (*api.DesktopStreamResponse, error) {
	want, err := api.NormalizeDesktopStream(req.Stream)
	if err != nil {
		return nil, BadRequest("%v", err)
	}
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxExec)
	if err != nil {
		return nil, err
	}
	cl, err := c.AgentClient(ctx, sb.ID)
	if err != nil {
		return nil, err
	}
	tokens := c.StreamTokens(sb)
	info, err := cl.DesktopStartStream(ctx, agentapi.DesktopStartRequest{DesktopRequest: req.DesktopRequest, Stream: want,
		StreamTokens: &tokens, FrameAncestors: c.dashboardOrigin(), Resize: req.Resize})
	if err != nil {
		return nil, AgentError(err)
	}
	// An agent without Selkies (or an older agent) serves only noVNC.
	stream := api.DesktopStreamVNC
	if want == api.DesktopStreamSelkies && info.Stream == agentapi.StreamSelkies {
		stream = api.DesktopStreamSelkies
	}
	sb, err = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		cur.DesktopStarted = true
		setDesktopPorts(cur, stream, req.PublicAccess)
		return nil
	})
	if err != nil {
		return nil, err
	}
	novnc := c.noVNCURL(sb, req.ViewOnly)
	u := novnc
	ready := info.Ready
	if stream == api.DesktopStreamSelkies {
		u = c.streamURL(sb, req.ViewOnly)
		ready = info.StreamReady
	}
	ws := strings.Replace(c.PortBaseURL(sb, NoVNCPort), "http", "ws", 1) + "websockify"
	if !req.PublicAccess {
		ws += "?_token=" + c.PortToken(sb, NoVNCPort)
	}
	mode := info.Mode
	if mode == "" {
		mode = "desktop"
	}
	out := &api.DesktopStreamResponse{
		DesktopResponse: api.DesktopResponse{Envelope: api.Envelope{OK: true, Type: "desktop.url"}, Success: true, DesktopURL: &u, VNCURL: &ws,
			IP: sb.IP, Mode: mode, Provisioning: !ready},
		Stream: stream,
	}
	if stream == api.DesktopStreamSelkies {
		out.NoVNCURL = &novnc
	}
	return out, nil
}

package core_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/core/coretest"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func hostedPorts(t *testing.T, e *coretest.Env, id string) map[int]string {
	t.Helper()
	sb, err := e.Store.GetSandbox(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int]string{}
	for _, hp := range sb.HostedPorts {
		out[hp.Port] = hp.Title
	}
	return out
}

func TestDesktopStreamDefaultsToSelkies(t *testing.T) {
	e := coretest.New(t)
	id := create(t, e, api.CreateSandboxRequest{})
	ctx := context.Background()

	out, err := e.Core.DesktopStream(ctx, e.Admin, id, api.DesktopStreamRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stream != api.DesktopStreamSelkies || out.Provisioning {
		t.Fatalf("stream %q provisioning %v", out.Stream, out.Provisioning)
	}
	u, err := url.Parse(*out.DesktopURL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(u.Host, "-6100.on.ship.test") {
		t.Fatalf("desktop URL host %q", u.Host)
	}
	sb, _ := e.Store.GetSandbox(ctx, id)
	tokens := e.Core.StreamTokens(sb)
	if u.Query().Get("token") != tokens.Control || u.Query().Get("_token") != e.Core.PortToken(sb, core.StreamPort) {
		t.Fatalf("desktop URL query %v", u.Query())
	}
	if out.NoVNCURL == nil || !strings.Contains(*out.NoVNCURL, "-6080.on.ship.test/vnc.html") {
		t.Fatalf("novnc URL %v", out.NoVNCURL)
	}
	// The agent got the derived tokens and the dashboard origin.
	reqs := e.Driver.Agent(id).Desktops
	if len(reqs) != 1 || reqs[0].StreamTokens == nil || *reqs[0].StreamTokens != tokens || reqs[0].FrameAncestors != "http://ship.test" {
		t.Fatalf("agent requests %+v", reqs)
	}
	if p := hostedPorts(t, e, id); p[core.StreamPort] != "desktop" || p[core.NoVNCPort] != "desktop (vnc)" {
		t.Fatalf("hosted ports %v", p)
	}
	// The sandbox view links the same stream.
	sb, _ = e.Store.GetSandbox(ctx, id)
	view := e.Core.View(ctx, e.Admin, sb)
	if view.DesktopURL == nil || *view.DesktopURL != *out.DesktopURL {
		t.Fatalf("sandbox desktopUrl %v, want %s", view.DesktopURL, *out.DesktopURL)
	}

	// View-only links carry the viewer token, never the controller one.
	vo, err := e.Core.DesktopStream(ctx, e.Admin, id, api.DesktopStreamRequest{DesktopRequest: api.DesktopRequest{ViewOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(*vo.DesktopURL, tokens.Control) || !strings.Contains(*vo.DesktopURL, "token="+tokens.View) {
		t.Fatalf("view-only URL %s", *vo.DesktopURL)
	}
	if tokens.View == tokens.Control || len(tokens.Control) != 32 {
		t.Fatalf("tokens %+v", tokens)
	}
}

func TestDesktopStreamVNC(t *testing.T) {
	e := coretest.New(t)
	id := create(t, e, api.CreateSandboxRequest{})
	ctx := context.Background()
	if _, err := e.Core.DesktopStream(ctx, e.Admin, id, api.DesktopStreamRequest{}); err != nil {
		t.Fatal(err)
	}
	// Asking for vnc switches the sandbox back to noVNC and unhosts the stream port.
	out, err := e.Core.DesktopStream(ctx, e.Admin, id, api.DesktopStreamRequest{Stream: "vnc", DesktopRequest: api.DesktopRequest{PublicAccess: true}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stream != api.DesktopStreamVNC || out.NoVNCURL != nil || !strings.Contains(*out.DesktopURL, "-6080.on.ship.test/vnc.html") {
		t.Fatalf("vnc answer %+v", out)
	}
	if strings.Contains(*out.DesktopURL, "_token=") {
		t.Fatalf("public desktop URL has a token: %s", *out.DesktopURL)
	}
	if p := hostedPorts(t, e, id); len(p) != 1 || p[core.NoVNCPort] != "desktop" {
		t.Fatalf("hosted ports %v", p)
	}
	if _, err := e.Core.DesktopStream(ctx, e.Admin, id, api.DesktopStreamRequest{Resize: true}); err != nil {
		t.Fatal(err)
	}
	if reqs := e.Driver.Agent(id).Desktops; !reqs[len(reqs)-1].Resize || reqs[0].Resize {
		t.Fatal("resize not passed to the agent")
	}
	if _, err := e.Core.DesktopStream(ctx, e.Admin, id, api.DesktopStreamRequest{Stream: "rdp"}); err == nil {
		t.Fatal("unknown stream accepted")
	}
}

func TestDesktopStreamFallsBackWithoutSelkies(t *testing.T) {
	e := coretest.New(t)
	id := create(t, e, api.CreateSandboxRequest{})
	e.Driver.Agent(id).NoStream = true
	out, err := e.Core.DesktopStream(context.Background(), e.Admin, id, api.DesktopStreamRequest{Stream: "webrtc"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stream != api.DesktopStreamVNC || !strings.Contains(*out.DesktopURL, "vnc.html") {
		t.Fatalf("fallback answer stream=%q url=%s", out.Stream, *out.DesktopURL)
	}
	// The old entry point returns the same URL.
	old, err := e.Core.Desktop(context.Background(), e.Admin, id, api.DesktopRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if *old.DesktopURL != *out.DesktopURL {
		t.Fatalf("Desktop %s, DesktopStream %s", *old.DesktopURL, *out.DesktopURL)
	}
}

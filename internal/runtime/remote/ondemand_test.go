package remote_test

import (
	"context"
	"crypto/tls"
	"net"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/core/coretest"
	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/runtime/remote"
	"github.com/invertix-ai/ship/pkg/api"
)

// switchNode is a node host that can be powered off and on at a fixed address, keeping
// its disks (the fake driver) like an EC2 instance keeps its EBS volumes.
type switchNode struct {
	t        *testing.T
	mu       sync.Mutex
	addr     string
	srv      *httptest.Server
	s        *remote.Server
	d        runtime.Driver
	token    string
	cert     tls.Certificate
	on, offs int
	bootTime time.Duration
}

func (n *switchNode) start() {
	l, err := net.Listen("tcp", n.addr)
	if err != nil {
		n.t.Error(err)
		return
	}
	// A fresh shipd process on every boot, over the same disks.
	s, err := remote.NewServer(n.d, remote.ServerOptions{Name: "a", Token: n.token, Version: "test"})
	if err != nil {
		n.t.Error(err)
		return
	}
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.Listener.Close()
	srv.Listener = l
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{n.cert}}
	srv.StartTLS()
	n.mu.Lock()
	n.srv, n.s = srv, s
	n.mu.Unlock()
}

func (n *switchNode) PowerOn(ctx context.Context) error {
	n.mu.Lock()
	n.on++
	running := n.srv != nil
	n.mu.Unlock()
	if !running {
		time.AfterFunc(n.bootTime, n.start) // the host boots, then shipd listens
	}
	return nil
}

func (n *switchNode) PowerOff(ctx context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.offs++
	if n.srv != nil {
		n.s.Close()
		n.srv.Close()
		n.srv = nil
	}
	return nil
}

func (n *switchNode) counts() (int, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.on, n.offs
}

// TestOnDemandNode: a sleeping node powers on for a create, powers off when idle, powers
// on again to resume the sandbox whose disk it holds, and to delete it.
func TestOnDemandNode(t *testing.T) {
	d := coretest.NewFakeDriver()
	dir := t.TempDir()
	cert, err := remote.LoadOrCreateCert(filepath.Join(dir, "node.crt"), filepath.Join(dir, "node.key"), "a")
	if err != nil {
		t.Fatal(err)
	}
	token, err := remote.LoadOrCreateToken(filepath.Join(dir, "node.token"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	sw := &switchNode{t: t, addr: addr, d: d, token: token, cert: cert, bootTime: 300 * time.Millisecond}
	t.Cleanup(func() { _ = sw.PowerOff(context.Background()) })

	// The node is off when the control plane starts.
	c, err := remote.New(remote.ClientOptions{Name: "a", URL: "https://" + addr, Token: token,
		Fingerprint: remote.Fingerprint(cert), Heartbeat: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	od := &core.OnDemandNode{Node: &core.LocalNode{NodeName: "a", D: c}, Power: sw,
		IdleAfter: 200 * time.Millisecond, StartTimeout: 20 * time.Second}
	e := coretest.NewWithNodes(t, func(*coretest.FakeDriver) []core.Node { return []core.Node{od} },
		func(cfg *config.Config) { cfg.Defaults.KeepWarm = 0 })
	ctx := context.Background()

	// failFast must not refuse: the sleeping node counts as capacity.
	res, err := e.Core.Create(ctx, e.Admin, api.CreateSandboxRequest{FailFast: true}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	sb := res.Sandboxes[0]
	if sb.State != api.StateReady || sb.Node != "a" {
		t.Fatalf("created %s on %q: %v", sb.State, sb.Node, sb.Error)
	}
	if on, _ := sw.counts(); on != 1 {
		t.Fatalf("power on calls %d, want 1", on)
	}
	cl, err := e.Core.AgentClient(ctx, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Exec(ctx, api.CommandRequest{Command: "write /home/user/keep.txt kept"}); err != nil {
		t.Fatal(err)
	}

	// Busy: never powered off.
	time.Sleep(300 * time.Millisecond)
	e.Core.RunPowerIdle(ctx)
	if _, offs := sw.counts(); offs != 0 {
		t.Fatal("powered off a node with a running sandbox")
	}

	// Idle: powered off after IdleAfter.
	if _, _, err := e.Core.Stop(ctx, e.Admin, sb.ID, false); err != nil {
		t.Fatal(err)
	}
	e.WaitState(t, sb.ID, string(api.StateArchived))
	e.Core.RunPowerIdle(ctx) // sees it idle, starts the clock
	time.Sleep(300 * time.Millisecond)
	e.Core.RunPowerIdle(ctx)
	if _, offs := sw.counts(); offs != 1 {
		t.Fatalf("power off calls %d, want 1", offs)
	}

	// Resume wakes the node that holds the disk; the file survived the power cycle.
	if _, err := e.Core.Resume(ctx, e.Admin, sb.ID, api.ResumeRequest{}, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := sw.counts(); on != 2 {
		t.Fatalf("power on calls %d, want 2", on)
	}
	cl, err = e.Core.AgentClient(ctx, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	r, err := cl.Exec(ctx, api.CommandRequest{Command: "cat /home/user/keep.txt"})
	if err != nil || r.Stdout != "kept" {
		t.Fatalf("after power cycle: %q %v", r.Stdout, err)
	}

	// Delete while asleep wakes the node to remove the disk.
	if _, _, err := e.Core.Stop(ctx, e.Admin, sb.ID, false); err != nil {
		t.Fatal(err)
	}
	e.WaitState(t, sb.ID, string(api.StateArchived))
	e.Core.RunPowerIdle(ctx)
	time.Sleep(300 * time.Millisecond)
	e.Core.RunPowerIdle(ctx)
	if _, offs := sw.counts(); offs != 2 {
		t.Fatalf("power off calls %d, want 2", offs)
	}
	del, err := e.Core.Delete(ctx, e.Admin, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		cur, err := e.Core.GetDeletion(ctx, e.Admin, del.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deletion %s/%s: %s", cur.Status, cur.Stage, cur.Error)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if on, _ := sw.counts(); on != 3 {
		t.Fatalf("power on calls %d, want 3", on)
	}
}

package remote_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/invertix-ai/ship/internal/agentclient"
	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/core/coretest"
	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/runtime/remote"
	"github.com/invertix-ai/ship/pkg/api"
)

type node struct {
	srv         *httptest.Server
	s           *remote.Server
	url, token  string
	fingerprint string
}

func startNode(t *testing.T, d runtime.Driver, name string) *node {
	t.Helper()
	dir := t.TempDir()
	cert, err := remote.LoadOrCreateCert(filepath.Join(dir, "node.crt"), filepath.Join(dir, "node.key"), name)
	if err != nil {
		t.Fatal(err)
	}
	token, err := remote.LoadOrCreateToken(filepath.Join(dir, "node.token"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := remote.NewServer(d, remote.ServerOptions{Name: name, Token: token, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &node{srv: srv, s: s, url: srv.URL, token: token, fingerprint: remote.Fingerprint(cert)}
}

func dial(t *testing.T, n *node, name string) *remote.Client {
	t.Helper()
	c, err := remote.Dial(context.Background(), remote.ClientOptions{Name: name, URL: n.url, Token: n.token, Fingerprint: n.fingerprint, Heartbeat: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestDriverOverTunnel(t *testing.T) {
	fd := coretest.NewFakeDriver()
	fd.TotalMemMB = 16384
	n := startNode(t, fd, "n1")
	c := dial(t, n, "")
	ctx := context.Background()

	if c.Name() != "fake" || c.NodeName() != "n1" || !c.Capabilities().MemoryKeep {
		t.Fatalf("info: name %q node %q caps %+v", c.Name(), c.NodeName(), c.Capabilities())
	}
	capa, err := c.Capacity(ctx)
	if err != nil || capa.TotalMemoryMB != 16384 {
		t.Fatalf("capacity %+v %v", capa, err)
	}
	size := runtime.Size{Name: "default", VCPU: 4, MemoryMB: 8192, DiskGB: 10}
	m, err := c.Start(ctx, runtime.MachineSpec{SandboxID: "sb_1", Size: size, Source: runtime.Source{Image: "ubuntu-24.04"}, AgentToken: "tok", Hostname: "h"})
	if err != nil || m.SandboxID != "sb_1" || m.State != "running" {
		t.Fatalf("start %+v %v", m, err)
	}
	// Start invalidates the cache: the next Capacity sees the machine.
	if capa, _ := c.Capacity(ctx); capa.FreeMemoryMB != 8192 {
		t.Fatalf("free after start %+v", capa)
	}

	// The agent tunnel carries a real HTTP conversation with the guest agent.
	ac := agentclient.New(func(ctx context.Context) (net.Conn, error) { return c.DialAgent(ctx, "sb_1") }, "tok")
	if _, err := ac.Health(ctx); err != nil {
		t.Fatalf("health through tunnel: %v", err)
	}
	r, err := ac.Exec(ctx, api.CommandRequest{Command: "write /home/user/a.txt hello"})
	if err != nil {
		t.Fatalf("exec: %v %+v", err, r)
	}

	// The CPU guard reads host CPU time through the node.
	fd.SetCPU("sb_1", 90*time.Second)
	if v, err := c.CPUTime(ctx, "sb_1"); err != nil || v != 90*time.Second {
		t.Fatalf("cpu time %s %v", v, err)
	}

	ref, err := c.Snapshot(ctx, "sb_1", "auto")
	if err != nil || ref.SandboxID != "sb_1" {
		t.Fatalf("snapshot %+v %v", ref, err)
	}
	snaps, err := c.ListSnapshots(ctx, "sb_1")
	if err != nil || len(snaps) == 0 {
		t.Fatalf("list %v %v", snaps, err)
	}
	rc, isTar, err := c.SnapshotRead(ctx, ref.ID, "/home/user/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if isTar || string(b) != "hello" {
		t.Fatalf("read %q tar=%v", b, isTar)
	}

	// Sentinel errors survive the wire.
	if _, err := c.Inspect(ctx, "sb_missing"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if _, err := c.DialAgent(ctx, "sb_missing"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("dial missing: want ErrNotFound, got %v", err)
	}
	if err := c.Pause(ctx, "sb_1"); err != nil {
		t.Fatal(err)
	}
	if m, err := c.Inspect(ctx, "sb_1"); err != nil || m.State != "paused" {
		t.Fatalf("inspect paused %+v %v", m, err)
	}
	if err := c.Destroy(ctx, "sb_1"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteDisk(ctx, "sb_1"); err != nil {
		t.Fatal(err)
	}
}

func TestRejectsBadPinTokenAndPlainHTTP(t *testing.T) {
	n := startNode(t, coretest.NewFakeDriver(), "n1")
	ctx := context.Background()
	other := startNode(t, coretest.NewFakeDriver(), "n2")
	if _, err := remote.Dial(ctx, remote.ClientOptions{URL: n.url, Token: n.token, Fingerprint: other.fingerprint}); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("wrong pin: %v", err)
	}
	if _, err := remote.Dial(ctx, remote.ClientOptions{URL: n.url, Token: "wrong", Fingerprint: n.fingerprint}); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("wrong token: %v", err)
	}
	// No pin: the self-signed certificate fails system verification.
	if _, err := remote.Dial(ctx, remote.ClientOptions{URL: n.url, Token: n.token}); err == nil {
		t.Fatal("unpinned self-signed node accepted")
	}
	if _, err := remote.New(remote.ClientOptions{URL: "http://10.0.0.2:7070", Token: "x"}); err == nil {
		t.Fatal("plain http accepted without insecure")
	}
}

// TestCoreAcrossNodes runs the control plane on two remote nodes: placement (pack),
// commands through the tunnel, stop and resume on the node that holds the disk, forks next
// to their source, and failover of new sandboxes when a node goes down.
func TestCoreAcrossNodes(t *testing.T) {
	da, db := coretest.NewFakeDriver(), coretest.NewFakeDriver()
	da.TotalMemMB, db.TotalMemMB = 16384, 16384 // two default (8 GB) sandboxes each
	na, nb := startNode(t, da, "a"), startNode(t, db, "b")
	ca, cb := dial(t, na, "a"), dial(t, nb, "b")
	e := coretest.NewWithNodes(t, func(*coretest.FakeDriver) []core.Node {
		return []core.Node{&core.LocalNode{NodeName: "a", D: ca}, &core.LocalNode{NodeName: "b", D: cb}}
	}, func(cfg *config.Config) { cfg.Placement = "pack"; cfg.Defaults.KeepWarm = time.Minute })
	ctx := context.Background()

	create := func() string {
		t.Helper()
		res, err := e.Core.Create(ctx, e.Admin, api.CreateSandboxRequest{}, false, true)
		if err != nil {
			t.Fatal(err)
		}
		sb := res.Sandboxes[0]
		if sb.State != api.StateReady {
			t.Fatalf("state %s %v", sb.State, sb.Error)
		}
		return sb.ID
	}
	nodeOf := func(id string) string {
		t.Helper()
		sb, err := e.Store.GetSandbox(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return sb.Node
	}
	exec := func(id, cmd string) string {
		t.Helper()
		cl, err := e.Core.AgentClient(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		r, err := cl.Exec(ctx, api.CommandRequest{Command: cmd})
		if err != nil {
			t.Fatal(err)
		}
		return r.Stdout
	}

	// pack fills node a before using b.
	s1, s2, s3 := create(), create(), create()
	if nodeOf(s1) != nodeOf(s2) || nodeOf(s3) == nodeOf(s1) {
		t.Fatalf("pack placement: %s %s %s", nodeOf(s1), nodeOf(s2), nodeOf(s3))
	}
	full, other := nodeOf(s1), nodeOf(s3)
	for _, id := range []string{s1, s2, s3} {
		exec(id, "write /home/user/id.txt "+id)
		if got := exec(id, "cat /home/user/id.txt"); got != id {
			t.Fatalf("cat on %s: %q", id, got)
		}
	}

	// Stop and resume stay where the disk is, with the data.
	if _, _, err := e.Core.Stop(ctx, e.Admin, s3, false); err != nil {
		t.Fatal(err)
	}
	e.WaitState(t, s3, "archived")
	if _, err := e.Core.Resume(ctx, e.Admin, s3, api.ResumeRequest{}, true); err != nil {
		t.Fatal(err)
	}
	e.WaitState(t, s3, "ready")
	if nodeOf(s3) != other || exec(s3, "cat /home/user/id.txt") != s3 {
		t.Fatalf("resume moved node or lost data: %s", nodeOf(s3))
	}

	// A fork starts next to its source (the snapshot is node-local).
	forks, err := e.Core.Fork(ctx, e.Admin, s3, api.ForkRequest{Count: 1}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if f := forks[0].ID; nodeOf(f) != other || exec(f, "cat /home/user/id.txt") != s3 {
		t.Fatalf("fork node %s", nodeOf(f))
	}

	// The full node goes down: its sandboxes are unreachable, the scheduler skips it, and
	// nothing fits on the remaining node (it is full too now), so creates fail with
	// no capacity instead of hanging.
	dead := map[string]*node{"a": na, "b": nb}[full]
	dead.srv.Close()
	dead.s.Close()
	if cl, err := e.Core.AgentClient(ctx, s1); err == nil {
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err = cl.Health(hctx)
		cancel()
		if err == nil {
			t.Fatal("agent of a sandbox on a dead node reachable")
		}
	}
	t0 := time.Now()
	if e.Core.Scheduler().HasCapacity(ctx, runtime.Size{MemoryMB: 1024, VCPU: 1}, full) {
		t.Fatal("dead node reports capacity")
	}
	if time.Since(t0) > 4*time.Second {
		t.Fatalf("capacity check on a dead node took %s", time.Since(t0))
	}
}

// Concurrent first starts must agree on one token and one matching key pair.
func TestIdentityCreationRace(t *testing.T) {
	dir := t.TempDir()
	type res struct {
		tok string
		fp  string
		err error
	}
	out := make(chan res, 8)
	for range 8 {
		go func() {
			tok, err := remote.LoadOrCreateToken(filepath.Join(dir, "node.token"))
			if err != nil {
				out <- res{err: err}
				return
			}
			cert, err := remote.LoadOrCreateCert(filepath.Join(dir, "node.crt"), filepath.Join(dir, "node.key"), "n")
			out <- res{tok: tok, fp: remote.Fingerprint(cert), err: err}
		}()
	}
	first := <-out
	if first.err != nil {
		t.Fatal(first.err)
	}
	for range 7 {
		r := <-out
		if r.err != nil || r.tok != first.tok || r.fp != first.fp {
			t.Fatalf("disagreement: %+v vs %+v", r, first)
		}
	}
}

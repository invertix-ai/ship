// Package drivertest is a conformance suite for runtime.Driver implementations. It boots
// real machines, so drivers gate it behind an environment variable, for example:
//
//	func TestConformance(t *testing.T) {
//		if os.Getenv("SHIP_TEST_DOCKER") != "1" { t.Skip("set SHIP_TEST_DOCKER=1") }
//		drivertest.Run(t, func() runtime.Driver { return docker.New(cfg) }, drivertest.Options{})
//	}
//
// It talks to the guest agent over Driver.DialAgent (health through internal/agentclient,
// the rest as raw HTTP) and uses only GET /v1/health, PUT and GET /v1/files/raw,
// POST /v1/sync and GET /v1/forward, which both ship-agent and drivertest/stubagent implement.
package drivertest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/internal/agentclient"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Options tune the suite.
type Options struct {
	Image         string        // Source.Image for new machines ("" = driver default)
	Size          runtime.Size  // default small: 1 vCPU, 1024 MB, 10 GB
	HealthTimeout time.Duration // default 90s
	// SkipNetwork skips the network policy checks.
	SkipNetwork bool
	// EgressHost:port is dialed from inside the sandbox to check egress (default 1.1.1.1:80).
	// The network checks are skipped when it is unreachable even with an open policy.
	EgressHost string
	EgressPort string
	// OtherHost must be blocked by an allow list that only contains EgressHost; it is
	// dialed on EgressPort (default 1.0.0.1).
	OtherHost string
}

func (o *Options) defaults() {
	if o.Size.Name == "" {
		o.Size = runtime.Size{Name: "small", VCPU: 1, MemoryMB: 1024, DiskGB: 10}
	}
	if o.HealthTimeout == 0 {
		o.HealthTimeout = 90 * time.Second
	}
	if o.EgressHost == "" {
		o.EgressHost, o.EgressPort = "1.1.1.1", "80"
	}
	if o.OtherHost == "" {
		o.OtherHost = "1.0.0.1"
	}
}

const testFile = agentapi.HomeDir + "/ship-conformance.txt"

// Run executes the suite. Each step depends on the previous ones, so a failure stops it.
func Run(t *testing.T, newDriver func() runtime.Driver, opts Options) {
	opts.defaults()
	d := newDriver()
	ctx := context.Background()
	s := &suite{t: t, d: d, opts: opts, token: randHex(16)}
	id := "dt-" + randHex(4)
	id2 := id + "-b"
	saved := "dt-saved-" + randHex(4)
	t.Cleanup(func() {
		c := context.Background()
		d.DeleteDisk(c, id)
		d.DeleteDisk(c, id2)
		d.DeleteSnapshot(c, s.savedRef)
	})
	payload := "hello from " + id + "\n"

	step := func(name string, fn func(t *testing.T)) {
		if t.Failed() {
			return
		}
		t.Run(name, fn)
	}

	step("Capabilities", func(t *testing.T) {
		if d.Name() == "" {
			t.Error("empty driver name")
		}
		c := d.Capabilities()
		t.Logf("capabilities: %+v", c)
		cap, err := d.Capacity(ctx)
		if err != nil {
			t.Fatalf("Capacity: %v", err)
		}
		if cap.TotalVCPU <= 0 || cap.TotalMemoryMB <= 0 {
			t.Errorf("Capacity looks empty: %+v", cap)
		}
	})

	step("Start", func(t *testing.T) {
		if _, err := d.Inspect(ctx, id); !errors.Is(err, runtime.ErrNotFound) {
			t.Fatalf("Inspect before Start: want ErrNotFound, got %v", err)
		}
		m := s.start(t, id, runtime.Source{Image: opts.Image})
		if m.DiskReused {
			t.Error("fresh machine reports DiskReused")
		}
		s.waitHealthy(t, id)
		s.putFile(t, id, testFile, payload)
		if got := s.getFile(t, id, testFile); got != payload {
			t.Fatalf("read back %q, want %q", got, payload)
		}
	})

	var autoRef runtime.SnapshotRef
	step("Snapshot", func(t *testing.T) {
		s.sync(t, id)
		var err error
		autoRef, err = d.Snapshot(ctx, id, "auto")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if autoRef.ID == "" || autoRef.SandboxID != id || autoRef.Kind != "auto" {
			t.Errorf("bad ref %+v", autoRef)
		}
		snaps, err := d.ListSnapshots(ctx, id)
		if err != nil {
			t.Fatalf("ListSnapshots: %v", err)
		}
		if len(snaps) != 1 || snaps[0].ID != autoRef.ID {
			t.Fatalf("ListSnapshots = %+v, want [%s]", snaps, autoRef.ID)
		}
	})

	step("PauseUnpause", func(t *testing.T) {
		if err := d.Pause(ctx, id); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		s.wantState(t, id, "paused")
		if err := d.Unpause(ctx, id); err != nil {
			t.Fatalf("Unpause: %v", err)
		}
		s.wantState(t, id, "running")
		s.waitHealthy(t, id)
	})

	step("SnapshotTreeRead", func(t *testing.T) {
		entries, _, err := d.SnapshotTree(ctx, autoRef.ID, agentapi.HomeDir, 10000)
		if err != nil {
			t.Fatalf("SnapshotTree: %v", err)
		}
		found := false
		for _, e := range entries {
			if e.Path == testFile {
				found = e.Kind == "file" && e.Size == int64(len(payload))
			}
		}
		if !found {
			t.Fatalf("SnapshotTree has no %s file entry of size %d: %+v", testFile, len(payload), entries)
		}
		if _, trunc, err := d.SnapshotTree(ctx, autoRef.ID, "/etc", 3); err != nil || !trunc {
			t.Errorf("SnapshotTree(/etc, 3): truncated=%v err=%v, want truncated", trunc, err)
		}
		rc, isTar, err := d.SnapshotRead(ctx, autoRef.ID, testFile)
		if err != nil {
			t.Fatalf("SnapshotRead: %v", err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		if isTar || string(b) != payload {
			t.Fatalf("SnapshotRead file: isTar=%v content=%q", isTar, b)
		}
		rc, isTar, err = d.SnapshotRead(ctx, autoRef.ID, agentapi.HomeDir)
		if err != nil {
			t.Fatalf("SnapshotRead dir: %v", err)
		}
		b, _ = io.ReadAll(rc)
		rc.Close()
		if !isTar || !bytes.Contains(b, []byte(payload)) {
			t.Fatalf("SnapshotRead dir: isTar=%v len=%d", isTar, len(b))
		}
		if _, _, err := d.SnapshotRead(ctx, autoRef.ID, "/nonexistent/x"); !errors.Is(err, runtime.ErrNotFound) {
			t.Errorf("SnapshotRead missing: want ErrNotFound, got %v", err)
		}
	})

	step("StopResumeReuse", func(t *testing.T) {
		// The caller's stop sequence: sync, pause, snapshot "stop". Starting from that
		// snapshot while the machine still exists may reuse the disk.
		s.sync(t, id)
		if err := d.Pause(ctx, id); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		ref, err := d.Snapshot(ctx, id, "stop")
		if err != nil {
			t.Fatalf("Snapshot stop: %v", err)
		}
		m := s.start(t, id, runtime.Source{Snapshot: ref.ID})
		t.Logf("resume DiskReused=%v", m.DiskReused)
		s.waitHealthy(t, id)
		if got := s.getFile(t, id, testFile); got != payload {
			t.Fatalf("after resume read %q", got)
		}
	})

	step("DestroyStartFromSnapshot", func(t *testing.T) {
		s.putFile(t, id, testFile, payload+"v2\n")
		s.sync(t, id)
		ref, err := d.Snapshot(ctx, id, "auto")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if err := d.Destroy(ctx, id); err != nil {
			t.Fatalf("Destroy: %v", err)
		}
		if _, err := d.Inspect(ctx, id); !errors.Is(err, runtime.ErrNotFound) {
			t.Fatalf("Inspect after Destroy: want ErrNotFound, got %v", err)
		}
		if snaps, _ := d.ListSnapshots(ctx, id); len(snaps) < 3 {
			t.Fatalf("Destroy must keep snapshots, have %d", len(snaps))
		}
		m := s.start(t, id, runtime.Source{Snapshot: ref.ID})
		if m.DiskReused {
			t.Error("DiskReused after Destroy")
		}
		s.waitHealthy(t, id)
		if got := s.getFile(t, id, testFile); got != payload+"v2\n" {
			t.Fatalf("after restore read %q", got)
		}
	})

	step("Restart", func(t *testing.T) {
		if err := d.Restart(ctx, id); err != nil {
			t.Fatalf("Restart: %v", err)
		}
		s.waitHealthy(t, id)
		if got := s.getFile(t, id, testFile); got != payload+"v2\n" {
			t.Fatalf("after restart read %q", got)
		}
	})

	step("Network", func(t *testing.T) {
		if opts.SkipNetwork {
			t.Skip("SkipNetwork")
		}
		if !s.egress(t, id, opts.EgressHost, opts.EgressPort) {
			t.Skipf("%s:%s not reachable with an open policy (offline?)", opts.EgressHost, opts.EgressPort)
		}
		st, err := d.SetNetworkPolicy(ctx, id, api.NetworkPolicy{Mode: "deny"})
		if err != nil {
			t.Fatalf("SetNetworkPolicy deny: %v", err)
		}
		t.Logf("deny status=%s", st)
		if st == "enforced" && s.egress(t, id, opts.EgressHost, opts.EgressPort) {
			t.Fatal("egress still works under deny")
		}
		st, err = d.SetNetworkPolicy(ctx, id, api.NetworkPolicy{Mode: "allow", Allow: []string{opts.EgressHost + "/32"}})
		if err != nil {
			t.Fatalf("SetNetworkPolicy allow: %v", err)
		}
		if st == "enforced" {
			if !s.egress(t, id, opts.EgressHost, opts.EgressPort) {
				t.Error("allowed host unreachable")
			}
			if s.egress(t, id, opts.OtherHost, opts.EgressPort) {
				t.Error("host outside the allow list reachable")
			}
		}
		if _, err := d.SetNetworkPolicy(ctx, id, api.NetworkPolicy{Mode: "open"}); err != nil {
			t.Fatalf("SetNetworkPolicy open: %v", err)
		}
		if !s.egress(t, id, opts.EgressHost, opts.EgressPort) {
			t.Error("egress broken after reopening")
		}
		// The health check must keep working whatever the policy.
		s.waitHealthy(t, id)
	})

	step("SaveDeleteDiskStartFromSaved", func(t *testing.T) {
		s.sync(t, id)
		ref, err := d.Snapshot(ctx, id, "auto")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		sv, err := d.SaveSnapshot(ctx, ref.ID, saved)
		if err != nil {
			t.Fatalf("SaveSnapshot: %v", err)
		}
		s.savedRef = sv.ID
		if err := d.DeleteDisk(ctx, id); err != nil {
			t.Fatalf("DeleteDisk: %v", err)
		}
		if snaps, err := d.ListSnapshots(ctx, id); err != nil || len(snaps) != 0 {
			t.Fatalf("after DeleteDisk ListSnapshots = %v, %v", snaps, err)
		}
		if _, err := d.Inspect(ctx, id); !errors.Is(err, runtime.ErrNotFound) {
			t.Fatalf("Inspect after DeleteDisk: %v", err)
		}
		s.start(t, id2, runtime.Source{Snapshot: sv.ID})
		s.waitHealthy(t, id2)
		if got := s.getFile(t, id2, testFile); got != payload+"v2\n" {
			t.Fatalf("from saved read %q", got)
		}
		if err := d.DeleteDisk(ctx, id2); err != nil {
			t.Fatalf("DeleteDisk 2: %v", err)
		}
		if err := d.DeleteSnapshot(ctx, sv.ID); err != nil {
			t.Fatalf("DeleteSnapshot saved: %v", err)
		}
	})
}

type suite struct {
	t        *testing.T
	d        runtime.Driver
	opts     Options
	token    string
	savedRef string
}

func (s *suite) start(t *testing.T, id string, src runtime.Source) *runtime.Machine {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	m, err := s.d.Start(ctx, runtime.MachineSpec{
		SandboxID: id, Size: s.opts.Size, Source: src, AgentToken: s.token, Hostname: id,
		Labels: map[string]string{"suite": "drivertest"},
	})
	if err != nil {
		t.Fatalf("Start(%s, %+v): %v", id, src, err)
	}
	if m.SandboxID != id || m.State != "running" {
		t.Fatalf("Start returned %+v", m)
	}
	got, err := s.d.Inspect(ctx, id)
	if err != nil || got.State != "running" {
		t.Fatalf("Inspect after Start: %+v, %v", got, err)
	}
	return m
}

func (s *suite) wantState(t *testing.T, id, state string) {
	t.Helper()
	m, err := s.d.Inspect(context.Background(), id)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if m.State != state {
		t.Fatalf("state = %s, want %s", m.State, state)
	}
}

// do sends one request to the agent over a fresh DialAgent connection.
func (s *suite) do(ctx context.Context, id, method, path string, body io.Reader) (*http.Response, error) {
	client := &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return s.d.DialAgent(ctx, id) },
		DisableKeepAlives: true,
	}}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	return client.Do(req)
}

func (s *suite) waitHealthy(t *testing.T, id string) {
	t.Helper()
	c := agentclient.New(func(ctx context.Context) (net.Conn, error) { return s.d.DialAgent(ctx, id) }, s.token)
	defer c.Close()
	deadline := time.Now().Add(s.opts.HealthTimeout)
	var last error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		h, err := c.Health(ctx)
		cancel()
		if err == nil && h.OK {
			return
		}
		if err == nil {
			err = fmt.Errorf("health ok=false: %+v", h)
		}
		last = err
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("agent of %s not healthy after %s: %v", id, s.opts.HealthTimeout, last)
}

func (s *suite) putFile(t *testing.T, id, path, content string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := s.do(ctx, id, "PUT", "/v1/files/raw?path="+url.QueryEscape(path), strings.NewReader(content))
	if err != nil {
		t.Fatalf("PUT %s: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("PUT %s: %d %s", path, resp.StatusCode, b)
	}
}

func (s *suite) getFile(t *testing.T, id, path string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := s.do(ctx, id, "GET", "/v1/files/raw?path="+url.QueryEscape(path), nil)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: %d %s", path, resp.StatusCode, b)
	}
	return string(b)
}

func (s *suite) sync(t *testing.T, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := s.do(ctx, id, "POST", "/v1/sync", nil)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	resp.Body.Close()
}

// egress reports whether a TCP connection from inside the sandbox to host:port succeeds,
// using the agent's forward endpoint. For port 80 it also requires an HTTP answer, so an
// agent that answers 101 before dialing is handled.
func (s *suite) egress(t *testing.T, id, host, port string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := s.d.DialAgent(ctx, id)
	if err != nil {
		t.Fatalf("DialAgent: %v", err)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	fmt.Fprintf(conn, "GET /v1/forward?port=%s&host=%s HTTP/1.1\r\nHost: agent\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n",
		port, url.QueryEscape(host), s.token, agentapi.UpgradeTCP)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return false
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return false
	}
	if port != "80" {
		return true
	}
	fmt.Fprintf(conn, "HEAD / HTTP/1.0\r\nHost: %s\r\n\r\n", host)
	line, err := br.ReadString('\n')
	return err == nil && strings.HasPrefix(line, "HTTP/")
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

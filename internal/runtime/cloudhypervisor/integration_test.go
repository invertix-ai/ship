//go:build linux

package cloudhypervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/runtime/drivertest"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Integration tests boot real VMs. They need root, /dev/kvm, cloud-hypervisor, the
// firmware, nftables and an imported base image. Run them with:
//
//	SHIP_TEST_CH=1 SHIP_CH_IMAGE=ubuntu-24.04-min go test ./internal/runtime/cloudhypervisor/ -run Integration -v
//
// Optional: SHIP_CH_STORAGE=zfs|reflink, SHIP_CH_DATASET (tank/ship), SHIP_CH_REFLINK_DIR.

func integrationConfig(t *testing.T) Config {
	t.Helper()
	if os.Getenv("SHIP_TEST_CH") != "1" {
		t.Skip("set SHIP_TEST_CH=1 to boot real VMs")
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	c := Config{
		StateDir:        envOr("SHIP_CH_STATE_DIR", "/var/lib/ship/vms-test"),
		Storage:         envOr("SHIP_CH_STORAGE", "zfs"),
		ZFSDataset:      envOr("SHIP_CH_DATASET", "tank/ship"),
		ReflinkDir:      envOr("SHIP_CH_REFLINK_DIR", "/var/lib/ship/disks"),
		DefaultImage:    envOr("SHIP_CH_IMAGE", "ubuntu-24.04"),
		PublicHost:      "127.0.0.1",
		ReserveMemoryMB: 512,
	}
	c.Network.Pool = envOr("SHIP_CH_POOL", "10.89.0.0/24")
	c.Network.DNSPort = 10153
	c.ShutdownTimeoutSeconds = 10
	return c
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

var (
	sharedOnce sync.Once
	shared     *Driver
	sharedErr  error
)

// sharedDriver returns one driver per test binary (the DNS proxy port can be bound once).
func sharedDriver(t *testing.T) *Driver {
	c := integrationConfig(t)
	sharedOnce.Do(func() { shared, sharedErr = New(context.Background(), c, Options{}) })
	if sharedErr != nil {
		t.Fatal(sharedErr)
	}
	return shared
}

func TestIntegrationConformance(t *testing.T) {
	d := sharedDriver(t)
	drivertest.Run(t, func() runtime.Driver { return d }, drivertest.Options{
		Image:         d.cfg.DefaultImage,
		HealthTimeout: 180 * time.Second,
	})
}

// TestIntegrationForkAndRecover forks a running sandbox from an auto snapshot, checks that
// the fork has the parent's file, recovers the driver from its state directory (simulated
// shipd restart) and checks domain allow lists through the DNS proxy.
func TestIntegrationForkAndRecover(t *testing.T) {
	d := sharedDriver(t)
	ctx := context.Background()
	token := "itest-token-0123456789"
	a, b := fmt.Sprintf("it-a-%d", time.Now().Unix()%100000), fmt.Sprintf("it-b-%d", time.Now().Unix()%100000)
	t.Cleanup(func() {
		if os.Getenv("SHIP_CH_KEEP") == "1" {
			return
		}
		d.DeleteDisk(context.Background(), b)
		d.DeleteDisk(context.Background(), a)
	})
	size := runtime.Size{Name: "small", VCPU: 1, MemoryMB: 1024, DiskGB: 8}
	if _, err := d.Start(ctx, runtime.MachineSpec{SandboxID: a, Size: size, AgentToken: token, Hostname: a}); err != nil {
		t.Fatal(err)
	}
	waitHealth(t, d, a, token, healthTimeout())
	agentDo(t, d, a, token, "PUT", "/v1/files/raw?path="+url.QueryEscape(agentapi.HomeDir+"/fork.txt"), "from parent\n")
	agentDo(t, d, a, token, "POST", "/v1/sync", "")
	ref, err := d.Snapshot(ctx, a, "auto")
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()
	if _, err := d.Start(ctx, runtime.MachineSpec{SandboxID: b, Size: size, Source: runtime.Source{Snapshot: ref.ID}, AgentToken: token + "-b", Hostname: b}); err != nil {
		t.Fatal(err)
	}
	waitHealth(t, d, b, token+"-b", healthTimeout())
	t.Logf("fork healthy after %s", time.Since(t0).Round(time.Millisecond))
	if got := agentDo(t, d, b, token+"-b", "GET", "/v1/files/raw?path="+url.QueryEscape(agentapi.HomeDir+"/fork.txt"), ""); got != "from parent\n" {
		t.Fatalf("fork read %q", got)
	}
	ma, _ := d.Inspect(ctx, a)
	mb, _ := d.Inspect(ctx, b)
	if ma.IPv4 == mb.IPv4 || ma.SSHEndpoint == mb.SSHEndpoint {
		t.Errorf("parent and fork share network identity: %+v %+v", ma, mb)
	}
	gn, ok := d.GuestNetwork(b)
	t.Logf("fork guest network %+v (ok=%v), machine %+v", gn, ok, mb)

	// Hostname and DNS inside the fork (DNS through the host proxy, open mode).
	out := execIn(t, d, b, token+"-b", "hostname && getent hosts github.com || echo DNSFAIL")
	t.Logf("fork exec: %s", out)
	if !strings.Contains(out, b) {
		t.Errorf("hostname not applied: %q", out)
	}
	if strings.Contains(out, "DNSFAIL") {
		t.Errorf("DNS through the host proxy failed in open mode: %q", out)
	}

	// Domain allow list: only *.github.com resolves and connects.
	if _, err := d.SetNetworkPolicy(ctx, b, apiPolicy("allow", "*.github.com")); err != nil {
		t.Fatal(err)
	}
	out = execIn(t, d, b, token+"-b", "getent hosts api.github.com >/dev/null && echo GH_OK; getent hosts example.com >/dev/null && echo EX_OK; timeout 5 bash -c 'exec 3<>/dev/tcp/api.github.com/443' && echo GH_TCP")
	t.Logf("allow-list exec: %s", out)
	if !strings.Contains(out, "GH_OK") || strings.Contains(out, "EX_OK") || !strings.Contains(out, "GH_TCP") {
		t.Errorf("allow list not enforced as expected: %q", out)
	}

	// Simulated shipd restart: a second driver instance on the same state dir must find
	// both machines running and reach their agents.
	d.net.Close()
	c := d.cfg
	d2, err := New(ctx, c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a, b} {
		m, err := d2.Inspect(ctx, id)
		if err != nil || m.State != "running" {
			t.Fatalf("after recover %s: %+v %v", id, m, err)
		}
	}
	waitHealth(t, d2, a, token, 30*time.Second)
	shared = d2 // later tests and cleanup use the live instance
	d = d2
}

func apiPolicy(mode string, allow ...string) api.NetworkPolicy {
	return api.NetworkPolicy{Mode: mode, Allow: allow}
}

func waitHealth(t *testing.T, d *Driver, id, token string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		resp, err := agentReq(ctx, d, id, token, "GET", "/v1/health", "")
		if err == nil {
			var h agentapi.Health
			json.NewDecoder(resp.Body).Decode(&h)
			resp.Body.Close()
			if h.OK {
				cancel()
				return
			}
			last = resp.Status
		} else {
			last = err.Error()
		}
		cancel()
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s not healthy: %s\nserial tail:\n%s", id, last, tailFile(d.get(id).path("serial.log"), 3000))
}

func agentReq(ctx context.Context, d *Driver, id, token, method, path, body string) (*http.Response, error) {
	client := &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return d.DialAgent(ctx, id) },
		DisableKeepAlives: true,
	}}
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if strings.HasPrefix(body, "{") {
		req.Header.Set("Content-Type", "application/json")
	}
	return client.Do(req)
}

func agentDo(t *testing.T, d *Driver, id, token, method, path, body string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	resp, err := agentReq(ctx, d, id, token, method, path, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	return string(b)
}

// execIn runs a shell command through the agent's /v1/exec and returns its output.
func execIn(t *testing.T, d *Driver, id, token, cmd string) string {
	t.Helper()
	body, _ := json.Marshal(api.CommandRequest{Command: cmd, TimeoutSeconds: 30})
	out := agentDo(t, d, id, token, "POST", "/v1/exec", string(body))
	var res api.CommandResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("exec result %q: %v", out, err)
	}
	return res.Stdout + res.Stderr
}

func healthTimeout() time.Duration {
	if s := os.Getenv("SHIP_CH_HEALTH_TIMEOUT"); s != "" {
		if d, err := time.ParseDuration(s); err == nil {
			return d
		}
	}
	return 180 * time.Second
}

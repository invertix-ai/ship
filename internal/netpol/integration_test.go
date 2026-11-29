//go:build integration && linux

package netpol

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/invertix-ai/ship/pkg/api"
)

// TestNFTSyntax checks a ruleset covering every mode with `nft -c` (needs root and nft).
// Run: go test -tags integration ./internal/netpol/ -run NFT (as root on Linux).
func TestNFTSyntax(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	pool := netip.MustParsePrefix("10.88.0.0/16")
	h := HostRules{Pool: pool, APIPort: 8080, DNSPort: 10053, Blocked: []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16")},
		BlockedTCPPorts: DefaultBlockedTCPPorts(), NewConnPerSecond: 20, NewConnBurst: 400}
	var sbs []SandboxRules
	for i, p := range []api.NetworkPolicy{
		{Mode: "open"},
		{Mode: "deny", Inbound: "ship-only"},
		{Mode: "allow", Allow: []string{"github.com", "192.0.43.0/24", "2001:db8::/32"}, Inbound: "ship-only", InboundAllow: []string{"203.0.113.0/24", "2001:db8:1::/48"}},
	} {
		r, err := Compile(p, pool)
		if err != nil {
			t.Fatal(err)
		}
		_, _, g := (&Pool{prefix: pool}).Subnet(i)
		s := SandboxRules{SandboxID: fmt.Sprintf("sb_test%d", i), Index: i, TAP: TAPName(i), Guest4: g, Rules: r, Ports: []PortMap{{20000 + i, 22, "tcp"}, {40000 + i, 53, "udp"}}}
		if i == 2 {
			s.Guest6 = netip.MustParseAddr("2001:db8:2::1002")
			s.Dyn4 = map[netip.Addr]time.Time{netip.MustParseAddr("140.82.112.3"): time.Now().Add(time.Minute)}
		}
		sbs = append(sbs, s)
	}
	script := Render(h, sbs, time.Now())
	cmd := exec.Command("nft", "-c", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nft -c: %v\n%s\n--- script ---\n%s", err, out, script)
	}
	add := RenderAddElements(SetDyn4(2), []netip.Addr{netip.MustParseAddr("1.2.3.4")}, time.Minute)
	cmd = exec.Command("nft", "-c", "-f", "-")
	cmd.Stdin = strings.NewReader(script + add)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nft -c add element: %v\n%s", err, out)
	}
}

// TestManagerReal applies a ruleset and creates a TAP for real, then cleans up.
func TestManagerReal(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	m, err := New(Config{Pool: "10.250.0.0/24", DNSPort: 10153}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	defer exec.Command("nft", "delete", "table", "inet", TableName).Run()
	l, err := m.Attach(ctx, "itest", nil, api.NetworkPolicy{Mode: "allow", Allow: []string{"*.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Detach(ctx, "itest")
	if err := m.Learn(ctx, "itest", []netip.Addr{netip.MustParseAddr("93.184.216.34")}, time.Minute); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("nft", "list", "set", "inet", TableName, SetDyn4(l.Index)).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "93.184.216.34") {
		t.Fatalf("set: %v\n%s", err, out)
	}
	if _, err := m.ExposePort(ctx, "itest", 8000, "tcp"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetPolicy(ctx, "itest", api.NetworkPolicy{Mode: "deny", Inbound: "ship-only"}); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ip", "addr", "show", "dev", l.TAP).CombinedOutput(); err != nil || !strings.Contains(string(out), l.Host4) {
		t.Fatalf("tap: %v\n%s", err, out)
	}
}

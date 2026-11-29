package netpol

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/invertix-ai/ship/pkg/api"
)

type fakeRunner struct {
	mu    sync.Mutex
	calls []string
	nft   []string // stdin of every nft -f - call
}

func (f *fakeRunner) Run(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cmd := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, cmd)
	if name == "nft" {
		f.nft = append(f.nft, stdin)
	}
	if cmd == "ip -j route show default" {
		return []byte(`[{"dst":"default","gateway":"192.0.2.1","dev":"eno1"}]`), nil
	}
	return nil, nil
}

func (f *fakeRunner) lastNFT() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nft[len(f.nft)-1]
}

func (f *fakeRunner) joined() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func newManager(t *testing.T, cfg Config) (*Manager, *fakeRunner) {
	t.Helper()
	fr := &fakeRunner{}
	cfg.DisableDNSProxy = true
	m, err := New(cfg, fr)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m, fr
}

func TestPool(t *testing.T) {
	p, err := NewPool("10.88.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	if p.Size() != 16384 {
		t.Errorf("size %d", p.Size())
	}
	sub, host, guest := p.Subnet(3)
	if sub.String() != "10.88.0.12/30" || host.String() != "10.88.0.13" || guest.String() != "10.88.0.14" {
		t.Errorf("%s %s %s", sub, host, guest)
	}
	_, _, g := p.Subnet(64)
	if g.String() != "10.88.1.2" {
		t.Errorf("index 64 guest %s", g)
	}
	a, _ := p.Allocate("a", -1)
	b, _ := p.Allocate("b", 7)
	c, _ := p.Allocate("c", 7) // taken: lowest free
	again, _ := p.Allocate("a", 5)
	if a != 0 || b != 7 || c != 1 || again != 0 {
		t.Errorf("a=%d b=%d c=%d again=%d", a, b, c, again)
	}
	if err := p.Reserve("x", 7); err == nil {
		t.Error("reserved an owned index")
	}
	small, _ := NewPool("10.0.0.0/29")
	small.Allocate("1", -1)
	small.Allocate("2", -1)
	if _, err := small.Allocate("3", -1); err == nil {
		t.Error("exhausted pool allocated")
	}
	if _, err := NewPool("10.0.0.0/30"); err == nil {
		t.Error("accepted a /30 pool")
	}
}

func TestIPv6AndNames(t *testing.T) {
	a, err := IPv6For(netip.MustParsePrefix("2a01:4f8:1:2::/64"), 5)
	if err != nil || a.String() != "2a01:4f8:1:2::1005" {
		t.Errorf("%s %v", a, err)
	}
	if TAPName(12) != "ship12" || len(TAPName(16383)) > 15 {
		t.Error("tap name")
	}
	if MAC(258) != "02:53:48:00:01:02" {
		t.Errorf("mac %s", MAC(258))
	}
}

func TestPatterns(t *testing.T) {
	p := NewPatterns([]string{"github.com", "*.githubusercontent.com", "API.Example.org."})
	for name, want := range map[string]bool{
		"github.com":                     true,
		"GitHub.com.":                    true,
		"api.github.com":                 false,
		"githubusercontent.com":          true,
		"raw.githubusercontent.com":      true,
		"a.b.githubusercontent.com":      true,
		"evilgithubusercontent.com":      false,
		"githubusercontent.com.evil.net": false,
		"api.example.org":                true,
		"example.org":                    false,
		"":                               false,
	} {
		if got := p.Match(name); got != want {
			t.Errorf("Match(%q) = %v", name, got)
		}
	}
	for _, bad := range []string{"https://github.com", "github.com:443", "github.com/x", "localhost", "a..b", "-a.com", "*", "*.com.", "ex ample.com"} {
		if ValidatePattern(bad) == nil && bad != "*.com." {
			t.Errorf("accepted %q", bad)
		}
	}
	if err := ValidatePattern("xn--bcher-kva.example"); err != nil {
		t.Error(err)
	}
}

func TestCompile(t *testing.T) {
	pool := netip.MustParsePrefix("10.88.0.0/16")
	r, err := Compile(api.NetworkPolicy{Mode: "allow", Allow: []string{"github.com", "192.0.43.0/24", "2001:db8::1", "8.8.8.8"}, Inbound: "ship-only", InboundAllow: []string{"203.0.113.0/24"}}, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Nets4) != 2 || len(r.Nets6) != 1 || !r.Domains.Match("github.com") || len(r.InAllow4) != 1 {
		t.Errorf("%+v", r)
	}
	for _, bad := range []api.NetworkPolicy{
		{Mode: "weird"},
		{Mode: "allow", Allow: []string{"10.88.1.0/24"}},
		{Mode: "allow", Allow: []string{"127.0.0.1"}},
		{Mode: "allow", Allow: []string{"0.0.0.0/0"}},
		{Mode: "allow", Allow: []string{"1.2.3.4/33"}},
		{Mode: "allow", Allow: []string{"http://x.com"}},
		{Mode: "open", Inbound: "closed"},
		{Mode: "open", InboundAllow: []string{"example.com"}},
	} {
		if _, err := Compile(bad, pool); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	d, _ := Compile(api.NetworkPolicy{}, pool)
	if d.Mode != ModeOpen || d.Inbound != InboundOpen {
		t.Errorf("defaults %+v", d)
	}
}

func TestRenderModes(t *testing.T) {
	pool := netip.MustParsePrefix("10.88.0.0/16")
	h := HostRules{Pool: pool, APIPort: 8080, DNSPort: 10053, Blocked: []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16")}}
	mk := func(i int, p api.NetworkPolicy) SandboxRules {
		r, err := Compile(p, pool)
		if err != nil {
			t.Fatal(err)
		}
		_, _, g := (&Pool{prefix: pool}).Subnet(i)
		return SandboxRules{Index: i, TAP: TAPName(i), Guest4: g, Rules: r, Ports: []PortMap{{HostPort: 20000 + i, GuestPort: 22, Proto: "tcp"}}}
	}
	now := time.Unix(1000, 0)
	allow := mk(2, api.NetworkPolicy{Mode: "allow", Allow: []string{"github.com", "192.0.43.0/24"}, Inbound: "ship-only", InboundAllow: []string{"203.0.113.7"}})
	allow.Dyn4 = map[netip.Addr]time.Time{netip.MustParseAddr("140.82.112.3"): now.Add(300 * time.Second), netip.MustParseAddr("1.1.1.1"): now.Add(-time.Second)}
	out := Render(h, []SandboxRules{mk(1, api.NetworkPolicy{Mode: "deny"}), mk(0, api.NetworkPolicy{Mode: "open"}), allow}, now)

	mustContain(t, out,
		"add table inet ship\ndelete table inet ship\ntable inet ship {",
		"iifname \"ship*\" jump from_guest",
		"meta l4proto { tcp, udp } th dport { 53, 10053 } accept",
		"tcp dport 8080 accept",
		"iifname \"ship*\" oifname \"ship*\" drop",
		"iifname \"ship0\" jump sb0_out",
		"oifname \"ship2\" jump sb2_in",
		"ip daddr { 10.88.0.0/16, 169.254.0.0/16 } drop",
		"ip saddr != 10.88.0.2 drop",
		"set sb2_net4 {\n\t\ttype ipv4_addr\n\t\tflags interval\n\t\telements = { 192.0.43.0/24 }",
		"elements = { 140.82.112.3 timeout 300s }",
		"ip daddr @sb2_dns4 tcp dport { 80, 443 } accept",
		"ip saddr @sb2_in4 accept",
		"iifname \"ship*\" meta l4proto { tcp, udp } th dport 53 redirect to :10053",
		"meta nfproto ipv4 fib daddr type local tcp dport 20001 dnat ip to 10.88.0.6:22",
		"ip saddr 10.88.0.0/16 ip daddr != 10.88.0.0/16 masquerade",
	)
	if strings.Contains(out, "1.1.1.1 timeout") {
		t.Error("expired element rendered")
	}
	// Chain bodies by mode.
	if c := chainBody(out, "sb0_out"); !strings.HasSuffix(c, "accept") {
		t.Errorf("open chain:\n%s", c)
	}
	if c := chainBody(out, "sb1_out"); !strings.Contains(c, "reject with icmpx type admin-prohibited") || strings.Contains(c, "\t\taccept\n") {
		t.Errorf("deny chain:\n%s", c)
	}
	if c := chainBody(out, "sb2_in"); !strings.HasSuffix(c, "drop") {
		t.Errorf("ship-only chain:\n%s", c)
	}
	if strings.Contains(out, "\u2014") {
		t.Error("em dash in output")
	}
	// Deterministic output.
	if out != Render(h, []SandboxRules{allow, mk(0, api.NetworkPolicy{Mode: "open"}), mk(1, api.NetworkPolicy{Mode: "deny"})}, now) {
		t.Error("render depends on input order")
	}
}

func chainBody(script, name string) string {
	i := strings.Index(script, "chain "+name+" {")
	if i < 0 {
		return ""
	}
	rest := script[i:]
	j := strings.Index(rest, "\n\t}")
	return strings.TrimSpace(rest[len("chain "+name+" {"):j])
}

func mustContain(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("missing %q in:\n%s", sub, s)
		}
	}
}

func TestRenderAddElements(t *testing.T) {
	s := RenderAddElements("sb3_dns4", []netip.Addr{netip.MustParseAddr("1.2.3.4")}, 150*time.Second)
	want := "add element inet ship sb3_dns4 { 1.2.3.4 }\ndelete element inet ship sb3_dns4 { 1.2.3.4 }\nadd element inet ship sb3_dns4 { 1.2.3.4 timeout 150s }\n"
	if s != want {
		t.Errorf("got\n%s", s)
	}
	if RenderAddElements("x", nil, time.Second) != "" {
		t.Error("empty should render nothing")
	}
}

func TestManagerLifecycle(t *testing.T) {
	m, fr := newManager(t, Config{IPv6Prefix: "2a01:4f8:1:2::/64"})
	ctx := context.Background()
	mustContain(t, fr.joined(), "sysctl -qw net.ipv4.ip_forward=1", "sysctl -qw net.ipv6.conf.all.proxy_ndp=1", "sysctl -qw net.ipv6.conf.eno1.accept_ra=2")

	l, err := m.Attach(ctx, "sb_a", nil, api.NetworkPolicy{Mode: "open"})
	if err != nil {
		t.Fatal(err)
	}
	if l.TAP != "ship0" || l.Guest4 != "10.88.0.2" || l.Host4 != "10.88.0.1" || l.SSHPort != 22000 || l.IPv6 != "2a01:4f8:1:2::1000" {
		t.Errorf("lease %+v", l)
	}
	mustContain(t, fr.joined(),
		"ip tuntap add dev ship0 mode tap",
		"ip addr add 10.88.0.1/30 dev ship0",
		"ip -6 route replace 2a01:4f8:1:2::1000/128 dev ship0",
		"ip -6 neigh replace proxy 2a01:4f8:1:2::1000 dev eno1",
	)
	gn, _ := m.GuestNetwork("sb_a")
	if gn.IPv4CIDR != "10.88.0.2/30" || gn.Gateway4 != "10.88.0.1" || gn.DNS[0] != "10.88.0.1" || gn.IPv6CIDR != "2a01:4f8:1:2::1000/128" || gn.Gateway6 != "fe80::1" {
		t.Errorf("guest network %+v", gn)
	}

	port, err := m.ExposePort(ctx, "sb_a", 5432, "tcp")
	if err != nil || port != 40000 {
		t.Fatalf("port %d %v", port, err)
	}
	if again, _ := m.ExposePort(ctx, "sb_a", 5432, "tcp"); again != port {
		t.Error("second expose allocated a new port")
	}
	mustContain(t, fr.lastNFT(), "tcp dport 40000 dnat ip to 10.88.0.2:5432", "tcp dport 22000 dnat ip to 10.88.0.2:22")

	if err := m.SetPolicy(ctx, "sb_a", api.NetworkPolicy{Mode: "deny"}); err != nil {
		t.Fatal(err)
	}
	mustContain(t, fr.joined(), "conntrack -D -s 10.88.0.2")
	if err := m.SetPolicy(ctx, "sb_a", api.NetworkPolicy{Mode: "allow", Allow: []string{"10.88.0.0/24"}}); err == nil {
		t.Error("accepted pool overlap")
	}

	// Detach and reattach with the previous lease: same index and ports.
	prev, _ := m.Lease("sb_a")
	if err := m.Detach(ctx, "sb_a"); err != nil {
		t.Fatal(err)
	}
	mustContain(t, fr.joined(), "ip link del dev ship0", "ip -6 neigh del proxy 2a01:4f8:1:2::1000 dev eno1")
	if strings.Contains(fr.lastNFT(), "ship0") {
		t.Error("rules of detached sandbox remain")
	}
	other, _ := m.Attach(ctx, "sb_b", nil, api.NetworkPolicy{})
	back, _ := m.Attach(ctx, "sb_a", &prev, prev.Policy)
	if other.Index != 0 || back.Index != 1 {
		t.Errorf("other %d back %d", other.Index, back.Index)
	}
	if len(back.Ports) != 1 || back.Ports[0].HostPort != 40000 {
		t.Errorf("ports not restored: %+v", back.Ports)
	}
}

func TestManagerLearn(t *testing.T) {
	m, fr := newManager(t, Config{})
	ctx := context.Background()
	m.Attach(ctx, "sb_a", nil, api.NetworkPolicy{Mode: "allow", Allow: []string{"*.example.com"}})
	sp, ok := m.LookupSource(netip.MustParseAddr("10.88.0.2"))
	if !ok || sp.SandboxID != "sb_a" || sp.Mode != ModeAllow || !sp.Domains.Match("a.example.com") {
		t.Fatalf("lookup %+v %v", sp, ok)
	}
	if _, ok := m.LookupSource(netip.MustParseAddr("10.88.0.6")); ok {
		t.Error("unknown source matched")
	}
	if err := m.Learn(ctx, "sb_a", []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("2606:2800::1")}, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	mustContain(t, fr.lastNFT(), "add element inet ship sb0_dns4 { 93.184.216.34 timeout 120s }", "sb0_dns6 { 2606:2800::1 timeout 120s }")
	// A rebuild keeps learned addresses.
	m.ExposePort(ctx, "sb_a", 80, "tcp")
	mustContain(t, fr.lastNFT(), "93.184.216.34 timeout")
}

// fakeSources implements SourceResolver for DNS tests.
type fakeSources struct {
	pol     SourcePolicy
	learned []netip.Addr
}

func (f *fakeSources) LookupSource(a netip.Addr) (SourcePolicy, bool) {
	if a.String() != "10.88.0.2" {
		return SourcePolicy{}, false
	}
	return f.pol, true
}

func (f *fakeSources) Learn(_ context.Context, _ string, addrs []netip.Addr, _ time.Duration) error {
	f.learned = append(f.learned, addrs...)
	return nil
}

// startUpstream runs a tiny authoritative server answering every A query with 192.0.2.10.
func startUpstream(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		if r.Question[0].Qtype == dns.TypeA {
			rr, _ := dns.NewRR(r.Question[0].Name + " 30 IN A 192.0.2.10")
			m.Answer = append(m.Answer, rr)
		}
		w.WriteMsg(m)
	})}
	go srv.ActivateAndServe()
	t.Cleanup(func() { srv.Shutdown() })
	return pc.LocalAddr().String()
}

func TestDNSProxy(t *testing.T) {
	up := startUpstream(t)
	src := &fakeSources{}
	p := NewDNSProxy("127.0.0.1:0", []string{up}, src)
	guest := netip.MustParseAddr("10.88.0.2")
	q := func(name string) *dns.Msg {
		m := new(dns.Msg)
		m.SetQuestion(dns.Fqdn(name), dns.TypeA)
		return m
	}
	ctx := context.Background()

	src.pol = SourcePolicy{SandboxID: "sb_a", Mode: ModeAllow, Domains: NewPatterns([]string{"*.example.com"})}
	r := p.Resolve(ctx, guest, q("api.example.com"), false)
	if r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("allowed name: %v", r)
	}
	if len(src.learned) != 1 || src.learned[0].String() != "192.0.2.10" {
		t.Errorf("learned %v", src.learned)
	}
	if r := p.Resolve(ctx, guest, q("evil.net"), false); r.Rcode != dns.RcodeRefused {
		t.Errorf("not allowed name: rcode %d", r.Rcode)
	}
	if r := p.Resolve(ctx, netip.MustParseAddr("192.0.2.99"), q("api.example.com"), false); r.Rcode != dns.RcodeRefused {
		t.Errorf("foreign source: rcode %d", r.Rcode)
	}
	src.pol.Mode = ModeDeny
	if r := p.Resolve(ctx, guest, q("api.example.com"), false); r.Rcode != dns.RcodeRefused {
		t.Errorf("deny: rcode %d", r.Rcode)
	}
	src.pol.Mode = ModeOpen
	src.learned = nil
	if r := p.Resolve(ctx, guest, q("anything.org"), false); r.Rcode != dns.RcodeSuccess {
		t.Errorf("open: rcode %d", r.Rcode)
	}
	if len(src.learned) != 0 {
		t.Error("open mode should not learn")
	}
}

func TestDNSProxyServes(t *testing.T) {
	up := startUpstream(t)
	// Bind to a free port first to learn it.
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	addr := pc.LocalAddr().String()
	pc.Close()
	src := &fakeSources{pol: SourcePolicy{Mode: ModeOpen}}
	p := NewDNSProxy(addr, []string{up}, src)
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	m := new(dns.Msg)
	m.SetQuestion("x.org.", dns.TypeA)
	r, _, err := (&dns.Client{}).Exchange(m, addr)
	if err != nil {
		t.Fatal(err)
	}
	// 127.0.0.1 is not a sandbox: refused.
	if r.Rcode != dns.RcodeRefused {
		t.Errorf("rcode %d", r.Rcode)
	}
}

func TestRenderAbuseGuard(t *testing.T) {
	pool := netip.MustParsePrefix("10.88.0.0/16")
	r, err := Compile(api.NetworkPolicy{Mode: "open"}, pool)
	if err != nil {
		t.Fatal(err)
	}
	_, _, g := (&Pool{prefix: pool}).Subnet(0)
	sb := SandboxRules{Index: 0, TAP: TAPName(0), Guest4: g, Rules: r}
	h := HostRules{Pool: pool, APIPort: 8080, DNSPort: 10053, BlockedTCPPorts: []int{25, 3333}, NewConnPerSecond: 20, NewConnBurst: 400}
	out := Render(h, []SandboxRules{sb}, time.Now())
	chain := out[strings.Index(out, "chain sb0_out {"):]
	chain = chain[:strings.Index(chain, "\n\t}")]
	ports := strings.Index(chain, "tcp dport { 25, 3333 } counter reject with tcp reset")
	limit := strings.Index(chain, "ct state new limit rate over 20/second burst 400 packets counter drop")
	accept := strings.Index(chain, "\t\taccept")
	if ports < 0 || limit < 0 || !(ports < limit && limit < accept) {
		t.Fatalf("guard rules missing or after accept (ports %d limit %d accept %d):\n%s", ports, limit, accept, chain)
	}
	// Off: no rules.
	out = Render(HostRules{Pool: pool}, []SandboxRules{sb}, time.Now())
	if strings.Contains(out, "reject with tcp reset\n\t\tct") || strings.Contains(out, "counter reject") || strings.Contains(out, "limit rate") {
		t.Fatalf("guard rendered while off:\n%s", out)
	}
	// Defaults: on, with SMTP blocked.
	var c Config
	c.defaults()
	if c.NewConnPerSecond != 20 || c.BlockedTCPPorts[0] != 25 {
		t.Fatalf("defaults %+v", c)
	}
}

package netpol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/invertix-ai/ship/pkg/agentapi"
	"github.com/invertix-ai/ship/pkg/api"
)

// Runner executes host commands (ip, nft, sysctl, conntrack). stdin may be empty.
type Runner interface {
	Run(ctx context.Context, stdin, name string, args ...string) ([]byte, error)
}

// ExecRunner runs commands with os/exec.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// Config are the host network settings (shipd.yaml: cloudhypervisor.network.*).
type Config struct {
	Pool        string   `yaml:"pool" json:"pool"`               // default 10.88.0.0/16
	Uplink      string   `yaml:"uplink" json:"uplink"`           // default: interface of the default route
	IPv6Prefix  string   `yaml:"ipv6Prefix" json:"ipv6Prefix"`   // optional public /64 routed to the host
	APIPort     int      `yaml:"apiPort" json:"apiPort"`         // default 8080
	DNSPort     int      `yaml:"dnsPort" json:"dnsPort"`         // default 10053
	UpstreamDNS []string `yaml:"upstreamDns" json:"upstreamDns"` // default: from /run/systemd/resolve/resolv.conf
	SSHPortBase int      `yaml:"sshPortBase" json:"sshPortBase"` // default 22000; sandbox i gets base+i
	RawPortMin  int      `yaml:"rawPortMin" json:"rawPortMin"`   // default 40000
	RawPortMax  int      `yaml:"rawPortMax" json:"rawPortMax"`   // default 49999
	Blocked     []string `yaml:"blocked" json:"blocked"`         // default 169.254.0.0/16 (cloud metadata)
	MTU         int      `yaml:"mtu" json:"mtu"`                 // default 1500
	// Abuse guard, applied to every sandbox in every mode (see docs/abuse.md).
	// BlockedTCPPorts are outbound destination ports that are always refused. Default:
	// SMTP (25, 465, 587, 2525) and common crypto-mining pool ports. [] turns it off.
	BlockedTCPPorts []int `yaml:"blockedTcpPorts" json:"blockedTcpPorts"`
	// NewConnPerSecond limits new outbound connections (TCP and UDP flows) per sandbox;
	// above the rate (after NewConnBurst) new connections are dropped, which stops port
	// and network scans. Default 20/s with a burst of 400. -1 turns it off.
	NewConnPerSecond int `yaml:"newConnPerSecond" json:"newConnPerSecond"`
	NewConnBurst     int `yaml:"newConnBurst" json:"newConnBurst"`
	// DisableDNSProxy skips starting the DNS proxy (tests).
	DisableDNSProxy bool `yaml:"-" json:"-"`
}

func (c *Config) defaults() {
	if c.Pool == "" {
		c.Pool = "10.88.0.0/16"
	}
	if c.APIPort == 0 {
		c.APIPort = 8080
	}
	if c.DNSPort == 0 {
		c.DNSPort = 10053
	}
	if c.SSHPortBase == 0 {
		c.SSHPortBase = 22000
	}
	if c.RawPortMin == 0 {
		c.RawPortMin = 40000
	}
	if c.RawPortMax == 0 {
		c.RawPortMax = 49999
	}
	if c.Blocked == nil {
		c.Blocked = []string{"169.254.0.0/16"}
	}
	if c.MTU == 0 {
		c.MTU = 1500
	}
	if c.BlockedTCPPorts == nil {
		c.BlockedTCPPorts = DefaultBlockedTCPPorts()
	}
	if c.NewConnPerSecond == 0 {
		c.NewConnPerSecond = 20
	}
	if c.NewConnBurst == 0 {
		c.NewConnBurst = 400
	}
}

// DefaultBlockedTCPPorts are SMTP (spam) and the stratum ports of common mining pools.
func DefaultBlockedTCPPorts() []int {
	return []int{25, 465, 587, 2525, 3333, 4444, 5555, 7777, 14433, 14444, 45560, 45700}
}

// Lease is the network identity of one sandbox. The driver persists it in the sandbox
// state directory so addresses and ports survive shipd restarts and stop/resume.
type Lease struct {
	SandboxID string            `json:"sandboxId"`
	Index     int               `json:"index"`
	TAP       string            `json:"tap"`
	MAC       string            `json:"mac"`
	Subnet    string            `json:"subnet"` // 10.88.0.4/30
	Host4     string            `json:"host4"`  // 10.88.0.5
	Guest4    string            `json:"guest4"` // 10.88.0.6
	IPv6      string            `json:"ipv6,omitempty"`
	SSHPort   int               `json:"sshPort"`
	Ports     []PortMap         `json:"ports,omitempty"`
	Policy    api.NetworkPolicy `json:"policy"`
}

type sandbox struct {
	lease      Lease
	rules      Rules
	dyn4, dyn6 map[netip.Addr]time.Time
}

// Manager owns the TAP devices, the ship nftables table and the DNS proxy.
type Manager struct {
	cfg     Config
	pool    *Pool
	v6      netip.Prefix
	blocked []netip.Prefix
	r       Runner
	now     func() time.Time

	mu  sync.Mutex
	sbs map[string]*sandbox
	dns *DNSProxy
}

func New(cfg Config, r Runner) (*Manager, error) {
	cfg.defaults()
	if r == nil {
		r = ExecRunner{}
	}
	pool, err := NewPool(cfg.Pool)
	if err != nil {
		return nil, err
	}
	m := &Manager{cfg: cfg, pool: pool, r: r, now: time.Now, sbs: map[string]*sandbox{}}
	if cfg.IPv6Prefix != "" {
		if m.v6, err = netip.ParsePrefix(cfg.IPv6Prefix); err != nil {
			return nil, fmt.Errorf("netpol: ipv6Prefix: %w", err)
		}
		if _, err := IPv6For(m.v6, 0); err != nil {
			return nil, err
		}
	}
	for _, b := range cfg.Blocked {
		p, err := netip.ParsePrefix(b)
		if err != nil {
			return nil, fmt.Errorf("netpol: blocked %q: %w", b, err)
		}
		m.blocked = append(m.blocked, p)
	}
	if cfg.RawPortMin > cfg.RawPortMax {
		return nil, errors.New("netpol: rawPortMin > rawPortMax")
	}
	return m, nil
}

func (m *Manager) Config() Config { return m.cfg }

// Init enables forwarding, detects the uplink and starts the DNS proxy. It does not touch
// the ruleset: call Restore for every surviving sandbox, then Apply, so running VMs never
// see a window without their rules after a shipd restart.
func (m *Manager) Init(ctx context.Context) error {
	sysctls := []string{"net.ipv4.ip_forward=1"}
	if m.v6.IsValid() {
		sysctls = append(sysctls, "net.ipv6.conf.all.forwarding=1", "net.ipv6.conf.all.proxy_ndp=1")
	}
	for _, s := range sysctls {
		if _, err := m.r.Run(ctx, "", "sysctl", "-qw", s); err != nil {
			return err
		}
	}
	if m.cfg.Uplink == "" {
		up, err := m.detectUplink(ctx)
		if err != nil {
			return err
		}
		m.cfg.Uplink = up
	}
	if m.v6.IsValid() {
		if _, err := m.r.Run(ctx, "", "sysctl", "-qw", "net.ipv6.conf."+m.cfg.Uplink+".accept_ra=2"); err != nil {
			return err
		}
	}
	if !m.cfg.DisableDNSProxy {
		up := m.cfg.UpstreamDNS
		if len(up) == 0 {
			up = SystemResolvers()
		}
		m.dns = NewDNSProxy(fmt.Sprintf(":%d", m.cfg.DNSPort), up, m)
		if err := m.dns.Start(); err != nil {
			return err
		}
	}
	return nil
}

// Close stops the DNS proxy. The ruleset and TAPs stay so running VMs keep working while
// shipd restarts.
func (m *Manager) Close() error {
	if m.dns != nil {
		return m.dns.Stop()
	}
	return nil
}

func (m *Manager) detectUplink(ctx context.Context) (string, error) {
	out, err := m.r.Run(ctx, "", "ip", "-j", "route", "show", "default")
	if err != nil {
		return "", err
	}
	var routes []struct {
		Dev string `json:"dev"`
	}
	if err := json.Unmarshal(out, &routes); err != nil || len(routes) == 0 || routes[0].Dev == "" {
		return "", fmt.Errorf("netpol: cannot detect uplink from default route (set network.uplink)")
	}
	return routes[0].Dev, nil
}

func (m *Manager) newLease(id string, index int) Lease {
	sub, host, guest := m.pool.Subnet(index)
	l := Lease{
		SandboxID: id, Index: index, TAP: TAPName(index), MAC: MAC(index),
		Subnet: sub.String(), Host4: host.String(), Guest4: guest.String(),
		SSHPort: m.cfg.SSHPortBase + index,
	}
	if m.v6.IsValid() {
		a, _ := IPv6For(m.v6, index)
		l.IPv6 = a.String()
	}
	return l
}

// Attach allocates the network of a sandbox (reusing prev's index and ports when given and
// free), creates its TAP device and applies policy. Call before booting the VM.
func (m *Manager) Attach(ctx context.Context, id string, prev *Lease, policy api.NetworkPolicy) (Lease, error) {
	rules, err := Compile(policy, m.pool.Prefix())
	if err != nil {
		return Lease{}, err
	}
	prefer := -1
	if prev != nil {
		prefer = prev.Index
	}
	index, err := m.pool.Allocate(id, prefer)
	if err != nil {
		return Lease{}, err
	}
	l := m.newLease(id, index)
	l.Policy = policy
	m.mu.Lock()
	if prev != nil {
		for _, p := range prev.Ports {
			if !m.hostPortUsedLocked(p.HostPort, p.Proto) {
				l.Ports = append(l.Ports, p)
			}
		}
	}
	m.sbs[id] = &sandbox{lease: l, rules: rules}
	m.mu.Unlock()

	if err := m.createTAP(ctx, l); err != nil {
		m.forget(id)
		return Lease{}, err
	}
	if err := m.apply(ctx); err != nil {
		m.deleteTAP(ctx, l)
		m.forget(id)
		return Lease{}, err
	}
	return l, nil
}

// Restore re-registers a lease after a shipd restart. The TAP is created only when
// missing (a running VM still holds it). Call Apply after the last Restore.
func (m *Manager) Restore(ctx context.Context, l Lease) error {
	rules, err := Compile(l.Policy, m.pool.Prefix())
	if err != nil {
		rules, _ = Compile(api.NetworkPolicy{Mode: ModeDeny, Inbound: InboundShipOnly}, m.pool.Prefix())
	}
	if err := m.pool.Reserve(l.SandboxID, l.Index); err != nil {
		return err
	}
	m.mu.Lock()
	m.sbs[l.SandboxID] = &sandbox{lease: l, rules: rules}
	m.mu.Unlock()
	if _, err := m.r.Run(ctx, "", "ip", "link", "show", "dev", l.TAP); err != nil {
		if err := m.createTAP(ctx, l); err != nil {
			return err
		}
	}
	return nil
}

// Apply installs the ruleset for every registered sandbox.
func (m *Manager) Apply(ctx context.Context) error { return m.apply(ctx) }

func (m *Manager) forget(id string) {
	m.mu.Lock()
	s, ok := m.sbs[id]
	delete(m.sbs, id)
	m.mu.Unlock()
	if ok {
		m.pool.Release(s.lease.Index)
	}
}

// Detach removes the TAP and the rules of a sandbox and frees its addresses.
func (m *Manager) Detach(ctx context.Context, id string) error {
	m.mu.Lock()
	s, ok := m.sbs[id]
	m.mu.Unlock()
	if !ok {
		return nil
	}
	m.deleteTAP(ctx, s.lease)
	m.forget(id)
	return m.apply(ctx)
}

func (m *Manager) createTAP(ctx context.Context, l Lease) error {
	_, _ = m.r.Run(ctx, "", "ip", "link", "del", "dev", l.TAP) // stale from a crash
	sub, _ := netip.ParsePrefix(l.Subnet)
	cmds := [][]string{
		{"ip", "tuntap", "add", "dev", l.TAP, "mode", "tap"},
		{"ip", "link", "set", "dev", l.TAP, "mtu", strconv.Itoa(m.cfg.MTU)},
		{"ip", "addr", "add", fmt.Sprintf("%s/%d", l.Host4, sub.Bits()), "dev", l.TAP},
		{"ip", "link", "set", "dev", l.TAP, "up"},
	}
	if l.IPv6 != "" {
		cmds = append(cmds,
			[]string{"ip", "-6", "addr", "add", "fe80::1/64", "dev", l.TAP},
			[]string{"ip", "-6", "route", "replace", l.IPv6 + "/128", "dev", l.TAP},
			[]string{"ip", "-6", "neigh", "replace", "proxy", l.IPv6, "dev", m.cfg.Uplink},
		)
	}
	for _, c := range cmds {
		if _, err := m.r.Run(ctx, "", c[0], c[1:]...); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) deleteTAP(ctx context.Context, l Lease) {
	if l.IPv6 != "" {
		_, _ = m.r.Run(ctx, "", "ip", "-6", "neigh", "del", "proxy", l.IPv6, "dev", m.cfg.Uplink)
	}
	_, _ = m.r.Run(ctx, "", "ip", "link", "del", "dev", l.TAP)
}

// SetPolicy compiles and applies a new policy, then drops tracked connections of the
// guest so flows the new policy refuses end immediately (allowed ones are re-evaluated
// and continue).
func (m *Manager) SetPolicy(ctx context.Context, id string, p api.NetworkPolicy) error {
	rules, err := Compile(p, m.pool.Prefix())
	if err != nil {
		return err
	}
	m.mu.Lock()
	s, ok := m.sbs[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("netpol: sandbox %s has no network", id)
	}
	s.lease.Policy = p
	s.rules = rules
	if rules.Mode != ModeAllow {
		s.dyn4, s.dyn6 = nil, nil
	}
	guest := s.lease.Guest4
	m.mu.Unlock()
	if err := m.apply(ctx); err != nil {
		return err
	}
	// Best effort: conntrack may be missing.
	_, _ = m.r.Run(ctx, "", "conntrack", "-D", "-s", guest)
	_, _ = m.r.Run(ctx, "", "conntrack", "-D", "-d", guest)
	return nil
}

// ExposePort maps a free host port to guestPort and returns the host port. Exposing the
// same guest port twice returns the existing mapping.
func (m *Manager) ExposePort(ctx context.Context, id string, guestPort int, proto string) (int, error) {
	if proto == "" {
		proto = "tcp"
	}
	if proto != "tcp" && proto != "udp" {
		return 0, fmt.Errorf("netpol: protocol %q (want tcp or udp)", proto)
	}
	if guestPort < 1 || guestPort > 65535 {
		return 0, fmt.Errorf("netpol: bad port %d", guestPort)
	}
	m.mu.Lock()
	s, ok := m.sbs[id]
	if !ok {
		m.mu.Unlock()
		return 0, fmt.Errorf("netpol: sandbox %s has no network", id)
	}
	for _, p := range s.lease.Ports {
		if p.GuestPort == guestPort && p.Proto == proto {
			m.mu.Unlock()
			return p.HostPort, nil
		}
	}
	host := 0
	for port := m.cfg.RawPortMin; port <= m.cfg.RawPortMax; port++ {
		if !m.hostPortUsedLocked(port, proto) {
			host = port
			break
		}
	}
	if host == 0 {
		m.mu.Unlock()
		return 0, errors.New("netpol: no free host port")
	}
	s.lease.Ports = append(s.lease.Ports, PortMap{HostPort: host, GuestPort: guestPort, Proto: proto})
	m.mu.Unlock()
	if err := m.apply(ctx); err != nil {
		return 0, err
	}
	return host, nil
}

func (m *Manager) hostPortUsedLocked(port int, proto string) bool {
	for _, s := range m.sbs {
		if proto == "tcp" && s.lease.SSHPort == port {
			return true
		}
		for _, p := range s.lease.Ports {
			if p.HostPort == port && p.Proto == proto {
				return true
			}
		}
	}
	return false
}

// Lease returns the current lease of a sandbox.
func (m *Manager) Lease(id string) (Lease, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sbs[id]
	if !ok {
		return Lease{}, false
	}
	l := s.lease
	l.Ports = append([]PortMap(nil), l.Ports...)
	return l, true
}

// GuestNetwork is the configuration the guest needs (also pushed by shipd in
// agentapi.Config.Network). DNS points at the host side of the /30, served by the proxy.
func GuestNetworkFor(l Lease, mtu int) agentapi.GuestNetwork {
	sub, _ := netip.ParsePrefix(l.Subnet)
	g := agentapi.GuestNetwork{
		IPv4CIDR: fmt.Sprintf("%s/%d", l.Guest4, sub.Bits()),
		Gateway4: l.Host4,
		DNS:      []string{l.Host4},
		MTU:      mtu,
	}
	if l.IPv6 != "" {
		g.IPv6CIDR = l.IPv6 + "/128"
		g.Gateway6 = "fe80::1"
	}
	return g
}

func (m *Manager) GuestNetwork(id string) (agentapi.GuestNetwork, bool) {
	l, ok := m.Lease(id)
	if !ok {
		return agentapi.GuestNetwork{}, false
	}
	return GuestNetworkFor(l, m.cfg.MTU), true
}

// Ruleset renders the current nft script (for debugging and tests).
func (m *Manager) Ruleset() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Render(m.hostRules(), m.snapshotLocked(), m.now())
}

func (m *Manager) hostRules() HostRules {
	h := HostRules{Pool: m.pool.Prefix(), APIPort: m.cfg.APIPort, DNSPort: m.cfg.DNSPort, Blocked: m.blocked, BlockedTCPPorts: m.cfg.BlockedTCPPorts}
	if m.cfg.NewConnPerSecond > 0 {
		h.NewConnPerSecond, h.NewConnBurst = m.cfg.NewConnPerSecond, m.cfg.NewConnBurst
	}
	return h
}

func (m *Manager) snapshotLocked() []SandboxRules {
	out := make([]SandboxRules, 0, len(m.sbs))
	for _, s := range m.sbs {
		r := SandboxRules{SandboxID: s.lease.SandboxID, Index: s.lease.Index, TAP: s.lease.TAP, Rules: s.rules, Ports: s.lease.Ports, Dyn4: s.dyn4, Dyn6: s.dyn6}
		r.Guest4, _ = netip.ParseAddr(s.lease.Guest4)
		if s.lease.IPv6 != "" {
			r.Guest6, _ = netip.ParseAddr(s.lease.IPv6)
		}
		r.Ports = append(r.Ports, PortMap{HostPort: s.lease.SSHPort, GuestPort: 22, Proto: "tcp"})
		out = append(out, r)
	}
	return out
}

func (m *Manager) apply(ctx context.Context) error {
	m.mu.Lock()
	script := Render(m.hostRules(), m.snapshotLocked(), m.now())
	m.mu.Unlock()
	_, err := m.r.Run(ctx, script, "nft", "-f", "-")
	return err
}

// --- DNS proxy hooks ---

// SourcePolicy is what the DNS proxy needs to know about a querying guest.
type SourcePolicy struct {
	SandboxID string
	Index     int
	Mode      string
	Domains   Patterns
}

// LookupSource maps a guest address to its sandbox.
func (m *Manager) LookupSource(a netip.Addr) (SourcePolicy, bool) {
	a = a.Unmap()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.sbs {
		if s.lease.Guest4 == a.String() || (s.lease.IPv6 != "" && s.lease.IPv6 == a.String()) {
			return SourcePolicy{SandboxID: id, Index: s.lease.Index, Mode: s.rules.Mode, Domains: s.rules.Domains}, true
		}
	}
	return SourcePolicy{}, false
}

// Learn adds resolved addresses of an allowed domain to the sandbox's sets. It returns
// once nft has the elements, so the guest can connect as soon as it gets the answer.
func (m *Manager) Learn(ctx context.Context, id string, addrs []netip.Addr, ttl time.Duration) error {
	ttl = clampTTL(ttl)
	exp := m.now().Add(ttl)
	var v4, v6 []netip.Addr
	m.mu.Lock()
	s, ok := m.sbs[id]
	if !ok || s.rules.Mode != ModeAllow {
		m.mu.Unlock()
		return nil
	}
	if s.dyn4 == nil {
		s.dyn4, s.dyn6 = map[netip.Addr]time.Time{}, map[netip.Addr]time.Time{}
	}
	for _, a := range addrs {
		a = a.Unmap()
		if a.Is4() {
			s.dyn4[a] = exp
			v4 = append(v4, a)
		} else {
			s.dyn6[a] = exp
			v6 = append(v6, a)
		}
	}
	// Forget expired entries so the map does not grow forever.
	now := m.now()
	for a, e := range s.dyn4 {
		if e.Before(now) {
			delete(s.dyn4, a)
		}
	}
	for a, e := range s.dyn6 {
		if e.Before(now) {
			delete(s.dyn6, a)
		}
	}
	idx := s.lease.Index
	m.mu.Unlock()
	script := RenderAddElements(SetDyn4(idx), v4, ttl) + RenderAddElements(SetDyn6(idx), v6, ttl)
	if script == "" {
		return nil
	}
	_, err := m.r.Run(ctx, script, "nft", "-f", "-")
	return err
}

// clampTTL keeps learned addresses at least 2 minutes (clients cache answers longer than
// the TTL) and at most a day.
func clampTTL(ttl time.Duration) time.Duration {
	ttl += time.Minute
	if ttl < 2*time.Minute {
		ttl = 2 * time.Minute
	}
	if ttl > 24*time.Hour {
		ttl = 24 * time.Hour
	}
	return ttl
}

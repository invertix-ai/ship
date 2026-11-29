package netpol

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// TableName is the one nftables table Ship owns. It is rebuilt atomically on every change.
const TableName = "ship"

// HostRules are the host-wide parameters of the ruleset.
type HostRules struct {
	Pool    netip.Prefix
	APIPort int // Ship API / AI proxy port on the host, reachable from guests in every mode
	DNSPort int // local port of the DNS proxy; guest DNS (any destination, port 53) is redirected here
	// Blocked destinations for every guest, in every mode (the pool itself is always added).
	Blocked []netip.Prefix
	// BlockedTCPPorts are destination ports refused for every guest, in every mode.
	BlockedTCPPorts []int
	// NewConnPerSecond > 0 limits new outbound connections per sandbox (burst NewConnBurst).
	NewConnPerSecond, NewConnBurst int
}

// PortMap is a DNAT from a host port to a guest port.
type PortMap struct {
	HostPort  int    `json:"hostPort"`
	GuestPort int    `json:"guestPort"`
	Proto     string `json:"proto"` // tcp | udp
}

// SandboxRules is everything the ruleset needs for one sandbox.
type SandboxRules struct {
	SandboxID string // shown as a rule comment, so `nft list table inet ship` names sandboxes
	Index     int
	TAP       string
	Guest4    netip.Addr
	Guest6    netip.Addr // invalid when the sandbox has no public IPv6
	Rules     Rules
	Ports     []PortMap
	// Addresses learned by the DNS proxy for allow-mode domains, with expiry.
	Dyn4, Dyn6 map[netip.Addr]time.Time
}

func chainOut(i int) string { return fmt.Sprintf("sb%d_out", i) }
func chainIn(i int) string  { return fmt.Sprintf("sb%d_in", i) }

// SetDyn4 and SetDyn6 are the per-sandbox sets the DNS proxy fills.
func SetDyn4(i int) string { return fmt.Sprintf("sb%d_dns4", i) }
func SetDyn6(i int) string { return fmt.Sprintf("sb%d_dns6", i) }

// Render produces an nft script that atomically replaces the ship table.
func Render(h HostRules, sbs []SandboxRules, now time.Time) string {
	sbs = append([]SandboxRules(nil), sbs...)
	sort.Slice(sbs, func(i, j int) bool { return sbs[i].Index < sbs[j].Index })

	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }

	// "add" makes the delete succeed when the table does not exist yet; the whole file is
	// one transaction, so traffic never sees a half-built ruleset.
	w("add table inet %s", TableName)
	w("delete table inet %s", TableName)
	w("table inet %s {", TableName)

	blocked := append([]netip.Prefix{h.Pool}, h.Blocked...)
	var blocked4, blocked6 []netip.Prefix
	for _, p := range blocked {
		if !p.IsValid() {
			continue
		}
		if p.Addr().Is4() {
			blocked4 = append(blocked4, p)
		} else {
			blocked6 = append(blocked6, p)
		}
	}

	for _, s := range sbs {
		i := s.Index
		set := func(name, typ string, flags string, elems []string) {
			w("\tset %s {", name)
			w("\t\ttype %s", typ)
			if flags != "" {
				w("\t\tflags %s", flags)
			}
			if len(elems) > 0 {
				w("\t\telements = { %s }", strings.Join(elems, ", "))
			}
			w("\t}")
		}
		if s.Rules.Mode == ModeAllow {
			set(fmt.Sprintf("sb%d_net4", i), "ipv4_addr", "interval", prefixes(s.Rules.Nets4))
			set(fmt.Sprintf("sb%d_net6", i), "ipv6_addr", "interval", prefixes(s.Rules.Nets6))
			set(SetDyn4(i), "ipv4_addr", "timeout", dynElems(s.Dyn4, now))
			set(SetDyn6(i), "ipv6_addr", "timeout", dynElems(s.Dyn6, now))
		}
		if s.Rules.Inbound == InboundShipOnly {
			set(fmt.Sprintf("sb%d_in4", i), "ipv4_addr", "interval", prefixes(s.Rules.InAllow4))
			set(fmt.Sprintf("sb%d_in6", i), "ipv6_addr", "interval", prefixes(s.Rules.InAllow6))
		}
	}

	// Guest to host: only DNS (redirected to the proxy), the Ship API port and ICMP.
	w("\tchain input {")
	w("\t\ttype filter hook input priority filter; policy accept;")
	w("\t\tiifname \"ship*\" jump from_guest")
	w("\t}")
	w("\tchain from_guest {")
	w("\t\tct state established,related accept")
	w("\t\tmeta l4proto { tcp, udp } th dport { 53, %d } accept", h.DNSPort)
	if h.APIPort > 0 {
		w("\t\ttcp dport %d accept", h.APIPort)
	}
	w("\t\tmeta l4proto icmp accept")
	w("\t\tmeta l4proto ipv6-icmp accept")
	w("\t\tdrop")
	w("\t}")

	w("\tchain forward {")
	w("\t\ttype filter hook forward priority filter; policy accept;")
	w("\t\tiifname \"ship*\" oifname \"ship*\" drop")
	for _, s := range sbs {
		w("\t\tiifname %q jump %s%s", s.TAP, chainOut(s.Index), comment(s.SandboxID))
		w("\t\toifname %q jump %s%s", s.TAP, chainIn(s.Index), comment(s.SandboxID))
	}
	w("\t}")

	for _, s := range sbs {
		i := s.Index
		// Egress.
		w("\tchain %s {", chainOut(i))
		w("\t\tct state established,related accept")
		if s.Guest4.IsValid() {
			w("\t\tip saddr != %s drop", s.Guest4) // anti spoofing
		}
		if s.Guest6.IsValid() {
			w("\t\tip6 saddr != { %s, fe80::/10 } drop", s.Guest6)
		} else {
			w("\t\tmeta nfproto ipv6 drop")
		}
		if len(blocked4) > 0 {
			w("\t\tip daddr { %s } drop", strings.Join(prefixes(blocked4), ", "))
		}
		if len(blocked6) > 0 {
			w("\t\tip6 daddr { %s } drop", strings.Join(prefixes(blocked6), ", "))
		}
		// Abuse guard: spam and mining ports, then a new-connection rate limit (scans).
		if len(h.BlockedTCPPorts) > 0 {
			w("\t\ttcp dport { %s } counter reject with tcp reset", joinInts(h.BlockedTCPPorts))
		}
		if h.NewConnPerSecond > 0 {
			burst := max(h.NewConnBurst, 1)
			w("\t\tct state new limit rate over %d/second burst %d packets counter drop", h.NewConnPerSecond, burst)
		}
		switch s.Rules.Mode {
		case ModeOpen:
			w("\t\taccept")
		case ModeAllow:
			w("\t\tip daddr @sb%d_net4 accept", i)
			w("\t\tip6 daddr @sb%d_net6 accept", i)
			w("\t\tip daddr @%s tcp dport { 80, 443 } accept", SetDyn4(i))
			w("\t\tip6 daddr @%s tcp dport { 80, 443 } accept", SetDyn6(i))
			fallthrough
		default: // deny
			w("\t\tmeta l4proto tcp reject with tcp reset")
			w("\t\treject with icmpx type admin-prohibited")
		}
		w("\t}")

		// Inbound (new connections from outside: DNATed ports and the public IPv6).
		w("\tchain %s {", chainIn(i))
		w("\t\tct state established,related accept")
		if s.Rules.Inbound == InboundShipOnly {
			w("\t\tip saddr @sb%d_in4 accept", i)
			w("\t\tip6 saddr @sb%d_in6 accept", i)
			w("\t\tmeta l4proto ipv6-icmp accept") // neighbor discovery, PMTU
			w("\t\tdrop")
		} else {
			w("\t\taccept")
		}
		w("\t}")
	}

	// NAT.
	w("\tchain prerouting {")
	w("\t\ttype nat hook prerouting priority dstnat; policy accept;")
	w("\t\tiifname \"ship*\" meta l4proto { tcp, udp } th dport 53 redirect to :%d", h.DNSPort)
	writeDNAT(w, sbs)
	w("\t}")
	w("\tchain output {")
	w("\t\ttype nat hook output priority dstnat; policy accept;")
	writeDNAT(w, sbs)
	w("\t}")
	w("\tchain postrouting {")
	w("\t\ttype nat hook postrouting priority srcnat; policy accept;")
	if h.Pool.IsValid() {
		w("\t\tip saddr %s ip daddr != %s masquerade", h.Pool, h.Pool)
	}
	w("\t}")
	w("}")
	return b.String()
}

func writeDNAT(w func(string, ...any), sbs []SandboxRules) {
	for _, s := range sbs {
		if !s.Guest4.IsValid() {
			continue
		}
		for _, p := range s.Ports {
			w("\t\tmeta nfproto ipv4 fib daddr type local %s dport %d dnat ip to %s:%d", p.Proto, p.HostPort, s.Guest4, p.GuestPort)
		}
	}
}

// comment renders an nft rule comment for safe ids (letters, digits, _ and -).
func comment(id string) string {
	if id == "" || len(id) > 64 {
		return ""
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return ""
		}
	}
	return fmt.Sprintf(" comment %q", id)
}

func joinInts(ns []int) string {
	s := make([]string, 0, len(ns))
	for _, n := range ns {
		s = append(s, fmt.Sprint(n))
	}
	return strings.Join(s, ", ")
}

func prefixes(ps []netip.Prefix) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		if p.IsSingleIP() {
			out = append(out, p.Addr().String())
		} else {
			out = append(out, p.String())
		}
	}
	return out
}

func dynElems(m map[netip.Addr]time.Time, now time.Time) []string {
	var out []string
	for a, exp := range m {
		left := exp.Sub(now)
		if left < time.Second {
			continue
		}
		out = append(out, fmt.Sprintf("%s timeout %ds", a, int(left.Seconds())))
	}
	sortStrings(out)
	return out
}

func sortStrings(s []string) { sort.Strings(s) }

// RenderAddElements produces an nft script that adds (or refreshes the timeout of)
// addresses in a dynamic set. Delete then add inside one transaction refreshes elements
// that already exist.
func RenderAddElements(set string, addrs []netip.Addr, ttl time.Duration) string {
	if len(addrs) == 0 {
		return ""
	}
	var list []string
	for _, a := range addrs {
		list = append(list, a.String())
	}
	elems := strings.Join(list, ", ")
	var withTO []string
	for _, a := range list {
		withTO = append(withTO, fmt.Sprintf("%s timeout %ds", a, int(ttl.Seconds())))
	}
	return fmt.Sprintf("add element inet %[1]s %[2]s { %[3]s }\ndelete element inet %[1]s %[2]s { %[3]s }\nadd element inet %[1]s %[2]s { %[4]s }\n",
		TableName, set, elems, strings.Join(withTO, ", "))
}

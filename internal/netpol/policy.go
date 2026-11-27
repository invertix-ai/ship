package netpol

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Egress and inbound modes (api.NetworkPolicy.Mode / .Inbound).
const (
	ModeOpen  = "open"
	ModeDeny  = "deny"
	ModeAllow = "allow"

	InboundOpen     = "open"
	InboundShipOnly = "ship-only"
)

// Rules is a validated, normalized policy.
type Rules struct {
	Mode     string
	Nets4    []netip.Prefix // allow mode: any protocol and port
	Nets6    []netip.Prefix
	Domains  Patterns // allow mode: TCP 80 and 443 to resolved addresses
	Inbound  string
	InAllow4 []netip.Prefix // ship-only: sources allowed to reach DNATed ports and the IPv6 address
	InAllow6 []netip.Prefix
}

// Compile validates p. pool is the sandbox address pool; entries that overlap it, and
// loopback, link-local, multicast or unspecified addresses, are refused.
func Compile(p api.NetworkPolicy, pool netip.Prefix) (Rules, error) {
	r := Rules{Mode: p.Mode, Inbound: p.Inbound}
	if r.Mode == "" {
		r.Mode = ModeOpen
	}
	if r.Inbound == "" {
		r.Inbound = InboundOpen
	}
	switch r.Mode {
	case ModeOpen, ModeDeny, ModeAllow:
	default:
		return Rules{}, fmt.Errorf("netpol: unknown mode %q", p.Mode)
	}
	switch r.Inbound {
	case InboundOpen, InboundShipOnly:
	default:
		return Rules{}, fmt.Errorf("netpol: unknown inbound mode %q", p.Inbound)
	}
	if r.Mode == ModeAllow {
		var domains []string
		for _, e := range p.Allow {
			e = strings.TrimSpace(e)
			if e == "" {
				continue
			}
			if pfx, ok, err := parseNet(e); ok {
				if err != nil {
					return Rules{}, err
				}
				if err := checkPublic(pfx, pool); err != nil {
					return Rules{}, fmt.Errorf("netpol: allow entry %q: %w", e, err)
				}
				if pfx.Addr().Is4() {
					r.Nets4 = append(r.Nets4, pfx)
				} else {
					r.Nets6 = append(r.Nets6, pfx)
				}
				continue
			}
			if err := ValidatePattern(e); err != nil {
				return Rules{}, err
			}
			domains = append(domains, e)
		}
		r.Domains = NewPatterns(domains)
	}
	for _, e := range p.InboundAllow {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		pfx, ok, err := parseNet(e)
		if !ok || err != nil {
			return Rules{}, fmt.Errorf("netpol: inboundAllow entry %q is not an IP or CIDR", e)
		}
		if pfx.Addr().Is4() {
			r.InAllow4 = append(r.InAllow4, pfx)
		} else {
			r.InAllow6 = append(r.InAllow6, pfx)
		}
	}
	for _, s := range [][]netip.Prefix{r.Nets4, r.Nets6, r.InAllow4, r.InAllow6} {
		sort.Slice(s, func(i, j int) bool { return s[i].String() < s[j].String() })
	}
	return r, nil
}

// parseNet parses an IP or CIDR. ok is false when s does not look like one (a domain).
func parseNet(s string) (netip.Prefix, bool, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, true, fmt.Errorf("netpol: bad CIDR %q: %w", s, err)
		}
		return p.Masked(), true, nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, false, nil
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), true, nil
}

func checkPublic(p netip.Prefix, pool netip.Prefix) error {
	a := p.Addr()
	switch {
	case a.IsLoopback(), a.IsLinkLocalUnicast(), a.IsMulticast(), a.IsUnspecified(), a.IsLinkLocalMulticast():
		return fmt.Errorf("address is not routable")
	case p.Bits() == 0:
		return fmt.Errorf("use mode open instead of a default route")
	case pool.IsValid() && p.Overlaps(pool):
		return fmt.Errorf("overlaps the sandbox network %s", pool)
	}
	return nil
}

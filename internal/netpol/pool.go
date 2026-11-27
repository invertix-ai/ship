// Package netpol implements host networking for VM sandboxes: one TAP device per sandbox
// with a /30 out of a pool, NAT to the uplink, optional public IPv6, per-sandbox nftables
// chains for egress and inbound policy, DNAT for SSH and raw ports, and a DNS proxy that
// enforces domain allow lists by filling nftables sets.
package netpol

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"
)

// ErrPoolExhausted means every /30 of the pool is in use.
var ErrPoolExhausted = errors.New("netpol: address pool exhausted")

// Pool hands out /30 subnets of a larger prefix by index. Index i covers
// base+4i .. base+4i+3: host is +1, guest is +2.
type Pool struct {
	mu     sync.Mutex
	prefix netip.Prefix
	size   int
	used   map[int]string // index -> owner
}

func NewPool(cidr string) (*Pool, error) {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return nil, fmt.Errorf("netpol: pool %q: %w", cidr, err)
	}
	if !p.Addr().Is4() || p.Bits() > 29 {
		return nil, fmt.Errorf("netpol: pool %q must be IPv4 and at least a /29", cidr)
	}
	p = p.Masked()
	return &Pool{prefix: p, size: 1 << (30 - p.Bits()), used: map[int]string{}}, nil
}

func (p *Pool) Prefix() netip.Prefix { return p.prefix }
func (p *Pool) Size() int            { return p.size }

// Allocate returns the index already owned by owner, the preferred index when free (to
// keep a sandbox's address across restarts), or the lowest free index.
func (p *Pool) Allocate(owner string, prefer int) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, o := range p.used {
		if o == owner {
			return i, nil
		}
	}
	if prefer >= 0 && prefer < p.size {
		if _, taken := p.used[prefer]; !taken {
			p.used[prefer] = owner
			return prefer, nil
		}
	}
	for i := 0; i < p.size; i++ {
		if _, taken := p.used[i]; !taken {
			p.used[i] = owner
			return i, nil
		}
	}
	return -1, fmt.Errorf("%w: %s", ErrPoolExhausted, p.prefix)
}

// Reserve marks index as owned by owner (used when restoring state).
func (p *Pool) Reserve(owner string, index int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if index < 0 || index >= p.size {
		return fmt.Errorf("netpol: index %d outside pool", index)
	}
	if o, taken := p.used[index]; taken && o != owner {
		return fmt.Errorf("netpol: index %d already owned by %s", index, o)
	}
	p.used[index] = owner
	return nil
}

func (p *Pool) Release(index int) {
	p.mu.Lock()
	delete(p.used, index)
	p.mu.Unlock()
}

func (p *Pool) InUse() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.used)
}

// Subnet returns the /30, host and guest addresses of index.
func (p *Pool) Subnet(index int) (subnet netip.Prefix, host, guest netip.Addr) {
	b := p.prefix.Addr().As4()
	v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	v += uint32(index) * 4
	at := func(off uint32) netip.Addr {
		x := v + off
		return netip.AddrFrom4([4]byte{byte(x >> 24), byte(x >> 16), byte(x >> 8), byte(x)})
	}
	return netip.PrefixFrom(at(0), 30), at(1), at(2)
}

// IPv6For returns the address for index inside a /64 (interface id 0x1000+index, so
// low addresses stay free for the host itself).
func IPv6For(prefix netip.Prefix, index int) (netip.Addr, error) {
	if !prefix.Addr().Is6() || prefix.Bits() > 112 {
		return netip.Addr{}, fmt.Errorf("netpol: IPv6 prefix %s must be IPv6 and at most /112", prefix)
	}
	a := prefix.Masked().Addr().As16()
	id := uint32(0x1000 + index)
	a[12] |= byte(id >> 24)
	a[13] |= byte(id >> 16)
	a[14] |= byte(id >> 8)
	a[15] |= byte(id)
	return netip.AddrFrom16(a), nil
}

// TAPName is the host interface of index. All sandbox interfaces share the "ship" prefix
// that the nftables rules match with "ship*".
func TAPName(index int) string { return fmt.Sprintf("ship%d", index) }

// MAC returns a stable locally administered unicast MAC for index.
func MAC(index int) string {
	return fmt.Sprintf("02:53:48:%02x:%02x:%02x", byte(index>>16), byte(index>>8), byte(index))
}

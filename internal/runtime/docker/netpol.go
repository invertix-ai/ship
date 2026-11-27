package docker

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Network policy (best effort). Rules live in an nftables table "inet ship" inside the
// sandbox's network namespace, loaded with `docker exec <ctr> nft -f -` (or a helper
// container sharing the netns when Config.NetHelperImage is set). Root inside the sandbox
// can delete the table, which is why Capabilities reports "best-effort".
//
// Only egress is filtered: traffic leaving through eth* (the docker network). Loopback and
// traffic to nested docker bridges stay open, replies to inbound connections are allowed.
// Domain entries are resolved on the host when the policy is applied; "*.example.com"
// resolves example.com. Inbound settings are not enforced by this driver.

const nftTable = "ship"

// Resolver looks up domain allow entries. Overridable in tests.
var lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, len(addrs))
	for i, a := range addrs {
		ips[i] = a.IP
	}
	return ips, nil
}

func (d *Driver) SetNetworkPolicy(ctx context.Context, sandboxID string, p api.NetworkPolicy) (string, error) {
	if err := checkID(sandboxID); err != nil {
		return "", err
	}
	switch p.Mode {
	case "", "open", "deny", "allow":
	default:
		return "", fmt.Errorf("docker driver: unknown network mode %q", p.Mode)
	}
	d.setDesiredPolicy(sandboxID, p)
	c, err := d.inspectContainer(ctx, sandboxID)
	if err != nil {
		return "", err
	}
	if !c.State.Running || c.State.Paused {
		return "pending", nil // applied on Unpause/Start/Restart
	}
	return d.applyPolicy(ctx, sandboxID, p)
}

func (d *Driver) setDesiredPolicy(id string, p api.NetworkPolicy) {
	d.mu.Lock()
	d.policies[id] = p
	d.pending[id] = true
	d.mu.Unlock()
}

// applyDesiredPolicy loads the stored policy after the netns was (re)created.
func (d *Driver) applyDesiredPolicy(ctx context.Context, id string) {
	d.mu.Lock()
	p, ok := d.policies[id]
	d.mu.Unlock()
	if !ok {
		return
	}
	if _, err := d.applyPolicy(ctx, id, p); err != nil {
		log.Printf("docker driver: network policy for %s: %v", id, err)
	}
}

// applyPendingPolicy loads a policy set while the machine was paused.
func (d *Driver) applyPendingPolicy(ctx context.Context, id string) {
	d.mu.Lock()
	pending := d.pending[id]
	d.mu.Unlock()
	if pending {
		d.applyDesiredPolicy(ctx, id)
	}
}

func (d *Driver) applyPolicy(ctx context.Context, id string, p api.NetworkPolicy) (string, error) {
	var script string
	status := "enforced"
	if p.Mode == "" || p.Mode == "open" {
		script = "add table inet " + nftTable + "\ndelete table inet " + nftTable + "\n"
		status = "none"
	} else {
		var allow []netip.Prefix
		if p.Mode == "allow" {
			allow = resolveAllow(ctx, p.Allow)
		}
		script = buildRuleset(p.Mode, allow)
	}
	if err := d.loadNft(ctx, id, script); err != nil {
		return "", fmt.Errorf("docker driver: apply network policy: %w", err)
	}
	d.mu.Lock()
	delete(d.pending, id)
	d.mu.Unlock()
	return status, nil
}

func (d *Driver) loadNft(ctx context.Context, id, script string) error {
	var args []string
	if d.cfg.NetHelperImage != "" {
		args = []string{"run", "--rm", "-i", "--pull", "never", "--net", "container:" + containerName(id),
			"--cap-add", "NET_ADMIN", "--entrypoint", "nft", d.cfg.NetHelperImage, "-f", "-"}
	} else {
		args = []string{"exec", "-i", containerName(id), "nft", "-f", "-"}
	}
	return mapErr(d.run.Run(ctx, IO{Stdin: strings.NewReader(script)}, args...))
}

// resolveAllow turns allow entries (CIDRs, IPs, domains) into prefixes. Unresolvable
// domains are skipped.
func resolveAllow(ctx context.Context, entries []string) []netip.Prefix {
	var out []netip.Prefix
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if pfx, err := netip.ParsePrefix(e); err == nil {
			out = append(out, pfx.Masked())
			continue
		}
		if a, err := netip.ParseAddr(e); err == nil {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		host := strings.TrimPrefix(e, "*.")
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, err := lookupIP(lctx, host)
		cancel()
		if err != nil {
			log.Printf("docker driver: network allow %q: %v", e, err)
			continue
		}
		for _, ip := range ips {
			if a, ok := netip.AddrFromSlice(ip); ok {
				a = a.Unmap()
				out = append(out, netip.PrefixFrom(a, a.BitLen()))
			}
		}
	}
	return out
}

// buildRuleset renders the nft script for mode deny or allow. The leading add+delete makes
// loading idempotent (replaces any previous table atomically within one transaction).
func buildRuleset(mode string, allow []netip.Prefix) string {
	var v4, v6 []string
	seen := map[netip.Prefix]bool{}
	for _, p := range allow {
		if seen[p] {
			continue
		}
		seen[p] = true
		if p.Addr().Is4() {
			v4 = append(v4, p.String())
		} else {
			v6 = append(v6, p.String())
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "add table inet %s\ndelete table inet %s\ntable inet %s {\n", nftTable, nftTable, nftTable)
	writeSet := func(name, typ string, elems []string) {
		fmt.Fprintf(&b, "\tset %s {\n\t\ttype %s\n\t\tflags interval\n", name, typ)
		if len(elems) > 0 {
			fmt.Fprintf(&b, "\t\telements = { %s }\n", strings.Join(elems, ", "))
		}
		b.WriteString("\t}\n")
	}
	writeSet("allow4", "ipv4_addr", v4)
	writeSet("allow6", "ipv6_addr", v6)
	for _, chain := range []string{"output", "forward"} {
		fmt.Fprintf(&b, "\tchain %s {\n\t\ttype filter hook %s priority 0; policy accept;\n", chain, chain)
		// Everything not leaving through the docker network (lo, nested bridges) is open.
		b.WriteString("\t\toifname != \"eth*\" accept\n")
		b.WriteString("\t\tct state established,related accept\n")
		b.WriteString("\t\ticmpv6 type { nd-neighbor-solicit, nd-neighbor-advert, nd-router-solicit } accept\n")
		if mode == "allow" {
			b.WriteString("\t\tmeta l4proto { tcp, udp } th dport 53 accept\n")
			b.WriteString("\t\tip daddr @allow4 accept\n")
			b.WriteString("\t\tip6 daddr @allow6 accept\n")
		}
		b.WriteString("\t\tdrop\n\t}\n")
	}
	b.WriteString("}\n")
	return b.String()
}

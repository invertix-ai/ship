package core

import (
	"context"
	"net"
	"strings"

	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

func validateNetwork(r *api.NetworkPolicyRequest) error {
	switch r.Mode {
	case "", "open", "deny", "allow", "environment":
	default:
		return BadRequest("network mode must be open, deny, allow or environment")
	}
	switch r.Inbound {
	case "", "open", "ship-only":
	default:
		return BadRequest("inbound must be open or ship-only")
	}
	for _, a := range r.Allow {
		if !validAllowEntry(a) {
			return BadRequest("invalid allow entry %q (domain, *.domain, IP or CIDR)", a)
		}
	}
	for _, a := range append(append([]string{}, r.InboundAllow...), r.InboundAllowAdd...) {
		if _, _, err := net.ParseCIDR(a); err != nil && net.ParseIP(a) == nil {
			return BadRequest("invalid inbound allow entry %q (IP or CIDR)", a)
		}
	}
	return nil
}

func validAllowEntry(a string) bool {
	if a == "" || len(a) > 253 {
		return false
	}
	if net.ParseIP(a) != nil {
		return true
	}
	if _, _, err := net.ParseCIDR(a); err == nil {
		return true
	}
	d := strings.TrimPrefix(a, "*.")
	if !strings.Contains(d, ".") {
		return false
	}
	for _, l := range strings.Split(d, ".") {
		if l == "" || len(l) > 63 {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// effectiveNetwork merges the sandbox request over the environment policy.
func (c *Core) effectiveNetwork(sb *store.Sandbox, env *store.Environment) api.NetworkPolicy {
	p := api.NetworkPolicy{Mode: "open", Allow: []string{}, Inbound: "open", InboundAllow: []string{}, Source: "default", Status: sb.Network.Status}
	if p.Status == "" {
		p.Status = "pending"
	}
	apply := func(r *api.NetworkPolicyRequest) {
		if r.Mode != "" && r.Mode != "environment" {
			p.Mode = r.Mode
		}
		if r.Allow != nil {
			p.Allow = append([]string{}, r.Allow...)
		}
		if r.Inbound != "" {
			p.Inbound = r.Inbound
		}
		if r.InboundAllow != nil {
			p.InboundAllow = append([]string{}, r.InboundAllow...)
		}
		for _, a := range r.InboundAllowAdd {
			if !contains(p.InboundAllow, a) {
				p.InboundAllow = append(p.InboundAllow, a)
			}
		}
	}
	if env != nil && env.Network != nil {
		apply(env.Network)
		p.Source = "environment"
	}
	if sb.NetworkRequest != nil && sb.NetworkRequest.Mode != "environment" {
		apply(sb.NetworkRequest)
		p.Source = "sandbox"
	}
	c.clampEgress(&p, c.orgPlan(sb.OrgID).Egress)
	now := c.now()
	p.UpdatedAt = &now
	return p
}

// NetworkInfo returns the policy of a sandbox and whether p may change it.
func (c *Core) NetworkInfo(ctx context.Context, p *Principal, ref string) (*api.NetworkResponse, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxRead)
	if err != nil {
		return nil, err
	}
	out := &api.NetworkResponse{Envelope: api.Envelope{OK: true, Type: "network.info"}, Network: sb.Network}
	out.Access.CanChange = p.Can(ActNetworkWrite) && p.BoundSandbox() == ""
	out.Access.Managed = sb.Network.Source == "environment"
	return out, nil
}

// SetNetwork changes the sandbox policy and applies it on the host.
func (c *Core) SetNetwork(ctx context.Context, p *Principal, ref string, req api.NetworkPolicyRequest) (*api.NetworkResponse, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActNetworkWrite)
	if err != nil {
		return nil, err
	}
	if p.BoundSandbox() != "" {
		return nil, Forbidden("sandbox_bound", "a sandbox cannot change its own network policy")
	}
	if err := validateNetwork(&req); err != nil {
		return nil, err
	}
	if org, err := c.st.GetOrg(ctx, sb.OrgID); err == nil {
		if err := c.checkEgress(org, &req); err != nil {
			return nil, err
		}
	}
	var env *store.Environment
	if sb.EnvironmentID != nil {
		env, _ = c.st.GetEnvironment(ctx, *sb.EnvironmentID)
	}
	sb, err = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		if req.Mode == "environment" {
			cur.NetworkRequest = nil
		} else {
			merged := req
			if cur.NetworkRequest != nil {
				prev := *cur.NetworkRequest
				if merged.Mode == "" {
					merged.Mode = prev.Mode
				}
				if merged.Allow == nil {
					merged.Allow = prev.Allow
				}
				if merged.Inbound == "" {
					merged.Inbound = prev.Inbound
				}
				if merged.InboundAllow == nil {
					merged.InboundAllow = prev.InboundAllow
				}
			}
			if len(merged.InboundAllowAdd) > 0 {
				merged.InboundAllow = append(append([]string{}, merged.InboundAllow...), merged.InboundAllowAdd...)
				merged.InboundAllowAdd = nil
			}
			cur.NetworkRequest = &merged
		}
		cur.Network = c.effectiveNetwork(cur, env)
		if cur.State.Live() {
			cur.Network.Status = "pending"
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if sb.State.Live() {
		if d, err := c.driverFor(sb); err == nil {
			st, err := d.SetNetworkPolicy(ctx, sb.ID, sb.Network)
			switch {
			case err == nil:
			case err == runtime.ErrUnsupported:
				st = "none"
			default:
				return nil, upstreamError(502, "network_apply_failed", "applying the network policy failed", err)
			}
			sb, _ = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
				cur.Network.Status = st
				return nil
			})
		}
	}
	out := &api.NetworkResponse{Envelope: api.Envelope{OK: true, Type: "network.updated"}, Network: sb.Network}
	out.Access.CanChange = true
	out.Access.Managed = sb.Network.Source == "environment"
	return out, nil
}

// InboundAllowed checks a client address against the sandbox inbound allow list (edge).
func InboundAllowed(p api.NetworkPolicy, remote string) bool {
	if len(p.InboundAllow) == 0 {
		return true
	}
	ip := net.ParseIP(remote)
	if ip == nil {
		return false
	}
	for _, a := range p.InboundAllow {
		if _, n, err := net.ParseCIDR(a); err == nil && n.Contains(ip) {
			return true
		}
		if x := net.ParseIP(a); x != nil && x.Equal(ip) {
			return true
		}
	}
	return false
}

package core

import (
	"context"
	"net"
	"net/url"
	"strings"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

// Restricted egress (config.Egress): sandboxes of orgs on a restricted plan only reach an
// allow list. Requests that ask for more are refused with a clear error; effectiveNetwork
// also clamps whatever reaches it (for example an environment created before the org moved
// to a restricted plan), so the host never applies an open policy for such a sandbox.

func (c *Core) orgPlan(orgID string) config.Plan {
	if org, err := c.st.GetOrg(context.Background(), orgID); err == nil {
		return c.plan(org)
	}
	return c.cfg.Plans[c.cfg.Defaults.Plan]
}

// checkEgress refuses network requests a restricted plan does not allow.
func (c *Core) checkEgress(org *store.Org, r *api.NetworkPolicyRequest) error {
	if r == nil || org == nil {
		return nil
	}
	eg := c.plan(org).Egress
	if !eg.Restricted() {
		return nil
	}
	if r.Mode == "open" {
		return Forbidden("plan_egress_restricted", "the %s plan does not allow open outbound network; use mode allow with domains, or ask an admin for another plan", org.Plan)
	}
	extra := 0
	for _, a := range r.Allow {
		if net.ParseIP(a) != nil || strings.Contains(a, "/") {
			return Forbidden("plan_egress_restricted", "the %s plan allows domains only, not IP addresses or ranges (%q)", org.Plan, a)
		}
		if !contains(eg.Allow, a) {
			extra++
		}
	}
	if extra > max(eg.MaxUserDomains, 0) {
		return Forbidden("plan_egress_restricted", "the %s plan allows at most %d extra domains", org.Plan, max(eg.MaxUserDomains, 0))
	}
	return nil
}

// clampEgress turns p into the allow list of a restricted plan (deny stays deny).
func (c *Core) clampEgress(p *api.NetworkPolicy, eg config.Egress) {
	if !eg.Restricted() {
		return
	}
	user := p.Allow
	if p.Mode == "open" {
		user = nil
	}
	if p.Mode != "deny" {
		p.Mode = "allow"
	}
	allow := append([]string{}, eg.Allow...)
	allow = append(allow, c.shipHosts()...)
	extra := 0
	for _, a := range user {
		if net.ParseIP(a) != nil || strings.Contains(a, "/") || contains(allow, a) {
			continue
		}
		if extra >= max(eg.MaxUserDomains, 0) {
			break
		}
		allow = append(allow, a)
		extra++
	}
	p.Allow = allow
	if p.Source == "default" {
		p.Source = "plan"
	}
}

// shipHosts are the hosts sandboxes must reach to talk to Ship itself (SHIP_API_URL, the
// AI proxy, public port URLs).
func (c *Core) shipHosts() []string {
	var out []string
	add := func(h string) {
		if h != "" && !contains(out, h) {
			out = append(out, h)
		}
	}
	for _, raw := range []string{c.cfg.PublicURL, c.cfg.SandboxAPIURL} {
		if u, err := url.Parse(raw); err == nil {
			add(u.Hostname())
		}
	}
	if h := c.cfg.HostDomain; h != "" {
		if host, _, err := net.SplitHostPort(h); err == nil {
			h = host
		}
		if net.ParseIP(h) == nil && strings.Contains(h, ".") {
			add("*." + h)
		}
	}
	return out
}

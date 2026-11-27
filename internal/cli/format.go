package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return human(time.Since(t)) + " ago"
}

func until(t *time.Time) string {
	if t == nil {
		return "never"
	}
	d := time.Until(*t)
	if d <= 0 {
		return "now"
	}
	return "in " + human(d)
}

func human(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func money(d float64) string { return fmt.Sprintf("$%.4f", d) }

func bytesHuman(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func yesno(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// parseTTL reads seconds ("3600") or a duration ("90m", "2h", "7d").
func parseTTL(s string) (int, error) {
	s = strings.TrimSpace(s)
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err == nil {
			return int(n * 86400), nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, usagef("bad duration %q: use seconds or 30m, 2h, 7d", s)
	}
	return int(d.Seconds()), nil
}

// parseKV reads KEY=VALUE pairs.
func parseKV(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	m := map[string]string{}
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" {
			// KEY alone takes the local value, like docker -e KEY.
			if val, found := os.LookupEnv(p); found && !strings.Contains(p, "=") {
				m[p] = val
				continue
			}
			return nil, usagef("bad %q: want KEY=VALUE", p)
		}
		m[k] = v
	}
	return m, nil
}

// parseTime reads ISO 8601 / RFC 3339, a date, or Unix seconds.
func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(n, 0), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, usagef("bad time %q: use 2026-09-01, an RFC 3339 time or Unix seconds", s)
}

// netFlags are the network policy flags shared by new, fork, network set and env set.
type netFlags struct {
	mode         string
	allow        []string
	inbound      string
	allowFrom    []string
	addAllowFrom []string
}

func (n *netFlags) empty() bool {
	return n.mode == "" && len(n.allow) == 0 && n.inbound == "" && len(n.allowFrom) == 0 && len(n.addAllowFrom) == 0
}

// request turns the flags into a policy request. "me" in --allow-from becomes the caller's IP.
func (n *netFlags) request(ctx context.Context, c *client.Client) (*api.NetworkPolicyRequest, error) {
	if n.empty() {
		return nil, nil
	}
	r := &api.NetworkPolicyRequest{Mode: n.mode, Allow: n.allow, Inbound: n.inbound}
	if len(n.allow) > 0 {
		switch r.Mode {
		case "":
			r.Mode = "allow"
		case "allow":
		default:
			return nil, usagef("--allow needs --network allow (got %q)", r.Mode)
		}
	}
	switch r.Mode {
	case "", "open", "deny", "allow", "environment":
	default:
		return nil, usagef("--network must be open, deny, allow or environment")
	}
	resolve := func(list []string) ([]string, error) {
		out := make([]string, 0, len(list))
		for _, v := range list {
			if v == "me" {
				addr, err := c.CallerAddress(ctx)
				if err != nil {
					return nil, err
				}
				if addr.Address == nil {
					return nil, fmt.Errorf("the server does not know your address; pass an IP or CIDR")
				}
				v = *addr.Address
			}
			out = append(out, v)
		}
		return out, nil
	}
	var err error
	if len(n.allowFrom) > 0 {
		if r.Inbound == "open" {
			return nil, usagef("--allow-from cannot be used with --inbound open")
		}
		r.Inbound = "ship-only"
		if r.InboundAllow, err = resolve(n.allowFrom); err != nil {
			return nil, err
		}
	}
	if len(n.addAllowFrom) > 0 {
		if r.InboundAllowAdd, err = resolve(n.addAllowFrom); err != nil {
			return nil, err
		}
	}
	if r.Inbound != "" && r.Inbound != "open" && r.Inbound != "ship-only" {
		return nil, usagef("--inbound must be open or ship-only")
	}
	return r, nil
}

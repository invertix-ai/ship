package core

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func (c *Core) openUsage(ctx context.Context, sb *store.Sandbox) {
	err := c.st.OpenUsage(ctx, store.UsageInterval{SandboxID: sb.ID, OrgID: sb.OrgID, Type: sb.Type,
		Price: c.cfg.Sizes[sb.Type].PricePerHour, Start: c.now()})
	if err != nil {
		c.log.Warn("open usage interval", "sandbox", sb.ID, "err", err)
	}
}

type usageSum struct {
	seconds int64
	dollars float64
	per     map[string]*api.SandboxUsageResponse
}

// usage meters per second within [since, until).
func (c *Core) usage(ctx context.Context, orgID, sandboxID string, since, until time.Time) (usageSum, error) {
	ivs, err := c.st.Usage(ctx, orgID, sandboxID, since, until)
	out := usageSum{per: map[string]*api.SandboxUsageResponse{}}
	if err != nil {
		return out, err
	}
	now := c.now()
	for _, iv := range ivs {
		start, end := iv.Start, now
		if iv.End != nil {
			end = *iv.End
		}
		if start.Before(since) {
			start = since
		}
		if end.After(until) {
			end = until
		}
		secs := int64(end.Sub(start) / time.Second)
		if secs <= 0 {
			continue
		}
		dollars := float64(secs) * iv.Price / 3600
		out.seconds += secs
		out.dollars += dollars
		r := out.per[iv.SandboxID]
		if r == nil {
			r = &api.SandboxUsageResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.usage"}, SandboxID: iv.SandboxID,
				SandboxType: iv.Type, BillingMultiplier: c.multiplier(iv.Type), Since: since, Until: until}
			out.per[iv.SandboxID] = r
		}
		r.Seconds += secs
		r.Dollars += dollars
		if iv.End == nil {
			r.Running = true
		}
	}
	return out, nil
}

func (c *Core) sandboxCost(ctx context.Context, sb *store.Sandbox) api.Cost {
	u, _ := c.usage(ctx, "", sb.ID, sb.CreatedAt, c.now().Add(time.Second))
	return api.Cost{Since: sb.CreatedAt, Seconds: u.seconds, Dollars: roundTo(u.dollars, 6)}
}

func roundTo(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}

// SandboxUsage: GET /sandboxes/{id}/usage.
func (c *Core) SandboxUsage(ctx context.Context, p *Principal, ref string, since, until time.Time) (*api.SandboxUsageResponse, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxRead)
	if err != nil {
		return nil, err
	}
	if since.IsZero() {
		since = sb.CreatedAt
	}
	if until.IsZero() {
		until = c.now()
	}
	u, err := c.usage(ctx, "", sb.ID, since, until)
	if err != nil {
		return nil, err
	}
	out := &api.SandboxUsageResponse{Envelope: api.Envelope{OK: true, Type: "sandbox.usage"}, SandboxID: sb.ID, SandboxType: sb.Type,
		BillingMultiplier: c.multiplier(sb.Type), Since: since, Until: until}
	if r := u.per[sb.ID]; r != nil {
		out.Seconds, out.Dollars, out.Running = r.Seconds, roundTo(r.Dollars, 6), r.Running
	}
	return out, nil
}

// AccountUsage: GET /usage.
func (c *Core) AccountUsage(ctx context.Context, p *Principal, since, until time.Time) (*api.UsageResponse, error) {
	if err := p.Require(ActAccountRead); err != nil {
		if err2 := p.Require(ActSandboxRead); err2 != nil {
			return nil, err
		}
	}
	now := c.now()
	if until.IsZero() {
		until = now
	}
	if since.IsZero() {
		since = now.AddDate(0, 0, -now.Day()+1).Truncate(24 * time.Hour)
	}
	u, err := c.usage(ctx, p.OrgID(), "", since, until)
	if err != nil {
		return nil, err
	}
	out := &api.UsageResponse{Envelope: api.Envelope{OK: true, Type: "usage.info"}, Since: since, Until: until,
		Seconds: u.seconds, Dollars: roundTo(u.dollars, 6), Sandboxes: []api.SandboxUsageResponse{}}
	for _, r := range u.per {
		r.Dollars = roundTo(r.Dollars, 6)
		out.Sandboxes = append(out.Sandboxes, *r)
	}
	sort.Slice(out.Sandboxes, func(i, j int) bool { return out.Sandboxes[i].Dollars > out.Sandboxes[j].Dollars })
	return out, nil
}

// DeletedCost sums the cost of deleted sandboxes since t (list endpoint extra).
func (c *Core) DeletedCost(ctx context.Context, p *Principal, since time.Time) *api.Cost {
	u, err := c.usage(ctx, p.OrgID(), "", since, c.now())
	if err != nil {
		return nil
	}
	cost := &api.Cost{Since: since}
	for id, r := range u.per {
		if sb, err := c.st.GetSandbox(ctx, id); err == nil && sb.Deleted {
			cost.Seconds += r.Seconds
			cost.Dollars += r.Dollars
		}
	}
	cost.Dollars = roundTo(cost.Dollars, 6)
	return cost
}

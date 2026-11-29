package core

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

func (c *Core) plan(org *store.Org) config.Plan {
	if p, ok := c.cfg.Plans[org.Plan]; ok {
		return p
	}
	return c.cfg.Plans[c.cfg.Defaults.Plan]
}

var windows = []struct {
	name string
	d    time.Duration
}{{"minute", time.Minute}, {"hour", time.Hour}, {"day", 24 * time.Hour}}

func windowLimit(p config.Plan, name string) int {
	switch name {
	case "minute":
		return p.StartsPerMinute
	case "hour":
		return p.StartsPerHour
	}
	return p.StartsPerDay
}

// checkStart enforces concurrency and rolling start windows for n new starts.
func (c *Core) checkStart(ctx context.Context, org *store.Org, n int) error {
	if org.Suspended {
		return Forbidden("account_suspended", "this account is suspended (%s); contact %s", org.SuspendedReason, c.cfg.Legal.AbuseEmail)
	}
	pl := c.plan(org)
	if pl.Concurrency > 0 {
		active, err := c.st.CountActive(ctx, org.ID)
		if err != nil {
			return err
		}
		if active+n > pl.Concurrency {
			e := RateLimited("limit_reached", 30, "concurrency limit reached: %d of %d sandboxes running; stop one first", active, pl.Concurrency)
			e.Details = map[string]any{"limit": "concurrency", "max": pl.Concurrency, "active": active}
			return e
		}
	}
	now := c.now()
	times, err := c.st.StartTimes(ctx, org.ID, now.Add(-24*time.Hour))
	if err != nil {
		return err
	}
	for _, w := range windows {
		lim := windowLimit(pl, w.name)
		if lim <= 0 {
			continue
		}
		var in []time.Time
		for _, t := range times {
			if t.After(now.Add(-w.d)) {
				in = append(in, t)
			}
		}
		if len(in)+n > lim {
			// Retry when enough of the oldest starts leave the window.
			idx := len(in) + n - lim - 1
			if idx >= len(in) {
				idx = len(in) - 1
			}
			retry := 1
			if idx >= 0 {
				retry = int(math.Ceil(in[idx].Add(w.d).Sub(now).Seconds()))
			}
			if retry < 1 {
				retry = 1
			}
			e := RateLimited("rate_limited", retry, "start limit reached: %d starts per %s", lim, w.name)
			e.Details = map[string]any{"limit": "starts_per_" + w.name, "max": lim}
			return e
		}
	}
	return nil
}

// Limits: GET /limits.
func (c *Core) Limits(ctx context.Context, p *Principal) (*api.LimitsResponse, error) {
	pl := c.plan(p.Org)
	active, _ := c.st.CountActive(ctx, p.OrgID())
	now := c.now()
	times, _ := c.st.StartTimes(ctx, p.OrgID(), now.Add(-24*time.Hour))
	out := &api.LimitsResponse{Envelope: api.Envelope{OK: true, Type: "limits.info"}, Plan: p.Org.Plan, CanStart: true,
		ActiveSandboxes: active, MaxActiveSandboxes: pl.Concurrency, Starts: map[string]api.WindowLimit{},
		IncludedSeconds: pl.IncludedSeconds}
	for _, w := range windows {
		n := 0
		for _, t := range times {
			if t.After(now.Add(-w.d)) {
				n++
			}
		}
		lim := windowLimit(pl, w.name)
		rem := lim - n
		if lim <= 0 {
			rem = -1
		} else if rem < 0 {
			rem = 0
		}
		out.Starts[w.name] = api.WindowLimit{Limit: lim, Used: n, Remaining: rem}
	}
	if err := c.checkStart(ctx, p.Org, 1); err != nil {
		out.CanStart = false
		if e := AsError(err); e != nil {
			msg := e.Message
			out.StartBlockedReason = &msg
		}
	}
	saved, _ := c.st.ListSaved(ctx, p.OrgID())
	out.SavedSnapshots = api.WindowLimit{Limit: pl.SavedSnapshots, Used: len(saved), Remaining: max(pl.SavedSnapshots-len(saved), 0)}
	first := now.AddDate(0, 0, -now.Day()+1).Truncate(24 * time.Hour)
	u, _ := c.usage(ctx, p.OrgID(), "", first, now)
	out.UsedSeconds = u.seconds
	out.PricePerMonth = pl.PricePerMonth
	out.OverageDollars = overage(u.dollars, pl.IncludedSeconds, c.cfg.Sizes[c.cfg.Defaults.Type].PricePerHour)
	vcpu, mem := c.sched.TotalFree(ctx)
	capa := &api.Capacity{Nodes: len(c.sched.Nodes()), FreeVCPU: vcpu, FreeMemoryGB: mem / 1024, FreeByType: map[string]int{}}
	for _, name := range c.cfg.SizeNames() {
		sz := c.cfg.Sizes[name]
		free := 0
		if sz.MemoryGB > 0 {
			free = (mem / 1024) / sz.MemoryGB
		}
		capa.FreeByType[name] = free
		out.MachineTypes = append(out.MachineTypes, api.MachineType{Type: name, VCPU: sz.VCPU, MemoryGB: sz.MemoryGB, DiskGB: sz.DiskGB,
			PricePerHour: sz.PricePerHour, Available: c.sched.HasCapacity(ctx, c.size(name), "")})
	}
	out.Capacity = capa
	return out, nil
}

// overage is the part of a month's usage (in dollars) past the included allowance, which
// is counted in seconds of the default type (price base per hour).
func overage(dollars float64, includedSeconds int64, base float64) float64 {
	return roundTo(max(dollars-float64(includedSeconds)*base/3600, 0), 6)
}

// ---------- API rate limiting (requests per key) ----------

type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	m      map[string]*bucket
}

type bucket struct {
	start time.Time
	n     int
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{limit: limit, window: window, m: map[string]*bucket{}}
}

// RateState is reported in RateLimit-* headers.
type RateState struct {
	Limit, Remaining int
	Reset            time.Duration
	Allowed          bool
}

// Allow counts one request for key in a fixed window.
func (r *rateLimiter) Allow(key string, now time.Time) RateState {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.m[key]
	if !ok || now.Sub(b.start) >= r.window {
		b = &bucket{start: now}
		r.m[key] = b
		if len(r.m) > 10000 {
			for k, v := range r.m {
				if now.Sub(v.start) >= r.window {
					delete(r.m, k)
				}
			}
		}
	}
	b.n++
	st := RateState{Limit: r.limit, Remaining: r.limit - b.n, Reset: b.start.Add(r.window).Sub(now), Allowed: b.n <= r.limit}
	if st.Remaining < 0 {
		st.Remaining = 0
	}
	return st
}

// RateLimit counts a request of a caller (key id, user id or client address).
func (c *Core) RateLimit(key string) RateState { return c.limiter.Allow(key, c.now()) }

// SetRequestLimit changes the per-minute request limit (tests, config).
func (c *Core) SetRequestLimit(n int) { c.limiter.limit = n }

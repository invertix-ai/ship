package core

import (
	"context"
	"sync"
	"time"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/store"
)

// cpuGuardInterval is how often the CPU guard samples host CPU time.
const cpuGuardInterval = time.Minute

type cpuSample struct {
	at  time.Time
	cpu time.Duration
}

// cpuTracker keeps, per sandbox, the samples inside the guard window plus the newest one
// at or before its start (the base of the average).
type cpuTracker struct {
	mu sync.Mutex
	s  map[string][]cpuSample
}

func (t *cpuTracker) add(id string, at time.Time, cpu, window time.Duration) (base cpuSample) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.s == nil {
		t.s = map[string][]cpuSample{}
	}
	s := t.s[id]
	if n := len(s); n > 0 && cpu < s[n-1].cpu {
		s = nil // the machine restarted: the counter started over
	}
	s = append(s, cpuSample{at, cpu})
	cut := at.Add(-window)
	for len(s) > 1 && !s[1].at.After(cut) {
		s = s[1:]
	}
	t.s[id] = s
	return s[0]
}

func (t *cpuTracker) forget(id string) {
	t.mu.Lock()
	delete(t.s, id)
	t.mu.Unlock()
}

func (t *cpuTracker) keepOnly(live map[string]bool) {
	t.mu.Lock()
	for id := range t.s {
		if !live[id] {
			delete(t.s, id)
		}
	}
	t.mu.Unlock()
}

// cpuGuard stops sandboxes of plans with a CPU guard whose average CPU use over the window
// is at or above the threshold (sustained full load is what crypto mining looks like).
func (c *Core) cpuGuard(ctx context.Context) {
	sbs, err := c.st.AllSandboxes(ctx)
	if err != nil {
		return
	}
	plans := map[string]config.Plan{}
	live := map[string]bool{}
	for i := range sbs {
		sb := &sbs[i]
		if !sb.State.Live() {
			continue
		}
		live[sb.ID] = true
		pl, ok := plans[sb.OrgID]
		if !ok {
			pl = c.orgPlan(sb.OrgID)
			plans[sb.OrgID] = pl
		}
		g := pl.CPUGuard
		if !g.Enabled() {
			continue
		}
		vcpu := c.size(sb.Type).VCPU
		if vcpu <= 0 {
			continue
		}
		d, err := c.driverFor(sb)
		if err != nil {
			continue
		}
		cs, ok := d.(runtime.CPUSampler)
		if !ok {
			continue
		}
		cpu, err := cs.CPUTime(ctx, sb.ID)
		if err != nil {
			continue
		}
		now := c.now()
		base := c.cpu.add(sb.ID, now, cpu, g.Window)
		span := now.Sub(base.at)
		if span < g.Window {
			continue // not enough history yet
		}
		avg := float64(cpu-base.cpu) / float64(span) / float64(vcpu)
		if avg >= g.Threshold {
			c.cpuGuardStop(ctx, sb, avg, g)
		}
	}
	c.cpu.keepOnly(live)
}

func (c *Core) cpuGuardStop(ctx context.Context, sb *store.Sandbox, avg float64, g config.CPUGuard) {
	c.cpu.forget(sb.ID)
	c.log.Warn("cpu guard: stopping sandbox", "sandbox", sb.ID, "org", sb.OrgID, "avgCPU", avg, "window", g.Window, "threshold", g.Threshold)
	c.lifecycle(ctx, sb, "sandbox.cpu_guard", map[string]any{
		"action": "stopped", "avgCpu": avg, "threshold": g.Threshold, "windowSeconds": int(g.Window.Seconds()),
		"message": "stopped: all vCPUs stayed busy for the whole window, which the plan does not allow (docs/abuse.md)",
	})
	if _, _, err := c.stop(ctx, sb.ID, false, "cpu_guard"); err != nil {
		c.log.Warn("cpu guard stop", "sandbox", sb.ID, "err", err)
	}
}

// RunCPUGuard runs one CPU guard pass now (tests, admin tools).
func (c *Core) RunCPUGuard(ctx context.Context) { c.cpuGuard(ctx) }

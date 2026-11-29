package core

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

// reconcile runs auto-stop deadlines and releases warm machines past keep-warm.
func (c *Core) reconcile(ctx context.Context) {
	sbs, err := c.st.AllSandboxes(ctx)
	if err != nil {
		return
	}
	now := c.now()
	for i := range sbs {
		sb := &sbs[i]
		if sb.State == api.StateReady || sb.State == api.StateIdle {
			if sb.ArchiveAfter != nil && now.After(*sb.ArchiveAfter) {
				c.log.Info("auto-stopping sandbox", "sandbox", sb.ID, "deadline", sb.ArchiveAfter)
				if _, _, err := c.stop(ctx, sb.ID, false, "ttl"); err != nil {
					c.log.Warn("auto-stop", "sandbox", sb.ID, "err", err)
				}
			}
		}
		if sb.State == api.StateArchived && sb.WarmUntil != nil && now.After(*sb.WarmUntil) {
			id := sb.ID
			c.bg(func(bctx context.Context) { c.releaseWarm(bctx, id) })
		}
	}
	c.stopSuspended(ctx, sbs)
	_ = c.st.PruneStarts(ctx, now.Add(-25*time.Hour))
	_ = c.st.IdemPrune(ctx, now.Add(-24*time.Hour))
	_ = c.st.DeleteExpiredAgentAuth(ctx, now.Add(-time.Hour))
}

func (c *Core) releaseWarm(ctx context.Context, id string) {
	unlock := c.ops.Lock(id)
	defer unlock()
	sb, err := c.st.GetSandbox(ctx, id)
	if err != nil || sb.State != api.StateArchived || sb.WarmUntil == nil {
		return
	}
	if d, err := c.driverFor(sb); err == nil {
		if err := d.Destroy(ctx, id); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			c.log.Warn("release warm machine", "sandbox", id, "err", err)
			return
		}
	}
	_, _ = c.mutate(ctx, id, func(cur *store.Sandbox) error {
		cur.WarmUntil = nil
		return nil
	})
}

// healthCheck probes live sandboxes: 3 failed probes -> degraded; machine gone -> error.
func (c *Core) healthCheck(ctx context.Context) {
	sbs, err := c.st.AllSandboxes(ctx)
	if err != nil {
		return
	}
	for i := range sbs {
		sb := sbs[i]
		if !sb.State.Live() {
			continue
		}
		c.bg(func(bctx context.Context) { c.probe(bctx, &sb) })
	}
}

func (c *Core) probe(ctx context.Context, sb *store.Sandbox) {
	d, err := c.driverFor(sb)
	if err != nil {
		return
	}
	if m, err := d.Inspect(ctx, sb.ID); errors.Is(err, runtime.ErrNotFound) || (err == nil && m.State == "stopped") {
		msg := "the machine stopped unexpectedly"
		upd, uerr := c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
			if !cur.State.Live() {
				return errSkip
			}
			cur.State, cur.Error = api.StateError, &msg
			return nil
		})
		if uerr == nil {
			_ = c.st.CloseUsage(ctx, sb.ID, c.now())
			c.lifecycle(ctx, upd, "sandbox.error", map[string]any{"error": msg, "phase": "health"})
		}
		return
	}
	cl, err := c.rawClient(sb)
	if err != nil {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, herr := cl.Health(pctx)
	cancel()
	c.mu.Lock()
	if herr != nil {
		c.health[sb.ID]++
	} else {
		delete(c.health, sb.ID)
	}
	fails := c.health[sb.ID]
	c.mu.Unlock()
	switch {
	case herr != nil && fails >= 3 && sb.Health != "degraded":
		reason := "guest agent not responding: " + herr.Error()
		upd, err := c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
			now := c.now()
			cur.Health, cur.HealthReason, cur.DegradedAt = "degraded", &reason, &now
			return nil
		})
		if err == nil {
			c.lifecycle(ctx, upd, "sandbox.degraded", map[string]any{"reason": reason})
		}
	case herr == nil && sb.Health == "degraded":
		upd, err := c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
			cur.Health, cur.HealthReason, cur.DegradedAt = "ok", nil, nil
			return nil
		})
		if err == nil {
			c.lifecycle(ctx, upd, "sandbox.recovered", map[string]any{"reason": "health"})
		}
	}
}

// periodicSnapshots snapshots live sandboxes when the driver can do it cheaply.
func (c *Core) periodicSnapshots(ctx context.Context) {
	sbs, err := c.st.AllSandboxes(ctx)
	if err != nil {
		return
	}
	orgs := map[string]*store.Org{}
	for i := range sbs {
		sb := sbs[i]
		if !sb.State.Live() || !sb.Snapshots {
			continue
		}
		o, ok := orgs[sb.OrgID]
		if !ok {
			o, _ = c.st.GetOrg(ctx, sb.OrgID)
			orgs[sb.OrgID] = o
		}
		if o == nil || o.SnapshotsOff || o.ZDR {
			continue
		}
		d, err := c.driverFor(&sb)
		if err != nil || !d.Capabilities().PeriodicSnapshots {
			continue
		}
		c.bg(func(bctx context.Context) {
			unlock := c.ops.Lock(sb.ID)
			defer unlock()
			cur, err := c.st.GetSandbox(bctx, sb.ID)
			if err != nil || !cur.State.Live() {
				return
			}
			ref, err := d.Snapshot(bctx, sb.ID, "auto")
			if err != nil {
				c.log.Warn("periodic snapshot", "sandbox", sb.ID, "err", err)
				return
			}
			_, _ = c.recordSnapshot(bctx, cur, ref)
			c.pruneAutoSnapshots(bctx, cur, d)
		})
	}
}

// MaxAutoSnapshots is how many automatic snapshots are kept per sandbox (besides retention).
var MaxAutoSnapshots = 60

func (c *Core) pruneAutoSnapshots(ctx context.Context, sb *store.Sandbox, d runtime.Driver) {
	snaps, err := c.st.ListSnapshots(ctx, sb.ID)
	if err != nil {
		return
	}
	cutoff := c.now().Add(-c.cfg.Defaults.Retention)
	autos := 0
	for _, sn := range snaps {
		if sn.Kind != "auto" || sn.Ref == sb.SourceSnapshot {
			continue
		}
		autos++
		if autos > MaxAutoSnapshots || sn.CreatedAt.Before(cutoff) {
			if err := d.DeleteSnapshot(ctx, sn.Ref); err != nil && !errors.Is(err, runtime.ErrNotFound) {
				continue
			}
			_ = c.st.DeleteSnapshot(ctx, sn.ID)
		}
	}
}

// retention deletes old snapshots and the disks of sandboxes stopped longer than retention.
func (c *Core) retention(ctx context.Context) {
	sbs, err := c.st.AllSandboxes(ctx)
	if err != nil {
		return
	}
	cutoff := c.now().Add(-c.cfg.Defaults.Retention)
	for i := range sbs {
		sb := &sbs[i]
		d, err := c.driverFor(sb)
		if err != nil {
			continue
		}
		c.pruneAutoSnapshots(ctx, sb, d)
		if sb.State == api.StateArchived && sb.DataExpiredAt == nil && sb.StoppedAt != nil && sb.StoppedAt.Before(cutoff) {
			unlock := c.ops.Lock(sb.ID)
			cur, err := c.st.GetSandbox(ctx, sb.ID)
			if err == nil && cur.State == api.StateArchived && cur.DataExpiredAt == nil {
				c.log.Info("retention: deleting disk of long-stopped sandbox", "sandbox", sb.ID, "stoppedAt", sb.StoppedAt)
				c.purgeData(ctx, cur, "retention")
			}
			unlock()
		}
	}
	_ = c.st.PruneDeliveries(ctx, c.now().Add(-7*24*time.Hour))
}

// processDeletions retries pending deletion operations.
func (c *Core) processDeletions(ctx context.Context) {
	dels, err := c.st.PendingDeletions(ctx)
	if err != nil {
		return
	}
	for i := range dels {
		d := dels[i]
		if d.Status == "processing" && c.now().Sub(d.RequestedAt) < time.Minute {
			continue // likely in flight
		}
		if d.AttemptCount > 0 && c.now().Sub(d.RequestedAt) < time.Duration(d.AttemptCount)*10*time.Second {
			continue
		}
		c.runDeletion(ctx, &d)
	}
}

// recoverAfterRestart resumes work interrupted by a shipd restart.
func (c *Core) recoverAfterRestart(ctx context.Context) {
	sbs, err := c.st.AllSandboxes(ctx)
	if err != nil {
		return
	}
	sort.Slice(sbs, func(i, j int) bool { return sbs[i].CreatedAt.Before(sbs[j].CreatedAt) })
	for i := range sbs {
		sb := &sbs[i]
		switch sb.State {
		case api.StateProvisioning, api.StateCloning, api.StateProvisioned:
			c.log.Info("restarting interrupted boot", "sandbox", sb.ID)
			c.startBoot(sb, bootRecover, runtime.Source{})
		case api.StateArchiving:
			op := sb.LastStop
			if op == nil {
				op = &api.Operation{ID: NewID("stop"), Status: "pending", RequestedAt: c.now()}
			}
			id := sb.ID
			c.bg(func(bctx context.Context) {
				unlock := c.ops.Lock(id)
				defer unlock()
				c.doStop(bctx, id, op, true, "restart")
			})
		}
	}
}

// RunReconcile, RunHealthCheck, RunSnapshots and RunRetention run one pass of a background
// loop immediately (tests, admin tools).
func (c *Core) RunReconcile(ctx context.Context)   { c.reconcile(ctx) }
func (c *Core) RunHealthCheck(ctx context.Context) { c.healthCheck(ctx) }
func (c *Core) RunSnapshots(ctx context.Context)   { c.periodicSnapshots(ctx) }
func (c *Core) RunRetention(ctx context.Context)   { c.retention(ctx) }

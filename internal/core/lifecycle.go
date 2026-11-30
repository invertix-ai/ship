package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/invertix-ai/ship/internal/agentclient"
	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

type bootMode int

const (
	bootFresh   bootMode = iota // new disk from an image or a snapshot
	bootResume                  // unpause a warm machine, or start from the latest snapshot
	bootRecover                 // restart the machine on its disk
)

func (m bootMode) String() string {
	return [...]string{"create", "resume", "recover"}[m]
}

// mutate applies fn to the latest record of a sandbox under its record lock and saves it.
func (c *Core) mutate(ctx context.Context, id string, fn func(sb *store.Sandbox) error) (*store.Sandbox, error) {
	unlock := c.locks.Lock(id)
	defer unlock()
	sb, err := c.st.GetSandbox(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := fn(sb); err != nil {
		return sb, err
	}
	return sb, c.st.UpdateSandbox(ctx, sb)
}

// ops serializes long lifecycle operations (boot, stop, fork snapshot, delete) per sandbox.
var errSkip = errors.New("skip")

func (c *Core) startBoot(sb *store.Sandbox, mode bootMode, src runtime.Source) {
	ch := make(chan struct{})
	c.mu.Lock()
	c.booting[sb.ID] = ch
	c.mu.Unlock()
	id := sb.ID
	c.bg(func(ctx context.Context) {
		defer func() {
			c.mu.Lock()
			delete(c.booting, id)
			c.mu.Unlock()
			close(ch)
		}()
		unlock := c.ops.Lock(id)
		defer unlock()
		if err := c.boot(ctx, id, mode, src); err != nil {
			c.failBoot(ctx, id, mode, err)
		}
	})
}

// waitBoot blocks until a boot in flight ends and returns the fresh record.
func (c *Core) waitBoot(ctx context.Context, id string) *store.Sandbox {
	c.mu.Lock()
	ch := c.booting[id]
	c.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
		}
	}
	sb, _ := c.st.GetSandbox(context.WithoutCancel(ctx), id)
	return sb
}

func (c *Core) failBoot(ctx context.Context, id string, mode bootMode, err error) {
	c.log.Error("sandbox boot failed", "sandbox", id, "mode", mode.String(), "err", err)
	msg := err.Error()
	if errors.Is(err, runtime.ErrNoCapacity) {
		msg = "no machine with free capacity"
	}
	sb, uerr := c.mutate(ctx, id, func(sb *store.Sandbox) error {
		if sb.Deleted {
			return errSkip
		}
		sb.State, sb.Error = api.StateError, &msg
		return nil
	})
	if uerr == nil {
		c.lifecycle(ctx, sb, "sandbox.error", map[string]any{"error": msg, "phase": mode.String()})
	}
}

func (c *Core) boot(ctx context.Context, id string, mode bootMode, src runtime.Source) error {
	sb, err := c.st.GetSandbox(ctx, id)
	if err != nil {
		return err
	}
	if sb.Deleted {
		return nil
	}
	sz := c.size(sb.Type)
	t0 := time.Now()
	node, err := c.sched.Place(ctx, id, sz, sb.Node)
	if errors.Is(err, runtime.ErrNoCapacity) && c.wakeFor(ctx, sb.Node) {
		node, err = c.sched.Place(ctx, id, sz, sb.Node)
	}
	if err != nil {
		return err
	}
	defer c.sched.Release(id)
	d := node.Driver()
	token := c.keys.OpenString(sb.AgentTokenSealed)
	spec := runtime.MachineSpec{SandboxID: id, Size: sz, Source: src, AgentToken: token, Hostname: hostname(sb),
		Network: sb.Network, Labels: map[string]string{"ship.sandbox": id, "ship.org": sb.OrgID}}

	var m *runtime.Machine
	resumedWarm := false
	switch mode {
	case bootResume:
		if sb.WarmUntil != nil {
			if cur, ierr := d.Inspect(ctx, id); ierr == nil && cur.State == "paused" && cur.Size.Name == sb.Type && c.now().Before(*sb.WarmUntil) {
				if err := d.Unpause(ctx, id); err == nil {
					m, resumedWarm = cur, true
					m.State = "running"
				}
			}
			if !resumedWarm {
				if err := d.Destroy(ctx, id); err != nil && !errors.Is(err, runtime.ErrNotFound) {
					c.log.Warn("destroy warm machine", "sandbox", id, "err", err)
				}
			}
		}
		if !resumedWarm {
			if sb.SourceSnapshot == "" {
				return fmt.Errorf("sandbox has no snapshot to resume from")
			}
			spec.Source = runtime.Source{Snapshot: sb.SourceSnapshot}
		}
	case bootRecover:
		if cur, ierr := d.Inspect(ctx, id); ierr == nil {
			if cur.State == "paused" {
				_ = d.Unpause(ctx, id)
			}
			if err := d.Restart(ctx, id); err != nil {
				return fmt.Errorf("restart: %w", err)
			}
			m, _ = d.Inspect(ctx, id)
			resumedWarm = m != nil
		} else {
			if sb.SourceSnapshot != "" {
				spec.Source = runtime.Source{Snapshot: sb.SourceSnapshot}
			} else {
				spec.Source = runtime.Source{Image: sb.Image}
			}
		}
	}
	if m == nil {
		if spec.Source.Image == "" && spec.Source.Snapshot == "" {
			spec.Source.Image = sb.Image
		}
		m, err = d.Start(ctx, spec)
		if err != nil {
			return fmt.Errorf("start machine: %w", err)
		}
	}
	tMachine := time.Since(t0)
	c.dropClient(id)
	sb, err = c.mutate(ctx, id, func(sb *store.Sandbox) error {
		sb.Node = node.Name()
		sb.Provider = d.Name()
		sb.IP, sb.IPv6, sb.SSHEndpoint = optStr(m.IPv4), optStr(m.IPv6), optStr(m.SSHEndpoint)
		now := c.now()
		sb.StartedAt = &now
		sb.WarmUntil = nil
		return nil
	})
	if err != nil {
		return err
	}
	if err := c.waitReadyAndConfigure(ctx, sb); err != nil {
		return err
	}
	tAgent := time.Since(t0)
	if st, err := d.SetNetworkPolicy(ctx, id, sb.Network); err == nil {
		sb.Network.Status = st
	} else if errors.Is(err, runtime.ErrUnsupported) {
		sb.Network.Status = "none"
	} else {
		c.log.Warn("apply network policy", "sandbox", id, "err", err)
		sb.Network.Status = "pending"
	}
	c.restoreRawPorts(ctx, sb)

	hydrate := !sb.Hydrated
	fromSnap := spec.Source.Snapshot != "" || resumedWarm
	sb, err = c.mutate(ctx, id, func(cur *store.Sandbox) error {
		if cur.Deleted {
			return errSkip
		}
		cur.State, cur.Error, cur.Health, cur.HealthReason, cur.DegradedAt = api.StateReady, nil, "ok", nil, nil
		cur.Network.Status = sb.Network.Status
		cur.HostedPorts = sb.HostedPorts
		cur.ArchiveAfter = nil
		c.bumpArchiveAfter(cur)
		if hydrate {
			now := c.now()
			cur.Hydrated, cur.HydratedAt = true, &now
		}
		return nil
	})
	if errors.Is(err, errSkip) {
		return nil
	}
	if err != nil {
		return err
	}
	c.openUsage(ctx, sb)
	c.log.Info("sandbox booted", "sandbox", id, "mode", mode.String(), "warm", m.Warm, "machine", tMachine.Round(time.Millisecond),
		"agent", tAgent.Round(time.Millisecond), "total", time.Since(t0).Round(time.Millisecond))
	c.mu.Lock()
	delete(c.health, id)
	c.mu.Unlock()
	data := map[string]any{"mode": mode.String(), "node": sb.Node, "memoryKept": (resumedWarm && mode == bootResume) || m.Live}
	if mode == bootResume {
		c.lifecycle(ctx, sb, "sandbox.resumed", data)
	}
	if mode == bootRecover {
		c.lifecycle(ctx, sb, "sandbox.recovered", data)
	}
	c.lifecycle(ctx, sb, "sandbox.ready", data)
	if hydrate && fromSnap {
		c.lifecycle(ctx, sb, "sandbox.hydrated", nil)
	}
	return nil
}

func hostname(sb *store.Sandbox) string {
	h := sb.Subdomain
	if len(h) > 63 {
		h = h[:63]
	}
	return h
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// waitReadyAndConfigure dials the agent, waits for /v1/health and pushes the config.
func (c *Core) waitReadyAndConfigure(ctx context.Context, sb *store.Sandbox) error {
	cl, err := c.rawClient(sb)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, c.cfg.Defaults.ReadyTimeout)
	defer cancel()
	if err := c.waitAgent(rctx, sb, cl); err != nil {
		return fmt.Errorf("guest agent did not become ready in %s: %w", c.cfg.Defaults.ReadyTimeout, err)
	}
	if cl, err = c.rawClient(sb); err != nil { // waitAgent may have restarted the machine
		return err
	}
	cfg, blocking, err := c.guestConfig(ctx, sb)
	if err != nil {
		return fmt.Errorf("build guest config: %w", err)
	}
	if _, err := cl.Configure(rctx, cfg); err != nil {
		return fmt.Errorf("configure guest: %w", err)
	}
	if !blocking {
		return nil
	}
	// Blocking setup: wait until the setup script finishes.
	for {
		h, err := cl.Health(rctx)
		if err == nil && h.Setup != nil {
			switch h.Setup.State {
			case "done":
				return nil
			case "failed":
				return fmt.Errorf("setup script failed: %s (log %s)", h.Setup.Error, h.Setup.LogPath)
			}
		}
		select {
		case <-rctx.Done():
			return fmt.Errorf("setup did not finish in time")
		case <-time.After(time.Second):
		}
	}
}

// ---------- stop ----------

// Stop starts the stop flow and returns the operation.
func (c *Core) Stop(ctx context.Context, p *Principal, ref string, force bool) (*store.Sandbox, *api.Operation, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxLifecycle)
	if err != nil {
		return nil, nil, err
	}
	if sb.State == api.StateProvisioning || sb.State == api.StateCloning || sb.State == api.StateProvisioned {
		sb = c.waitBoot(ctx, sb.ID)
	}
	return c.stop(ctx, sb.ID, force, "explicit")
}

func (c *Core) stop(ctx context.Context, id string, force bool, reason string) (*store.Sandbox, *api.Operation, error) {
	now := c.now()
	op := &api.Operation{ID: NewID("stop"), Status: "pending", RequestedAt: now, Forced: force}
	sb, err := c.mutate(ctx, id, func(sb *store.Sandbox) error {
		switch {
		case sb.State == api.StateArchived:
			if sb.LastStop != nil {
				op = sb.LastStop
			} else {
				op.Status, op.EndedAt = "completed", &now
			}
			return errSkip
		case sb.State == api.StateArchiving:
			if sb.LastStop != nil {
				op = sb.LastStop
			}
			return errSkip
		case sb.State.Live() || sb.State == api.StateError:
		default:
			return Conflict("sandbox_starting", "sandbox is %s", sb.State)
		}
		sb.State = api.StateArchiving
		sb.LastStop = op
		return nil
	})
	if errors.Is(err, errSkip) {
		return sb, op, nil
	}
	if err != nil {
		return nil, nil, err
	}
	bop := *op // the caller keeps op; doStop updates its own copy
	c.bg(func(bctx context.Context) {
		unlock := c.ops.Lock(id)
		defer unlock()
		c.doStop(bctx, id, &bop, force, reason)
	})
	return sb, op, nil
}

func (c *Core) doStop(ctx context.Context, id string, op *api.Operation, force bool, reason string) {
	sb, err := c.st.GetSandbox(ctx, id)
	if err != nil {
		return
	}
	at := c.now()
	op.LastAttemptAt = &at
	d, derr := c.driverFor(sb)
	org, _ := c.st.GetOrg(ctx, sb.OrgID)
	zdr := org != nil && org.ZDR
	var stopErr error
	if derr != nil {
		stopErr = derr
	} else {
		c.agents.SandboxStopped(ctx, id)
		if cl, err := c.rawClient(sb); err == nil {
			hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if !zdr {
				c.mirrorHistory(hctx, sb, cl)
			}
			if err := cl.Sync(hctx); err != nil && !force {
				c.log.Warn("guest sync before stop", "sandbox", id, "err", err)
			}
			cancel()
		}
		caps := d.Capabilities()
		paused := false
		if caps.MemoryKeep {
			if err := d.Pause(ctx, id); err == nil {
				paused = true
			} else if !errors.Is(err, runtime.ErrNotFound) {
				c.log.Warn("pause before stop snapshot", "sandbox", id, "err", err)
			}
		}
		if !zdr {
			ref, err := d.Snapshot(ctx, id, "stop")
			if err != nil {
				if !force {
					stopErr = fmt.Errorf("stop snapshot: %w", err)
				}
			} else if _, err := c.recordSnapshot(ctx, sb, ref); err != nil {
				c.log.Warn("record stop snapshot", "sandbox", id, "err", err)
			}
		}
		keepWarm := paused && stopErr == nil && !zdr && c.cfg.Defaults.KeepWarm > 0
		if !keepWarm || stopErr != nil {
			if err := d.Destroy(ctx, id); err != nil && !errors.Is(err, runtime.ErrNotFound) && stopErr == nil {
				stopErr = fmt.Errorf("destroy machine: %w", err)
			}
		}
		if keepWarm {
			t := c.now().Add(c.cfg.Defaults.KeepWarm)
			sb.WarmUntil = &t
		}
	}
	if stopErr != nil && !force {
		msg := stopErr.Error()
		op.Status, op.Error = "failing", &msg
		sb, _ = c.mutate(ctx, id, func(cur *store.Sandbox) error {
			cur.State, cur.Error, cur.LastStop = api.StateError, &msg, op
			return nil
		})
		c.lifecycle(ctx, sb, "sandbox.error", map[string]any{"error": msg, "phase": "stop"})
		return
	}
	end := c.now()
	op.Status, op.EndedAt = "completed", &end
	_ = c.st.CloseUsage(ctx, id, end)
	c.dropClient(id)
	c.rawPort.release(id)
	warm := sb.WarmUntil
	sb, err = c.mutate(ctx, id, func(cur *store.Sandbox) error {
		cur.State, cur.Error, cur.StoppedAt, cur.ArchiveAfter, cur.LastStop = api.StateArchived, nil, &end, nil, op
		cur.WarmUntil = warm
		cur.Health, cur.HealthReason, cur.DegradedAt = "ok", nil, nil
		cur.DesktopStarted = false
		return nil
	})
	if err != nil {
		return
	}
	if zdr {
		c.purgeData(ctx, sb, "zdr")
		sb, _ = c.st.GetSandbox(ctx, id)
	}
	c.lifecycle(ctx, sb, "sandbox.archived", map[string]any{"reason": reason, "forced": force, "memoryKept": warm != nil})
}

// mirrorHistory copies the guest command history into the store so command-history keeps
// working while the sandbox is stopped.
func (c *Core) mirrorHistory(ctx context.Context, sb *store.Sandbox, cl *agentclient.Client) {
	h, err := cl.History(ctx, agentclient.HistoryQuery{Limit: 500})
	if err != nil {
		return
	}
	for i := range h.Commands {
		rec := h.Commands[i]
		rec.SandboxID = sb.ID
		_ = c.st.PutCommand(ctx, &rec)
	}
}

// ---------- resume ----------

func (c *Core) Resume(ctx context.Context, p *Principal, ref string, req api.ResumeRequest, wait bool) (*store.Sandbox, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxLifecycle)
	if err != nil {
		return nil, err
	}
	if req.Type != "" {
		if _, ok := c.cfg.Sizes[req.Type]; !ok {
			return nil, BadRequest("unknown type %q", req.Type)
		}
	}
	if sb.State.Live() || sb.State == api.StateProvisioning {
		if req.Type != "" && req.Type != sb.Type {
			return nil, Conflict("sandbox_running_stop_first", "sandbox is running; stop it before resuming with another type")
		}
		if wait {
			sb = c.waitBoot(ctx, sb.ID)
		}
		return sb, nil
	}
	if sb.State == api.StateArchiving {
		deadline := time.Now().Add(2 * time.Minute)
		for sb.State == api.StateArchiving && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(300 * time.Millisecond):
			}
			sb, _ = c.st.GetSandbox(ctx, sb.ID)
		}
	}
	if sb.State == api.StateError {
		return nil, Conflict("sandbox_error", "sandbox is in error state; use POST /recover")
	}
	if sb.DataExpiredAt != nil {
		return nil, Conflict("data_expired", "the disk of this sandbox was deleted at %s", sb.DataExpiredAt.Format(time.RFC3339))
	}
	if sb.State != api.StateArchived {
		return nil, Conflict("invalid_state", "sandbox is %s", sb.State)
	}
	var env *store.Environment
	envChanged := false
	if req.Environment != "" || req.NoEnv {
		if env, err = c.resolveEnv(ctx, p, req.Environment, req.NoEnv); err != nil {
			return nil, err
		}
		envChanged = true
	}
	if err := c.checkStart(ctx, p.Org, 1); err != nil {
		return nil, err
	}
	typ := sb.Type
	if req.Type != "" {
		typ = req.Type
	}
	if req.FailFast && !c.sched.HasCapacity(ctx, c.size(typ), sb.Node) {
		return nil, NoCapacity("no machine with room for this sandbox is ready; retry later")
	}
	if err := ValidateEnv(req.Env); err != nil {
		return nil, err
	}
	sb, err = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		if cur.State != api.StateArchived {
			return Conflict("invalid_state", "sandbox is %s", cur.State)
		}
		cur.Type = typ
		cur.State, cur.Error = api.StateProvisioning, nil
		if req.NoAutoStop {
			cur.TTLSeconds = nil
		} else if req.TTLSeconds != nil {
			if *req.TTLSeconds < 60 {
				return BadRequest("ttlSeconds must be at least 60")
			}
			t := *req.TTLSeconds
			cur.TTLSeconds = &t
		}
		if envChanged {
			cur.NoEnv = req.NoEnv
			cur.EnvironmentID, cur.EnvironmentVersion = nil, 0
			if env != nil {
				eid := env.ID
				cur.EnvironmentID, cur.EnvironmentVersion = &eid, env.LatestVersionNumber
			}
			cur.ConfigGeneration++
			cur.Network = c.effectiveNetwork(cur, env)
		}
		if len(req.Env) > 0 {
			var e map[string]string
			_ = c.keys.OpenJSON(cur.EnvSealed, &e)
			if e == nil {
				e = map[string]string{}
			}
			for k, v := range req.Env {
				e[k] = v
			}
			s, err := c.keys.SealJSON(e)
			if err != nil {
				return err
			}
			cur.EnvSealed = s
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	_ = c.st.RecordStart(ctx, sb.OrgID, c.now())
	c.startBoot(sb, bootResume, runtime.Source{})
	if wait {
		sb = c.waitBoot(ctx, sb.ID)
	}
	return sb, nil
}

// ---------- fork ----------

func (c *Core) Fork(ctx context.Context, p *Principal, ref string, req api.ForkRequest, ttlNull, wait bool) ([]*store.Sandbox, error) {
	src, err := c.SandboxFor(ctx, p, ref, ActSandboxLifecycle)
	if err != nil {
		return nil, err
	}
	if err := p.Require(ActSandboxCreate); err != nil {
		return nil, err
	}
	if p.BoundSandbox() != "" {
		return nil, Forbidden("sandbox_bound", "a sandbox-bound key cannot fork")
	}
	if err := ValidateName("name", req.Name); err != nil {
		return nil, err
	}
	if err := ValidateLabels(req.Labels); err != nil {
		return nil, err
	}
	if err := ValidateEnv(req.Env); err != nil {
		return nil, err
	}
	count := req.Count
	if count <= 0 {
		count = 1
	}
	if count > 20 {
		return nil, BadRequest("count must be at most 20")
	}
	typ := req.Type
	if typ == "" {
		typ = src.Type
	}
	if _, ok := c.cfg.Sizes[typ]; !ok {
		return nil, BadRequest("unknown type %q", typ)
	}
	if src.DataExpiredAt != nil {
		return nil, Conflict("data_expired", "the disk of the source sandbox was deleted")
	}
	if err := c.checkStart(ctx, p.Org, count); err != nil {
		return nil, err
	}
	if req.FailFast && !c.sched.HasCapacity(ctx, c.size(typ), src.Node) {
		return nil, NoCapacity("no machine with room for a %s sandbox is ready; retry later", typ)
	}
	var live *runtime.LiveImage
	var liveDrv runtime.LiveForker
	if !req.Cold && typ == src.Type && src.State.Live() {
		live, liveDrv = c.captureLive(ctx, src)
	}
	var snap *store.Snapshot
	if live != nil {
		snap, err = c.recordSnapshot(ctx, src, live.Snapshot)
	} else {
		snap, err = c.forkSnapshot(ctx, src)
	}
	if err != nil {
		if live != nil {
			_ = liveDrv.ReleaseLive(context.WithoutCancel(ctx), *live)
		}
		return nil, err
	}
	var env *store.Environment
	if req.Environment != "" || req.NoEnv {
		if env, err = c.resolveEnv(ctx, p, req.Environment, req.NoEnv); err != nil {
			return nil, err
		}
	} else if src.EnvironmentID != nil {
		env, _ = c.st.GetEnvironment(ctx, *src.EnvironmentID)
	}
	var srcEnv map[string]string
	_ = c.keys.OpenJSON(src.EnvSealed, &srcEnv)
	for k, v := range req.Env {
		if srcEnv == nil {
			srcEnv = map[string]string{}
		}
		srcEnv[k] = v
	}
	var srcFiles []api.FileSpec
	_ = c.keys.OpenJSON(src.FilesSealed, &srcFiles)
	labels := req.Labels
	if labels == nil {
		labels = src.Labels
	}
	network := req.Network
	if network == nil {
		network = src.NetworkRequest
	}
	monitoring := req.Monitoring
	if monitoring == nil {
		m := src.Monitoring
		monitoring = &m
	}
	ttl := req.TTLSeconds
	if ttl == nil && !ttlNull && !req.NoAutoStop && src.TTLSeconds != nil {
		ttl = src.TTLSeconds
	}
	var out []*store.Sandbox
	srcID := src.ID
	for i := 0; i < count; i++ {
		name := req.Name
		if name == "" {
			name = src.Name + "-fork"
		}
		if count > 1 {
			name = fmt.Sprintf("%s-%d", name, i+1)
		}
		sb, err := c.newRecord(ctx, p, newRecordOpts{
			name: name, typ: typ, labels: labels, ttl: ttl, ttlNull: ttlNull || req.NoAutoStop || (src.TTLSeconds == nil && req.TTLSeconds == nil),
			env: env, noEnv: req.NoEnv, reqEnv: srcEnv, files: srcFiles, setup: src.SetupScript,
			monitoring: monitoring, network: network, image: src.Image, forkedFrom: &srcID,
			sourceSnapshot: snap.Ref, node: src.Node,
		})
		if err != nil {
			return nil, err
		}
		sb.ConfigGeneration = src.ConfigGeneration
		sb.SSHKeys = append([]string(nil), src.SSHKeys...)
		sb.Visibility = src.Visibility
		if err := c.st.CreateSandbox(ctx, sb); err != nil {
			return nil, err
		}
		_ = c.st.RecordStart(ctx, p.OrgID(), c.now())
		out = append(out, sb)
		bs := runtime.Source{Snapshot: snap.Ref}
		if live != nil {
			bs.Live = live.ID
		}
		c.startBoot(sb, bootFresh, bs)
	}
	ids := make([]string, len(out))
	for i, sb := range out {
		ids[i] = sb.ID
	}
	if live != nil {
		img := *live
		c.bg(func(bctx context.Context) {
			for _, id := range ids {
				c.waitBoot(bctx, id)
			}
			if err := liveDrv.ReleaseLive(bctx, img); err != nil {
				c.log.Warn("release live capture", "image", img.ID, "err", err)
			}
		})
	}
	_, _ = c.Emit(ctx, src.ID, api.Event{Type: "sandbox.forked", Data: map[string]any{"forks": ids, "snapshotId": snap.ID, "live": live != nil}})
	if wait {
		for i, sb := range out {
			out[i] = c.waitBoot(ctx, sb.ID)
		}
	}
	return out, nil
}

// captureLive captures memory and disk of a running source for a live fork. It returns
// nil when the runtime cannot (the caller then forks from a disk snapshot).
func (c *Core) captureLive(ctx context.Context, src *store.Sandbox) (*runtime.LiveImage, runtime.LiveForker) {
	unlock := c.ops.Lock(src.ID)
	defer unlock()
	d, err := c.driverFor(src)
	if err != nil {
		return nil, nil
	}
	lf, ok := d.(runtime.LiveForker)
	if !ok {
		return nil, nil
	}
	img, err := lf.CaptureLive(ctx, src.ID)
	if err != nil {
		c.log.Warn("live fork capture failed; forking from disk", "sandbox", src.ID, "err", err)
		return nil, nil
	}
	return &img, lf
}

// forkSnapshot returns the snapshot a fork starts from: a fresh one when the source is
// live, otherwise the latest.
func (c *Core) forkSnapshot(ctx context.Context, src *store.Sandbox) (*store.Snapshot, error) {
	if src.State.Live() {
		unlock := c.ops.Lock(src.ID)
		defer unlock()
		d, err := c.driverFor(src)
		if err != nil {
			return nil, err
		}
		if cl, err := c.rawClient(src); err == nil {
			sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_ = cl.Sync(sctx)
			cancel()
		}
		ref, err := d.Snapshot(ctx, src.ID, "auto")
		if err != nil {
			return nil, fmt.Errorf("snapshot source: %w", err)
		}
		return c.recordSnapshot(ctx, src, ref)
	}
	snaps, err := c.st.ListSnapshots(ctx, src.ID)
	if err != nil {
		return nil, err
	}
	if len(snaps) == 0 {
		return nil, Conflict("no_snapshot", "sandbox %s has no snapshot to fork from", src.ID)
	}
	return &snaps[0], nil
}

// ---------- recover ----------

func (c *Core) Recover(ctx context.Context, p *Principal, ref string, wait bool) (*store.Sandbox, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxLifecycle)
	if err != nil {
		return nil, err
	}
	if sb.State == api.StateArchived || sb.State == api.StateArchiving {
		return nil, Conflict("machine_not_running", "sandbox is stopped; use resume")
	}
	if sb.State == api.StateProvisioning {
		return sb, nil
	}
	if sb.DataExpiredAt != nil {
		return nil, Conflict("data_expired", "the disk of this sandbox was deleted")
	}
	sb, err = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		cur.State, cur.Error = api.StateProvisioning, nil
		return nil
	})
	if err != nil {
		return nil, err
	}
	_ = c.st.CloseUsage(ctx, sb.ID, c.now())
	c.startBoot(sb, bootRecover, runtime.Source{})
	if wait {
		sb = c.waitBoot(ctx, sb.ID)
	}
	return sb, nil
}

// ---------- delete ----------

// Delete queues the deletion of a sandbox and its disk and snapshots.
func (c *Core) Delete(ctx context.Context, p *Principal, ref string) (*store.Deletion, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxDelete)
	if err != nil {
		return nil, err
	}
	if p.BoundSandbox() != "" {
		return nil, Forbidden("sandbox_bound", "a sandbox-bound key cannot delete its sandbox")
	}
	return c.queueDeletion(ctx, sb, "explicit")
}

func (c *Core) queueDeletion(ctx context.Context, sb *store.Sandbox, reason string) (*store.Deletion, error) {
	if d, err := c.st.DeletionForTarget(ctx, sb.ID); err == nil && d.Kind == "sandbox" && d.Status != "completed" {
		return d, nil
	}
	del := &store.Deletion{OrgID: sb.OrgID, DeletionOperation: api.DeletionOperation{
		ID: NewID("del"), Kind: "sandbox", TargetID: sb.ID, Reason: reason, Status: "pending", Stage: "removing", RequestedAt: c.now()}}
	if err := c.st.PutDeletion(ctx, del); err != nil {
		return nil, err
	}
	now := c.now()
	if _, err := c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		cur.Deleted, cur.DeletedAt = true, &now
		return nil
	}); err != nil {
		return nil, err
	}
	c.bg(func(bctx context.Context) { c.runDeletion(bctx, del) })
	return del, nil
}

// runDeletion performs one deletion attempt.
func (c *Core) runDeletion(ctx context.Context, del *store.Deletion) {
	unlock := c.ops.Lock(del.TargetID)
	defer unlock()
	cur, err := c.st.GetDeletion(ctx, del.ID)
	if err != nil || cur.Status == "completed" {
		return
	}
	del = cur
	del.Status = "processing"
	del.AttemptCount++
	_ = c.st.PutDeletion(ctx, del)
	var derr error
	switch del.Kind {
	case "sandbox":
		derr = c.deleteSandboxData(ctx, del.TargetID)
	case "snapshot":
		derr = c.deleteSnapshotData(ctx, del.TargetID)
	}
	if derr != nil {
		del.Status, del.Stage, del.Error = "pending", "retrying", derr.Error()
		c.log.Warn("deletion attempt failed", "op", del.ID, "target", del.TargetID, "err", derr)
	} else {
		now := c.now()
		del.Status, del.Stage, del.CompletedAt, del.Error = "completed", "completed", &now, ""
	}
	_ = c.st.PutDeletion(ctx, del)
}

func (c *Core) deleteSandboxData(ctx context.Context, id string) error {
	sb, err := c.st.GetSandbox(ctx, id)
	if err != nil {
		return nil
	}
	c.waitBoot(ctx, id)
	c.agents.SandboxStopped(ctx, id)
	_ = c.st.CloseUsage(ctx, id, c.now())
	c.dropClient(id)
	c.rawPort.release(id)
	c.wakeNode(ctx, sb.Node)
	if d, err := c.driverFor(sb); err == nil {
		if err := d.Destroy(ctx, id); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			return fmt.Errorf("destroy: %w", err)
		}
		if err := d.DeleteDisk(ctx, id); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			return fmt.Errorf("delete disk: %w", err)
		}
	}
	_ = c.st.DeleteSandboxSnapshots(ctx, id)
	if sb.BoundKeyID != "" {
		if k, err := c.st.GetAPIKey(ctx, sb.BoundKeyID); err == nil {
			now := c.now()
			k.Revoked, k.RevokedAt = true, &now
			_ = c.st.PutAPIKey(ctx, k)
		}
	}
	_, err = c.mutate(ctx, id, func(cur *store.Sandbox) error {
		now := c.now()
		cur.State, cur.Deleted, cur.SourceSnapshot, cur.WarmUntil = api.StateArchived, true, "", nil
		if cur.DataExpiredAt == nil {
			cur.DataExpiredAt = &now
		}
		// Free the subdomain for reuse.
		cur.Subdomain = "deleted-" + cur.ID
		return nil
	})
	return err
}

// purgeData removes the disk and snapshots but keeps the record (ZDR, retention).
func (c *Core) purgeData(ctx context.Context, sb *store.Sandbox, reason string) {
	c.wakeNode(ctx, sb.Node)
	if d, err := c.driverFor(sb); err == nil {
		_ = d.Destroy(ctx, sb.ID)
		if err := d.DeleteDisk(ctx, sb.ID); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			c.log.Warn("purge disk", "sandbox", sb.ID, "reason", reason, "err", err)
			return
		}
	}
	_ = c.st.DeleteSandboxSnapshots(ctx, sb.ID)
	if reason == "zdr" {
		_ = c.st.DeleteCommands(ctx, sb.ID)
	}
	now := c.now()
	_, _ = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		cur.DataExpiredAt, cur.SourceSnapshot, cur.WarmUntil = &now, "", nil
		return nil
	})
	del := &store.Deletion{OrgID: sb.OrgID, DeletionOperation: api.DeletionOperation{ID: NewID("del"), Kind: "sandbox",
		TargetID: sb.ID, Reason: reason, Status: "completed", Stage: "completed", AttemptCount: 1, RequestedAt: now, CompletedAt: &now}}
	_ = c.st.PutDeletion(ctx, del)
}

// GetDeletion returns a deletion operation of p's org.
func (c *Core) GetDeletion(ctx context.Context, p *Principal, id string) (*store.Deletion, error) {
	d, err := c.st.GetDeletion(ctx, id)
	if err != nil || d.OrgID != p.OrgID() {
		return nil, NotFound("deletion operation")
	}
	return d, nil
}

// PendingDeletions lists deletion operations of p's org that have not completed.
func (c *Core) PendingDeletions(ctx context.Context, p *Principal) ([]api.DeletionOperation, error) {
	dels, err := c.st.PendingDeletions(ctx)
	if err != nil {
		return nil, err
	}
	out := []api.DeletionOperation{}
	for _, d := range dels {
		if d.OrgID == p.OrgID() {
			out = append(out, d.DeletionOperation)
		}
	}
	return out, nil
}

// TokenRejectRestart is how long the guest agent may reject the agent token before the
// machine is restarted once. A guest that missed its per-boot config (token) on one boot
// usually picks it up on the next; the driver keeps the token across Restart.
var TokenRejectRestart = 45 * time.Second

// waitAgent polls /v1/health until the agent answers.
func (c *Core) waitAgent(ctx context.Context, sb *store.Sandbox, cl *agentclient.Client) error {
	var rejectedSince time.Time
	restarted := false
	var last error
	for {
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := cl.Health(hctx)
		cancel()
		if err == nil {
			return nil
		}
		last = err
		var ae *agentclient.Error
		if errors.As(err, &ae) && ae.Status == 401 {
			if rejectedSince.IsZero() {
				rejectedSince = time.Now()
			}
			if !restarted && time.Since(rejectedSince) > TokenRejectRestart {
				c.log.Warn("guest agent rejects the agent token; restarting the machine once", "sandbox", sb.ID)
				if d, derr := c.driverFor(sb); derr == nil {
					if rerr := d.Restart(ctx, sb.ID); rerr != nil {
						c.log.Warn("restart after token rejection", "sandbox", sb.ID, "err", rerr)
					}
				}
				c.dropClient(sb.ID)
				if ncl, cerr := c.rawClient(sb); cerr == nil {
					cl = ncl
				}
				restarted = true
				rejectedSince = time.Time{}
			}
		} else {
			rejectedSince = time.Time{}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), last)
		case <-time.After(300 * time.Millisecond):
		}
	}
}

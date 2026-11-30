package core

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Power turns the machine behind a node on and off (an EC2 instance, a shell command).
// PowerOn returns once the machine is starting; the node is ready when its shipd answers.
type Power interface {
	PowerOn(ctx context.Context) error
	PowerOff(ctx context.Context) error
}

// OnDemandNode is a node whose host is powered on when a sandbox needs it and powered off
// after IdleAfter without machines. While off it counts as asleep: the scheduler skips it,
// and a boot that finds no room elsewhere (or whose disk lives on it) wakes it and waits.
type OnDemandNode struct {
	Node
	Power        Power
	IdleAfter    time.Duration // default 15m
	StartTimeout time.Duration // default 5m: power on until shipd answers

	mu       sync.Mutex
	off      bool          // we powered it off (or are about to): never place on it
	waking   chan struct{} // closed when the wake in flight ends
	wakeErr  error
	lastBusy time.Time
}

func (n *OnDemandNode) idleAfter() time.Duration {
	if n.IdleAfter > 0 {
		return n.IdleAfter
	}
	return 15 * time.Minute
}

func (n *OnDemandNode) startTimeout() time.Duration {
	if n.StartTimeout > 0 {
		return n.StartTimeout
	}
	return 5 * time.Minute
}

// isOff reports whether the node was powered off by the idle loop and not woken since.
func (n *OnDemandNode) isOff() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.off
}

// up asks the node's shipd directly (not a cached heartbeat) whether it answers.
func (n *OnDemandNode) up(ctx context.Context) bool {
	if p, ok := n.Driver().(interface{ Ping(context.Context) error }); ok {
		return p.Ping(ctx) == nil
	}
	_, err := n.Driver().Capacity(ctx)
	return err == nil
}

// Wake powers the node on and waits until its shipd answers. Concurrent callers share one
// wake. It is a no-op for a node that already answers (unless the idle loop turned it off).
func (n *OnDemandNode) Wake(ctx context.Context) error {
	n.mu.Lock()
	if ch := n.waking; ch != nil {
		n.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
		n.mu.Lock()
		err := n.wakeErr
		n.mu.Unlock()
		return err
	}
	ch := make(chan struct{})
	n.waking = ch
	wasOff := n.off
	n.mu.Unlock()

	err := n.wake(ctx, wasOff)

	n.mu.Lock()
	n.waking, n.wakeErr = nil, err
	if err == nil {
		n.off, n.lastBusy = false, time.Now()
	}
	n.mu.Unlock()
	close(ch)
	return err
}

func (n *OnDemandNode) wake(ctx context.Context, wasOff bool) error {
	if !wasOff && n.up(ctx) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, n.startTimeout())
	defer cancel()
	if err := n.Power.PowerOn(ctx); err != nil {
		return fmt.Errorf("power on node %s: %w", n.Name(), err)
	}
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		if n.up(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("node %s did not answer within %s of power on", n.Name(), n.startTimeout())
		case <-t.C:
		}
	}
}

// onDemandNodes lists the nodes that can be woken.
func (c *Core) onDemandNodes() []*OnDemandNode {
	var out []*OnDemandNode
	for _, n := range c.sched.Nodes() {
		if od, ok := n.(*OnDemandNode); ok {
			out = append(out, od)
		}
	}
	return out
}

// wakeFor wakes a sleeping on-demand node for a boot that found no room: the node named
// prefer (where the disk lives), or else the first one that is asleep. It reports whether a
// node was woken, so the caller places again.
func (c *Core) wakeFor(ctx context.Context, prefer string) bool {
	for _, n := range c.onDemandNodes() {
		if prefer != "" && n.Name() != prefer {
			continue
		}
		if !n.isOff() {
			if _, err := n.Driver().Capacity(ctx); err == nil {
				continue // awake and full: waking it again does not help
			}
		}
		c.log.Info("waking node", "node", n.Name())
		t0 := time.Now()
		if err := n.Wake(ctx); err != nil {
			c.log.Error("wake node", "node", n.Name(), "err", err)
			continue
		}
		c.log.Info("node awake", "node", n.Name(), "took", time.Since(t0).Round(time.Second))
		return true
	}
	return false
}

// wakeNode makes sure the node holding a sandbox's data answers before work that needs it
// (deleting a disk or a snapshot). Plain nodes are left alone.
func (c *Core) wakeNode(ctx context.Context, name string) {
	for _, n := range c.onDemandNodes() {
		if n.Name() == name {
			if err := n.Wake(ctx); err != nil {
				c.log.Warn("wake node", "node", name, "err", err)
			}
			return
		}
	}
}

// powerIdle powers off on-demand nodes that had no machines and no boots in flight for
// their IdleAfter. Warm (paused) machines count as machines, so they keep a node on.
func (c *Core) powerIdle(ctx context.Context) {
	now := time.Now()
	for _, n := range c.onDemandNodes() {
		if !c.sched.retireIfIdle(ctx, n, now) {
			continue
		}
		c.log.Info("powering off idle node", "node", n.Name(), "idleFor", n.idleAfter())
		if err := n.Power.PowerOff(ctx); err != nil {
			c.log.Error("power off node", "node", n.Name(), "err", err)
			n.mu.Lock()
			n.off, n.lastBusy = false, now // try again after another idle period
			n.mu.Unlock()
		}
	}
}

// retireIfIdle marks n off when it has been idle long enough. It runs under the scheduler
// lock, so no boot is placed on the node between the check and the mark.
func (s *Scheduler) retireIfIdle(ctx context.Context, n *OnDemandNode, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.off || n.waking != nil {
		return false
	}
	if n.lastBusy.IsZero() {
		n.lastBusy = now // grace period after the control plane starts
		return false
	}
	c, err := n.Driver().Capacity(ctx)
	if err != nil {
		return false // down or unreachable: nothing to power off safely
	}
	if c.Machines > 0 || s.reservedOn(n.Name()) > 0 {
		n.lastBusy = now
		return false
	}
	if now.Sub(n.lastBusy) < n.idleAfter() {
		return false
	}
	n.off = true
	return true
}

// RunPowerIdle runs one pass of the idle power-off loop (tests, admin tools).
func (c *Core) RunPowerIdle(ctx context.Context) { c.powerIdle(ctx) }

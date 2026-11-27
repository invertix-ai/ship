package core

import (
	"context"
	"sync"

	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// bus fans out new events to followers (GET /events?follow=1).
type bus struct {
	mu   sync.Mutex
	subs map[string]map[chan api.Event]struct{}
}

func newBus() *bus { return &bus{subs: map[string]map[chan api.Event]struct{}{}} }

func (b *bus) subscribe(sandboxID string) (chan api.Event, func()) {
	ch := make(chan api.Event, 256)
	b.mu.Lock()
	if b.subs[sandboxID] == nil {
		b.subs[sandboxID] = map[chan api.Event]struct{}{}
	}
	b.subs[sandboxID][ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs[sandboxID], ch)
		if len(b.subs[sandboxID]) == 0 {
			delete(b.subs, sandboxID)
		}
		b.mu.Unlock()
	}
}

func (b *bus) publish(sandboxID string, ev api.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[sandboxID] {
		select {
		case ch <- ev:
		default: // slow follower: it re-reads from the store using seq
		}
	}
}

// Emit appends an event to a sandbox's log and notifies followers and listeners.
func (c *Core) Emit(ctx context.Context, sandboxID string, ev api.Event) (api.Event, error) {
	if ev.Data == nil {
		ev.Data = map[string]any{}
	}
	if err := c.st.AppendEvent(ctx, sandboxID, &ev); err != nil {
		return ev, err
	}
	c.bus.publish(sandboxID, ev)
	if len(c.listeners) > 0 {
		orgID := ""
		if sb, err := c.st.GetSandbox(ctx, sandboxID); err == nil {
			orgID = sb.OrgID
		}
		for _, l := range c.listeners {
			l(orgID, sandboxID, ev)
		}
	}
	return ev, nil
}

// lifecycle emits a lifecycle event and delivers the matching webhook.
func (c *Core) lifecycle(ctx context.Context, sb *store.Sandbox, typ string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	if _, err := c.Emit(ctx, sb.ID, api.Event{Type: typ, Data: data}); err != nil {
		c.log.Warn("emit event", "sandbox", sb.ID, "type", typ, "err", err)
	}
	switch typ {
	case "sandbox.ready", "sandbox.error", "sandbox.archived", "sandbox.hydrated", "sandbox.degraded", "sandbox.recovered":
		c.notify.Notify(ctx, sb.OrgID, typ, c.view(ctx, nil, sb), data)
	}
}

// Events lists events of a sandbox.
func (c *Core) Events(ctx context.Context, f store.EventFilter) ([]api.Event, bool, error) {
	evs, more, err := c.st.ListEvents(ctx, f)
	if evs == nil {
		evs = []api.Event{}
	}
	return evs, more, err
}

// Follow subscribes to new events of a sandbox. Call cancel when done.
func (c *Core) Follow(sandboxID string) (<-chan api.Event, func()) {
	return c.bus.subscribe(sandboxID)
}

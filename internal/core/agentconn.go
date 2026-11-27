package core

import (
	"context"
	"net"
	"time"

	"github.com/VishiATChoudhary/ship/internal/agentclient"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

type agentConn struct {
	client *agentclient.Client
	node   string
	token  string
}

// rawClient returns a client for the agent of a sandbox, without checking state.
func (c *Core) rawClient(sb *store.Sandbox) (*agentclient.Client, error) {
	token := c.keys.OpenString(sb.AgentTokenSealed)
	c.mu.Lock()
	defer c.mu.Unlock()
	if ac, ok := c.clients[sb.ID]; ok && ac.node == sb.Node && ac.token == token {
		return ac.client, nil
	}
	n, err := c.sched.Node(sb.Node)
	if err != nil {
		return nil, err
	}
	d, id := n.Driver(), sb.ID
	cl := agentclient.New(func(ctx context.Context) (net.Conn, error) { return d.DialAgent(ctx, id) }, token)
	if old, ok := c.clients[sb.ID]; ok {
		old.client.Close()
	}
	c.clients[sb.ID] = &agentConn{client: cl, node: sb.Node, token: token}
	return cl, nil
}

func (c *Core) dropClient(id string) {
	c.mu.Lock()
	if ac, ok := c.clients[id]; ok {
		ac.client.Close()
		delete(c.clients, id)
	}
	c.mu.Unlock()
}

// StartWait is how long a request for a starting sandbox waits before 409 sandbox_starting.
var StartWait = 60 * time.Second

// AgentClient returns a client for a live sandbox. While the sandbox is starting it waits up
// to StartWait; a stopped sandbox is 409 machine_not_running.
func (c *Core) AgentClient(ctx context.Context, sandboxID string) (*agentclient.Client, error) {
	sb, err := c.waitLive(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	return c.rawClient(sb)
}

// waitLive returns the sandbox once it is live.
func (c *Core) waitLive(ctx context.Context, sandboxID string) (*store.Sandbox, error) {
	deadline := time.Now().Add(StartWait)
	for {
		sb, err := c.st.GetSandbox(ctx, sandboxID)
		if err != nil {
			return nil, NotFound("sandbox")
		}
		switch {
		case sb.Deleted:
			return nil, NotFound("sandbox")
		case sb.State.Live():
			return sb, nil
		case sb.State == api.StateArchived || sb.State == api.StateArchiving:
			return nil, Conflict("machine_not_running", "sandbox %s is stopped; resume it first", sb.ID)
		case sb.State == api.StateError:
			msg := "unknown error"
			if sb.Error != nil {
				msg = *sb.Error
			}
			return nil, Conflict("sandbox_error", "sandbox %s is in error state: %s (POST /recover)", sb.ID, msg)
		}
		// provisioning / cloning / provisioned: wait for the boot to finish.
		if time.Now().After(deadline) {
			return nil, Conflict("sandbox_starting", "sandbox %s is still starting; retry shortly", sb.ID)
		}
		c.mu.Lock()
		ch := c.booting[sb.ID]
		c.mu.Unlock()
		wait := time.Until(deadline)
		if wait > time.Second {
			wait = time.Second
		}
		if ch != nil {
			select {
			case <-ch:
			case <-time.After(wait):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
}

// driverFor returns the driver of the node holding a sandbox.
func (c *Core) driverFor(sb *store.Sandbox) (runtime.Driver, error) {
	n, err := c.sched.Node(sb.Node)
	if err != nil {
		return nil, err
	}
	return n.Driver(), nil
}

// ForwardConn opens a raw TCP stream to host:port inside a live sandbox.
func (c *Core) ForwardConn(ctx context.Context, sandboxID string, port int) (net.Conn, error) {
	cl, err := c.AgentClient(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	return cl.Forward(ctx, "", port)
}

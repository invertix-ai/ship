// Package core holds the business logic of shipd: accounts, keys, orgs, sandboxes and their
// lifecycle, snapshots, environments, network policy, limits and usage. HTTP lives in
// internal/server; machines live behind runtime.Driver (one per Node).
package core

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/store"
)

type Options struct {
	Config      *config.Config
	Store       *store.Store
	Keyring     *Keyring
	Nodes       []Node
	Agents      AgentService      // nil = NoAgents
	Credentials CredentialService // nil = NoCredentials
	Notifier    Notifier          // nil = none
	Logger      *slog.Logger
	Version     string
	// Now overrides the clock (tests).
	Now func() time.Time
}

type Core struct {
	cfg     *config.Config
	st      *store.Store
	keys    *Keyring
	sched   *Scheduler
	agents  AgentService
	creds   CredentialService
	notify  Notifier
	log     *slog.Logger
	version string
	now     func() time.Time

	bus       *bus
	locks     keyedMutex // record read-modify-write
	ops       keyedMutex // long lifecycle operations
	listeners []EventListener

	mu      sync.Mutex
	booting map[string]chan struct{} // closed when a boot finishes
	clients map[string]*agentConn
	health  map[string]int // consecutive failed health checks
	cpu     cpuTracker     // CPU guard samples
	rawPort *rawPorts
	limiter *rateLimiter

	wg     sync.WaitGroup
	stopCh chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
}

func New(o Options) (*Core, error) {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Agents == nil {
		o.Agents = NoAgents{}
	}
	if o.Credentials == nil {
		o.Credentials = NoCredentials{}
	}
	if o.Notifier == nil {
		o.Notifier = noNotifier{}
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Core{
		cfg: o.Config, st: o.Store, keys: o.Keyring, sched: NewScheduler(o.Nodes),
		agents: o.Agents, creds: o.Credentials, notify: o.Notifier, log: o.Logger,
		version: o.Version, now: o.Now, bus: newBus(),
		booting: map[string]chan struct{}{}, clients: map[string]*agentConn{}, health: map[string]int{},
		limiter: newRateLimiter(600, time.Minute),
		stopCh:  make(chan struct{}), ctx: ctx, cancel: cancel,
	}
	c.sched.SetPlacement(o.Config.Placement)
	lo, hi, _ := o.Config.RawPorts()
	c.rawPort = newRawPorts(c, lo, hi)
	return c, nil
}

// SetAgents and SetCredentials wire services built after Core (they need AgentHost).
func (c *Core) SetAgents(a AgentService)            { c.agents = a }
func (c *Core) SetCredentials(cs CredentialService) { c.creds = cs }
func (c *Core) SetNotifier(n Notifier)              { c.notify = n }
func (c *Core) AddEventListener(l EventListener)    { c.listeners = append(c.listeners, l) }

func (c *Core) Config() *config.Config         { return c.cfg }
func (c *Core) Store() *store.Store            { return c.st }
func (c *Core) Keyring() *Keyring              { return c.keys }
func (c *Core) Scheduler() *Scheduler          { return c.sched }
func (c *Core) Agents() AgentService           { return c.agents }
func (c *Core) Credentials() CredentialService { return c.creds }
func (c *Core) Version() string                { return c.version }
func (c *Core) Logger() *slog.Logger           { return c.log }
func (c *Core) PublicURL() string              { return c.cfg.PublicURL }
func (c *Core) SandboxAPIURL() string          { return c.cfg.SandboxAPIURL }
func (c *Core) Now() time.Time                 { return c.now() }

// Start runs bootstrap and the background loops until Close.
func (c *Core) Start(ctx context.Context) error {
	if err := c.Bootstrap(ctx); err != nil {
		return err
	}
	c.recoverAfterRestart(ctx)
	c.prewarm(ctx)
	c.loop("reconcile", 5*time.Second, c.reconcile)
	c.loop("health", 15*time.Second, c.healthCheck)
	c.loop("cpuguard", cpuGuardInterval, c.cpuGuard)
	c.loop("snapshots", c.cfg.Defaults.SnapshotInterval, c.periodicSnapshots)
	c.loop("retention", 10*time.Minute, c.retention)
	c.loop("deletions", 3*time.Second, c.processDeletions)
	c.loop("ondemand", 30*time.Second, c.powerIdle)
	return nil
}

// prewarm asks drivers that support it to prepare fast starts of the default image and
// type (warm templates).
func (c *Core) prewarm(ctx context.Context) {
	typ := c.cfg.Defaults.Type
	if typ == "" {
		typ = "default"
	}
	if _, ok := c.cfg.Sizes[typ]; !ok {
		return
	}
	for _, n := range c.sched.Nodes() {
		if p, ok := n.Driver().(runtime.Prewarmer); ok {
			p.Prewarm(ctx, c.cfg.Defaults.Image, c.size(typ))
		}
	}
}

func (c *Core) loop(name string, every time.Duration, fn func(context.Context)) {
	if every <= 0 {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-c.stopCh:
				return
			case <-t.C:
				func() {
					defer func() {
						if r := recover(); r != nil {
							c.log.Error("background loop panic", "loop", name, "panic", r)
						}
					}()
					fn(c.ctx)
				}()
			}
		}
	}()
}

// Close stops background loops and in-flight boots.
func (c *Core) Close() {
	select {
	case <-c.stopCh:
	default:
		close(c.stopCh)
	}
	c.cancel()
	c.rawPort.closeAll()
	c.wg.Wait()
	c.mu.Lock()
	for _, ac := range c.clients {
		ac.client.Close()
	}
	c.mu.Unlock()
	for _, n := range c.sched.Nodes() {
		if cl, ok := n.Driver().(interface{ Close() error }); ok {
			if err := cl.Close(); err != nil {
				c.log.Warn("close driver", "node", n.Name(), "err", err)
			}
		}
	}
}

// go runs fn in the background, tracked by Close.
func (c *Core) bg(fn func(ctx context.Context)) {
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		fn(c.ctx)
	}()
}

// keyedMutex serializes lifecycle operations per sandbox id.
type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}

func (k *keyedMutex) Lock(id string) func() {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*sync.Mutex{}
	}
	l, ok := k.m[id]
	if !ok {
		l = &sync.Mutex{}
		k.m[id] = l
	}
	k.mu.Unlock()
	l.Lock()
	return l.Unlock
}

package coretest

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/store"
)

// Env is a Core wired to a FakeDriver and a temp SQLite database.
type Env struct {
	Core   *core.Core
	Driver *FakeDriver
	Store  *store.Store
	Config *config.Config
	// Admin is a principal for the bootstrap admin (API key auth, full scope).
	Admin    *core.Principal
	AdminKey string
	clock    *clock
}

// clock is real time plus an offset tests can advance.
type clock struct {
	mu  sync.Mutex
	off time.Duration
}

func (k *clock) now() time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	return time.Now().UTC().Add(k.off)
}

// Advance moves the Core's clock forward (time-based guards and windows).
func (e *Env) Advance(d time.Duration) {
	e.clock.mu.Lock()
	e.clock.off += d
	e.clock.mu.Unlock()
}

// New builds an Env. mutate may adjust the config before Core is created.
func New(t testing.TB, mutate ...func(*config.Config)) *Env {
	t.Helper()
	return NewWithNodes(t, nil, mutate...)
}

// NewWithNodes builds an Env whose Core schedules on the nodes returned by nodes (called
// once with the Env's FakeDriver as the default local driver). nil means one local node.
func NewWithNodes(t testing.TB, nodes func(local *FakeDriver) []core.Node, mutate ...func(*config.Config)) *Env {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{DataDir: dir, Driver: "fake", PublicURL: "http://ship.test", HostDomain: "on.ship.test"}
	cfg.ApplyDefaults()
	cfg.Defaults.ReadyTimeout = 5 * time.Second
	cfg.Defaults.KeepWarm = time.Minute
	for _, m := range mutate {
		m(cfg)
	}
	st, err := store.Open(filepath.Join(dir, "ship.db"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := core.LoadOrCreateMasterKey(cfg.MasterKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	kr, err := core.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	d := NewFakeDriver()
	ns := []core.Node{&core.LocalNode{NodeName: "local", D: d}}
	if nodes != nil {
		ns = nodes(d)
	}
	clk := &clock{}
	c, err := core.New(core.Options{Config: cfg, Store: st, Keyring: kr, Nodes: ns, Now: clk.now,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := readFile(filepath.Join(dir, "admin-key"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.AuthenticateKey(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		st.Close()
	})
	return &Env{Core: c, Driver: d, Store: st, Config: cfg, Admin: p, AdminKey: b, clock: clk}
}

// WaitState polls until the sandbox reaches state (or fails the test after 10 s).
func (e *Env) WaitState(t testing.TB, id string, state string) *store.Sandbox {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		sb, err := e.Store.GetSandbox(context.Background(), id)
		if err == nil && string(sb.State) == state {
			return sb
		}
		if time.Now().After(deadline) {
			st := "?"
			if sb != nil {
				st = string(sb.State)
				if sb.Error != nil {
					st += ": " + *sb.Error
				}
			}
			t.Fatalf("sandbox %s did not reach %s (now %s)", id, state, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readFile(p string) (string, error) {
	b, err := os.ReadFile(p)
	return strings.TrimSpace(string(b)), err
}

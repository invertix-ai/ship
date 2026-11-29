// Package coretest provides an in-memory runtime.Driver and a fake guest agent so core and
// server can be tested without Docker or VMs.
//
// Every machine runs a FakeAgent HTTP server on 127.0.0.1 (DialAgent dials it). Disks are
// in-memory file maps; snapshots copy the map, so files written before a stop are back
// after resume and in forks.
package coretest

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/pkg/api"
)

type machine struct {
	m     runtime.Machine
	agent *FakeAgent
	token string // the token the driver was given (Restart boots with it)
}

type snapshot struct {
	ref   runtime.SnapshotRef
	files map[string][]byte
	saved bool
}

// FakeDriver implements runtime.Driver in memory.
type FakeDriver struct {
	mu         sync.Mutex
	machines   map[string]*machine
	disks      map[string]map[string][]byte // sandbox -> files
	snaps      map[string]*snapshot
	seq        int
	Caps       runtime.Capabilities
	TotalMemMB int // 0 = unlimited
	// StartDelay simulates boot time.
	StartDelay time.Duration
	// FailStart makes Start fail with this error.
	FailStart error
	Policies  map[string]api.NetworkPolicy
	// StaleTokenOnce makes the next Start boot an agent with a wrong token (a guest that
	// missed its per-boot config); Restart fixes it.
	StaleTokenOnce bool
	Calls          []string
	cpu            map[string]time.Duration
}

// SetCPU sets the host CPU time CPUTime reports for a machine.
func (d *FakeDriver) SetCPU(id string, v time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cpu == nil {
		d.cpu = map[string]time.Duration{}
	}
	d.cpu[id] = v
}

// CPUTime implements runtime.CPUSampler.
func (d *FakeDriver) CPUTime(ctx context.Context, id string) (time.Duration, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.machines[id]
	if !ok || m.m.State != "running" {
		return 0, runtime.ErrNotRunning
	}
	return d.cpu[id], nil
}

func NewFakeDriver() *FakeDriver {
	return &FakeDriver{machines: map[string]*machine{}, disks: map[string]map[string][]byte{}, snaps: map[string]*snapshot{},
		Policies: map[string]api.NetworkPolicy{},
		Caps:     runtime.Capabilities{MemoryKeep: true, NetworkPolicy: "best-effort", PeriodicSnapshots: true}}
}

func (d *FakeDriver) call(s string) {
	d.Calls = append(d.Calls, s)
}

// CallLog returns the calls made so far ("Start sb_x", ...).
func (d *FakeDriver) CallLog() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.Calls...)
}

func (d *FakeDriver) Name() string                       { return "fake" }
func (d *FakeDriver) Capabilities() runtime.Capabilities { return d.Caps }

func (d *FakeDriver) Capacity(ctx context.Context) (runtime.Capacity, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := runtime.Capacity{TotalMemoryMB: d.TotalMemMB, FreeMemoryMB: d.TotalMemMB, Machines: len(d.machines)}
	if d.TotalMemMB > 0 {
		c.TotalVCPU, c.FreeVCPU = 64, 64
		for _, m := range d.machines {
			if m.m.State != "stopped" {
				c.FreeMemoryMB -= m.m.Size.MemoryMB
				c.FreeVCPU -= m.m.Size.VCPU
			}
		}
	}
	return c, nil
}

func (d *FakeDriver) Start(ctx context.Context, spec runtime.MachineSpec) (*runtime.Machine, error) {
	if d.StartDelay > 0 {
		time.Sleep(d.StartDelay)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.call("Start " + spec.SandboxID)
	if d.FailStart != nil {
		return nil, d.FailStart
	}
	if old, ok := d.machines[spec.SandboxID]; ok && old.m.State != "stopped" {
		return nil, fmt.Errorf("machine %s already exists", spec.SandboxID)
	}
	reused := false
	switch {
	case spec.Source.Snapshot != "":
		sn, ok := d.snaps[spec.Source.Snapshot]
		if !ok {
			return nil, fmt.Errorf("snapshot %s: %w", spec.Source.Snapshot, runtime.ErrNotFound)
		}
		if sn.ref.SandboxID == spec.SandboxID && d.disks[spec.SandboxID] != nil {
			reused = true
		} else {
			d.disks[spec.SandboxID] = maps.Clone(sn.files)
		}
	default:
		if d.disks[spec.SandboxID] == nil {
			d.disks[spec.SandboxID] = map[string][]byte{"/etc/os-release": []byte("NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\n")}
		}
	}
	tok := spec.AgentToken
	if d.StaleTokenOnce {
		d.StaleTokenOnce, tok = false, "stale-token"
	}
	ag, err := StartFakeAgent(tok, d.disks[spec.SandboxID], &d.mu)
	if err != nil {
		return nil, err
	}
	m := &machine{token: spec.AgentToken, m: runtime.Machine{SandboxID: spec.SandboxID, State: "running", IPv4: "10.0.0.2", StartedAt: time.Now(), Size: spec.Size, DiskReused: reused}, agent: ag}
	d.machines[spec.SandboxID] = m
	cp := m.m
	return &cp, nil
}

func (d *FakeDriver) get(id string) (*machine, error) {
	m, ok := d.machines[id]
	if !ok {
		return nil, runtime.ErrNotFound
	}
	return m, nil
}

func (d *FakeDriver) Inspect(ctx context.Context, id string) (*runtime.Machine, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, err := d.get(id)
	if err != nil {
		return nil, err
	}
	cp := m.m
	return &cp, nil
}

// Agent returns the fake agent of a running machine (tests).
func (d *FakeDriver) Agent(id string) *FakeAgent {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m, ok := d.machines[id]; ok {
		return m.agent
	}
	return nil
}

func (d *FakeDriver) DialAgent(ctx context.Context, id string) (net.Conn, error) {
	d.mu.Lock()
	m, err := d.get(id)
	if err == nil && m.m.State != "running" {
		err = runtime.ErrNotRunning
	}
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var dl net.Dialer
	return dl.DialContext(ctx, "tcp", m.agent.Addr())
}

func (d *FakeDriver) Snapshot(ctx context.Context, id, kind string) (runtime.SnapshotRef, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.call("Snapshot " + id + " " + kind)
	disk, ok := d.disks[id]
	if !ok {
		return runtime.SnapshotRef{}, runtime.ErrNotFound
	}
	d.seq++
	ref := runtime.SnapshotRef{ID: fmt.Sprintf("fake/%s@%s-%d", id, kind, d.seq), SandboxID: id, Kind: kind, CreatedAt: time.Now().UTC(), SizeBytes: int64(len(disk) * 100)}
	d.snaps[ref.ID] = &snapshot{ref: ref, files: maps.Clone(disk)}
	return ref, nil
}

func (d *FakeDriver) Pause(ctx context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.call("Pause " + id)
	m, err := d.get(id)
	if err != nil {
		return err
	}
	m.m.State = "paused"
	return nil
}

func (d *FakeDriver) Unpause(ctx context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.call("Unpause " + id)
	m, err := d.get(id)
	if err != nil {
		return err
	}
	m.m.State = "running"
	return nil
}

func (d *FakeDriver) Destroy(ctx context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.call("Destroy " + id)
	m, err := d.get(id)
	if err != nil {
		return err
	}
	m.agent.Close()
	delete(d.machines, id)
	return nil
}

func (d *FakeDriver) Restart(ctx context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.call("Restart " + id)
	m, err := d.get(id)
	if err != nil {
		return err
	}
	m.agent.Close()
	ag, err := StartFakeAgent(m.token, d.disks[id], &d.mu)
	if err != nil {
		return err
	}
	m.agent, m.m.State = ag, "running"
	return nil
}

func (d *FakeDriver) DeleteDisk(ctx context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.call("DeleteDisk " + id)
	delete(d.disks, id)
	for k, s := range d.snaps {
		if s.ref.SandboxID == id && !s.saved {
			delete(d.snaps, k)
		}
	}
	return nil
}

func (d *FakeDriver) ListSnapshots(ctx context.Context, id string) ([]runtime.SnapshotRef, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []runtime.SnapshotRef
	for _, s := range d.snaps {
		if s.ref.SandboxID == id && !s.saved {
			out = append(out, s.ref)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (d *FakeDriver) DeleteSnapshot(ctx context.Context, ref string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.snaps[ref]; !ok {
		return runtime.ErrNotFound
	}
	delete(d.snaps, ref)
	return nil
}

// HasSnapshot reports whether ref exists (tests).
func (d *FakeDriver) HasSnapshot(ref string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.snaps[ref]
	return ok
}

func (d *FakeDriver) SaveSnapshot(ctx context.Context, ref, name string) (runtime.SnapshotRef, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.snaps[ref]
	if !ok {
		return runtime.SnapshotRef{}, runtime.ErrNotFound
	}
	nr := s.ref
	nr.ID, nr.Kind, nr.SandboxID = "fake/saved/"+name, "saved", ""
	d.snaps[nr.ID] = &snapshot{ref: nr, files: maps.Clone(s.files), saved: true}
	return nr, nil
}

func (d *FakeDriver) SnapshotTree(ctx context.Context, ref, root string, max int) ([]api.TreeEntry, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.snaps[ref]
	if !ok {
		return nil, false, runtime.ErrNotFound
	}
	var out []api.TreeEntry
	for p, b := range s.files {
		if strings.HasPrefix(p, strings.TrimRight(root, "/")+"/") {
			out = append(out, api.TreeEntry{Path: p, Kind: "file", Size: int64(len(b))})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	if len(out) > max {
		return out[:max], true, nil
	}
	return out, false, nil
}

func (d *FakeDriver) SnapshotRead(ctx context.Context, ref, path string) (io.ReadCloser, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.snaps[ref]
	if !ok {
		return nil, false, runtime.ErrNotFound
	}
	b, ok := s.files[path]
	if !ok {
		return nil, false, runtime.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(string(b))), false, nil
}

func (d *FakeDriver) SetNetworkPolicy(ctx context.Context, id string, p api.NetworkPolicy) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.Policies[id] = p
	return "enforced", nil
}

func (d *FakeDriver) ExposeRawPort(ctx context.Context, id string, port int, proto string) (string, error) {
	return "", runtime.ErrUnsupported
}

var _ runtime.Driver = (*FakeDriver)(nil)

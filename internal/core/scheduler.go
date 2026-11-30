package core

import (
	"context"
	"errors"
	"sort"
	"sync"

	"github.com/invertix-ai/ship/internal/runtime"
)

// Node is one machine host. LocalNode wraps an in-process runtime.Driver; a remote node can
// implement the same interface with a Driver that talks to a node agent over the network.
type Node interface {
	Name() string
	Driver() runtime.Driver
}

type LocalNode struct {
	NodeName string
	D        runtime.Driver
}

func (n *LocalNode) Name() string           { return n.NodeName }
func (n *LocalNode) Driver() runtime.Driver { return n.D }

// Scheduler places sandboxes on nodes and tracks reservations of boots in flight.
type Scheduler struct {
	mu       sync.Mutex
	pack     bool // fullest fitting node first (see config.Placement)
	nodes    []Node
	reserved map[string]runtime.Size // sandboxID -> size while starting
	placed   map[string]string       // sandboxID -> node reserved for
}

func NewScheduler(nodes []Node) *Scheduler {
	return &Scheduler{nodes: nodes, reserved: map[string]runtime.Size{}, placed: map[string]string{}}
}

// SetPlacement selects "pack" (fullest fitting node first) or "spread" (default).
func (s *Scheduler) SetPlacement(p string) {
	s.mu.Lock()
	s.pack = p == "pack"
	s.mu.Unlock()
}

func (s *Scheduler) Nodes() []Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Node(nil), s.nodes...)
}

func (s *Scheduler) AddNode(n Node) {
	s.mu.Lock()
	s.nodes = append(s.nodes, n)
	s.mu.Unlock()
}

// Node returns the node with this name (or the first node when name is "" or unknown and
// there is only one).
func (s *Scheduler) Node(name string) (Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.nodes {
		if n.Name() == name {
			return n, nil
		}
	}
	if len(s.nodes) == 1 && name == "" {
		return s.nodes[0], nil
	}
	if len(s.nodes) == 0 {
		return nil, errors.New("no nodes configured")
	}
	return nil, errors.New("node " + name + " not found")
}

// fits reports whether a node has room for size after reservations.
func (s *Scheduler) free(ctx context.Context, n Node) (runtime.Capacity, error) {
	c, err := n.Driver().Capacity(ctx)
	if err != nil {
		return c, err
	}
	for id, sz := range s.reserved {
		if s.placed[id] == n.Name() {
			c.FreeVCPU -= sz.VCPU
			c.FreeMemoryMB -= sz.MemoryMB
		}
	}
	return c, nil
}

// reservedOn counts boots in flight on a node (caller holds s.mu).
func (s *Scheduler) reservedOn(node string) int {
	n := 0
	for _, p := range s.placed {
		if p == node {
			n++
		}
	}
	return n
}

func fits(c runtime.Capacity, sz runtime.Size) bool {
	// A driver reporting zero totals has no fixed limit (e.g. docker without limits).
	if c.TotalMemoryMB == 0 && c.TotalVCPU == 0 {
		return true
	}
	return c.FreeMemoryMB >= sz.MemoryMB && (c.TotalVCPU == 0 || c.FreeVCPU >= sz.VCPU)
}

// Place picks a node (prefer is tried first, e.g. where the disk lives) and reserves size
// until Release. Returns runtime.ErrNoCapacity when nothing fits.
func (s *Scheduler) Place(ctx context.Context, sandboxID string, sz runtime.Size, prefer string) (Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.nodes) == 0 {
		return nil, runtime.ErrNoCapacity
	}
	type cand struct {
		n        Node
		free     int
		machines int
	}
	var cands []cand
	for _, n := range s.nodes {
		if od, ok := n.(*OnDemandNode); ok && od.isOff() {
			continue
		}
		c, err := s.free(ctx, n)
		if err != nil || !fits(c, sz) {
			continue
		}
		if prefer != "" && n.Name() == prefer {
			s.reserved[sandboxID], s.placed[sandboxID] = sz, n.Name()
			return n, nil
		}
		cands = append(cands, cand{n, c.FreeMemoryMB, c.Machines + s.reservedOn(n.Name())})
	}
	if prefer != "" {
		// Disks are node-local: a sandbox with a disk can only start where the disk is.
		for _, n := range s.nodes {
			if n.Name() == prefer {
				return nil, runtime.ErrNoCapacity
			}
		}
	}
	if len(cands) == 0 {
		return nil, runtime.ErrNoCapacity
	}
	// Ties (equal free memory, or drivers without a memory limit) break on machine count.
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if s.pack {
			if a.free != b.free {
				return a.free < b.free
			}
			return a.machines > b.machines
		}
		if a.free != b.free {
			return a.free > b.free
		}
		return a.machines < b.machines
	})
	s.reserved[sandboxID], s.placed[sandboxID] = sz, cands[0].n.Name()
	return cands[0].n, nil
}

// HasCapacity reports whether some node could take size now (failFast checks). A sleeping
// on-demand node counts: a boot wakes it.
func (s *Scheduler) HasCapacity(ctx context.Context, sz runtime.Size, prefer string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.nodes {
		if prefer != "" && n.Name() != prefer {
			continue
		}
		c, err := s.free(ctx, n)
		if err == nil && fits(c, sz) {
			return true
		}
		if od, ok := n.(*OnDemandNode); ok && (err != nil || od.isOff()) {
			return true
		}
	}
	return false
}

func (s *Scheduler) Release(sandboxID string) {
	s.mu.Lock()
	delete(s.reserved, sandboxID)
	delete(s.placed, sandboxID)
	s.mu.Unlock()
}

// TotalFree sums free capacity over nodes.
func (s *Scheduler) TotalFree(ctx context.Context) (vcpu, memMB int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.nodes {
		if c, err := s.free(ctx, n); err == nil {
			vcpu += c.FreeVCPU
			memMB += c.FreeMemoryMB
		}
	}
	return
}

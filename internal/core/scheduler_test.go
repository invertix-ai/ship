package core

import (
	"context"
	"testing"

	"github.com/invertix-ai/ship/internal/runtime"
)

type capDriver struct {
	runtime.Driver
	c runtime.Capacity
}

func (d *capDriver) Capacity(context.Context) (runtime.Capacity, error) { return d.c, nil }

func TestPlacementSpreadAndPack(t *testing.T) {
	ctx := context.Background()
	sz := runtime.Size{VCPU: 4, MemoryMB: 8192}
	mk := func(free, machines int) *capDriver {
		return &capDriver{c: runtime.Capacity{TotalVCPU: 64, FreeVCPU: 64, TotalMemoryMB: 65536, FreeMemoryMB: free, Machines: machines}}
	}
	nodes := []Node{
		&LocalNode{NodeName: "empty", D: mk(65536, 0)},
		&LocalNode{NodeName: "half", D: mk(32768, 4)},
		&LocalNode{NodeName: "full", D: mk(4096, 7)}, // cannot fit 8 GB
	}
	s := NewScheduler(nodes)
	if n, _ := s.Place(ctx, "a", sz, ""); n.Name() != "empty" {
		t.Fatalf("spread picked %s", n.Name())
	}
	s.Release("a")
	s.SetPlacement("pack")
	if n, _ := s.Place(ctx, "b", sz, ""); n.Name() != "half" {
		t.Fatalf("pack picked %s", n.Name())
	}
	s.Release("b")

	// Unlimited drivers (no memory totals) tie on memory: spread by machine count,
	// counting boots in flight.
	u := NewScheduler([]Node{&LocalNode{NodeName: "x", D: &capDriver{}}, &LocalNode{NodeName: "y", D: &capDriver{}}})
	n1, _ := u.Place(ctx, "s1", sz, "")
	n2, _ := u.Place(ctx, "s2", sz, "")
	if n1.Name() == n2.Name() {
		t.Fatalf("spread with ties put both on %s", n1.Name())
	}
}

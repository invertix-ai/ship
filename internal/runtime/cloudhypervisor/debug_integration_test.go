//go:build linux

package cloudhypervisor

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"
	"testing"

	"github.com/VishiATChoudhary/ship/internal/runtime"
)

// TestIntegrationDebugStart boots one VM and leaves it running (SHIP_CH_DEBUG=1).
func TestIntegrationDebugStart(t *testing.T) {
	if os.Getenv("SHIP_CH_DEBUG") != "1" {
		t.Skip("SHIP_CH_DEBUG=1")
	}
	d := sharedDriver(t)
	tok := os.Getenv("SHIP_CH_DEBUG_TOKEN")
	_, err := d.Start(context.Background(), runtime.MachineSpec{SandboxID: "dbg", Size: runtime.Size{VCPU: 1, MemoryMB: 1024, DiskGB: 10}, AgentToken: tok, Hostname: "dbg"})
	if err != nil {
		t.Fatal(err)
	}
	waitHealth(t, d, "dbg", tok, healthTimeout())
}

// TestIntegrationBootStress boots SHIP_CH_STRESS fresh VMs and as many forks of a live
// snapshot, one at a time, and requires each agent to accept its new token within 60 s
// (regression test for the config disk mount race).
func TestIntegrationBootStress(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("SHIP_CH_STRESS"))
	if n <= 0 {
		t.Skip("SHIP_CH_STRESS=N")
	}
	d := sharedDriver(t)
	ctx := context.Background()
	size := runtime.Size{VCPU: 1, MemoryMB: 1024, DiskGB: 8}
	src := "stress-src"
	t.Cleanup(func() { d.DeleteDisk(context.Background(), src) })
	if _, err := d.Start(ctx, runtime.MachineSpec{SandboxID: src, Size: size, AgentToken: "src-token"}); err != nil {
		t.Fatal(err)
	}
	waitHealth(t, d, src, "src-token", 60*time.Second)
	for i := 0; i < n; i++ {
		for _, fork := range []bool{false, true} {
			id := fmt.Sprintf("stress-%d-%v", i, fork)
			spec := runtime.MachineSpec{SandboxID: id, Size: size, AgentToken: "tok-" + id}
			if fork {
				ref, err := d.Snapshot(ctx, src, "auto")
				if err != nil {
					t.Fatal(err)
				}
				spec.Source.Snapshot = ref.ID
			}
			t0 := time.Now()
			if _, err := d.Start(ctx, spec); err != nil {
				t.Fatal(err)
			}
			waitHealth(t, d, id, spec.AgentToken, 60*time.Second)
			t.Logf("%s healthy in %s", id, time.Since(t0).Round(100*time.Millisecond))
			if err := d.DeleteDisk(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
	}
}

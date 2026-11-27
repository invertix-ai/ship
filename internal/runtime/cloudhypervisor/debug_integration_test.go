//go:build linux

package cloudhypervisor

import (
	"context"
	"os"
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

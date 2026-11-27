package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/runtime"
)

// Capacity reports host CPU and memory from `docker info` minus what running sandboxes
// were sized with (read from container labels). Disk is the configured budget minus the
// disk size of every sandbox container.
func (d *Driver) Capacity(ctx context.Context) (runtime.Capacity, error) {
	out, err := d.output(ctx, "info", "--format", "{{json .}}")
	if err != nil {
		return runtime.Capacity{}, err
	}
	var info struct {
		NCPU     int   `json:"NCPU"`
		MemTotal int64 `json:"MemTotal"`
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return runtime.Capacity{}, fmt.Errorf("docker info: %w", err)
	}
	c := runtime.Capacity{
		TotalVCPU:     info.NCPU,
		TotalMemoryMB: int(info.MemTotal >> 20),
		TotalDiskGB:   d.cfg.DiskGB,
	}
	rows, err := d.output(ctx, "ps", "-a", "--filter", "label="+LabelSandbox,
		"--format", `{{.State}} {{.Label "`+LabelVCPU+`"}} {{.Label "`+LabelMemoryMB+`"}} {{.Label "`+LabelDiskGB+`"}}`)
	if err != nil {
		return runtime.Capacity{}, err
	}
	usedCPU, usedMem, usedDisk := 0, 0, 0
	sc := bufio.NewScanner(strings.NewReader(rows))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 {
			continue
		}
		c.Machines++
		usedDisk += atoi(f[3])
		if f[0] == "running" || f[0] == "paused" {
			usedCPU += atoi(f[1])
			usedMem += atoi(f[2])
		}
	}
	c.FreeVCPU = max(c.TotalVCPU-usedCPU, 0)
	c.FreeMemoryMB = max(c.TotalMemoryMB-usedMem, 0)
	c.FreeDiskGB = max(c.TotalDiskGB-usedDisk, 0)
	return c, nil
}

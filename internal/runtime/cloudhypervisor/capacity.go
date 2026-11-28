package cloudhypervisor

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/runtime"
)

// hostInfo is what capacity is computed from.
type hostInfo struct {
	CPUs     int
	MemoryMB int
}

func readHostInfo() hostInfo {
	var h hostInfo
	if f, err := os.Open("/proc/cpuinfo"); err == nil {
		h.CPUs = parseCPUInfo(f)
		f.Close()
	}
	if f, err := os.Open("/proc/meminfo"); err == nil {
		h.MemoryMB = parseMemTotalMB(f)
		f.Close()
	}
	return h
}

// parseCPUInfo counts "processor" lines (host threads).
func parseCPUInfo(r io.Reader) int {
	n := 0
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		k, _, ok := strings.Cut(sc.Text(), ":")
		if ok && strings.TrimSpace(k) == "processor" {
			n++
		}
	}
	return n
}

// parseMemTotalMB reads MemTotal (kB) from /proc/meminfo.
func parseMemTotalMB(r io.Reader) int {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 && f[0] == "MemTotal:" {
			kb, _ := strconv.Atoi(f[1])
			return kb / 1024
		}
	}
	return 0
}

// computeCapacity applies reserves and overcommit ratios. used are the sizes of the
// machines that exist (running or paused).
func computeCapacity(h hostInfo, c Config, used []runtime.Size, diskTotal, diskFree int64) runtime.Capacity {
	cpus := h.CPUs - c.ReserveVCPU
	if cpus < 1 {
		cpus = 1
	}
	mem := h.MemoryMB - c.ReserveMemoryMB
	if mem < 0 {
		mem = 0
	}
	out := runtime.Capacity{
		TotalVCPU:     int(float64(cpus) * c.CPUOvercommit),
		TotalMemoryMB: int(float64(mem) * c.MemoryOvercommit),
		TotalDiskGB:   int(diskTotal >> 30),
		FreeDiskGB:    int(diskFree >> 30),
		Machines:      len(used),
	}
	out.FreeVCPU, out.FreeMemoryMB = out.TotalVCPU, out.TotalMemoryMB
	for _, s := range used {
		out.FreeVCPU -= s.VCPU
		out.FreeMemoryMB -= s.MemoryMB
	}
	if out.FreeVCPU < 0 {
		out.FreeVCPU = 0
	}
	if out.FreeMemoryMB < 0 {
		out.FreeMemoryMB = 0
	}
	return out
}

// fits reports whether a machine of size s can start.
func fits(c runtime.Capacity, s runtime.Size, maxMachines int) bool {
	if maxMachines > 0 && c.Machines >= maxMachines {
		return false
	}
	return s.VCPU <= c.FreeVCPU && s.MemoryMB <= c.FreeMemoryMB
}

// enableKSM turns on kernel samepage merging so mergeable guest memory is deduplicated.
// pages_to_scan is raised from the kernel default (100) so a host full of guests booted
// from one image converges in minutes; the scan costs well under one host thread.
func enableKSM(log interface{ Warn(string, ...any) }) {
	const dir = "/sys/kernel/mm/ksm/"
	if _, err := os.Stat(dir + "run"); err != nil {
		return
	}
	_ = os.WriteFile(dir+"pages_to_scan", []byte("1000"), 0o644)
	if err := os.WriteFile(dir+"run", []byte("1"), 0o644); err != nil {
		log.Warn("enable ksm", "err", err)
	}
}

// nestedSupported reads the kvm_intel / kvm_amd "nested" module parameter.
func nestedSupported() bool {
	for _, p := range []string{"/sys/module/kvm_intel/parameters/nested", "/sys/module/kvm_amd/parameters/nested"} {
		if b, err := os.ReadFile(p); err == nil {
			v := strings.TrimSpace(string(b))
			if v == "Y" || v == "1" {
				return true
			}
		}
	}
	return false
}

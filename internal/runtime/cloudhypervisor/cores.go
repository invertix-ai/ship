package cloudhypervisor

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Dedicated cores (Config.DedicatedCores).
//
// Each vCPU of a sandbox is pinned to one physical host core of its own (all hardware
// threads of that core), so no other sandbox runs on it: CPU speed does not depend on what
// the neighbours do. The first cores (enough for ReserveVCPU threads) stay with the host.
// Without enough free cores a sandbox does not start (no capacity).

// hostCore is one physical core and its hardware threads (logical CPU numbers).
type hostCore struct {
	ID      string // "package:core"
	Threads []int
}

// readCores lists physical cores from sysfs (sorted by their first thread).
func readCores(sysCPU string) []hostCore {
	dirs, _ := filepath.Glob(filepath.Join(sysCPU, "cpu[0-9]*"))
	byID := map[string]*hostCore{}
	for _, d := range dirs {
		n, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(d), "cpu"))
		if err != nil {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(d, "online")); err == nil && strings.TrimSpace(string(b)) == "0" {
			continue
		}
		pkg := readTrim(filepath.Join(d, "topology", "physical_package_id"))
		core := readTrim(filepath.Join(d, "topology", "core_id"))
		if core == "" {
			continue
		}
		id := pkg + ":" + core
		c := byID[id]
		if c == nil {
			c = &hostCore{ID: id}
			byID[id] = c
		}
		c.Threads = append(c.Threads, n)
	}
	out := make([]hostCore, 0, len(byID))
	for _, c := range byID {
		sort.Ints(c.Threads)
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Threads[0] < out[j].Threads[0] })
	return out
}

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// pickCores returns vcpus cores that are not reserved for the host and not used, as the
// host threads of each vCPU in order. used holds host threads already pinned.
func pickCores(cores []hostCore, reserveThreads, vcpus int, used map[int]bool) ([][]int, error) {
	skip := 0
	var out [][]int
	for _, c := range cores {
		if skip < reserveThreads {
			skip += len(c.Threads)
			continue
		}
		busy := false
		for _, t := range c.Threads {
			if used[t] {
				busy = true
			}
		}
		if busy {
			continue
		}
		out = append(out, append([]int(nil), c.Threads...))
		if len(out) == vcpus {
			return out, nil
		}
	}
	return nil, fmt.Errorf("not enough free cores for %d dedicated vCPUs", vcpus)
}

// freeCores counts cores a new sandbox could get.
func freeCores(cores []hostCore, reserveThreads int, used map[int]bool) int {
	n, skip := 0, 0
	for _, c := range cores {
		if skip < reserveThreads {
			skip += len(c.Threads)
			continue
		}
		free := true
		for _, t := range c.Threads {
			if used[t] {
				free = false
			}
		}
		if free {
			n++
		}
	}
	return n
}

// affinityArg renders affinity for --cpus: "affinity=[0@[2,3],1@[4,5]]".
func affinityArg(aff [][]int) string {
	parts := make([]string, len(aff))
	for i, threads := range aff {
		ts := make([]string, len(threads))
		for j, t := range threads {
			ts[j] = strconv.Itoa(t)
		}
		parts[i] = fmt.Sprintf("%d@[%s]", i, strings.Join(ts, ","))
	}
	return "affinity=[" + strings.Join(parts, ",") + "]"
}

// usedThreads collects host threads held by machines other than except. A machine holds
// its cores from assignCores (before it boots) until Destroy.
func (d *Driver) usedThreads(except string) map[int]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	used := map[int]bool{}
	for id, v := range d.vms {
		if id == except {
			continue
		}
		for _, ts := range v.st.Affinity {
			for _, t := range ts {
				used[t] = true
			}
		}
	}
	return used
}

// assignCores pins v (Config.DedicatedCores) or clears its pinning.
func (d *Driver) assignCores(v *vm) error {
	v.st.Affinity = nil
	if !d.cfg.DedicatedCores {
		return nil
	}
	d.coreMu.Lock()
	defer d.coreMu.Unlock()
	aff, err := pickCores(d.cores, d.cfg.ReserveVCPU, max(v.st.Size.VCPU, 1), d.usedThreads(v.st.SandboxID))
	if err != nil {
		return err
	}
	v.st.Affinity = aff
	return nil
}

package guest

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// procRoot is /proc; a variable so tests can point it at fixtures.
var procRoot = "/proc"

// clkTck is USER_HZ, 100 on every Linux architecture we target.
const clkTck = 100

type procStat struct {
	PID        int
	Comm       string
	State      byte
	PPID       int
	PGRP       int
	Session    int
	UTime      uint64 // ticks
	STime      uint64
	StartTicks uint64 // ticks since boot
	RSSPages   int64
}

// parseProcStat parses /proc/<pid>/stat. The comm field may contain spaces and
// parentheses, so fields are counted from the last ')'.
func parseProcStat(b []byte) (procStat, error) {
	var st procStat
	open := bytes.IndexByte(b, '(')
	end := bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return st, fmt.Errorf("malformed stat")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:open])))
	if err != nil {
		return st, err
	}
	st.PID = pid
	st.Comm = string(b[open+1 : end])
	f := strings.Fields(string(b[end+1:]))
	// f[0] is field 3 (state); field n is f[n-3].
	if len(f) < 22 {
		return st, fmt.Errorf("short stat")
	}
	st.State = f[0][0]
	st.PPID, _ = strconv.Atoi(f[1])
	st.PGRP, _ = strconv.Atoi(f[2])
	st.Session, _ = strconv.Atoi(f[3])
	st.UTime, _ = strconv.ParseUint(f[11], 10, 64)
	st.STime, _ = strconv.ParseUint(f[12], 10, 64)
	st.StartTicks, _ = strconv.ParseUint(f[19], 10, 64)
	st.RSSPages, _ = strconv.ParseInt(f[21], 10, 64)
	return st, nil
}

func readProcStat(pid int) (procStat, error) {
	b, err := os.ReadFile(fmt.Sprintf("%s/%d/stat", procRoot, pid))
	if err != nil {
		return procStat{}, err
	}
	return parseProcStat(b)
}

// procStartTicks returns the start time of pid, or 0 when /proc is unavailable.
func procStartTicks(pid int) uint64 {
	st, err := readProcStat(pid)
	if err != nil {
		return 0
	}
	return st.StartTicks
}

// processAlive reports whether pid runs and (when startTicks is known) is the same process.
func processAlive(pid int, startTicks uint64) bool {
	if pid <= 0 {
		return false
	}
	if st, err := readProcStat(pid); err == nil {
		if st.State == 'Z' || st.State == 'X' {
			return false
		}
		return startTicks == 0 || st.StartTicks == startTicks
	}
	if _, err := os.Stat(procRoot + "/self"); err == nil {
		return false // /proc works and pid is not in it
	}
	return syscall.Kill(pid, 0) == nil
}

func bootID() string {
	b, err := os.ReadFile(procRoot + "/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func uptimeSeconds() float64 {
	b, err := os.ReadFile(procRoot + "/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

// oomKills returns the kernel's global oom_kill counter (best effort OOM detection).
func oomKills() int64 {
	f, err := os.Open(procRoot + "/vmstat")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "oom_kill "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

// readKV parses "Key: value unit" files such as /proc/meminfo, returning the first number.
func readKV(path string) map[string]int64 {
	m := map[string]int64{}
	b, err := os.ReadFile(path)
	if err != nil {
		return m
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err == nil {
			m[strings.TrimSpace(k)] = n
		}
	}
	return m
}

// listPIDs returns every numeric entry of /proc.
func listPIDs() []int {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, n)
		}
	}
	return out
}

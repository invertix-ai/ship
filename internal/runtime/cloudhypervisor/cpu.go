package cloudhypervisor

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// clockTicks is USER_HZ, 100 on every mainstream Linux build.
const clockTicks = 100

// CPUTime implements runtime.CPUSampler: user plus system time of the Cloud Hypervisor
// process, which includes every vCPU thread.
func (d *Driver) CPUTime(ctx context.Context, id string) (time.Duration, error) {
	v, err := d.running(id)
	if err != nil {
		return 0, err
	}
	return procCPUTime(fmt.Sprintf("/proc/%d/stat", v.st.PID))
}

func procCPUTime(path string) (time.Duration, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return parseProcStat(string(b))
}

// parseProcStat reads utime and stime (fields 14 and 15) of /proc/<pid>/stat. The command
// name (field 2) may contain spaces and parentheses, so fields are counted after the last ')'.
func parseProcStat(s string) (time.Duration, error) {
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, fmt.Errorf("proc stat: no command field")
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 13 {
		return 0, fmt.Errorf("proc stat: %d fields", len(f))
	}
	ut, err1 := strconv.ParseInt(f[11], 10, 64)
	st, err2 := strconv.ParseInt(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, fmt.Errorf("proc stat: bad utime/stime")
	}
	return time.Duration(ut+st) * time.Second / clockTicks, nil
}

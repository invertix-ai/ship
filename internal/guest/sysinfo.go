package guest

import (
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ---------- /v1/ports ----------

// parseProcNetTCP returns listening sockets from /proc/net/tcp or tcp6 content.
func parseProcNetTCP(content string, v6 bool) []listenSock {
	var out []listenSock
	for i, line := range strings.Split(content, "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 10 || f[3] != "0A" { // 0A = TCP_LISTEN
			continue
		}
		hostHex, portHex, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil {
			continue
		}
		ip := decodeProcIP(hostHex, v6)
		if ip == nil {
			continue
		}
		inode, _ := strconv.ParseUint(f[9], 10, 64)
		out = append(out, listenSock{Port: int(port), Addr: ip.String(), Inode: inode})
	}
	return out
}

type listenSock struct {
	Port  int
	Addr  string
	Inode uint64
}

// decodeProcIP decodes the little-endian-per-word hex address used by /proc/net/tcp*.
func decodeProcIP(h string, v6 bool) net.IP {
	b, err := hex.DecodeString(h)
	if err != nil || (len(b) != 4 && len(b) != 16) {
		return nil
	}
	ip := make(net.IP, len(b))
	for w := 0; w < len(b); w += 4 {
		ip[w], ip[w+1], ip[w+2], ip[w+3] = b[w+3], b[w+2], b[w+1], b[w]
	}
	if v4 := ip.To4(); v4 != nil && !v6 {
		return v4
	}
	return ip
}

// socketOwners maps socket inode -> pid by scanning /proc/*/fd.
func socketOwners() map[uint64]int {
	m := map[uint64]int{}
	for _, pid := range listPIDs() {
		dir := fmt.Sprintf("%s/%d/fd", procRoot, pid)
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			l, err := os.Readlink(filepath.Join(dir, e.Name()))
			if err != nil || !strings.HasPrefix(l, "socket:[") {
				continue
			}
			if n, err := strconv.ParseUint(strings.TrimSuffix(l[8:], "]"), 10, 64); err == nil {
				if _, seen := m[n]; !seen {
					m[n] = pid
				}
			}
		}
	}
	return m
}

func listeningPorts() []agentapi.ListeningPort {
	var socks []listenSock
	for _, f := range []struct {
		name string
		v6   bool
	}{{"tcp", false}, {"tcp6", true}} {
		if b, err := os.ReadFile(procRoot + "/net/" + f.name); err == nil {
			socks = append(socks, parseProcNetTCP(string(b), f.v6)...)
		}
	}
	owners := socketOwners()
	seen := map[string]bool{}
	out := []agentapi.ListeningPort{}
	for _, sk := range socks {
		key := sk.Addr + "|" + strconv.Itoa(sk.Port)
		if seen[key] {
			continue
		}
		seen[key] = true
		lp := agentapi.ListeningPort{Port: sk.Port, Address: sk.Addr}
		if pid, ok := owners[sk.Inode]; ok {
			lp.PID = pid
			if c, err := os.ReadFile(fmt.Sprintf("%s/%d/comm", procRoot, pid)); err == nil {
				lp.Process = strings.TrimSpace(string(c))
			}
		}
		out = append(out, lp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Address < out[j].Address
	})
	return out
}

func (s *Server) handlePorts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, agentapi.Ports{Ports: listeningPorts()})
}

// ---------- /v1/ps ----------

func bootTime() time.Time {
	return time.Now().Add(-time.Duration(uptimeSeconds() * float64(time.Second)))
}

type uidNames struct {
	once sync.Once
	m    map[int]string
}

var passwdNames uidNames

func uidName(uid int) string {
	passwdNames.once.Do(func() {
		passwdNames.m = map[int]string{}
		b, _ := os.ReadFile("/etc/passwd")
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Split(line, ":")
			if len(f) >= 3 {
				if n, err := strconv.Atoi(f[2]); err == nil {
					passwdNames.m[n] = f[0]
				}
			}
		}
	})
	if n, ok := passwdNames.m[uid]; ok {
		return n
	}
	return strconv.Itoa(uid)
}

func procUID(pid int) int {
	m := readKVRaw(fmt.Sprintf("%s/%d/status", procRoot, pid))
	f := strings.Fields(m["Uid"])
	if len(f) == 0 {
		return -1
	}
	n, _ := strconv.Atoi(f[0])
	return n
}

func readKVRaw(path string) map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

func procCmdline(pid int, comm string) string {
	b, err := os.ReadFile(fmt.Sprintf("%s/%d/cmdline", procRoot, pid))
	if err != nil || len(b) == 0 {
		return "[" + comm + "]"
	}
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
}

// commandIDFor maps a process to the exec command that started it: the process itself,
// its process group or session leader, or any ancestor.
func commandIDFor(st procStat, stats map[int]procStat, tracked map[int]string) *string {
	for _, k := range []int{st.PID, st.PGRP, st.Session} {
		if id, ok := tracked[k]; ok {
			return &id
		}
	}
	cur := st
	for i := 0; i < 64 && cur.PPID > 1; i++ {
		if id, ok := tracked[cur.PPID]; ok {
			return &id
		}
		next, ok := stats[cur.PPID]
		if !ok {
			break
		}
		cur = next
	}
	return nil
}

func (s *Server) handlePS(w http.ResponseWriter, r *http.Request) {
	sample := func() map[int]procStat {
		m := map[int]procStat{}
		for _, pid := range listPIDs() {
			if st, err := readProcStat(pid); err == nil {
				m[pid] = st
			}
		}
		return m
	}
	first := sample()
	const window = 250 * time.Millisecond
	time.Sleep(window)
	now := time.Now().UTC()
	second := sample()
	tracked := s.procs.running()
	boot := bootTime()
	page := int64(os.Getpagesize())
	out := make([]api.Process, 0, len(second))
	for pid, st := range second {
		cpu := 0.0
		if a, ok := first[pid]; ok && a.StartTicks == st.StartTicks {
			d := float64((st.UTime + st.STime) - (a.UTime + a.STime))
			cpu = d / clkTck / window.Seconds() * 100
		}
		out = append(out, api.Process{
			PID: pid, ParentPID: st.PPID, User: uidName(procUID(pid)),
			CPUPercent: round1(cpu), MemoryMB: round1(float64(st.RSSPages*page) / (1 << 20)),
			StartedAt: boot.Add(time.Duration(st.StartTicks) * time.Second / clkTck).UTC().Truncate(time.Second),
			Command:   procCmdline(pid, st.Comm), CommandID: commandIDFor(st, second, tracked),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	writeJSON(w, http.StatusOK, api.ProcessList{Envelope: okEnv("process.list"), Live: true, SampledAt: &now, Total: len(out), Processes: out})
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

// ---------- /v1/metrics ----------

type cpuSampler struct {
	mu        sync.Mutex
	idle, tot uint64
	at        time.Time
}

func readCPU() (idle, total uint64, ok bool) {
	b, err := os.ReadFile(procRoot + "/stat")
	if err != nil {
		return 0, 0, false
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 5 || f[0] != "cpu" {
		return 0, 0, false
	}
	for i, v := range f[1:] {
		n, _ := strconv.ParseUint(v, 10, 64)
		if i == 7 || i == 8 { // guest time is already in user/nice
			continue
		}
		total += n
		if i == 3 || i == 4 { // idle + iowait
			idle += n
		}
	}
	return idle, total, true
}

// percent returns CPU use since the previous call (sampling 200 ms when that is stale).
func (c *cpuSampler) percent() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || time.Since(c.at) > 30*time.Second {
		i, t, ok := readCPU()
		if !ok {
			return 0
		}
		c.idle, c.tot = i, t
		time.Sleep(200 * time.Millisecond)
	}
	i, t, ok := readCPU()
	if !ok {
		return 0
	}
	di, dt := i-c.idle, t-c.tot
	c.idle, c.tot, c.at = i, t, time.Now()
	if dt == 0 {
		return 0
	}
	return round1(100 * float64(dt-di) / float64(dt))
}

func netBytes() (rx, tx uint64) {
	b, err := os.ReadFile(procRoot + "/net/dev")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "lo" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64)
		t, _ := strconv.ParseUint(f[8], 10, 64)
		rx += r
		tx += t
	}
	return rx, tx
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	m := agentapi.Metrics{CPUPercent: s.metrics.percent(), UptimeSeconds: uptimeSeconds()}
	if b, err := os.ReadFile(procRoot + "/loadavg"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			m.LoadAvg1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	mi := readKV(procRoot + "/meminfo")
	m.MemTotalMB = round1(float64(mi["MemTotal"]) / 1024)
	m.MemUsedMB = round1(float64(mi["MemTotal"]-mi["MemAvailable"]) / 1024)
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) == nil {
		bs := float64(st.Bsize)
		m.DiskTotalGB = round1(float64(st.Blocks) * bs / (1 << 30))
		m.DiskUsedGB = round1(float64(st.Blocks-st.Bfree) * bs / (1 << 30))
	}
	m.NetRxBytes, m.NetTxBytes = netBytes()
	m.Processes = len(listPIDs())
	writeJSON(w, http.StatusOK, m)
}

// ---------- /v1/sync, /v1/shutdown ----------

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	syscall.Sync()
	writeJSON(w, http.StatusOK, api.SimpleResponse{Envelope: okEnv("sync.done"), Success: true})
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, api.SimpleResponse{Envelope: okEnv("shutdown.started"), Success: true})
	if s.cfg.NoPower {
		return
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		syscall.Sync()
		if err := runQuiet("systemctl", "poweroff"); err != nil {
			_ = runQuiet("poweroff", "-f")
		}
	}()
}

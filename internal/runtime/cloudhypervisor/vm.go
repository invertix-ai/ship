package cloudhypervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/VishiATChoudhary/ship/internal/netpol"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// vmState is persisted as state.json in the sandbox directory.
type vmState struct {
	SandboxID string            `json:"sandboxId"`
	PID       int               `json:"pid"` // 0 when no hypervisor runs
	StartedAt time.Time         `json:"startedAt"`
	Size      runtime.Size      `json:"size"`
	CID       uint32            `json:"cid"`
	Hostname  string            `json:"hostname"`
	Labels    map[string]string `json:"labels,omitempty"`
	Policy    api.NetworkPolicy `json:"policy"`
	// Lease is kept after Destroy so the next Start gets the same addresses and ports.
	Lease *netpol.Lease `json:"lease,omitempty"`
	// Attached is true while the lease is registered with netpol (TAP exists).
	Attached bool `json:"attached"`
	// Affinity pins vCPU i to host threads Affinity[i] (Config.DedicatedCores).
	Affinity [][]int `json:"affinity,omitempty"`
}

type vm struct {
	st     vmState
	dir    string
	api    *chAPI
	exited chan struct{} // closed when a process launched by this shipd exits; nil when recovered
}

func (v *vm) path(name string) string { return filepath.Join(v.dir, name) }

func (v *vm) save() error {
	b, err := json.MarshalIndent(v.st, "", "  ")
	if err != nil {
		return err
	}
	tmp := v.path("state.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.path("state.json"))
}

func loadState(dir string) (vmState, error) {
	var st vmState
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(b, &st)
	return st, err
}

// alive reports whether the hypervisor process of v runs.
func (v *vm) alive() bool {
	if v.st.PID <= 0 {
		return false
	}
	if v.exited != nil {
		select {
		case <-v.exited:
			return false
		default:
			return true
		}
	}
	return processMatches(v.st.PID, v.path("api.sock"))
}

// processMatches checks that pid is a cloud-hypervisor started for this api socket (pids
// are reused, so a bare kill(pid, 0) is not enough after a host or shipd restart).
func processMatches(pid int, apiSock string) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return false
	}
	return bytes.Contains(b, []byte(apiSock))
}

// buildArgs renders the cloud-hypervisor command line.
func buildArgs(c Config, v *vm, disk string, blockDev, nested bool) []string {
	cpus := fmt.Sprintf("boot=%d", max(v.st.Size.VCPU, 1))
	if nested {
		cpus += ",nested=on"
	}
	if len(v.st.Affinity) > 0 {
		cpus += "," + affinityArg(v.st.Affinity)
	}
	root := "path=" + disk + ",image_type=raw"
	if q := max(v.st.Size.VCPU, 1); q > 1 {
		// One virtio-blk queue per vCPU: parallel I/O (npm, builds) does not serialize on
		// one queue.
		root += fmt.Sprintf(",num_queues=%d,queue_size=256", min(q, 8))
	}
	if blockDev {
		// O_DIRECT: writes bypass the host page cache, so a zfs snapshot taken while the
		// VM runs contains everything the guest wrote.
		root += ",direct=on"
	}
	mem := fmt.Sprintf("size=%dM", max(v.st.Size.MemoryMB, 256))
	if !c.DisableKSM {
		mem += ",mergeable=on"
	}
	args := []string{
		"--api-socket", "path=" + v.path("api.sock"),
		"--cpus", cpus,
		"--memory", mem,
		"--firmware", c.Firmware,
		"--disk", root, "path=" + v.path("config.img") + ",image_type=raw,readonly=on",
		"--vsock", fmt.Sprintf("cid=%d,socket=%s", v.st.CID, v.path("vsock.sock")),
		"--serial", "file=" + v.path("serial.log"),
		"--console", "off",
		"--rng", "src=/dev/urandom",
	}
	if !c.DisableBalloon {
		args = append(args, "--balloon", "size=0,deflate_on_oom=on,free_page_reporting=on")
	}
	if l := v.st.Lease; l != nil {
		netArg := fmt.Sprintf("tap=%s,mac=%s", l.TAP, l.MAC)
		if !c.DisableNetOffload {
			netArg += ",offload_tso=on,offload_ufo=on,offload_csum=on"
		}
		args = append(args, "--net", netArg)
	}
	return args
}

// launch starts the hypervisor and waits until its API answers.
func (d *Driver) launch(ctx context.Context, v *vm, disk string, blockDev bool) error {
	return d.launchArgs(ctx, v, buildArgs(d.cfg, v, disk, blockDev, d.nested))
}

// launchArgs starts the hypervisor with args and waits until its API answers.
func (d *Driver) launchArgs(ctx context.Context, v *vm, args []string) error {
	for _, f := range []string{"api.sock", "vsock.sock"} {
		os.Remove(v.path(f))
	}
	logf, err := os.OpenFile(v.path("ch.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_ = os.Truncate(v.path("serial.log"), 0)
	cmd := exec.Command(d.cfg.Binary, args...)
	cmd.Dir = v.dir
	cmd.Stdout, cmd.Stderr = logf, logf
	// Own process group: signals to shipd (Ctrl-C, systemd stop with KillMode=process)
	// do not reach the VMs, which survive a shipd restart and are recovered.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logf.Close()
		return fmt.Errorf("start cloud-hypervisor: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		logf.Close()
		close(exited)
	}()
	v.exited = exited
	v.st.PID = cmd.Process.Pid
	v.st.StartedAt = time.Now().UTC()
	v.api = newCHAPI(v.path("api.sock"))

	deadline := time.Now().Add(15 * time.Second)
	for {
		select {
		case <-exited:
			v.st.PID = 0
			return fmt.Errorf("cloud-hypervisor exited during start: %s", tailFile(v.path("ch.log"), 2000))
		default:
		}
		pctx, cancel := context.WithTimeout(ctx, time.Second)
		err := v.api.ping(pctx)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			d.kill(v)
			return fmt.Errorf("cloud-hypervisor API did not come up: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// stop shuts the VM down: ACPI power button with a grace period for a running guest,
// then vmm.shutdown, then SIGKILL. A paused guest is not resumed (its disk was synced
// and snapshotted by the caller); it is shut down directly.
func (d *Driver) stop(ctx context.Context, v *vm, graceful bool) {
	if !v.alive() {
		v.st.PID = 0
		return
	}
	if graceful {
		st, _ := v.api.state(ctx)
		if st == "Running" && v.api.powerButton(ctx) == nil {
			if d.waitExit(v, time.Duration(d.cfg.ShutdownTimeoutSeconds)*time.Second) {
				v.st.PID = 0
				return
			}
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = v.api.vmmShutdown(sctx)
	cancel()
	if !d.waitExit(v, 3*time.Second) {
		d.kill(v)
	}
	v.st.PID = 0
}

func (d *Driver) kill(v *vm) {
	if v.st.PID > 0 && v.alive() {
		_ = syscall.Kill(v.st.PID, syscall.SIGKILL)
		d.waitExit(v, 5*time.Second)
	}
}

func (d *Driver) waitExit(v *vm, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !v.alive() {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return !v.alive()
}

// machineState maps the hypervisor state to runtime states.
func (d *Driver) machineState(ctx context.Context, v *vm) string {
	if !v.alive() {
		return "stopped"
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := v.api.state(cctx)
	switch {
	case err != nil:
		return "running" // API busy; the process is alive
	case st == "Paused":
		return "paused"
	case st == "Running":
		return "running"
	default:
		return "stopped"
	}
}

func tailFile(path string, n int64) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if int64(len(b)) > n {
		b = b[int64(len(b))-n:]
	}
	return strings.TrimSpace(string(b))
}

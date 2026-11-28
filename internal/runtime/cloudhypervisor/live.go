package cloudhypervisor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/agentclient"
	"github.com/VishiATChoudhary/ship/internal/netpol"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/storage"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// Live fork.
//
// CaptureLive pauses the source VM, writes its memory and device state with vm.snapshot
// into a directory under LiveDir (tmpfs by default), snapshots the disk while still
// paused (so memory and disk match), and resumes it. The source is paused for about as long
// as writing its memory takes (about 2 s for 8 GB on tmpfs). Zero pages (memory the guest
// never used or returned through free page reporting) are then punched out of the file.
//
// Start with Source.Live clones the disk, attaches a new TAP, rewrites the paths in the
// captured config.json and restores with memory_restore_mode=copyonwrite: guest memory is
// mapped privately from the capture, so copies share every page they have not written
// and are running in about half a second. KSM is off for restored copies (Cloud
// Hypervisor does not combine it with copy-on-write restore); the shared mapping does the
// same job for them.
//
// The copy wakes up as the source (token, hostname, address, clock, random state). It is
// reached over its own vsock socket with the source token and POST /v1/reidentify gives it
// its own before Start returns.

const liveMetaFile = "ship-live.json"

// errLiveUnsupported: the guest agent has no /v1/reidentify; Start boots from the disk.
var errLiveUnsupported = errors.New("cloudhypervisor: guest agent cannot be re-identified")

type liveMeta struct {
	SandboxID string                `json:"sandboxId"`
	Token     string                `json:"token"`
	Disk      runtime.SnapshotRef   `json:"disk"`
	Size      runtime.Size          `json:"size"`
	CreatedAt time.Time             `json:"createdAt"`
	Network   agentapi.GuestNetwork `json:"network"`
}

func (d *Driver) liveDir(id string) string { return filepath.Join(d.cfg.LiveDir, id) }

// CaptureLive implements runtime.LiveForker.
func (d *Driver) CaptureLive(ctx context.Context, id string) (runtime.LiveImage, error) {
	v, err := d.running(id)
	if err != nil {
		return runtime.LiveImage{}, err
	}
	if free := memAvailableMB(); free > 0 && free < v.st.Size.MemoryMB+d.cfg.ReserveMemoryMB {
		return runtime.LiveImage{}, fmt.Errorf("%w: not enough free memory to capture %d MB", runtime.ErrNoCapacity, v.st.Size.MemoryMB)
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	imgID := "live-" + id + "-" + hex.EncodeToString(b)
	dir := d.liveDir(imgID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return runtime.LiveImage{}, err
	}
	fail := func(err error) (runtime.LiveImage, error) {
		os.RemoveAll(dir)
		return runtime.LiveImage{}, err
	}

	wasPaused := d.machineState(ctx, v) == "paused"
	if !wasPaused {
		if err := v.api.pause(ctx); err != nil {
			return fail(fmt.Errorf("pause: %w", err))
		}
	}
	t0 := time.Now()
	snapErr := v.api.snapshot(ctx, dir)
	var ref runtime.SnapshotRef
	if snapErr == nil {
		ref, snapErr = d.Snapshot(ctx, id, storage.KindAuto)
	}
	if !wasPaused {
		if err := v.api.resume(context.WithoutCancel(ctx)); err != nil {
			d.log.Error("cloudhypervisor: resume after live capture", "sandbox", id, "err", err)
		}
	}
	paused := time.Since(t0)
	if snapErr != nil {
		return fail(fmt.Errorf("live capture: %w", snapErr))
	}
	meta := liveMeta{SandboxID: id, Token: v.readToken(), Disk: ref, Size: v.st.Size, CreatedAt: time.Now().UTC()}
	mb, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, liveMetaFile), mb, 0o600); err != nil {
		return fail(err)
	}
	// Drop zero pages. Safe while copies map the file: punched ranges read as zeros, which
	// is what they contained.
	go func() {
		_ = exec.Command("fallocate", "--dig-holes", filepath.Join(dir, "memory-ranges")).Run()
	}()
	d.log.Info("cloudhypervisor: live capture", "sandbox", id, "image", imgID, "paused", paused.Round(time.Millisecond))
	return runtime.LiveImage{ID: imgID, Snapshot: ref}, nil
}

// ReleaseLive implements runtime.LiveForker. Running copies keep their mappings.
func (d *Driver) ReleaseLive(_ context.Context, img runtime.LiveImage) error {
	if img.ID == "" || filepath.Base(img.ID) != img.ID {
		return runtime.ErrNotFound
	}
	return os.RemoveAll(d.liveDir(img.ID))
}

func (d *Driver) readLive(imgID string) (liveMeta, bool) {
	var m liveMeta
	if imgID == "" || filepath.Base(imgID) != imgID {
		return m, false
	}
	b, err := os.ReadFile(filepath.Join(d.liveDir(imgID), liveMetaFile))
	if err != nil || json.Unmarshal(b, &m) != nil {
		return m, false
	}
	return m, true
}

// startLive restores a copy of a live capture as sandbox v (disk already prepared, lease
// attached) and re-identifies it.
func (d *Driver) startLive(ctx context.Context, v *vm, imgID string, meta liveMeta, token string) error {
	src := d.liveDir(imgID)
	rdir := filepath.Join(src, v.st.SandboxID)
	if err := os.MkdirAll(rdir, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(rdir) // the hypervisor keeps its mappings
	for _, f := range []string{"memory-ranges", "state.json"} {
		if err := os.Link(filepath.Join(src, f), filepath.Join(rdir, f)); err != nil {
			return err
		}
	}
	raw, err := os.ReadFile(filepath.Join(src, "config.json"))
	if err != nil {
		return err
	}
	_, isZFS := d.disks.(*storage.ZFS)
	cfg, err := rewriteLiveConfig(raw, liveTargets{
		Disk: d.disks.DevicePath(v.st.SandboxID), ConfigImg: v.path("config.img"), TAP: v.st.Lease.TAP,
		Serial: v.path("serial.log"), Vsock: v.path("vsock.sock"), Direct: isZFS, Affinity: v.st.Affinity,
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rdir, "config.json"), cfg, 0o600); err != nil {
		return err
	}
	// The config disk and token file are for later cold boots (Restart) of this copy.
	gc := GuestConfig{SandboxID: v.st.SandboxID, Token: token, Hostname: v.st.Hostname}
	gn := netpol.GuestNetworkFor(*v.st.Lease, d.net.Config().MTU)
	gc.Network = gn
	if err := buildConfigDisk(ctx, d.run, v.path("config.img"), gc); err != nil {
		return fmt.Errorf("cloudhypervisor: config disk: %w", err)
	}
	if err := os.WriteFile(v.path("agent-token"), []byte(token), 0o600); err != nil {
		return err
	}
	tPrep := time.Now()
	args := []string{"--api-socket", "path=" + v.path("api.sock"),
		"--restore", "source_url=file://" + rdir + ",memory_restore_mode=copyonwrite,resume=true"}
	if err := d.launchArgs(ctx, v, args); err != nil {
		return err
	}
	tRestore := time.Now()
	// Re-identify through the copy's own vsock socket with the source token.
	cl := agentclient.New(func(ctx context.Context) (net.Conn, error) {
		return dialVsock(ctx, v.path("vsock.sock"), agentapi.VsockPort)
	}, meta.Token)
	entropy := make([]byte, 64)
	_, _ = rand.Read(entropy)
	req := agentapi.ReidentifyRequest{Token: token, SandboxID: v.st.SandboxID, Hostname: v.st.Hostname,
		Network: gn, NetworkdUnit: NetworkdUnit(gn), Entropy: entropy, NewHostKeys: true}
	deadline := time.Now().Add(20 * time.Second)
	attempts := 0
	var firstErr error
	for {
		attempts++
		req.UnixNano = time.Now().UnixNano()
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := cl.Reidentify(rctx, req)
		cancel()
		if err == nil {
			if !res.OK {
				d.log.Warn("cloudhypervisor: reidentify", "sandbox", v.st.SandboxID, "errors", res.Errors)
			}
			d.log.Info("cloudhypervisor: live restore", "sandbox", v.st.SandboxID, "restore", tRestore.Sub(tPrep).Round(time.Millisecond),
				"reidentify", time.Since(tRestore).Round(time.Millisecond), "guest", strings.Join(res.Timings, " "), "attempts", attempts, "firstErr", firstErr)
			break
		}
		if agentclient.IsNotFound(err) {
			// The guest agent predates live fork: drop the copy and boot normally.
			d.kill(v)
			return errLiveUnsupported
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			d.kill(v)
			return fmt.Errorf("re-identify live copy: %w", err)
		}
		if firstErr == nil {
			firstErr = err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return v.save()
}

type liveTargets struct {
	Disk, ConfigImg, TAP, Serial, Vsock string
	Direct                              bool
	Affinity                            [][]int // nil: not pinned
}

// rewriteLiveConfig points a captured config.json at the copy's disk, config disk, TAP,
// serial log and vsock socket, and turns off mergeable memory (required for
// copy-on-write restore). Unknown fields are kept as they are.
func rewriteLiveConfig(raw []byte, t liveTargets) ([]byte, error) {
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("live config: %w", err)
	}
	disks, _ := c["disks"].([]any)
	if len(disks) < 2 {
		return nil, errors.New("live config: expected root and config disks")
	}
	if d0, ok := disks[0].(map[string]any); ok {
		d0["path"] = t.Disk
		d0["direct"] = t.Direct
	}
	if d1, ok := disks[1].(map[string]any); ok {
		d1["path"] = t.ConfigImg
	}
	if nets, _ := c["net"].([]any); len(nets) > 0 {
		if n0, ok := nets[0].(map[string]any); ok {
			n0["tap"] = t.TAP
		}
	}
	if s, ok := c["serial"].(map[string]any); ok && s["mode"] == "File" {
		s["file"] = t.Serial
	}
	if vs, ok := c["vsock"].(map[string]any); ok {
		vs["socket"] = t.Vsock
	}
	if m, ok := c["memory"].(map[string]any); ok {
		m["mergeable"] = false
	}
	if cpus, ok := c["cpus"].(map[string]any); ok {
		// The capture keeps the source's pinning; the copy gets its own (or none).
		if len(t.Affinity) == 0 {
			cpus["affinity"] = nil
		} else {
			aff := make([]any, len(t.Affinity))
			for i, th := range t.Affinity {
				aff[i] = map[string]any{"vcpu": i, "host_cpus": th}
			}
			cpus["affinity"] = aff
		}
	}
	return json.Marshal(c)
}

// memAvailableMB reads MemAvailable from /proc/meminfo (0 when unknown).
func memAvailableMB() int {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "MemAvailable:" {
			kb, _ := strconv.Atoi(f[1])
			return kb / 1024
		}
	}
	return 0
}

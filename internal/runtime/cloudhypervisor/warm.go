package cloudhypervisor

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/internal/agentclient"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Warm templates.
//
// A cold boot (firmware, kernel, systemd, the guest agent) takes about 8 to 10 seconds in
// a nested VM. A warm template is a hidden machine booted once per image and size, left to
// settle, and captured live (memory, devices and a disk snapshot) under LiveDir. A sandbox
// created from that image and size is then a copy of the capture: its disk is a ZFS clone
// of the template snapshot and its memory is mapped copy-on-write from the capture, so all
// copies share the template's pages (the guest kernel, systemd, page cache) until they
// write them. The copy is re-identified (token, id, hostname, network, machine-id, SSH host
// keys, clock, random state) before Start returns, exactly like a live fork.
//
// Templates are built in the background on Prewarm (shipd calls it for the default type at
// start) and lazily after the first cold boot of a new image and size. They are rebuilt
// when the image changes (its ZFS snapshot guid is part of the key) and after a host
// reboot (LiveDir is tmpfs).

const warmPrefix = "tpl-"

// imageVersioner is implemented by storage backends that can tell when an image changed.
type imageVersioner interface {
	ImageVersion(ctx context.Context, image string) (string, error)
}

type warmPool struct {
	mu       sync.Mutex
	ready    map[string]string // template id -> live image id
	building map[string]bool
}

func isTemplate(id string) bool { return strings.HasPrefix(id, warmPrefix) }

// warmID names the template of image (at version) and size.
func warmID(image, version string, s runtime.Size) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%d", image, version, s.VCPU, s.MemoryMB, s.DiskGB)))
	return warmPrefix + hex.EncodeToString(h[:6])
}

func (d *Driver) warmEnabled() bool {
	if d.cfg.DisableWarm {
		return false
	}
	_, ok := d.disks.(imageVersioner)
	return ok
}

func (d *Driver) warmKey(ctx context.Context, image string, s runtime.Size) (string, bool) {
	if image == "" {
		image = d.cfg.DefaultImage
	}
	iv, ok := d.disks.(imageVersioner)
	if !ok {
		return "", false
	}
	ver, err := iv.ImageVersion(ctx, image)
	if err != nil || ver == "" {
		return "", false
	}
	return warmID(image, ver, s), true
}

// warmImage returns the ready live image of the template for image and size.
func (d *Driver) warmImage(ctx context.Context, image string, s runtime.Size) (string, liveMeta, bool) {
	if !d.warmEnabled() {
		return "", liveMeta{}, false
	}
	tid, ok := d.warmKey(ctx, image, s)
	if !ok {
		return "", liveMeta{}, false
	}
	d.warm.mu.Lock()
	imgID := d.warm.ready[tid]
	d.warm.mu.Unlock()
	if imgID == "" {
		return "", liveMeta{}, false
	}
	meta, ok := d.readLive(imgID)
	if !ok || meta.Size.VCPU != s.VCPU || meta.Size.MemoryMB != s.MemoryMB {
		d.warm.mu.Lock()
		delete(d.warm.ready, tid)
		d.warm.mu.Unlock()
		return "", liveMeta{}, false
	}
	if ok, _ := d.disks.Exists(ctx, tid); !ok {
		return "", liveMeta{}, false
	}
	return imgID, meta, true
}

// Prewarm implements runtime.Prewarmer: build the template of image and size in the
// background unless it is ready or building.
func (d *Driver) Prewarm(_ context.Context, image string, s runtime.Size) {
	if !d.warmEnabled() || s.VCPU <= 0 || s.MemoryMB <= 0 {
		return
	}
	if image == "" {
		image = d.cfg.DefaultImage
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		tid, ok := d.warmKey(ctx, image, s)
		if !ok {
			return
		}
		d.warm.mu.Lock()
		if d.warm.ready[tid] != "" || d.warm.building[tid] {
			d.warm.mu.Unlock()
			return
		}
		d.warm.building[tid] = true
		d.warm.mu.Unlock()
		defer func() {
			d.warm.mu.Lock()
			delete(d.warm.building, tid)
			d.warm.mu.Unlock()
		}()
		d.dropStaleTemplates(ctx) // frees tmpfs memory before the capture
		t0 := time.Now()
		imgID, err := d.buildWarm(ctx, tid, image, s)
		if err != nil {
			d.log.Warn("cloudhypervisor: warm template", "template", tid, "image", image, "size", s.Name, "err", err)
			return
		}
		d.warm.mu.Lock()
		d.warm.ready[tid] = imgID
		d.warm.mu.Unlock()
		d.log.Info("cloudhypervisor: warm template ready", "template", tid, "image", image, "size", s.Name, "took", time.Since(t0).Round(time.Millisecond))
		d.dropStaleTemplates(context.Background())
	}()
}

// buildWarm boots the template, lets it settle, captures it live and stops it. The
// template disk and its snapshot stay; copies are clones of that snapshot.
func (d *Driver) buildWarm(ctx context.Context, tid, image string, s runtime.Size) (string, error) {
	if err := d.DeleteDisk(ctx, tid); err != nil {
		return "", fmt.Errorf("clear old template: %w", err)
	}
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	token := hex.EncodeToString(b)
	_, err := d.Start(ctx, runtime.MachineSpec{SandboxID: tid, Size: s, Source: runtime.Source{Image: image},
		AgentToken: token, Hostname: "ship-warm", Labels: map[string]string{"ship.warm": image}})
	if err != nil {
		return "", fmt.Errorf("boot: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = d.DeleteDisk(context.Background(), tid)
		}
	}()
	v := d.get(tid)
	cl := agentclient.New(func(ctx context.Context) (net.Conn, error) {
		return dialVsock(ctx, v.path("vsock.sock"), agentapi.VsockPort)
	}, token)
	defer cl.Close()
	wctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := cl.WaitReady(wctx, 100*time.Millisecond); err != nil {
		return "", fmt.Errorf("agent: %w", err)
	}
	// Let boot finish (timers, first-boot units), then pull what agents run first into the
	// page cache so every copy starts with it warm.
	_, _ = cl.Exec(wctx, api.CommandRequest{User: "root", TimeoutSeconds: 90, Command: warmSettleScript})
	img, err := d.CaptureLive(ctx, tid)
	if err != nil {
		return "", fmt.Errorf("capture: %w", err)
	}
	if err := d.Destroy(ctx, tid); err != nil {
		d.log.Warn("cloudhypervisor: stop warm template", "template", tid, "err", err)
	}
	if err := writeWarmIndex(d.liveDir(img.ID), tid); err != nil {
		return "", err
	}
	ok = true
	return img.ID, nil
}

// warmSettleScript runs in the template before capture.
const warmSettleScript = `systemctl is-system-running --wait >/dev/null 2>&1 || true
for b in python3 node npm npx git curl uv pip3 bash; do command -v $b >/dev/null 2>&1 && timeout 20 $b --version >/dev/null 2>&1; done
timeout 20 python3 -c 'import json,ssl,sqlite3,urllib.request,multiprocessing,venv' >/dev/null 2>&1
sync`

const warmIndexFile = "ship-warm"

func writeWarmIndex(dir, tid string) error {
	return os.WriteFile(filepath.Join(dir, warmIndexFile), []byte(tid), 0o600)
}

// loadWarm finds templates captured before a shipd restart.
func (d *Driver) loadWarm(ctx context.Context) {
	ents, _ := os.ReadDir(d.cfg.LiveDir)
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(d.cfg.LiveDir, e.Name(), warmIndexFile))
		if err != nil {
			continue
		}
		tid := strings.TrimSpace(string(b))
		if _, ok := d.readLive(e.Name()); !ok || !isTemplate(tid) {
			continue
		}
		if ok, _ := d.disks.Exists(ctx, tid); !ok {
			_ = os.RemoveAll(filepath.Join(d.cfg.LiveDir, e.Name()))
			continue
		}
		d.warm.mu.Lock()
		if old := d.warm.ready[tid]; old != "" && old != e.Name() {
			_ = os.RemoveAll(d.liveDir(old))
		}
		d.warm.ready[tid] = e.Name()
		d.warm.mu.Unlock()
		d.log.Info("cloudhypervisor: warm template recovered", "template", tid, "image", e.Name())
	}
	d.dropStaleTemplates(ctx)
}

// templateCurrent reports whether template tid belongs to the current version of its
// image (templates are labelled with their image when booted).
func (d *Driver) templateCurrent(ctx context.Context, tid string) bool {
	v := d.get(tid)
	if v == nil || v.st.Labels["ship.warm"] == "" {
		return false
	}
	k, ok := d.warmKey(ctx, v.st.Labels["ship.warm"], v.st.Size)
	return ok && k == tid
}

// dropStaleTemplates removes templates whose image changed: their captures (tmpfs memory)
// at once, their disks to trash while sandboxes still clone them.
func (d *Driver) dropStaleTemplates(ctx context.Context) {
	ents, _ := os.ReadDir(d.cfg.StateDir)
	for _, e := range ents {
		tid := e.Name()
		if !isTemplate(tid) || d.templateCurrent(ctx, tid) {
			continue
		}
		d.warm.mu.Lock()
		building := d.warm.building[tid]
		imgID := d.warm.ready[tid]
		if !building {
			delete(d.warm.ready, tid)
		}
		d.warm.mu.Unlock()
		if building {
			continue
		}
		if v := d.get(tid); v != nil && v.alive() {
			continue
		}
		d.log.Info("cloudhypervisor: dropping stale warm template", "template", tid)
		if imgID != "" {
			_ = os.RemoveAll(d.liveDir(imgID))
		}
		_ = d.DeleteDisk(ctx, tid)
	}
	// Captures whose template is gone.
	live, _ := os.ReadDir(d.cfg.LiveDir)
	for _, e := range live {
		b, err := os.ReadFile(filepath.Join(d.cfg.LiveDir, e.Name(), warmIndexFile))
		if err != nil {
			continue
		}
		tid := strings.TrimSpace(string(b))
		d.warm.mu.Lock()
		keep := d.warm.ready[tid] == e.Name()
		d.warm.mu.Unlock()
		if !keep {
			_ = os.RemoveAll(filepath.Join(d.cfg.LiveDir, e.Name()))
		}
	}
}

// dropWarm forgets a template capture that failed to start.
func (d *Driver) dropWarm(imgID string) {
	d.warm.mu.Lock()
	for k, v := range d.warm.ready {
		if v == imgID {
			delete(d.warm.ready, k)
		}
	}
	d.warm.mu.Unlock()
	_ = os.RemoveAll(d.liveDir(imgID))
}

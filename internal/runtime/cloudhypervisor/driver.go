package cloudhypervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/internal/netpol"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/storage"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// cmdRunner runs host commands (mkfs.ext4). storage.ExecRunner satisfies it.
type cmdRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Driver implements runtime.Driver with Cloud Hypervisor.
type Driver struct {
	cfg    Config
	disks  storage.Backend
	net    *netpol.Manager
	run    cmdRunner
	log    *slog.Logger
	nested bool
	host   hostInfo

	mu  sync.Mutex
	vms map[string]*vm

	browse *browseCache
	warm   warmPool

	cores  []hostCore // physical cores (DedicatedCores)
	coreMu sync.Mutex
}

var _ runtime.Driver = (*Driver)(nil)

// Options inject dependencies (tests, or shipd sharing a logger).
type Options struct {
	Logger  *slog.Logger
	Storage storage.Backend // default: from Config.Storage
	Network *netpol.Manager // default: netpol.New(Config.Network)
	Runner  cmdRunner
}

// New creates the driver, prepares storage and host networking, and recovers machines
// that survived a shipd restart.
func New(ctx context.Context, cfg Config, opt Options) (*Driver, error) {
	cfg.defaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	d := &Driver{cfg: cfg, log: opt.Logger, run: opt.Runner, vms: map[string]*vm{}, host: readHostInfo(),
		warm: warmPool{ready: map[string]string{}, building: map[string]bool{}}}
	if d.log == nil {
		d.log = slog.Default()
	}
	if d.run == nil {
		d.run = storage.ExecRunner{}
	}
	for _, p := range []string{cfg.Binary, cfg.Firmware, "/dev/kvm"} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("cloudhypervisor: %w", err)
		}
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	switch cfg.Nested {
	case "on":
		d.nested = true
	case "auto":
		d.nested = goruntime.GOARCH == "amd64" && nestedSupported()
	}

	if !cfg.DisableKSM {
		enableKSM(d.log)
	}
	if cfg.DedicatedCores {
		d.cores = readCores("/sys/devices/system/cpu")
		if len(d.cores) == 0 {
			return nil, errors.New("cloudhypervisor: dedicatedCores: cannot read the CPU topology")
		}
	}

	d.disks = opt.Storage
	if d.disks == nil {
		switch cfg.Storage {
		case "zfs":
			z := storage.NewZFS(cfg.ZFSDataset, nil)
			if err := z.Init(ctx); err != nil {
				return nil, fmt.Errorf("cloudhypervisor: zfs init: %w", err)
			}
			d.disks = z
		case "reflink":
			f := storage.NewReflink(cfg.ReflinkDir, nil)
			if err := f.Init(ctx); err != nil {
				return nil, err
			}
			d.disks = f
		}
	}
	d.net = opt.Network
	if d.net == nil {
		m, err := netpol.New(cfg.Network, nil)
		if err != nil {
			return nil, err
		}
		d.net = m
	}
	if err := d.net.Init(ctx); err != nil {
		return nil, fmt.Errorf("cloudhypervisor: network init: %w", err)
	}
	if d.cfg.PublicHost == "" {
		d.cfg.PublicHost = uplinkIPv4(d.net.Config().Uplink)
	}
	if err := d.recover(ctx); err != nil {
		return nil, err
	}
	d.browse = newBrowseCache(d.disks)
	if d.warmEnabled() {
		d.loadWarm(ctx)
	}
	return d, nil
}

// Close releases browse mounts and stops the DNS proxy. Running VMs keep running.
func (d *Driver) Close() error {
	d.browse.closeAll()
	return d.net.Close()
}

// recover re-attaches to hypervisors that still run (shipd restart) and forgets dead ones.
func (d *Driver) recover(ctx context.Context) error {
	ents, err := os.ReadDir(d.cfg.StateDir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() || !storage.ValidName(e.Name()) {
			continue
		}
		dir := filepath.Join(d.cfg.StateDir, e.Name())
		st, err := loadState(dir)
		if err != nil || st.SandboxID != e.Name() {
			continue
		}
		v := &vm{st: st, dir: dir, api: newCHAPI(filepath.Join(dir, "api.sock"))}
		if v.alive() && st.Lease != nil {
			if err := d.net.Restore(ctx, *st.Lease); err != nil {
				d.log.Error("cloudhypervisor: restore network", "sandbox", st.SandboxID, "err", err)
			}
			v.st.Attached = true
			d.log.Info("cloudhypervisor: recovered running machine", "sandbox", st.SandboxID, "pid", st.PID)
		} else {
			if v.st.Attached && st.Lease != nil {
				// The VM died while shipd was down: drop its stale TAP.
				_ = d.net.Restore(ctx, *st.Lease)
				_ = d.net.Detach(ctx, st.SandboxID)
			}
			v.st.PID, v.st.Attached = 0, false
			_ = v.save()
		}
		d.vms[st.SandboxID] = v
	}
	return d.net.Apply(ctx)
}

func (d *Driver) Name() string { return "cloudhypervisor" }

func (d *Driver) Capabilities() runtime.Capabilities {
	return runtime.Capabilities{
		MemoryKeep:        true,
		NestedVirt:        d.nested,
		NetworkPolicy:     "enforced",
		DomainAllow:       true,
		PublicIPv6:        d.net.Config().IPv6Prefix != "",
		RawPorts:          true,
		PeriodicSnapshots: true,
	}
}

func (d *Driver) Capacity(ctx context.Context) (runtime.Capacity, error) {
	total, free, err := d.disks.Usage(ctx)
	if err != nil {
		return runtime.Capacity{}, err
	}
	c := computeCapacity(d.host, d.cfg, d.usedSizes(), total, free)
	if d.cfg.DedicatedCores {
		c.FreeVCPU = min(c.FreeVCPU, freeCores(d.cores, d.cfg.ReserveVCPU, d.usedThreads("")))
	}
	return c, nil
}

func (d *Driver) usedSizes() []runtime.Size {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []runtime.Size
	for _, v := range d.vms {
		if v.alive() {
			out = append(out, v.st.Size)
		}
	}
	return out
}

func (d *Driver) get(id string) *vm {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.vms[id]
}

func (d *Driver) getOrCreate(id string) (*vm, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.vms[id]; ok {
		return v, nil
	}
	dir := filepath.Join(d.cfg.StateDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	v := &vm{st: vmState{SandboxID: id}, dir: dir, api: newCHAPI(filepath.Join(dir, "api.sock"))}
	d.vms[id] = v
	return v, nil
}

// Start implements runtime.Driver.
func (d *Driver) Start(ctx context.Context, spec runtime.MachineSpec) (*runtime.Machine, error) {
	id := spec.SandboxID
	if !storage.ValidName(id) {
		return nil, fmt.Errorf("cloudhypervisor: invalid sandbox id %q", id)
	}
	if spec.Source.Image != "" && spec.Source.Snapshot != "" {
		return nil, errors.New("cloudhypervisor: set only one of Source.Image and Source.Snapshot")
	}
	v, err := d.getOrCreate(id)
	if err != nil {
		return nil, err
	}

	// Fast path: the machine still exists (stopped recently, kept paused) and the caller
	// resumes from its newest snapshot with nothing written since: resume in place,
	// memory and processes included.
	if v.alive() {
		if ref := spec.Source.Snapshot; ref != "" {
			if info, err := d.disks.ParseRef(ref); err == nil && info.SandboxID == id {
				if changed, err := d.disks.ChangedSince(ctx, ref); err == nil && !changed {
					if d.machineState(ctx, v) == "paused" {
						if err := v.api.resume(ctx); err != nil {
							return nil, err
						}
					}
					m := d.machine(ctx, v)
					m.DiskReused = true
					return m, nil
				}
			}
		}
		d.stop(ctx, v, false)
		_ = v.save()
	}

	size := spec.Size
	if size.VCPU <= 0 {
		size.VCPU = 1
	}
	if size.MemoryMB <= 0 {
		size.MemoryMB = 1024
	}
	cap, err := d.Capacity(ctx)
	if err == nil && !fits(cap, size, d.cfg.MaxMachines) {
		return nil, runtime.ErrNoCapacity
	}

	// Live fork: the capture fixes the machine size; without it (released, other node),
	// boot normally from its disk snapshot.
	live, isLive, liveID := liveMeta{}, false, spec.Source.Live
	if liveID != "" {
		live, isLive = d.readLive(liveID)
		if isLive && (live.Size.VCPU != size.VCPU || live.Size.MemoryMB != size.MemoryMB) {
			isLive = false
		}
		if !isLive {
			d.log.Warn("cloudhypervisor: live image unusable, booting from its disk", "sandbox", id, "image", liveID)
		}
		spec.Source = runtime.Source{Snapshot: spec.Source.Snapshot}
	}

	// Warm template: a fresh sandbox from an image is a copy of a booted, settled template
	// of that image and size. Without one yet, boot normally and build it for next time.
	warm, image := false, spec.Source.Image
	if image == "" {
		image = d.cfg.DefaultImage
	}
	if !isLive && spec.Source.Snapshot == "" && !isTemplate(id) && d.warmEnabled() {
		if imgID, meta, ok := d.warmImage(ctx, image, size); ok {
			live, isLive, liveID, warm = meta, true, imgID, true
			spec.Source = runtime.Source{Snapshot: meta.Disk.ID}
		} else {
			defer d.Prewarm(context.WithoutCancel(ctx), image, size)
		}
	}

	tStart := time.Now()
	if err := d.prepareDisk(ctx, id, spec.Source, size.DiskGB); err != nil {
		return nil, err
	}
	tDisk := time.Since(tStart)

	v.st.Size = size
	v.st.Hostname = spec.Hostname
	if v.st.Hostname == "" {
		v.st.Hostname = id
	}
	v.st.Labels = spec.Labels
	v.st.Policy = spec.Network
	lease, err := d.net.Attach(ctx, id, v.st.Lease, spec.Network)
	if err != nil {
		if errors.Is(err, netpol.ErrPoolExhausted) {
			return nil, runtime.ErrNoCapacity
		}
		return nil, err
	}
	v.st.Lease, v.st.Attached = &lease, true
	v.st.CID = uint32(3 + lease.Index)
	tNet := time.Since(tStart)
	if err := d.assignCores(v); err != nil {
		_ = d.net.Detach(context.Background(), id)
		v.st.Attached = false
		_ = v.save()
		return nil, fmt.Errorf("%w: %v", runtime.ErrNoCapacity, err)
	}

	var bootErr error
	if isLive {
		bootErr = d.startLive(ctx, v, liveID, live, spec.AgentToken)
		if errors.Is(bootErr, errLiveUnsupported) {
			d.log.Warn("cloudhypervisor: guest agent too old for live fork, booting from its disk", "sandbox", id)
			isLive = false
			bootErr = d.bootPrepared(ctx, v, spec.AgentToken)
		} else if bootErr != nil && warm {
			// A broken template must not fail creates: drop it, boot from the image.
			d.log.Warn("cloudhypervisor: warm start failed, booting from the image", "sandbox", id, "err", bootErr)
			d.dropWarm(liveID)
			isLive, warm = false, false
			if err := d.prepareDisk(ctx, id, runtime.Source{Image: image}, size.DiskGB); err != nil {
				bootErr = err
			} else {
				bootErr = d.bootPrepared(ctx, v, spec.AgentToken)
			}
		}
	} else {
		bootErr = d.bootPrepared(ctx, v, spec.AgentToken)
	}
	if err := bootErr; err != nil {
		_ = d.net.Detach(context.Background(), id)
		v.st.Attached, v.st.Affinity = false, nil
		_ = v.save()
		return nil, err
	}
	if isLive {
		d.log.Info("cloudhypervisor: started from capture", "sandbox", id, "warm", warm, "disk", tDisk.Round(time.Millisecond),
			"net", tNet.Round(time.Millisecond), "total", time.Since(tStart).Round(time.Millisecond))
	}
	m := d.machine(ctx, v)
	m.Live = isLive && !warm
	m.Warm = warm
	return m, nil
}

// prepareDisk makes the sandbox disk match src.
func (d *Driver) prepareDisk(ctx context.Context, id string, src runtime.Source, sizeGB int) error {
	exists, err := d.disks.Exists(ctx, id)
	if err != nil {
		return err
	}
	switch {
	case src.Snapshot != "":
		info, err := d.disks.ParseRef(src.Snapshot)
		if err != nil {
			return fmt.Errorf("%w: snapshot %s", runtime.ErrNotFound, src.Snapshot)
		}
		if info.SandboxID == id && exists {
			// Restore of its own snapshot: roll back (no-op when nothing changed).
			if err := d.disks.Rollback(ctx, src.Snapshot); err != nil {
				return mapStorageErr(err)
			}
		} else {
			if exists {
				if err := d.disks.Delete(ctx, id); err != nil {
					return err
				}
			}
			if err := d.disks.CloneFromSnapshot(ctx, id, src.Snapshot, sizeGB); err != nil {
				return mapStorageErr(err)
			}
		}
	default:
		image := src.Image
		if image == "" {
			image = d.cfg.DefaultImage
		}
		if exists {
			// A start from an image always means a fresh disk.
			if err := d.disks.Delete(ctx, id); err != nil {
				return err
			}
		}
		if err := d.disks.CreateFromImage(ctx, id, image, sizeGB); err != nil {
			return mapStorageErr(err)
		}
	}
	if sizeGB > 0 {
		return d.disks.Resize(ctx, id, sizeGB)
	}
	return nil
}

// bootPrepared writes the config disk and launches the hypervisor.
func (d *Driver) bootPrepared(ctx context.Context, v *vm, token string) error {
	if token == "" {
		// Keep the previous token on Restart (it is on the existing config disk).
		token = v.readToken()
	}
	if token == "" {
		return errors.New("cloudhypervisor: empty agent token")
	}
	gc := GuestConfig{SandboxID: v.st.SandboxID, Token: token, Hostname: v.st.Hostname}
	if v.st.Lease != nil {
		gc.Network = netpol.GuestNetworkFor(*v.st.Lease, d.net.Config().MTU)
	}
	if err := buildConfigDisk(ctx, d.run, v.path("config.img"), gc); err != nil {
		return fmt.Errorf("cloudhypervisor: config disk: %w", err)
	}
	if err := os.WriteFile(v.path("agent-token"), []byte(token), 0o600); err != nil {
		return err
	}
	_, isZFS := d.disks.(*storage.ZFS)
	if err := d.launch(ctx, v, d.disks.DevicePath(v.st.SandboxID), isZFS); err != nil {
		return err
	}
	return v.save()
}

func (v *vm) readToken() string {
	b, _ := os.ReadFile(v.path("agent-token"))
	return string(b)
}

func (d *Driver) machine(ctx context.Context, v *vm) *runtime.Machine {
	m := &runtime.Machine{
		SandboxID: v.st.SandboxID,
		State:     d.machineState(ctx, v),
		StartedAt: v.st.StartedAt,
		Size:      v.st.Size,
	}
	if l := v.st.Lease; l != nil {
		m.IPv4, m.IPv6 = l.Guest4, l.IPv6
		if d.cfg.PublicHost != "" {
			m.SSHEndpoint = net.JoinHostPort(d.cfg.PublicHost, strconv.Itoa(l.SSHPort))
		}
	}
	return m
}

func (d *Driver) Inspect(ctx context.Context, id string) (*runtime.Machine, error) {
	v := d.get(id)
	if v == nil || !v.alive() {
		return nil, runtime.ErrNotFound
	}
	return d.machine(ctx, v), nil
}

func (d *Driver) running(id string) (*vm, error) {
	v := d.get(id)
	if v == nil {
		return nil, runtime.ErrNotFound
	}
	if !v.alive() {
		return nil, runtime.ErrNotRunning
	}
	return v, nil
}

// DialAgent connects to ship-agent on vsock port agentapi.VsockPort.
func (d *Driver) DialAgent(ctx context.Context, id string) (net.Conn, error) {
	v, err := d.running(id)
	if err != nil {
		return nil, err
	}
	return dialVsock(ctx, v.path("vsock.sock"), agentapi.VsockPort)
}

func (d *Driver) Pause(ctx context.Context, id string) error {
	v, err := d.running(id)
	if err != nil {
		return err
	}
	if d.machineState(ctx, v) == "paused" {
		return nil
	}
	return v.api.pause(ctx)
}

func (d *Driver) Unpause(ctx context.Context, id string) error {
	v, err := d.running(id)
	if err != nil {
		return err
	}
	if d.machineState(ctx, v) != "paused" {
		return nil
	}
	return v.api.resume(ctx)
}

// Destroy stops the machine, keeps disk and snapshots, and releases the TAP. The lease is
// remembered so the next Start reuses addresses and ports when they are still free.
func (d *Driver) Destroy(ctx context.Context, id string) error {
	v := d.get(id)
	if v == nil {
		return nil
	}
	d.stop(ctx, v, true)
	v.st.Affinity = nil
	if v.st.Attached {
		if err := d.net.Detach(ctx, id); err != nil {
			d.log.Warn("cloudhypervisor: detach network", "sandbox", id, "err", err)
		}
		v.st.Attached = false
	}
	for _, f := range []string{"api.sock", "vsock.sock"} {
		os.Remove(v.path(f))
	}
	return v.save()
}

// Restart kills the hypervisor and boots again on the same disk and network.
func (d *Driver) Restart(ctx context.Context, id string) error {
	v := d.get(id)
	if v == nil || v.st.Lease == nil {
		return runtime.ErrNotFound
	}
	if exists, err := d.disks.Exists(ctx, id); err != nil {
		return err
	} else if !exists {
		return runtime.ErrNotFound
	}
	d.stop(ctx, v, false)
	if !v.st.Attached {
		lease, err := d.net.Attach(ctx, id, v.st.Lease, v.st.Policy)
		if err != nil {
			return err
		}
		v.st.Lease, v.st.Attached = &lease, true
	}
	return d.bootPrepared(ctx, v, "")
}

// DeleteDisk stops the machine if needed, then removes the disk, its snapshots and the
// state directory.
func (d *Driver) DeleteDisk(ctx context.Context, id string) error {
	if !storage.ValidName(id) {
		return runtime.ErrNotFound
	}
	if err := d.Destroy(ctx, id); err != nil {
		return err
	}
	d.browse.dropSandbox(id)
	if err := d.disks.Delete(ctx, id); err != nil {
		return err
	}
	d.mu.Lock()
	v := d.vms[id]
	delete(d.vms, id)
	d.mu.Unlock()
	if v != nil {
		return os.RemoveAll(v.dir)
	}
	return nil
}

// SetNetworkPolicy applies p now when the machine runs ("enforced") and stores it for the
// next start otherwise ("pending").
func (d *Driver) SetNetworkPolicy(ctx context.Context, id string, p api.NetworkPolicy) (string, error) {
	if _, err := netpol.Compile(p, netip.Prefix{}); err != nil {
		return "", err
	}
	v := d.get(id)
	if v == nil {
		return "", runtime.ErrNotFound
	}
	v.st.Policy = p
	if !v.st.Attached {
		return "pending", v.save()
	}
	if err := d.net.SetPolicy(ctx, id, p); err != nil {
		return "", err
	}
	if l, ok := d.net.Lease(id); ok {
		v.st.Lease = &l
	}
	return "enforced", v.save()
}

// ExposeRawPort maps a public host port to guestPort and returns host:port.
func (d *Driver) ExposeRawPort(ctx context.Context, id string, guestPort int, proto string) (string, error) {
	v, err := d.running(id)
	if err != nil {
		return "", err
	}
	port, err := d.net.ExposePort(ctx, id, guestPort, proto)
	if err != nil {
		return "", err
	}
	if l, ok := d.net.Lease(id); ok {
		v.st.Lease = &l
		_ = v.save()
	}
	return net.JoinHostPort(d.cfg.PublicHost, strconv.Itoa(port)), nil
}

// GuestNetwork returns the network configuration of a sandbox's guest, for
// agentapi.Config.Network in /v1/configure. ok is false when the sandbox has no network
// (not started). The same values are already applied at boot from the config disk.
func (d *Driver) GuestNetwork(id string) (agentapi.GuestNetwork, bool) {
	return d.net.GuestNetwork(id)
}

// HostAddress returns the host side address of the sandbox /30 (where the guest reaches
// the DNS proxy and the Ship API port), suitable for a "ship.internal" hosts entry.
func (d *Driver) HostAddress(id string) (string, bool) {
	l, ok := d.net.Lease(id)
	return l.Host4, ok
}

func mapStorageErr(err error) error {
	switch {
	case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrInvalidRef):
		return fmt.Errorf("%w: %v", runtime.ErrNotFound, err)
	}
	return err
}

func jsonIndent(v any) ([]byte, error) { return json.MarshalIndent(v, "", "  ") }

// uplinkIPv4 returns the first IPv4 address of an interface, or "".
func uplinkIPv4(name string) string {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return ""
	}
	addrs, _ := ifi.Addrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			return ipn.IP.String()
		}
	}
	return ""
}

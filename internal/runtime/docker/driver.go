package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Driver is the docker runtime driver. Create it with New.
type Driver struct {
	cfg Config
	run Runner

	mu       sync.Mutex
	agentEP  map[string]string            // sandboxID -> host:port of the agent (cache)
	policies map[string]api.NetworkPolicy // desired policy, re-applied after start/restart
	pending  map[string]bool              // policy not applied yet (machine paused/stopped)
}

var _ runtime.Driver = (*Driver)(nil)

// New returns a driver for cfg.
func New(cfg Config) *Driver {
	cfg = cfg.withDefaults()
	return &Driver{
		cfg:      cfg,
		run:      cfg.Runner,
		agentEP:  map[string]string{},
		policies: map[string]api.NetworkPolicy{},
		pending:  map[string]bool{},
	}
}

func (d *Driver) Name() string { return "docker" }

func (d *Driver) Capabilities() runtime.Capabilities {
	return runtime.Capabilities{
		MemoryKeep:        true, // docker pause freezes the cgroup
		NestedVirt:        false,
		NetworkPolicy:     "best-effort",
		DomainAllow:       true, // resolved to IPs when the policy is applied
		PublicIPv6:        false,
		RawPorts:          false,
		PeriodicSnapshots: false, // docker commit copies the whole writable layer
	}
}

// sandboxIDRe limits IDs to characters valid in container names and image tags.
var sandboxIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,100}$`)

func containerName(id string) string { return containerPrefix + id }

func checkID(id string) error {
	if !sandboxIDRe.MatchString(id) {
		return fmt.Errorf("docker driver: invalid sandbox id %q", id)
	}
	return nil
}

// ---------------------------------------------------------------- inspect

type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type containerJSON struct {
	ID    string `json:"Id"`
	Image string `json:"Image"` // image ID
	State struct {
		Status    string    `json:"Status"`
		Running   bool      `json:"Running"`
		Paused    bool      `json:"Paused"`
		StartedAt time.Time `json:"StartedAt"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	NetworkSettings struct {
		Ports    map[string][]portBinding `json:"Ports"`
		Networks map[string]struct {
			IPAddress         string `json:"IPAddress"`
			GlobalIPv6Address string `json:"GlobalIPv6Address"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

func (d *Driver) inspectContainer(ctx context.Context, id string) (*containerJSON, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	out, err := d.output(ctx, "container", "inspect", containerName(id))
	if err != nil {
		return nil, err
	}
	var cs []containerJSON
	if err := json.Unmarshal([]byte(out), &cs); err != nil {
		return nil, fmt.Errorf("docker inspect: %w", err)
	}
	if len(cs) == 0 {
		return nil, runtime.ErrNotFound
	}
	return &cs[0], nil
}

func (c *containerJSON) state() string {
	switch {
	case c.State.Paused:
		return "paused"
	case c.State.Running:
		return "running"
	default:
		return "stopped"
	}
}

// hostPort returns a dialable host:port for a published container port ("7070/tcp").
func (c *containerJSON) hostPort(port string) string {
	for _, b := range c.NetworkSettings.Ports[port] {
		if b.HostPort == "" {
			continue
		}
		ip := b.HostIP
		if ip == "" || ip == "0.0.0.0" {
			ip = "127.0.0.1"
		}
		if ip == "::" {
			continue // prefer the IPv4 binding
		}
		return net.JoinHostPort(ip, b.HostPort)
	}
	return ""
}

func (c *containerJSON) machine() *runtime.Machine {
	l := c.Config.Labels
	m := &runtime.Machine{
		SandboxID:   l[LabelSandbox],
		State:       c.state(),
		SSHEndpoint: c.hostPort("22/tcp"),
		Size: runtime.Size{
			Name:     l[LabelSize],
			VCPU:     atoi(l[LabelVCPU]),
			MemoryMB: atoi(l[LabelMemoryMB]),
			DiskGB:   atoi(l[LabelDiskGB]),
		},
	}
	if m.State != "stopped" {
		m.StartedAt = c.State.StartedAt
	}
	for _, n := range c.NetworkSettings.Networks {
		if m.IPv4 == "" {
			m.IPv4 = n.IPAddress
		}
	}
	return m
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func (d *Driver) Inspect(ctx context.Context, sandboxID string) (*runtime.Machine, error) {
	c, err := d.inspectContainer(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	return c.machine(), nil
}

// ---------------------------------------------------------------- start

func (d *Driver) Start(ctx context.Context, spec runtime.MachineSpec) (*runtime.Machine, error) {
	id := spec.SandboxID
	if err := checkID(id); err != nil {
		return nil, err
	}
	if spec.Network.Mode != "" {
		d.setDesiredPolicy(id, spec.Network)
	}

	existing, err := d.inspectContainer(ctx, id)
	if err != nil && !errors.Is(err, runtime.ErrNotFound) {
		return nil, err
	}
	if existing != nil {
		reuse, err := d.canReuse(ctx, id, spec.Source)
		if err != nil {
			return nil, err
		}
		if reuse {
			return d.resume(ctx, id, existing)
		}
		if err := d.exec(ctx, "rm", "-f", containerName(id)); err != nil {
			return nil, err
		}
	}

	image, err := d.resolveSource(ctx, spec.Source)
	if err != nil {
		return nil, err
	}
	if err := d.exec(ctx, d.createArgs(spec, image)...); err != nil {
		return nil, fmt.Errorf("docker driver: create: %w", err)
	}
	cleanup := func() { d.exec(context.WithoutCancel(ctx), "rm", "-f", containerName(id)) }
	if err := d.copyToken(ctx, id, spec.AgentToken); err != nil {
		cleanup()
		return nil, err
	}
	if err := d.exec(ctx, "start", containerName(id)); err != nil {
		cleanup()
		return nil, fmt.Errorf("docker driver: start: %w", err)
	}
	d.forgetEndpoint(id)
	d.applyDesiredPolicy(ctx, id)
	c, err := d.inspectContainer(ctx, id)
	if err != nil {
		return nil, err
	}
	return c.machine(), nil
}

// canReuse reports whether Start may keep the existing container: the requested snapshot
// is that sandbox's latest one, so the container's disk is at least as new.
func (d *Driver) canReuse(ctx context.Context, id string, src runtime.Source) (bool, error) {
	if src.Snapshot == "" {
		return false, nil
	}
	snaps, err := d.ListSnapshots(ctx, id)
	if err != nil {
		return false, err
	}
	return len(snaps) > 0 && snaps[0].ID == src.Snapshot, nil
}

// resume brings an existing container back to running.
func (d *Driver) resume(ctx context.Context, id string, c *containerJSON) (*runtime.Machine, error) {
	switch c.state() {
	case "paused":
		if err := d.Unpause(ctx, id); err != nil {
			return nil, err
		}
	case "stopped":
		if err := d.exec(ctx, "start", containerName(id)); err != nil {
			return nil, err
		}
		d.forgetEndpoint(id)
		d.applyDesiredPolicy(ctx, id)
	}
	c, err := d.inspectContainer(ctx, id)
	if err != nil {
		return nil, err
	}
	m := c.machine()
	m.DiskReused = true
	return m, nil
}

// resolveSource returns the docker image to create the container from.
func (d *Driver) resolveSource(ctx context.Context, src runtime.Source) (string, error) {
	if src.Snapshot != "" {
		if !isShipImage(src.Snapshot) {
			return "", fmt.Errorf("%w: snapshot %q", runtime.ErrNotFound, src.Snapshot)
		}
		if err := d.exec(ctx, "image", "inspect", "--format", "{{.Id}}", src.Snapshot); err != nil {
			return "", err
		}
		return src.Snapshot, nil
	}
	name := src.Image
	if name == "" {
		name = d.cfg.DefaultImage
	}
	img, ok := d.cfg.Images[name]
	if !ok {
		return "", fmt.Errorf("%w: base image %q", runtime.ErrNotFound, name)
	}
	return img, nil
}

func isShipImage(ref string) bool {
	return strings.HasPrefix(ref, SnapRepo+":") || strings.HasPrefix(ref, SavedRepo+":")
}

func (d *Driver) createArgs(spec runtime.MachineSpec, image string) []string {
	id := spec.SandboxID
	host := spec.Hostname
	if host == "" {
		host = id
	}
	args := []string{
		"create", "--name", containerName(id), "--hostname", host,
		"--pull", "never",
		"--privileged", "--cgroupns=private",
		"--tmpfs", "/run", "--tmpfs", "/run/lock",
		"--stop-timeout", strconv.Itoa(int(d.cfg.StopTimeout.Seconds())),
		"-p", d.cfg.AgentHostIP + "::" + strconv.Itoa(agentapi.TCPPort),
		"-p", d.cfg.SSHHostIP + "::22",
		"--label", LabelManaged + "=1",
		"--label", LabelSandbox + "=" + id,
		"--label", LabelKind + "=machine",
		"--label", LabelSize + "=" + spec.Size.Name,
		"--label", LabelVCPU + "=" + strconv.Itoa(spec.Size.VCPU),
		"--label", LabelMemoryMB + "=" + strconv.Itoa(spec.Size.MemoryMB),
		"--label", LabelDiskGB + "=" + strconv.Itoa(spec.Size.DiskGB),
	}
	if spec.Size.VCPU > 0 {
		args = append(args, "--cpus", strconv.Itoa(spec.Size.VCPU))
	}
	if spec.Size.MemoryMB > 0 {
		args = append(args, "--memory", strconv.Itoa(spec.Size.MemoryMB)+"m")
	}
	if d.cfg.Network != "" {
		args = append(args, "--network", d.cfg.Network)
	}
	for k, v := range spec.Labels {
		args = append(args, "--label", LabelUser+k+"="+v)
	}
	return append(args, image)
}

// copyToken writes the agent token into the created (not yet started) container. The tar
// carries the ship/ directory too, so it works even if the image lacks /etc/ship.
func (d *Driver) copyToken(ctx context.Context, id, token string) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	now := time.Now()
	tw.WriteHeader(&tar.Header{Name: "ship/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: now})
	tw.WriteHeader(&tar.Header{Name: "ship/agent-token", Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(token)), ModTime: now})
	tw.Write([]byte(token))
	if err := tw.Close(); err != nil {
		return err
	}
	if err := mapErr(d.run.Run(ctx, IO{Stdin: &buf}, "cp", "-", containerName(id)+":/etc")); err != nil {
		return fmt.Errorf("docker driver: write agent token: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------- agent

func (d *Driver) DialAgent(ctx context.Context, sandboxID string) (net.Conn, error) {
	ep, err := d.agentEndpoint(ctx, sandboxID, false)
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", ep)
	if err == nil {
		return conn, nil
	}
	// The published port changes when docker restarts a container; refresh once.
	ep2, err2 := d.agentEndpoint(ctx, sandboxID, true)
	if err2 != nil {
		return nil, err2
	}
	if ep2 == ep {
		return nil, err
	}
	return dialer.DialContext(ctx, "tcp", ep2)
}

func (d *Driver) agentEndpoint(ctx context.Context, id string, refresh bool) (string, error) {
	d.mu.Lock()
	ep, ok := d.agentEP[id]
	d.mu.Unlock()
	if ok && !refresh {
		return ep, nil
	}
	c, err := d.inspectContainer(ctx, id)
	if err != nil {
		return "", err
	}
	if !c.State.Running {
		return "", runtime.ErrNotRunning
	}
	ep = c.hostPort(strconv.Itoa(agentapi.TCPPort) + "/tcp")
	if ep == "" {
		return "", fmt.Errorf("docker driver: agent port of %s is not published", id)
	}
	d.mu.Lock()
	d.agentEP[id] = ep
	d.mu.Unlock()
	return ep, nil
}

func (d *Driver) forgetEndpoint(id string) {
	d.mu.Lock()
	delete(d.agentEP, id)
	d.mu.Unlock()
}

// ---------------------------------------------------------------- lifecycle

func (d *Driver) Pause(ctx context.Context, sandboxID string) error {
	if err := checkID(sandboxID); err != nil {
		return err
	}
	err := d.exec(ctx, "pause", containerName(sandboxID))
	if stderrContains(err, "already paused") {
		return nil
	}
	if stderrContains(err, "is not running") {
		return runtime.ErrNotRunning
	}
	return err
}

func (d *Driver) Unpause(ctx context.Context, sandboxID string) error {
	if err := checkID(sandboxID); err != nil {
		return err
	}
	err := d.exec(ctx, "unpause", containerName(sandboxID))
	if stderrContains(err, "is not paused") {
		err = nil
	}
	if err == nil {
		d.applyPendingPolicy(ctx, sandboxID)
	}
	return err
}

// Destroy removes the container. Snapshot images are kept. Missing containers are fine.
func (d *Driver) Destroy(ctx context.Context, sandboxID string) error {
	if err := checkID(sandboxID); err != nil {
		return err
	}
	d.forgetEndpoint(sandboxID)
	err := d.exec(ctx, "rm", "-f", containerName(sandboxID))
	if errors.Is(err, runtime.ErrNotFound) {
		return nil
	}
	return err
}

func (d *Driver) Restart(ctx context.Context, sandboxID string) error {
	c, err := d.inspectContainer(ctx, sandboxID)
	if err != nil {
		return err
	}
	if c.State.Paused {
		if err := d.exec(ctx, "unpause", containerName(sandboxID)); err != nil {
			return err
		}
	}
	timeout := strconv.Itoa(int(d.cfg.StopTimeout.Seconds()))
	if err := d.exec(ctx, "restart", "-t", timeout, containerName(sandboxID)); err != nil {
		return err
	}
	d.forgetEndpoint(sandboxID)
	d.applyDesiredPolicy(ctx, sandboxID)
	return nil
}

// DeleteDisk removes the container and every ship-snap image of the sandbox. Saved copies
// (ship-saved tags) are separate references and survive.
func (d *Driver) DeleteDisk(ctx context.Context, sandboxID string) error {
	if err := d.Destroy(ctx, sandboxID); err != nil {
		return err
	}
	snaps, err := d.ListSnapshots(ctx, sandboxID)
	if err != nil {
		return err
	}
	for _, s := range snaps {
		if err := d.DeleteSnapshot(ctx, s.ID); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			return err
		}
	}
	d.mu.Lock()
	delete(d.policies, sandboxID)
	delete(d.pending, sandboxID)
	d.mu.Unlock()
	return nil
}

func (d *Driver) ExposeRawPort(ctx context.Context, sandboxID string, guestPort int, proto string) (string, error) {
	return "", runtime.ErrUnsupported
}

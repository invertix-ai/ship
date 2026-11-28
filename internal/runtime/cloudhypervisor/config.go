// Package cloudhypervisor is the production runtime.Driver: one Cloud Hypervisor process
// per sandbox on Linux with /dev/kvm.
//
// Per sandbox it keeps a state directory (<StateDir>/<id>) with:
//
//	state.json   persisted machine record (pid, size, network lease, ...)
//	api.sock     Cloud Hypervisor API socket
//	vsock.sock   virtio-vsock unix socket (DialAgent sends "CONNECT 1024\n")
//	config.img   tiny ext4 config disk (label SHIPCFG) with the agent token, hostname
//	             and the guest network unit; read by ship-config.service in the guest
//	serial.log   guest serial console
//	ch.log       hypervisor stdout/stderr
//
// The disk comes from internal/storage (ZFS zvol or reflink file); host networking from
// internal/netpol.
package cloudhypervisor

import (
	"fmt"
	goruntime "runtime"

	"gopkg.in/yaml.v3"

	"github.com/VishiATChoudhary/ship/internal/netpol"
)

// Config is the "cloudhypervisor" section of shipd.yaml.
type Config struct {
	// Binary is the cloud-hypervisor executable (default /opt/ship/bin/cloud-hypervisor).
	Binary string `yaml:"binary"`
	// Firmware is the EFI firmware: CLOUDHV.fd on x86_64, CLOUDHV_EFI.fd on aarch64
	// (default /opt/ship/firmware/<that file>).
	Firmware string `yaml:"firmware"`
	// StateDir holds one directory per sandbox (default /var/lib/ship/vms).
	StateDir string `yaml:"stateDir"`

	// Storage selects the disk backend: "zfs" (default) or "reflink".
	Storage string `yaml:"storage"`
	// ZFSDataset is the parent dataset for zfs (default tank/ship).
	ZFSDataset string `yaml:"zfsDataset"`
	// ReflinkDir is the directory for reflink (default /var/lib/ship/disks).
	ReflinkDir string `yaml:"reflinkDir"`
	// DefaultImage is used when MachineSpec.Source is empty (default ubuntu-24.04).
	DefaultImage string `yaml:"defaultImage"`
	// KeepAutoSnapshots is how many auto snapshots per sandbox retention keeps (default 30).
	KeepAutoSnapshots int `yaml:"keepAutoSnapshots"`

	// PublicHost is the host name or address reported in SSHEndpoint and raw port
	// endpoints (default: the uplink's first IPv4, detected at start).
	PublicHost string `yaml:"publicHost"`

	// Nested enables nested virtualization in guests: "auto" (default: on when the host
	// kvm module has nested=1, x86_64 only), "on" or "off".
	Nested string `yaml:"nested"`

	// Capacity.
	ReserveMemoryMB int `yaml:"reserveMemoryMB"` // kept for the host (default 2048)
	ReserveVCPU     int `yaml:"reserveVCPU"`     // kept for the host (default 1)
	// CPUOvercommit is guest vCPUs per host thread (default 2). Above about 2, typing and
	// desktop latency suffer when neighbours are busy.
	CPUOvercommit    float64 `yaml:"cpuOvercommit"`
	MemoryOvercommit float64 `yaml:"memoryOvercommit"` // guest MB per host MB (default 1.0)
	MaxMachines      int     `yaml:"maxMachines"`      // 0 = limited by the address pool

	// LiveDir holds live fork captures (memory of running VMs) until the copies started
	// (default /dev/shm/ship-live; tmpfs keeps the source pause short).
	LiveDir string `yaml:"liveDir"`

	// DisableKSM turns off mergeable guest memory (on by default: identical pages of guests
	// booted from the same image are shared by the host's KSM, which the driver enables).
	DisableKSM bool `yaml:"disableKSM"`
	// DisableBalloon removes the virtio-balloon device (on by default, size 0 with free page
	// reporting, so memory the guest frees goes back to the host without any slowdown).
	DisableBalloon bool `yaml:"disableBalloon"`

	// DisableWarm turns off warm templates (on by default). With them, the first sandbox of
	// an image and size is booted normally and a hidden template of that image and size is
	// booted and captured once in the background; later sandboxes are copy-on-write
	// restores of that capture and are ready in about a second instead of a full boot.
	DisableWarm bool `yaml:"disableWarm"`

	// DisableNetOffload turns off virtio-net checksum and segmentation offloads (on by
	// default; they raise guest network throughput and lower host CPU per byte).
	DisableNetOffload bool `yaml:"disableNetOffload"`

	// DedicatedCores pins every vCPU to a physical core of its own (off by default). CPU
	// speed then never depends on neighbours, at the cost of density: a host holds
	// (cores - reserved) vCPUs instead of threads x cpuOvercommit.
	DedicatedCores bool `yaml:"dedicatedCores"`

	// ShutdownTimeoutSeconds is how long Destroy waits after the ACPI power button before
	// killing the VM (default 20).
	ShutdownTimeoutSeconds int `yaml:"shutdownTimeoutSeconds"`

	// Network is the host networking configuration.
	Network netpol.Config `yaml:"network"`
}

func (c *Config) defaults() {
	if c.Binary == "" {
		c.Binary = "/opt/ship/bin/cloud-hypervisor"
	}
	if c.Firmware == "" {
		c.Firmware = "/opt/ship/firmware/" + DefaultFirmwareName()
	}
	if c.StateDir == "" {
		c.StateDir = "/var/lib/ship/vms"
	}
	if c.Storage == "" {
		c.Storage = "zfs"
	}
	if c.ZFSDataset == "" {
		c.ZFSDataset = "tank/ship"
	}
	if c.ReflinkDir == "" {
		c.ReflinkDir = "/var/lib/ship/disks"
	}
	if c.DefaultImage == "" {
		c.DefaultImage = "ubuntu-24.04"
	}
	if c.KeepAutoSnapshots == 0 {
		c.KeepAutoSnapshots = 30
	}
	if c.Nested == "" {
		c.Nested = "auto"
	}
	if c.ReserveMemoryMB == 0 {
		c.ReserveMemoryMB = 2048
	}
	if c.ReserveVCPU == 0 {
		c.ReserveVCPU = 1
	}
	if c.CPUOvercommit == 0 {
		c.CPUOvercommit = 2
	}
	if c.MemoryOvercommit == 0 {
		c.MemoryOvercommit = 1
	}
	if c.LiveDir == "" {
		c.LiveDir = "/dev/shm/ship-live"
	}
	if c.ShutdownTimeoutSeconds == 0 {
		c.ShutdownTimeoutSeconds = 20
	}
}

func (c *Config) validate() error {
	switch c.Storage {
	case "zfs", "reflink":
	default:
		return fmt.Errorf("cloudhypervisor: storage %q (want zfs or reflink)", c.Storage)
	}
	switch c.Nested {
	case "auto", "on", "off":
	default:
		return fmt.Errorf("cloudhypervisor: nested %q (want auto, on or off)", c.Nested)
	}
	return nil
}

// DefaultFirmwareName is the cloud-hypervisor/edk2 release asset for this architecture.
func DefaultFirmwareName() string {
	if goruntime.GOARCH == "arm64" {
		return "CLOUDHV_EFI.fd"
	}
	return "CLOUDHV.fd"
}

// ConfigFromOptions decodes shipd.yaml "driverOptions" (a generic map) into Config, so
// shipd can do: cloudhypervisor.New(ctx, must(cloudhypervisor.ConfigFromOptions(cfg.DriverOptions)), ...).
func ConfigFromOptions(opts map[string]any) (Config, error) {
	var c Config
	if len(opts) == 0 {
		return c, nil
	}
	b, err := yaml.Marshal(opts)
	if err != nil {
		return c, err
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("cloudhypervisor: driverOptions: %w", err)
	}
	return c, nil
}

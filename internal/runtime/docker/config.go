// Package docker implements runtime.Driver with one privileged systemd container per
// sandbox, driven entirely through the docker CLI (no SDK).
//
// Mapping of driver concepts:
//
//	machine     container "ship-<sandboxId>" (--privileged --cgroupns=private, systemd as PID 1)
//	disk        the container's writable layer
//	snapshot    `docker commit` to image ship-snap:<sandboxId>-<unixnano>
//	saved copy  extra tag ship-saved:<name> (survives DeleteDisk, which only untags ship-snap)
//	agent       guest TCP 7070 published on a random host port
//	network     nftables table "inet ship" inside the container netns (best effort: root in
//	            the sandbox can remove it)
package docker

import "time"

// Label keys put on containers and snapshot images.
const (
	LabelManaged  = "dev.ship.managed" // "1" on every container and image this driver creates
	LabelSandbox  = "dev.ship.sandbox"
	LabelKind     = "dev.ship.kind" // auto | stop | saved | base
	LabelCreated  = "dev.ship.created"
	LabelSize     = "dev.ship.size"
	LabelVCPU     = "dev.ship.vcpu"
	LabelMemoryMB = "dev.ship.memory-mb"
	LabelDiskGB   = "dev.ship.disk-gb"
	LabelUser     = "dev.ship.label." // prefix for MachineSpec.Labels
	LabelTemp     = "dev.ship.temp"   // temporary helper containers

	SnapRepo  = "ship-snap"
	SavedRepo = "ship-saved"

	containerPrefix = "ship-"
)

// Config configures the driver. The zero value works against a local Docker daemon.
type Config struct {
	// Binary is the docker CLI to run (default "docker"). Ignored when Runner is set.
	Binary string `json:"binary,omitempty" yaml:"binary,omitempty"`
	// Runner overrides how docker is invoked (tests).
	Runner Runner `json:"-" yaml:"-"`

	// Images maps a base image name (Source.Image) to a docker image reference.
	// Default: {"ubuntu-24.04": "ship-sandbox:latest"}.
	Images map[string]string `json:"images,omitempty" yaml:"images,omitempty"`
	// DefaultImage is the base image name used when Source.Image is empty ("ubuntu-24.04").
	DefaultImage string `json:"defaultImage,omitempty" yaml:"defaultImage,omitempty"`

	// Network is an optional docker network to attach sandboxes to.
	Network string `json:"network,omitempty" yaml:"network,omitempty"`
	// AgentHostIP is the host address the agent port is published on (default 127.0.0.1).
	AgentHostIP string `json:"agentHostIP,omitempty" yaml:"agentHostIP,omitempty"`
	// SSHHostIP is the host address the SSH port is published on (default 0.0.0.0).
	SSHHostIP string `json:"sshHostIP,omitempty" yaml:"sshHostIP,omitempty"`

	// NetHelperImage, when set, is an image with nft used to load network rules from a
	// helper container sharing the sandbox netns. Empty: `docker exec <sandbox> nft`.
	NetHelperImage string `json:"netHelperImage,omitempty" yaml:"netHelperImage,omitempty"`

	// FlattenLayers: a snapshot whose image would exceed this many layers is flattened
	// (export | import) instead of committed. Overlayfs caps lower layers near 128.
	// Default 100.
	FlattenLayers int `json:"flattenLayers,omitempty" yaml:"flattenLayers,omitempty"`

	// DiskGB is the disk budget reported by Capacity (docker cannot report free space of
	// a remote daemon reliably). Default 200.
	DiskGB int `json:"diskGB,omitempty" yaml:"diskGB,omitempty"`

	// StopTimeout is how long docker waits after SIGRTMIN+3 before SIGKILL. Default 10s.
	StopTimeout time.Duration `json:"stopTimeout,omitempty" yaml:"stopTimeout,omitempty"`
}

func (c Config) withDefaults() Config {
	if c.Runner == nil {
		c.Runner = CLIRunner{Binary: c.Binary}
	}
	if c.DefaultImage == "" {
		c.DefaultImage = "ubuntu-24.04"
	}
	if c.Images == nil {
		c.Images = map[string]string{"ubuntu-24.04": "ship-sandbox:latest"}
	}
	if c.AgentHostIP == "" {
		c.AgentHostIP = "127.0.0.1"
	}
	if c.SSHHostIP == "" {
		c.SSHHostIP = "0.0.0.0"
	}
	if c.FlattenLayers <= 0 {
		c.FlattenLayers = 100
	}
	if c.DiskGB <= 0 {
		c.DiskGB = 200
	}
	if c.StopTimeout <= 0 {
		c.StopTimeout = 10 * time.Second
	}
	return c
}

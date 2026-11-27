package cloudhypervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// The config disk is how per-boot data reaches the guest before ship-agent starts.
//
// Why a disk and not mounting the sandbox root filesystem on the host: the guest owns its
// filesystem, and mounting an untrusted ext4 read-write on the host on every boot is both
// a kernel attack surface and fragile (dirty journal after a crash consistent snapshot).
// The config disk is built by the host from a directory with `mkfs.ext4 -d` (no mount, no
// root needed), attached read only as the second virtio-blk device, and copied into place
// by ship-config.service (images/sandbox/vm/ship-config.sh), which is ordered before
// systemd-networkd and ship-agent. It runs on every boot, so a fork or a restore from a
// snapshot gets the new token, hostname and addresses.
const (
	ConfigDiskLabel = "SHIPCFG"
	// Files on the config disk.
	cfgToken    = "agent-token"
	cfgHostname = "hostname"
	cfgNetwork  = "10-ship.network" // systemd-networkd unit, copied to /etc/systemd/network/
	cfgSandbox  = "sandbox-id"
	cfgNetJSON  = "network.json" // agentapi.GuestNetwork, for tools in the guest
)

// GuestConfig is what the config disk carries.
type GuestConfig struct {
	SandboxID string
	Token     string
	Hostname  string
	Network   agentapi.GuestNetwork
}

// NetworkdUnit renders a systemd-networkd unit for the first ethernet interface. DNS
// points at the host side of the /30 (the netpol DNS proxy), so name resolution works
// before shipd pushes /v1/configure.
func NetworkdUnit(n agentapi.GuestNetwork) string {
	var b strings.Builder
	b.WriteString("# Written by ship (cloudhypervisor driver) on every boot.\n")
	b.WriteString("[Match]\n")
	if n.Interface != "" {
		fmt.Fprintf(&b, "Name=%s\n", n.Interface)
	} else {
		b.WriteString("Type=ether\nKind=!*\n")
	}
	b.WriteString("\n[Link]\nRequiredForOnline=yes\n")
	if n.MTU > 0 {
		fmt.Fprintf(&b, "MTUBytes=%d\n", n.MTU)
	}
	b.WriteString("\n[Network]\nDHCP=no\nIPv6AcceptRA=no\nLinkLocalAddressing=ipv6\n")
	if n.IPv4CIDR != "" {
		fmt.Fprintf(&b, "Address=%s\n", n.IPv4CIDR)
	}
	if n.Gateway4 != "" {
		fmt.Fprintf(&b, "Gateway=%s\n", n.Gateway4)
	}
	if n.IPv6CIDR != "" {
		fmt.Fprintf(&b, "Address=%s\n", n.IPv6CIDR)
	}
	for _, d := range n.DNS {
		fmt.Fprintf(&b, "DNS=%s\n", d)
	}
	if n.Gateway6 != "" {
		fmt.Fprintf(&b, "\n[Route]\nGateway=%s\nGatewayOnLink=yes\n", n.Gateway6)
	}
	return b.String()
}

// buildConfigDisk writes the config disk image to path.
func buildConfigDisk(ctx context.Context, r cmdRunner, path string, gc GuestConfig) error {
	dir, err := os.MkdirTemp(filepath.Dir(path), ".cfg-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	netJSON, err := jsonIndent(gc.Network)
	if err != nil {
		return err
	}
	files := map[string]string{
		cfgToken:    gc.Token + "\n",
		cfgHostname: gc.Hostname + "\n",
		cfgNetwork:  NetworkdUnit(gc.Network),
		cfgSandbox:  gc.SandboxID + "\n",
		cfgNetJSON:  string(netJSON) + "\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	os.Remove(tmp)
	if _, err := r.Run(ctx, "mkfs.ext4", "-q", "-F", "-L", ConfigDiskLabel, "-O", "^has_journal", "-E", "root_owner=0:0", "-d", dir, tmp, "4M"); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

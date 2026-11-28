package guest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// handleReidentify gives a guest restored from another machine's memory (live fork) its
// own identity. Every step is tried; failures are reported, and the token is switched last
// so the host can always reach the copy with its new token.
func (s *Server) handleReidentify(w http.ResponseWriter, r *http.Request) {
	var req agentapi.ReidentifyRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	if len(req.Token) < 16 {
		writeErr(w, http.StatusBadRequest, "invalid_request", "token too short")
		return
	}
	res := s.reidentify(req)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) reidentify(req agentapi.ReidentifyRequest) agentapi.ReidentifyResult {
	var errs []string
	t0, last := time.Now(), time.Now()
	var timings []string
	add := func(step string, err error) {
		timings = append(timings, step+"="+time.Since(last).Round(time.Millisecond).String())
		last = time.Now()
		if err != nil {
			errs = append(errs, step+": "+err.Error())
			s.log.Warn("reidentify", "step", step, "err", err)
		}
	}
	if s.cfg.System {
		if req.UnixNano > 0 {
			tv := syscall.NsecToTimeval(req.UnixNano)
			add("clock", syscall.Settimeofday(&tv))
		}
		add("random", reseedRandom(req.Entropy))
		add("machine-id", newMachineID())
		if req.NetworkdUnit != "" {
			add("network", s.reconfigureNetworkd(req.NetworkdUnit, req.Network))
		} else if req.Network.IPv4CIDR != "" {
			add("network", s.applyNetwork(req.Network))
		}
		if req.SandboxID != "" {
			add("sandbox-id", writeFileAtomic("/etc/ship/sandbox-id", []byte(req.SandboxID+"\n"), 0o644))
		}
		if req.Network.IPv4CIDR != "" {
			if b, err := json.Marshal(req.Network); err == nil {
				add("network.json", writeFileAtomic("/etc/ship/network.json", b, 0o644))
			}
		}
		if req.NewHostKeys {
			add("ssh-host-keys", newHostKeys())
		}
	}
	if req.Hostname != "" {
		add("hostname", s.applyHostname(req.Hostname))
		add("hosts", s.applyHosts(req.Hostname, nil))
	}
	// Running commands of the source keep running in the copy; their records are kept.
	tok := req.Token
	if s.cfg.TokenPath != "" {
		add("token", writeFileAtomic(s.cfg.TokenPath, []byte(tok+"\n"), 0o600))
	}
	s.newToken.Store(&tok)
	timings = append(timings, "total="+time.Since(t0).Round(time.Millisecond).String())
	return agentapi.ReidentifyResult{OK: len(errs) == 0, Errors: errs, Timings: timings}
}

// newMachineID writes a fresh random /etc/machine-id (systemd format: 32 hex digits).
func newMachineID() error {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	return writeFileAtomic("/etc/machine-id", []byte(hex.EncodeToString(b)+"\n"), 0o444)
}

// reconfigureNetworkd replaces the networkd unit and applies the new addresses, routes and
// DNS servers directly (milliseconds), so the copy is reachable as soon as this returns.
// networkd then reloads the unit in the background and ends up with the same state.
func (s *Server) reconfigureNetworkd(unit string, n agentapi.GuestNetwork) error {
	if err := writeFileAtomic(networkdFile, []byte(unit), 0o644); err != nil {
		return err
	}
	iface := n.Interface
	if iface == "" {
		iface = firstInterface()
	}
	if iface == "" {
		return fmt.Errorf("no network interface found")
	}
	n.Interface = iface
	// Drop the copied addresses (one ip process: each exec costs page faults in a fresh
	// copy), let networkd apply the new unit, then wait for its result by reading kernel
	// state directly (no more processes) so the copy is only handed out once networkd is
	// done with the link and nothing changes under the next steps.
	flush := exec.Command("ip", "-force", "-batch", "-")
	flush.Stdin = strings.NewReader(fmt.Sprintf("-4 addr flush dev %s\n-6 addr flush dev %s scope global\n", iface, iface))
	_ = flush.Run()
	if err := runQuiet("networkctl", "reload"); err != nil {
		return s.applyNetwork(n)
	}
	if err := runQuiet("networkctl", "reconfigure", iface); err != nil {
		return s.applyNetwork(n)
	}
	if waitNetwork(n, 3*time.Second) {
		return nil
	}
	return s.applyNetwork(n)
}

// waitNetwork polls until n.Interface has the IPv4 address, the default route via
// n.Gateway4 and resolved lists the DNS servers (whatever of these n sets).
func waitNetwork(n agentapi.GuestNetwork, max time.Duration) bool {
	deadline := time.Now().Add(max)
	for {
		if networkApplied(n) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func networkApplied(n agentapi.GuestNetwork) bool {
	if n.IPv4CIDR != "" {
		ifi, err := net.InterfaceByName(n.Interface)
		if err != nil {
			return false
		}
		addrs, _ := ifi.Addrs()
		found := false
		for _, a := range addrs {
			if a.String() == n.IPv4CIDR {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	if n.Gateway4 != "" && !hasDefaultRouteVia(n.Interface, n.Gateway4) {
		return false
	}
	if len(n.DNS) > 0 {
		b, err := os.ReadFile("/run/systemd/resolve/resolv.conf")
		if err == nil && !strings.Contains(string(b), "nameserver "+n.DNS[0]) {
			return false
		}
	}
	return true
}

// hasDefaultRouteVia reads /proc/net/route for a default route via gw on iface.
func hasDefaultRouteVia(iface, gw string) bool {
	ip := net.ParseIP(gw).To4()
	if ip == nil {
		return false
	}
	want := fmt.Sprintf("%02X%02X%02X%02X", ip[3], ip[2], ip[1], ip[0])
	b, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == iface && f[1] == "00000000" && f[2] == want {
			return true
		}
	}
	return false
}

// newHostKeys replaces the SSH host keys and restarts sshd when it runs. Ed25519 and ECDSA
// keys take milliseconds and are ready before the copy is handed out; the RSA key (about a
// second) follows in the background, and sshd is restarted again once it exists. sshd
// reads its host keys per connection, so no copied key is served after this returns.
func newHostKeys() error {
	old, _ := filepath.Glob("/etc/ssh/ssh_host_*")
	for _, f := range old {
		_ = os.Remove(f)
	}
	for _, t := range []string{"ed25519", "ecdsa"} {
		f := "/etc/ssh/ssh_host_" + t + "_key"
		if err := runQuiet("ssh-keygen", "-q", "-t", t, "-N", "", "-C", "", "-f", f); err != nil {
			return err
		}
	}
	go func() {
		_ = runQuiet("ssh-keygen", "-A")
		_ = runQuiet("systemctl", "try-restart", "ssh.service")
	}()
	return nil
}

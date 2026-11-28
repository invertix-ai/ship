package guest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	add := func(step string, err error) {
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
	return agentapi.ReidentifyResult{OK: len(errs) == 0, Errors: errs}
}

// newMachineID writes a fresh random /etc/machine-id (systemd format: 32 hex digits).
func newMachineID() error {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	return writeFileAtomic("/etc/machine-id", []byte(hex.EncodeToString(b)+"\n"), 0o444)
}

// reconfigureNetworkd replaces the networkd unit, drops the copied addresses and lets
// networkd apply the new ones.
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
	_ = runQuiet("ip", "-4", "addr", "flush", "dev", iface)
	_ = runQuiet("ip", "-6", "addr", "flush", "dev", iface, "scope", "global")
	if err := runQuiet("networkctl", "reload"); err != nil {
		return s.applyNetwork(n)
	}
	if err := runQuiet("networkctl", "reconfigure", iface); err != nil {
		return s.applyNetwork(n)
	}
	// networkd applies asynchronously; make sure the address is there before the host
	// starts using it, falling back to setting it directly.
	if n.IPv4CIDR != "" {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if out, err := exec.Command("ip", "-4", "-o", "addr", "show", "dev", iface).Output(); err == nil && strings.Contains(string(out), " "+n.IPv4CIDR+" ") {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		return s.applyNetwork(n)
	}
	return nil
}

// newHostKeys replaces the SSH host keys and restarts sshd when it runs.
func newHostKeys() error {
	old, _ := filepath.Glob("/etc/ssh/ssh_host_*")
	for _, f := range old {
		_ = os.Remove(f)
	}
	if err := runQuiet("ssh-keygen", "-A"); err != nil {
		return err
	}
	_ = runQuiet("systemctl", "try-restart", "ssh.service")
	return nil
}

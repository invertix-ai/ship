package guest

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// runQuiet runs a command with a timeout, returning an error that includes its output.
func runQuiet(name string, args ...string) error {
	_, err := runOut(name, args...)
	return err
}

func runOut(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var buf bytes.Buffer
	c := exec.CommandContext(ctx, name, args...)
	c.Stdout, c.Stderr = &buf, &buf
	err := c.Run()
	out := strings.TrimSpace(buf.String())
	if err != nil {
		return out, &cmdError{name: name, args: args, out: out, err: err}
	}
	return out, nil
}

type cmdError struct {
	name string
	args []string
	out  string
	err  error
}

func (e *cmdError) Error() string {
	return e.name + " " + strings.Join(e.args, " ") + ": " + e.err.Error() + ": " + e.out
}

// cached memoizes a boolean probe for a few seconds; health is polled often.
type cached struct {
	mu  sync.Mutex
	at  time.Time
	val bool
}

func (c *cached) get(ttl time.Duration, f func() bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) < ttl {
		return c.val
	}
	c.val, c.at = f(), time.Now()
	return c.val
}

var dockerProbe cached

func hasDefaultRoute() bool {
	if b, err := os.ReadFile(procRoot + "/net/route"); err == nil {
		for _, line := range strings.Split(string(b), "\n")[1:] {
			if f := strings.Fields(line); len(f) > 2 && f[1] == "00000000" {
				return true
			}
		}
	}
	if b, err := os.ReadFile(procRoot + "/net/ipv6_route"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if f := strings.Fields(line); len(f) > 9 && f[0] == strings.Repeat("0", 32) && f[1] == "00" && f[9] != "lo" {
				return true
			}
		}
	}
	return false
}

func portOpen(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	setup := s.setup.status()
	s.mu.Lock()
	var gen int64
	if s.applied != nil {
		gen = s.applied.Generation
	}
	s.mu.Unlock()
	h := agentapi.Health{
		OK: true, Version: Version, BootID: bootID(), Uptime: uptimeSeconds(), Hostname: host,
		ConfigGeneration: gen, Setup: setup,
		Ready: map[string]bool{
			"agent":   true,
			"network": hasDefaultRoute(),
			"docker": dockerProbe.get(5*time.Second, func() bool {
				out, _ := runOut("systemctl", "is-active", "docker")
				return out == "active"
			}),
			"desktop": portOpen("127.0.0.1:6080"),
			"setup":   setup == nil || setup.State == "done",
		},
	}
	writeJSON(w, http.StatusOK, h)
}

// ---------- /v1/sshkeys ----------

func (s *Server) hostKeys() []string {
	files, _ := filepath.Glob(s.cfg.SSHHostKeyGlob)
	out := []string{}
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			// "type base64 comment" -> "type base64"
			fields := strings.Fields(string(b))
			if len(fields) >= 2 {
				out = append(out, fields[0]+" "+fields[1])
			}
		}
	}
	return out
}

func (s *Server) handleSSHKeys(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, agentapi.SSHInfo{OK: true, User: s.cfg.DefaultUser, HostKeys: s.hostKeys()})
}

func (s *Server) handleSSHKeyAdd(w http.ResponseWriter, r *http.Request) {
	var req api.SSHKeyRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" || strings.ContainsAny(key, "\r\n") || len(strings.Fields(key)) < 2 {
		writeErr(w, http.StatusBadRequest, "invalid_key", "key must be one OpenSSH public key line")
		return
	}
	userName := req.User
	if userName == "" {
		userName = s.cfg.DefaultUser
	}
	if err := s.addAuthorizedKeys(userName, []string{key}); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, agentapi.SSHInfo{OK: true, User: userName, HostKeys: s.hostKeys()})
}

// addAuthorizedKeys appends keys not yet present to ~/.ssh/authorized_keys of userName,
// with 0700/0600 permissions owned by the user.
func (s *Server) addAuthorizedKeys(userName string, keys []string) error {
	u, err := s.users.lookup(userName)
	if err != nil {
		return err
	}
	dir := u.Home + "/.ssh"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	path := dir + "/authorized_keys"
	cur, _ := os.ReadFile(path)
	have := map[string]bool{}
	for _, l := range strings.Split(string(cur), "\n") {
		if f := strings.Fields(l); len(f) >= 2 {
			have[keyID(f)] = true
		}
	}
	buf := string(cur)
	if buf != "" && !strings.HasSuffix(buf, "\n") {
		buf += "\n"
	}
	changed := false
	for _, k := range keys {
		k = strings.TrimSpace(k)
		f := strings.Fields(k)
		if len(f) < 2 || have[keyID(f)] {
			continue
		}
		have[keyID(f)] = true
		buf += k + "\n"
		changed = true
	}
	if changed {
		if err := writeFileAtomic(path, []byte(buf), 0o600); err != nil {
			return err
		}
	}
	_ = os.Chmod(path, 0o600)
	if s.cfg.System {
		_ = os.Lchown(dir, u.UID, u.GID)
		_ = os.Lchown(path, u.UID, u.GID)
	}
	return nil
}

// keyID identifies a key by type and blob, ignoring options and comments.
func keyID(f []string) string {
	for i := 0; i+1 < len(f); i++ {
		if strings.HasPrefix(f[i], "ssh-") || strings.HasPrefix(f[i], "ecdsa-") || strings.HasPrefix(f[i], "sk-") {
			return f[i] + " " + f[i+1]
		}
	}
	return strings.Join(f, " ")
}

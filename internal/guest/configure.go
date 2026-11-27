package guest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

func (s *Server) handleConfigure(w http.ResponseWriter, r *http.Request) {
	var c agentapi.Config
	if err := decodeBody(r, &c); err != nil {
		fail(w, err)
		return
	}
	errs := s.applyConfig(c)
	done := s.setup.start(c)
	if c.SetupBlocking || anyBlocking(c.Repos) {
		select {
		case <-done:
		case <-r.Context().Done():
			return
		}
	}
	st := s.setup.status()
	state := "done"
	if st != nil {
		state = st.State
	}
	if len(errs) > 0 {
		writeErr(w, http.StatusInternalServerError, "configure_failed", strings.Join(errs, "; "))
		return
	}
	writeJSON(w, http.StatusOK, agentapi.ConfigureResult{OK: true, Generation: c.Generation, SetupState: state})
}

func anyBlocking(repos []agentapi.GuestRepo) bool {
	for _, r := range repos {
		if r.SetupBlocking && r.SetupScript != "" {
			return true
		}
	}
	return false
}

// applyConfig applies every synchronous part of c. Each step is idempotent; failures are
// collected so one bad file does not stop the rest.
func (s *Server) applyConfig(c agentapi.Config) []string {
	var errs []string
	add := func(step string, err error) {
		if err != nil {
			errs = append(errs, step+": "+err.Error())
			s.log.Warn("configure step failed", "step", step, "err", err)
		}
	}
	if c.Hostname != "" {
		add("hostname", s.applyHostname(c.Hostname))
	}
	if c.Timezone != "" {
		add("timezone", s.applyTimezone(c.Timezone))
	}
	add("hosts", s.applyHosts(c.Hostname, c.Hosts))
	add("env", s.applyEnv(c.Env))
	for _, f := range c.Files {
		add("file "+f.Path, s.applyFile(f))
	}
	if len(c.SSHAuthorizedKeys) > 0 {
		add("authorized_keys", s.addAuthorizedKeys(s.cfg.DefaultUser, c.SSHAuthorizedKeys))
	}
	if c.Network != nil {
		add("network", s.applyNetwork(*c.Network))
	}
	if c.DesktopBackgroundPNG != "" {
		if b, err := base64.StdEncoding.DecodeString(c.DesktopBackgroundPNG); err != nil {
			add("desktop background", err)
		} else {
			add("desktop background", writeFileAtomic(filepath.Join(s.cfg.EtcShipDir, "desktop-background.png"), b, 0o644))
		}
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	add("persist", writeFileAtomic(s.cfg.configPath(), b, 0o600))
	s.mu.Lock()
	cp := c
	s.applied = &cp
	s.mu.Unlock()
	return errs
}

var hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

func (s *Server) applyHostname(h string) error {
	if !hostnameRe.MatchString(h) {
		return fmt.Errorf("invalid hostname %q", h)
	}
	// /etc/hostname is a bind mount in containers: write in place.
	if err := os.WriteFile(s.cfg.HostnameFile, []byte(h+"\n"), 0o644); err != nil {
		return err
	}
	if s.cfg.System {
		if cur, _ := os.Hostname(); cur != h {
			return runQuiet("hostname", h)
		}
	}
	return nil
}

func (s *Server) applyTimezone(tz string) error {
	if strings.Contains(tz, "..") {
		return fmt.Errorf("invalid timezone %q", tz)
	}
	if !s.cfg.System {
		return nil
	}
	zone := "/usr/share/zoneinfo/" + tz
	if _, err := os.Stat(zone); err != nil {
		return fmt.Errorf("unknown timezone %q", tz)
	}
	_ = os.Remove("/etc/localtime")
	if err := os.Symlink(zone, "/etc/localtime"); err != nil {
		return err
	}
	return os.WriteFile("/etc/timezone", []byte(tz+"\n"), 0o644)
}

const (
	hostsBegin = "# BEGIN ship-agent (managed, do not edit)"
	hostsEnd   = "# END ship-agent"
)

// renderHosts replaces the managed block of an /etc/hosts file. extras maps host name to
// address (either orientation is accepted).
func renderHosts(current, hostname string, extras map[string]string) string {
	var keep []string
	in := false
	for _, l := range strings.Split(strings.TrimRight(current, "\n"), "\n") {
		switch {
		case l == hostsBegin:
			in = true
		case l == hostsEnd:
			in = false
		case !in && l != "":
			keep = append(keep, l)
		case !in:
			keep = append(keep, l)
		}
	}
	var block []string
	if hostname != "" {
		short, _, _ := strings.Cut(hostname, ".")
		names := hostname
		if short != hostname {
			names += " " + short
		}
		block = append(block, "127.0.1.1 "+names)
	}
	names := make([]string, 0, len(extras))
	for k := range extras {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		name, addr := k, extras[k]
		if net.ParseIP(name) != nil && net.ParseIP(addr) == nil {
			name, addr = addr, name
		}
		if net.ParseIP(addr) == nil || strings.ContainsAny(name, " \t\n#") {
			continue
		}
		block = append(block, addr+" "+name)
	}
	out := strings.Join(keep, "\n")
	out = strings.TrimRight(out, "\n")
	if len(block) > 0 {
		if out != "" {
			out += "\n"
		}
		out += hostsBegin + "\n" + strings.Join(block, "\n") + "\n" + hostsEnd
	}
	return out + "\n"
}

func (s *Server) applyHosts(hostname string, extras map[string]string) error {
	cur, err := os.ReadFile(s.cfg.HostsFile)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(cur) == 0 {
		cur = []byte("127.0.0.1 localhost\n::1 localhost ip6-localhost ip6-loopback\n")
	}
	next := renderHosts(string(cur), hostname, extras)
	if next == string(cur) {
		return nil
	}
	// /etc/hosts is often a bind mount in containers: rewrite in place, not by rename.
	return os.WriteFile(s.cfg.HostsFile, []byte(next), 0o644)
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func cleanEnv(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if envKeyRe.MatchString(k) {
			out[k] = v
		}
	}
	return out
}

// shellQuote single-quotes v for POSIX shells.
func shellQuote(v string) string { return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'" }

// envFileQuote double-quotes v for systemd EnvironmentFile and parseEnvFile.
func envFileQuote(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(v) + `"`
}

// renderEnv returns the contents of /etc/ship/env and /etc/profile.d/ship.sh.
func renderEnv(env map[string]string) (envFile, profile string) {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var a, b strings.Builder
	a.WriteString("# Written by ship-agent from the sandbox configuration.\n")
	b.WriteString("# Written by ship-agent from the sandbox configuration.\n")
	for _, k := range keys {
		fmt.Fprintf(&a, "%s=%s\n", k, envFileQuote(env[k]))
		fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(env[k]))
	}
	return a.String(), b.String()
}

// ParseEnvFile reads the format written to /etc/ship/env.
func ParseEnvFile(content string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
			var sb strings.Builder
			for i := 0; i < len(v); i++ {
				if v[i] == '\\' && i+1 < len(v) {
					i++
					if v[i] == 'n' {
						sb.WriteByte('\n')
					} else {
						sb.WriteByte(v[i])
					}
					continue
				}
				sb.WriteByte(v[i])
			}
			v = sb.String()
		}
		out[k] = v
	}
	return out
}

func (s *Server) applyEnv(env map[string]string) error {
	clean := cleanEnv(env)
	envFile, profile := renderEnv(clean)
	if err := writeFileAtomic(s.cfg.envPath(), []byte(envFile), 0o644); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(s.cfg.ProfileD, "ship.sh"), []byte(profile), 0o644); err != nil {
		return err
	}
	s.mu.Lock()
	s.env = clean
	s.mu.Unlock()
	return nil
}

func (s *Server) applyFile(f agentapi.GuestFile) error {
	if f.Path == "" {
		return fmt.Errorf("path is required")
	}
	path := s.resolvePath(f.Path)
	data, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil {
		return fmt.Errorf("content is not base64: %w", err)
	}
	mode, err := parseMode(f.Mode, 0o644)
	if err != nil {
		return err
	}
	owner := f.Owner
	if owner == "" {
		owner = s.cfg.DefaultUser
	}
	if err := s.mkdirAllOwnedBy(filepath.Dir(path), owner); err != nil {
		return err
	}
	if err := writeFileAtomic(path, data, mode.Perm()); err != nil {
		return err
	}
	return s.chownTo(path, owner)
}

// mkdirAllOwnedBy creates missing parents; inside the home dir they belong to owner.
func (s *Server) mkdirAllOwnedBy(dir, owner string) error {
	var created []string
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil || d == filepath.Dir(d) {
			break
		}
		created = append(created, d)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, d := range created {
		if s.inHome(d) {
			_ = s.chownTo(d, owner)
		}
	}
	return nil
}

// networkdFile is written by the VM image's ship-config.service.
const networkdFile = "/etc/systemd/network/10-ship.network"

func (s *Server) applyNetwork(n agentapi.GuestNetwork) error {
	if !s.cfg.System {
		return nil
	}
	iface := n.Interface
	if iface == "" {
		iface = firstInterface()
	}
	if iface == "" {
		return fmt.Errorf("no network interface found")
	}
	steps := [][]string{{"link", "set", "dev", iface, "up"}}
	if n.MTU > 0 {
		steps = append(steps, []string{"link", "set", "dev", iface, "mtu", fmt.Sprint(n.MTU)})
	}
	if n.IPv4CIDR != "" {
		steps = append(steps, []string{"addr", "replace", n.IPv4CIDR, "dev", iface})
	}
	if n.Gateway4 != "" {
		steps = append(steps, []string{"route", "replace", "default", "via", n.Gateway4, "dev", iface})
	}
	if n.IPv6CIDR != "" {
		steps = append(steps, []string{"-6", "addr", "replace", n.IPv6CIDR, "dev", iface})
	}
	if n.Gateway6 != "" {
		steps = append(steps, []string{"-6", "route", "replace", "default", "via", n.Gateway6, "dev", iface})
	}
	for _, args := range steps {
		if err := runQuiet("ip", args...); err != nil {
			return err
		}
	}
	// When the VM image configures networkd (cloud-hypervisor driver), DNS belongs to
	// networkd + resolved: do not replace resolv.conf.
	if _, err := os.Stat(networkdFile); err == nil {
		return nil
	}
	if len(n.DNS) > 0 {
		var b strings.Builder
		b.WriteString("# Written by ship-agent\n")
		for _, d := range n.DNS {
			if net.ParseIP(d) != nil {
				b.WriteString("nameserver " + d + "\n")
			}
		}
		b.WriteString("options edns0 trust-ad\n")
		if fi, err := os.Lstat(s.cfg.ResolvConf); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(s.cfg.ResolvConf) // usually the systemd-resolved stub
		}
		if err := os.WriteFile(s.cfg.ResolvConf, []byte(b.String()), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// firstInterface returns the first physical-looking interface in /sys/class/net.
func firstInterface() string {
	ents, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range ents {
		n := e.Name()
		if n == "lo" || strings.HasPrefix(n, "docker") || strings.HasPrefix(n, "veth") || strings.HasPrefix(n, "br-") || strings.HasPrefix(n, "virbr") {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

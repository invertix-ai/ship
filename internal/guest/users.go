package guest

import (
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

type userInfo struct {
	Name   string
	UID    int
	GID    int
	Home   string
	Shell  string
	Groups []uint32
}

type userCache struct {
	cfg Config
	mu  sync.Mutex
	m   map[string]*userInfo
}

func newUserCache(cfg Config) *userCache { return &userCache{cfg: cfg, m: map[string]*userInfo{}} }

// lookup resolves a user name ("" means the default user). Without System (tests) every
// name maps to the current process user with the configured home dir.
func (c *userCache) lookup(name string) (*userInfo, error) {
	if name == "" {
		name = c.cfg.DefaultUser
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if u, ok := c.m[name]; ok {
		return u, nil
	}
	var u *userInfo
	if !c.cfg.System {
		home := c.cfg.HomeDir
		if name == "root" {
			home = filepath.Dir(filepath.Dir(c.cfg.HomeDir)) // temp root
		}
		u = &userInfo{Name: name, UID: os.Getuid(), GID: os.Getgid(), Home: home, Shell: "/bin/bash"}
	} else {
		pu, err := user.Lookup(name)
		if err != nil {
			return nil, errf(http.StatusBadRequest, "invalid_user", "unknown user %q", name)
		}
		uid, _ := strconv.Atoi(pu.Uid)
		gid, _ := strconv.Atoi(pu.Gid)
		u = &userInfo{Name: name, UID: uid, GID: gid, Home: pu.HomeDir, Shell: loginShell(name)}
		if gids, err := pu.GroupIds(); err == nil {
			for _, g := range gids {
				if n, err := strconv.Atoi(g); err == nil {
					u.Groups = append(u.Groups, uint32(n))
				}
			}
		}
		if name == c.cfg.DefaultUser {
			u.Home = c.cfg.HomeDir
		}
	}
	c.m[name] = u
	return u, nil
}

// loginShell reads the shell from /etc/passwd, defaulting to bash.
func loginShell(name string) string {
	b, err := os.ReadFile("/etc/passwd")
	if err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Split(line, ":")
			if len(f) == 7 && f[0] == name && f[6] != "" && !strings.HasSuffix(f[6], "nologin") {
				return f[6]
			}
		}
	}
	return "/bin/bash"
}

// sysProcAttr starts a child in its own process group (or session) as user u.
func (s *Server) sysProcAttr(u *userInfo, session bool) *syscall.SysProcAttr {
	a := &syscall.SysProcAttr{}
	if session {
		a.Setsid = true
	} else {
		a.Setpgid = true
	}
	if s.cfg.System && u.UID != os.Geteuid() {
		a.Credential = &syscall.Credential{Uid: uint32(u.UID), Gid: uint32(u.GID), Groups: u.Groups}
	}
	return a
}

// baseEnv is the environment for a command run as u: config env, then HOME/USER/PATH.
func (s *Server) baseEnv(u *userInfo, extra map[string]string) []string {
	s.mu.Lock()
	m := make(map[string]string, len(s.env)+len(extra)+8)
	for k, v := range s.env {
		m[k] = v
	}
	s.mu.Unlock()
	path := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/snap/bin"
	if u.Name != "root" {
		path = u.Home + "/.local/bin:" + path
	}
	m["HOME"] = u.Home
	m["USER"] = u.Name
	m["LOGNAME"] = u.Name
	m["SHELL"] = u.Shell
	m["PATH"] = path
	if _, ok := m["LANG"]; !ok {
		m["LANG"] = "C.UTF-8"
	}
	for k, v := range extra {
		m[k] = v
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

// inHome reports whether p is the user home or below it.
func (s *Server) inHome(p string) bool {
	h := filepath.Clean(s.cfg.HomeDir)
	return p == h || strings.HasPrefix(p, h+"/")
}

// chownUser gives p to the default user when it lives in the home dir (root agent only).
func (s *Server) chownUser(p string) {
	if !s.cfg.System || !s.inHome(p) {
		return
	}
	u, err := s.users.lookup("")
	if err != nil {
		return
	}
	_ = os.Lchown(p, u.UID, u.GID)
}

// chownTo sets the owner of p to the named user (System only).
func (s *Server) chownTo(p, owner string) error {
	if !s.cfg.System {
		return nil
	}
	u, err := s.users.lookup(owner)
	if err != nil {
		return err
	}
	return os.Lchown(p, u.UID, u.GID)
}

// mkdirAllOwned is mkdir -p that chowns every directory it creates inside the home dir.
func (s *Server) mkdirAllOwned(dir string, perm os.FileMode) error {
	dir = filepath.Clean(dir)
	var created []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil {
			break
		}
		created = append(created, d)
		if d == filepath.Dir(d) {
			break
		}
	}
	if err := os.MkdirAll(dir, perm); err != nil {
		return err
	}
	for _, d := range created {
		s.chownUser(d)
	}
	return nil
}

func parseMode(s string, def os.FileMode) (os.FileMode, error) {
	if s == "" {
		return def, nil
	}
	n, err := strconv.ParseUint(strings.TrimPrefix(s, "0o"), 8, 32)
	if err != nil || n > 0o7777 {
		return 0, errf(http.StatusBadRequest, "invalid_mode", "invalid mode %q", s)
	}
	m := os.FileMode(n & 0o777)
	if n&0o4000 != 0 {
		m |= os.ModeSetuid
	}
	if n&0o2000 != 0 {
		m |= os.ModeSetgid
	}
	if n&0o1000 != 0 {
		m |= os.ModeSticky
	}
	return m, nil
}

func formatMode(m os.FileMode) string {
	n := uint32(m.Perm())
	if m&os.ModeSetuid != 0 {
		n |= 0o4000
	}
	if m&os.ModeSetgid != 0 {
		n |= 0o2000
	}
	if m&os.ModeSticky != 0 {
		n |= 0o1000
	}
	return fmt.Sprintf("%04o", n)
}

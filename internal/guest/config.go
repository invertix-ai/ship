// Package guest implements ship-agent, the daemon that runs as root inside every sandbox
// and serves the protocol in pkg/agentapi.
package guest

import (
	"os"
	"path/filepath"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// Version is set by the linker (-ldflags "-X .../internal/guest.Version=...").
var Version = "dev"

// Config holds every path and switch the agent uses. Production uses DefaultConfig; tests
// point everything at a temp dir so they run unprivileged on macOS.
type Config struct {
	HomeDir        string // /home/user
	DefaultUser    string // user
	StateDir       string // /var/lib/ship-agent
	TokenPath      string // /etc/ship/agent-token
	Token          string // overrides TokenPath when set (SHIP_AGENT_TOKEN)
	EtcShipDir     string // /etc/ship (config.json, env)
	ProfileD       string // /etc/profile.d
	HostsFile      string // /etc/hosts
	HostnameFile   string // /etc/hostname
	ResolvConf     string // /etc/resolv.conf
	SSHHostKeyGlob string // /etc/ssh/ssh_host_*_key.pub

	// System enables actions that touch the real machine: sethostname, ip, systemctl,
	// chown, switching users. Off in tests.
	System bool
	// NoPower disables /v1/shutdown actually powering off (tests).
	NoPower bool
}

// DefaultConfig is the production configuration.
func DefaultConfig() Config {
	return Config{
		HomeDir:        agentapi.HomeDir,
		DefaultUser:    agentapi.DefaultUser,
		StateDir:       agentapi.StateDir,
		TokenPath:      agentapi.TokenPath,
		Token:          os.Getenv("SHIP_AGENT_TOKEN"),
		EtcShipDir:     filepath.Dir(agentapi.ConfigPath),
		ProfileD:       "/etc/profile.d",
		HostsFile:      "/etc/hosts",
		HostnameFile:   "/etc/hostname",
		ResolvConf:     "/etc/resolv.conf",
		SSHHostKeyGlob: "/etc/ssh/ssh_host_*_key.pub",
		System:         os.Geteuid() == 0,
	}
}

// TestConfig returns a Config rooted at dir with System off.
func TestConfig(dir, token string) Config {
	j := func(p ...string) string { return filepath.Join(append([]string{dir}, p...)...) }
	c := Config{
		HomeDir:        j("home", "user"),
		DefaultUser:    agentapi.DefaultUser,
		StateDir:       j("var", "lib", "ship-agent"),
		TokenPath:      j("etc", "ship", "agent-token"),
		Token:          token,
		EtcShipDir:     j("etc", "ship"),
		ProfileD:       j("etc", "profile.d"),
		HostsFile:      j("etc", "hosts"),
		HostnameFile:   j("etc", "hostname"),
		ResolvConf:     j("etc", "resolv.conf"),
		SSHHostKeyGlob: j("etc", "ssh", "ssh_host_*_key.pub"),
		NoPower:        true,
	}
	for _, d := range []string{c.HomeDir, c.StateDir, c.EtcShipDir, c.ProfileD, j("etc", "ssh")} {
		_ = os.MkdirAll(d, 0o755)
	}
	return c
}

func (c Config) configPath() string { return filepath.Join(c.EtcShipDir, "config.json") }
func (c Config) envPath() string    { return filepath.Join(c.EtcShipDir, "env") }
func (c Config) procDir() string    { return filepath.Join(c.StateDir, "processes") }
func (c Config) historyDir() string { return filepath.Join(c.StateDir, "history") }
func (c Config) setupLog() string   { return filepath.Join(c.StateDir, "setup.log") }
func (c Config) setupState() string { return filepath.Join(c.StateDir, "setup.json") }

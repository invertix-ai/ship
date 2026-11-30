// Package config loads the shipd configuration: a YAML file (default /etc/ship/shipd.yaml)
// with SHIP_* environment overrides applied on top, then defaults for anything unset.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const DefaultPath = "/etc/ship/shipd.yaml"

// Size is one machine type with its price.
type Size struct {
	VCPU         int     `yaml:"vcpu"`
	MemoryGB     int     `yaml:"memoryGB"`
	DiskGB       int     `yaml:"diskGB"`
	PricePerHour float64 `yaml:"pricePerHour"`
}

// Plan holds account limits. Zero means unlimited for the start windows and concurrency.
type Plan struct {
	Concurrency     int `yaml:"concurrency"`
	StartsPerMinute int `yaml:"startsPerMinute"`
	StartsPerHour   int `yaml:"startsPerHour"`
	StartsPerDay    int `yaml:"startsPerDay"`
	// IncludedSeconds is the monthly allowance in seconds of the default machine type;
	// other types count by their price multiplier. Use past it is billed at the type price.
	IncludedSeconds int64 `yaml:"includedSeconds"`
	SavedSnapshots  int   `yaml:"savedSnapshots"`
	// PricePerMonth is the subscription price in USD (informational; reported by /limits).
	PricePerMonth float64 `yaml:"pricePerMonth"`
	// Egress limits outbound network of sandboxes on this plan (abuse protection).
	Egress Egress `yaml:"egress"`
	// CPUGuard stops sandboxes that keep every vCPU busy for a long time (mining).
	CPUGuard CPUGuard `yaml:"cpuGuard"`
}

// Egress of a plan. Mode "open" (default) lets users choose any network policy.
// Mode "restricted" forces allow-list mode: sandboxes reach only Allow (plus the Ship API
// and public URL hosts) and up to MaxUserDomains domains the user adds; open mode and
// IP or CIDR entries are refused.
type Egress struct {
	Mode           string   `yaml:"mode"`
	Allow          []string `yaml:"allow"`          // default DefaultEgressAllow()
	MaxUserDomains int      `yaml:"maxUserDomains"` // default 20; -1 = none
}

// Restricted reports whether the plan forces an allow list.
func (e Egress) Restricted() bool { return e.Mode == "restricted" }

// CPUGuard stops a sandbox whose average CPU use (share of its vCPUs, measured on the host)
// stays at or above Threshold over Window. Zero Threshold turns it off.
type CPUGuard struct {
	Threshold float64       `yaml:"threshold"` // e.g. 0.9
	Window    time.Duration `yaml:"window"`    // default 30m
}

// Enabled reports whether the guard is on.
func (g CPUGuard) Enabled() bool { return g.Threshold > 0 }

// DefaultEgressAllow is what restricted plans may reach: code hosts, package registries,
// OS mirrors, container registries, model hubs and AI APIs.
func DefaultEgressAllow() []string {
	return []string{
		"github.com", "*.github.com", "*.githubusercontent.com", "ghcr.io", "*.ghcr.io",
		"gitlab.com", "*.gitlab.com", "bitbucket.org",
		"registry.npmjs.org", "*.npmjs.org", "registry.yarnpkg.com", "nodejs.org", "deb.nodesource.com",
		"pypi.org", "*.pypi.org", "files.pythonhosted.org", "*.pythonhosted.org", "astral.sh", "*.astral.sh",
		"proxy.golang.org", "sum.golang.org", "go.dev", "*.go.dev", "storage.googleapis.com",
		"crates.io", "*.crates.io", "static.rust-lang.org", "sh.rustup.rs",
		"rubygems.org", "*.rubygems.org", "repo.maven.apache.org", "repo1.maven.org", "*.gradle.org",
		"archive.ubuntu.com", "*.archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com",
		"*.launchpadcontent.net", "deb.debian.org", "dl-cdn.alpinelinux.org",
		"registry-1.docker.io", "auth.docker.io", "*.docker.io", "*.docker.com", "quay.io", "*.quay.io",
		"huggingface.co", "*.huggingface.co", "*.hf.co",
		"api.anthropic.com", "api.openai.com", "generativelanguage.googleapis.com", "openrouter.ai",
	}
}

type Defaults struct {
	TTLSeconds       int           `yaml:"ttlSeconds"`
	KeepWarm         time.Duration `yaml:"keepWarm"`
	SnapshotInterval time.Duration `yaml:"snapshotInterval"`
	Retention        time.Duration `yaml:"retention"`
	Type             string        `yaml:"type"`
	Image            string        `yaml:"image"`
	Plan             string        `yaml:"plan"`
	// ReadyTimeout bounds how long a start waits for the guest agent.
	ReadyTimeout time.Duration `yaml:"readyTimeout"`
}

type Admin struct {
	// Login of the bootstrap admin created on first start (default "admin").
	Login string `yaml:"login"`
	// Password, optional. When empty the admin can only use the bootstrap API key.
	Password string `yaml:"password"`
}

type Config struct {
	Listen string `yaml:"listen"` // e.g. ":8080"
	// PublicURL is the base URL clients use for the API and dashboard (no trailing slash).
	PublicURL string `yaml:"publicURL"`
	// SandboxAPIURL is the API base reachable from inside sandboxes (SHIP_API_URL).
	// Defaults to PublicURL.
	SandboxAPIURL string `yaml:"sandboxAPIURL"`
	// HostDomain is the parent domain of public port URLs: <sub>-<port>.<HostDomain>.
	// May include a port for local development (e.g. "localhost:8080").
	HostDomain string `yaml:"hostDomain"`
	// PublicScheme of port URLs ("https" by default, "http" when PublicURL is http).
	PublicScheme string `yaml:"publicScheme"`
	DataDir      string `yaml:"dataDir"`
	Driver       string `yaml:"driver"` // docker | cloudhypervisor
	// DriverOptions are passed through to the driver constructor unchanged.
	DriverOptions map[string]any  `yaml:"driverOptions"`
	MasterKeyFile string          `yaml:"masterKeyFile"`
	Sizes         map[string]Size `yaml:"sizes"`
	Plans         map[string]Plan `yaml:"plans"`
	Defaults      Defaults        `yaml:"defaults"`
	OpenSignup    bool            `yaml:"openSignup"`
	// Google turns on "Sign in with Google" (OpenID Connect) when ClientID is set.
	Google Google `yaml:"google"`
	// AllowedEmailDomains limits Google sign-in to accounts of these Google Workspace
	// domains (for example [invertix.ai]); they may create accounts without openSignup.
	// Empty: any verified Google account may sign in, and new accounts need openSignup.
	AllowedEmailDomains []string `yaml:"allowedEmailDomains"`
	// EmailDomainPlans puts Google Workspace accounts of a domain on a plan, for example
	// {invertix.ai: unlimited} so your own team has no free-plan network or CPU limits.
	// Applied when the account is created and at every Google sign-in while the account is
	// on the default plan. Needs a verified Workspace identity (hd claim and email domain).
	EmailDomainPlans map[string]string `yaml:"emailDomainPlans"`
	Admin            Admin             `yaml:"admin"`
	// DocsDir is served at /llms.txt and /docs/* when it exists.
	DocsDir string `yaml:"docsDir"`
	// RawPortRange is the host port range shipd uses for raw tcp ports ("20000-20999").
	RawPortRange string `yaml:"rawPortRange"`
	// TrustProxy makes shipd honor X-Forwarded-For / X-Forwarded-Proto (behind Caddy).
	TrustProxy bool `yaml:"trustProxy"`
	// CI configures Ship CI (GitHub Actions runners on sandboxes).
	CI CI `yaml:"ci"`
	// Nodes are remote hosts running `shipd node` that this control plane schedules
	// sandboxes on, next to the local driver (or instead of it with driver: none).
	Nodes []NodeRef `yaml:"nodes"`
	// Placement picks a node for a new sandbox: "spread" (most free memory first, best
	// for latency) or "pack" (fullest node that still fits first, so idle hosts empty out
	// and can be removed; best for cost). Default spread.
	Placement string `yaml:"placement"`
	// Node configures `shipd node` (only read on node hosts).
	Node NodeServer `yaml:"node"`
	// Legal fills the terms of service, acceptable use policy and abuse page served at
	// /terms, /acceptable-use and /abuse.
	Legal Legal `yaml:"legal"`
}

// Legal identifies the operator of this Ship service.
type Legal struct {
	Operator     string `yaml:"operator"`     // company or person running the service
	Contact      string `yaml:"contact"`      // general contact email
	AbuseEmail   string `yaml:"abuseEmail"`   // where abuse reports go
	Jurisdiction string `yaml:"jurisdiction"` // governing law, e.g. "Germany"
	Effective    string `yaml:"effective"`    // date the terms take effect, e.g. 2026-12-01
}

// NodeRef is a remote node as seen from the control plane. `shipd node info` on the node
// prints this block.
type NodeRef struct {
	Name string `yaml:"name"`
	URL  string `yaml:"url"` // https://host:7070
	// Token (or TokenFile) is the node token (<node dataDir>/node.token).
	Token     string `yaml:"token"`
	TokenFile string `yaml:"tokenFile"`
	// Fingerprint pins the node certificate ("sha256:<hex>"). Empty: verify the
	// certificate with the system roots instead.
	Fingerprint string `yaml:"fingerprint"`
	// Insecure allows http:// for nodes on a private encrypted network (WireGuard).
	Insecure bool `yaml:"insecure"`
	// OnDemand powers the node's host on when a sandbox needs it and off when idle.
	OnDemand *OnDemand `yaml:"onDemand"`
}

// OnDemand describes how the control plane powers a node's host on and off. The host must
// start `shipd node` at boot and keep its disks (and its address) across power cycles: on
// EC2, use the private IP in the node URL, which stays the same across stop and start.
type OnDemand struct {
	// Provider is "ec2" (InstanceID, Region; credentials from the usual AWS chain: the
	// instance role, env or ~/.aws) or "command" (PowerOn and PowerOff run with sh -c).
	Provider   string `yaml:"provider"`
	InstanceID string `yaml:"instanceId"`
	Region     string `yaml:"region"`
	PowerOn    string `yaml:"powerOn"`
	PowerOff   string `yaml:"powerOff"`
	// IdleAfter powers the host off after this long without machines (default 15m).
	IdleAfter time.Duration `yaml:"idleAfter"`
	// StartTimeout is how long a boot waits for the host to answer (default 5m).
	StartTimeout time.Duration `yaml:"startTimeout"`
}

// NodeServer configures a node host (`shipd node`).
type NodeServer struct {
	// Name the node reports (default: hostname).
	Name string `yaml:"name"`
	// Listen is where the control plane reaches the node (default ":7070").
	Listen string `yaml:"listen"`
	// TokenFile holds the node token, created on first start (default <dataDir>/node.token).
	TokenFile string `yaml:"tokenFile"`
	// CertFile and KeyFile hold the TLS certificate; a self-signed one is created on first
	// start (default <dataDir>/node.crt and node.key).
	CertFile string `yaml:"certFile"`
	KeyFile  string `yaml:"keyFile"`
	// ControlPlaneURL is the Ship API that sandboxes on this node talk to through
	// ship.internal (usually the control plane's publicURL). Empty: no guest proxy.
	ControlPlaneURL string `yaml:"controlPlaneURL"`
	// GuestListen is where the guest proxy listens; it must match the driver's apiPort
	// (default ":8080").
	GuestListen string `yaml:"guestListen"`
}

// Google is the OAuth client of "Sign in with Google". Its redirect URI is
// <publicURL>/api/v1/auth/google/callback.
type Google struct {
	ClientID     string `yaml:"clientID"`
	ClientSecret string `yaml:"clientSecret"`
	// ClientSecretFile holds the secret instead of ClientSecret.
	ClientSecretFile string `yaml:"clientSecretFile"`
}

// CI holds the GitHub App of Ship CI. Everything is optional: without an App, repos can
// still be connected with a personal access token.
type CI struct {
	GitHubAppID             int64  `yaml:"githubAppID"`
	GitHubAppSlug           string `yaml:"githubAppSlug"`
	GitHubAppPrivateKeyFile string `yaml:"githubAppPrivateKeyFile"`
	// WebhookSecret of the App; default: derived from the master key.
	WebhookSecret string `yaml:"webhookSecret"`
}

// DefaultSizes are the machine types offered when the config has none.
func DefaultSizes() map[string]Size {
	return map[string]Size{
		"small":   {VCPU: 2, MemoryGB: 4, DiskGB: 51, PricePerHour: 0.015},
		"default": {VCPU: 4, MemoryGB: 8, DiskGB: 51, PricePerHour: 0.03},
		"large":   {VCPU: 8, MemoryGB: 16, DiskGB: 111, PricePerHour: 0.06},
		"xlarge":  {VCPU: 16, MemoryGB: 32, DiskGB: 251, PricePerHour: 0.12},
	}
}

func DefaultPlans() map[string]Plan {
	return map[string]Plan{
		// free: outbound limited to an allow list and the CPU guard on (docs/abuse.md).
		"free": {Concurrency: 5, StartsPerMinute: 30, StartsPerHour: 300, StartsPerDay: 2000, IncludedSeconds: 0, SavedSnapshots: 10,
			Egress: Egress{Mode: "restricted"}, CPUGuard: CPUGuard{Threshold: 0.9, Window: 30 * time.Minute}},
		// pro: $10/month with 200 default-size hours, then the type price per hour
		// (default $0.03/h). See docs/pricing.md for the unit economics.
		"pro":       {Concurrency: 10, StartsPerMinute: 60, StartsPerHour: 600, StartsPerDay: 5000, IncludedSeconds: 200 * 3600, SavedSnapshots: 50, PricePerMonth: 10},
		"unlimited": {},
	}
}

// Load reads path (missing file is fine when path is the default), applies env overrides
// and defaults, and validates.
func Load(path string) (*Config, error) {
	c := &Config{}
	explicit := path != ""
	if path == "" {
		path = DefaultPath
	}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := yaml.Unmarshal(b, c); err != nil {
			return nil, fmt.Errorf("config %s: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist) && !explicit:
	default:
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := c.applyEnv(os.Getenv); err != nil {
		return nil, err
	}
	c.ApplyDefaults()
	return c, c.Validate()
}

func (c *Config) applyEnv(get func(string) string) error {
	str := map[string]*string{
		"SHIP_LISTEN":                    &c.Listen,
		"SHIP_PUBLIC_URL":                &c.PublicURL,
		"SHIP_SANDBOX_API_URL":           &c.SandboxAPIURL,
		"SHIP_HOST_DOMAIN":               &c.HostDomain,
		"SHIP_PUBLIC_SCHEME":             &c.PublicScheme,
		"SHIP_DATA_DIR":                  &c.DataDir,
		"SHIP_DRIVER":                    &c.Driver,
		"SHIP_MASTER_KEY_FILE":           &c.MasterKeyFile,
		"SHIP_DOCS_DIR":                  &c.DocsDir,
		"SHIP_ADMIN_LOGIN":               &c.Admin.Login,
		"SHIP_ADMIN_PASSWORD":            &c.Admin.Password,
		"SHIP_DEFAULT_IMAGE":             &c.Defaults.Image,
		"SHIP_DEFAULT_PLAN":              &c.Defaults.Plan,
		"SHIP_RAW_PORT_RANGE":            &c.RawPortRange,
		"SHIP_CI_GITHUB_APP_SLUG":        &c.CI.GitHubAppSlug,
		"SHIP_CI_GITHUB_APP_PRIVATE_KEY": &c.CI.GitHubAppPrivateKeyFile,
		"SHIP_CI_WEBHOOK_SECRET":         &c.CI.WebhookSecret,
		"SHIP_GOOGLE_CLIENT_ID":          &c.Google.ClientID,
		"SHIP_GOOGLE_CLIENT_SECRET":      &c.Google.ClientSecret,
		"SHIP_GOOGLE_CLIENT_SECRET_FILE": &c.Google.ClientSecretFile,
	}
	for k, p := range str {
		if v := get(k); v != "" {
			*p = v
		}
	}
	if v := get("SHIP_OPEN_SIGNUP"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("SHIP_OPEN_SIGNUP: %w", err)
		}
		c.OpenSignup = b
	}
	if v := get("SHIP_ALLOWED_EMAIL_DOMAINS"); v != "" {
		c.AllowedEmailDomains = strings.Split(v, ",")
	}
	if v := get("SHIP_TRUST_PROXY"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("SHIP_TRUST_PROXY: %w", err)
		}
		c.TrustProxy = b
	}
	durs := map[string]*time.Duration{
		"SHIP_KEEP_WARM":         &c.Defaults.KeepWarm,
		"SHIP_SNAPSHOT_INTERVAL": &c.Defaults.SnapshotInterval,
		"SHIP_RETENTION":         &c.Defaults.Retention,
		"SHIP_READY_TIMEOUT":     &c.Defaults.ReadyTimeout,
	}
	for k, p := range durs {
		if v := get(k); v != "" {
			d, err := ParseDuration(v)
			if err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
			*p = d
		}
	}
	if v := get("SHIP_CI_GITHUB_APP_ID"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("SHIP_CI_GITHUB_APP_ID: %w", err)
		}
		c.CI.GitHubAppID = n
	}
	if v := get("SHIP_DEFAULT_TTL"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("SHIP_DEFAULT_TTL: %w", err)
		}
		c.Defaults.TTLSeconds = n
	}
	// SHIP_DRIVER_OPT_<NAME>=value adds a driver option (name lowercased).
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(k, "SHIP_DRIVER_OPT_") || get(k) == "" {
			continue
		}
		if c.DriverOptions == nil {
			c.DriverOptions = map[string]any{}
		}
		c.DriverOptions[strings.ToLower(strings.TrimPrefix(k, "SHIP_DRIVER_OPT_"))] = v
	}
	return nil
}

// ApplyDefaults fills every unset field.
func (c *Config) ApplyDefaults() {
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.PublicURL == "" {
		host := c.Listen
		if strings.HasPrefix(host, ":") {
			host = "localhost" + host
		}
		c.PublicURL = "http://" + host
	}
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	if c.SandboxAPIURL == "" {
		c.SandboxAPIURL = c.PublicURL
	}
	if c.HostDomain == "" {
		if u, err := url.Parse(c.PublicURL); err == nil {
			c.HostDomain = u.Host
		}
	}
	if c.PublicScheme == "" {
		if strings.HasPrefix(c.PublicURL, "http://") {
			c.PublicScheme = "http"
		} else {
			c.PublicScheme = "https"
		}
	}
	if c.DataDir == "" {
		c.DataDir = "/var/lib/ship"
	}
	if c.Driver == "" {
		c.Driver = "docker"
	}
	if c.MasterKeyFile == "" {
		c.MasterKeyFile = filepath.Join(c.DataDir, "master.key")
	}
	if len(c.Sizes) == 0 {
		c.Sizes = DefaultSizes()
	}
	if len(c.Plans) == 0 {
		c.Plans = DefaultPlans()
	}
	d := &c.Defaults
	if d.TTLSeconds == 0 {
		d.TTLSeconds = 3600
	}
	if d.KeepWarm == 0 {
		d.KeepWarm = 10 * time.Minute
	}
	if d.SnapshotInterval == 0 {
		d.SnapshotInterval = 60 * time.Second
	}
	if d.Retention == 0 {
		d.Retention = 14 * 24 * time.Hour
	}
	if d.Type == "" {
		d.Type = "default"
	}
	if d.Image == "" {
		d.Image = "ubuntu-24.04"
	}
	if d.Plan == "" {
		d.Plan = "free"
	}
	if d.ReadyTimeout == 0 {
		d.ReadyTimeout = 3 * time.Minute
	}
	if c.Admin.Login == "" {
		c.Admin.Login = "admin"
	}
	if c.RawPortRange == "" {
		c.RawPortRange = "20000-20999"
	}
	if c.Placement == "" {
		c.Placement = "spread"
	}
	if c.Legal.Operator == "" {
		c.Legal.Operator = "the operator of this Ship service"
	}
	if c.Legal.AbuseEmail == "" {
		if u, err := url.Parse(c.PublicURL); err == nil && strings.Contains(u.Hostname(), ".") && net.ParseIP(u.Hostname()) == nil {
			c.Legal.AbuseEmail = "abuse@" + strings.TrimPrefix(u.Hostname(), "api.")
		}
	}
	if c.Legal.Contact == "" {
		c.Legal.Contact = c.Legal.AbuseEmail
	}
	for name, p := range c.Plans {
		if p.Egress.Mode == "" {
			p.Egress.Mode = "open"
		}
		if p.Egress.Restricted() && p.Egress.Allow == nil {
			p.Egress.Allow = DefaultEgressAllow()
		}
		if p.Egress.MaxUserDomains == 0 {
			p.Egress.MaxUserDomains = 20
		}
		if p.CPUGuard.Enabled() && p.CPUGuard.Window == 0 {
			p.CPUGuard.Window = 30 * time.Minute
		}
		c.Plans[name] = p
	}
	n := &c.Node
	if n.Listen == "" {
		n.Listen = ":7070"
	}
	if n.TokenFile == "" {
		n.TokenFile = filepath.Join(c.DataDir, "node.token")
	}
	if n.CertFile == "" {
		n.CertFile = filepath.Join(c.DataDir, "node.crt")
	}
	if n.KeyFile == "" {
		n.KeyFile = filepath.Join(c.DataDir, "node.key")
	}
	if n.GuestListen == "" {
		n.GuestListen = ":8080"
	}
}

func (c *Config) Validate() error {
	if c.Driver != "docker" && c.Driver != "cloudhypervisor" && c.Driver != "fake" && c.Driver != "none" {
		return fmt.Errorf("config: unknown driver %q (docker | cloudhypervisor | none)", c.Driver)
	}
	if c.Placement != "spread" && c.Placement != "pack" {
		return fmt.Errorf("config: placement %q: want spread or pack", c.Placement)
	}
	names := map[string]bool{}
	for i := range c.Nodes {
		n := &c.Nodes[i]
		if n.Name == "" || n.URL == "" {
			return fmt.Errorf("config: nodes[%d]: name and url are required", i)
		}
		if names[n.Name] {
			return fmt.Errorf("config: nodes: duplicate name %q", n.Name)
		}
		names[n.Name] = true
		if n.Token == "" && n.TokenFile != "" {
			b, err := os.ReadFile(n.TokenFile)
			if err != nil {
				return fmt.Errorf("config: nodes[%s].tokenFile: %w", n.Name, err)
			}
			n.Token = strings.TrimSpace(string(b))
		}
		if n.Token == "" {
			return fmt.Errorf("config: nodes[%s]: token or tokenFile is required", n.Name)
		}
		if od := n.OnDemand; od != nil {
			switch od.Provider {
			case "ec2":
				if od.InstanceID == "" {
					return fmt.Errorf("config: nodes[%s].onDemand: instanceId is required for provider ec2", n.Name)
				}
			case "command":
				if od.PowerOn == "" || od.PowerOff == "" {
					return fmt.Errorf("config: nodes[%s].onDemand: powerOn and powerOff are required for provider command", n.Name)
				}
			default:
				return fmt.Errorf("config: nodes[%s].onDemand.provider %q: want ec2 or command", n.Name, od.Provider)
			}
			if od.IdleAfter < 0 || od.StartTimeout < 0 {
				return fmt.Errorf("config: nodes[%s].onDemand: idleAfter and startTimeout must not be negative", n.Name)
			}
		}
	}
	for name, p := range c.Plans {
		if p.Egress.Mode != "open" && p.Egress.Mode != "restricted" {
			return fmt.Errorf("config: plans.%s.egress.mode %q: want open or restricted", name, p.Egress.Mode)
		}
		if p.CPUGuard.Threshold < 0 || p.CPUGuard.Threshold > 1 {
			return fmt.Errorf("config: plans.%s.cpuGuard.threshold %v: want 0 (off) to 1", name, p.CPUGuard.Threshold)
		}
		if p.CPUGuard.Enabled() && p.CPUGuard.Window < 5*time.Minute {
			return fmt.Errorf("config: plans.%s.cpuGuard.window %s: want at least 5m", name, p.CPUGuard.Window)
		}
	}
	if c.Driver == "none" && len(c.Nodes) == 0 {
		return fmt.Errorf("config: driver none runs no sandboxes locally, so at least one entry in nodes is required")
	}
	if _, ok := c.Sizes[c.Defaults.Type]; !ok {
		return fmt.Errorf("config: default type %q is not in sizes", c.Defaults.Type)
	}
	if _, ok := c.Plans[c.Defaults.Plan]; !ok {
		return fmt.Errorf("config: default plan %q is not in plans", c.Defaults.Plan)
	}
	if _, _, err := c.RawPorts(); err != nil {
		return err
	}
	for i, d := range c.AllowedEmailDomains {
		d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@"))
		if d == "" || strings.ContainsAny(d, "@/ ") || !strings.Contains(d, ".") {
			return fmt.Errorf("config: allowedEmailDomains: %q is not a domain", c.AllowedEmailDomains[i])
		}
		c.AllowedEmailDomains[i] = d
	}
	if len(c.EmailDomainPlans) > 0 {
		m := make(map[string]string, len(c.EmailDomainPlans))
		for d, pl := range c.EmailDomainPlans {
			d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@"))
			if d == "" || strings.ContainsAny(d, "@/ ") || !strings.Contains(d, ".") {
				return fmt.Errorf("config: emailDomainPlans: %q is not a domain", d)
			}
			if _, ok := c.Plans[pl]; !ok {
				return fmt.Errorf("config: emailDomainPlans.%s: unknown plan %q", d, pl)
			}
			m[d] = pl
		}
		c.EmailDomainPlans = m
	}
	if c.Google.ClientSecret == "" && c.Google.ClientSecretFile != "" {
		b, err := os.ReadFile(c.Google.ClientSecretFile)
		if err != nil {
			return fmt.Errorf("config: google.clientSecretFile: %w", err)
		}
		c.Google.ClientSecret = strings.TrimSpace(string(b))
	}
	if c.Google.ClientID != "" && c.Google.ClientSecret == "" {
		return fmt.Errorf("config: google.clientID is set but the client secret is missing")
	}
	return nil
}

// RawPorts parses RawPortRange.
func (c *Config) RawPorts() (lo, hi int, err error) {
	a, b, ok := strings.Cut(c.RawPortRange, "-")
	if !ok {
		return 0, 0, fmt.Errorf("config: rawPortRange %q: want lo-hi", c.RawPortRange)
	}
	lo, err1 := strconv.Atoi(strings.TrimSpace(a))
	hi, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || lo <= 0 || hi < lo || hi > 65535 {
		return 0, 0, fmt.Errorf("config: rawPortRange %q invalid", c.RawPortRange)
	}
	return lo, hi, nil
}

// SizeNames returns the size names ordered by vCPU.
func (c *Config) SizeNames() []string {
	names := make([]string, 0, len(c.Sizes))
	for n := range c.Sizes {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := c.Sizes[names[i]], c.Sizes[names[j]]
		if a.VCPU != b.VCPU {
			return a.VCPU < b.VCPU
		}
		return names[i] < names[j]
	})
	return names
}

// ParseDuration accepts Go durations plus a "d" suffix for days ("14d").
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		f, err := strconv.ParseFloat(n, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(f * float64(24*time.Hour)), nil
	}
	return time.ParseDuration(s)
}

// UnmarshalYAML lets durations be written as "10m" or "14d" in YAML.
func (d *Defaults) UnmarshalYAML(n *yaml.Node) error {
	type raw struct {
		TTLSeconds       int    `yaml:"ttlSeconds"`
		KeepWarm         string `yaml:"keepWarm"`
		SnapshotInterval string `yaml:"snapshotInterval"`
		Retention        string `yaml:"retention"`
		Type             string `yaml:"type"`
		Image            string `yaml:"image"`
		Plan             string `yaml:"plan"`
		ReadyTimeout     string `yaml:"readyTimeout"`
	}
	var r raw
	if err := n.Decode(&r); err != nil {
		return err
	}
	d.TTLSeconds, d.Type, d.Image, d.Plan = r.TTLSeconds, r.Type, r.Image, r.Plan
	for _, f := range []struct {
		s string
		p *time.Duration
	}{{r.KeepWarm, &d.KeepWarm}, {r.SnapshotInterval, &d.SnapshotInterval}, {r.Retention, &d.Retention}, {r.ReadyTimeout, &d.ReadyTimeout}} {
		if f.s == "" {
			continue
		}
		v, err := ParseDuration(f.s)
		if err != nil {
			return err
		}
		*f.p = v
	}
	return nil
}

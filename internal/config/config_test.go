package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadYAMLAndEnv(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "shipd.yaml")
	os.WriteFile(p, []byte(`
listen: ":9090"
publicURL: https://api.example.com/
hostDomain: on.example.com
dataDir: /tmp/x
driver: docker
driverOptions:
  image: ship-sandbox:latest
defaults:
  keepWarm: 5m
  retention: 7d
`), 0o644)
	t.Setenv("SHIP_DATA_DIR", dir)
	t.Setenv("SHIP_DRIVER_OPT_NETWORK", "bridge")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":9090" || c.PublicURL != "https://api.example.com" || c.DataDir != dir {
		t.Fatalf("bad config %+v", c)
	}
	if c.Defaults.KeepWarm != 5*time.Minute || c.Defaults.Retention != 7*24*time.Hour {
		t.Fatalf("durations %+v", c.Defaults)
	}
	if c.Defaults.TTLSeconds != 3600 || c.Defaults.SnapshotInterval != time.Minute {
		t.Fatalf("defaults %+v", c.Defaults)
	}
	if c.DriverOptions["image"] != "ship-sandbox:latest" || c.DriverOptions["network"] != "bridge" {
		t.Fatalf("driver options %+v", c.DriverOptions)
	}
	if c.PublicScheme != "https" || c.SandboxAPIURL != c.PublicURL {
		t.Fatal("derived fields")
	}
	if s := c.Sizes["xlarge"]; s.VCPU != 16 || s.PricePerHour != 0.20 {
		t.Fatalf("sizes %+v", s)
	}
	if n := c.SizeNames(); n[0] != "small" || n[3] != "xlarge" {
		t.Fatalf("order %v", n)
	}
}

func TestDefaultsWithoutFile(t *testing.T) {
	c := &Config{}
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.PublicURL != "http://localhost:8080" || c.HostDomain != "localhost:8080" || c.PublicScheme != "http" {
		t.Fatalf("%+v", c)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("explicit missing file must fail")
	}
}

func TestParseDuration(t *testing.T) {
	if d, _ := ParseDuration("30d"); d != 30*24*time.Hour {
		t.Fatal(d)
	}
	if d, _ := ParseDuration("90s"); d != 90*time.Second {
		t.Fatal(d)
	}
	if _, err := ParseDuration("x"); err == nil {
		t.Fatal("want error")
	}
}

package cloudhypervisor

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestConfigFromExample decodes deploy/shipd.yaml.example the way shipd passes it.
func TestConfigFromExample(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/shipd.yaml.example")
	if err != nil {
		t.Skip(err)
	}
	s := strings.NewReplacer("@DOMAIN@", "x.dev", "@HOST_DOMAIN@", "sb.x.dev", "@POOL@", "tank", "@UPLINK@", "eno1",
		"@IPV6_PREFIX@", "2a01:4f8:1:2::/64", "@FIRMWARE@", "/opt/ship/firmware/CLOUDHV.fd").Replace(string(b))
	var top struct {
		DriverOptions map[string]any `yaml:"driverOptions"`
	}
	if err := yaml.Unmarshal([]byte(s), &top); err != nil {
		t.Fatal(err)
	}
	c, err := ConfigFromOptions(top.DriverOptions)
	if err != nil {
		t.Fatal(err)
	}
	if c.ZFSDataset != "tank/ship" || c.Network.Uplink != "eno1" || c.Network.IPv6Prefix != "2a01:4f8:1:2::/64" ||
		c.Network.SSHPortBase != 22000 || c.CPUOvercommit != 4 || c.Firmware != "/opt/ship/firmware/CLOUDHV.fd" {
		t.Errorf("%+v", c)
	}
}

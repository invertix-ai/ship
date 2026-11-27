package edge_test

import (
	"testing"

	"github.com/VishiATChoudhary/ship/internal/config"
	"github.com/VishiATChoudhary/ship/internal/core/coretest"
	"github.com/VishiATChoudhary/ship/internal/edge"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		domain, host, sub string
		port              int
		ok                bool
	}{
		{"on.example.com", "sbabc-8000.on.example.com", "sbabc", 8000, true},
		{"on.example.com", "my-app-3000.on.example.com:443", "my-app", 3000, true},
		{"on.example.com", "SBABC-8000.ON.EXAMPLE.COM", "sbabc", 8000, true},
		{"on.example.com", "api.example.com", "", 0, false},
		{"on.example.com", "a.b-80.on.example.com", "", 0, false},
		{"on.example.com", "noport.on.example.com", "", 0, false},
		{"on.example.com", "x-99999.on.example.com", "", 0, false},
		{"localhost:8080", "sb1-6080.localhost:8080", "sb1", 6080, true},
		{"localhost:8080", "localhost:8080", "", 0, false},
	} {
		e := coretest.New(t, func(c *config.Config) { c.HostDomain = tc.domain })
		p := edge.New(e.Core, nil)
		sub, port, ok := p.Parse(tc.host)
		if ok != tc.ok || sub != tc.sub || port != tc.port {
			t.Errorf("%s on %s: got %q %d %v", tc.host, tc.domain, sub, port, ok)
		}
	}
}

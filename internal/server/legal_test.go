package server_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/core/coretest"
	"github.com/invertix-ai/ship/internal/server"
)

func TestLegalPages(t *testing.T) {
	e := coretest.New(t, func(c *config.Config) {
		c.Legal = config.Legal{Operator: "Example GmbH", AbuseEmail: "abuse@example.com", Contact: "hi@example.com", Jurisdiction: "Germany"}
	})
	srv := httptest.NewServer(server.New(server.Options{Core: e.Core}).Handler())
	defer srv.Close()
	for path, want := range map[string][]string{
		"/terms":          {"Terms of service", "Example GmbH", "laws of Germany", "/acceptable-use"},
		"/acceptable-use": {"Cryptocurrency mining", "Spam", "port scans", "Example GmbH"},
		"/abuse":          {"mailto:abuse@example.com", "on.ship.test"},
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		for _, w := range want {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s: missing %q", path, w)
			}
		}
	}
}

func TestLegalDefaultsAbuseEmailFromDomain(t *testing.T) {
	c := &config.Config{PublicURL: "https://api.ship.example.org"}
	c.ApplyDefaults()
	if c.Legal.AbuseEmail != "abuse@ship.example.org" || c.Legal.Contact != c.Legal.AbuseEmail {
		t.Fatalf("legal defaults %+v", c.Legal)
	}
}

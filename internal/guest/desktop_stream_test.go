package guest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

func TestSanitizeAncestors(t *testing.T) {
	cases := map[string]string{
		"":                                   "",
		"https://api.example.com":            "https://api.example.com",
		"https://a.test, http://b.test:8080": "https://a.test,http://b.test:8080",
		"https://a.test; script-src *":       "",
		"'self'":                             "",
		"https://a.test/path":                "",
		"javascript:alert(1),https://ok.io":  "https://ok.io",
	}
	for in, want := range cases {
		if got := sanitizeAncestors(in); got != want {
			t.Errorf("sanitizeAncestors(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTokenTableRoles(t *testing.T) {
	b, err := tokenTable(agentapi.StreamTokens{Control: "c1", View: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	var table map[string]map[string]any
	if err := json.Unmarshal(b, &table); err != nil {
		t.Fatal(err)
	}
	if table["c1"]["role"] != "controller" || table["v1"]["role"] != "viewer" || len(table) != 2 {
		t.Fatalf("table %s", b)
	}
	// A view token equal to the control one must not downgrade or duplicate it.
	b, _ = tokenTable(agentapi.StreamTokens{Control: "same", View: "same"})
	if !strings.Contains(string(b), `"controller"`) || strings.Contains(string(b), "viewer") {
		t.Fatalf("table %s", b)
	}
}

func TestStreamEnv(t *testing.T) {
	env := streamEnv("https://api.test", false)
	if !strings.Contains(streamEnv("", true), "SHIP_STREAM_RESIZE=1\n") {
		t.Error("resize not set")
	}
	for _, want := range []string{"SHIP_STREAM_PORT=6100\n", "SHIP_STREAM_RESIZE=0\n", "SHIP_STREAM_FPS=60\n", `SHIP_STREAM_ANCESTORS="https://api.test"`, "SHIP_STREAM_AUDIO=1\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("env %q lacks %q", env, want)
		}
	}
}

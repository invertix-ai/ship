package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestIndexServedForSPARoutes(t *testing.T) {
	for _, target := range []string{"/index.html", "/claim?code=ABCD-1234", "/sandboxes/sb_x", "/api-keys", "/ci", "/ci?state=failed", "/oauth", "/ai", "/playground"} {
		rec := get(t, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s: content type %q", target, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("%s: cache control %q", target, cc)
		}
		if !strings.Contains(rec.Body.String(), "app.js") {
			t.Fatalf("%s: body is not index.html", target)
		}
	}
}

func TestLandingAtRoot(t *testing.T) {
	rec := get(t, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "landing.js") {
		t.Fatalf("/: status %d, not the landing page", rec.Code)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatal("/: no X-Frame-Options")
	}
}

func TestStaticAssets(t *testing.T) {
	cases := map[string]string{
		"/app.js":      "text/javascript",
		"/style.css":   "text/css",
		"/landing.css": "text/css",
		"/landing.js":  "text/javascript",
	}
	for target, want := range cases {
		rec := get(t, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, want) {
			t.Fatalf("%s: content type %q, want %q", target, ct, want)
		}
		if strings.Contains(rec.Body.String(), "<!doctype html>") {
			t.Fatalf("%s: got index.html instead of the asset", target)
		}
	}
}

func TestMissingFileIs404(t *testing.T) {
	if rec := get(t, "/vendor/nope.js.map"); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}

func TestPathTraversalStaysInside(t *testing.T) {
	rec := get(t, "/../../embed.go")
	if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "package web") {
		t.Fatal("served a file outside the static dir")
	}
}

func TestPostRejected(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d", rec.Code)
	}
}

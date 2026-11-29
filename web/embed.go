// Package web embeds the Ship dashboard, a dependency-free single page app,
// and serves it over HTTP.
package web

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

// static holds index.html, app.js, style.css and the optional vendor dir.
// Embedding the directory (instead of listing files) keeps the build working
// whether or not vendor files are present.
//
//go:embed all:static
var static embed.FS

// Files returns the embedded static files rooted at the static dir.
func Files() fs.FS {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // cannot happen: the directory is embedded at build time
	}
	return sub
}

// Handler serves the SPA. Existing files are served by path; any other path
// without a file extension gets index.html so client-side routes such as
// /sandboxes/sb_x or /claim?code=... work on reload. Missing paths that look
// like files (for example xterm.js.map) get a plain 404.
func Handler() http.Handler {
	files := Files()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			// The public landing page; the dashboard lives under /sandboxes and friends.
			if data, err := fs.ReadFile(files, "landing.html"); err == nil {
				serveBytes(w, r, "landing.html", data, "no-cache")
				return
			}
		}
		if name == "" || name == "index.html" {
			serveIndex(w, r, files)
			return
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
			serveIndex(w, r, files)
			return
		}
		serveBytes(w, r, name, data, "public, max-age=300")
	})
}

func serveIndex(w http.ResponseWriter, r *http.Request, files fs.FS) {
	data, err := fs.ReadFile(files, "index.html")
	if err != nil {
		http.Error(w, "dashboard not built", http.StatusInternalServerError)
		return
	}
	serveBytes(w, r, "index.html", data, "no-cache")
}

func serveBytes(w http.ResponseWriter, r *http.Request, name string, data []byte, cache string) {
	h := w.Header()
	h.Set("Content-Type", contentType(name))
	h.Set("Cache-Control", cache)
	h.Set("X-Content-Type-Options", "nosniff")
	if name == "index.html" || name == "landing.html" {
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func contentType(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json", ".map":
		return "application/json"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

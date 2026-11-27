// Command stubagent is a tiny stand-in for ship-agent used to test runtime drivers before
// (or without) the real guest agent. It implements only what drivertest needs:
//
//	GET /v1/health
//	GET /v1/files/raw?path=   (files only)
//	PUT /v1/files/raw?path=
//	POST /v1/sync
//	GET /v1/forward?port=&host=  (Upgrade: ship-tcp)
//
// It listens on TCP :7070 and checks the bearer token from /etc/ship/agent-token.
// Usage: stubagent serve
package main

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const tokenPath = "/etc/ship/agent-token"

var started = time.Now()

func main() {
	addr := ":7070"
	if v := os.Getenv("SHIP_AGENT_LISTEN"); v != "" {
		addr = v
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", health)
	mux.HandleFunc("GET /v1/files/raw", readFile)
	mux.HandleFunc("PUT /v1/files/raw", writeFile)
	mux.HandleFunc("GET /v1/forward", forward)
	mux.HandleFunc("POST /v1/sync", func(w http.ResponseWriter, r *http.Request) {
		syscall.Sync()
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	log.Printf("stubagent listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, auth(mux)))
}

func auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want, err := os.ReadFile(tokenPath)
		if err != nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "no agent token"})
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(string(want))), []byte(got)) != 1 {
			writeJSON(w, 401, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func health(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	writeJSON(w, 200, map[string]any{
		"ok": true, "version": "stub", "bootId": strings.TrimSpace(string(boot)),
		"uptimeSeconds": time.Since(started).Seconds(), "hostname": host,
		"ready": map[string]bool{"agent": true},
	})
}

func readFile(w http.ResponseWriter, r *http.Request) {
	f, err := os.Open(r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, 404, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	io.Copy(w, f)
}

func writeFile(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if !filepath.IsAbs(p) {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "invalid_path"})
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	f, err := os.Create(p)
	if err == nil {
		_, err = io.Copy(f, r.Body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": p})
}

// forward dials host:port from inside the sandbox and bridges it to the hijacked request
// connection after a 101 response.
func forward(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	host := q.Get("host")
	if host == "" {
		host = "127.0.0.1"
	}
	up, err := net.DialTimeout("tcp", net.JoinHostPort(host, q.Get("port")), 5*time.Second)
	if err != nil {
		writeJSON(w, 502, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	defer up.Close()
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: ship-tcp\r\n\r\n")
	brw.Flush()
	go func() {
		io.Copy(up, brw)
		if c, ok := up.(*net.TCPConn); ok {
			c.CloseWrite()
		}
	}()
	io.Copy(conn, up)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

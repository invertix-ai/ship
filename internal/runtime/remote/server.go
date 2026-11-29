package remote

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/pkg/agentapi"
)

// maxCallBody bounds a call request (a MachineSpec with a network policy is a few KB).
const maxCallBody = 1 << 20

// Server serves a local runtime.Driver to a control plane.
type Server struct {
	d       runtime.Driver
	name    string
	version string
	token   string
	log     *slog.Logger

	mu      sync.Mutex
	tunnels map[net.Conn]struct{}
	closed  bool
}

type ServerOptions struct {
	Name    string // node name reported in Info
	Version string
	Token   string // bearer token the control plane must send (required)
	Logger  *slog.Logger
}

func NewServer(d runtime.Driver, o ServerOptions) (*Server, error) {
	if o.Token == "" {
		return nil, errors.New("remote: node token is required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Server{d: d, name: o.Name, version: o.Version, token: o.Token, log: o.Logger, tunnels: map[net.Conn]struct{}{}}, nil
}

// Close ends every open agent tunnel (http.Server.Shutdown does not track hijacked
// connections). New tunnels are refused afterwards.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	for c := range s.tunnels {
		c.Close()
	}
	s.mu.Unlock()
}

func (s *Server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.tunnels[c] = struct{}{}
	return true
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.tunnels, c)
	s.mu.Unlock()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathInfo, s.info)
	mux.HandleFunc("POST "+pathCall+"{method}", s.call)
	mux.HandleFunc("GET "+pathSnapshot, s.snapshot)
	mux.HandleFunc("GET "+pathDial, s.dial)
	return s.auth(mux)
}

func (s *Server) auth(next http.Handler) http.Handler {
	want := []byte("Bearer " + s.token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or wrong node token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	var e wireError
	e.Error.Code, e.Error.Message = code, msg
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(e)
}

func writeDriverErr(w http.ResponseWriter, err error) {
	code := errorCode(err)
	status := http.StatusInternalServerError
	switch code {
	case "not_found":
		status = http.StatusNotFound
	case "no_capacity":
		status = http.StatusServiceUnavailable
	case "not_running":
		status = http.StatusConflict
	case "unsupported":
		status = http.StatusNotImplemented
	}
	writeErr(w, status, code, err.Error())
}

func (s *Server) Info(ctx context.Context) Info {
	in := Info{Protocol: ProtocolVersion, Name: s.name, Driver: s.d.Name(), Version: s.version, Capabilities: s.d.Capabilities()}
	in.Capacity, _ = s.d.Capacity(ctx)
	_, in.LiveFork = s.d.(runtime.LiveForker)
	_, in.Prewarm = s.d.(runtime.Prewarmer)
	_, in.CPUTime = s.d.(runtime.CPUSampler)
	return in
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.Info(r.Context()))
}

type guestNetworker interface {
	GuestNetwork(sandboxID string) (agentapi.GuestNetwork, bool)
}

type hostAddresser interface {
	HostAddress(sandboxID string) (string, bool)
}

func (s *Server) call(w http.ResponseWriter, r *http.Request) {
	var req callRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxCallBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "decode: "+err.Error())
		return
	}
	ctx := r.Context()
	d := s.d
	var out callResponse
	var err error
	method := r.PathValue("method")
	switch method {
	case "Capacity":
		var c runtime.Capacity
		c, err = d.Capacity(ctx)
		out.Capacity = &c
	case "Start":
		if req.Spec == nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "spec is required")
			return
		}
		out.Machine, err = d.Start(ctx, *req.Spec)
	case "Inspect":
		out.Machine, err = d.Inspect(ctx, req.SandboxID)
	case "Snapshot":
		var ref runtime.SnapshotRef
		ref, err = d.Snapshot(ctx, req.SandboxID, req.Kind)
		out.Snapshot = &ref
	case "Pause":
		err = d.Pause(ctx, req.SandboxID)
	case "Unpause":
		err = d.Unpause(ctx, req.SandboxID)
	case "Destroy":
		err = d.Destroy(ctx, req.SandboxID)
	case "Restart":
		err = d.Restart(ctx, req.SandboxID)
	case "DeleteDisk":
		err = d.DeleteDisk(ctx, req.SandboxID)
	case "ListSnapshots":
		out.Snapshots, err = d.ListSnapshots(ctx, req.SandboxID)
	case "DeleteSnapshot":
		err = d.DeleteSnapshot(ctx, req.Ref)
	case "SaveSnapshot":
		var ref runtime.SnapshotRef
		ref, err = d.SaveSnapshot(ctx, req.Ref, req.Name)
		out.Snapshot = &ref
	case "SnapshotTree":
		out.Tree, out.Truncated, err = d.SnapshotTree(ctx, req.Ref, req.Root, req.Max)
	case "SetNetworkPolicy":
		if req.Policy == nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "policy is required")
			return
		}
		out.Status, err = d.SetNetworkPolicy(ctx, req.SandboxID, *req.Policy)
	case "ExposeRawPort":
		out.Endpoint, err = d.ExposeRawPort(ctx, req.SandboxID, req.GuestPort, req.Proto)
	case "CaptureLive":
		lf, ok := d.(runtime.LiveForker)
		if !ok {
			err = runtime.ErrUnsupported
			break
		}
		var img runtime.LiveImage
		img, err = lf.CaptureLive(ctx, req.SandboxID)
		out.Live = &img
	case "ReleaseLive":
		lf, ok := d.(runtime.LiveForker)
		if !ok || req.Live == nil {
			err = runtime.ErrUnsupported
			break
		}
		err = lf.ReleaseLive(ctx, *req.Live)
	case "Prewarm":
		if p, ok := d.(runtime.Prewarmer); ok && req.Size != nil {
			// Prewarm returns at once and keeps working in the background, so it must not
			// inherit the request context.
			p.Prewarm(context.WithoutCancel(ctx), req.Image, *req.Size)
		}
	case "CPUTime":
		cs, ok := d.(runtime.CPUSampler)
		if !ok {
			err = runtime.ErrUnsupported
			break
		}
		var v time.Duration
		v, err = cs.CPUTime(ctx, req.SandboxID)
		out.CPUNanos = int64(v)
	case "GuestNetwork":
		if gn, ok := d.(guestNetworker); ok {
			if n, ok := gn.GuestNetwork(req.SandboxID); ok {
				out.GuestNetwork = &n
			}
		}
	case "HostAddress":
		if ha, ok := d.(hostAddresser); ok {
			out.HostAddress, out.OK = ha.HostAddress(req.SandboxID)
		}
	default:
		writeErr(w, http.StatusNotFound, "unknown_method", "unknown method "+method)
		return
	}
	if err != nil {
		s.log.Debug("node call failed", "method", method, "sandbox", req.SandboxID, "err", err)
		writeDriverErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rc, isTar, err := s.d.SnapshotRead(r.Context(), q.Get("ref"), q.Get("path"))
	if err != nil {
		writeDriverErr(w, err)
		return
	}
	defer rc.Close()
	if isTar {
		w.Header().Set("X-Ship-Tar", "1")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = io.Copy(w, rc)
}

// dial upgrades the connection to a raw byte stream spliced to the guest agent.
func (s *Server) dial(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), UpgradeProto) {
		writeErr(w, http.StatusBadRequest, "bad_request", "expected Upgrade: "+UpgradeProto)
		return
	}
	dctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	agent, err := s.d.DialAgent(dctx, r.URL.Query().Get("sandbox"))
	cancel()
	if err != nil {
		writeDriverErr(w, err)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		agent.Close()
		writeErr(w, http.StatusInternalServerError, "internal", "connection cannot be hijacked (HTTP/2?)")
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		agent.Close()
		return
	}
	if !s.track(conn) {
		conn.Close()
		agent.Close()
		return
	}
	defer s.untrack(conn)
	_ = conn.SetDeadline(time.Time{})
	if _, err := fmt.Fprintf(brw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n", UpgradeProto); err != nil || brw.Flush() != nil {
		conn.Close()
		agent.Close()
		return
	}
	splice(&bufConn{Conn: conn, r: brw.Reader}, agent)
}

// bufConn reads through the bufio.Reader that may hold bytes read during the handshake.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *bufConn) CloseWrite() error { return closeWrite(c.Conn) }

func closeWrite(c net.Conn) error {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

// splice copies both ways, half-closing each side when its source ends, and closes both
// once both directions are done.
func splice(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		_ = closeWrite(dst)
	}
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	a.Close()
	b.Close()
}

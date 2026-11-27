package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// PortToken is the token gating a non-public port URL.
func (c *Core) PortToken(sb *store.Sandbox, port int) string {
	return c.keys.MAC("edge", sb.ID, strconv.Itoa(port))[:32]
}

func (c *Core) CheckPortToken(sb *store.Sandbox, port int, tok string) bool {
	return tok != "" && tok == c.PortToken(sb, port)
}

// PortBaseURL is https://<sub>-<port>.<hostDomain>/.
func (c *Core) PortBaseURL(sb *store.Sandbox, port int) string {
	return fmt.Sprintf("%s://%s-%d.%s/", c.cfg.PublicScheme, sb.Subdomain, port, c.cfg.HostDomain)
}

func (c *Core) HostedPortView(sb *store.Sandbox, hp store.HostedPort) api.HostedPort {
	base := c.PortBaseURL(sb, hp.Port)
	out := api.HostedPort{Port: hp.Port, BaseURL: base, URL: base, Access: "private", IsProtected: !hp.Public,
		Localhost: hp.Localhost, Title: hp.Title, Protocol: hp.Protocol}
	if out.Protocol == "" {
		out.Protocol = "http"
	}
	if hp.Public {
		out.Access = "public"
	} else {
		out.URL = base + "?_token=" + c.PortToken(sb, hp.Port)
	}
	if hp.RawEndpoint != "" {
		r := hp.RawEndpoint
		out.RawEndpoint = &r
	}
	return out
}

// FindHostedPort returns the hosted port record of a sandbox (nil when not exposed).
func FindHostedPort(sb *store.Sandbox, port int) *store.HostedPort {
	for i := range sb.HostedPorts {
		if sb.HostedPorts[i].Port == port && !sb.HostedPorts[i].Hidden {
			return &sb.HostedPorts[i]
		}
	}
	return nil
}

// Host exposes a port: http ports get a public URL; tcp/udp ports a raw host endpoint.
func (c *Core) Host(ctx context.Context, p *Principal, ref string, req api.HostRequest) (*store.Sandbox, api.HostedPort, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxExec)
	if err != nil {
		return nil, api.HostedPort{}, err
	}
	if req.Port < 1 || req.Port > 65535 {
		return nil, api.HostedPort{}, BadRequest("port must be 1-65535")
	}
	if req.Port == 7070 && sb.Provider == "docker" {
		return nil, api.HostedPort{}, BadRequest("port 7070 is reserved for the guest agent")
	}
	proto := req.Protocol
	if proto == "" {
		proto = "http"
	}
	if proto != "http" && proto != "tcp" && proto != "udp" {
		return nil, api.HostedPort{}, BadRequest("protocol must be http, tcp or udp")
	}
	hp := store.HostedPort{Port: req.Port, Public: req.Public, Localhost: req.Localhost, Title: req.Title, Protocol: proto}
	if proto != "http" {
		if !sb.State.Live() {
			return nil, api.HostedPort{}, Conflict("machine_not_running", "start the sandbox to expose raw ports")
		}
		ep, err := c.exposeRaw(ctx, sb, req.Port, proto)
		if err != nil {
			return nil, api.HostedPort{}, err
		}
		hp.RawEndpoint = ep
	}
	sb, err = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		out := cur.HostedPorts[:0]
		for _, x := range cur.HostedPorts {
			if x.Port != req.Port {
				out = append(out, x)
			}
		}
		cur.HostedPorts = append(out, hp)
		return nil
	})
	if err != nil {
		return nil, api.HostedPort{}, err
	}
	return sb, c.HostedPortView(sb, hp), nil
}

func (c *Core) Unhost(ctx context.Context, p *Principal, ref string, port int) error {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxExec)
	if err != nil {
		return err
	}
	if FindHostedPort(sb, port) == nil {
		return NotFound("hosted port")
	}
	c.rawPort.releasePort(sb.ID, port)
	_, err = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		out := cur.HostedPorts[:0]
		for _, x := range cur.HostedPorts {
			if x.Port != port {
				out = append(out, x)
			}
		}
		cur.HostedPorts = out
		return nil
	})
	return err
}

func (c *Core) exposeRaw(ctx context.Context, sb *store.Sandbox, port int, proto string) (string, error) {
	d, err := c.driverFor(sb)
	if err != nil {
		return "", err
	}
	if d.Capabilities().RawPorts {
		ep, err := d.ExposeRawPort(ctx, sb.ID, port, proto)
		if err == nil {
			return ep, nil
		}
		if !errors.Is(err, runtime.ErrUnsupported) {
			return "", Errf(502, "expose_failed", "exposing the port failed: %v", err)
		}
	}
	if proto != "tcp" {
		return "", BadRequest("udp ports need a driver with raw port support")
	}
	return c.rawPort.listen(sb.ID, port)
}

func (c *Core) restoreRawPorts(ctx context.Context, sb *store.Sandbox) {
	for i, hp := range sb.HostedPorts {
		if hp.Protocol == "tcp" || hp.Protocol == "udp" {
			if ep, err := c.exposeRaw(ctx, sb, hp.Port, hp.Protocol); err == nil {
				sb.HostedPorts[i].RawEndpoint = ep
			}
		}
	}
}

// rawPorts runs host listeners that bridge raw TCP to a sandbox port through the agent.
type rawPorts struct {
	c      *Core
	lo, hi int
	mu     sync.Mutex
	ls     map[string]map[int]net.Listener // sandbox -> guest port -> listener
}

func newRawPorts(c *Core, lo, hi int) *rawPorts {
	return &rawPorts{c: c, lo: lo, hi: hi, ls: map[string]map[int]net.Listener{}}
}

func (r *rawPorts) listen(sandboxID string, guestPort int) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l, ok := r.ls[sandboxID][guestPort]; ok {
		return r.endpoint(l), nil
	}
	var l net.Listener
	var err error
	for p := r.lo; p <= r.hi; p++ {
		if l, err = net.Listen("tcp", ":"+strconv.Itoa(p)); err == nil {
			break
		}
	}
	if l == nil {
		return "", NoCapacity("no free host port for raw tcp")
	}
	if r.ls[sandboxID] == nil {
		r.ls[sandboxID] = map[int]net.Listener{}
	}
	r.ls[sandboxID][guestPort] = l
	go r.serve(l, sandboxID, guestPort)
	return r.endpoint(l), nil
}

func (r *rawPorts) endpoint(l net.Listener) string {
	_, port, _ := net.SplitHostPort(l.Addr().String())
	host := r.c.cfg.HostDomain
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if u, err := url.Parse(r.c.cfg.PublicURL); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	return net.JoinHostPort(host, port)
}

func (r *rawPorts) serve(l net.Listener, sandboxID string, guestPort int) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			up, err := r.c.ForwardConn(r.c.ctx, sandboxID, guestPort)
			if err != nil {
				return
			}
			defer up.Close()
			Bridge(conn, up)
		}()
	}
}

func (r *rawPorts) releasePort(sandboxID string, port int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l, ok := r.ls[sandboxID][port]; ok {
		l.Close()
		delete(r.ls[sandboxID], port)
	}
}

func (r *rawPorts) release(sandboxID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.ls[sandboxID] {
		l.Close()
	}
	delete(r.ls, sandboxID)
}

func (r *rawPorts) closeAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.ls {
		for _, l := range m {
			l.Close()
		}
	}
	r.ls = map[string]map[int]net.Listener{}
}

// Bridge copies both ways until either side closes.
func Bridge(a, b io.ReadWriteCloser) {
	done := make(chan struct{}, 2)
	cp := func(dst, src io.ReadWriteCloser) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
}

// ---------- desktop ----------

const NoVNCPort = 6080

func (c *Core) desktopURL(sb *store.Sandbox, viewOnly bool) string {
	base := c.PortBaseURL(sb, NoVNCPort)
	q := url.Values{"autoconnect": {"1"}, "resize": {"remote"}, "path": {"websockify"}}
	if viewOnly {
		q.Set("view_only", "1")
	}
	hp := FindHostedPort(sb, NoVNCPort)
	if hp == nil || !hp.Public {
		q.Set("_token", c.PortToken(sb, NoVNCPort))
	}
	return base + "vnc.html?" + q.Encode()
}

// Desktop starts the desktop in the guest and returns a URL to noVNC.
func (c *Core) Desktop(ctx context.Context, p *Principal, ref string, req api.DesktopRequest) (*api.DesktopResponse, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxExec)
	if err != nil {
		return nil, err
	}
	cl, err := c.AgentClient(ctx, sb.ID)
	if err != nil {
		return nil, err
	}
	info, err := cl.DesktopStart(ctx, req)
	if err != nil {
		return nil, AgentError(err)
	}
	sb, err = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		cur.DesktopStarted = true
		out := cur.HostedPorts[:0]
		for _, x := range cur.HostedPorts {
			if x.Port != NoVNCPort {
				out = append(out, x)
			}
		}
		cur.HostedPorts = append(out, store.HostedPort{Port: NoVNCPort, Public: req.PublicAccess, Title: "desktop", Protocol: "http"})
		return nil
	})
	if err != nil {
		return nil, err
	}
	u := c.desktopURL(sb, req.ViewOnly)
	ws := strings.Replace(c.PortBaseURL(sb, NoVNCPort), "http", "ws", 1) + "websockify"
	if !req.PublicAccess {
		ws += "?_token=" + c.PortToken(sb, NoVNCPort)
	}
	mode := info.Mode
	if mode == "" {
		mode = "desktop"
	}
	return &api.DesktopResponse{Envelope: api.Envelope{OK: true, Type: "desktop.url"}, Success: true, DesktopURL: &u, VNCURL: &ws,
		IP: sb.IP, Mode: mode, Provisioning: !info.Ready}, nil
}

// ---------- ssh ----------

func (c *Core) AddSSHKey(ctx context.Context, p *Principal, ref string, req api.SSHKeyRequest) (*api.SSHKeyResponse, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxExec)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(req.Key)
	if !strings.HasPrefix(key, "ssh-") && !strings.HasPrefix(key, "ecdsa-") && !strings.HasPrefix(key, "sk-") {
		return nil, BadRequest("key must be an OpenSSH public key")
	}
	cl, err := c.AgentClient(ctx, sb.ID)
	if err != nil {
		return nil, err
	}
	info, err := cl.AddSSHKey(ctx, api.SSHKeyRequest{Key: key, User: req.User})
	if err != nil {
		return nil, AgentError(err)
	}
	sb, _ = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		if !contains(cur.SSHKeys, key) {
			cur.SSHKeys = append(cur.SSHKeys, key)
		}
		return nil
	})
	user := info.User
	if user == "" {
		user = "user"
	}
	hostKey := ""
	for _, k := range info.HostKeys {
		if strings.HasPrefix(k, "ssh-ed25519") {
			hostKey = k
		}
	}
	if hostKey == "" && len(info.HostKeys) > 0 {
		hostKey = info.HostKeys[0]
	}
	tunnel := strings.Replace(c.cfg.PublicURL, "http", "ws", 1) + api.BasePath + "/sandboxes/" + sb.ID + "/ssh/tunnel"
	return &api.SSHKeyResponse{Envelope: api.Envelope{OK: true, Type: "ssh.key_added"}, Success: true, MachineIP: sb.IP,
		SSHUser: user, SSHEndpoint: sb.SSHEndpoint, TunnelURL: tunnel, HostKey: hostKey}, nil
}

package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/pkg/agentapi"
	"github.com/invertix-ai/ship/pkg/api"
)

// ClientOptions configure a connection to one node.
type ClientOptions struct {
	Name        string // node name used by the scheduler (defaults to the node's own name)
	URL         string // https://host:port of `shipd node`
	Token       string
	Fingerprint string // pinned sha256 of the node certificate; empty = verify with system roots
	// Insecure allows plain http:// (only for nodes on a private, encrypted network such as
	// WireGuard). The node token and agent tokens travel in clear text otherwise.
	Insecure bool
	// Heartbeat is how often node info and capacity are refreshed (default 5 s).
	Heartbeat time.Duration
	Logger    *slog.Logger
}

// Client is a runtime.Driver backed by a remote `shipd node`.
type Client struct {
	o      ClientOptions
	base   *url.URL
	tlsCfg *tls.Config
	hc     *http.Client
	dialer *net.Dialer
	log    *slog.Logger

	mu       sync.RWMutex
	info     Info
	infoAt   time.Time
	lastErr  error
	stop     chan struct{}
	stopOnce sync.Once
}

const (
	capacityTTL  = 2 * time.Second
	infoTimeout  = 3 * time.Second
	shortTimeout = 15 * time.Second
)

// Dial connects to a node. It fails when the node cannot be reached or rejects the token,
// so misconfiguration shows at startup; afterwards the client keeps retrying in the
// background and the scheduler skips the node while it is down.
func Dial(ctx context.Context, o ClientOptions) (*Client, error) {
	c, err := New(o)
	if err != nil {
		return nil, err
	}
	if _, err := c.refresh(ctx); err != nil {
		c.Close()
		return nil, fmt.Errorf("node %s: %w", o.URL, err)
	}
	return c, nil
}

// New builds a client without contacting the node. Name must be set.
func New(o ClientOptions) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(o.URL, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("remote: bad node url %q", o.URL)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !o.Insecure {
			return nil, fmt.Errorf("remote: node url %q is plain http; use https (or set insecure: true on a private encrypted network)", o.URL)
		}
	default:
		return nil, fmt.Errorf("remote: node url %q: scheme must be https", o.URL)
	}
	if o.Token == "" {
		return nil, errors.New("remote: node token is required")
	}
	if o.Heartbeat == 0 {
		o.Heartbeat = 5 * time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	c := &Client{o: o, base: u, log: o.Logger, stop: make(chan struct{}),
		dialer: &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}}
	if u.Scheme == "https" {
		if c.tlsCfg, err = clientTLS(o.Fingerprint, u.Hostname()); err != nil {
			return nil, err
		}
	}
	c.hc = &http.Client{Transport: &http.Transport{
		DialContext:         c.dialer.DialContext,
		TLSClientConfig:     c.tlsCfg,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	}}
	c.info.Name = o.Name
	go c.heartbeat()
	return c, nil
}

func (c *Client) heartbeat() {
	t := time.NewTicker(c.o.Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-t.C:
			c.mu.RLock()
			was := c.lastErr
			c.mu.RUnlock()
			ctx, cancel := context.WithTimeout(context.Background(), infoTimeout)
			_, err := c.refresh(ctx)
			cancel()
			switch {
			case err != nil && was == nil:
				c.log.Warn("node unreachable", "node", c.NodeName(), "url", c.o.URL, "err", err)
			case err == nil && was != nil:
				c.log.Info("node back", "node", c.NodeName())
			}
		}
	}
}

// refresh fetches node info (which includes capacity) and records whether the node is up.
func (c *Client) refresh(ctx context.Context) (Info, error) {
	in, err := c.fetchInfo(ctx)
	c.mu.Lock()
	c.lastErr = err
	c.mu.Unlock()
	return in, err
}

func (c *Client) fetchInfo(ctx context.Context) (Info, error) {
	ctx, cancel := context.WithTimeout(ctx, infoTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.String()+pathInfo, nil)
	if err != nil {
		return Info{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.o.Token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return Info{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Info{}, decodeErr(resp)
	}
	var in Info
	if err := json.NewDecoder(resp.Body).Decode(&in); err != nil {
		return Info{}, err
	}
	if in.Protocol != ProtocolVersion {
		return Info{}, fmt.Errorf("node speaks protocol %d, control plane %d: upgrade shipd on both", in.Protocol, ProtocolVersion)
	}
	c.mu.Lock()
	if c.o.Name != "" {
		in.Name = c.o.Name
	}
	c.info, c.infoAt = in, time.Now()
	c.mu.Unlock()
	return in, nil
}

// Info returns the last node info and when it was fetched.
func (c *Client) Info() (Info, time.Time) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.info, c.infoAt
}

// NodeName is the configured name, or the name the node reported.
func (c *Client) NodeName() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.info.Name
}

func (c *Client) Close() error {
	c.stopOnce.Do(func() { close(c.stop) })
	c.hc.CloseIdleConnections()
	return nil
}

func decodeErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var we wireError
	if json.Unmarshal(b, &we) == nil && we.Error.Code != "" {
		return &remoteError{code: we.Error.Code, msg: we.Error.Message}
	}
	return fmt.Errorf("node: http %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
}

func (c *Client) call(ctx context.Context, method string, in callRequest) (callResponse, error) {
	var out callResponse
	b, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base.String()+pathCall+method, bytes.NewReader(b))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+c.o.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return out, fmt.Errorf("node %s: %w", c.NodeName(), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, decodeErr(resp)
	}
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

func withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

// --- runtime.Driver ---

func (c *Client) Name() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.info.Driver == "" {
		return "remote"
	}
	return c.info.Driver
}

func (c *Client) Capabilities() runtime.Capabilities {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.info.Capabilities
}

// Capacity answers from the heartbeat cache when it is fresh. The scheduler calls it for
// every node under its lock, so it must be fast and must fail fast for a dead node.
func (c *Client) Capacity(ctx context.Context) (runtime.Capacity, error) {
	c.mu.RLock()
	in, at, lastErr := c.info, c.infoAt, c.lastErr
	c.mu.RUnlock()
	if lastErr != nil {
		// Down: fail at once; the heartbeat brings the node back.
		return runtime.Capacity{}, fmt.Errorf("node %s: %w", in.Name, lastErr)
	}
	if !at.IsZero() && time.Since(at) < capacityTTL {
		return in.Capacity, nil
	}
	in, err := c.refresh(ctx)
	if err != nil {
		return runtime.Capacity{}, fmt.Errorf("node %s: %w", c.NodeName(), err)
	}
	return in.Capacity, nil
}

func (c *Client) Start(ctx context.Context, spec runtime.MachineSpec) (*runtime.Machine, error) {
	out, err := c.call(ctx, "Start", callRequest{Spec: &spec})
	c.invalidate()
	return out.Machine, err
}

// invalidate makes the next Capacity call ask the node (a start or stop changed it).
func (c *Client) invalidate() {
	c.mu.Lock()
	c.infoAt = time.Time{}
	c.mu.Unlock()
}

func (c *Client) Inspect(ctx context.Context, id string) (*runtime.Machine, error) {
	ctx, cancel := withTimeout(ctx, shortTimeout)
	defer cancel()
	out, err := c.call(ctx, "Inspect", callRequest{SandboxID: id})
	return out.Machine, err
}

func (c *Client) Snapshot(ctx context.Context, id, kind string) (runtime.SnapshotRef, error) {
	out, err := c.call(ctx, "Snapshot", callRequest{SandboxID: id, Kind: kind})
	if out.Snapshot == nil {
		return runtime.SnapshotRef{}, err
	}
	return *out.Snapshot, err
}

func (c *Client) Pause(ctx context.Context, id string) error {
	_, err := c.call(ctx, "Pause", callRequest{SandboxID: id})
	return err
}

func (c *Client) Unpause(ctx context.Context, id string) error {
	_, err := c.call(ctx, "Unpause", callRequest{SandboxID: id})
	return err
}

func (c *Client) Destroy(ctx context.Context, id string) error {
	_, err := c.call(ctx, "Destroy", callRequest{SandboxID: id})
	c.invalidate()
	return err
}

func (c *Client) Restart(ctx context.Context, id string) error {
	_, err := c.call(ctx, "Restart", callRequest{SandboxID: id})
	return err
}

func (c *Client) DeleteDisk(ctx context.Context, id string) error {
	_, err := c.call(ctx, "DeleteDisk", callRequest{SandboxID: id})
	c.invalidate()
	return err
}

func (c *Client) ListSnapshots(ctx context.Context, id string) ([]runtime.SnapshotRef, error) {
	ctx, cancel := withTimeout(ctx, shortTimeout)
	defer cancel()
	out, err := c.call(ctx, "ListSnapshots", callRequest{SandboxID: id})
	return out.Snapshots, err
}

func (c *Client) DeleteSnapshot(ctx context.Context, ref string) error {
	_, err := c.call(ctx, "DeleteSnapshot", callRequest{Ref: ref})
	return err
}

func (c *Client) SaveSnapshot(ctx context.Context, ref, name string) (runtime.SnapshotRef, error) {
	out, err := c.call(ctx, "SaveSnapshot", callRequest{Ref: ref, Name: name})
	if out.Snapshot == nil {
		return runtime.SnapshotRef{}, err
	}
	return *out.Snapshot, err
}

func (c *Client) SnapshotTree(ctx context.Context, ref, root string, max int) ([]api.TreeEntry, bool, error) {
	out, err := c.call(ctx, "SnapshotTree", callRequest{Ref: ref, Root: root, Max: max})
	return out.Tree, out.Truncated, err
}

func (c *Client) SnapshotRead(ctx context.Context, ref, path string) (io.ReadCloser, bool, error) {
	q := url.Values{"ref": {ref}, "path": {path}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.String()+pathSnapshot+"?"+q.Encode(), nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.o.Token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("node %s: %w", c.NodeName(), err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, false, decodeErr(resp)
	}
	return resp.Body, resp.Header.Get("X-Ship-Tar") == "1", nil
}

func (c *Client) SetNetworkPolicy(ctx context.Context, id string, p api.NetworkPolicy) (string, error) {
	out, err := c.call(ctx, "SetNetworkPolicy", callRequest{SandboxID: id, Policy: &p})
	return out.Status, err
}

func (c *Client) ExposeRawPort(ctx context.Context, id string, guestPort int, proto string) (string, error) {
	out, err := c.call(ctx, "ExposeRawPort", callRequest{SandboxID: id, GuestPort: guestPort, Proto: proto})
	return out.Endpoint, err
}

// DialAgent opens a tunnel through the node to the guest agent.
func (c *Client) DialAgent(ctx context.Context, id string) (net.Conn, error) {
	var conn net.Conn
	var err error
	if c.tlsCfg != nil {
		td := &tls.Dialer{NetDialer: c.dialer, Config: c.tlsCfg}
		conn, err = td.DialContext(ctx, "tcp", hostPort(c.base))
	} else {
		conn, err = c.dialer.DialContext(ctx, "tcp", hostPort(c.base))
	}
	if err != nil {
		return nil, fmt.Errorf("node %s: %w", c.NodeName(), err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	req, _ := http.NewRequest(http.MethodGet, c.base.String()+pathDial+"?"+url.Values{"sandbox": {id}}.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+c.o.Token)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", UpgradeProto)
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		err := decodeErr(resp)
		resp.Body.Close()
		conn.Close()
		return nil, err
	}
	if !stop() {
		conn.Close()
		return nil, ctx.Err()
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufConn{Conn: conn, r: br}, nil
}

func hostPort(u *url.URL) string {
	if u.Port() != "" {
		return u.Host
	}
	if u.Scheme == "http" {
		return net.JoinHostPort(u.Hostname(), "80")
	}
	return net.JoinHostPort(u.Hostname(), "443")
}

// --- optional interfaces ---

// CaptureLive implements runtime.LiveForker; it returns ErrUnsupported when the node's
// driver cannot live fork (core then forks from a disk snapshot).
func (c *Client) CaptureLive(ctx context.Context, id string) (runtime.LiveImage, error) {
	c.mu.RLock()
	ok := c.info.LiveFork
	c.mu.RUnlock()
	if !ok {
		return runtime.LiveImage{}, runtime.ErrUnsupported
	}
	out, err := c.call(ctx, "CaptureLive", callRequest{SandboxID: id})
	if out.Live == nil {
		return runtime.LiveImage{}, err
	}
	return *out.Live, err
}

func (c *Client) ReleaseLive(ctx context.Context, img runtime.LiveImage) error {
	_, err := c.call(ctx, "ReleaseLive", callRequest{Live: &img})
	return err
}

// Prewarm implements runtime.Prewarmer (fire and forget, like the local drivers).
func (c *Client) Prewarm(ctx context.Context, image string, size runtime.Size) {
	c.mu.RLock()
	ok := c.info.Prewarm
	c.mu.RUnlock()
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shortTimeout)
		defer cancel()
		if _, err := c.call(ctx, "Prewarm", callRequest{Image: image, Size: &size}); err != nil {
			c.log.Warn("node prewarm", "node", c.NodeName(), "image", image, "size", size.Name, "err", err)
		}
	}()
}

// CPUTime implements runtime.CPUSampler (ErrUnsupported when the node's driver cannot).
func (c *Client) CPUTime(ctx context.Context, id string) (time.Duration, error) {
	c.mu.RLock()
	ok := c.info.CPUTime
	c.mu.RUnlock()
	if !ok {
		return 0, runtime.ErrUnsupported
	}
	ctx, cancel := withTimeout(ctx, shortTimeout)
	defer cancel()
	out, err := c.call(ctx, "CPUTime", callRequest{SandboxID: id})
	return time.Duration(out.CPUNanos), err
}

// GuestNetwork implements core.GuestNetworker.
func (c *Client) GuestNetwork(id string) (agentapi.GuestNetwork, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), shortTimeout)
	defer cancel()
	out, err := c.call(ctx, "GuestNetwork", callRequest{SandboxID: id})
	if err != nil || out.GuestNetwork == nil {
		return agentapi.GuestNetwork{}, false
	}
	return *out.GuestNetwork, true
}

// HostAddress implements core.HostAddresser.
func (c *Client) HostAddress(id string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), shortTimeout)
	defer cancel()
	out, err := c.call(ctx, "HostAddress", callRequest{SandboxID: id})
	if err != nil {
		return "", false
	}
	return out.HostAddress, out.OK
}

var (
	_ runtime.Driver     = (*Client)(nil)
	_ runtime.LiveForker = (*Client)(nil)
	_ runtime.Prewarmer  = (*Client)(nil)
	_ runtime.CPUSampler = (*Client)(nil)
)

// Ping asks the node for its info now (not from the heartbeat cache) and reports whether
// it answered. On success the client counts the node as up again at once.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.refresh(ctx)
	return err
}

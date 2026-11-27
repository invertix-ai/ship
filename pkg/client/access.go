package client

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Host exposes a port of the sandbox on a URL (http) or a raw endpoint (tcp, udp).
func (c *Client) Host(ctx context.Context, id string, req *api.HostRequest) (*api.HostResponse, error) {
	var out api.HostResponse
	return &out, c.post(ctx, sbPath(id, "host"), req, &out)
}

// ListHosts lists the exposed ports.
func (c *Client) ListHosts(ctx context.Context, id string) (*api.HostListResponse, error) {
	var out api.HostListResponse
	return &out, c.get(ctx, sbPath(id, "host"), nil, &out)
}

// HideHost removes the URL of a port.
func (c *Client) HideHost(ctx context.Context, id string, port int) error {
	return c.del(ctx, sbPath(id, "host", fmt.Sprint(port)), nil, nil)
}

// Desktop starts the desktop (or a browser-only session) and returns its URL. With vnc, the
// answer also carries a websocket URL for your own noVNC client.
func (c *Client) Desktop(ctx context.Context, id string, req *api.DesktopRequest, vnc bool) (*api.DesktopResponse, error) {
	if req == nil {
		req = &api.DesktopRequest{}
	}
	var out api.DesktopResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: sbPath(id, "desktop"), query: query("vnc", boolq(vnc)), body: req}, &out)
}

// DesktopScreenshot returns a PNG of the sandbox desktop.
func (c *Client) DesktopScreenshot(ctx context.Context, id string) ([]byte, error) {
	resp, err := c.send(ctx, &request{method: http.MethodGet, path: sbPath(id) + api.DesktopScreenshotPath, accept: "image/png"})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// AddSSHKey authorizes a public key and returns how to reach sshd.
func (c *Client) AddSSHKey(ctx context.Context, id string, req *api.SSHKeyRequest) (*api.SSHKeyResponse, error) {
	var out api.SSHKeyResponse
	return &out, c.post(ctx, sbPath(id, "sshkey"), req, &out)
}

// wsURL turns an API path into a ws(s) URL.
func (c *Client) wsURL(path string, q url.Values) string {
	u := *c.base
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + api.BasePath + path
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// DialWebSocket opens an authenticated websocket to an API path (for example
// "/sandboxes/sb_1/pty"). Callers that only need bytes should use the Dial* helpers.
func (c *Client) DialWebSocket(ctx context.Context, path string, q url.Values) (*websocket.Conn, error) {
	h := http.Header{}
	c.setHeaders(h)
	conn, resp, err := websocket.Dial(ctx, c.wsURL(path, q), &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: h})
	if err != nil {
		if resp != nil && resp.StatusCode >= 300 {
			e := decodeError(resp)
			return nil, e
		}
		return nil, err
	}
	conn.SetReadLimit(-1)
	return conn, nil
}

// DialURL opens a websocket to a full ws(s):// or http(s):// URL (such as SSHKeyResponse.TunnelURL)
// with the client's credentials.
func (c *Client) DialURL(ctx context.Context, rawURL string) (*websocket.Conn, error) {
	rawURL = strings.Replace(strings.Replace(rawURL, "https://", "wss://", 1), "http://", "ws://", 1)
	h := http.Header{}
	c.setHeaders(h)
	conn, resp, err := websocket.Dial(ctx, rawURL, &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: h})
	if err != nil {
		if resp != nil && resp.StatusCode >= 300 {
			return nil, decodeError(resp)
		}
		return nil, err
	}
	conn.SetReadLimit(-1)
	return conn, nil
}

// DialSSHTunnel returns a byte stream to port 22 of the sandbox (binary websocket frames).
// The returned net.Conn stays valid until ctx ends or it is closed.
func (c *Client) DialSSHTunnel(ctx context.Context, id string) (net.Conn, error) {
	conn, err := c.DialWebSocket(ctx, sbPath(id, "ssh", "tunnel"), nil)
	if err != nil {
		return nil, err
	}
	return websocket.NetConn(ctx, conn, websocket.MessageBinary), nil
}

// DialForward returns a byte stream to a TCP port inside the sandbox.
func (c *Client) DialForward(ctx context.Context, id string, port int) (net.Conn, error) {
	conn, err := c.DialWebSocket(ctx, sbPath(id, "forward"), query("port", fmt.Sprint(port)))
	if err != nil {
		return nil, err
	}
	return websocket.NetConn(ctx, conn, websocket.MessageBinary), nil
}

// PTY is an interactive terminal in the sandbox.
type PTY struct {
	conn *websocket.Conn
	ctx  context.Context
	net.Conn
}

// DialPTY opens a terminal (cmd "" = login shell) of the given size.
func (c *Client) DialPTY(ctx context.Context, id string, cols, rows int, cmd string) (*PTY, error) {
	conn, err := c.DialWebSocket(ctx, sbPath(id, "pty"), query("cols", itoa(cols), "rows", itoa(rows), "cmd", cmd))
	if err != nil {
		return nil, err
	}
	return &PTY{conn: conn, ctx: ctx, Conn: websocket.NetConn(ctx, conn, websocket.MessageBinary)}, nil
}

// Resize tells the terminal its new size.
func (p *PTY) Resize(cols, rows int) error {
	msg := fmt.Sprintf(`{"type":"resize","cols":%d,"rows":%d}`, cols, rows)
	return p.conn.Write(p.ctx, websocket.MessageText, []byte(msg))
}

package agentclient

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// upgradedConn reads through the bufio.Reader used for the handshake so no bytes are lost.
type upgradedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *upgradedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// CloseWrite half-closes when the underlying connection supports it (TCP, vsock).
func (c *upgradedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}

// Upgrade performs an HTTP Upgrade handshake on a fresh connection and returns it.
func (c *Client) Upgrade(ctx context.Context, pathAndQuery, proto string) (net.Conn, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	req, _ := http.NewRequest(http.MethodGet, baseURL+pathAndQuery, nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", proto)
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
		err := decodeError(resp)
		resp.Body.Close()
		conn.Close()
		return nil, err
	}
	if !stop() {
		conn.Close()
		return nil, ctx.Err()
	}
	_ = conn.SetDeadline(time.Time{})
	return &upgradedConn{Conn: conn, r: br}, nil
}

// Forward opens a raw TCP stream to host:port inside the guest (host "" = 127.0.0.1).
func (c *Client) Forward(ctx context.Context, host string, port int) (net.Conn, error) {
	q := url.Values{"port": {strconv.Itoa(port)}}
	setIf(q, "host", host)
	return c.Upgrade(ctx, "/v1/forward?"+q.Encode(), agentapi.UpgradeTCP)
}

type PTYOptions struct {
	Cols, Rows int
	Cmd        string // empty: login shell
	User       string // empty: default user
	Cwd        string
}

// PTY opens an interactive terminal.
func (c *Client) PTY(ctx context.Context, o PTYOptions) (*PTYSession, error) {
	q := url.Values{}
	if o.Cols > 0 {
		q.Set("cols", strconv.Itoa(o.Cols))
	}
	if o.Rows > 0 {
		q.Set("rows", strconv.Itoa(o.Rows))
	}
	setIf(q, "cmd", o.Cmd)
	setIf(q, "user", o.User)
	setIf(q, "cwd", o.Cwd)
	conn, err := c.Upgrade(ctx, "/v1/pty?"+q.Encode(), agentapi.UpgradePTY)
	if err != nil {
		return nil, err
	}
	return &PTYSession{conn: conn}, nil
}

// PTYSession is an io.ReadWriteCloser over the frame protocol: Read returns terminal
// output and io.EOF after the exit frame (see ExitCode); Write sends keystrokes.
type PTYSession struct {
	conn    net.Conn
	wmu     sync.Mutex
	pending []byte
	exit    *int
}

var ErrPTYClosed = errors.New("agentclient: pty closed without exit status")

func (p *PTYSession) Read(b []byte) (int, error) {
	for len(p.pending) == 0 {
		if p.exit != nil {
			return 0, io.EOF
		}
		kind, payload, err := agentapi.ReadFrame(p.conn)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return 0, ErrPTYClosed
			}
			return 0, err
		}
		switch kind {
		case agentapi.FrameData:
			p.pending = payload
		case agentapi.FrameExit:
			code, err := agentapi.ParseExit(payload)
			if err != nil {
				return 0, err
			}
			p.exit = &code
		}
	}
	n := copy(b, p.pending)
	p.pending = p.pending[n:]
	return n, nil
}

func (p *PTYSession) Write(b []byte) (int, error) {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	for off := 0; off < len(b); off += 32 << 10 {
		end := min(off+32<<10, len(b))
		if err := agentapi.WriteFrame(p.conn, agentapi.FrameData, b[off:end]); err != nil {
			return off, err
		}
	}
	return len(b), nil
}

func (p *PTYSession) Resize(cols, rows int) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	return agentapi.WriteFrame(p.conn, agentapi.FrameResize, agentapi.ResizePayload(uint16(cols), uint16(rows)))
}

// ExitCode is set once Read has returned io.EOF.
func (p *PTYSession) ExitCode() (int, bool) {
	if p.exit == nil {
		return 0, false
	}
	return *p.exit, true
}

func (p *PTYSession) Close() error { return p.conn.Close() }

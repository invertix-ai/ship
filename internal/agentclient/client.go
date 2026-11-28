// Package agentclient is the Go client for ship-agent (pkg/agentapi). shipd builds one per
// sandbox from runtime.Driver.DialAgent and the sandbox agent token.
package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// DialFunc opens a new stream to the agent (vsock, TCP, ...).
type DialFunc func(ctx context.Context) (net.Conn, error)

type Client struct {
	dial  DialFunc
	token string
	hc    *http.Client
}

// baseURL is a placeholder: every connection comes from the dial function.
const baseURL = "http://ship-agent"

// New returns a client that opens connections with dial and authenticates with token.
func New(dial DialFunc, token string) *Client {
	tr := &http.Transport{
		DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 0, // sync exec may take up to 10 minutes
		DisableCompression:    true,
	}
	return &Client{dial: dial, token: token, hc: &http.Client{Transport: tr}}
}

// NewTCP is a convenience for agents reachable at a TCP address (docker driver, tests).
func NewTCP(addr, token string) *Client {
	return New(func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}, token)
}

// Close releases idle connections.
func (c *Client) Close() { c.hc.CloseIdleConnections() }

// Error is a non-2xx answer from the agent.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("ship-agent: %d %s: %s", e.Status, e.Code, e.Message)
}

// IsNotFound reports whether err is a 404 from the agent.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// ErrorCode returns the agent error code of err, or "".
func ErrorCode(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func decodeError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var eb api.ErrorBody
	if json.Unmarshal(b, &eb) == nil && eb.Code != "" {
		return &Error{Status: resp.StatusCode, Code: eb.Code, Message: eb.Message}
	}
	return &Error{Status: resp.StatusCode, Code: http.StatusText(resp.StatusCode), Message: string(bytes.TrimSpace(b))}
}

// Raw sends a request and returns the response for the caller to consume (pass-through
// proxying in shipd). Non-2xx responses are returned as *Error.
func (c *Client) Raw(ctx context.Context, method, pathAndQuery string, body io.Reader, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, baseURL+pathAndQuery, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, decodeError(resp)
	}
	return resp, nil
}

// do sends in as JSON (when non-nil) and decodes the answer into out (when non-nil).
func (c *Client) do(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var body io.Reader
	ct := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, ct = bytes.NewReader(b), "application/json"
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	resp, err := c.Raw(ctx, method, path, body, ct)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func get[T any](c *Client, ctx context.Context, path string, q url.Values) (*T, error) {
	var out T
	if err := c.do(ctx, http.MethodGet, path, q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func send[T any](c *Client, ctx context.Context, method, path string, in any) (*T, error) {
	var out T
	if err := c.do(ctx, method, path, nil, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------- health, configure ----------

func (c *Client) Health(ctx context.Context) (*agentapi.Health, error) {
	return get[agentapi.Health](c, ctx, "/v1/health", nil)
}

// WaitReady polls /v1/health until the agent answers or ctx ends.
func (c *Client) WaitReady(ctx context.Context, every time.Duration) (*agentapi.Health, error) {
	for {
		hctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		h, err := c.Health(hctx)
		cancel()
		if err == nil {
			return h, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("agent not ready: %w (last error: %v)", ctx.Err(), err)
		case <-time.After(every):
		}
	}
}

func (c *Client) Configure(ctx context.Context, cfg agentapi.Config) (*agentapi.ConfigureResult, error) {
	return send[agentapi.ConfigureResult](c, ctx, http.MethodPost, "/v1/configure", cfg)
}

// Reidentify gives a guest restored from another machine's memory its own identity. The
// client must use the token of the machine it was copied from.
func (c *Client) Reidentify(ctx context.Context, req agentapi.ReidentifyRequest) (*agentapi.ReidentifyResult, error) {
	return send[agentapi.ReidentifyResult](c, ctx, http.MethodPost, "/v1/reidentify", req)
}

// ---------- exec, processes ----------

// Exec runs a command synchronously.
func (c *Client) Exec(ctx context.Context, req api.CommandRequest) (*api.CommandResult, error) {
	req.Detached, req.Stream = false, false
	return send[api.CommandResult](c, ctx, http.MethodPost, "/v1/exec", req)
}

// ExecDetached starts a background command and returns at once.
func (c *Client) ExecDetached(ctx context.Context, req api.CommandRequest) (*api.DetachedCommand, error) {
	req.Detached, req.Stream = true, false
	return send[api.DetachedCommand](c, ctx, http.MethodPost, "/v1/exec", req)
}

// ExecStream runs a command and streams its output. Cancelling ctx (or closing the
// stream) kills the command.
func (c *Client) ExecStream(ctx context.Context, req api.CommandRequest) (*EventStream, error) {
	req.Detached, req.Stream = false, true
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	resp, err := c.Raw(ctx, http.MethodPost, "/v1/exec", bytes.NewReader(b), "application/json")
	if err != nil {
		return nil, err
	}
	return newEventStream(resp.Body), nil
}

// StatusOptions selects what output a status call returns: with offsets, the bytes after
// them; otherwise the last TailBytes.
type StatusOptions struct {
	TailBytes    int64
	StdoutOffset *int64
	StderrOffset *int64
}

func (c *Client) ProcessStatus(ctx context.Context, pid int, o StatusOptions) (*api.CommandStatus, error) {
	q := url.Values{}
	if o.TailBytes > 0 {
		q.Set("tailBytes", strconv.FormatInt(o.TailBytes, 10))
	}
	if o.StdoutOffset != nil {
		q.Set("stdoutOffset", strconv.FormatInt(*o.StdoutOffset, 10))
	}
	if o.StderrOffset != nil {
		q.Set("stderrOffset", strconv.FormatInt(*o.StderrOffset, 10))
	}
	return get[api.CommandStatus](c, ctx, "/v1/processes/"+strconv.Itoa(pid), q)
}

// Attach streams output of a (detached) process from the given offsets until it exits.
// After 10 minutes the agent sends a "reconnect" event; call Attach again with its offsets.
func (c *Client) Attach(ctx context.Context, pid int, stdoutOffset, stderrOffset int64) (*EventStream, error) {
	q := url.Values{"stdoutOffset": {strconv.FormatInt(stdoutOffset, 10)}, "stderrOffset": {strconv.FormatInt(stderrOffset, 10)}}
	resp, err := c.Raw(ctx, http.MethodGet, "/v1/processes/"+strconv.Itoa(pid)+"/stream?"+q.Encode(), nil, "")
	if err != nil {
		return nil, err
	}
	return newEventStream(resp.Body), nil
}

func (c *Client) WriteStdin(ctx context.Context, pid int, req api.StdinRequest) error {
	return c.do(ctx, http.MethodPost, "/v1/processes/"+strconv.Itoa(pid)+"/stdin", nil, req, nil)
}

// Signal sends a signal ("TERM", "INT", "KILL", ...) to the process group.
func (c *Client) Signal(ctx context.Context, pid int, sig string) error {
	return c.do(ctx, http.MethodPost, "/v1/processes/"+strconv.Itoa(pid)+"/signal", nil, map[string]string{"signal": sig}, nil)
}

// Kill stops a process: TERM, then KILL after 5 s.
func (c *Client) Kill(ctx context.Context, pid int) (*api.CommandStopped, error) {
	return send[api.CommandStopped](c, ctx, http.MethodDelete, "/v1/processes/"+strconv.Itoa(pid), nil)
}

type HistoryQuery struct {
	Mode   string // "", commands, sync, stream, detached, process
	Q      string
	Limit  int
	Cursor string
}

func (c *Client) History(ctx context.Context, hq HistoryQuery) (*api.CommandHistoryResponse, error) {
	q := url.Values{}
	setIf(q, "mode", hq.Mode)
	setIf(q, "q", hq.Q)
	setIf(q, "cursor", hq.Cursor)
	if hq.Limit > 0 {
		q.Set("limit", strconv.Itoa(hq.Limit))
	}
	return get[api.CommandHistoryResponse](c, ctx, "/v1/history", q)
}

func (c *Client) HistoryGet(ctx context.Context, commandID string) (*api.CommandRecordResponse, error) {
	return get[api.CommandRecordResponse](c, ctx, "/v1/history/"+url.PathEscape(commandID), nil)
}

type LogsQuery struct {
	Stream   string // stdout (default) | stderr
	Offset   int64
	Limit    int64
	Encoding string // utf8 (default) | base64
}

func (c *Client) HistoryLogs(ctx context.Context, commandID string, lq LogsQuery) (*api.CommandLogs, error) {
	q := url.Values{"offset": {strconv.FormatInt(lq.Offset, 10)}}
	setIf(q, "stream", lq.Stream)
	setIf(q, "encoding", lq.Encoding)
	if lq.Limit > 0 {
		q.Set("limit", strconv.FormatInt(lq.Limit, 10))
	}
	return get[api.CommandLogs](c, ctx, "/v1/history/"+url.PathEscape(commandID)+"/logs", q)
}

func (c *Client) PS(ctx context.Context) (*api.ProcessList, error) {
	return get[api.ProcessList](c, ctx, "/v1/ps", nil)
}

func setIf(q url.Values, k, v string) {
	if v != "" {
		q.Set(k, v)
	}
}

// ---------- misc ----------

func (c *Client) Ports(ctx context.Context) (*agentapi.Ports, error) {
	return get[agentapi.Ports](c, ctx, "/v1/ports", nil)
}

func (c *Client) SSHKeys(ctx context.Context) (*agentapi.SSHInfo, error) {
	return get[agentapi.SSHInfo](c, ctx, "/v1/sshkeys", nil)
}

func (c *Client) AddSSHKey(ctx context.Context, req api.SSHKeyRequest) (*agentapi.SSHInfo, error) {
	return send[agentapi.SSHInfo](c, ctx, http.MethodPost, "/v1/sshkeys", req)
}

// Sync flushes guest filesystems (call before a snapshot).
func (c *Client) Sync(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/sync", nil, nil, nil)
}

func (c *Client) Metrics(ctx context.Context) (*agentapi.Metrics, error) {
	return get[agentapi.Metrics](c, ctx, "/v1/metrics", nil)
}

func (c *Client) Shutdown(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/shutdown", nil, nil, nil)
}

// ---------- desktop ----------

func (c *Client) DesktopStart(ctx context.Context, req api.DesktopRequest) (*agentapi.DesktopInfo, error) {
	return send[agentapi.DesktopInfo](c, ctx, http.MethodPost, "/v1/desktop/start", req)
}

// Screenshot returns a PNG of the desktop.
func (c *Client) Screenshot(ctx context.Context) ([]byte, error) {
	resp, err := c.Raw(ctx, http.MethodGet, "/v1/desktop/screenshot", nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func (c *Client) DesktopInput(ctx context.Context, actions ...agentapi.InputAction) error {
	return c.do(ctx, http.MethodPost, "/v1/desktop/input", nil, agentapi.InputRequest{Actions: actions}, nil)
}

type RecordResult struct {
	OK        bool   `json:"ok"`
	Path      string `json:"path"`
	Recording bool   `json:"recording"`
}

// Record starts ("start") or stops ("stop") an mp4 screen recording.
func (c *Client) Record(ctx context.Context, action, path string) (*RecordResult, error) {
	return send[RecordResult](c, ctx, http.MethodPost, "/v1/desktop/record", map[string]string{"action": action, "path": path})
}

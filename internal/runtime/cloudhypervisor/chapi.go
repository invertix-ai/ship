package cloudhypervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// chAPI talks to one Cloud Hypervisor process over its API socket.
type chAPI struct {
	sock   string
	client *http.Client
}

func newCHAPI(sock string) *chAPI {
	return &chAPI{sock: sock, client: &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
			DisableKeepAlives: true,
		},
	}}
}

func (a *chAPI) do(ctx context.Context, method, endpoint string, out any) error {
	return a.doBody(ctx, method, endpoint, nil, out)
}

func (a *chAPI) doBody(ctx context.Context, method, endpoint string, in, out any) error {
	var reqBody io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost/api/v1/"+endpoint, reqBody)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("cloud-hypervisor %s: %s: %s", endpoint, resp.Status, strings.TrimSpace(string(body)))
	}
	if out != nil && len(body) > 0 {
		return json.Unmarshal(body, out)
	}
	return nil
}

func (a *chAPI) put(ctx context.Context, endpoint string) error {
	return a.do(ctx, http.MethodPut, endpoint, nil)
}

// state returns the VM state reported by vm.info: Created, Running, Shutdown, Paused.
func (a *chAPI) state(ctx context.Context) (string, error) {
	var info struct {
		State string `json:"state"`
	}
	if err := a.do(ctx, http.MethodGet, "vm.info", &info); err != nil {
		return "", err
	}
	return info.State, nil
}

func (a *chAPI) ping(ctx context.Context) error { return a.do(ctx, http.MethodGet, "vmm.ping", nil) }
func (a *chAPI) pause(ctx context.Context) error {
	return a.put(ctx, "vm.pause")
}
func (a *chAPI) resume(ctx context.Context) error      { return a.put(ctx, "vm.resume") }
func (a *chAPI) powerButton(ctx context.Context) error { return a.put(ctx, "vm.power-button") }
func (a *chAPI) vmmShutdown(ctx context.Context) error { return a.put(ctx, "vmm.shutdown") }

// snapshot writes memory, device state and config of a paused VM to dir.
func (a *chAPI) snapshot(ctx context.Context, dir string) error {
	return a.doBody(ctx, http.MethodPut, "vm.snapshot", map[string]string{"destination_url": "file://" + dir}, nil)
}

package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ControlPlane calls the Ship API from inside a sandbox with the sandbox-bound key.
type ControlPlane struct {
	BaseURL   string // $SHIP_API_URL, with or without /api/v1
	APIKey    string // $SHIP_API_KEY
	SandboxID string // $SHIP_SANDBOX_ID
	HTTP      *http.Client
}

// ControlPlaneFromEnv reads SHIP_API_URL, SHIP_API_KEY and SHIP_SANDBOX_ID from the
// environment, falling back to /etc/ship/env.
func ControlPlaneFromEnv() (*ControlPlane, error) {
	file := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(DefaultConfig().EtcShipDir, "env")); err == nil {
		file = ParseEnvFile(string(b))
	}
	get := func(k string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return file[k]
	}
	cp := &ControlPlane{BaseURL: get("SHIP_API_URL"), APIKey: get("SHIP_API_KEY"), SandboxID: get("SHIP_SANDBOX_ID"), HTTP: &http.Client{Timeout: 60 * time.Second}}
	if cp.SandboxID == "" {
		if b, err := os.ReadFile(agentapi.ConfigPath); err == nil {
			var c agentapi.Config
			if json.Unmarshal(b, &c) == nil {
				cp.SandboxID = c.SandboxID
			}
		}
	}
	var missing []string
	for k, v := range map[string]string{"SHIP_API_URL": cp.BaseURL, "SHIP_API_KEY": cp.APIKey, "SHIP_SANDBOX_ID": cp.SandboxID} {
		if v == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}
	return cp, nil
}

func (c *ControlPlane) url(path string) string {
	base := strings.TrimRight(c.BaseURL, "/")
	if !strings.HasSuffix(base, api.BasePath) {
		base += api.BasePath
	}
	return base + path
}

func (c *ControlPlane) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(path), body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		var eb api.ErrorBody
		if json.Unmarshal(b, &eb) == nil && eb.Message != "" {
			return fmt.Errorf("%s (%s)", eb.Message, eb.Code)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Host exposes a port of this sandbox (POST /sandboxes/{id}/host).
func (c *ControlPlane) Host(ctx context.Context, req api.HostRequest) (*api.HostResponse, error) {
	var out api.HostResponse
	if err := c.call(ctx, http.MethodPost, "/sandboxes/"+c.SandboxID+"/host", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Self returns this sandbox as raw JSON.
func (c *ControlPlane) Self(ctx context.Context) (json.RawMessage, error) {
	var out json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/sandboxes/"+c.SandboxID, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

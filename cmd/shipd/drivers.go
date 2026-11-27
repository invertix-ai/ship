package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/config"
	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/core/coretest"
	"github.com/VishiATChoudhary/ship/internal/core/wire"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/runtime/docker"
)

func newDriver(ctx context.Context, cfg *config.Config, log *slog.Logger) (runtime.Driver, error) {
	switch cfg.Driver {
	case "docker":
		dc, err := dockerConfig(cfg.DriverOptions)
		if err != nil {
			return nil, fmt.Errorf("driverOptions: %w", err)
		}
		return docker.New(dc), nil
	case "cloudhypervisor":
		return newCloudHypervisor(ctx, cfg, log)
	case "fake":
		// In-memory driver for demos and tests (no real machines).
		return coretest.NewFakeDriver(), nil
	}
	return nil, fmt.Errorf("unknown driver %q", cfg.Driver)
}

func driverDoctor(ctx context.Context, cfg *config.Config) bool {
	switch cfg.Driver {
	case "docker":
		out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").CombinedOutput()
		ok := check(err == nil, "docker daemon reachable", strings.TrimSpace(string(out)))
		dc, _ := dockerConfig(cfg.DriverOptions)
		img := "ship-sandbox:latest"
		if v, ok := dc.Images[cfg.Defaults.Image]; ok {
			img = v
		}
		err = exec.CommandContext(ctx, "docker", "image", "inspect", img).Run()
		ok = check(err == nil, "sandbox image "+img, map[bool]string{true: "", false: "missing: build it with images/sandbox/build.sh"}[err == nil]) && ok
		return ok
	case "cloudhypervisor":
		return cloudHypervisorDoctor(ctx, cfg)
	}
	return true
}

// wireServices connects the AgentService and CredentialService implementations
// (internal/agents, internal/credentials, internal/aiproxy) to core. The returned func
// shuts them down.
func wireServices(ctx context.Context, c *core.Core, log *slog.Logger) func() {
	s, err := wire.New(ctx, c, log)
	if err != nil {
		log.Error("integrated agents and AI credentials disabled", "err", err)
		return func() {}
	}
	return s.Close
}

// dockerConfig decodes driverOptions through JSON so keys match docker.Config fields
// case-insensitively (agentHostIP, agenthostip and AgentHostIP all work).
func dockerConfig(opts map[string]any) (docker.Config, error) {
	var dc docker.Config
	if len(opts) == 0 {
		return dc, nil
	}
	b, err := json.Marshal(opts)
	if err != nil {
		return dc, err
	}
	return dc, json.Unmarshal(b, &dc)
}

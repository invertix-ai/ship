//go:build linux

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/VishiATChoudhary/ship/internal/config"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/runtime/cloudhypervisor"
)

func newCloudHypervisor(ctx context.Context, cfg *config.Config, log *slog.Logger) (runtime.Driver, error) {
	var cc cloudhypervisor.Config
	if err := remarshal(cfg.DriverOptions, &cc); err != nil {
		return nil, fmt.Errorf("driverOptions: %w", err)
	}
	return cloudhypervisor.New(ctx, cc, cloudhypervisor.Options{Logger: log})
}

func cloudHypervisorDoctor(ctx context.Context, cfg *config.Config) bool {
	ok := true
	_, err := os.Stat("/dev/kvm")
	ok = check(err == nil, "/dev/kvm present", errStr(err)) && ok
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err == nil {
		f.Close()
	}
	ok = check(err == nil, "/dev/kvm usable", errStr(err)) && ok
	return ok
}

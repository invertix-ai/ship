//go:build !linux

package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/VishiATChoudhary/ship/internal/config"
	"github.com/VishiATChoudhary/ship/internal/runtime"
)

func newCloudHypervisor(context.Context, *config.Config, *slog.Logger) (runtime.Driver, error) {
	return nil, errors.New("the cloudhypervisor driver needs Linux with /dev/kvm; use driver: docker on this host")
}

func cloudHypervisorDoctor(context.Context, *config.Config) bool {
	return check(false, "cloudhypervisor driver", "needs Linux with /dev/kvm")
}

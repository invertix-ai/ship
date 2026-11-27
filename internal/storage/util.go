package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

func sortNewestFirst(s []SnapshotInfo) {
	sort.SliceStable(s, func(i, j int) bool { return s[i].CreatedAt.After(s[j].CreatedAt) })
}

// waitPath waits up to 15 s for a device node (udev creates zvol links asynchronously).
func waitPath(ctx context.Context, path string) error {
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("storage: device %s did not appear", path)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// evalDevice resolves /dev/zvol/... symlinks to /dev/zdN so lsblk lists its partitions.
func evalDevice(p string) (string, error) {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return p, nil //nolint:nilerr // fall back to the link itself (tests, odd udev setups)
	}
	return r, nil
}

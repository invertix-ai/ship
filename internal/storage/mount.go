package storage

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// RootfsLabel is the filesystem label of the root partition of Ubuntu cloud images (and
// of images built by images/sandbox/vm).
const RootfsLabel = "cloudimg-rootfs"

type partition struct {
	Name   string
	Type   string
	FSType string
	Label  string
	Size   int64
}

// parseLsblk parses `lsblk -nrbpo NAME,TYPE,FSTYPE,LABEL,SIZE` output. Empty columns
// appear as empty fields; lsblk -r escapes spaces as \x20 so splitting on space is safe.
func parseLsblk(out string) []partition {
	var parts []partition
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, " ")
		if len(f) < 5 {
			continue
		}
		size, _ := strconv.ParseInt(f[4], 10, 64)
		parts = append(parts, partition{Name: f[0], Type: f[1], FSType: f[2], Label: unescapeLsblk(f[3]), Size: size})
	}
	return parts
}

func unescapeLsblk(s string) string { return strings.ReplaceAll(s, `\x20`, " ") }

// pickRoot chooses the root partition: label cloudimg-rootfs, else the largest Linux
// filesystem partition.
func pickRoot(parts []partition) (string, error) {
	var best partition
	for _, p := range parts {
		if p.Type != "part" {
			continue
		}
		if p.Label == RootfsLabel {
			return p.Name, nil
		}
		switch p.FSType {
		case "ext4", "ext3", "xfs", "btrfs":
			if p.Size > best.Size {
				best = p
			}
		}
	}
	if best.Name == "" {
		return "", fmt.Errorf("%w: no root partition found", ErrNotFound)
	}
	return best.Name, nil
}

// findRootPartition waits for udev to create the partition nodes of dev and returns the
// root partition device.
func findRootPartition(ctx context.Context, r Runner, dev string) (string, error) {
	var lastErr error
	for i := 0; i < 50; i++ {
		_, _ = r.Run(ctx, "udevadm", "settle", "--timeout=5")
		out, err := r.Run(ctx, "lsblk", "-nrbpo", "NAME,TYPE,FSTYPE,LABEL,SIZE", dev)
		if err == nil {
			if p, err := pickRoot(parseLsblk(string(out))); err == nil {
				return p, nil
			} else {
				lastErr = err
			}
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", lastErr
}

// mountReadOnly mounts part on a new temporary directory. It first tries a plain read
// only mount (which replays an ext4 journal when the device is writable, giving the
// consistent view of a crash consistent snapshot) and falls back to noload.
func mountReadOnly(ctx context.Context, r Runner, part string, tryReplay bool) (string, func() error, error) {
	dir, err := os.MkdirTemp("", "ship-browse-")
	if err != nil {
		return "", nil, err
	}
	opts := []string{"ro,nosuid,nodev,noexec,noload"}
	if tryReplay {
		opts = append([]string{"ro,nosuid,nodev,noexec"}, opts...)
	}
	var mountErr error
	for _, o := range opts {
		if _, mountErr = r.Run(ctx, "mount", "-o", o, part, dir); mountErr == nil {
			break
		}
	}
	if mountErr != nil {
		os.Remove(dir)
		return "", nil, mountErr
	}
	unmount := func() error {
		if _, err := r.Run(context.Background(), "umount", dir); err != nil {
			if _, err2 := r.Run(context.Background(), "umount", "-l", dir); err2 != nil {
				return err
			}
		}
		return os.Remove(dir)
	}
	return dir, unmount, nil
}

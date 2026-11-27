// Package storage provides the disk backends of the cloudhypervisor driver.
//
// Every sandbox has one block device (a ZFS zvol or a raw file on a reflink capable
// filesystem) that is created from a base image or cloned from a snapshot. Snapshots are
// cheap copy-on-write copies of that disk. Saved copies are independent of the sandbox and
// survive Delete.
//
// All host commands (zfs, losetup, mount, cp, ...) go through a Runner so the logic can be
// unit tested without root.
package storage

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Snapshot kinds.
const (
	KindAuto  = "auto"  // periodic, crash consistent
	KindStop  = "stop"  // taken after guest sync + pause
	KindSaved = "saved" // durable copy, independent of the sandbox
	KindBase  = "base"  // base image
)

var (
	ErrNotFound   = errors.New("storage: not found")
	ErrExists     = errors.New("storage: already exists")
	ErrInvalidRef = errors.New("storage: invalid snapshot ref")
	ErrInvalidArg = errors.New("storage: invalid argument")
)

// SnapshotInfo describes one snapshot.
type SnapshotInfo struct {
	Ref       string // backend specific, opaque to callers (zfs: full snapshot name; reflink: file path)
	SandboxID string // empty for base images and saved copies
	Kind      string // auto | stop | saved | base
	Name      string // image or saved copy name for base and saved
	CreatedAt time.Time
	SizeBytes int64
}

// Backend is a disk store. Implementations must be safe for concurrent use for different
// sandbox IDs; calls for the same sandbox are serialized by the caller.
type Backend interface {
	Name() string

	// ImportImage stores a raw disk image file as base image name (replacing nothing:
	// fails with ErrExists when the image exists).
	ImportImage(ctx context.Context, name, rawPath string) error
	ImageExists(ctx context.Context, name string) (bool, error)

	// CreateFromImage creates the sandbox disk from a base image, grown to sizeGB
	// (0 keeps the image size).
	CreateFromImage(ctx context.Context, sandboxID, image string, sizeGB int) error
	// CloneFromSnapshot creates the sandbox disk from any snapshot (fork, saved copy).
	CloneFromSnapshot(ctx context.Context, sandboxID, ref string, sizeGB int) error
	Exists(ctx context.Context, sandboxID string) (bool, error)
	// DevicePath is the path handed to the hypervisor (block device or file).
	DevicePath(sandboxID string) string
	Resize(ctx context.Context, sandboxID string, sizeGB int) error
	// Delete removes the disk and all its snapshots (saved copies stay).
	Delete(ctx context.Context, sandboxID string) error

	Snapshot(ctx context.Context, sandboxID, kind string) (SnapshotInfo, error)
	// ListSnapshots returns the snapshots of a sandbox, newest first.
	ListSnapshots(ctx context.Context, sandboxID string) ([]SnapshotInfo, error)
	DeleteSnapshot(ctx context.Context, ref string) error
	// Rollback resets the sandbox disk to one of its own snapshots. Newer snapshots of the
	// sandbox are destroyed.
	Rollback(ctx context.Context, ref string) error
	// ChangedSince reports whether the sandbox disk was written after its snapshot ref.
	ChangedSince(ctx context.Context, ref string) (bool, error)
	// SaveCopy makes a durable copy of ref named name.
	SaveCopy(ctx context.Context, ref, name string) (SnapshotInfo, error)
	// ParseRef decodes a ref without touching the disk.
	ParseRef(ref string) (SnapshotInfo, error)

	// OpenSnapshotReadOnly mounts the root filesystem of a snapshot read only and returns
	// the mount point. cleanup unmounts and releases everything.
	OpenSnapshotReadOnly(ctx context.Context, ref string) (root string, cleanup func() error, err error)

	// Usage reports total and free space of the store in bytes.
	Usage(ctx context.Context) (total, free int64, err error)
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidName reports whether s is safe as a sandbox ID, image or saved copy name
// (it ends up in dataset names and file paths).
func ValidName(s string) bool { return nameRe.MatchString(s) && !strings.Contains(s, "..") }

func checkName(what, s string) error {
	if !ValidName(s) {
		return fmt.Errorf("%w: bad %s %q", ErrInvalidArg, what, s)
	}
	return nil
}

func checkKind(kind string) error {
	if kind != KindAuto && kind != KindStop {
		return fmt.Errorf("%w: snapshot kind %q (want auto or stop)", ErrInvalidArg, kind)
	}
	return nil
}

// snapName builds "<kind>-<unix millis>".
func snapName(kind string, t time.Time) string {
	return kind + "-" + strconv.FormatInt(t.UnixMilli(), 10)
}

// parseSnapName decodes "<kind>-<unix millis>". ok is false for foreign names.
func parseSnapName(s string) (kind string, t time.Time, ok bool) {
	k, ms, found := strings.Cut(s, "-")
	if !found || (k != KindAuto && k != KindStop) {
		return "", time.Time{}, false
	}
	n, err := strconv.ParseInt(ms, 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	return k, time.UnixMilli(n).UTC(), true
}

// clock is replaced in tests.
var now = func() time.Time { return time.Now().UTC() }

package cloudhypervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/storage"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func toRef(s storage.SnapshotInfo) runtime.SnapshotRef {
	return runtime.SnapshotRef{ID: s.Ref, SandboxID: s.SandboxID, Kind: s.Kind, CreatedAt: s.CreatedAt, SizeBytes: s.SizeBytes}
}

// Snapshot captures the disk. "auto" is taken while the VM runs (crash consistent; zvols
// are opened with O_DIRECT so nothing is left in the host page cache). "stop" is taken by
// the caller after /v1/sync and Pause. Retention runs after every auto snapshot.
func (d *Driver) Snapshot(ctx context.Context, id, kind string) (runtime.SnapshotRef, error) {
	if !storage.ValidName(id) {
		return runtime.SnapshotRef{}, runtime.ErrNotFound
	}
	info, err := d.disks.Snapshot(ctx, id, kind)
	if err != nil {
		return runtime.SnapshotRef{}, mapStorageErr(err)
	}
	if kind == storage.KindAuto {
		if _, err := storage.Prune(ctx, d.disks, id, d.cfg.KeepAutoSnapshots); err != nil {
			d.log.Warn("cloudhypervisor: snapshot retention", "sandbox", id, "err", err)
		}
	}
	return toRef(info), nil
}

func (d *Driver) ListSnapshots(ctx context.Context, id string) ([]runtime.SnapshotRef, error) {
	if !storage.ValidName(id) {
		return nil, nil
	}
	snaps, err := d.disks.ListSnapshots(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]runtime.SnapshotRef, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, toRef(s))
	}
	return out, nil
}

func (d *Driver) DeleteSnapshot(ctx context.Context, ref string) error {
	if ref == "" {
		return runtime.ErrNotFound
	}
	d.browse.drop(ref)
	return mapStorageErr(d.disks.DeleteSnapshot(ctx, ref))
}

// SaveSnapshot makes an independent copy (zfs send | recv, or a reflink copy). Names that
// are not safe as dataset or file names are sanitized with a hash suffix.
func (d *Driver) SaveSnapshot(ctx context.Context, ref, name string) (runtime.SnapshotRef, error) {
	info, err := d.disks.SaveCopy(ctx, ref, safeName(name))
	if err != nil {
		return runtime.SnapshotRef{}, mapStorageErr(err)
	}
	return toRef(info), nil
}

func safeName(name string) string {
	if storage.ValidName(name) {
		return name
	}
	var b strings.Builder
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			b.WriteRune(c)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 64 {
			break
		}
	}
	sum := sha256.Sum256([]byte(name))
	return "s" + strings.Trim(strings.ReplaceAll(b.String(), "..", "-"), ".-") + "-" + hex.EncodeToString(sum[:4])
}

func (d *Driver) SnapshotTree(ctx context.Context, ref, root string, max int) ([]api.TreeEntry, bool, error) {
	m, err := d.browse.open(ctx, ref)
	if err != nil {
		return nil, false, mapStorageErr(err)
	}
	defer m.release()
	entries, truncated, err := walkTree(m.root, root, max)
	if errors.Is(err, errNotFound) {
		return nil, false, runtime.ErrNotFound
	}
	return entries, truncated, err
}

func (d *Driver) SnapshotRead(ctx context.Context, ref, path string) (io.ReadCloser, bool, error) {
	m, err := d.browse.open(ctx, ref)
	if err != nil {
		return nil, false, mapStorageErr(err)
	}
	rc, isTar, err := readPath(m.root, path)
	if err != nil {
		m.release()
		if errors.Is(err, errNotFound) {
			return nil, false, runtime.ErrNotFound
		}
		return nil, false, err
	}
	return &releasingReader{ReadCloser: rc, release: m.release}, isTar, nil
}

type releasingReader struct {
	io.ReadCloser
	release func()
}

func (r *releasingReader) Close() error {
	err := r.ReadCloser.Close()
	r.release()
	return err
}

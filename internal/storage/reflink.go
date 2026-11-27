package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Reflink stores disks as raw files on a filesystem with reflink support (XFS with
// reflink=1, Btrfs). Copies use `cp --reflink=always`, so they are instant and share
// blocks until written:
//
//	<dir>/images/<name>.raw
//	<dir>/sb/<id>/disk.raw
//	<dir>/sb/<id>/snaps/<kind>-<ms>.raw
//	<dir>/saved/<name>.raw
//
// Refs are absolute file paths.
type Reflink struct {
	Dir    string
	Runner Runner
}

func NewReflink(dir string, r Runner) *Reflink {
	if r == nil {
		r = ExecRunner{}
	}
	return &Reflink{Dir: filepath.Clean(dir), Runner: r}
}

func (f *Reflink) Name() string { return "reflink" }

func (f *Reflink) imagePath(name string) string { return filepath.Join(f.Dir, "images", name+".raw") }
func (f *Reflink) sbDir(id string) string       { return filepath.Join(f.Dir, "sb", id) }
func (f *Reflink) snapDir(id string) string     { return filepath.Join(f.sbDir(id), "snaps") }
func (f *Reflink) savedPath(n string) string    { return filepath.Join(f.Dir, "saved", n+".raw") }
func (f *Reflink) DevicePath(id string) string  { return filepath.Join(f.sbDir(id), "disk.raw") }

// Init creates the directory layout.
func (f *Reflink) Init(context.Context) error {
	for _, d := range []string{"images", "sb", "saved"} {
		if err := os.MkdirAll(filepath.Join(f.Dir, d), 0o700); err != nil {
			return err
		}
	}
	return nil
}

func (f *Reflink) copy(ctx context.Context, src, dst string) error {
	tmp := dst + ".tmp"
	if _, err := f.Runner.Run(ctx, "cp", "--reflink=always", "--sparse=always", src, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func fileExists(p string) (bool, error) {
	_, err := os.Stat(p)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (f *Reflink) ImageExists(_ context.Context, name string) (bool, error) {
	if err := checkName("image", name); err != nil {
		return false, err
	}
	return fileExists(f.imagePath(name))
}

func (f *Reflink) ImportImage(ctx context.Context, name, rawPath string) error {
	if ok, err := f.ImageExists(ctx, name); err != nil {
		return err
	} else if ok {
		return ErrExists
	}
	if err := os.MkdirAll(filepath.Dir(f.imagePath(name)), 0o700); err != nil {
		return err
	}
	// Plain copy (the source may live on another filesystem); cp falls back to a
	// normal copy with --reflink=auto.
	tmp := f.imagePath(name) + ".tmp"
	if _, err := f.Runner.Run(ctx, "cp", "--reflink=auto", "--sparse=always", rawPath, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, f.imagePath(name))
}

func (f *Reflink) Exists(_ context.Context, id string) (bool, error) {
	if err := checkName("sandbox id", id); err != nil {
		return false, err
	}
	return fileExists(f.DevicePath(id))
}

func (f *Reflink) CreateFromImage(ctx context.Context, id, image string, sizeGB int) error {
	if err := checkName("image", image); err != nil {
		return err
	}
	return f.create(ctx, id, f.imagePath(image), sizeGB)
}

func (f *Reflink) CloneFromSnapshot(ctx context.Context, id, ref string, sizeGB int) error {
	if _, err := f.ParseRef(ref); err != nil {
		return err
	}
	return f.create(ctx, id, ref, sizeGB)
}

func (f *Reflink) create(ctx context.Context, id, src string, sizeGB int) error {
	if err := checkName("sandbox id", id); err != nil {
		return err
	}
	if ok, err := fileExists(src); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, src)
	}
	if ok, _ := fileExists(f.DevicePath(id)); ok {
		return fmt.Errorf("%w: disk of %s", ErrExists, id)
	}
	if err := os.MkdirAll(f.snapDir(id), 0o700); err != nil {
		return err
	}
	if err := f.copy(ctx, src, f.DevicePath(id)); err != nil {
		return err
	}
	if sizeGB > 0 {
		return f.Resize(ctx, id, sizeGB)
	}
	return nil
}

// Resize grows the file (never shrinks).
func (f *Reflink) Resize(_ context.Context, id string, sizeGB int) error {
	p := f.DevicePath(id)
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	want := int64(sizeGB) << 30
	if want <= st.Size() {
		return nil
	}
	return os.Truncate(p, want)
}

func (f *Reflink) Snapshot(ctx context.Context, id, kind string) (SnapshotInfo, error) {
	if err := checkName("sandbox id", id); err != nil {
		return SnapshotInfo{}, err
	}
	if err := checkKind(kind); err != nil {
		return SnapshotInfo{}, err
	}
	if ok, _ := fileExists(f.DevicePath(id)); !ok {
		return SnapshotInfo{}, fmt.Errorf("%w: disk of %s", ErrNotFound, id)
	}
	t := now()
	ref := filepath.Join(f.snapDir(id), snapName(kind, t)+".raw")
	if err := os.MkdirAll(f.snapDir(id), 0o700); err != nil {
		return SnapshotInfo{}, err
	}
	if err := f.copy(ctx, f.DevicePath(id), ref); err != nil {
		return SnapshotInfo{}, err
	}
	return SnapshotInfo{Ref: ref, SandboxID: id, Kind: kind, CreatedAt: t.Truncate(time.Millisecond)}, nil
}

func (f *Reflink) ListSnapshots(_ context.Context, id string) ([]SnapshotInfo, error) {
	if err := checkName("sandbox id", id); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(f.snapDir(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SnapshotInfo
	for _, e := range ents {
		info, err := f.ParseRef(filepath.Join(f.snapDir(id), e.Name()))
		if err != nil {
			continue
		}
		if fi, err := e.Info(); err == nil {
			info.SizeBytes = fi.Size()
		}
		out = append(out, info)
	}
	sortNewestFirst(out)
	return out, nil
}

func (f *Reflink) ParseRef(ref string) (SnapshotInfo, error) {
	if !filepath.IsAbs(ref) || filepath.Clean(ref) != ref {
		return SnapshotInfo{}, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
	}
	rel, err := filepath.Rel(f.Dir, ref)
	if err != nil || strings.HasPrefix(rel, "..") {
		return SnapshotInfo{}, fmt.Errorf("%w: %q not under %s", ErrInvalidRef, ref, f.Dir)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	base := func(s string) (string, bool) { return strings.CutSuffix(s, ".raw") }
	switch {
	case len(parts) == 4 && parts[0] == "sb" && parts[2] == "snaps" && ValidName(parts[1]):
		n, ok := base(parts[3])
		if !ok {
			break
		}
		kind, t, ok := parseSnapName(n)
		if !ok {
			break
		}
		return SnapshotInfo{Ref: ref, SandboxID: parts[1], Kind: kind, CreatedAt: t}, nil
	case len(parts) == 2 && parts[0] == "saved":
		if n, ok := base(parts[1]); ok && ValidName(n) {
			info := SnapshotInfo{Ref: ref, Kind: KindSaved, Name: n}
			if fi, err := os.Stat(ref); err == nil {
				info.CreatedAt = fi.ModTime().UTC()
			}
			return info, nil
		}
	case len(parts) == 2 && parts[0] == "images":
		if n, ok := base(parts[1]); ok && ValidName(n) {
			return SnapshotInfo{Ref: ref, Kind: KindBase, Name: n}, nil
		}
	}
	return SnapshotInfo{}, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
}

func (f *Reflink) DeleteSnapshot(_ context.Context, ref string) error {
	info, err := f.ParseRef(ref)
	if err != nil {
		return err
	}
	if info.Kind == KindBase {
		return fmt.Errorf("%w: refusing to delete base image %s", ErrInvalidArg, ref)
	}
	if err := os.Remove(ref); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrNotFound, ref)
		}
		return err
	}
	return nil
}

func (f *Reflink) Rollback(ctx context.Context, ref string) error {
	info, err := f.ParseRef(ref)
	if err != nil {
		return err
	}
	if info.SandboxID == "" {
		return fmt.Errorf("%w: rollback needs a snapshot of the sandbox itself", ErrInvalidArg)
	}
	if err := f.copy(ctx, ref, f.DevicePath(info.SandboxID)); err != nil {
		return err
	}
	snaps, err := f.ListSnapshots(ctx, info.SandboxID)
	if err != nil {
		return err
	}
	for _, s := range snaps {
		if s.CreatedAt.After(info.CreatedAt) {
			_ = os.Remove(s.Ref)
		}
	}
	return nil
}

// ChangedSince compares modification times: the disk is unchanged when ref is the newest
// snapshot and the disk file was not modified after the snapshot was taken.
func (f *Reflink) ChangedSince(ctx context.Context, ref string) (bool, error) {
	info, err := f.ParseRef(ref)
	if err != nil {
		return true, err
	}
	if info.SandboxID == "" {
		return true, nil
	}
	snaps, err := f.ListSnapshots(ctx, info.SandboxID)
	if err != nil || len(snaps) == 0 || snaps[0].Ref != ref {
		return true, err
	}
	d, err := os.Stat(f.DevicePath(info.SandboxID))
	if err != nil {
		return true, err
	}
	s, err := os.Stat(ref)
	if err != nil {
		return true, err
	}
	return d.ModTime().After(s.ModTime()), nil
}

func (f *Reflink) SaveCopy(ctx context.Context, ref, name string) (SnapshotInfo, error) {
	info, err := f.ParseRef(ref)
	if err != nil {
		return SnapshotInfo{}, err
	}
	if err := checkName("saved name", name); err != nil {
		return SnapshotInfo{}, err
	}
	dst := f.savedPath(name)
	if ok, _ := fileExists(dst); ok {
		return SnapshotInfo{}, fmt.Errorf("%w: saved copy %s", ErrExists, name)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return SnapshotInfo{}, err
	}
	if err := f.copy(ctx, ref, dst); err != nil {
		return SnapshotInfo{}, err
	}
	out := SnapshotInfo{Ref: dst, Kind: KindSaved, Name: name, CreatedAt: info.CreatedAt}
	if fi, err := os.Stat(dst); err == nil {
		out.SizeBytes = fi.Size()
	}
	return out, nil
}

func (f *Reflink) Delete(_ context.Context, id string) error {
	if err := checkName("sandbox id", id); err != nil {
		return err
	}
	return os.RemoveAll(f.sbDir(id))
}

func (f *Reflink) OpenSnapshotReadOnly(ctx context.Context, ref string) (string, func() error, error) {
	if _, err := f.ParseRef(ref); err != nil {
		return "", nil, err
	}
	if ok, _ := fileExists(ref); !ok {
		return "", nil, fmt.Errorf("%w: %s", ErrNotFound, ref)
	}
	out, err := f.Runner.Run(ctx, "losetup", "-P", "-r", "-f", "--show", ref)
	if err != nil {
		return "", nil, err
	}
	loop := strings.TrimSpace(string(out))
	detach := func() { _, _ = f.Runner.Run(context.Background(), "losetup", "-d", loop) }
	part, err := findRootPartition(ctx, f.Runner, loop)
	if err != nil {
		detach()
		return "", nil, err
	}
	dir, unmount, err := mountReadOnly(ctx, f.Runner, part, false)
	if err != nil {
		detach()
		return "", nil, err
	}
	return dir, func() error {
		err := unmount()
		detach()
		return err
	}, nil
}

// Usage runs df on the store directory.
func (f *Reflink) Usage(ctx context.Context) (int64, int64, error) {
	out, err := f.Runner.Run(ctx, "df", "-B1", "--output=size,avail", f.Dir)
	if err != nil {
		return 0, 0, err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	fl := strings.Fields(lines[len(lines)-1])
	if len(fl) != 2 {
		return 0, 0, fmt.Errorf("df: unexpected output %q", out)
	}
	total, _ := strconv.ParseInt(fl[0], 10, 64)
	free, _ := strconv.ParseInt(fl[1], 10, 64)
	return total, free, nil
}

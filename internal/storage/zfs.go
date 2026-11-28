package storage

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// ZFS stores disks as zvols under a dataset root (for example "tank/ship"):
//
//	<root>/images/<name>@base   base images
//	<root>/sb/<id>              sandbox disks, snapshots @auto-<ms> and @stop-<ms>
//	<root>/saved/<name>@<snap>  saved copies (zfs send | zfs recv, independent)
//	<root>/browse/<rand>        temporary clones for read only browsing
//	<root>/trash/<id>           deleted disks whose snapshots still back a clone
//
// Sandbox and image zvols use volmode=dev so the host never scans guest partition tables;
// browse clones use volmode=full to expose the partitions.
type ZFS struct {
	Root   string // dataset, e.g. "tank/ship"
	Runner Runner
	// DevDir is where zvol device nodes appear (default /dev/zvol).
	DevDir string
	// WaitDevice waits for a device node; replaced in tests.
	WaitDevice func(ctx context.Context, path string) error
}

func NewZFS(root string, r Runner) *ZFS {
	if r == nil {
		r = ExecRunner{}
	}
	return &ZFS{Root: strings.TrimSuffix(root, "/"), Runner: r, DevDir: "/dev/zvol", WaitDevice: waitPath}
}

func (z *ZFS) Name() string { return "zfs" }

func (z *ZFS) zfs(ctx context.Context, args ...string) (string, error) {
	out, err := z.Runner.Run(ctx, "zfs", args...)
	return string(out), err
}

func (z *ZFS) sbDS(id string) string        { return z.Root + "/sb/" + id }
func (z *ZFS) imageDS(name string) string   { return z.Root + "/images/" + name }
func (z *ZFS) savedDS(name string) string   { return z.Root + "/saved/" + name }
func (z *ZFS) dev(ds string) string         { return z.DevDir + "/" + ds }
func (z *ZFS) DevicePath(id string) string  { return z.dev(z.sbDS(id)) }
func (z *ZFS) imageSnap(name string) string { return z.imageDS(name) + "@base" }

// Init creates the parent datasets (idempotent).
func (z *ZFS) Init(ctx context.Context) error {
	for _, c := range []struct {
		ds   string
		opts []string
	}{
		{z.Root, nil},
		{z.Root + "/images", []string{"-o", "volmode=dev"}},
		{z.Root + "/sb", []string{"-o", "volmode=dev"}},
		{z.Root + "/saved", []string{"-o", "volmode=dev"}},
		{z.Root + "/browse", []string{"-o", "volmode=full"}},
		{z.Root + "/trash", []string{"-o", "volmode=dev"}},
	} {
		if ok, err := z.exists(ctx, c.ds); err != nil {
			return err
		} else if ok {
			continue
		}
		args := append([]string{"create", "-p"}, c.opts...)
		if _, err := z.zfs(ctx, append(args, c.ds)...); err != nil {
			return err
		}
	}
	return nil
}

func (z *ZFS) exists(ctx context.Context, name string) (bool, error) {
	_, err := z.zfs(ctx, "list", "-H", "-o", "name", name)
	if err == nil {
		return true, nil
	}
	if stderrContains(err, "does not exist") {
		return false, nil
	}
	return false, err
}

func (z *ZFS) ImageExists(ctx context.Context, name string) (bool, error) {
	if err := checkName("image", name); err != nil {
		return false, err
	}
	return z.exists(ctx, z.imageSnap(name))
}

func (z *ZFS) ImportImage(ctx context.Context, name, rawPath string) error {
	if err := checkName("image", name); err != nil {
		return err
	}
	if ok, err := z.ImageExists(ctx, name); err != nil {
		return err
	} else if ok {
		return ErrExists
	}
	st, err := os.Stat(rawPath)
	if err != nil {
		return err
	}
	size := roundUp(st.Size(), 1<<20)
	ds := z.imageDS(name)
	if _, err := z.zfs(ctx, "create", "-s", "-V", strconv.FormatInt(size, 10), "-o", "volblocksize=16k", ds); err != nil {
		return err
	}
	if err := z.WaitDevice(ctx, z.dev(ds)); err != nil {
		return err
	}
	if _, err := z.Runner.Run(ctx, "dd", "if="+rawPath, "of="+z.dev(ds), "bs=4M", "conv=sparse,fsync", "status=none"); err != nil {
		return err
	}
	_, err = z.zfs(ctx, "snapshot", z.imageSnap(name))
	return err
}

// ImageVersion identifies the current content of an image (the guid of its base
// snapshot, which changes when the image is re-imported or updated).
func (z *ZFS) ImageVersion(ctx context.Context, name string) (string, error) {
	if err := checkName("image", name); err != nil {
		return "", err
	}
	out, err := z.zfs(ctx, "get", "-Hp", "-o", "value", "guid", z.imageSnap(name))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (z *ZFS) Exists(ctx context.Context, id string) (bool, error) {
	if err := checkName("sandbox id", id); err != nil {
		return false, err
	}
	return z.exists(ctx, z.sbDS(id))
}

func (z *ZFS) CreateFromImage(ctx context.Context, id, image string, sizeGB int) error {
	if err := checkName("image", image); err != nil {
		return err
	}
	return z.clone(ctx, id, z.imageSnap(image), sizeGB)
}

func (z *ZFS) CloneFromSnapshot(ctx context.Context, id, ref string, sizeGB int) error {
	if _, err := z.ParseRef(ref); err != nil {
		return err
	}
	return z.clone(ctx, id, ref, sizeGB)
}

func (z *ZFS) clone(ctx context.Context, id, snap string, sizeGB int) error {
	if err := checkName("sandbox id", id); err != nil {
		return err
	}
	if ok, err := z.exists(ctx, snap); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, snap)
	}
	ds := z.sbDS(id)
	if ok, err := z.exists(ctx, ds); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("%w: %s", ErrExists, ds)
	}
	if _, err := z.zfs(ctx, "clone", "-o", "volmode=dev", snap, ds); err != nil {
		return err
	}
	if sizeGB > 0 {
		if err := z.Resize(ctx, id, sizeGB); err != nil {
			return err
		}
	}
	return z.WaitDevice(ctx, z.dev(ds))
}

// Resize grows the zvol (never shrinks).
func (z *ZFS) Resize(ctx context.Context, id string, sizeGB int) error {
	ds := z.sbDS(id)
	cur, err := z.getInt(ctx, ds, "volsize")
	if err != nil {
		return err
	}
	want := int64(sizeGB) << 30
	if want <= cur {
		return nil
	}
	_, err = z.zfs(ctx, "set", "volsize="+strconv.FormatInt(want, 10), ds)
	return err
}

func (z *ZFS) getInt(ctx context.Context, ds, prop string) (int64, error) {
	out, err := z.zfs(ctx, "get", "-Hp", "-o", "value", prop, ds)
	if err != nil {
		if stderrContains(err, "does not exist") {
			return 0, fmt.Errorf("%w: %s", ErrNotFound, ds)
		}
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(out), 10, 64)
}

func (z *ZFS) Snapshot(ctx context.Context, id, kind string) (SnapshotInfo, error) {
	if err := checkName("sandbox id", id); err != nil {
		return SnapshotInfo{}, err
	}
	if err := checkKind(kind); err != nil {
		return SnapshotInfo{}, err
	}
	t := now()
	ref := z.sbDS(id) + "@" + snapName(kind, t)
	if _, err := z.zfs(ctx, "snapshot", ref); err != nil {
		if stderrContains(err, "does not exist") {
			return SnapshotInfo{}, fmt.Errorf("%w: disk of %s", ErrNotFound, id)
		}
		return SnapshotInfo{}, err
	}
	return SnapshotInfo{Ref: ref, SandboxID: id, Kind: kind, CreatedAt: t.Truncate(time.Millisecond)}, nil
}

func (z *ZFS) ListSnapshots(ctx context.Context, id string) ([]SnapshotInfo, error) {
	if err := checkName("sandbox id", id); err != nil {
		return nil, err
	}
	out, err := z.zfs(ctx, "list", "-H", "-p", "-t", "snapshot", "-o", "name,used,defer_destroy", "-d", "1", z.sbDS(id))
	if err != nil {
		if stderrContains(err, "does not exist") {
			return nil, nil
		}
		return nil, err
	}
	var snaps []SnapshotInfo
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 3 || f[2] == "on" {
			continue
		}
		info, err := z.ParseRef(f[0])
		if err != nil {
			continue // foreign snapshot
		}
		info.SizeBytes, _ = strconv.ParseInt(f[1], 10, 64)
		snaps = append(snaps, info)
	}
	sortNewestFirst(snaps)
	return snaps, nil
}

// ParseRef decodes <root>/sb/<id>@<kind>-<ms>, <root>/saved/<name>@<snap> and
// <root>/images/<name>@base.
func (z *ZFS) ParseRef(ref string) (SnapshotInfo, error) {
	ds, snap, ok := strings.Cut(ref, "@")
	if !ok || snap == "" || strings.ContainsAny(snap, "@/ ") {
		return SnapshotInfo{}, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
	}
	rest, ok := strings.CutPrefix(ds, z.Root+"/")
	if !ok {
		return SnapshotInfo{}, fmt.Errorf("%w: %q not under %s", ErrInvalidRef, ref, z.Root)
	}
	group, name, ok := strings.Cut(rest, "/")
	if !ok || !ValidName(name) {
		return SnapshotInfo{}, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
	}
	switch group {
	case "sb":
		kind, t, ok := parseSnapName(snap)
		if !ok {
			return SnapshotInfo{}, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
		}
		return SnapshotInfo{Ref: ref, SandboxID: name, Kind: kind, CreatedAt: t}, nil
	case "saved":
		info := SnapshotInfo{Ref: ref, Kind: KindSaved, Name: name}
		if _, t, ok := parseSnapName(snap); ok {
			info.CreatedAt = t
		}
		return info, nil
	case "images":
		if snap != "base" {
			return SnapshotInfo{}, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
		}
		return SnapshotInfo{Ref: ref, Kind: KindBase, Name: name}, nil
	}
	return SnapshotInfo{}, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
}

func (z *ZFS) DeleteSnapshot(ctx context.Context, ref string) error {
	info, err := z.ParseRef(ref)
	if err != nil {
		return err
	}
	if info.Kind == KindBase {
		return fmt.Errorf("%w: refusing to delete base image %s", ErrInvalidArg, ref)
	}
	if info.Kind == KindSaved {
		ds, _, _ := strings.Cut(ref, "@")
		return z.destroyOrTrash(ctx, ds, info.Name)
	}
	// -d defers destruction while clones (forks) still depend on the snapshot.
	if _, err := z.zfs(ctx, "destroy", "-d", ref); err != nil {
		if stderrContains(err, "could not find") || stderrContains(err, "does not exist") {
			return fmt.Errorf("%w: %s", ErrNotFound, ref)
		}
		return err
	}
	return nil
}

func (z *ZFS) Rollback(ctx context.Context, ref string) error {
	info, err := z.ParseRef(ref)
	if err != nil {
		return err
	}
	if info.SandboxID == "" {
		return fmt.Errorf("%w: rollback needs a snapshot of the sandbox itself", ErrInvalidArg)
	}
	_, err = z.zfs(ctx, "rollback", "-r", ref)
	return err
}

// ChangedSince is true unless ref is the newest snapshot and nothing was written since.
func (z *ZFS) ChangedSince(ctx context.Context, ref string) (bool, error) {
	info, err := z.ParseRef(ref)
	if err != nil {
		return true, err
	}
	if info.SandboxID == "" {
		return true, nil
	}
	snaps, err := z.ListSnapshots(ctx, info.SandboxID)
	if err != nil {
		return true, err
	}
	if len(snaps) == 0 || snaps[0].Ref != ref {
		return true, nil
	}
	written, err := z.getInt(ctx, z.sbDS(info.SandboxID), "written")
	if err != nil {
		return true, err
	}
	return written != 0, nil
}

func (z *ZFS) SaveCopy(ctx context.Context, ref, name string) (SnapshotInfo, error) {
	info, err := z.ParseRef(ref)
	if err != nil {
		return SnapshotInfo{}, err
	}
	if err := checkName("saved name", name); err != nil {
		return SnapshotInfo{}, err
	}
	ds := z.savedDS(name)
	if ok, err := z.exists(ctx, ds); err != nil {
		return SnapshotInfo{}, err
	} else if ok {
		return SnapshotInfo{}, fmt.Errorf("%w: saved copy %s", ErrExists, name)
	}
	if err := z.Runner.Pipe(ctx, []string{"zfs", "send", ref}, []string{"zfs", "recv", "-o", "volmode=dev", ds}); err != nil {
		_, _ = z.zfs(context.Background(), "destroy", "-r", ds)
		return SnapshotInfo{}, err
	}
	_, snap, _ := strings.Cut(ref, "@")
	out := SnapshotInfo{Ref: ds + "@" + snap, Kind: KindSaved, Name: name, CreatedAt: info.CreatedAt}
	out.SizeBytes, _ = z.getInt(ctx, ds, "used")
	return out, nil
}

// Delete destroys the sandbox disk with its snapshots. Snapshots that still back a fork
// cannot be destroyed; then the dataset moves to trash and GC removes it later.
func (z *ZFS) Delete(ctx context.Context, id string) error {
	if err := checkName("sandbox id", id); err != nil {
		return err
	}
	ds := z.sbDS(id)
	if ok, err := z.exists(ctx, ds); err != nil {
		return err
	} else if !ok {
		return nil
	}
	err := z.destroyOrTrash(ctx, ds, id)
	z.GC(ctx)
	return err
}

func (z *ZFS) destroyOrTrash(ctx context.Context, ds, name string) error {
	_, err := z.zfs(ctx, "destroy", "-r", ds)
	if err == nil || stderrContains(err, "does not exist") {
		return nil
	}
	if !stderrContains(err, "dependent clones") && !stderrContains(err, "has children") {
		return err
	}
	// Destroy what can go, keep snapshots with clones, park the rest in trash.
	out, lerr := z.zfs(ctx, "list", "-H", "-t", "snapshot", "-o", "name,clones", "-d", "1", ds)
	if lerr == nil {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			f := strings.Split(line, "\t")
			if len(f) == 2 && (f[1] == "" || f[1] == "-") {
				_, _ = z.zfs(ctx, "destroy", f[0])
			}
		}
	}
	trash := fmt.Sprintf("%s/trash/%s-%d", z.Root, name, now().UnixMilli())
	if _, err := z.zfs(ctx, "rename", ds, trash); err != nil {
		return err
	}
	return nil
}

// GC destroys trashed datasets whose snapshots no longer back any clone.
func (z *ZFS) GC(ctx context.Context) {
	out, err := z.zfs(ctx, "list", "-H", "-o", "name", "-d", "1", z.Root+"/trash")
	if err != nil {
		return
	}
	for _, ds := range strings.Split(strings.TrimSpace(out), "\n") {
		if ds == "" || ds == z.Root+"/trash" {
			continue
		}
		_, _ = z.zfs(ctx, "destroy", "-r", ds) // fails while clones exist; retried next time
	}
}

func (z *ZFS) OpenSnapshotReadOnly(ctx context.Context, ref string) (string, func() error, error) {
	if _, err := z.ParseRef(ref); err != nil {
		return "", nil, err
	}
	clone := fmt.Sprintf("%s/browse/b%d", z.Root, time.Now().UnixNano())
	if _, err := z.zfs(ctx, "clone", "-o", "volmode=full", ref, clone); err != nil {
		if stderrContains(err, "does not exist") {
			return "", nil, fmt.Errorf("%w: %s", ErrNotFound, ref)
		}
		return "", nil, err
	}
	destroy := func() { _, _ = z.zfs(context.Background(), "destroy", clone) }
	dev := z.dev(clone)
	if err := z.WaitDevice(ctx, dev); err != nil {
		destroy()
		return "", nil, err
	}
	real, err := evalDevice(dev)
	if err != nil {
		destroy()
		return "", nil, err
	}
	part, err := findRootPartition(ctx, z.Runner, real)
	if err != nil {
		destroy()
		return "", nil, err
	}
	dir, unmount, err := mountReadOnly(ctx, z.Runner, part, true)
	if err != nil {
		destroy()
		return "", nil, err
	}
	cleanup := func() error {
		err := unmount()
		// The zvol can stay busy for a moment after umount.
		for i := 0; i < 20; i++ {
			if _, derr := z.zfs(context.Background(), "destroy", clone); derr == nil || stderrContains(derr, "does not exist") {
				return err
			}
			time.Sleep(250 * time.Millisecond)
		}
		return err
	}
	return dir, cleanup, nil
}

// Usage returns the pool space visible to the root dataset.
func (z *ZFS) Usage(ctx context.Context) (int64, int64, error) {
	out, err := z.zfs(ctx, "get", "-Hp", "-o", "value", "used,available", z.Root)
	if err != nil {
		return 0, 0, err
	}
	f := strings.Fields(out)
	if len(f) != 2 {
		return 0, 0, fmt.Errorf("zfs get: unexpected output %q", out)
	}
	used, _ := strconv.ParseInt(f[0], 10, 64)
	avail, _ := strconv.ParseInt(f[1], 10, 64)
	return used + avail, avail, nil
}

func roundUp(n, m int64) int64 { return (n + m - 1) / m * m }

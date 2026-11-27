package storage

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// copyRunner implements cp with a plain copy so the reflink backend can be tested on any
// filesystem; other commands are recorded.
func copyRunner() *FakeRunner {
	fr := &FakeRunner{}
	fr.Handler = func(cmd string) (string, error) {
		f := strings.Fields(cmd)
		if f[0] == "cp" {
			src, dst := f[len(f)-2], f[len(f)-1]
			in, err := os.Open(src)
			if err != nil {
				return "", err
			}
			defer in.Close()
			out, err := os.Create(dst)
			if err != nil {
				return "", err
			}
			defer out.Close()
			_, err = io.Copy(out, in)
			return "", err
		}
		return "", nil
	}
	return fr
}

func TestReflinkLifecycle(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	b := NewReflink(dir, copyRunner())
	if err := b.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "img.raw")
	os.WriteFile(src, []byte("base"), 0o600)
	if err := b.ImportImage(ctx, "ubuntu-24.04", src); err != nil {
		t.Fatal(err)
	}
	if err := b.ImportImage(ctx, "ubuntu-24.04", src); err != ErrExists {
		t.Errorf("second import: %v", err)
	}
	// Size 0 keeps the image size; the copy runner expands sparse files, so growing
	// happens last (Resize is a sparse truncate).
	if err := b.CreateFromImage(ctx, "a", "ubuntu-24.04", 0); err != nil {
		t.Fatal(err)
	}

	ts := time.UnixMilli(1000).UTC()
	fixedNow(t, ts)
	s1, err := b.Snapshot(ctx, "a", KindAuto)
	if err != nil {
		t.Fatal(err)
	}
	now = func() time.Time { return time.UnixMilli(2000).UTC() }
	s2, err := b.Snapshot(ctx, "a", KindStop)
	if err != nil {
		t.Fatal(err)
	}
	snaps, _ := b.ListSnapshots(ctx, "a")
	if len(snaps) != 2 || snaps[0].Ref != s2.Ref || snaps[1].Ref != s1.Ref {
		t.Fatalf("list %+v", snaps)
	}
	info, err := b.ParseRef(s2.Ref)
	if err != nil || info.SandboxID != "a" || info.Kind != KindStop {
		t.Errorf("parse %+v %v", info, err)
	}

	// Disk untouched since the newest snapshot: unchanged. Touch it: changed.
	past := time.Now().Add(-time.Hour)
	os.Chtimes(b.DevicePath("a"), past, past)
	if ch, _ := b.ChangedSince(ctx, s2.Ref); ch {
		t.Error("expected unchanged")
	}
	if ch, _ := b.ChangedSince(ctx, s1.Ref); !ch {
		t.Error("older snapshot should count as changed")
	}
	future := time.Now().Add(time.Hour)
	os.Chtimes(b.DevicePath("a"), future, future)
	if ch, _ := b.ChangedSince(ctx, s2.Ref); !ch {
		t.Error("expected changed")
	}

	// Fork and save.
	if err := b.CloneFromSnapshot(ctx, "b", s2.Ref, 0); err != nil {
		t.Fatal(err)
	}
	saved, err := b.SaveCopy(ctx, s2.Ref, "keep")
	if err != nil {
		t.Fatal(err)
	}
	if saved.Kind != KindSaved || saved.Name != "keep" {
		t.Errorf("saved %+v", saved)
	}

	// Rollback to the older snapshot drops the newer one.
	if err := b.Rollback(ctx, s1.Ref); err != nil {
		t.Fatal(err)
	}
	snaps, _ = b.ListSnapshots(ctx, "a")
	if len(snaps) != 1 || snaps[0].Ref != s1.Ref {
		t.Errorf("after rollback %+v", snaps)
	}

	// Delete keeps the saved copy and the fork.
	if err := b.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := b.Exists(ctx, "a"); ok {
		t.Error("disk still there")
	}
	for _, p := range []string{saved.Ref, b.DevicePath("b")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s gone: %v", p, err)
		}
	}
	if err := b.Resize(ctx, "b", 1); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(b.DevicePath("b")); st.Size() != 1<<30 {
		t.Errorf("size after resize %d", st.Size())
	}
}

func TestReflinkParseRefRejectsEscapes(t *testing.T) {
	b := NewReflink("/var/lib/ship/disks", &FakeRunner{})
	for _, ref := range []string{
		"relative/path.raw",
		"/var/lib/ship/disks/../etc/passwd",
		"/etc/passwd",
		"/var/lib/ship/disks/sb/a/snaps/auto-1",
		"/var/lib/ship/disks/sb/a/disk.raw",
		"/var/lib/ship/disks/sb/a/snaps/x-1.raw",
	} {
		if _, err := b.ParseRef(ref); err == nil {
			t.Errorf("%s accepted", ref)
		}
	}
}

func TestReflinkOpenSnapshotReadOnly(t *testing.T) {
	dir := t.TempDir()
	fr := &FakeRunner{Handler: func(cmd string) (string, error) {
		switch {
		case strings.HasPrefix(cmd, "losetup -P -r -f --show"):
			return "/dev/loop7\n", nil
		case strings.HasPrefix(cmd, "lsblk"):
			return "/dev/loop7 loop   0 100\n/dev/loop7p1 part ext4  90\n/dev/loop7p15 part vfat UEFI 10\n", nil
		}
		return "", nil
	}}
	b := NewReflink(dir, fr)
	ref := filepath.Join(dir, "sb", "a", "snaps", "stop-1.raw")
	os.MkdirAll(filepath.Dir(ref), 0o700)
	os.WriteFile(ref, nil, 0o600)
	mnt, cleanup, err := b.OpenSnapshotReadOnly(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fr.Joined(), "mount -o ro,nosuid,nodev,noexec,noload /dev/loop7p1 "+mnt) {
		t.Errorf("calls:\n%s", fr.Joined())
	}
	cleanup()
	if !strings.Contains(fr.Joined(), "losetup -d /dev/loop7") {
		t.Errorf("no detach:\n%s", fr.Joined())
	}
}

func TestExpired(t *testing.T) {
	mk := func(kind string, ms int64) SnapshotInfo {
		return SnapshotInfo{Ref: kind + string(rune('0'+ms)), Kind: kind, CreatedAt: time.UnixMilli(ms)}
	}
	snaps := []SnapshotInfo{mk(KindAuto, 1), mk(KindStop, 2), mk(KindAuto, 3), mk(KindAuto, 4), mk(KindStop, 5), mk(KindAuto, 6)}
	got := Expired(snaps, 2)
	if len(got) != 2 || got[0].CreatedAt.UnixMilli() != 3 || got[1].CreatedAt.UnixMilli() != 1 {
		t.Errorf("expired %+v", got)
	}
	if len(Expired(snaps, 10)) != 0 {
		t.Error("nothing should expire")
	}
	for _, s := range Expired(snaps, 0) {
		if s.Kind != KindAuto {
			t.Error("stop snapshot expired")
		}
	}
}

func TestParseLsblkPickRoot(t *testing.T) {
	parts := parseLsblk("/dev/vda disk   0 100\n/dev/vda1 part xfs  50\n/dev/vda2 part ext4 data\\x20disk 80\n/dev/vda15 part vfat UEFI 1\n")
	if parts[2].Label != "data disk" {
		t.Errorf("label %q", parts[2].Label)
	}
	if p, _ := pickRoot(parts); p != "/dev/vda2" {
		t.Errorf("picked %s", p)
	}
}

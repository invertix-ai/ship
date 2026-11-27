package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func newFakeZFS(h func(string) (string, error)) (*ZFS, *FakeRunner) {
	fr := &FakeRunner{Handler: h}
	z := NewZFS("tank/ship", fr)
	z.WaitDevice = func(context.Context, string) error { return nil }
	return z, fr
}

func notExist(cmd string) error {
	return &CmdError{Cmd: cmd, Stderr: "cannot open 'x': dataset does not exist", Err: errors.New("exit status 1")}
}

func fixedNow(t *testing.T, ts time.Time) {
	old := now
	now = func() time.Time { return ts }
	t.Cleanup(func() { now = old })
}

func TestZFSCreateFromImage(t *testing.T) {
	z, fr := newFakeZFS(func(cmd string) (string, error) {
		switch {
		case cmd == "zfs list -H -o name tank/ship/images/ubuntu-24.04@base":
			return "tank/ship/images/ubuntu-24.04@base\n", nil
		case cmd == "zfs list -H -o name tank/ship/sb/sb_1":
			return "", notExist(cmd)
		case cmd == "zfs get -Hp -o value volsize tank/ship/sb/sb_1":
			return "10737418240\n", nil
		}
		return "", nil
	})
	if err := z.CreateFromImage(context.Background(), "sb_1", "ubuntu-24.04", 20); err != nil {
		t.Fatal(err)
	}
	got := fr.Joined()
	for _, want := range []string{
		"zfs clone -o volmode=dev tank/ship/images/ubuntu-24.04@base tank/ship/sb/sb_1",
		"zfs set volsize=21474836480 tank/ship/sb/sb_1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if z.DevicePath("sb_1") != "/dev/zvol/tank/ship/sb/sb_1" {
		t.Errorf("device path %s", z.DevicePath("sb_1"))
	}
}

func TestZFSCreateRejectsBadNames(t *testing.T) {
	z, fr := newFakeZFS(nil)
	for _, id := range []string{"", "../x", "a/b", "a b", "-x", "a@b"} {
		if err := z.CreateFromImage(context.Background(), id, "ubuntu-24.04", 0); !errors.Is(err, ErrInvalidArg) {
			t.Errorf("id %q: err %v", id, err)
		}
	}
	if len(fr.Calls) != 0 {
		t.Errorf("ran commands for invalid input: %v", fr.Calls)
	}
}

func TestZFSSnapshotAndList(t *testing.T) {
	ts := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	fixedNow(t, ts)
	z, fr := newFakeZFS(func(cmd string) (string, error) {
		if strings.HasPrefix(cmd, "zfs list -H -p -t snapshot") {
			return "tank/ship/sb/sb_1@auto-1000\t4096\toff\n" +
				"tank/ship/sb/sb_1@stop-3000\t8192\toff\n" +
				"tank/ship/sb/sb_1@auto-2000\t0\ton\n" + // deferred destroy: hidden
				"tank/ship/sb/sb_1@manual\t0\toff\n", nil // foreign name: hidden
		}
		return "", nil
	})
	info, err := z.Snapshot(context.Background(), "sb_1", KindAuto)
	if err != nil {
		t.Fatal(err)
	}
	wantRef := fmt.Sprintf("tank/ship/sb/sb_1@auto-%d", ts.UnixMilli())
	if info.Ref != wantRef || info.Kind != KindAuto || info.SandboxID != "sb_1" {
		t.Errorf("snapshot %+v", info)
	}
	if !strings.Contains(fr.Joined(), "zfs snapshot "+wantRef) {
		t.Errorf("calls: %s", fr.Joined())
	}
	snaps, err := z.ListSnapshots(context.Background(), "sb_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 2 || snaps[0].Ref != "tank/ship/sb/sb_1@stop-3000" || snaps[1].SizeBytes != 4096 {
		t.Errorf("list %+v", snaps)
	}
	if _, err := z.Snapshot(context.Background(), "sb_1", "weird"); !errors.Is(err, ErrInvalidArg) {
		t.Errorf("bad kind accepted: %v", err)
	}
}

func TestZFSParseRef(t *testing.T) {
	z, _ := newFakeZFS(nil)
	cases := []struct {
		ref, kind, sb, name string
		bad                 bool
	}{
		{ref: "tank/ship/sb/sb_x@auto-17", kind: KindAuto, sb: "sb_x"},
		{ref: "tank/ship/sb/sb_x@stop-17", kind: KindStop, sb: "sb_x"},
		{ref: "tank/ship/saved/mine@auto-17", kind: KindSaved, name: "mine"},
		{ref: "tank/ship/images/ubuntu-24.04@base", kind: KindBase, name: "ubuntu-24.04"},
		{ref: "tank/other/sb/x@auto-1", bad: true},
		{ref: "tank/ship/sb/x", bad: true},
		{ref: "tank/ship/sb/x@foo", bad: true},
		{ref: "tank/ship/sb/../x@auto-1", bad: true},
		{ref: "tank/ship/images/x@snap", bad: true},
		{ref: "tank/ship/sb/x@auto-1 -r", bad: true},
	}
	for _, c := range cases {
		info, err := z.ParseRef(c.ref)
		if c.bad {
			if err == nil {
				t.Errorf("%s: accepted", c.ref)
			}
			continue
		}
		if err != nil || info.Kind != c.kind || info.SandboxID != c.sb || info.Name != c.name {
			t.Errorf("%s: %+v %v", c.ref, info, err)
		}
	}
}

func TestZFSChangedSince(t *testing.T) {
	written := "0"
	z, _ := newFakeZFS(func(cmd string) (string, error) {
		switch {
		case strings.HasPrefix(cmd, "zfs list -H -p -t snapshot"):
			return "tank/ship/sb/a@auto-1000\t0\toff\ntank/ship/sb/a@stop-2000\t0\toff\n", nil
		case cmd == "zfs get -Hp -o value written tank/ship/sb/a":
			return written + "\n", nil
		}
		return "", nil
	})
	ctx := context.Background()
	if ch, _ := z.ChangedSince(ctx, "tank/ship/sb/a@stop-2000"); ch {
		t.Error("latest + written=0 should be unchanged")
	}
	if ch, _ := z.ChangedSince(ctx, "tank/ship/sb/a@auto-1000"); !ch {
		t.Error("older snapshot must count as changed")
	}
	written = "65536"
	if ch, _ := z.ChangedSince(ctx, "tank/ship/sb/a@stop-2000"); !ch {
		t.Error("written>0 must count as changed")
	}
}

func TestZFSSaveCopy(t *testing.T) {
	z, fr := newFakeZFS(func(cmd string) (string, error) {
		switch {
		case cmd == "zfs list -H -o name tank/ship/saved/keep":
			return "", notExist(cmd)
		case cmd == "zfs get -Hp -o value used tank/ship/saved/keep":
			return "123\n", nil
		}
		return "", nil
	})
	info, err := z.SaveCopy(context.Background(), "tank/ship/sb/a@stop-2000", "keep")
	if err != nil {
		t.Fatal(err)
	}
	if info.Ref != "tank/ship/saved/keep@stop-2000" || info.Kind != KindSaved || info.SizeBytes != 123 {
		t.Errorf("%+v", info)
	}
	if !strings.Contains(fr.Joined(), "zfs send tank/ship/sb/a@stop-2000 | zfs recv -o volmode=dev tank/ship/saved/keep") {
		t.Errorf("calls:\n%s", fr.Joined())
	}
}

func TestZFSDeleteWithClonesMovesToTrash(t *testing.T) {
	fixedNow(t, time.UnixMilli(5000))
	z, fr := newFakeZFS(func(cmd string) (string, error) {
		switch {
		case cmd == "zfs list -H -o name tank/ship/sb/a":
			return "tank/ship/sb/a\n", nil
		case cmd == "zfs destroy -r tank/ship/sb/a":
			return "", &CmdError{Cmd: cmd, Stderr: "cannot destroy: filesystem has dependent clones", Err: errors.New("exit 1")}
		case strings.HasPrefix(cmd, "zfs list -H -t snapshot -o name,clones"):
			return "tank/ship/sb/a@auto-1\t\ntank/ship/sb/a@auto-2\ttank/ship/sb/b\n", nil
		case strings.HasPrefix(cmd, "zfs list -H -o name -d 1 tank/ship/trash"):
			return "tank/ship/trash\ntank/ship/trash/a-5000\n", nil
		}
		return "", nil
	})
	if err := z.Delete(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	got := fr.Joined()
	for _, want := range []string{
		"zfs destroy tank/ship/sb/a@auto-1",
		"zfs rename tank/ship/sb/a tank/ship/trash/a-5000",
		"zfs destroy -r tank/ship/trash/a-5000",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "zfs destroy tank/ship/sb/a@auto-2") {
		t.Error("destroyed a snapshot with clones")
	}
}

func TestZFSOpenSnapshotReadOnly(t *testing.T) {
	z, fr := newFakeZFS(func(cmd string) (string, error) {
		if strings.HasPrefix(cmd, "lsblk") {
			return "/dev/zd0 disk   0 10737418240\n" +
				"/dev/zd0p1 part ext4 cloudimg-rootfs 9663676416\n" +
				"/dev/zd0p15 part vfat UEFI 104857600\n", nil
		}
		return "", nil
	})
	dir, cleanup, err := z.OpenSnapshotReadOnly(context.Background(), "tank/ship/sb/a@stop-2000")
	if err != nil {
		t.Fatal(err)
	}
	got := fr.Joined()
	if !strings.Contains(got, "zfs clone -o volmode=full tank/ship/sb/a@stop-2000 tank/ship/browse/b") {
		t.Errorf("no browse clone:\n%s", got)
	}
	if !strings.Contains(got, "mount -o ro,nosuid,nodev,noexec /dev/zd0p1 "+dir) {
		t.Errorf("no mount of root partition:\n%s", got)
	}
	fr.Reset()
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	got = fr.Joined()
	if !strings.Contains(got, "umount "+dir) || !strings.Contains(got, "zfs destroy tank/ship/browse/b") {
		t.Errorf("cleanup:\n%s", got)
	}
}

func TestZFSUsage(t *testing.T) {
	z, _ := newFakeZFS(func(cmd string) (string, error) { return "100\n900\n", nil })
	total, free, err := z.Usage(context.Background())
	if err != nil || total != 1000 || free != 900 {
		t.Errorf("%d %d %v", total, free, err)
	}
}

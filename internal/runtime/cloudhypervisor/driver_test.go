package cloudhypervisor

import (
	"archive/tar"
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VishiATChoudhary/ship/internal/netpol"
	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/storage"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

func TestBuildArgs(t *testing.T) {
	c := Config{Firmware: "/fw/CLOUDHV.fd"}
	c.defaults()
	v := &vm{dir: "/var/lib/ship/vms/sb_1", st: vmState{
		SandboxID: "sb_1", CID: 7, Size: runtime.Size{VCPU: 2, MemoryMB: 4096},
		Lease: &netpol.Lease{TAP: "ship4", MAC: "02:53:48:00:00:04"},
	}}
	args := strings.Join(buildArgs(c, v, "/dev/zvol/tank/ship/sb/sb_1", true, true), " ")
	for _, want := range []string{
		"--api-socket path=/var/lib/ship/vms/sb_1/api.sock",
		"--cpus boot=2,nested=on",
		"--memory size=4096M,mergeable=on",
		"--balloon size=0,deflate_on_oom=on,free_page_reporting=on",
		"--firmware /fw/CLOUDHV.fd",
		"--disk path=/dev/zvol/tank/ship/sb/sb_1,image_type=raw,num_queues=2,queue_size=256,direct=on path=/var/lib/ship/vms/sb_1/config.img,image_type=raw,readonly=on",
		"--vsock cid=7,socket=/var/lib/ship/vms/sb_1/vsock.sock",
		"--serial file=/var/lib/ship/vms/sb_1/serial.log --console off",
		"--rng src=/dev/urandom",
		"--net tap=ship4,mac=02:53:48:00:00:04,offload_tso=on,offload_ufo=on,offload_csum=on",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in %s", want, args)
		}
	}
	args = strings.Join(buildArgs(c, v, "/disks/sb_1.raw", false, false), " ")
	if strings.Contains(args, "nested") || strings.Contains(args, "direct=on") {
		t.Errorf("unexpected flags: %s", args)
	}
	c.DisableKSM, c.DisableBalloon, c.DisableNetOffload = true, true, true
	args = strings.Join(buildArgs(c, v, "/disks/sb_1.raw", false, false), " ")
	if strings.Contains(args, "mergeable") || strings.Contains(args, "--balloon") || strings.Contains(args, "offload") {
		t.Errorf("ksm/balloon not disabled: %s", args)
	}
}

func TestWarmID(t *testing.T) {
	s := runtime.Size{VCPU: 4, MemoryMB: 8192, DiskGB: 51}
	a := warmID("ubuntu-24.04", "123", s)
	if !isTemplate(a) || !storage.ValidName(a) {
		t.Fatalf("bad template id %q", a)
	}
	if a != warmID("ubuntu-24.04", "123", s) {
		t.Fatal("template id not stable")
	}
	for _, b := range []string{warmID("ubuntu-24.04", "124", s), warmID("other", "123", s), warmID("ubuntu-24.04", "123", runtime.Size{VCPU: 2, MemoryMB: 8192, DiskGB: 51})} {
		if a == b {
			t.Fatal("template id ignores image version or size")
		}
	}
}

func TestNetworkdUnit(t *testing.T) {
	u := NetworkdUnit(agentapi.GuestNetwork{IPv4CIDR: "10.88.0.6/30", Gateway4: "10.88.0.5", DNS: []string{"10.88.0.5"}, IPv6CIDR: "2a01::1001/128", Gateway6: "fe80::1", MTU: 1500})
	for _, want := range []string{"Type=ether", "Address=10.88.0.6/30", "Gateway=10.88.0.5", "DNS=10.88.0.5", "Address=2a01::1001/128", "[Route]\nGateway=fe80::1\nGatewayOnLink=yes", "MTUBytes=1500", "DHCP=no"} {
		if !strings.Contains(u, want) {
			t.Errorf("missing %q in\n%s", want, u)
		}
	}
	if strings.Contains(NetworkdUnit(agentapi.GuestNetwork{IPv4CIDR: "10.88.0.2/30"}), "[Route]") {
		t.Error("route section without IPv6")
	}
}

func TestCapacity(t *testing.T) {
	cpus := parseCPUInfo(strings.NewReader("processor\t: 0\nmodel name: x\n\nprocessor\t: 1\nprocessor : 2\nprocessor: 3\n"))
	mem := parseMemTotalMB(strings.NewReader("MemTotal:       16384000 kB\nMemFree: 1 kB\n"))
	if cpus != 4 || mem != 16000 {
		t.Fatalf("cpus %d mem %d", cpus, mem)
	}
	c := Config{}
	c.defaults()
	got := computeCapacity(hostInfo{CPUs: cpus, MemoryMB: mem}, c, []runtime.Size{{VCPU: 2, MemoryMB: 4096}}, 100<<30, 40<<30)
	if got.TotalVCPU != 6 || got.FreeVCPU != 4 || got.TotalMemoryMB != 13952 || got.FreeMemoryMB != 9856 || got.TotalDiskGB != 100 || got.FreeDiskGB != 40 || got.Machines != 1 {
		t.Errorf("%+v", got)
	}
	if !fits(got, runtime.Size{VCPU: 2, MemoryMB: 8192}, 0) || fits(got, runtime.Size{VCPU: 2, MemoryMB: 10000}, 0) || fits(got, runtime.Size{VCPU: 1, MemoryMB: 1}, 1) {
		t.Error("fits")
	}
}

func TestDialVsock(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "v.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		line, _ := br.ReadString('\n')
		if line != "CONNECT 1024\n" {
			c.Write([]byte("bad\n"))
			return
		}
		c.Write([]byte("OK 1073741824\nhello"))
	}()
	c, err := dialVsock(context.Background(), sock, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	b, _ := io.ReadAll(c)
	if string(b) != "hello" {
		t.Errorf("stream data %q (handshake consumed too much?)", b)
	}

	// A listener that closes without OK (agent not listening) fails the dial.
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Close()
		}
	}()
	if _, err := dialVsock(context.Background(), sock, 1024); err == nil {
		t.Error("dial succeeded without OK")
	}
}

func TestWalkTreeAndRead(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "home/user/sub"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "home/user/a.txt"), []byte("hello"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "home/user/sub/b.txt"), []byte("bee"), 0o644))
	must(os.Symlink("/etc/shadow", filepath.Join(dir, "home/user/evil")))
	must(os.Symlink("../../../../../etc", filepath.Join(dir, "home/user/up")))
	r, err := os.OpenRoot(dir)
	must(err)
	defer r.Close()

	entries, trunc, err := walkTree(r, "/home/user", 100)
	must(err)
	if trunc {
		t.Error("truncated")
	}
	got := map[string]string{}
	for _, e := range entries {
		got[e.Path] = e.Kind
	}
	want := map[string]string{"/home/user/a.txt": "file", "/home/user/sub": "dir", "/home/user/sub/b.txt": "file", "/home/user/evil": "symlink", "/home/user/up": "symlink"}
	for p, k := range want {
		if got[p] != k {
			t.Errorf("%s: kind %q want %q (all: %v)", p, got[p], k, got)
		}
	}
	if _, trunc, _ := walkTree(r, "/home", 2); !trunc {
		t.Error("expected truncation")
	}
	if _, _, err := walkTree(r, "/nope", 10); err != errNotFound {
		t.Errorf("missing root: %v", err)
	}

	rc, isTar, err := readPath(r, "/home/user/a.txt")
	must(err)
	b, _ := io.ReadAll(rc)
	rc.Close()
	if isTar || string(b) != "hello" {
		t.Errorf("file read %q %v", b, isTar)
	}
	// Symlinks pointing outside the snapshot must not resolve to host files.
	if _, _, err := readPath(r, "/home/user/evil"); err == nil {
		t.Error("followed an absolute symlink out of the root")
	}
	if _, _, err := readPath(r, "/home/user/up/passwd"); err == nil {
		t.Error("followed a relative symlink out of the root")
	}
	if _, _, err := readPath(r, "/../../etc/passwd"); err != errNotFound {
		t.Errorf("dot-dot: %v", err)
	}

	rc, isTar, err = readPath(r, "/home/user")
	must(err)
	tr := tar.NewReader(rc)
	names := map[string]bool{}
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names[h.Name] = true
		if h.Name == "user/a.txt" {
			b, _ := io.ReadAll(tr)
			if string(b) != "hello" {
				t.Errorf("tar content %q", b)
			}
		}
	}
	rc.Close()
	for _, n := range []string{"user/", "user/a.txt", "user/sub/b.txt", "user/evil"} {
		if !isTar || !names[n] {
			t.Errorf("tar missing %s: %v", n, names)
		}
	}
}

func TestSafeName(t *testing.T) {
	if safeName("my-snap_1.0") != "my-snap_1.0" {
		t.Error("valid name changed")
	}
	for _, n := range []string{"my snapshot", "../x", "a/b", "", "日本"} {
		s := safeName(n)
		if !storage.ValidName(s) {
			t.Errorf("safeName(%q) = %q not valid", n, s)
		}
	}
	if safeName("a b") == safeName("a/b") {
		t.Error("collision")
	}
}

func TestStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	v := &vm{dir: dir, st: vmState{SandboxID: "sb_1", PID: 42, CID: 5, Lease: &netpol.Lease{Index: 2, TAP: "ship2"}, Attached: true}}
	if err := v.save(); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(dir)
	if err != nil || st.PID != 42 || st.Lease.TAP != "ship2" || !st.Attached {
		t.Errorf("%+v %v", st, err)
	}
	// A pid that is not a cloud-hypervisor for this socket is not alive.
	v2 := &vm{dir: dir, st: vmState{PID: os.Getpid()}}
	if v2.alive() {
		t.Error("own pid counted as hypervisor")
	}
}

func TestRewriteLiveConfig(t *testing.T) {
	raw := []byte(`{"memory":{"size":8589934592,"mergeable":true},
	"disks":[{"id":"_disk0","path":"/dev/zvol/tank/ship/sb/sb_a","direct":true},{"id":"_disk1","path":"/var/lib/ship/vms/sb_a/config.img","readonly":true}],
	"net":[{"id":"_net2","tap":"ship1","mac":"02:53:48:00:00:01"}],
	"serial":{"mode":"File","file":"/var/lib/ship/vms/sb_a/serial.log"},
	"vsock":{"id":"_vsock3","cid":4,"socket":"/var/lib/ship/vms/sb_a/vsock.sock"},"balloon":{"size":0}}`)
	out, err := rewriteLiveConfig(raw, liveTargets{Disk: "/dev/zvol/tank/ship/sb/sb_b", ConfigImg: "/v/sb_b/config.img", TAP: "ship7",
		Serial: "/v/sb_b/serial.log", Vsock: "/v/sb_b/vsock.sock", Direct: true})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{`"path":"/dev/zvol/tank/ship/sb/sb_b"`, `"path":"/v/sb_b/config.img"`, `"tap":"ship7"`,
		`"mac":"02:53:48:00:00:01"`, `"file":"/v/sb_b/serial.log"`, `"socket":"/v/sb_b/vsock.sock"`, `"mergeable":false`, `"cid":4`, `"balloon"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, "sb_a") {
		t.Errorf("source path left: %s", s)
	}
	if _, err := rewriteLiveConfig([]byte(`{"disks":[]}`), liveTargets{}); err == nil {
		t.Error("expected error without disks")
	}
}

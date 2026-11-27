package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// fakeRunner answers docker invocations from a handler and records them.
type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	stdin map[string]string // first arg -> stdin of the last such call
	fn    func(args []string) (string, error)
}

func (f *fakeRunner) Run(ctx context.Context, sio IO, args ...string) error {
	var in []byte
	if sio.Stdin != nil {
		in, _ = io.ReadAll(sio.Stdin)
	}
	f.mu.Lock()
	f.calls = append(f.calls, args)
	if sio.Stdin != nil {
		b := in
		if f.stdin == nil {
			f.stdin = map[string]string{}
		}
		f.stdin[args[0]] = string(b)
	}
	f.mu.Unlock()
	out, err := f.fn(args)
	if sio.Stdout != nil {
		io.WriteString(sio.Stdout, out)
	}
	return err
}

func (f *fakeRunner) find(prefix ...string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if len(c) >= len(prefix) && equal(c[:len(prefix)], prefix) {
			return c
		}
	}
	return nil
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func notFound() error {
	return &ExecError{Stderr: "Error: No such container: ship-x", Err: errors.New("exit status 1")}
}

const runningJSON = `[{"Id":"abc","Image":"sha256:img","State":{"Status":"running","Running":true,"Paused":false,"StartedAt":"2026-01-02T03:04:05Z"},
"Config":{"Labels":{"dev.ship.sandbox":"sb1","dev.ship.size":"small","dev.ship.vcpu":"2","dev.ship.memory-mb":"2048","dev.ship.disk-gb":"10"}},
"NetworkSettings":{"Ports":{"7070/tcp":[{"HostIp":"127.0.0.1","HostPort":"49001"}],"22/tcp":[{"HostIp":"0.0.0.0","HostPort":"49002"},{"HostIp":"::","HostPort":"49002"}]},
"Networks":{"bridge":{"IPAddress":"172.17.0.5"}}}}]`

func TestStartCreatesCopiesTokenAndStarts(t *testing.T) {
	created := false
	f := &fakeRunner{fn: func(a []string) (string, error) {
		switch a[0] {
		case "container":
			if !created {
				return "", notFound()
			}
			return runningJSON, nil
		case "create":
			created = true
		}
		return "", nil
	}}
	d := New(Config{Runner: f, Network: "shipnet"})
	m, err := d.Start(context.Background(), runtime.MachineSpec{
		SandboxID: "sb1", AgentToken: "secret", Hostname: "box",
		Size:   runtime.Size{Name: "small", VCPU: 2, MemoryMB: 2048, DiskGB: 10},
		Labels: map[string]string{"team": "a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	create := strings.Join(f.find("create"), " ")
	for _, want := range []string{
		"--name ship-sb1", "--hostname box", "--privileged", "--cgroupns=private",
		"--cpus 2", "--memory 2048m", "-p 127.0.0.1::7070", "-p 0.0.0.0::22",
		"--network shipnet", "--label dev.ship.sandbox=sb1", "--label dev.ship.label.team=a",
		"--pull never",
	} {
		if !strings.Contains(create, want) {
			t.Errorf("create args missing %q: %s", want, create)
		}
	}
	if !strings.HasSuffix(create, " ship-sandbox:latest") {
		t.Errorf("create should end with the mapped image: %s", create)
	}
	if got := f.find("cp", "-", "ship-sb1:/etc"); got == nil {
		t.Fatal("token not copied")
	}
	tr := tar.NewReader(strings.NewReader(f.stdin["cp"]))
	var token string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Name == "ship/agent-token" {
			if h.Mode != 0o600 {
				t.Errorf("token mode %o", h.Mode)
			}
			b, _ := io.ReadAll(tr)
			token = string(b)
		}
	}
	if token != "secret" {
		t.Errorf("token in tar = %q", token)
	}
	if f.find("start", "ship-sb1") == nil {
		t.Error("not started")
	}
	if m.State != "running" || m.SSHEndpoint != "127.0.0.1:49002" || m.IPv4 != "172.17.0.5" || m.Size.VCPU != 2 {
		t.Errorf("machine = %+v", m)
	}
	ep, err := d.agentEndpoint(context.Background(), "sb1", false)
	if err != nil || ep != "127.0.0.1:49001" {
		t.Errorf("agent endpoint = %q, %v", ep, err)
	}
}

func TestStartUnknownImage(t *testing.T) {
	f := &fakeRunner{fn: func(a []string) (string, error) { return "", notFound() }}
	d := New(Config{Runner: f})
	_, err := d.Start(context.Background(), runtime.MachineSpec{SandboxID: "sb1", Source: runtime.Source{Image: "arch"}})
	if !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestStartReusesPausedContainerForLatestSnapshot(t *testing.T) {
	paused := strings.Replace(runningJSON, `"Paused":false`, `"Paused":true`, 1)
	unpaused := false
	f := &fakeRunner{fn: func(a []string) (string, error) {
		switch {
		case a[0] == "container":
			if unpaused {
				return runningJSON, nil
			}
			return paused, nil
		case a[0] == "images":
			return `{"Repository":"ship-snap","Tag":"sb1-200"}` + "\n" + `{"Repository":"ship-snap","Tag":"sb1-100"}`, nil
		case a[0] == "image" && a[len(a)-1] == "ship-snap:sb1-200":
			return `{"dev.ship.sandbox":"sb1","dev.ship.kind":"stop","dev.ship.created":"200"}|10|2026-01-01T00:00:00Z`, nil
		case a[0] == "image":
			return `{"dev.ship.sandbox":"sb1","dev.ship.kind":"auto","dev.ship.created":"100"}|10|2026-01-01T00:00:00Z`, nil
		case a[0] == "unpause":
			unpaused = true
		case a[0] == "create" || a[0] == "rm":
			t.Errorf("unexpected %v", a)
		}
		return "", nil
	}}
	d := New(Config{Runner: f})
	m, err := d.Start(context.Background(), runtime.MachineSpec{SandboxID: "sb1", Source: runtime.Source{Snapshot: "ship-snap:sb1-200"}})
	if err != nil {
		t.Fatal(err)
	}
	if !m.DiskReused || m.State != "running" {
		t.Errorf("machine = %+v", m)
	}
}

func TestStartOlderSnapshotRecreates(t *testing.T) {
	removed := false
	f := &fakeRunner{fn: func(a []string) (string, error) {
		switch a[0] {
		case "container":
			return runningJSON, nil
		case "images":
			return `{"Repository":"ship-snap","Tag":"sb1-200"}` + "\n" + `{"Repository":"ship-snap","Tag":"sb1-100"}`, nil
		case "image":
			if a[len(a)-1] == "ship-snap:sb1-200" {
				return `{"dev.ship.sandbox":"sb1","dev.ship.created":"200"}|1|x`, nil
			}
			return `{"dev.ship.sandbox":"sb1","dev.ship.created":"100"}|1|x`, nil
		case "rm":
			removed = true
		}
		return "", nil
	}}
	d := New(Config{Runner: f})
	m, err := d.Start(context.Background(), runtime.MachineSpec{SandboxID: "sb1", Source: runtime.Source{Snapshot: "ship-snap:sb1-100"}})
	if err != nil {
		t.Fatal(err)
	}
	if !removed || m.DiskReused {
		t.Errorf("removed=%v machine=%+v", removed, m)
	}
	if c := f.find("create"); c == nil || c[len(c)-1] != "ship-snap:sb1-100" {
		t.Errorf("create = %v", c)
	}
}

func TestInspectNotFound(t *testing.T) {
	d := New(Config{Runner: &fakeRunner{fn: func([]string) (string, error) { return "", notFound() }}})
	if _, err := d.Inspect(context.Background(), "sb1"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if err := d.Destroy(context.Background(), "sb1"); err != nil {
		t.Fatalf("Destroy of missing container: %v", err)
	}
	if _, err := d.Inspect(context.Background(), "../etc"); err == nil {
		t.Fatal("invalid id accepted")
	}
}

func TestSnapshotCommitAndFlatten(t *testing.T) {
	layers := "5"
	f := &fakeRunner{fn: func(a []string) (string, error) {
		switch {
		case a[0] == "container":
			return runningJSON, nil
		case a[0] == "image" && strings.Contains(strings.Join(a, " "), "len .RootFS.Layers"):
			return layers, nil
		case a[0] == "image" && strings.Contains(strings.Join(a, " "), "json .Config"):
			return `{"Cmd":["/sbin/init"],"Env":["container=docker"],"StopSignal":"SIGRTMIN+3","ExposedPorts":{"22/tcp":{}},"Labels":{"a":"b"}}`, nil
		case a[0] == "image":
			return "123", nil
		}
		return "", nil
	}}
	d := New(Config{Runner: f})
	ref, err := d.Snapshot(context.Background(), "sb1", "stop")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ref.ID, "ship-snap:sb1-") || ref.Kind != "stop" || ref.SizeBytes != 123 {
		t.Errorf("ref = %+v", ref)
	}
	commit := strings.Join(f.find("commit"), " ")
	if !strings.Contains(commit, "LABEL dev.ship.kind=stop") || !strings.Contains(commit, "ship-sb1 "+ref.ID) {
		t.Errorf("commit = %s", commit)
	}

	layers = "100"
	if _, err := d.Snapshot(context.Background(), "sb1", "auto"); err != nil {
		t.Fatal(err)
	}
	if f.find("export", "ship-sb1") == nil {
		t.Fatal("deep image not flattened")
	}
	imp := strings.Join(f.find("import"), " ")
	for _, want := range []string{`CMD ["/sbin/init"]`, "STOPSIGNAL SIGRTMIN+3", "EXPOSE 22/tcp", `ENV container="docker"`, `LABEL dev.ship.kind="auto"`, `LABEL a="b"`} {
		if !strings.Contains(imp, want) {
			t.Errorf("import missing %q: %s", want, imp)
		}
	}
	if f.find("pause", "ship-sb1") == nil || f.find("unpause", "ship-sb1") == nil {
		t.Error("running container must be paused around export")
	}
}

func TestListSnapshotsSortedAndFiltered(t *testing.T) {
	f := &fakeRunner{fn: func(a []string) (string, error) {
		switch a[0] {
		case "images":
			return strings.Join([]string{
				`{"Repository":"ship-snap","Tag":"sb1-1"}`,
				`{"Repository":"ship-snap","Tag":"sb1-3"}`,
				`{"Repository":"ship-snap","Tag":"other-2"}`,
				`{"Repository":"ship-saved","Tag":"keep"}`,
			}, "\n"), nil
		case "image":
			ref := a[len(a)-1]
			switch ref {
			case "ship-snap:sb1-1":
				return `{"dev.ship.sandbox":"sb1","dev.ship.kind":"auto","dev.ship.created":"1"}|1|x`, nil
			case "ship-snap:sb1-3":
				return `{"dev.ship.sandbox":"sb1","dev.ship.kind":"stop","dev.ship.created":"3"}|1|x`, nil
			default:
				return `{"dev.ship.sandbox":"other","dev.ship.created":"2"}|1|x`, nil
			}
		}
		return "", nil
	}}
	d := New(Config{Runner: f})
	refs, err := d.ListSnapshots(context.Background(), "sb1")
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].ID != "ship-snap:sb1-3" || refs[1].ID != "ship-snap:sb1-1" || refs[0].Kind != "stop" {
		t.Fatalf("refs = %+v", refs)
	}
}

func TestDeleteSnapshotRefusesForeignImages(t *testing.T) {
	d := New(Config{Runner: &fakeRunner{fn: func(a []string) (string, error) {
		t.Errorf("unexpected docker call %v", a)
		return "", nil
	}}})
	if err := d.DeleteSnapshot(context.Background(), "ubuntu:24.04"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if _, err := d.SaveSnapshot(context.Background(), "postgres:16", "x"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestSavedTag(t *testing.T) {
	if got := savedTag("my-env_1.0"); got != "my-env_1.0" {
		t.Errorf("valid name changed: %q", got)
	}
	a, b := savedTag("my env/1"), savedTag("my env:1")
	if a == b || !tagRe.MatchString(a) || !tagRe.MatchString(b) {
		t.Errorf("sanitized tags %q %q", a, b)
	}
	if got := savedTag("..."); !tagRe.MatchString(got) {
		t.Errorf("bad tag %q", got)
	}
}

func TestTreeFromTar(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "user/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "user/a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3})
	tw.Write([]byte("abc"))
	tw.WriteHeader(&tar.Header{Name: "user/sub/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "user/link", Typeflag: tar.TypeSymlink, Linkname: "a.txt"})
	tw.Close()

	entries, trunc, err := treeFromTar(bytes.NewReader(buf.Bytes()), "/home/user", 10)
	if err != nil || trunc {
		t.Fatal(err, trunc)
	}
	want := []api.TreeEntry{
		{Path: "/home/user/a.txt", Kind: "file", Size: 3},
		{Path: "/home/user/sub", Kind: "dir"},
		{Path: "/home/user/link", Kind: "symlink"},
	}
	if len(entries) != len(want) {
		t.Fatalf("entries = %+v", entries)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, entries[i], want[i])
		}
	}
	entries, trunc, _ = treeFromTar(bytes.NewReader(buf.Bytes()), "/home/user", 2)
	if !trunc || len(entries) != 2 {
		t.Errorf("max=2: %d entries, truncated=%v", len(entries), trunc)
	}
}

func TestSplitTar(t *testing.T) {
	var file bytes.Buffer
	tw := tar.NewWriter(&file)
	tw.WriteHeader(&tar.Header{Name: "a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5})
	tw.Write([]byte("hello"))
	tw.Close()
	r, isTar, err := splitTar(bytes.NewReader(file.Bytes()))
	if err != nil || isTar {
		t.Fatal(err, isTar)
	}
	if b, _ := io.ReadAll(r); string(b) != "hello" {
		t.Errorf("content %q", b)
	}

	var dir bytes.Buffer
	tw = tar.NewWriter(&dir)
	tw.WriteHeader(&tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "d/x", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	tw.Write([]byte("x"))
	tw.Close()
	r, isTar, err = splitTar(bytes.NewReader(dir.Bytes()))
	if err != nil || !isTar {
		t.Fatal(err, isTar)
	}
	if b, _ := io.ReadAll(r); !bytes.Equal(b, dir.Bytes()) {
		t.Error("directory tar not passed through unchanged")
	}
}

func TestBuildRuleset(t *testing.T) {
	deny := buildRuleset("deny", nil)
	if strings.Contains(deny, "dport 53") || strings.Contains(deny, "elements") || !strings.Contains(deny, "drop") {
		t.Errorf("deny ruleset:\n%s", deny)
	}
	allow := buildRuleset("allow", []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("1.1.1.1/32"),
		netip.MustParsePrefix("1.1.1.1/32"), netip.MustParsePrefix("2606:4700::/32"),
	})
	for _, want := range []string{
		"elements = { 10.0.0.0/8, 1.1.1.1/32 }", "elements = { 2606:4700::/32 }",
		"hook output", "hook forward", "ip daddr @allow4 accept", "th dport 53 accept",
		"oifname != \"eth*\" accept", "ct state established,related accept",
	} {
		if !strings.Contains(allow, want) {
			t.Errorf("allow ruleset missing %q:\n%s", want, allow)
		}
	}
}

func TestResolveAllow(t *testing.T) {
	old := lookupIP
	defer func() { lookupIP = old }()
	var asked []string
	lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
		asked = append(asked, host)
		if host == "bad.invalid" {
			return nil, errors.New("nxdomain")
		}
		return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("2001:db8::1")}, nil
	}
	got := resolveAllow(context.Background(), []string{"10.1.2.3/8", "8.8.8.8", "*.example.com", "bad.invalid", ""})
	var s []string
	for _, p := range got {
		s = append(s, p.String())
	}
	want := "10.0.0.0/8 8.8.8.8/32 93.184.216.34/32 2001:db8::1/128"
	if strings.Join(s, " ") != want {
		t.Errorf("got %v, want %s", s, want)
	}
	if strings.Join(asked, ",") != "example.com,bad.invalid" {
		t.Errorf("asked %v", asked)
	}
}

func TestSetNetworkPolicyPendingWhilePaused(t *testing.T) {
	paused := strings.Replace(runningJSON, `"Paused":false`, `"Paused":true`, 1)
	state := paused
	f := &fakeRunner{fn: func(a []string) (string, error) {
		if a[0] == "container" {
			return state, nil
		}
		return "", nil
	}}
	d := New(Config{Runner: f})
	st, err := d.SetNetworkPolicy(context.Background(), "sb1", api.NetworkPolicy{Mode: "deny"})
	if err != nil || st != "pending" {
		t.Fatalf("status %q err %v", st, err)
	}
	if f.find("exec") != nil {
		t.Fatal("nft run while paused")
	}
	state = runningJSON
	if err := d.Unpause(context.Background(), "sb1"); err != nil {
		t.Fatal(err)
	}
	if f.find("exec", "-i", "ship-sb1", "nft", "-f", "-") == nil {
		t.Fatal("pending policy not applied on unpause")
	}
	if !strings.Contains(f.stdin["exec"], "policy accept") {
		t.Errorf("nft script: %s", f.stdin["exec"])
	}
	st, err = d.SetNetworkPolicy(context.Background(), "sb1", api.NetworkPolicy{Mode: "open"})
	if err != nil || st != "none" || !strings.Contains(f.stdin["exec"], "delete table inet ship") {
		t.Fatalf("open: %q %v %s", st, err, f.stdin["exec"])
	}
}

func TestCapacity(t *testing.T) {
	f := &fakeRunner{fn: func(a []string) (string, error) {
		switch a[0] {
		case "info":
			return `{"NCPU":8,"MemTotal":17179869184}`, nil
		case "ps":
			return "running 2 2048 10\npaused 1 1024 10\nexited 4 4096 20\n", nil
		}
		return "", nil
	}}
	c, err := New(Config{Runner: f, DiskGB: 100}).Capacity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := runtime.Capacity{TotalVCPU: 8, FreeVCPU: 5, TotalMemoryMB: 16384, FreeMemoryMB: 13312, TotalDiskGB: 100, FreeDiskGB: 60, Machines: 3}
	if c != want {
		t.Errorf("capacity = %+v, want %+v", c, want)
	}
}

func TestMapErr(t *testing.T) {
	err := mapErr(&ExecError{Stderr: "Error response from daemon: No such image: ship-snap:x", Err: errors.New("exit 1")})
	if !errors.Is(err, runtime.ErrNotFound) {
		t.Errorf("not mapped: %v", err)
	}
	var ee *ExecError
	if !errors.As(err, &ee) {
		t.Error("exec error lost")
	}
	if errors.Is(mapErr(&ExecError{Stderr: "permission denied", Err: errors.New("x")}), runtime.ErrNotFound) {
		t.Error("over-mapped")
	}
}

package guest

import (
	"bytes"
	"context"
	"encoding/binary"
	"image/png"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

func TestParseProcStat(t *testing.T) {
	line := "4242 (my (weird) proc) S 1 4242 4242 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 1 0 98765 1000000 300 18446744073709551615"
	st, err := parseProcStat([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	want := procStat{PID: 4242, Comm: "my (weird) proc", State: 'S', PPID: 1, PGRP: 4242, Session: 4242, UTime: 250, STime: 50, StartTicks: 98765, RSSPages: 300}
	if st != want {
		t.Fatalf("got %+v\nwant %+v", st, want)
	}
	if _, err := parseProcStat([]byte("garbage")); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseProcNetTCP(t *testing.T) {
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 12345 1 0000000000000000 100 0 0 10 0
   1: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 222 1 0000000000000000 100 0 0 10 0
   2: 0100007F:9C40 0100007F:1F90 01 00000000:00000000 00:00000000 00000000  1000        0 333 1 0000000000000000 100 0 0 10 0
`
	got := parseProcNetTCP(tcp, false)
	want := []listenSock{{Port: 8080, Addr: "127.0.0.1", Inode: 12345}, {Port: 22, Addr: "0.0.0.0", Inode: 222}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 999 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000000000000:1770 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 998 1 0000000000000000 100 0 0 10 0
`
	got6 := parseProcNetTCP(tcp6, true)
	want6 := []listenSock{{Port: 3000, Addr: "::1", Inode: 999}, {Port: 6000, Addr: "::", Inode: 998}}
	if !reflect.DeepEqual(got6, want6) {
		t.Fatalf("got %+v", got6)
	}
}

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pat, rel string
		ok       bool
	}{
		{"*.go", "main.go", true},
		{"*.go", "a/b/main.go", true},
		{"*.go", "a/b/main.ts", false},
		{"src/**/*.ts", "src/x.ts", true},
		{"src/**/*.ts", "src/a/b/x.ts", true},
		{"src/**/*.ts", "lib/x.ts", false},
		{"**/README*", "docs/README.md", true},
		{"a/*.txt", "a/b.txt", true},
		{"a/*.txt", "a/c/b.txt", false},
	}
	for _, c := range cases {
		if got := globMatch(c.pat, c.rel); got != c.ok {
			t.Errorf("globMatch(%q, %q) = %v", c.pat, c.rel, got)
		}
	}
}

func TestRenderHosts(t *testing.T) {
	base := "127.0.0.1 localhost\n::1 localhost\n"
	out := renderHosts(base, "sb-1.ship", map[string]string{"ship.internal": "10.88.0.1", "10.0.0.9": "db.internal", "bad": "nope"})
	want := "127.0.0.1 localhost\n::1 localhost\n" + hostsBegin + "\n127.0.1.1 sb-1.ship sb-1\n10.0.0.9 db.internal\n10.88.0.1 ship.internal\n" + hostsEnd + "\n"
	if out != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
	// Idempotent and replaces the old block.
	if again := renderHosts(out, "sb-1.ship", map[string]string{"ship.internal": "10.88.0.1", "10.0.0.9": "db.internal"}); again != out {
		t.Fatalf("not idempotent:\n%s", again)
	}
	if cleared := renderHosts(out, "", nil); cleared != base {
		t.Fatalf("clear: %q", cleared)
	}
}

func TestEnvRoundTrip(t *testing.T) {
	env := map[string]string{"A": "plain", "B": `it's "quoted" $HOME \n`, "C": "multi\nline", "EMPTY": ""}
	envFile, profile := renderEnv(env)
	if got := ParseEnvFile(envFile); !reflect.DeepEqual(got, env) {
		t.Fatalf("env file round trip: %#v", got)
	}
	if !strings.Contains(profile, `export B='it'\''s "quoted" $HOME \n'`) {
		t.Fatalf("profile quoting:\n%s", profile)
	}
	if got := cleanEnv(map[string]string{"OK_1": "x", "1BAD": "y", "BAD-KEY": "z"}); len(got) != 1 || got["OK_1"] != "x" {
		t.Fatalf("cleanEnv: %v", got)
	}
}

func TestTrimPartialRune(t *testing.T) {
	s := []byte("héllo ✓")
	if got := trimPartialRune(s); !bytes.Equal(got, s) {
		t.Fatalf("complete string changed: %q", got)
	}
	cut := s[:len(s)-1] // split the 3-byte check mark
	if got := trimPartialRune(cut); string(got) != "héllo " {
		t.Fatalf("got %q", got)
	}
	if got := trimPartialRune([]byte{0xe2, 0x9c}); len(got) != 2 {
		t.Fatalf("must not empty the slice: %q", got)
	}
}

func TestParseSignal(t *testing.T) {
	for in, want := range map[string]syscall.Signal{"TERM": syscall.SIGTERM, "sigint": syscall.SIGINT, "9": syscall.SIGKILL, "": syscall.SIGTERM, "HUP": syscall.SIGHUP} {
		got, err := parseSignal(in)
		if err != nil || got != want {
			t.Errorf("parseSignal(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := parseSignal("NOPE"); err == nil {
		t.Error("expected error")
	}
	if signalName(syscall.SIGKILL) != "SIGKILL" {
		t.Error(signalName(syscall.SIGKILL))
	}
}

func TestParseMode(t *testing.T) {
	m, err := parseMode("0755", 0)
	if err != nil || m != 0o755 || formatMode(m) != "0755" {
		t.Fatalf("%v %v", m, err)
	}
	m, _ = parseMode("4755", 0)
	if formatMode(m) != "4755" {
		t.Fatal(formatMode(m))
	}
	if _, err := parseMode("999", 0); err == nil {
		t.Fatal("expected error")
	}
}

func TestCommandIDFor(t *testing.T) {
	stats := map[int]procStat{
		100: {PID: 100, PPID: 1, PGRP: 100, Session: 100},
		101: {PID: 101, PPID: 100, PGRP: 100, Session: 100},
		200: {PID: 200, PPID: 101, PGRP: 200, Session: 200}, // setsid'd grandchild
		300: {PID: 300, PPID: 1, PGRP: 300, Session: 300},
	}
	tracked := map[int]string{100: "cmd_a"}
	for pid, want := range map[int]string{100: "cmd_a", 101: "cmd_a", 200: "cmd_a", 300: ""} {
		got := commandIDFor(stats[pid], stats, tracked)
		if (got == nil && want != "") || (got != nil && *got != want) {
			t.Errorf("pid %d: got %v want %q", pid, got, want)
		}
	}
}

func TestXdotoolArgs(t *testing.T) {
	cases := []struct {
		a    agentapi.InputAction
		want string
	}{
		{agentapi.InputAction{Type: "click", X: 10, Y: 20}, "mousemove --sync 10 20 click 1"},
		{agentapi.InputAction{Type: "right_click", X: 1, Y: 2}, "mousemove --sync 1 2 click 3"},
		{agentapi.InputAction{Type: "double_click", X: 5, Y: 5}, "mousemove --sync 5 5 click --repeat 2 --delay 80 1"},
		{agentapi.InputAction{Type: "drag", X: 1, Y: 2, ToX: 3, ToY: 4}, "mousemove --sync 1 2 mousedown 1 mousemove --sync 3 4 mouseup 1"},
		{agentapi.InputAction{Type: "type", Text: "-n hi"}, "type --delay 12 -- -n hi"},
		{agentapi.InputAction{Type: "key", Text: "ctrl+l Return"}, "key --delay 40 -- ctrl+l Return"},
		{agentapi.InputAction{Type: "scroll", DeltaY: -3}, "click --repeat 3 --delay 30 4"},
		{agentapi.InputAction{Type: "scroll", DeltaY: 300, X: 7, Y: 8}, "mousemove --sync 7 8 click --repeat 3 --delay 30 5"},
	}
	for _, c := range cases {
		got, err := xdotoolArgs(c.a)
		if err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%+v: got %q, %v", c.a, strings.Join(got, " "), err)
		}
	}
	for _, bad := range []agentapi.InputAction{{Type: "type"}, {Type: "key"}, {Type: "scroll"}, {Type: "dance"}} {
		if _, err := xdotoolArgs(bad); err == nil {
			t.Errorf("%+v: expected error", bad)
		}
	}
}

func TestXWDToPNG(t *testing.T) {
	const w, h = 3, 2
	hdr := make([]uint32, 25)
	hdr[0], hdr[1], hdr[2], hdr[3] = 100+4, 7, 2, 24 // header size includes a 4-byte window name
	hdr[4], hdr[5], hdr[7], hdr[11], hdr[12] = w, h, 0, 32, w*4
	hdr[14], hdr[15], hdr[16] = 0xff0000, 0x00ff00, 0x0000ff
	var b bytes.Buffer
	for _, v := range hdr {
		_ = binary.Write(&b, binary.BigEndian, v)
	}
	b.WriteString("x\x00\x00\x00")
	for i := 0; i < w*h; i++ {
		b.Write([]byte{0x30, 0x20, 0x10, 0}) // LSB first: B G R pad
	}
	out, err := xwdToPNG(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	r, g, bl, _ := img.At(1, 1).RGBA()
	if r>>8 != 0x10 || g>>8 != 0x20 || bl>>8 != 0x30 || img.Bounds().Dx() != w {
		t.Fatalf("pixel %x %x %x", r>>8, g>>8, bl>>8)
	}
}

func TestComputerMCPTools(t *testing.T) {
	ctx := context.Background()
	srv := NewComputerMCPServer(NewComputer())
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	for _, want := range []string{"screenshot", "click", "double_click", "right_click", "move", "drag", "type", "key", "scroll", "wait", "cursor_position"} {
		if !strings.Contains(" "+strings.Join(names, " ")+" ", " "+want+" ") {
			t.Errorf("missing tool %s in %v", want, names)
		}
	}
	// wait needs no X server.
	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "wait", Arguments: map[string]any{"ms": 10}})
	if err != nil || r.IsError {
		t.Fatalf("wait: %v %+v", err, r)
	}
}

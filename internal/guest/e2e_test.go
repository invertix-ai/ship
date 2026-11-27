package guest_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/internal/agentclient"
	"github.com/VishiATChoudhary/ship/internal/guest"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

const token = "test-token"

type env struct {
	cfg  guest.Config
	srv  *guest.Server
	ts   *httptest.Server
	c    *agentclient.Client
	home string
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	// macOS temp dirs live under a symlink; resolve so path comparisons are exact.
	dir, _ = filepath.EvalSymlinks(dir)
	cfg := guest.TestConfig(dir, token)
	return startEnv(t, cfg)
}

func startEnv(t *testing.T, cfg guest.Config) *env {
	t.Helper()
	srv, err := guest.New(cfg, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	c := agentclient.NewTCP(ts.Listener.Addr().String(), token)
	t.Cleanup(c.Close)
	return &env{cfg: cfg, srv: srv, ts: ts, c: c, home: cfg.HomeDir}
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestAuth(t *testing.T) {
	e := newEnv(t)
	bad := agentclient.NewTCP(e.ts.Listener.Addr().String(), "wrong")
	_, err := bad.Health(ctxT(t))
	if agentclient.ErrorCode(err) != "unauthorized" {
		t.Fatalf("want unauthorized, got %v", err)
	}
	h, err := e.c.Health(ctxT(t))
	if err != nil || !h.OK || !h.Ready["agent"] {
		t.Fatalf("health: %+v %v", h, err)
	}
}

func TestExecSync(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	r, err := e.c.Exec(ctx, api.CommandRequest{Command: "echo out; echo err >&2; pwd; echo $FOO; exit 3", Env: map[string]string{"FOO": "bar"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Success || r.ExitCode == nil || *r.ExitCode != 3 {
		t.Fatalf("exit: %+v", r)
	}
	if r.Stdout != "out\n"+e.home+"\nbar\n" || r.Stderr != "err\n" || r.Cwd != e.home {
		t.Fatalf("output: %q %q cwd=%q", r.Stdout, r.Stderr, r.Cwd)
	}

	// Timeout kills the whole process group.
	start := time.Now()
	r, err = e.c.Exec(ctx, api.CommandRequest{Command: "sleep 20 & sleep 20", TimeoutSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !r.TimedOut || r.Success || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout: %+v after %v", r, time.Since(start))
	}

	// Output larger than 1 MiB is truncated in the response, kept in history.
	r, err = e.c.Exec(ctx, api.CommandRequest{Command: "head -c 1500000 /dev/zero | tr '\\0' a"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.StdoutTruncated || len(r.Stdout) != agentapi.MaxSyncOutput {
		t.Fatalf("truncation: %v %d", r.StdoutTruncated, len(r.Stdout))
	}
	rec, err := e.c.HistoryGet(ctx, r.CommandID)
	if err != nil || rec.Command.StdoutBytes != 1500000 || rec.Command.Mode != "sync" {
		t.Fatalf("history: %+v %v", rec, err)
	}

	// Bad cwd.
	_, err = e.c.Exec(ctx, api.CommandRequest{Command: "true", Cwd: "/does/not/exist"})
	if agentclient.ErrorCode(err) != "invalid_cwd" {
		t.Fatalf("cwd: %v", err)
	}
	// Relative cwd resolves against home.
	_ = os.MkdirAll(filepath.Join(e.home, "proj"), 0o755)
	r, _ = e.c.Exec(ctx, api.CommandRequest{Command: "pwd", Cwd: "proj"})
	if strings.TrimSpace(r.Stdout) != filepath.Join(e.home, "proj") {
		t.Fatalf("relative cwd: %q", r.Stdout)
	}
	// Stdin.
	r, _ = e.c.Exec(ctx, api.CommandRequest{Command: "tr a-z A-Z", Stdin: "hello"})
	if r.Stdout != "HELLO" {
		t.Fatalf("stdin: %q", r.Stdout)
	}
}

func TestExecStream(t *testing.T) {
	e := newEnv(t)
	st, err := e.c.ExecStream(ctxT(t), api.CommandRequest{Command: "for i in 1 2 3; do echo line$i; sleep 0.1; done; echo oops >&2; exit 4"})
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	res, err := st.Collect(func(ev api.CommandStreamEvent) { types = append(types, ev.Type) })
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "line1\nline2\nline3\n" || string(res.Stderr) != "oops\n" {
		t.Fatalf("output %q %q", res.Stdout, res.Stderr)
	}
	if res.Exit == nil || res.Exit.ExitCode == nil || *res.Exit.ExitCode != 4 || res.Exit.StdoutOffset != 18 {
		t.Fatalf("exit %+v", res.Exit)
	}
	if types[0] != "attached" || types[len(types)-1] != "exit" {
		t.Fatalf("event order %v", types)
	}
}

func TestDetachedLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	d, err := e.c.ExecDetached(ctx, api.CommandRequest{Command: "echo hi; sleep 0.3; echo bye >&2; exit 3"})
	if err != nil {
		t.Fatal(err)
	}
	if d.ProcessID != d.PID || d.PID <= 0 || !strings.HasSuffix(d.LogPath, filepath.Join(d.CommandID, "stdout.log")) {
		t.Fatalf("detached: %+v", d)
	}
	st, err := e.c.Attach(ctx, d.PID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.Collect(nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "hi\n" || string(res.Stderr) != "bye\n" || res.Exit == nil || *res.Exit.ExitCode != 3 || res.Exit.Status != "exited" {
		t.Fatalf("attach: %q %q %+v", res.Stdout, res.Stderr, res.Exit)
	}
	// Attaching from the end yields only the exit event.
	st, _ = e.c.Attach(ctx, d.PID, 3, 4)
	res, _ = st.Collect(nil)
	if len(res.Stdout)+len(res.Stderr) != 0 || res.Exit == nil {
		t.Fatalf("attach from end: %+v", res)
	}

	one := int64(1)
	zero := int64(0)
	s, err := e.c.ProcessStatus(ctx, d.PID, agentclient.StatusOptions{StdoutOffset: &one, StderrOffset: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if s.Running || s.Stdout != "i\n" || s.StdoutOffset != 1 || s.StdoutNextOffset != 3 || s.Stderr != "bye\n" || *s.ExitCode != 3 {
		t.Fatalf("status: %+v", s)
	}
	s, _ = e.c.ProcessStatus(ctx, d.PID, agentclient.StatusOptions{TailBytes: 2})
	if s.Stdout != "i\n" || s.StdoutOffset != 1 {
		t.Fatalf("tail: %+v", s)
	}

	logs, err := e.c.HistoryLogs(ctx, d.CommandID, agentclient.LogsQuery{Stream: "stderr", Encoding: "base64"})
	if err != nil || !logs.Done || logs.Size != 4 {
		t.Fatalf("logs: %+v %v", logs, err)
	}
	if b, _ := base64.StdEncoding.DecodeString(logs.Data); string(b) != "bye\n" {
		t.Fatalf("logs data %q", logs.Data)
	}
	logs, _ = e.c.HistoryLogs(ctx, d.CommandID, agentclient.LogsQuery{Offset: 1, Limit: 1})
	if logs.Data != "i" || logs.NextOffset != 2 || logs.Done {
		t.Fatalf("logs page: %+v", logs)
	}

	_, err = e.c.ProcessStatus(ctx, 999999, agentclient.StatusOptions{})
	if !agentclient.IsNotFound(err) {
		t.Fatalf("unknown pid: %v", err)
	}
}

func TestDetachedStdinSignalKill(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	d, err := e.c.ExecDetached(ctx, api.CommandRequest{Command: "cat", KeepStdin: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.c.WriteStdin(ctx, d.PID, api.StdinRequest{Data: "hello "}); err != nil {
		t.Fatal(err)
	}
	if err := e.c.WriteStdin(ctx, d.PID, api.StdinRequest{Data: base64.StdEncoding.EncodeToString([]byte("world")), Encoding: "base64", Close: true}); err != nil {
		t.Fatal(err)
	}
	st, _ := e.c.Attach(ctx, d.PID, 0, 0)
	res, _ := st.Collect(nil)
	if string(res.Stdout) != "hello world" || res.Exit == nil || *res.Exit.ExitCode != 0 {
		t.Fatalf("stdin: %q %+v", res.Stdout, res.Exit)
	}
	if err := e.c.WriteStdin(ctx, d.PID, api.StdinRequest{Data: "x"}); agentclient.ErrorCode(err) != "stdin_closed" {
		t.Fatalf("closed stdin: %v", err)
	}

	d, _ = e.c.ExecDetached(ctx, api.CommandRequest{Command: "sleep 30"})
	time.Sleep(200 * time.Millisecond) // let bash exec sleep
	if err := e.c.Signal(ctx, d.PID, "TERM"); err != nil {
		t.Fatal(err)
	}
	st, _ = e.c.Attach(ctx, d.PID, 0, 0)
	res, _ = st.Collect(nil)
	if res.Exit == nil || res.Exit.Signal == nil || *res.Exit.Signal != "SIGTERM" {
		t.Fatalf("signal exit: %+v", res.Exit)
	}

	// Kill: a process that ignores TERM is killed after 5 s.
	d, _ = e.c.ExecDetached(ctx, api.CommandRequest{Command: "trap '' TERM; while true; do sleep 0.1; done"})
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	stopped, err := e.c.Kill(ctx, d.PID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Running || !stopped.Signaled || stopped.Command.Status != "killed" || time.Since(start) < 4*time.Second {
		t.Fatalf("kill: %+v %+v after %v", stopped, stopped.Command, time.Since(start))
	}
}

func TestHistoryListAndRestart(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	for _, c := range []string{"echo one", "echo two", "echo three"} {
		if _, err := e.c.Exec(ctx, api.CommandRequest{Command: c}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	d, _ := e.c.ExecDetached(ctx, api.CommandRequest{Command: "sleep 30"})

	page, err := e.c.History(ctx, agentclient.HistoryQuery{Limit: 2})
	if err != nil || len(page.Commands) != 2 || page.NextCursor == nil || page.Commands[0].Command != "sleep 30" {
		t.Fatalf("page1: %+v %v", page, err)
	}
	page2, _ := e.c.History(ctx, agentclient.HistoryQuery{Limit: 2, Cursor: *page.NextCursor})
	if len(page2.Commands) != 2 || page2.Commands[1].Command != "echo one" || page2.NextCursor != nil {
		t.Fatalf("page2: %+v", page2)
	}
	q, _ := e.c.History(ctx, agentclient.HistoryQuery{Q: "TWO"})
	if len(q.Commands) != 1 || q.Commands[0].Command != "echo two" {
		t.Fatalf("q: %+v", q)
	}
	m, _ := e.c.History(ctx, agentclient.HistoryQuery{Mode: "detached"})
	if len(m.Commands) != 1 || m.Commands[0].Status != "running" {
		t.Fatalf("mode: %+v", m)
	}

	// A second agent on the same state adopts the still-running process; when it dies
	// (not our child any more) the record becomes lost.
	e2 := startEnv(t, e.cfg)
	rec, _ := e2.c.HistoryGet(ctx, d.CommandID)
	if rec.Command.Status != "running" {
		t.Fatalf("adopted: %+v", rec.Command)
	}
	_ = syscall.Kill(-d.PID, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ = e2.c.HistoryGet(ctx, d.CommandID)
		if rec.Command.Status == "lost" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if rec.Command.Status != "lost" {
		t.Fatalf("want lost, got %+v", rec.Command)
	}
	// A third agent sees it as already finished.
	e3 := startEnv(t, e.cfg)
	if r, _ := e3.c.HistoryGet(ctx, d.CommandID); r.Command.Status == "running" {
		t.Fatal("still running after restart")
	}
}

func TestFiles(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	w, err := e.c.WriteFile(ctx, api.WriteFileRequest{Path: "dir/sub/a.txt", Content: "hello world\nsecond line\n", Mode: "0600"})
	if err != nil || w.Path != filepath.Join(e.home, "dir/sub/a.txt") || w.Size != 24 {
		t.Fatalf("write: %+v %v", w, err)
	}
	r, err := e.c.ReadFile(ctx, "~/dir/sub/a.txt", "")
	if err != nil || r.Content != "hello world\nsecond line\n" || r.Encoding != "utf8" {
		t.Fatalf("read: %+v %v", r, err)
	}
	info, _ := e.c.FileInfo(ctx, "dir/sub/a.txt")
	if info.Mode != "0600" || info.IsDir || info.Size != 24 {
		t.Fatalf("info: %+v", info)
	}
	bin := []byte{0, 1, 2, 0xff}
	_, _ = e.c.WriteFile(ctx, api.WriteFileRequest{Path: "dir/bin", Content: base64.StdEncoding.EncodeToString(bin), Encoding: "base64"})
	r, _ = e.c.ReadFile(ctx, "dir/bin", "")
	if r.Encoding != "base64" || r.Content != base64.StdEncoding.EncodeToString(bin) {
		t.Fatalf("binary read: %+v", r)
	}

	big := filepath.Join(e.home, "big")
	_ = os.WriteFile(big, make([]byte, agentapi.MaxFileRead+1), 0o644)
	if _, err := e.c.ReadFile(ctx, big, ""); agentclient.ErrorCode(err) != "file_too_large" {
		t.Fatalf("big: %v", err)
	}
	if _, err := e.c.ReadFile(ctx, "nope", ""); !agentclient.IsNotFound(err) {
		t.Fatalf("missing: %v", err)
	}

	l, _ := e.c.ListFiles(ctx, "dir")
	if len(l.Files) != 2 || l.Files[0].Name != "bin" || !l.Files[1].IsDir {
		t.Fatalf("list: %+v", l.Files)
	}

	_, _ = e.c.WriteFile(ctx, api.WriteFileRequest{Path: "dir/sub/deep/b.go", Content: "package b // TODO fix\n"})
	_, _ = e.c.WriteFile(ctx, api.WriteFileRequest{Path: "dir/c.go", Content: "package c\n"})
	s, _ := e.c.SearchFiles(ctx, "dir", "*.go")
	if len(s.Files) != 2 {
		t.Fatalf("search: %+v", s)
	}
	s, _ = e.c.SearchFiles(ctx, "dir", "sub/**/*.go")
	if len(s.Files) != 1 || !strings.HasSuffix(s.Files[0], "deep/b.go") {
		t.Fatalf("search **: %+v", s)
	}
	f, _ := e.c.FindInFiles(ctx, "dir", "TODO", false)
	if len(f.Matches) != 1 || f.Matches[0].Line != 1 {
		t.Fatalf("find: %+v", f)
	}
	f, _ = e.c.FindInFiles(ctx, "dir", `^second\s`, true)
	if len(f.Matches) != 1 || f.Matches[0].Line != 2 || !strings.HasSuffix(f.Matches[0].File, "a.txt") {
		t.Fatalf("find regex: %+v", f)
	}
	if _, err := e.c.FindInFiles(ctx, "dir", "(", true); agentclient.ErrorCode(err) != "invalid_pattern" {
		t.Fatalf("bad regex: %v", err)
	}

	rep, _ := e.c.Replace(ctx, api.ReplaceRequest{Paths: []string{"dir/sub/a.txt", "dir/missing"}, Pattern: "line", NewValue: "LINE"})
	if rep.Success || rep.Results[0].Replacements != 1 || rep.Results[1].Success {
		t.Fatalf("replace: %+v", rep)
	}
	r, _ = e.c.ReadFile(ctx, "dir/sub/a.txt", "utf8")
	if r.Content != "hello world\nsecond LINE\n" {
		t.Fatalf("after replace: %q", r.Content)
	}
	if info, _ := e.c.FileInfo(ctx, "dir/sub/a.txt"); info.Mode != "0600" {
		t.Fatalf("replace changed mode: %s", info.Mode)
	}

	mk, err := e.c.MakeDir(ctx, api.PathRequest{Path: "new/a/b", Mode: "0700"})
	if err != nil || !mk.IsDir || mk.Mode != "0700" || mk.Type != "folder.created" {
		t.Fatalf("mkdir: %+v %v", mk, err)
	}
	ch, err := e.c.Chmod(ctx, api.PathRequest{Path: "dir/c.go", Mode: "0755"})
	if err != nil || ch.Mode != "0755" {
		t.Fatalf("chmod: %+v %v", ch, err)
	}
	if _, err := e.c.Move(ctx, api.MoveRequest{Source: "dir/c.go", Destination: "dir/sub/a.txt"}); agentclient.ErrorCode(err) != "already_exists" {
		t.Fatalf("move no overwrite: %v", err)
	}
	if _, err := e.c.Move(ctx, api.MoveRequest{Source: "dir/c.go", Destination: "moved/c.go"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.home, "moved/c.go")); err != nil {
		t.Fatal(err)
	}

	if _, err := e.c.DeleteFile(ctx, "dir", false); agentclient.ErrorCode(err) != "directory_not_empty" {
		t.Fatalf("delete dir: %v", err)
	}
	if _, err := e.c.DeleteFile(ctx, "dir", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.home, "dir")); !os.IsNotExist(err) {
		t.Fatal("dir still exists")
	}
	if _, err := e.c.DeleteFile(ctx, "~", true); agentclient.ErrorCode(err) != "invalid_path" {
		t.Fatalf("delete home: %v", err)
	}
}

func TestRawFilesAndTar(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	if _, err := e.c.UploadRaw(ctx, "up/run.sh", "0755", strings.NewReader("#!/bin/sh\necho ok\n")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(e.home, "up/run.sh")); fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v", fi.Mode())
	}
	resp, err := e.c.DownloadRaw(ctx, "up/run.sh")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "#!/bin/sh\necho ok\n" {
		t.Fatalf("raw get %q", b)
	}

	// Tar round trip.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "pkg/", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw.WriteHeader(&tar.Header{Name: "pkg/x.txt", Typeflag: tar.TypeReg, Mode: 0o640, Size: 3})
	_, _ = tw.Write([]byte("xyz"))
	_ = tw.WriteHeader(&tar.Header{Name: "pkg/link", Typeflag: tar.TypeSymlink, Linkname: "x.txt"})
	_ = tw.Close()
	if err := e.c.UploadTar(ctx, "extracted", &buf); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(e.home, "extracted/pkg/link")); string(b) != "xyz" {
		t.Fatalf("extract: %q", b)
	}
	resp, err = e.c.DownloadRaw(ctx, "extracted")
	if err != nil || resp.Header.Get("Content-Type") != "application/x-tar" {
		t.Fatalf("dir download: %v", err)
	}
	tr := tar.NewReader(resp.Body)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	resp.Body.Close()
	if strings.Join(names, ",") != "pkg/,pkg/link,pkg/x.txt" {
		t.Fatalf("tar names %v", names)
	}

	// Path traversal is rejected.
	buf.Reset()
	tw = tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "../../evil", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	if err := e.c.UploadTar(ctx, "extracted", &buf); agentclient.ErrorCode(err) != "invalid_archive" {
		t.Fatalf("traversal: %v", err)
	}
}

func TestForward(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				b, _ := io.ReadAll(c) // until the client half-closes
				_, _ = c.Write(bytes.ToUpper(b))
			}()
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	conn, err := e.c.Forward(ctx, "", port)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("ping over the bridge"))
	_ = conn.(interface{ CloseWrite() error }).CloseWrite()
	b, _ := io.ReadAll(conn)
	conn.Close()
	if string(b) != "PING OVER THE BRIDGE" {
		t.Fatalf("forward got %q", b)
	}

	// Nothing listening: an error before the upgrade.
	l2, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := l2.Addr().(*net.TCPAddr).Port
	l2.Close()
	if _, err := e.c.Forward(ctx, "", dead); agentclient.ErrorCode(err) != "connection_refused" {
		t.Fatalf("refused: %v", err)
	}
}

func readUntil(t *testing.T, r io.Reader, want string) string {
	t.Helper()
	var out bytes.Buffer
	buf := make([]byte, 4096)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		n, err := r.Read(buf)
		out.Write(buf[:n])
		if strings.Contains(out.String(), want) {
			return out.String()
		}
		if err != nil {
			break
		}
	}
	t.Fatalf("did not see %q in %q", want, out.String())
	return ""
}

func TestPTY(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	p, err := e.c.PTY(ctx, agentclient.PTYOptions{Cols: 80, Rows: 24, Cmd: "echo term=$TERM; read line; echo got:$line; stty size; exit 7"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	readUntil(t, p, "term=xterm-256color")
	if err := p.Resize(100, 40); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	_, _ = p.Write([]byte("abc\r"))
	out := readUntil(t, p, "40 100")
	if !strings.Contains(out, "got:abc") {
		t.Fatalf("pty output %q", out)
	}
	_, _ = io.Copy(io.Discard, p)
	if code, ok := p.ExitCode(); !ok || code != 7 {
		t.Fatalf("exit %d %v", code, ok)
	}

	// Interactive login shell.
	p, err = e.c.PTY(ctx, agentclient.PTYOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	_, _ = p.Write([]byte("echo $((6*7))\rexit 0\r"))
	readUntil(t, p, "42")
	_, _ = io.Copy(io.Discard, p)
	if code, ok := p.ExitCode(); !ok || code != 0 {
		t.Fatalf("shell exit %d %v", code, ok)
	}
}

func TestConfigureAndSetup(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	// A local repo to clone.
	src := filepath.Join(t.TempDir(), "src")
	for _, args := range [][]string{{"init", "-q", "-b", "main", src}, {"-C", src, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v %s", err, out)
		}
	}
	cfg := agentapi.Config{
		Generation: 1, SandboxID: "sb_test", Hostname: "sb-test",
		Env:               map[string]string{"GREETING": "hi there", "QUOTE": "it's"},
		Files:             []agentapi.GuestFile{{Path: "~/.config/tool/cfg.json", Content: base64.StdEncoding.EncodeToString([]byte(`{"a":1}`)), Mode: "0600"}},
		SSHAuthorizedKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKey1 me@laptop"},
		Hosts:             map[string]string{"ship.internal": "10.88.0.1"},
		Repos:             []agentapi.GuestRepo{{CloneURL: src, Path: "repo", Branch: "main", SetupScript: "pwd > ~/repo-setup.txt"}},
		SetupScript:       "echo \"$GREETING\" >> ~/setup-ran.txt",
		RunSetup:          true, SetupBlocking: true,
	}
	res, err := e.c.Configure(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.SetupState != "done" || res.Generation != 1 {
		t.Fatalf("configure: %+v", res)
	}
	read := func(p string) string {
		b, _ := os.ReadFile(p)
		return string(b)
	}
	if got := read(filepath.Join(e.home, "setup-ran.txt")); got != "hi there\n" {
		t.Fatalf("setup script output %q", got)
	}
	if got := read(filepath.Join(e.home, "repo-setup.txt")); strings.TrimSpace(got) != filepath.Join(e.home, "repo") {
		t.Fatalf("repo setup ran in %q", got)
	}
	if _, err := os.Stat(filepath.Join(e.home, "repo/.git")); err != nil {
		t.Fatal("repo not cloned")
	}
	if fi, err := os.Stat(filepath.Join(e.home, ".config/tool/cfg.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", fi, err)
	}
	if !strings.Contains(read(filepath.Join(e.cfg.EtcShipDir, "env")), `QUOTE="it's"`) {
		t.Fatal("env file")
	}
	if !strings.Contains(read(filepath.Join(e.cfg.ProfileD, "ship.sh")), `export GREETING='hi there'`) {
		t.Fatal("profile.d")
	}
	if !strings.Contains(read(e.cfg.HostsFile), "10.88.0.1 ship.internal") || !strings.Contains(read(e.cfg.HostsFile), "127.0.1.1 sb-test") {
		t.Fatalf("hosts: %s", read(e.cfg.HostsFile))
	}
	if !strings.Contains(read(filepath.Join(e.home, ".ssh/authorized_keys")), "AAAAC3NzaC1lZDI1NTE5AAAAIKey1") {
		t.Fatal("authorized_keys")
	}
	// Env reaches exec'd commands, and the record carries the sandbox id.
	r, _ := e.c.Exec(ctx, api.CommandRequest{Command: "echo $GREETING"})
	if r.Stdout != "hi there\n" {
		t.Fatalf("exec env %q", r.Stdout)
	}
	if rec, _ := e.c.HistoryGet(ctx, r.CommandID); rec.Command.SandboxID != "sb_test" {
		t.Fatalf("sandbox id %q", rec.Command.SandboxID)
	}
	h, _ := e.c.Health(ctx)
	if h.ConfigGeneration != 1 || h.Setup == nil || h.Setup.State != "done" || !h.Ready["setup"] {
		t.Fatalf("health: %+v", h)
	}

	// Same generation again: idempotent, scripts do not rerun, keys not duplicated.
	if _, err := e.c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := read(filepath.Join(e.home, "setup-ran.txt")); got != "hi there\n" {
		t.Fatalf("setup reran: %q", got)
	}
	if n := strings.Count(read(filepath.Join(e.home, ".ssh/authorized_keys")), "Key1"); n != 1 {
		t.Fatalf("keys duplicated: %d", n)
	}
	// New generation, failing non-blocking script.
	cfg.Generation, cfg.SetupBlocking, cfg.Repos = 2, false, nil
	cfg.SetupScript = "echo boom; exit 1"
	if _, err := e.c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		h, _ = e.c.Health(ctx)
		if h.Setup != nil && h.Setup.State == "failed" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if h.Setup.State != "failed" || h.Ready["setup"] {
		t.Fatalf("want failed setup: %+v", h.Setup)
	}
	if !strings.Contains(read(h.Setup.LogPath), "boom") {
		t.Fatal("setup log")
	}

	// A restarted agent keeps the applied config.
	e2 := startEnv(t, e.cfg)
	h, _ = e2.c.Health(ctx)
	if h.ConfigGeneration != 2 {
		t.Fatalf("restart generation %d", h.ConfigGeneration)
	}
	r, _ = e2.c.Exec(ctx, api.CommandRequest{Command: "echo $GREETING"})
	if r.Stdout != "hi there\n" {
		t.Fatalf("env after restart %q", r.Stdout)
	}
}

func TestSSHKeysAndMisc(t *testing.T) {
	e := newEnv(t)
	ctx := ctxT(t)
	_ = os.WriteFile(filepath.Join(filepath.Dir(e.cfg.EtcShipDir), "ssh", "ssh_host_ed25519_key.pub"), []byte("ssh-ed25519 AAAAhost root@box\n"), 0o644)
	info, err := e.c.AddSSHKey(ctx, api.SSHKeyRequest{Key: "ssh-ed25519 AAAAuser me"})
	if err != nil || len(info.HostKeys) != 1 || info.HostKeys[0] != "ssh-ed25519 AAAAhost" {
		t.Fatalf("sshkeys: %+v %v", info, err)
	}
	if fi, _ := os.Stat(filepath.Join(e.home, ".ssh/authorized_keys")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("authorized_keys mode %v", fi.Mode())
	}
	if _, err := e.c.AddSSHKey(ctx, api.SSHKeyRequest{Key: "not a\nkey"}); agentclient.ErrorCode(err) != "invalid_key" {
		t.Fatalf("bad key: %v", err)
	}
	if err := e.c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.Metrics(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.Ports(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.PS(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.c.DesktopInput(ctx, agentapi.InputAction{Type: "dance"}); agentclient.ErrorCode(err) != "invalid_action" {
		t.Fatalf("input validation: %v", err)
	}
	resp, err := http.Get(e.ts.URL + "/v1/nope")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated unknown route: %v %v", resp.StatusCode, err)
	}
}

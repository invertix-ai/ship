package guest_test

// Linux integration test: builds a linux binary of ship-agent, runs it as root inside a
// throwaway ubuntu:24.04 container with a real "user" account (uid 1000) and drives it
// with agentclient over TCP. Run with:
//
//	SHIP_AGENT_IT=1 go test -run TestLinuxIntegration -v ./internal/guest/

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/internal/agentclient"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func dockerOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestLinuxIntegration(t *testing.T) {
	if os.Getenv("SHIP_AGENT_IT") == "" {
		t.Skip("set SHIP_AGENT_IT=1 to run (needs docker)")
	}
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "ship-agent"), "../../cmd/ship-agent")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	const tok = "it-token"
	// The agent runs in a restart loop so the test can kill it and see the restart path.
	script := `set -e
userdel -r ubuntu >/dev/null 2>&1 || true
useradd -m -u 1000 -s /bin/bash user
mkdir -p /etc/ssh && echo "ssh-ed25519 AAAAhostkey root@it" > /etc/ssh/ssh_host_ed25519_key.pub
while true; do /agent/ship-agent serve --listen tcp >>/var/log/ship-agent.log 2>&1 || true; sleep 0.3; done`
	id := dockerOut(t, "run", "-d", "--rm", "--privileged", "-p", "127.0.0.1::7070", "-v", bin+":/agent:ro",
		"-e", "SHIP_AGENT_TOKEN="+tok, "ubuntu:24.04", "bash", "-c", script)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
	addr := strings.Split(dockerOut(t, "port", id, "7070/tcp"), "\n")[0]
	c := agentclient.NewTCP(addr, tok)
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h, err := c.WaitReady(ctx, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("agent not ready: %v\n%s", err, dockerOut(t, "logs", id))
	}
	t.Logf("health: version=%s boot=%s ready=%v", h.Version, h.BootID, h.Ready)
	if h.BootID == "" || h.Uptime <= 0 {
		t.Fatalf("health from /proc: %+v", h)
	}

	run := func(req api.CommandRequest) *api.CommandResult {
		t.Helper()
		r, err := c.Exec(ctx, req)
		if err != nil {
			t.Fatalf("exec %q: %v", req.Command, err)
		}
		return r
	}
	// Default user, home and login environment.
	if r := run(api.CommandRequest{Command: "echo $(whoami) $(id -u) $HOME $(pwd) $USER"}); r.Stdout != "user 1000 /home/user /home/user user\n" {
		t.Fatalf("as user: %q %q", r.Stdout, r.Stderr)
	}
	if r := run(api.CommandRequest{Command: "whoami; echo $HOME", User: "root"}); r.Stdout != "root\n/root\n" {
		t.Fatalf("as root: %q", r.Stdout)
	}
	if r := run(api.CommandRequest{Command: "id -nG"}); !strings.Contains(r.Stdout, "user") {
		t.Fatalf("groups: %q", r.Stdout)
	}

	// Configure: env reaches login shells via profile.d, files get owners, setup runs as user.
	_, err = c.Configure(ctx, agentapi.Config{
		Generation: 1, SandboxID: "sb_it", Hostname: "sb-it",
		Env:   map[string]string{"SHIP_TEST": "from config"},
		Files: []agentapi.GuestFile{{Path: "~/.secret", Content: base64.StdEncoding.EncodeToString([]byte("s3cr3t")), Mode: "0600"}, {Path: "/etc/ship/rootfile", Content: base64.StdEncoding.EncodeToString([]byte("r")), Owner: "root"}},
		Hosts: map[string]string{"ship.internal": "10.88.0.1"}, SetupScript: "whoami > ~/setup-user.txt", RunSetup: true, SetupBlocking: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := run(api.CommandRequest{Command: "echo $SHIP_TEST; stat -c '%U %a' ~/.secret /etc/ship/rootfile; cat ~/setup-user.txt; hostname; grep ship.internal /etc/hosts"}); r.Stdout != "from config\nuser 600\nroot 644\nuser\nsb-it\n10.88.0.1 ship.internal\n" {
		t.Fatalf("configure effects: %q %q", r.Stdout, r.Stderr)
	}
	if r := run(api.CommandRequest{Command: "bash -lc 'echo $SHIP_TEST'", Env: map[string]string{}}); r.Stdout != "from config\n" {
		t.Fatalf("profile.d: %q", r.Stdout)
	}

	// Files written through the API in home belong to the user.
	if _, err := c.WriteFile(ctx, api.WriteFileRequest{Path: "proj/new/file.txt", Content: "x"}); err != nil {
		t.Fatal(err)
	}
	if r := run(api.CommandRequest{Command: "stat -c %U proj proj/new proj/new/file.txt"}); r.Stdout != "user\nuser\nuser\n" {
		t.Fatalf("file owners: %q", r.Stdout)
	}
	if _, err := c.AddSSHKey(ctx, api.SSHKeyRequest{Key: "ssh-ed25519 AAAAuserkey me"}); err != nil {
		t.Fatal(err)
	}
	if r := run(api.CommandRequest{Command: "stat -c '%U %a' ~/.ssh ~/.ssh/authorized_keys"}); r.Stdout != "user 700\nuser 600\n" {
		t.Fatalf("ssh perms: %q", r.Stdout)
	}
	keys, _ := c.SSHKeys(ctx)
	if len(keys.HostKeys) != 1 {
		t.Fatalf("host keys %+v", keys)
	}

	// Timeout kills the group, ps maps descendants to the command id.
	if r := run(api.CommandRequest{Command: "sleep 30", TimeoutSeconds: 1}); !r.TimedOut {
		t.Fatalf("timeout: %+v", r)
	}
	d, err := c.ExecDetached(ctx, api.CommandRequest{Command: "bash -c 'sleep 300' & echo started; wait"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	ps, err := c.PS(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mapped := 0
	for _, p := range ps.Processes {
		if p.CommandID != nil && *p.CommandID == d.CommandID {
			mapped++
			if p.User != "user" {
				t.Errorf("ps user %q", p.User)
			}
		}
	}
	if mapped < 2 {
		t.Fatalf("ps mapped %d processes to %s", mapped, d.CommandID)
	}

	ports, _ := c.Ports(ctx)
	found := false
	for _, p := range ports.Ports {
		if p.Port == 7070 && p.Process == "ship-agent" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ports: %+v", ports.Ports)
	}
	m, _ := c.Metrics(ctx)
	if m.MemTotalMB <= 0 || m.Processes == 0 || m.DiskTotalGB <= 0 {
		t.Fatalf("metrics %+v", m)
	}

	// Forward to the agent's own port and speak HTTP through the bridge.
	conn, err := c.Forward(ctx, "", 7070)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /v1/health HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", tok)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("forwarded http: %v %v", resp, err)
	}
	conn.Close()

	// PTY as the user.
	p, err := c.PTY(ctx, agentclient.PTYOptions{Cmd: "whoami; tty; exit 3"})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(p)
	if code, _ := p.ExitCode(); code != 3 || !strings.Contains(string(out), "user") || !strings.Contains(string(out), "/dev/pts/") {
		t.Fatalf("pty: %d %q", code, out)
	}

	// Restart the agent: the detached command keeps running and is adopted; a command whose
	// process died while the agent was down becomes lost.
	d2, _ := c.ExecDetached(ctx, api.CommandRequest{Command: "sleep 2"})
	dockerOut(t, "exec", id, "pkill", "-f", "ship-agent serve")
	time.Sleep(2500 * time.Millisecond)
	if _, err := c.WaitReady(ctx, 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	rec, err := c.HistoryGet(ctx, d.CommandID)
	if err != nil || rec.Command.Status != "running" {
		t.Fatalf("adopted after restart: %+v %v", rec, err)
	}
	rec, _ = c.HistoryGet(ctx, d2.CommandID)
	if rec.Command.Status != "lost" {
		t.Fatalf("want lost, got %+v", rec.Command)
	}
	stopped, err := c.Kill(ctx, d.PID)
	if err != nil || stopped.Running {
		t.Fatalf("kill adopted: %+v %v", stopped, err)
	}
	if stopped.Command.Status != "killed" {
		t.Fatalf("status after kill: %s", stopped.Command.Status)
	}
}

// TestLinuxDesktop installs Xvfb, xdotool, x11-apps (xwd), x11vnc and websockify in a
// container (no systemd units, so the agent starts them directly) and checks desktop
// start, input and screenshots. Run with SHIP_AGENT_IT_DESKTOP=1 (downloads packages).
func TestLinuxDesktop(t *testing.T) {
	if os.Getenv("SHIP_AGENT_IT_DESKTOP") == "" {
		t.Skip("set SHIP_AGENT_IT_DESKTOP=1 to run (needs docker and network)")
	}
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "ship-agent"), "../../cmd/ship-agent")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	const tok = "it-token"
	script := `set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null && apt-get install -y -qq --no-install-recommends xvfb xdotool x11-apps x11vnc websockify xterm >/dev/null
userdel -r ubuntu >/dev/null 2>&1 || true
useradd -m -u 1000 -s /bin/bash user
exec /agent/ship-agent serve --listen tcp`
	id := dockerOut(t, "run", "-d", "--rm", "-p", "127.0.0.1::7070", "-v", bin+":/agent:ro",
		"-e", "SHIP_AGENT_TOKEN="+tok, "ubuntu:24.04", "bash", "-c", script)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
	addr := strings.Split(dockerOut(t, "port", id, "7070/tcp"), "\n")[0]
	c := agentclient.NewTCP(addr, tok)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	if _, err := c.WaitReady(ctx, time.Second); err != nil {
		t.Fatalf("agent not ready: %v\n%s", err, dockerOut(t, "logs", id))
	}
	info, err := c.DesktopStart(ctx, api.DesktopRequest{Width: 1024, Height: 768})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("desktop: %+v", info)
	if !info.Ready || info.Width != 1024 || info.Display != ":1" {
		t.Fatalf("desktop not ready: %+v", info)
	}
	if _, err := c.ExecDetached(ctx, api.CommandRequest{Command: "DISPLAY=:1 xterm -geometry 80x24+10+10"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if err := c.DesktopInput(ctx, agentapi.InputAction{Type: "click", X: 100, Y: 100}, agentapi.InputAction{Type: "type", Text: "echo hi"}, agentapi.InputAction{Type: "key", Text: "Return"}); err != nil {
		t.Fatal(err)
	}
	png, err := c.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(png) < 1000 || string(png[1:4]) != "PNG" {
		t.Fatalf("screenshot: %d bytes", len(png))
	}
	if r, _ := c.Exec(ctx, api.CommandRequest{Command: "DISPLAY=:1 xdotool getmouselocation"}); !strings.Contains(r.Stdout, "x:100 y:100") {
		t.Fatalf("mouse: %q %q", r.Stdout, r.Stderr)
	}
	h, _ := c.Health(ctx)
	if !h.Ready["desktop"] {
		t.Fatalf("health desktop: %+v", h.Ready)
	}
}

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// TestClientsEndToEnd drives a real sandbox through the clients: the PTY WebSocket, a real
// ssh client through `ship ssh-proxy`, the ship CLI, `ship mcp` over stdio, and the Python
// and TypeScript SDKs (skipped when their runtimes are missing).
//
//	SHIP_E2E_SHIP     prebuilt ship CLI (default: go build ./cmd/ship)
//	SHIP_E2E_PYTHON   python command with httpx available (default "python3" when it can
//	                  import httpx), e.g. "uv run --with httpx python"
//	SHIP_E2E_TS_SDK   built ESM entry of the TS SDK (dist/esm/index.js); needs node
//
// Run it from the repository root (the SDK scripts live in test/e2e/testdata).
func TestClientsEndToEnd(t *testing.T) {
	s := startShipd(t)
	ship := cliBinary(t)
	fake := envOr("SHIP_E2E_DRIVER", "docker") == "fake"
	cfgDir := t.TempDir()
	cli := func(t *testing.T, stdin string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(ship, args...)
		cmd.Env = append(os.Environ(), "SHIP_CONFIG_DIR="+cfgDir, "SHIP_API_URL="+s.base, "SHIP_API_KEY=")
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	done := s.step("cli login")
	if out, err := cli(t, s.key+"\n", "login", "--key-stdin", "--json"); err != nil || !strings.Contains(out, `"logged_in"`) {
		t.Fatalf("login: %v %s", err, out)
	}
	done()

	var cr api.SandboxResponse
	s.json("POST", "/sandboxes?wait=1", api.CreateSandboxRequest{Name: "clients"}, 201, &cr)
	sb := cr.Sandbox
	s.sbIDs = append(s.sbIDs, sb.ID)
	if sb.State != api.StateReady {
		t.Fatalf("not ready %+v", sb)
	}

	t.Run("pty", func(t *testing.T) {
		if fake {
			t.Skip("needs a real shell")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		u := strings.Replace(s.base, "http", "ws", 1) + api.BasePath + "/sandboxes/" + sb.ID + "/pty?cols=100&rows=30&access_token=" + s.key
		ws, _, err := websocket.Dial(ctx, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		ws.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":120,"rows":40}`))
		ws.Write(ctx, websocket.MessageBinary, []byte("echo pty-$((6*7)); stty size\r"))
		var screen strings.Builder
		for !strings.Contains(screen.String(), "pty-42") || !strings.Contains(screen.String(), "40 120") {
			typ, b, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("pty read: %v; screen so far %q", err, screen.String())
			}
			if typ == websocket.MessageBinary {
				screen.Write(b)
			}
		}
		ws.Write(ctx, websocket.MessageBinary, []byte("exit 7\r"))
		for {
			typ, b, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("no exit message: %v", err)
			}
			if typ == websocket.MessageText {
				var m struct {
					Type     string `json:"type"`
					ExitCode *int   `json:"exitCode"`
				}
				json.Unmarshal(b, &m)
				if m.Type != "exit" || m.ExitCode == nil || *m.ExitCode != 7 {
					t.Fatalf("exit message %s", b)
				}
				break
			}
		}
	})

	t.Run("ssh", func(t *testing.T) {
		if fake {
			t.Skip("needs sshd")
		}
		if _, err := exec.LookPath("ssh"); err != nil {
			t.Skip("no ssh client")
		}
		dir := t.TempDir()
		key := filepath.Join(dir, "id_ed25519")
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v %s", err, out)
		}
		pub, _ := os.ReadFile(key + ".pub")
		var kr api.SSHKeyResponse
		s.json("POST", "/sandboxes/"+sb.ID+"/sshkey", api.SSHKeyRequest{Key: string(pub)}, 200, &kr)
		if kr.HostKey == "" || !strings.HasPrefix(kr.TunnelURL, "ws") {
			t.Fatalf("sshkey %+v", kr)
		}
		proxy := fmt.Sprintf("env SHIP_CONFIG_DIR=%s %s --api-url %s ssh-proxy %s", cfgDir, ship, s.base, sb.ID)
		cmd := exec.Command("ssh", "-F", "/dev/null", "-i", key, "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null", "-o", "ConnectTimeout=30", "-o", "ProxyCommand="+proxy,
			kr.SSHUser+"@"+sb.ID, "echo ssh-$((6*7)) $(whoami)")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "ssh-42 "+kr.SSHUser) {
			t.Fatalf("ssh through ship ssh-proxy: %v\n%s", err, out)
		}
		// The CLI's own ssh wrapper (adds its key, then the same proxy).
		out2, err := cli(t, "", "ssh", sb.ID, "--", "echo", "ship-ssh-ok")
		if err != nil || !strings.Contains(out2, "ship-ssh-ok") {
			t.Errorf("ship ssh: %v\n%s", err, out2)
		}
	})

	t.Run("cli", func(t *testing.T) {
		out, err := cli(t, "", "new", "--json", "--name", "cli-made", "--label", "via=cli")
		if err != nil {
			t.Fatalf("new: %v %s", err, out)
		}
		id := ""
		for _, line := range strings.Split(out, "\n") {
			var ev struct{ Event, ID string }
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Event == "ready" {
				id = ev.ID
			}
		}
		if id == "" {
			t.Fatalf("no ready event: %s", out)
		}
		s.sbIDs = append(s.sbIDs, id)
		if out, err := cli(t, "", "exec", id, "--json", "echo cli-ok"); err != nil || !strings.Contains(out, `cli-ok\n`) {
			t.Fatalf("exec: %v %s", err, out)
		}
		out, err = cli(t, "", "exec", id, "exit 3")
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
			t.Fatalf("exec exit code: %v %s", err, out)
		}
		local := filepath.Join(t.TempDir(), "up.txt")
		os.WriteFile(local, []byte("scp payload\n"), 0o644)
		if out, err := cli(t, "", "scp", local, id+":/home/user/up.txt"); err != nil {
			t.Fatalf("scp up: %v %s", err, out)
		}
		back := filepath.Join(t.TempDir(), "down.txt")
		if out, err := cli(t, "", "scp", id+":/home/user/up.txt", back); err != nil {
			t.Fatalf("scp down: %v %s", err, out)
		}
		if b, _ := os.ReadFile(back); string(b) != "scp payload\n" {
			t.Fatalf("scp round trip %q", b)
		}
		out, err = cli(t, "", "host", id, "8000", "--json")
		if err != nil || !strings.Contains(out, "_token=") {
			t.Fatalf("host: %v %s", err, out)
		}
		out, err = cli(t, "", "snapshot", id, "cli-snap", "--json")
		if err != nil {
			t.Fatalf("snapshot: %v %s", err, out)
		}
		out, err = cli(t, "", "fork", id, "--json", "--name", "cli-fork")
		if err != nil {
			t.Fatalf("fork: %v %s", err, out)
		}
		fork := ""
		for _, line := range strings.Split(out, "\n") {
			var ev struct{ Event, ID string }
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Event == "ready" && ev.ID != id {
				fork = ev.ID
			}
		}
		if fork == "" {
			t.Fatalf("no fork ready event: %s", out)
		}
		s.sbIDs = append(s.sbIDs, fork)
		if out, err := cli(t, "", "exec", fork, "cat /home/user/up.txt"); err != nil || !strings.Contains(out, "scp payload") {
			t.Fatalf("file in fork: %v %s", err, out)
		}
		if out, err := cli(t, "", "list", "--json"); err != nil || !strings.Contains(out, "cli-made") {
			t.Fatalf("list: %v %s", err, out)
		}
		if out, err := cli(t, "", "delete", fork, id, "--yes", "--json"); err != nil {
			t.Fatalf("delete: %v %s", err, out)
		}
		if out, err := cli(t, "", "snapshot", "rm", "cli-snap"); err != nil {
			// The save may still be finishing; the shipd cleanup removes sandboxes anyway.
			t.Logf("snapshot rm: %v %s", err, out)
		}
	})

	t.Run("mcp", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, ship, "mcp")
		cmd.Env = append(os.Environ(), "SHIP_CONFIG_DIR="+cfgDir, "SHIP_API_URL="+s.base, "SHIP_API_KEY=")
		stdin, _ := cmd.StdinPipe()
		stdout, _ := cmd.StdoutPipe()
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { stdin.Close(); cmd.Wait() }()
		rd := bufio.NewReader(stdout)
		id := 0
		call := func(method string, params any) map[string]any {
			t.Helper()
			id++
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
			stdin.Write(append(b, '\n'))
			for {
				line, err := rd.ReadBytes('\n')
				if err != nil {
					t.Fatalf("mcp %s: %v", method, err)
				}
				var msg map[string]any
				if json.Unmarshal(line, &msg) != nil {
					continue
				}
				if v, ok := msg["id"].(float64); ok && int(v) == id {
					if e, ok := msg["error"]; ok {
						t.Fatalf("mcp %s error: %v", method, e)
					}
					res, _ := msg["result"].(map[string]any)
					return res
				}
			}
		}
		call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "ship-e2e", "version": "1"}})
		n, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
		stdin.Write(append(n, '\n'))
		tools := call("tools/list", map[string]any{})
		names := map[string]bool{}
		list, _ := tools["tools"].([]any)
		for _, x := range list {
			if m, ok := x.(map[string]any); ok {
				names[fmt.Sprint(m["name"])] = true
			}
		}
		for _, want := range []string{"sandbox_list", "exec", "sandbox_create"} {
			if !names[want] {
				t.Fatalf("tool %s missing (have %d tools)", want, len(names))
			}
		}
		text := func(res map[string]any) string {
			b, _ := json.Marshal(res)
			return string(b)
		}
		lst := call("tools/call", map[string]any{"name": "sandbox_list", "arguments": map[string]any{}})
		if lst["isError"] == true || !strings.Contains(text(lst), sb.ID) {
			t.Fatalf("sandbox_list: %s", text(lst))
		}
		ex := call("tools/call", map[string]any{"name": "exec", "arguments": map[string]any{"id": sb.ID, "command": "echo mcp-ok"}})
		if ex["isError"] == true || !strings.Contains(text(ex), "mcp-ok") {
			t.Fatalf("exec: %s", text(ex))
		}
	})

	t.Run("python-sdk", func(t *testing.T) {
		py := os.Getenv("SHIP_E2E_PYTHON")
		if py == "" {
			if exec.Command("python3", "-c", "import httpx").Run() != nil {
				t.Skip("python3 with httpx not available (set SHIP_E2E_PYTHON)")
			}
			py = "python3"
		}
		root := repoRoot(t)
		f := strings.Fields(py)
		cmd := exec.Command(f[0], append(f[1:], filepath.Join(root, "test/e2e/testdata/sdk_smoke.py"))...)
		cmd.Env = append(os.Environ(), "SHIP_API_URL="+s.base, "SHIP_API_KEY="+s.key, "PYTHONPATH="+filepath.Join(root, "sdk/python/src"))
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "PY-SDK-OK") {
			t.Fatalf("python sdk: %v\n%s", err, out)
		}
	})

	t.Run("ts-sdk", func(t *testing.T) {
		entry := os.Getenv("SHIP_E2E_TS_SDK")
		if _, err := exec.LookPath("node"); err != nil || entry == "" {
			t.Skip("node or SHIP_E2E_TS_SDK not available")
		}
		cmd := exec.Command("node", filepath.Join(repoRoot(t), "test/e2e/testdata/sdk_smoke.mjs"), entry)
		cmd.Env = append(os.Environ(), "SHIP_API_URL="+s.base, "SHIP_API_KEY="+s.key)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "TS-SDK-OK") {
			t.Fatalf("ts sdk: %v\n%s", err, out)
		}
	})
}

func cliBinary(t *testing.T) string {
	if b := os.Getenv("SHIP_E2E_SHIP"); b != "" {
		return b
	}
	bin := filepath.Join(t.TempDir(), "ship")
	build := exec.Command("go", "build", "-o", bin, "./cmd/ship")
	build.Dir = repoRoot(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build ship: %v\n%s", err, out)
	}
	return bin
}

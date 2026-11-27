// Package e2e runs shipd as a subprocess against a real driver (docker by default) and walks
// a sandbox through its whole life over the public API.
//
//	SHIP_E2E=1 go test ./test/e2e/ -v -timeout 20m
//
// Env:
//
//	SHIP_E2E_DRIVER           docker (default) | cloudhypervisor
//	SHIP_E2E_IMAGE            sandbox image (ship-sandbox:slim)
//	SHIP_E2E_SHIPD            prebuilt shipd binary (default: go build ./cmd/shipd)
//	SHIP_E2E_SANDBOX_API_URL  API base as seen from inside sandboxes (default
//	                          http://host.docker.internal:<port> on macOS, http://172.17.0.1:<port> on Linux)
//	SHIP_E2E_AGENT_HOST_IP    docker driver agentHostIP (default 127.0.0.1)
//	SHIP_E2E_DRIVER_OPTIONS   YAML file merged into driverOptions (cloudhypervisor paths)
//	SHIP_E2E_BASE_IMAGE       base image name (Source.Image) when not ubuntu-24.04
//	SHIP_E2E_SMALL=1          1 vCPU / 1 GiB / 10 GB machines (small dev VMs)
//	SHIP_E2E_KEEP=1           keep the data dir and sandboxes for debugging
//
// DOCKER_HOST is honored (shipd and the docker CLI inherit the environment). The agent port
// is dialed at the published host address, so run the test on the docker host itself, e.g.
// inside the Lima VM:
//
//	GOOS=linux go build -o /tmp/shipd-linux ./cmd/shipd
//	GOOS=linux go test -c -o /tmp/e2e-linux ./test/e2e
//	limactl shell shipdev -- env SHIP_E2E=1 SHIP_E2E_SHIPD=/tmp/shipd-linux /tmp/e2e-linux -test.v -test.timeout 30m
//
// cloudhypervisor in shipdev (root; options file with binary, stateDir, zfsDataset,
// defaultImage, network.pool/dnsPort; network.apiPort is set by the test):
//
//	sudo env SHIP_E2E=1 SHIP_E2E_DRIVER=cloudhypervisor SHIP_E2E_SHIPD=/tmp/shipd \
//	  SHIP_E2E_DRIVER_OPTIONS=/tmp/ch-e2e.yaml SHIP_E2E_BASE_IMAGE=ubuntu-24.04-min SHIP_E2E_SMALL=1 \
//	  /tmp/e2e -test.v -test.timeout 25m
//
// VM disks grow the Lima disk image on the host; run `sudo zpool trim tank; sudo fstrim -av`
// in the VM afterwards to give the space back.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

type shipd struct {
	t     *testing.T
	base  string // http://127.0.0.1:port
	key   string
	cmd   *exec.Cmd
	dir   string
	log   *bytes.Buffer
	sbIDs []string
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func repoRoot(t *testing.T) string {
	wd, _ := os.Getwd()
	for d := wd; d != "/"; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
	}
	t.Fatal("go.mod not found")
	return ""
}

func startShipd(t *testing.T) *shipd {
	if os.Getenv("SHIP_E2E") != "1" {
		t.Skip("set SHIP_E2E=1 to run the end-to-end test")
	}
	driver := envOr("SHIP_E2E_DRIVER", "docker")
	image := envOr("SHIP_E2E_IMAGE", "ship-sandbox:slim")
	if driver == "docker" {
		if out, err := exec.Command("docker", "image", "inspect", image).CombinedOutput(); err != nil {
			t.Skipf("docker image %s not available: %s", image, strings.TrimSpace(string(out)))
		}
	}
	dir := t.TempDir()
	if os.Getenv("SHIP_E2E_KEEP") == "1" {
		dir, _ = os.MkdirTemp("", "ship-e2e-")
		t.Logf("data dir %s", dir)
	}
	bin := os.Getenv("SHIP_E2E_SHIPD")
	if bin == "" {
		bin = filepath.Join(dir, "shipd")
		build := exec.Command("go", "build", "-o", bin, "./cmd/shipd")
		build.Dir = repoRoot(t)
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build shipd: %v\n%s", err, out)
		}
	}
	port := freePort(t)
	listen := "127.0.0.1"
	sandboxAPI := fmt.Sprintf("http://host.docker.internal:%d", port)
	if goruntime.GOOS == "linux" {
		listen = "0.0.0.0"
		// docker: the bridge gateway; cloudhypervisor: the per-VM host address (ship.internal).
		sandboxAPI = fmt.Sprintf("http://172.17.0.1:%d", port)
		if driver == "cloudhypervisor" {
			sandboxAPI = fmt.Sprintf("http://ship.internal:%d", port)
		}
	}
	sandboxAPI = envOr("SHIP_E2E_SANDBOX_API_URL", sandboxAPI)
	cfg := map[string]any{
		"listen":        fmt.Sprintf("%s:%d", listen, port),
		"publicURL":     fmt.Sprintf("http://127.0.0.1:%d", port),
		"sandboxAPIURL": sandboxAPI,
		"hostDomain":    fmt.Sprintf("localhost:%d", port),
		"dataDir":       filepath.Join(dir, "data"),
		"driver":        driver,
		"defaults":      map[string]any{"readyTimeout": "5m", "keepWarm": "2m"},
	}
	opts := map[string]any{}
	if driver == "docker" {
		opts["agentHostIP"] = envOr("SHIP_E2E_AGENT_HOST_IP", "127.0.0.1")
		opts["images"] = map[string]any{"ubuntu-24.04": image}
	}
	// SHIP_E2E_DRIVER_OPTIONS: a YAML file merged into driverOptions (cloudhypervisor paths).
	if f := os.Getenv("SHIP_E2E_DRIVER_OPTIONS"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var extra map[string]any
		if err := yaml.Unmarshal(b, &extra); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for k, v := range extra {
			opts[k] = v
		}
	}
	if driver == "cloudhypervisor" {
		// The guest reaches shipd at its host address on network.apiPort.
		nw, _ := opts["network"].(map[string]any)
		if nw == nil {
			nw = map[string]any{}
		}
		nw["apiPort"] = port
		opts["network"] = nw
	}
	cfg["driverOptions"] = opts
	// SHIP_E2E_SMALL=1 shrinks machine sizes to fit a small dev VM.
	if os.Getenv("SHIP_E2E_SMALL") == "1" {
		small := map[string]any{"vcpu": 1, "memoryGB": 1, "diskGB": 10, "pricePerHour": 0.01}
		cfg["sizes"] = map[string]any{"small": small, "default": small, "large": small, "xlarge": small}
	}
	if img := os.Getenv("SHIP_E2E_BASE_IMAGE"); img != "" {
		cfg["defaults"].(map[string]any)["image"] = img
	}
	cfgBytes, _ := yaml.Marshal(cfg)
	cfgPath := filepath.Join(dir, "shipd.yaml")
	os.WriteFile(cfgPath, cfgBytes, 0o600)
	log := &bytes.Buffer{}
	cmd := exec.Command(bin, "serve", "--config", cfgPath, "--log-level", "debug")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &shipd{t: t, base: fmt.Sprintf("http://127.0.0.1:%d", port), cmd: cmd, dir: dir, log: log}
	t.Cleanup(func() {
		if os.Getenv("SHIP_E2E_KEEP") != "1" {
			s.cleanup()
		}
		cmd.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
		}
		if t.Failed() {
			t.Logf("shipd log:\n%s", tail(log.String(), 8000))
		}
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		if resp, err := http.Get(s.base + "/health"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("shipd did not start:\n%s", log.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	b, err := os.ReadFile(filepath.Join(dir, "data", "admin-key"))
	if err != nil {
		t.Fatalf("admin key: %v\n%s", err, log.String())
	}
	s.key = strings.TrimSpace(string(b))
	return s
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func (s *shipd) do(method, path string, body any, hdr map[string]string) (int, []byte) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.base+api.BasePath+path, rd)
	req.Header.Set("Authorization", "Bearer "+s.key)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (s *shipd) json(method, path string, body any, want int, out any) {
	s.t.Helper()
	st, b := s.do(method, path, body, nil)
	if st != want {
		s.t.Fatalf("%s %s: status %d (want %d): %s", method, path, st, want, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			s.t.Fatalf("decode: %v: %s", err, b)
		}
	}
}

func (s *shipd) run(id, cmd string) api.CommandResult {
	s.t.Helper()
	var r api.CommandResult
	s.json("POST", "/sandboxes/"+id+"/commands", api.CommandRequest{Command: cmd, TimeoutSeconds: 120}, 200, &r)
	return r
}

func (s *shipd) step(name string) func() {
	start := time.Now()
	s.t.Logf("step: %s", name)
	return func() { s.t.Logf("  ok: %s (%s)", name, time.Since(start).Round(time.Millisecond)) }
}

func TestSandboxEndToEnd(t *testing.T) {
	s := startShipd(t)

	done := s.step("create sandbox")
	var cr api.SandboxResponse
	ttl := 1800
	s.json("POST", "/sandboxes?wait=1", api.CreateSandboxRequest{Name: "e2e", TTLSeconds: &ttl, Env: map[string]string{"E2E_VAR": "yes"}}, 201, &cr)
	sb := cr.Sandbox
	s.sbIDs = append(s.sbIDs, sb.ID)
	if sb.State != api.StateReady {
		t.Fatalf("not ready: %+v", sb)
	}
	done()

	done = s.step("sync commands")
	if r := s.run(sb.ID, "echo hello && uname -s"); r.Stdout != "hello\nLinux\n" || *r.ExitCode != 0 {
		t.Fatalf("sync: %+v", r)
	}
	if r := s.run(sb.ID, "echo $E2E_VAR $SHIP_SANDBOX_ID"); strings.TrimSpace(r.Stdout) != "yes "+sb.ID {
		t.Fatalf("env: %q", r.Stdout)
	}
	if r := s.run(sb.ID, "exit 3"); *r.ExitCode != 3 {
		t.Fatalf("exit code: %+v", r)
	}
	done()

	done = s.step("streamed command")
	st, b := s.do("POST", "/sandboxes/"+sb.ID+"/commands", api.CommandRequest{Command: "for i in 1 2 3; do echo line$i; sleep 0.2; done", Stream: true}, nil)
	var out strings.Builder
	exitSeen := false
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var ev api.CommandStreamEvent
		json.Unmarshal([]byte(line), &ev)
		if ev.Type == "stdout" {
			out.WriteString(ev.Data)
		}
		if ev.Type == "exit" && ev.ExitCode != nil && *ev.ExitCode == 0 {
			exitSeen = true
		}
	}
	if st != 200 || out.String() != "line1\nline2\nline3\n" || !exitSeen {
		t.Fatalf("stream %d %q %s", st, out.String(), b)
	}
	done()

	done = s.step("detached command + attach")
	var det api.DetachedCommand
	s.json("POST", "/sandboxes/"+sb.ID+"/commands", api.CommandRequest{Command: "sleep 1; echo finished", Detached: true}, 200, &det)
	st, b = s.do("GET", fmt.Sprintf("/sandboxes/%s/commands/%d/stream", sb.ID, det.ProcessID), nil, nil)
	if st != 200 || !strings.Contains(string(b), "finished") || !strings.Contains(string(b), `"type":"exit"`) {
		t.Fatalf("attach %d %s", st, b)
	}
	var cs api.CommandStatus
	s.json("GET", fmt.Sprintf("/sandboxes/%s/commands/%d", sb.ID, det.ProcessID), nil, 200, &cs)
	if cs.Running || cs.ExitCode == nil || *cs.ExitCode != 0 {
		t.Fatalf("status %+v", cs)
	}
	done()

	done = s.step("files")
	s.json("PUT", "/sandboxes/"+sb.ID+"/files", api.WriteFileRequest{Path: "/home/user/site/index.html", Content: "<h1>hello from ship</h1>"}, 200, nil)
	var fc api.FileContent
	s.json("GET", "/sandboxes/"+sb.ID+"/files?path=/home/user/site/index.html", nil, 200, &fc)
	if fc.Content != "<h1>hello from ship</h1>" {
		t.Fatalf("read back %+v", fc)
	}
	var fl api.FileList
	s.json("GET", "/sandboxes/"+sb.ID+"/files/list?path=/home/user/site", nil, 200, &fl)
	if len(fl.Files) != 1 || fl.Files[0].Name != "index.html" {
		t.Fatalf("list %+v", fl)
	}
	done()

	done = s.step("public URL through the edge")
	s.json("POST", "/sandboxes/"+sb.ID+"/commands", api.CommandRequest{Command: "cd /home/user/site && python3 -m http.server 8000 --bind 127.0.0.1", Detached: true}, 200, nil)
	var hr api.HostResponse
	s.json("POST", "/sandboxes/"+sb.ID+"/host", api.HostRequest{Port: 8000}, 200, &hr)
	u, _ := url.Parse(hr.URL)
	noRedirect := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(rawQuery string, cookie string) (*http.Response, string) {
		req, _ := http.NewRequest("GET", s.base+"/?"+rawQuery, nil)
		req.Host = u.Host
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	if resp, _ := get("", ""); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated edge request: %d", resp.StatusCode)
	}
	resp, _ := get(u.RawQuery, "")
	if resp.StatusCode != 302 {
		t.Fatalf("token redirect: %d", resp.StatusCode)
	}
	cookie := ""
	for _, c := range resp.Cookies() {
		cookie = c.Name + "=" + c.Value
	}
	var body string
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, body = get("", cookie)
		if resp.StatusCode == 200 || time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if resp.StatusCode != 200 || !strings.Contains(body, "hello from ship") {
		t.Fatalf("edge %d %s", resp.StatusCode, body)
	}
	done()

	done = s.step("stop")
	var lr api.LifecycleResponse
	s.json("POST", "/sandboxes/"+sb.ID+"/stop?wait=1", nil, 200, &lr)
	if lr.Sandbox.State != api.StateArchived {
		t.Fatalf("stop %+v", lr.Sandbox)
	}
	var hist api.CommandHistoryResponse
	s.json("GET", "/sandboxes/"+sb.ID+"/command-history", nil, 200, &hist)
	if len(hist.Commands) < 4 {
		t.Fatalf("history while stopped: %d records", len(hist.Commands))
	}
	done()

	done = s.step("resume")
	s.json("POST", "/sandboxes/"+sb.ID+"/resume?wait=1", nil, 200, &lr)
	if lr.Sandbox.State != api.StateReady {
		t.Fatalf("resume %+v", lr.Sandbox)
	}
	if r := s.run(sb.ID, "cat /home/user/site/index.html"); r.Stdout != "<h1>hello from ship</h1>" {
		t.Fatalf("file after resume %q", r.Stdout)
	}
	done()

	done = s.step("sandbox reaches the Ship API with its bound key")
	r := s.run(sb.ID, `python3 -c 'import os,urllib.request as u; q=u.Request(os.environ["SHIP_API_URL"]+"/sandboxes/"+os.environ["SHIP_SANDBOX_ID"], headers={"Authorization":"Bearer "+os.environ["SHIP_API_KEY"]}); print(u.urlopen(q, timeout=20).status)'`)
	if strings.TrimSpace(r.Stdout) != "200" {
		t.Fatalf("in-sandbox API call: %+v", r)
	}
	done()

	done = s.step("cold resume with another type (boot from the stop snapshot)")
	s.json("POST", "/sandboxes/"+sb.ID+"/resume", api.ResumeRequest{Type: "large"}, 409, nil) // running: stop first
	s.json("POST", "/sandboxes/"+sb.ID+"/stop?wait=1", nil, 200, &lr)
	s.json("POST", "/sandboxes/"+sb.ID+"/resume?wait=1", api.ResumeRequest{Type: "large"}, 200, &lr)
	if lr.Sandbox.State != api.StateReady || lr.Sandbox.Type != "large" {
		t.Fatalf("cold resume %+v", lr.Sandbox)
	}
	if r := s.run(sb.ID, "cat /home/user/site/index.html"); r.Stdout != "<h1>hello from ship</h1>" {
		t.Fatalf("file after cold resume %q", r.Stdout)
	}
	done()

	done = s.step("fork")
	s.json("POST", "/sandboxes/"+sb.ID+"/fork?wait=1", api.ForkRequest{Name: "e2e-fork"}, 201, &lr)
	fork := lr.Sandbox
	s.sbIDs = append(s.sbIDs, fork.ID)
	if fork.State != api.StateReady {
		t.Fatalf("fork %+v", fork)
	}
	if r := s.run(fork.ID, "cat /home/user/site/index.html"); r.Stdout != "<h1>hello from ship</h1>" {
		t.Fatalf("file in fork %q", r.Stdout)
	}
	done()

	done = s.step("saved snapshot + start from it")
	var sr api.SavedSnapshotResponse
	s.json("POST", "/saved-snapshots", api.SavedSnapshotRequest{SandboxID: sb.ID, Name: "e2e-golden"}, 202, &sr)
	deadline = time.Now().Add(5 * time.Minute)
	for sr.Snapshot.Status == "saving" && time.Now().Before(deadline) {
		time.Sleep(time.Second)
		s.json("GET", "/saved-snapshots/e2e-golden", nil, 200, &sr)
	}
	if sr.Snapshot.Status != "ready" {
		t.Fatalf("saved %+v", sr.Snapshot)
	}
	s.json("POST", "/sandboxes?wait=1", api.CreateSandboxRequest{From: "e2e-golden"}, 201, &cr)
	s.sbIDs = append(s.sbIDs, cr.Sandbox.ID)
	if cr.Sandbox.State != api.StateReady {
		t.Fatalf("from saved %+v", cr.Sandbox)
	}
	if r := s.run(cr.Sandbox.ID, "cat /home/user/site/index.html"); r.Stdout != "<h1>hello from ship</h1>" {
		t.Fatalf("file in sandbox from saved snapshot %q", r.Stdout)
	}
	done()

	done = s.step("events")
	st, b = s.do("GET", "/sandboxes/"+sb.ID+"/events?type=sandbox.*&limit=100", nil, nil)
	for _, want := range []string{"sandbox.ready", "sandbox.archived", "sandbox.resumed", "sandbox.forked"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("events missing %s: %s", want, b)
		}
	}
	done()

	done = s.step("delete")
	for _, id := range s.sbIDs {
		st, b = s.do("DELETE", "/sandboxes/"+id, nil, map[string]string{"X-Ship-Confirm-Delete": id})
		if st != 202 {
			t.Fatalf("delete %s: %d %s", id, st, b)
		}
		var dr api.DeletionResponse
		json.Unmarshal(b, &dr)
		deadline := time.Now().Add(2 * time.Minute)
		for {
			var op api.DeletionResponse
			s.json("GET", "/deletion-operations/"+dr.Operation.ID, nil, 200, &op)
			if op.Operation.Status == "completed" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("deletion stuck: %+v", op.Operation)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	s.sbIDs = nil
	s.json("DELETE", "/saved-snapshots/e2e-golden", nil, 200, nil)
	done()
}

// cleanup deletes every sandbox and saved snapshot of the test account (including ones the
// SDK and CLI scripts created) and waits until all deletion operations completed, so no VM,
// disk or snapshot outlives the test.
func (s *shipd) cleanup() {
	var list api.SandboxListResponse
	if st, b := s.do("GET", "/sandboxes?limit=200", nil, nil); st == 200 {
		json.Unmarshal(b, &list)
	}
	for _, sb := range list.Sandboxes {
		s.do("DELETE", "/sandboxes/"+sb.ID, nil, map[string]string{"X-Ship-Confirm-Delete": sb.ID})
	}
	var saved api.SavedSnapshotList
	if st, b := s.do("GET", "/saved-snapshots", nil, nil); st == 200 {
		json.Unmarshal(b, &saved)
	}
	for _, sv := range saved.Snapshots {
		s.do("DELETE", "/saved-snapshots/"+url.PathEscape(sv.Name), nil, nil)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		var dr api.DeletionResponse
		st, b := s.do("GET", "/deletion-operations", nil, nil)
		if st != 200 || json.Unmarshal(b, &dr) != nil || len(dr.Operations) == 0 {
			return
		}
		time.Sleep(time.Second)
	}
	s.t.Logf("cleanup: deletions still pending after 3 minutes")
}

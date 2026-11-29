package core_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/core/coretest"
	"github.com/invertix-ai/ship/pkg/api"
)

func create(t *testing.T, e *coretest.Env, req api.CreateSandboxRequest) string {
	t.Helper()
	res, err := e.Core.Create(context.Background(), e.Admin, req, false, true)
	if err != nil {
		t.Fatal(err)
	}
	sb := res.Sandboxes[0]
	if sb.State != api.StateReady {
		msg := ""
		if sb.Error != nil {
			msg = *sb.Error
		}
		t.Fatalf("state %s %s", sb.State, msg)
	}
	return sb.ID
}

func exec(t *testing.T, e *coretest.Env, id, cmd string) string {
	t.Helper()
	cl, err := e.Core.AgentClient(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	r, err := cl.Exec(context.Background(), api.CommandRequest{Command: cmd})
	if err != nil {
		t.Fatal(err)
	}
	return r.Stdout
}

func TestCreateConfiguresGuest(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	env, err := e.Core.CreateEnvironment(ctx, e.Admin, "dev")
	if err != nil {
		t.Fatal(err)
	}
	contents := "FOO=bar\nexport QUOTED=\"a b\\nc\"\n# comment\n"
	setup := "echo setup"
	if _, err := e.Core.UpdateEnvironment(ctx, e.Admin, env.ID, api.UpdateEnvironmentRequest{EnvContents: &contents, SetupScript: &setup,
		SecretFiles: []api.SecretFile{{Path: ".netrc", Contents: "machine x"}}}); err != nil {
		t.Fatal(err)
	}
	id := create(t, e, api.CreateSandboxRequest{Name: "one", Env: map[string]string{"REQ": "1"}})
	cfg := e.Driver.Agent(id).LastConfig()
	if cfg == nil {
		t.Fatal("no config pushed")
	}
	if cfg.Env["FOO"] != "bar" || cfg.Env["QUOTED"] != "a b\nc" || cfg.Env["REQ"] != "1" || cfg.Env["SHIP_SANDBOX_ID"] != id {
		t.Fatalf("env %v", cfg.Env)
	}
	if !strings.HasPrefix(cfg.Env["SHIP_API_KEY"], "ship_") || cfg.Env["SHIP_API_URL"] != "http://ship.test/api/v1" {
		t.Fatalf("ship vars %v", cfg.Env)
	}
	if cfg.SetupScript != "echo setup" || len(cfg.Files) != 1 || cfg.Files[0].Path != "/home/user/.netrc" {
		t.Fatalf("setup %q files %+v", cfg.SetupScript, cfg.Files)
	}
	// The bound key only works for its own sandbox.
	bound, err := e.Core.AuthenticateKey(ctx, cfg.Env["SHIP_API_KEY"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Core.SandboxFor(ctx, bound, id, core.ActSandboxExec); err != nil {
		t.Fatal(err)
	}
	other := create(t, e, api.CreateSandboxRequest{NoEnv: true})
	_, err = e.Core.SandboxFor(ctx, bound, other, core.ActSandboxRead)
	if ce := core.AsError(err); ce == nil || ce.Code != "sandbox_bound" {
		t.Fatalf("want sandbox_bound, got %v", err)
	}
	if _, err := e.Core.Create(ctx, bound, api.CreateSandboxRequest{}, false, false); core.AsError(err) == nil {
		t.Fatal("bound key created a sandbox")
	}
}

func TestStopResumeWarmAndCold(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	id := create(t, e, api.CreateSandboxRequest{})
	exec(t, e, id, "write /home/user/a.txt hello")
	if _, _, err := e.Core.Stop(ctx, e.Admin, id, false); err != nil {
		t.Fatal(err)
	}
	sb := e.WaitState(t, id, "archived")
	if sb.WarmUntil == nil || sb.SourceSnapshot == "" || sb.LastStop == nil || sb.LastStop.Status != "completed" {
		t.Fatalf("stop record %+v", sb)
	}
	if _, err := e.Core.AgentClient(ctx, id); core.AsError(err) == nil || core.AsError(err).Code != "machine_not_running" {
		t.Fatalf("want machine_not_running, got %v", err)
	}
	// Warm resume: Unpause, no new Start.
	if _, err := e.Core.Resume(ctx, e.Admin, id, api.ResumeRequest{}, true); err != nil {
		t.Fatal(err)
	}
	e.WaitState(t, id, "ready")
	starts := 0
	unpaused := false
	for _, c := range e.Driver.CallLog() {
		if c == "Start "+id {
			starts++
		}
		if c == "Unpause "+id {
			unpaused = true
		}
	}
	if starts != 1 || !unpaused {
		t.Fatalf("warm resume calls %v", e.Driver.CallLog())
	}
	// Cold resume with another type: must stop first while running.
	if _, err := e.Core.Resume(ctx, e.Admin, id, api.ResumeRequest{Type: "large"}, false); core.AsError(err) == nil || core.AsError(err).Code != "sandbox_running_stop_first" {
		t.Fatalf("want sandbox_running_stop_first, got %v", err)
	}
	e.Core.Stop(ctx, e.Admin, id, false)
	e.WaitState(t, id, "archived")
	if _, err := e.Core.Resume(ctx, e.Admin, id, api.ResumeRequest{Type: "large"}, true); err != nil {
		t.Fatal(err)
	}
	sb = e.WaitState(t, id, "ready")
	if sb.Type != "large" {
		t.Fatal(sb.Type)
	}
	if got := exec(t, e, id, "cat /home/user/a.txt"); got != "hello" {
		t.Fatalf("file lost across resume: %q", got)
	}
	evs, _, _ := e.Core.Events(ctx, storeFilter(id))
	var types []string
	for _, ev := range evs {
		types = append(types, ev.Type)
	}
	joined := strings.Join(types, ",")
	if !strings.Contains(joined, "sandbox.ready,sandbox.archived,sandbox.resumed,sandbox.ready") {
		t.Fatalf("events %s", joined)
	}
}

func TestForkAndSavedSnapshotShare(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	id := create(t, e, api.CreateSandboxRequest{Name: "src"})
	exec(t, e, id, "write /home/user/f data1")
	forks, err := e.Core.Fork(ctx, e.Admin, id, api.ForkRequest{Count: 2}, false, true)
	if err != nil || len(forks) != 2 {
		t.Fatal(err)
	}
	for _, f := range forks {
		if f.State != api.StateReady || *f.ForkedFrom != id {
			t.Fatalf("fork %+v", f)
		}
		if got := exec(t, e, f.ID, "cat /home/user/f"); got != "data1" {
			t.Fatalf("fork content %q", got)
		}
	}
	sv, err := e.Core.SaveSnapshot(ctx, e.Admin, api.SavedSnapshotRequest{SandboxID: id, Name: "golden"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		s, _ := e.Core.GetSaved(ctx, e.Admin, "golden")
		if s.Status == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("saved snapshot status %s", s.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = sv
	_, code, err := e.Core.CreateShare(ctx, e.Admin, "golden")
	if err != nil || !strings.HasPrefix(code, "shc_") {
		t.Fatal(code, err)
	}
	// Another account starts from the share code.
	u, err := e.Core.CreateUser(ctx, core.CreateUserOptions{Login: "bob", Password: "password123"})
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := e.Core.AdminCreateKey(ctx, u.Login, "k", 0)
	bob, _ := e.Core.AuthenticateKey(ctx, secret)
	res, err := e.Core.Create(ctx, bob, api.CreateSandboxRequest{From: code}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	b := res.Sandboxes[0]
	if b.State != api.StateReady || b.FromSnapshot == nil || *b.FromSnapshot != "golden" {
		t.Fatalf("from share %+v", b)
	}
	cl, _ := e.Core.AgentClient(ctx, b.ID)
	r, _ := cl.Exec(ctx, api.CommandRequest{Command: "cat /home/user/f"})
	if r.Stdout != "data1" {
		t.Fatalf("share content %q", r.Stdout)
	}
	// Bob cannot see the source sandbox.
	if _, err := e.Core.SandboxFor(ctx, bob, id, core.ActSandboxRead); core.AsError(err) == nil || core.AsError(err).Status != 404 {
		t.Fatalf("cross-account access: %v", err)
	}
}

func TestLimitsAndFailFast(t *testing.T) {
	e := coretest.New(t, func(c *config.Config) {
		c.Plans["unlimited"] = config.Plan{Concurrency: 1, StartsPerMinute: 2}
	})
	ctx := context.Background()
	create(t, e, api.CreateSandboxRequest{})
	_, err := e.Core.Create(ctx, e.Admin, api.CreateSandboxRequest{}, false, false)
	ce := core.AsError(err)
	if ce == nil || ce.Status != 429 || ce.Code != "limit_reached" || ce.RetryAfter == 0 {
		t.Fatalf("want 429 limit_reached, got %v", err)
	}
	e2 := coretest.New(t)
	e2.Driver.TotalMemMB = 1024
	_, err = e2.Core.Create(ctx, e2.Admin, api.CreateSandboxRequest{FailFast: true}, false, false)
	if ce := core.AsError(err); ce == nil || ce.Status != 503 || ce.Code != "no_ready_machine" {
		t.Fatalf("want 503 no_ready_machine, got %v", err)
	}
}

func TestStartWindow(t *testing.T) {
	e := coretest.New(t, func(c *config.Config) {
		c.Plans["unlimited"] = config.Plan{StartsPerMinute: 2}
	})
	ctx := context.Background()
	create(t, e, api.CreateSandboxRequest{})
	create(t, e, api.CreateSandboxRequest{})
	_, err := e.Core.Create(ctx, e.Admin, api.CreateSandboxRequest{}, false, false)
	ce := core.AsError(err)
	if ce == nil || ce.Code != "rate_limited" || ce.RetryAfter < 1 || ce.RetryAfter > 60 {
		t.Fatalf("want rate_limited with retry, got %+v", ce)
	}
}

func TestDeleteAndUsage(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	id := create(t, e, api.CreateSandboxRequest{})
	time.Sleep(1100 * time.Millisecond)
	u, err := e.Core.SandboxUsage(ctx, e.Admin, id, time.Time{}, time.Time{})
	if err != nil || u.Seconds < 1 || !u.Running || u.Dollars <= 0 {
		t.Fatalf("usage %+v %v", u, err)
	}
	del, err := e.Core.Delete(ctx, e.Admin, id)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		d, _ := e.Core.GetDeletion(ctx, e.Admin, del.ID)
		if d.Status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deletion %+v", d)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := e.Core.SandboxFor(ctx, e.Admin, id, core.ActSandboxRead); core.AsError(err) == nil {
		t.Fatal("deleted sandbox still visible")
	}
	if e.Driver.Agent(id) != nil {
		t.Fatal("machine still exists")
	}
}

func TestStartFailureAndRecover(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	id := create(t, e, api.CreateSandboxRequest{})
	e.Driver.Destroy(ctx, id) // machine vanishes underneath
	if _, err := e.Core.Recover(ctx, e.Admin, id, true); err != nil {
		t.Fatal(err)
	}
	e.WaitState(t, id, "ready")
	e.Driver.FailStart = errFake
	res, err := e.Core.Create(ctx, e.Admin, api.CreateSandboxRequest{}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sandboxes[0].State != api.StateError {
		t.Fatalf("state %s", res.Sandboxes[0].State)
	}
}

func TestAutoStopTTL(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	ttl := 60
	id := create(t, e, api.CreateSandboxRequest{TTLSeconds: &ttl})
	sb, _ := e.Store.GetSandbox(ctx, id)
	if sb.ArchiveAfter == nil || time.Until(*sb.ArchiveAfter) > 61*time.Second {
		t.Fatalf("archiveAfter %v", sb.ArchiveAfter)
	}
	noStop := true
	sb, err := e.Core.Update(ctx, e.Admin, id, api.UpdateSandboxRequest{NoAutoStop: &noStop})
	if err != nil || sb.ArchiveAfter != nil || sb.TTLSeconds != nil {
		t.Fatalf("noAutoStop %+v %v", sb, err)
	}
	id2 := create(t, e, api.CreateSandboxRequest{})
	sb2, _ := e.Store.GetSandbox(ctx, id2)
	past := time.Now().Add(-time.Second)
	sb2.ArchiveAfter = &past
	e.Store.UpdateSandbox(ctx, sb2)
	e.Core.RunReconcile(ctx)
	e.WaitState(t, id2, "archived")
}

func TestStoppedHistoryFromSnapshot(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	id := create(t, e, api.CreateSandboxRequest{})
	cl, _ := e.Core.AgentClient(ctx, id)
	rec := `{"commandId":"cmd_pty","command":"vim","mode":"process","status":"running","startedAt":"` + time.Now().UTC().Format(time.RFC3339) + `"}`
	if _, err := cl.WriteFile(ctx, api.WriteFileRequest{Path: core.GuestHistoryDir + "/cmd_pty.json", Content: rec}); err != nil {
		t.Fatal(err)
	}
	e.Core.Stop(ctx, e.Admin, id, false)
	sb := e.WaitState(t, id, "archived")
	h, err := e.Core.CommandHistory(ctx, sb, "", "", 50, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range h.Commands {
		if r.CommandID == "cmd_pty" {
			found = r.Status == "lost"
		}
	}
	if !found {
		t.Fatalf("snapshot history not imported as lost: %+v", h.Commands)
	}
}

func TestRestartWhenTokenRejected(t *testing.T) {
	e := coretest.New(t)
	old := core.TokenRejectRestart
	core.TokenRejectRestart = 300 * time.Millisecond
	defer func() { core.TokenRejectRestart = old }()
	e.Driver.StaleTokenOnce = true
	id := create(t, e, api.CreateSandboxRequest{})
	restarted := false
	for _, c := range e.Driver.CallLog() {
		if c == "Restart "+id {
			restarted = true
		}
	}
	if !restarted {
		t.Fatalf("no restart: %v", e.Driver.CallLog())
	}
}

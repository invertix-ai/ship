package ci

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

const secret = "whsec"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeGitHub records calls and serves what CI needs.
type fakeGitHub struct {
	mu      sync.Mutex
	srv     *httptest.Server
	calls   []string
	jitReqs []map[string]any
	hooks   []map[string]any
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"token": "ghs_inst" + r.PathValue("id"), "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": 42, "account": map[string]any{"login": "acme", "type": "Organization"}})
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"repositories": []map[string]any{
			{"full_name": "acme/api", "private": true, "html_url": "https://github.com/acme/api"},
			{"full_name": "acme/site", "private": false, "html_url": "https://github.com/acme/site"}}})
	})
	mux.HandleFunc("GET /repos/{o}/{r}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token ghp_pat" {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"full_name": r.PathValue("o") + "/" + r.PathValue("r"), "private": true, "html_url": "https://github.com/x"})
	})
	mux.HandleFunc("POST /repos/{o}/{r}/hooks", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		f.hooks = append(f.hooks, b)
		f.mu.Unlock()
		w.WriteHeader(201)
		io.WriteString(w, `{}`)
	})
	mux.HandleFunc("POST /repos/{o}/{r}/actions/runners/generate-jitconfig", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		b["auth"] = r.Header.Get("Authorization")
		f.mu.Lock()
		f.jitReqs = append(f.jitReqs, b)
		f.mu.Unlock()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"encoded_jit_config": "JIT-" + fmt.Sprint(b["name"])})
	})
	mux.HandleFunc("GET /repos/{o}/{r}/actions/jobs/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/download/log-"+r.PathValue("id"), http.StatusFound)
	})
	mux.HandleFunc("GET /download/{name}", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "2026-11-27T10:00:00Z hello from "+r.PathValue("name"))
	})
	mux.HandleFunc("GET /users/{login}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("login") == "ghost" {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"login": r.PathValue("login"), "avatar_url": "https://avatars/x"})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

type fakeSandboxes struct {
	mu       sync.Mutex
	next     int
	creates  []api.CreateSandboxRequest
	execs    map[string]api.CommandRequest
	deleted  []string
	retryFor int // first N creates return ErrRetryLater
}

func (f *fakeSandboxes) Create(_ context.Context, owner string, req api.CreateSandboxRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.retryFor > 0 {
		f.retryFor--
		return "", fmt.Errorf("start limit: %w", ErrRetryLater)
	}
	if req.From == "missing" {
		return "", fmt.Errorf("no saved snapshot %q", req.From)
	}
	f.next++
	f.creates = append(f.creates, req)
	return fmt.Sprintf("sb_%d", f.next), nil
}

func (f *fakeSandboxes) ExecDetached(_ context.Context, id string, req api.CommandRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.execs == nil {
		f.execs = map[string]api.CommandRequest{}
	}
	f.execs[id] = req
	return nil
}

func (f *fakeSandboxes) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	f.deleted = append(f.deleted, id)
	f.mu.Unlock()
	return nil
}

func (f *fakeSandboxes) deletedList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

type fixture struct {
	svc   *Service
	store *MemStore
	gh    *fakeGitHub
	sb    *fakeSandboxes
	clk   *clock
}

func setup(t *testing.T, cfg Config) *fixture {
	t.Helper()
	fg := newFakeGitHub(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh := NewGitHub()
	gh.APIURL, gh.WebURL, gh.AppID, gh.AppSlug, gh.PrivateKey = fg.srv.URL, "https://github.test", 7, "ship-ci", key
	clk := &clock{t: time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)}
	gh.Now = clk.Now
	cfg.WebhookSecret, cfg.Now = secret, clk.Now
	if cfg.RetryEvery == 0 {
		cfg.RetryEvery = 5 * time.Millisecond
	}
	st, sb := NewMemStore(), &fakeSandboxes{}
	return &fixture{NewService(st, sb, gh, cfg), st, fg, sb, clk}
}

func (f *fixture) install(t *testing.T) {
	t.Helper()
	resp, err := f.svc.Connect(context.Background(), "acct1", "user1", api.CIConnectRequest{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(resp.InstallURL)
	if !strings.HasPrefix(resp.InstallURL, "https://github.test/apps/ship-ci/installations/new") {
		t.Fatal(resp.InstallURL)
	}
	if _, err := f.svc.CompleteInstall(context.Background(), u.Query().Get("state")+"x", 42); err == nil {
		t.Fatal("tampered state accepted")
	}
	in, err := f.svc.CompleteInstall(context.Background(), u.Query().Get("state"), 42)
	if err != nil || in.OwnerID != "acct1" || in.AccountLogin != "acme" {
		t.Fatalf("%+v %v", in, err)
	}
}

type jobEv struct {
	action, repo, runner, conclusion, sender string
	id                                       int64
	labels                                   []string
	private                                  bool
	noInstall                                bool
}

func (f *fixture) send(t *testing.T, e jobEv) error {
	t.Helper()
	ev := map[string]any{
		"action": e.action,
		"workflow_job": map[string]any{"id": e.id, "run_id": 900, "name": "test", "workflow_name": "CI", "head_branch": "main",
			"head_sha": "abc", "html_url": "https://github.com/x/runs/1", "labels": e.labels, "runner_name": e.runner,
			"conclusion": e.conclusion},
		"repository": map[string]any{"full_name": e.repo, "private": e.private, "owner": map[string]any{"login": repoOwner(e.repo)}},
		"sender":     map[string]any{"login": firstNonEmpty(e.sender, "dev")},
	}
	if !e.noInstall {
		ev["installation"] = map[string]any{"id": 42}
	}
	b, _ := json.Marshal(ev)
	return f.svc.HandleWebhook(context.Background(), "workflow_job", b, Sign(secret, b))
}

func (f *fixture) job(t *testing.T, ghID int64) *Job {
	t.Helper()
	j, err := f.store.GetJobByGitHubID(context.Background(), ghID)
	if err != nil {
		t.Fatalf("no job %d", ghID)
	}
	return j
}

func TestJobLifecycleAppInstall(t *testing.T) {
	f := setup(t, Config{})
	f.install(t)
	labels := []string{"ship-large/from=ci-base/debug"}
	if err := f.send(t, jobEv{action: "queued", id: 1, repo: "acme/api", private: true, labels: labels}); err != nil {
		t.Fatal(err)
	}
	f.svc.Wait()
	j := f.job(t, 1)
	if j.State != api.CIQueued || *j.SandboxID != "sb_1" || *j.SandboxState != "live" || j.RunnerName != "ship-"+j.ID || j.OwnerID != "acct1" {
		t.Fatalf("job %+v", j)
	}
	c := f.sb.creates[0]
	if c.Type != api.TypeLarge || c.From != "ci-base" || !c.NoEnv || c.Name != "ci-api-1" || c.Labels["ship.ci.job"] != j.ID {
		t.Fatalf("create %+v", c)
	}
	jr := f.gh.jitReqs[0]
	if jr["auth"] != "token ghs_inst42" || jr["name"] != j.RunnerName || fmt.Sprint(jr["labels"]) != "[ship-large/from=ci-base/debug]" {
		t.Fatalf("jit %+v", jr)
	}
	ex := f.sb.execs["sb_1"]
	if ex.Env["SHIP_JIT_CONFIG"] != "JIT-"+j.RunnerName || !strings.Contains(ex.Command, "actions-runner-linux-${arch}-2.330.0.tar.gz") ||
		strings.Contains(ex.Command, "JIT-") || ex.User != "user" {
		t.Fatalf("exec %+v", ex)
	}
	if err := f.send(t, jobEv{action: "queued", id: 1, repo: "acme/api", private: true, labels: labels}); err != nil || len(f.sb.creates) != 1 {
		t.Fatal("redelivery made a second sandbox")
	}

	f.clk.Add(20 * time.Second)
	f.send(t, jobEv{action: "in_progress", id: 1, repo: "acme/api", private: true, labels: labels, runner: j.RunnerName})
	j = f.job(t, 1)
	if j.State != api.CIRunning || *j.SandboxState != "busy" || j.WaitSeconds == nil {
		t.Fatalf("running %+v", j)
	}
	f.clk.Add(90 * time.Second)
	f.send(t, jobEv{action: "completed", id: 1, repo: "acme/api", private: true, labels: labels, runner: j.RunnerName, conclusion: "failure"})
	j = f.job(t, 1)
	if j.State != api.CIFailure || *j.SandboxState != "kept" || j.CostDollars == nil || *j.CostDollars <= 0 || j.RunSeconds == nil {
		t.Fatalf("failed+debug should keep: %+v", j)
	}
	f.svc.Sweep(context.Background())
	if len(f.sb.deletedList()) != 0 {
		t.Fatal("deleted before keep time")
	}
	f.clk.Add(31 * time.Minute)
	f.svc.Sweep(context.Background())
	if d := f.sb.deletedList(); len(d) != 1 || d[0] != "sb_1" || *f.job(t, 1).SandboxState != "deleted" {
		t.Fatalf("sweep %v", d)
	}

	logs, err := f.svc.Logs(context.Background(), "acct1", j.ID)
	if err != nil || !strings.Contains(logs, "hello from log-1") {
		t.Fatalf("logs %q %v", logs, err)
	}
	if _, err := f.svc.Job(context.Background(), "other", j.ID); err == nil {
		t.Fatal("other account can read the job")
	}

	ov, err := f.svc.Overview(context.Background(), "acct1", OverviewQuery{State: "failed"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Installations) != 1 || len(ov.Installations[0].Repositories) != 2 || ov.Installations[0].Repositories[1].Status != "public-off" {
		t.Fatalf("installations %+v", ov.Installations)
	}
	if ov.Counts.All != 1 || ov.Counts.Failed != 1 || len(ov.Jobs) != 1 || ov.Stats.Jobs != 1 || *ov.Stats.SuccessRate != 0 ||
		ov.Setup.Complete || *ov.Setup.Next != "first-pass" || len(ov.Stats.PerDay) != 7 {
		t.Fatalf("overview %+v", ov)
	}
}

func TestSuccessDeletesAndRunnerSwap(t *testing.T) {
	f := setup(t, Config{})
	f.install(t)
	l := []string{"ship"}
	f.send(t, jobEv{action: "queued", id: 10, repo: "acme/api", private: true, labels: l})
	f.send(t, jobEv{action: "queued", id: 11, repo: "acme/api", private: true, labels: l})
	f.svc.Wait()
	a, b := f.job(t, 10), f.job(t, 11)
	// GitHub gives job 11 to the runner made for job 10
	f.send(t, jobEv{action: "in_progress", id: 11, repo: "acme/api", private: true, labels: l, runner: a.RunnerName})
	b2 := f.job(t, 11)
	if *b2.SandboxID != *a.SandboxID || b2.RunnerName != a.RunnerName {
		t.Fatalf("no swap: %+v", b2)
	}
	if a2 := f.job(t, 10); *a2.SandboxID != *b.SandboxID {
		t.Fatalf("other side of the swap: %+v", a2)
	}
	f.send(t, jobEv{action: "completed", id: 11, repo: "acme/api", private: true, labels: l, runner: a.RunnerName, conclusion: "success"})
	if d := f.sb.deletedList(); len(d) != 1 || d[0] != *a.SandboxID {
		t.Fatalf("deleted %v", d)
	}
	// job 10 is cancelled before it ran: its sandbox goes too
	f.send(t, jobEv{action: "completed", id: 10, repo: "acme/api", private: true, labels: l, conclusion: "cancelled"})
	if j := f.job(t, 10); j.State != api.CICancelled || len(f.sb.deletedList()) != 2 {
		t.Fatalf("%+v %v", j, f.sb.deletedList())
	}
}

func TestRefusals(t *testing.T) {
	f := setup(t, Config{})
	f.install(t)
	cases := []struct {
		ev   jobEv
		want string
	}{
		{jobEv{id: 20, repo: "acme/api", private: true, labels: []string{"ship-huge"}}, "unknown label"},
		{jobEv{id: 21, repo: "acme/api", private: true, labels: []string{"ship/turbo"}}, "unknown label option"},
		{jobEv{id: 22, repo: "acme/site", private: false, labels: []string{"ship"}}, "public repository"},
		{jobEv{id: 23, repo: "other/x", private: true, labels: []string{"ship"}, noInstall: true}, "not linked"},
		{jobEv{id: 24, repo: "acme/api", private: true, labels: []string{"ship-from-missing"}}, "no saved snapshot"},
	}
	for _, c := range cases {
		c.ev.action = "queued"
		if err := f.send(t, c.ev); err != nil {
			t.Fatal(err)
		}
	}
	f.svc.Wait()
	for _, c := range cases {
		j := f.job(t, c.ev.id)
		if j.State != api.CIRefused || !strings.Contains(*j.Error, c.want) {
			t.Errorf("job %d: %s %v, want %q", c.ev.id, j.State, deref(j.Error), c.want)
		}
	}
	// labels that are not ours are ignored
	f.send(t, jobEv{action: "queued", id: 30, repo: "acme/api", private: true, labels: []string{"ubuntu-latest"}})
	if _, err := f.store.GetJobByGitHubID(context.Background(), 30); err == nil {
		t.Fatal("ubuntu-latest job recorded")
	}

	// public repos on, with a user list
	yes := true
	resp, err := f.svc.SetPublic(context.Background(), "acct1", api.CIPublicRequest{Account: "acme", Allow: &yes, Users: api.CIUserList{"me", "a-teammate"}})
	if err != nil || !resp.AllowPublicRepos || len(resp.PublicRepoUsers) != 2 || *resp.PublicRepoUsers[0].AvatarURL == "" {
		t.Fatalf("%+v %v", resp, err)
	}
	if _, err := f.svc.SetPublic(context.Background(), "acct1", api.CIPublicRequest{Account: "acme", Allow: &yes, Users: api.CIUserList{"ghost"}}); err == nil {
		t.Fatal("unknown GitHub user accepted")
	}
	f.send(t, jobEv{action: "queued", id: 40, repo: "acme/site", labels: []string{"ship"}, sender: "stranger"})
	f.send(t, jobEv{action: "queued", id: 41, repo: "acme/site", labels: []string{"ship"}, sender: "a-teammate"})
	f.svc.Wait()
	if j := f.job(t, 40); j.State != api.CIRefused || !strings.Contains(*j.Error, "stranger") {
		t.Fatalf("%+v", j)
	}
	if j := f.job(t, 41); j.State != api.CIQueued || j.SandboxID == nil {
		t.Fatalf("%+v", j)
	}
}

func TestPATConnectAndRetry(t *testing.T) {
	f := setup(t, Config{WebhookURL: "https://ship.test/ci/github/webhook"})
	ctx := context.Background()
	if _, err := f.svc.Connect(ctx, "acct2", "u2", api.CIConnectRequest{Token: "bad", Repo: "me/app"}); err == nil {
		t.Fatal("bad token accepted")
	}
	resp, err := f.svc.Connect(ctx, "acct2", "u2", api.CIConnectRequest{Token: "ghp_pat", Repo: "me/app"})
	if err != nil || resp.Installation == nil || resp.Installation.ID != "pat:me/app" {
		t.Fatalf("%+v %v", resp, err)
	}
	hk := f.gh.hooks[0]
	if cfg := hk["config"].(map[string]any); cfg["url"] != "https://ship.test/ci/github/webhook" || cfg["secret"] != secret {
		t.Fatalf("hook %+v", hk)
	}
	f.sb.retryFor = 2
	f.send(t, jobEv{action: "queued", id: 50, repo: "me/app", private: true, labels: []string{"ship-small"}, noInstall: true})
	f.svc.Wait()
	j := f.job(t, 50)
	if j.OwnerID != "acct2" || j.SandboxID == nil || j.MachineClass != api.TypeSmall || j.Error != nil {
		t.Fatalf("%+v", j)
	}
	if jr := f.gh.jitReqs[0]; jr["auth"] != "token ghp_pat" {
		t.Fatalf("jit auth %v", jr["auth"])
	}
}

func TestWebhookHandlerSignature(t *testing.T) {
	f := setup(t, Config{})
	h := f.svc.WebhookHandler()
	body := []byte(`{"zen":"hi"}`)
	for _, c := range []struct {
		sig  string
		want int
	}{{"sha256=00", 401}, {"", 401}, {Sign(secret, body), 202}} {
		req := httptest.NewRequest("POST", "/ci/github/webhook", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", "ping")
		req.Header.Set("X-Hub-Signature-256", c.sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("sig %q: %d, want %d", c.sig, rec.Code, c.want)
		}
	}
}

func TestParseLabels(t *testing.T) {
	cases := []struct {
		in    []string
		ours  bool
		err   bool
		size  string
		from  string
		debug bool
	}{
		{[]string{"ubuntu-latest"}, false, false, "default", "", false},
		{[]string{"ship"}, true, false, "default", "", false},
		{[]string{"self-hosted", "ship-xlarge"}, true, false, "xlarge", "", false},
		{[]string{"ship-small", "ship-from-base", "ship-debug"}, true, false, "small", "base", true},
		{[]string{"ship-large/from=ci-base/debug/kvm"}, true, false, "large", "ci-base", true},
		{[]string{"ship-huge"}, true, true, "", "", false},
		{[]string{"ship", "ship-large"}, true, true, "", "", false},
		{[]string{"ship/from=../x"}, true, true, "", "", false},
	}
	for _, c := range cases {
		s, ours, err := ParseLabels(c.in)
		if ours != c.ours || (err != nil) != c.err {
			t.Errorf("%v: ours=%v err=%v", c.in, ours, err)
			continue
		}
		if !c.err && c.ours && (s.Size != c.size || s.From != c.from || s.Debug != c.debug) {
			t.Errorf("%v: %+v", c.in, s)
		}
	}
}

func TestUserListJSON(t *testing.T) {
	var r api.CIPublicRequest
	json.Unmarshal([]byte(`{"account":"a","users":"me, @a-teammate"}`), &r)
	if strings.Join(r.Users, ",") != "me,a-teammate" {
		t.Fatal(r.Users)
	}
	json.Unmarshal([]byte(`{"account":"a","users":["@x"]}`), &r)
	if strings.Join(r.Users, ",") != "x" {
		t.Fatal(r.Users)
	}
}

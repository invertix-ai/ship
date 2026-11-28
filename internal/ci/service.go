package ci

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Sandboxes is how CI creates and drives sandboxes. The server implements it.
type Sandboxes interface {
	// Create makes a sandbox for ownerID and returns once it accepts commands. Return an
	// error wrapping ErrRetryLater for transient limits (start rate, running cap).
	Create(ctx context.Context, ownerID string, req api.CreateSandboxRequest) (sandboxID string, err error)
	// ExecDetached starts a background command in the sandbox.
	ExecDetached(ctx context.Context, sandboxID string, req api.CommandRequest) error
	Delete(ctx context.Context, sandboxID string) error
}

// ErrRetryLater marks a transient refusal: the job waits and CI tries again.
var ErrRetryLater = errors.New("ci: retry later")

// Error is an API-mappable error (HTTPStatus/ErrorCode like the other packages).
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string     { return e.Code + ": " + e.Message }
func (e *Error) HTTPStatus() int   { return e.Status }
func (e *Error) ErrorCode() string { return e.Code }

func errf(status int, code, format string, a ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, a...)}
}

// Config tunes CI. Zero values get defaults.
type Config struct {
	WebhookSecret string // GitHub App webhook secret; also used for PAT repo webhooks
	WebhookURL    string // public URL of the webhook endpoint (PAT connect registers it)
	StateSecret   []byte // signs install state; random if empty
	RunnerVersion string // actions/runner release, pinned; "2.338.2" (latest on 2026-11-27)
	// KeepOnFailure keeps a failed job's sandbox this long for debugging (0 = only with the
	// debug label, which keeps it DebugKeep).
	KeepOnFailure  time.Duration
	DebugKeep      time.Duration      // 30 min
	MaxJob         time.Duration      // 6 h, the GitHub limit
	RetryEvery     time.Duration      // 15 s
	DollarsPerHour map[string]float64 // per machine size
	// Admit (optional) refuses jobs (no paid plan) with any error, or delays them with an
	// error wrapping ErrRetryLater.
	Admit func(ctx context.Context, ownerID string) error
	Now   func() time.Time
	Log   *slog.Logger
}

// Service is safe for concurrent use.
type Service struct {
	store Store
	sb    Sandboxes
	gh    *GitHub
	cfg   Config
	mu    sync.Mutex // serializes job read-modify-write
	wg    sync.WaitGroup
}

func NewService(store Store, sb Sandboxes, gh *GitHub, cfg Config) *Service {
	if cfg.RunnerVersion == "" {
		cfg.RunnerVersion = "2.338.2"
	}
	if cfg.DebugKeep <= 0 {
		cfg.DebugKeep = 30 * time.Minute
	}
	if cfg.MaxJob <= 0 {
		cfg.MaxJob = 6 * time.Hour
	}
	if cfg.RetryEvery <= 0 {
		cfg.RetryEvery = 15 * time.Second
	}
	if cfg.DollarsPerHour == nil {
		cfg.DollarsPerHour = map[string]float64{api.TypeSmall: 0.04, api.TypeDefault: 0.08, api.TypeLarge: 0.16, api.TypeXLarge: 0.32}
	}
	if len(cfg.StateSecret) == 0 {
		cfg.StateSecret = make([]byte, 32)
		_, _ = rand.Read(cfg.StateSecret)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Service{store: store, sb: sb, gh: gh, cfg: cfg}
}

// Wait blocks until background job launches finish (tests, shutdown).
func (s *Service) Wait() { s.wg.Wait() }

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func ptr[T any](v T) *T { return &v }

func repoOwner(full string) string {
	o, _, _ := strings.Cut(full, "/")
	return o
}

func (s *Service) token(ctx context.Context, in *Installation) (string, error) {
	if in.Token != "" {
		return in.Token, nil
	}
	return s.gh.InstallationToken(ctx, in.GitHubID)
}

// ---------- webhooks ----------

// WebhookHandler serves POST /ci/github/webhook.
func (s *Service) WebhookHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 25<<20))
		if err != nil {
			http.Error(w, "bad body", 400)
			return
		}
		err = s.HandleWebhook(r.Context(), r.Header.Get("X-GitHub-Event"), body, r.Header.Get("X-Hub-Signature-256"))
		var e *Error
		if errors.As(err, &e) {
			http.Error(w, e.Message, e.Status)
			return
		}
		if err != nil {
			s.cfg.Log.Error("ci: webhook", "err", err)
			http.Error(w, "internal error", 500)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

// HandleWebhook verifies and applies one GitHub delivery. It returns quickly: sandbox
// creation runs in the background.
func (s *Service) HandleWebhook(ctx context.Context, event string, body []byte, signature string) error {
	if !VerifySignature(s.cfg.WebhookSecret, body, signature) {
		return errf(401, "bad_signature", "X-Hub-Signature-256 does not match")
	}
	switch event {
	case "ping":
		return nil
	case "installation", "installation_repositories":
		var ev InstallationEvent
		if err := json.Unmarshal(body, &ev); err != nil {
			return errf(400, "bad_payload", "%v", err)
		}
		id := strconv.FormatInt(ev.Installation.ID, 10)
		if ev.Action == "deleted" {
			return s.store.DeleteInstallation(ctx, id)
		}
		if in, err := s.store.GetInstallation(ctx, id); err == nil {
			in.ReposAt = time.Time{} // refresh the repository list on next read
			return s.store.PutInstallation(ctx, in)
		}
		return nil
	case "workflow_job":
		var ev WorkflowJobEvent
		if err := json.Unmarshal(body, &ev); err != nil {
			return errf(400, "bad_payload", "%v", err)
		}
		return s.onWorkflowJob(ctx, &ev)
	}
	return nil
}

func (s *Service) findInstallation(ctx context.Context, ev *WorkflowJobEvent) *Installation {
	if ev.Installation != nil && ev.Installation.ID != 0 {
		if in, err := s.store.GetInstallation(ctx, strconv.FormatInt(ev.Installation.ID, 10)); err == nil {
			return in
		}
	}
	if in, err := s.store.GetInstallation(ctx, "pat:"+ev.Repository.FullName); err == nil {
		return in
	}
	return nil
}

func (s *Service) onWorkflowJob(ctx context.Context, ev *WorkflowJobEvent) error {
	wj := &ev.WorkflowJob
	switch ev.Action {
	case "queued":
		return s.onQueued(ctx, ev)
	case "in_progress":
		return s.update(ctx, wj.ID, wj.RunnerName, func(j *Job) {
			if j.State != api.CIQueued {
				return
			}
			now := s.cfg.Now().UTC()
			start := now
			if wj.StartedAt != nil && !wj.StartedAt.IsZero() {
				start = wj.StartedAt.UTC()
			}
			j.State, j.RunStartedAt = api.CIRunning, &start
			j.WaitSeconds = ptr(max(0, start.Sub(j.QueuedAt).Seconds()))
			if j.SandboxID != nil {
				j.SandboxState = ptr("busy")
			}
		})
	case "completed":
		var toDelete string
		err := s.update(ctx, wj.ID, wj.RunnerName, func(j *Job) {
			now := s.cfg.Now().UTC()
			if j.State == api.CIQueued || j.State == api.CIRunning {
				j.State = conclusionState(wj.Conclusion)
			}
			if j.FinishedAt == nil {
				end := now
				if wj.CompletedAt != nil && !wj.CompletedAt.IsZero() {
					end = wj.CompletedAt.UTC()
				}
				j.FinishedAt = &end
				if j.RunStartedAt != nil {
					j.RunSeconds = ptr(max(0, end.Sub(*j.RunStartedAt).Seconds()))
				}
			}
			if j.SandboxCreatedAt != nil {
				j.CostDollars = ptr(now.Sub(*j.SandboxCreatedAt).Hours() * s.cfg.DollarsPerHour[j.MachineClass])
			}
			if j.SandboxID == nil || j.SandboxState == nil || *j.SandboxState == "deleted" {
				return
			}
			keep := time.Duration(0)
			if j.State == api.CIFailure {
				keep = s.cfg.KeepOnFailure
				if j.Debug && keep < s.cfg.DebugKeep {
					keep = s.cfg.DebugKeep
				}
			}
			if keep > 0 {
				j.SandboxState, j.KeepUntil = ptr("kept"), ptr(now.Add(keep))
				return
			}
			toDelete = *j.SandboxID
			j.SandboxState = ptr("deleted")
		})
		if toDelete != "" {
			if derr := s.sb.Delete(context.WithoutCancel(ctx), toDelete); derr != nil {
				s.cfg.Log.Warn("ci: delete sandbox", "sandbox", toDelete, "err", derr)
			}
		}
		return err
	}
	return nil
}

func conclusionState(c string) string {
	switch c {
	case "success":
		return api.CISuccess
	case "cancelled":
		return api.CICancelled
	case "skipped", "neutral":
		return api.CISkipped
	default: // failure, timed_out, action_required, startup_failure, stale
		return api.CIFailure
	}
}

// update applies fn to the job of a GitHub job id. A JIT runner takes any queued job with
// matching labels, so when the job ran on another job's runner, the two records swap their
// sandboxes first (each record then points at the sandbox doing its work).
func (s *Service) update(ctx context.Context, githubJobID int64, runnerName string, fn func(j *Job)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.store.GetJobByGitHubID(ctx, githubJobID)
	if errors.Is(err, ErrNotFound) {
		return nil // not ours
	}
	if err != nil {
		return err
	}
	if runnerName != "" && runnerName != j.RunnerName {
		if other, err := s.store.GetJobByRunner(ctx, runnerName); err == nil && other.ID != j.ID {
			j.SandboxID, other.SandboxID = other.SandboxID, j.SandboxID
			j.SandboxState, other.SandboxState = other.SandboxState, j.SandboxState
			j.SandboxCreatedAt, other.SandboxCreatedAt = other.SandboxCreatedAt, j.SandboxCreatedAt
			j.RunnerName, other.RunnerName = other.RunnerName, j.RunnerName
			if err := s.store.PutJob(ctx, other); err != nil {
				return err
			}
		}
	}
	fn(j)
	return s.store.PutJob(ctx, j)
}

func (s *Service) onQueued(ctx context.Context, ev *WorkflowJobEvent) error {
	spec, ours, perr := ParseLabels(ev.WorkflowJob.Labels)
	if !ours {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.store.GetJobByGitHubID(ctx, ev.WorkflowJob.ID); err == nil {
		return nil // redelivery
	}
	wj := &ev.WorkflowJob
	queued := s.cfg.Now().UTC()
	if wj.CreatedAt != nil && !wj.CreatedAt.IsZero() {
		queued = wj.CreatedAt.UTC()
	}
	j := &Job{CIJob: api.CIJob{ID: newID("cij_"), Repo: ev.Repository.FullName, RunID: strconv.FormatInt(wj.RunID, 10),
		JobName: wj.Name, Label: spec.Label, MachineClass: spec.Size, State: api.CIQueued, QueuedAt: queued},
		GitHubJobID: wj.ID, Labels: wj.Labels, From: spec.From, Debug: spec.Debug, Sender: ev.Sender.Login}
	opt := func(v string) *string {
		if v == "" {
			return nil
		}
		return &v
	}
	j.WorkflowName, j.HeadBranch, j.HeadSHA, j.HTMLURL = opt(wj.WorkflowName), opt(wj.HeadBranch), opt(wj.HeadSHA), opt(wj.HTMLURL)

	in := s.findInstallation(ctx, ev)
	refuse := func(msg string) error {
		j.State, j.Error = api.CIRefused, &msg
		return s.store.PutJob(ctx, j)
	}
	if in == nil {
		return refuse(fmt.Sprintf("the GitHub account %s is not linked to Ship: run ship ci connect", ev.Repository.Owner.Login))
	}
	j.OwnerID, j.InstallationID = in.OwnerID, in.ID
	if perr != nil {
		return refuse(perr.Error())
	}
	if !ev.Repository.Private {
		if !in.AllowPublicRepos {
			return refuse(fmt.Sprintf("%s is a public repository: turn on public repositories for %s to run its jobs", j.Repo, in.AccountLogin))
		}
		if len(in.PublicRepoUsers) > 0 && !containsFold(in.PublicRepoUsers, ev.Sender.Login) {
			return refuse(fmt.Sprintf("run by %s, who is not on the public repository list of %s", ev.Sender.Login, in.AccountLogin))
		}
	}
	if err := s.store.PutJob(ctx, j); err != nil {
		return err
	}
	s.wg.Add(1)
	go s.launch(j.ID)
	return nil
}

func containsFold(xs []string, x string) bool {
	for _, y := range xs {
		if strings.EqualFold(y, x) {
			return true
		}
	}
	return false
}

// runnerScript installs the pinned actions/runner (once per disk) and runs the JIT runner.
// The JIT config comes in SHIP_JIT_CONFIG so it is not in the command line or history.
func runnerScript(version string) string {
	return `set -eu
case "$(uname -m)" in x86_64) arch=x64 ;; aarch64|arm64) arch=arm64 ;; *) echo "unsupported arch $(uname -m)" >&2; exit 1 ;; esac
dir="$HOME/actions-runner"
mkdir -p "$dir" && cd "$dir"
if [ ! -x ./run.sh ] || [ "$(cat .ship-runner-version 2>/dev/null)" != "` + version + `" ]; then
  curl -fsSL --retry 3 -o runner.tgz "https://github.com/actions/runner/releases/download/v` + version + `/actions-runner-linux-${arch}-` + version + `.tar.gz"
  tar xzf runner.tgz && rm runner.tgz
  sudo ./bin/installdependencies.sh >/dev/null 2>&1 || true
  echo "` + version + `" > .ship-runner-version
fi
exec ./run.sh --jitconfig "$SHIP_JIT_CONFIG"
`
}

func (s *Service) setJob(ctx context.Context, id string, fn func(j *Job) bool) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.store.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	if fn(j) {
		return j, s.store.PutJob(ctx, j)
	}
	return j, nil
}

func (s *Service) launch(id string) {
	defer s.wg.Done()
	ctx := context.Background()
	fail := func(state, msg, sandboxID string) {
		_, _ = s.setJob(ctx, id, func(j *Job) bool {
			if j.State != api.CIQueued {
				return false
			}
			now := s.cfg.Now().UTC()
			j.State, j.Error, j.FinishedAt = state, &msg, &now
			if sandboxID != "" {
				j.SandboxState = ptr("deleted")
			}
			return true
		})
		if sandboxID != "" {
			_ = s.sb.Delete(ctx, sandboxID)
		}
	}
	var sandboxID string
	for {
		j, err := s.store.GetJob(ctx, id)
		if err != nil || j.State != api.CIQueued {
			return
		}
		if s.cfg.Now().Sub(j.QueuedAt) > s.cfg.MaxJob {
			fail(api.CIFailed, "the job waited longer than the job time limit", "")
			return
		}
		err = nil
		if s.cfg.Admit != nil {
			err = s.cfg.Admit(ctx, j.OwnerID)
		}
		if err == nil {
			ttl := int((s.cfg.MaxJob + s.cfg.DebugKeep + s.cfg.KeepOnFailure).Seconds())
			_, name, _ := strings.Cut(j.Repo, "/")
			sandboxID, err = s.sb.Create(ctx, j.OwnerID, api.CreateSandboxRequest{
				Type: j.MachineClass, From: j.From, NoEnv: true, TTLSeconds: &ttl,
				Name:   fmt.Sprintf("ci-%s-%d", name, j.GitHubJobID),
				Labels: map[string]string{"ship.ci.job": j.ID, "ship.ci.repo": j.Repo},
			})
		}
		if errors.Is(err, ErrRetryLater) {
			msg := "waiting: " + err.Error()
			_, _ = s.setJob(ctx, id, func(j *Job) bool { j.Error = &msg; return true })
			time.Sleep(s.cfg.RetryEvery)
			continue
		}
		if err != nil {
			fail(api.CIRefused, err.Error(), "")
			return
		}
		break
	}
	now := s.cfg.Now().UTC()
	j, err := s.setJob(ctx, id, func(j *Job) bool {
		j.SandboxID, j.SandboxState, j.SandboxCreatedAt, j.Error = &sandboxID, ptr("live"), &now, nil
		j.RunnerName = "ship-" + j.ID
		return true
	})
	if err != nil {
		_ = s.sb.Delete(ctx, sandboxID)
		return
	}
	if j.State != api.CIQueued { // cancelled while the sandbox was being made
		_ = s.sb.Delete(ctx, sandboxID)
		_, _ = s.setJob(ctx, id, func(j *Job) bool { j.SandboxState = ptr("deleted"); return true })
		return
	}
	in, err := s.store.GetInstallation(ctx, j.InstallationID)
	if err != nil {
		fail(api.CIFailed, "the GitHub installation is gone", sandboxID)
		return
	}
	tok, err := s.token(ctx, in)
	if err != nil {
		fail(api.CIFailed, "GitHub token: "+err.Error(), sandboxID)
		return
	}
	jit, err := s.gh.JITConfig(ctx, tok, j.Repo, j.RunnerName, j.Labels, 0)
	if err != nil {
		fail(api.CIFailed, "runner registration failed: "+err.Error(), sandboxID)
		return
	}
	err = s.sb.ExecDetached(ctx, sandboxID, api.CommandRequest{Command: runnerScript(s.cfg.RunnerVersion),
		Env: map[string]string{"SHIP_JIT_CONFIG": jit}, User: "user", Detached: true})
	if err != nil {
		fail(api.CIFailed, "could not start the runner: "+err.Error(), sandboxID)
	}
}

// Sweep deletes kept sandboxes past their time and sandboxes of jobs past the job limit.
// Run it every minute (Run does).
func (s *Service) Sweep(ctx context.Context) error {
	jobs, err := s.store.ListJobs(ctx, JobFilter{SandboxStates: []string{"live", "busy", "kept"}})
	if err != nil {
		return err
	}
	now := s.cfg.Now()
	for _, j := range jobs {
		expired := j.SandboxState != nil && *j.SandboxState == "kept" && j.KeepUntil != nil && now.After(*j.KeepUntil)
		overdue := j.SandboxCreatedAt != nil && now.Sub(*j.SandboxCreatedAt) > s.cfg.MaxJob+time.Minute &&
			(*j.SandboxState == "live" || *j.SandboxState == "busy")
		if !expired && !overdue || j.SandboxID == nil {
			continue
		}
		if err := s.sb.Delete(ctx, *j.SandboxID); err != nil {
			s.cfg.Log.Warn("ci: sweep delete", "sandbox", *j.SandboxID, "err", err)
			continue
		}
		_, _ = s.setJob(ctx, j.ID, func(x *Job) bool {
			x.SandboxState = ptr("deleted")
			if overdue && (x.State == api.CIRunning || x.State == api.CIQueued) {
				t := now.UTC()
				x.State, x.Error, x.FinishedAt = api.CIFailed, ptr("the job ran past the job time limit"), &t
			}
			return true
		})
	}
	return nil
}

// Run sweeps every minute until ctx is done.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = s.Sweep(ctx)
		}
	}
}

// ---------- connect ----------

func (s *Service) signState(ownerID, linkedBy string) string {
	exp := strconv.FormatInt(s.cfg.Now().Add(30*time.Minute).Unix(), 10)
	payload := ownerID + "|" + linkedBy + "|" + exp
	m := hmac.New(sha256.New, s.cfg.StateSecret)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Service) checkState(state string) (ownerID, linkedBy string, ok bool) {
	p, sig, found := strings.Cut(state, ".")
	if !found {
		return "", "", false
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(p)
	got, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil {
		return "", "", false
	}
	m := hmac.New(sha256.New, s.cfg.StateSecret)
	m.Write(payload)
	if !hmac.Equal(got, m.Sum(nil)) {
		return "", "", false
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 {
		return "", "", false
	}
	exp, _ := strconv.ParseInt(parts[2], 10, 64)
	if s.cfg.Now().Unix() > exp {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// Connect backs POST /ci/connect. ownerID is the Ship account billed (user or org id),
// userID the person connecting. Without a token it returns the App install URL; with a
// PAT and repo it links that one repository and registers its webhook.
func (s *Service) Connect(ctx context.Context, ownerID, userID string, req api.CIConnectRequest) (api.CIConnectResponse, error) {
	resp := api.CIConnectResponse{Envelope: api.Envelope{OK: true, Type: "ci.connect"}}
	if req.Token == "" {
		if s.gh.AppSlug == "" {
			return resp, errf(400, "ci_app_not_configured", "this Ship server has no GitHub App: connect a repository with a token and repo")
		}
		resp.InstallURL = s.gh.InstallURL(s.signState(ownerID, userID))
		return resp, nil
	}
	if strings.Count(req.Repo, "/") != 1 {
		return resp, errf(400, "invalid_repo", "repo is owner/name")
	}
	repo, err := s.gh.GetRepo(ctx, req.Token, req.Repo)
	if err != nil {
		return resp, errf(400, "github_error", "cannot read %s with this token: %v", req.Repo, err)
	}
	if s.cfg.WebhookURL != "" {
		if err := s.gh.CreateRepoWebhook(ctx, req.Token, repo.FullName, s.cfg.WebhookURL, s.cfg.WebhookSecret); err != nil {
			return resp, errf(400, "github_error", "cannot create the webhook (the token needs Webhooks: write): %v", err)
		}
	}
	in := &Installation{ID: "pat:" + repo.FullName, OwnerID: ownerID, LinkedBy: userID, AccountLogin: repoOwner(repo.FullName),
		AccountType: "User", Token: req.Token, Repos: []Repo{*repo}, ReposAt: s.cfg.Now(), CreatedAt: s.cfg.Now().UTC()}
	if old, err := s.store.GetInstallation(ctx, in.ID); err == nil {
		in.AllowPublicRepos, in.PublicRepoUsers, in.CreatedAt = old.AllowPublicRepos, old.PublicRepoUsers, old.CreatedAt
	}
	if err := s.store.PutInstallation(ctx, in); err != nil {
		return resp, err
	}
	v := s.installationView(ctx, in, nil)
	resp.Installation = &v
	return resp, nil
}

// CompleteInstall backs the App setup callback (GET /ci/github/setup?installation_id=&state=).
func (s *Service) CompleteInstall(ctx context.Context, state string, installationID int64) (*Installation, error) {
	ownerID, userID, ok := s.checkState(state)
	if !ok {
		return nil, errf(400, "invalid_state", "the install link expired or was changed: run ship ci connect again")
	}
	gi, err := s.gh.GetInstallation(ctx, installationID)
	if err != nil {
		return nil, errf(400, "github_error", "cannot read the installation: %v", err)
	}
	id := strconv.FormatInt(installationID, 10)
	in := &Installation{ID: id, GitHubID: installationID, OwnerID: ownerID, LinkedBy: userID,
		AccountLogin: gi.Account.Login, AccountType: gi.Account.Type, CreatedAt: s.cfg.Now().UTC()}
	if old, err := s.store.GetInstallation(ctx, id); err == nil {
		if old.OwnerID != ownerID {
			return nil, errf(409, "already_linked", "%s is linked to another Ship account", gi.Account.Login)
		}
		in.AllowPublicRepos, in.PublicRepoUsers, in.CreatedAt = old.AllowPublicRepos, old.PublicRepoUsers, old.CreatedAt
	}
	return in, s.store.PutInstallation(ctx, in)
}

// SetPublic backs POST /ci/public. With Allow nil it only reports the setting.
func (s *Service) SetPublic(ctx context.Context, ownerID string, req api.CIPublicRequest) (api.CIPublicResponse, error) {
	resp := api.CIPublicResponse{Envelope: api.Envelope{OK: true, Type: "ci.public"}, PublicRepoUsers: []api.CIPublicUser{}}
	ins, err := s.store.ListInstallations(ctx, ownerID)
	if err != nil {
		return resp, err
	}
	var in *Installation
	for _, x := range ins {
		if strings.EqualFold(x.AccountLogin, req.Account) {
			in = x
			break
		}
	}
	if in == nil {
		return resp, errf(404, "not_found", "no CI installation for GitHub account %q", req.Account)
	}
	users := in.PublicRepoUsers
	allow := in.AllowPublicRepos
	if req.Allow != nil {
		allow = *req.Allow
		users = []string(req.Users)
	}
	tok, _ := s.token(ctx, in)
	for _, u := range users {
		gu, err := s.gh.GetUser(ctx, tok, u)
		if err != nil {
			return resp, errf(400, "unknown_github_user", "GitHub has no user %q", u)
		}
		var av *string
		if gu.AvatarURL != "" {
			av = &gu.AvatarURL
		}
		resp.PublicRepoUsers = append(resp.PublicRepoUsers, api.CIPublicUser{Login: gu.Login, AvatarURL: av})
	}
	resp.AllowPublicRepos = allow
	if req.Allow != nil && !req.DryRun {
		in.AllowPublicRepos = allow
		in.PublicRepoUsers = nil
		for _, u := range resp.PublicRepoUsers {
			in.PublicRepoUsers = append(in.PublicRepoUsers, u.Login)
		}
		if !allow {
			in.PublicRepoUsers = nil
		}
		if err := s.store.PutInstallation(ctx, in); err != nil {
			return resp, err
		}
	}
	return resp, nil
}

// ---------- reads ----------

// Job backs GET /ci/jobs/{id}.
func (s *Service) Job(ctx context.Context, ownerID, id string) (api.CIJob, error) {
	j, err := s.store.GetJob(ctx, id)
	if err != nil || j.OwnerID != ownerID {
		return api.CIJob{}, errf(404, "not_found", "no CI job %q", id)
	}
	return j.CIJob, nil
}

// Logs backs GET /ci/jobs/{id}/logs: the GitHub log of the job (cached once it finished).
func (s *Service) Logs(ctx context.Context, ownerID, id string) (string, error) {
	j, err := s.store.GetJob(ctx, id)
	if err != nil || j.OwnerID != ownerID {
		return "", errf(404, "not_found", "no CI job %q", id)
	}
	if j.Log != "" {
		return j.Log, nil
	}
	if j.State == api.CIRefused || j.RunStartedAt == nil {
		return firstNonEmpty(deref(j.Error), "the job has not started"), nil
	}
	in, err := s.store.GetInstallation(ctx, j.InstallationID)
	if err != nil {
		return "", errf(404, "not_found", "the GitHub installation of this job is gone")
	}
	tok, err := s.token(ctx, in)
	if err != nil {
		return "", errf(502, "github_error", "%v", err)
	}
	log, err := s.gh.JobLogs(ctx, tok, j.Repo, j.GitHubJobID)
	var ge *GitHubError
	if errors.As(err, &ge) && ge.Status == 404 && j.FinishedAt == nil {
		return "the log is available on GitHub while the job runs; here once it finishes", nil
	}
	if err != nil {
		return "", errf(502, "github_error", "%v", err)
	}
	if j.FinishedAt != nil {
		_, _ = s.setJob(ctx, id, func(x *Job) bool { x.Log = log; return true })
	}
	return log, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

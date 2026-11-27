# internal/ci: Ship CI wiring guide

GitHub Actions jobs with `runs-on: ship` run on fresh Ship sandboxes. Public API types are in
`pkg/api/x_harness.go` (CIOverview, CIJob, CIConnectRequest, ...).

## Construct

```go
gh := ci.NewGitHub()                       // APIURL https://api.github.com, WebURL https://github.com
gh.AppID, gh.AppSlug = appID, "ship-ci"    // GitHub App (optional: without it only PAT connect works)
gh.PrivateKey, err = ci.ParsePrivateKey(pemBytes)

svc := ci.NewService(store ci.Store, sandboxes ci.Sandboxes, gh, ci.Config{
	WebhookSecret: secret,                                   // App webhook secret, also used for PAT repo hooks
	WebhookURL:    "https://api.<domain>/api/v1/ci/github/webhook",
	StateSecret:   key,                                      // signs install links; stable across restarts
	KeepOnFailure: 0,                                        // keep failed sandboxes (debug label keeps 30 min anyway)
	Admit:         func(ctx context.Context, ownerID string) error { ... }, // optional plan/limit check
})
go svc.Run(ctx) // sweeps every minute: deletes kept sandboxes past their time and jobs past 6 h
```

## The server implements

```go
type Sandboxes interface {
	// Create a sandbox for ownerID (user or org id) and return once it accepts commands.
	// Wrap ci.ErrRetryLater for transient limits (start rate, running cap): the job waits and
	// CI retries every 15 s. Any other error refuses the job with that message.
	Create(ctx context.Context, ownerID string, req api.CreateSandboxRequest) (sandboxID string, err error)
	ExecDetached(ctx context.Context, sandboxID string, req api.CommandRequest) error
	Delete(ctx context.Context, sandboxID string) error
}

type Store interface { // ci.NewMemStore() in tests; JSON blobs in SQLite
	PutInstallation(ctx context.Context, in *ci.Installation) error
	GetInstallation(ctx context.Context, id string) (*ci.Installation, error) // ci.ErrNotFound
	ListInstallations(ctx context.Context, ownerID string) ([]*ci.Installation, error)
	DeleteInstallation(ctx context.Context, id string) error
	PutJob(ctx context.Context, j *ci.Job) error
	GetJob(ctx context.Context, id string) (*ci.Job, error)
	GetJobByGitHubID(ctx context.Context, githubJobID int64) (*ci.Job, error)
	GetJobByRunner(ctx context.Context, runnerName string) (*ci.Job, error)
	ListJobs(ctx context.Context, f ci.JobFilter) ([]*ci.Job, error) // newest first
}
```

`Installation.Token` holds a PAT in PAT mode: encrypt it at rest (for example with the
credentials Sealer).

The CI sandbox create request is `{type, from, noEnv: true, ttlSeconds, name: "ci-<repo>-<githubJobId>",
labels: {"ship.ci.job", "ship.ci.repo"}}`. The sandbox must not get the owner's environment.

## Endpoints

| Endpoint | Call |
| - | - |
| POST /ci/github/webhook (no Ship auth; HMAC verified) | `svc.WebhookHandler()` (an http.Handler), or `svc.HandleWebhook(ctx, event, body, sigHeader) error` |
| GET /ci/github/setup?installation_id=&state= (App "Setup URL", browser) | `svc.CompleteInstall(ctx, state, installationID int64) (*ci.Installation, error)`, then redirect to the dashboard |
| GET /ci | `svc.Overview(ctx, ownerID, ci.OverviewQuery{Account, Repo, State, Limit}) (api.CIOverview, error)` |
| POST /ci/connect | `svc.Connect(ctx, ownerID, userID, api.CIConnectRequest) (api.CIConnectResponse, error)`: no token returns `installUrl`; `{token, repo}` links one repo with a PAT and registers its webhook |
| POST /ci/public | `svc.SetPublic(ctx, ownerID, api.CIPublicRequest) (api.CIPublicResponse, error)` (allow nil: show only; users checked on GitHub) |
| GET /ci/jobs/{id} | `svc.Job(ctx, ownerID, id) (api.CIJob, error)` -> `api.CIJobResponse` |
| GET /ci/jobs/{id}/logs | `svc.Logs(ctx, ownerID, id) (string, error)` -> `api.CILogResponse` |

Errors are `*ci.Error` (HTTPStatus, ErrorCode). Scopes: reads need account.read, connect and public need account.admin.

## GitHub App settings

Permissions: Actions: read, Administration: write (JIT runners), Metadata: read.
Events: workflow_job, installation, installation_repositories. Setup URL: the setup endpoint
above (with "Redirect on update"). Webhook URL and secret: as in Config.

## Labels

`ship`, `ship-small`, `ship-large`, `ship-xlarge`; options after `/` (`ship-large/from=ci-base/debug`)
or as separate labels `ship-from-<snapshot>` and `ship-debug`. Unknown sizes or options are refused.
Labels without `ship` are ignored.

## Job flow

queued webhook -> refusal checks (linked account, label, public repo policy and user list) ->
`Admit` -> create sandbox -> JIT config (`POST /repos/{o}/{r}/actions/runners/generate-jitconfig`,
runner `ship-<jobId>`, the job's labels) -> run the pinned `actions/runner` (Config.RunnerVersion,
x64 or arm64) detached as `user`, the JIT config in env `SHIP_JIT_CONFIG` ->
in_progress (running, waitSeconds) -> completed (state from the conclusion, runSeconds, cost =
sandbox lifetime x DollarsPerHour) -> delete the sandbox, or keep it on failure with the debug
label / KeepOnFailure. A JIT runner may take another queued job with the same labels: the two job
records then swap sandboxes, so each points at the machine that ran it.

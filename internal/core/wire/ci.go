package wire

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/ci"
	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/server"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ---------- ci.Store ----------

type ciStore struct {
	c     *core.Core
	insts kvDocs[ci.Installation]
	jobs  kvDocs[ci.Job]
}

func newCIStore(c *core.Core) *ciStore {
	return &ciStore{c: c, insts: kvDocs[ci.Installation]{c.Store(), "ci.inst"}, jobs: kvDocs[ci.Job]{c.Store(), "ci.job"}}
}

// PAT tokens are sealed with the master key at rest.
func (s *ciStore) PutInstallation(ctx context.Context, in *ci.Installation) error {
	cp := *in
	if cp.Token != "" {
		sealed, err := s.c.Keyring().Seal([]byte(cp.Token))
		if err != nil {
			return err
		}
		cp.Token = "sealed:" + sealed
	}
	return s.insts.put(ctx, in.ID, &cp)
}

func (s *ciStore) open(in *ci.Installation) *ci.Installation {
	if t, ok := strings.CutPrefix(in.Token, "sealed:"); ok {
		in.Token = s.c.Keyring().OpenString(t)
	}
	return in
}

func (s *ciStore) GetInstallation(ctx context.Context, id string) (*ci.Installation, error) {
	in, err := s.insts.get(ctx, id, ci.ErrNotFound)
	if err != nil {
		return nil, err
	}
	return s.open(in), nil
}

func (s *ciStore) ListInstallations(ctx context.Context, ownerID string) ([]*ci.Installation, error) {
	all, err := s.insts.all(ctx)
	if err != nil {
		return nil, err
	}
	var out []*ci.Installation
	for _, in := range all {
		if ownerID == "" || in.OwnerID == ownerID {
			out = append(out, s.open(in))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s *ciStore) DeleteInstallation(ctx context.Context, id string) error {
	return s.insts.del(ctx, id)
}

func (s *ciStore) PutJob(ctx context.Context, j *ci.Job) error { return s.jobs.put(ctx, j.ID, j) }

func (s *ciStore) GetJob(ctx context.Context, id string) (*ci.Job, error) {
	return s.jobs.get(ctx, id, ci.ErrNotFound)
}

func (s *ciStore) GetJobByGitHubID(ctx context.Context, id int64) (*ci.Job, error) {
	return s.jobs.find(ctx, func(j *ci.Job) bool { return j.GitHubJobID == id }, ci.ErrNotFound)
}

func (s *ciStore) GetJobByRunner(ctx context.Context, name string) (*ci.Job, error) {
	if name == "" {
		return nil, ci.ErrNotFound
	}
	return s.jobs.find(ctx, func(j *ci.Job) bool { return j.RunnerName == name }, ci.ErrNotFound)
}

func (s *ciStore) ListJobs(ctx context.Context, f ci.JobFilter) ([]*ci.Job, error) {
	all, err := s.jobs.all(ctx)
	if err != nil {
		return nil, err
	}
	in := func(xs []string, x string) bool { return len(xs) == 0 || slices.Contains(xs, x) }
	var out []*ci.Job
	for _, j := range all {
		ss := ""
		if j.SandboxState != nil {
			ss = *j.SandboxState
		}
		owner, _, _ := strings.Cut(j.Repo, "/")
		if (f.OwnerID != "" && j.OwnerID != f.OwnerID) || (f.Repo != "" && j.Repo != f.Repo) ||
			(f.Account != "" && owner != f.Account) || !in(f.States, j.State) || !in(f.SandboxStates, ss) ||
			j.QueuedAt.Before(f.Since) {
			continue
		}
		out = append(out, j)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].QueuedAt.After(out[b].QueuedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// ---------- ci.Sandboxes ----------

type ciSandboxes struct{ c *core.Core }

func (s ciSandboxes) Create(ctx context.Context, ownerID string, req api.CreateSandboxRequest) (string, error) {
	p, err := s.c.SystemPrincipal(ctx, ownerID)
	if err != nil {
		return "", err
	}
	req.NoEnv = true // CI sandboxes never get the owner's environment
	res, err := s.c.Create(ctx, p, req, false, true)
	if err != nil {
		if ce := core.AsError(err); ce != nil && (ce.Status == 429 || ce.Status == 503) {
			return "", fmt.Errorf("%s: %w", ce.Message, ci.ErrRetryLater)
		}
		return "", err
	}
	sb := res.Sandboxes[0]
	if !sb.State.Live() {
		msg := "sandbox did not start"
		if sb.Error != nil {
			msg += ": " + *sb.Error
		}
		_ = s.c.DeleteSandboxAs(ctx, sb.ID, "ci")
		return "", errors.New(msg)
	}
	return sb.ID, nil
}

func (s ciSandboxes) ExecDetached(ctx context.Context, sandboxID string, req api.CommandRequest) error {
	cl, err := s.c.AgentClient(ctx, sandboxID)
	if err != nil {
		return err
	}
	d, err := cl.ExecDetached(ctx, req)
	if err != nil {
		return core.AgentError(err)
	}
	s.c.RecordDetached(ctx, sandboxID, d)
	return nil
}

func (s ciSandboxes) Delete(ctx context.Context, sandboxID string) error {
	return s.c.DeleteSandboxAs(ctx, sandboxID, "ci")
}

// ---------- service + routes ----------

// CIOptions are the GitHub App settings (all optional: without an App only PAT connect works).
type CIOptions struct {
	AppID          int64
	AppSlug        string
	PrivateKeyFile string
	WebhookSecret  string // default: derived from the master key (stable)
	GitHubAPIURL   string // default https://api.github.com (GitHub Enterprise, tests)
	GitHubWebURL   string // default https://github.com
}

// NewCI builds the Ship CI service and its routes. Call Run in the background.
func NewCI(c *core.Core, o CIOptions, log *slog.Logger) (*ci.Service, []server.Route, error) {
	gh := ci.NewGitHub()
	if o.GitHubAPIURL != "" {
		gh.APIURL = o.GitHubAPIURL
	}
	if o.GitHubWebURL != "" {
		gh.WebURL = o.GitHubWebURL
	}
	if o.AppID != 0 {
		gh.AppID, gh.AppSlug = o.AppID, o.AppSlug
		pem, err := os.ReadFile(o.PrivateKeyFile)
		if err != nil {
			return nil, nil, fmt.Errorf("ci: github app private key: %w", err)
		}
		if gh.PrivateKey, err = ci.ParsePrivateKey(pem); err != nil {
			return nil, nil, fmt.Errorf("ci: github app private key: %w", err)
		}
	}
	secret := o.WebhookSecret
	if secret == "" {
		secret = c.Keyring().MAC("ci-webhook-secret")
	}
	dollars := map[string]float64{}
	for name, sz := range c.Config().Sizes {
		dollars[name] = sz.PricePerHour
	}
	svc := ci.NewService(newCIStore(c), ciSandboxes{c}, gh, ci.Config{
		WebhookSecret:  secret,
		WebhookURL:     c.PublicURL() + api.BasePath + "/ci/github/webhook",
		StateSecret:    []byte(c.Keyring().MAC("ci-state-secret")),
		DollarsPerHour: dollars,
		Log:            log,
	})
	return svc, ciRoutes(c, svc), nil
}

func ciRoutes(c *core.Core, svc *ci.Service) []server.Route {
	b := api.BasePath
	read := func(p *core.Principal) error { return p.Require(core.ActAccountRead) }
	admin := func(p *core.Principal) error { return p.Require(core.ActAccountAdmin) }
	return []server.Route{
		{Pattern: "POST " + b + "/ci/github/webhook", Public: svc.WebhookHandler()},
		{Pattern: "GET " + b + "/ci/github/setup", Public: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, _ := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
			if _, err := svc.CompleteInstall(r.Context(), r.URL.Query().Get("state"), id); err != nil {
				http.Error(w, "Ship CI: "+err.Error(), statusOf(err))
				return
			}
			http.Redirect(w, r, c.PublicURL()+"/ci", http.StatusFound)
		})},
		{Pattern: "GET " + b + "/ci", Authed: func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
			if err := read(p); err != nil {
				return err
			}
			q := r.URL.Query()
			limit, _ := strconv.Atoi(q.Get("limit"))
			out, err := svc.Overview(r.Context(), p.OrgID(), ci.OverviewQuery{Account: q.Get("account"), Repo: q.Get("repo"), State: q.Get("state"), Limit: limit})
			if err != nil {
				return err
			}
			server.WriteJSON(w, 200, out)
			return nil
		}},
		{Pattern: "POST " + b + "/ci/connect", Authed: func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
			if err := admin(p); err != nil {
				return err
			}
			var req api.CIConnectRequest
			if err := decodeBody(r, &req); err != nil {
				return err
			}
			out, err := svc.Connect(r.Context(), p.OrgID(), p.UserID(), req)
			if err != nil {
				return err
			}
			server.WriteJSON(w, 200, out)
			return nil
		}},
		{Pattern: "POST " + b + "/ci/public", Authed: func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
			if err := admin(p); err != nil {
				return err
			}
			var req api.CIPublicRequest
			if err := decodeBody(r, &req); err != nil {
				return err
			}
			out, err := svc.SetPublic(r.Context(), p.OrgID(), req)
			if err != nil {
				return err
			}
			server.WriteJSON(w, 200, out)
			return nil
		}},
		{Pattern: "GET " + b + "/ci/jobs/{id}", Authed: func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
			if err := read(p); err != nil {
				return err
			}
			j, err := svc.Job(r.Context(), p.OrgID(), r.PathValue("id"))
			if err != nil {
				return err
			}
			server.WriteJSON(w, 200, api.CIJobResponse{Envelope: api.Envelope{OK: true, Type: "ci.job"}, Job: j})
			return nil
		}},
		{Pattern: "GET " + b + "/ci/jobs/{id}/logs", Authed: func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
			if err := read(p); err != nil {
				return err
			}
			l, err := svc.Logs(r.Context(), p.OrgID(), r.PathValue("id"))
			if err != nil {
				return err
			}
			server.WriteJSON(w, 200, api.CILogResponse{Envelope: api.Envelope{OK: true, Type: "ci.log"}, Log: l})
			return nil
		}},
	}
}

func statusOf(err error) int {
	var he interface{ HTTPStatus() int }
	if errors.As(err, &he) {
		return he.HTTPStatus()
	}
	return http.StatusBadRequest
}

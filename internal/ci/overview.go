package ci

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// OverviewQuery is GET /ci?account=&repo=&state=&limit=.
type OverviewQuery struct {
	Account string
	Repo    string
	State   string // all (default) | active | failed
	Limit   int    // default 50
}

var activeStates = []string{api.CIQueued, api.CIRunning}
var failedStates = []string{api.CIFailure, api.CIFailed, api.CIRefused}

func (s *Service) repos(ctx context.Context, in *Installation) []Repo {
	if in.Token != "" || in.GitHubID == 0 || s.cfg.Now().Sub(in.ReposAt) < 5*time.Minute {
		return in.Repos
	}
	tok, err := s.gh.InstallationToken(ctx, in.GitHubID)
	if err != nil {
		return in.Repos
	}
	rs, err := s.gh.InstallationRepos(ctx, tok)
	if err != nil {
		return in.Repos
	}
	in.Repos, in.ReposAt = rs, s.cfg.Now()
	_ = s.store.PutInstallation(ctx, in)
	return rs
}

func (s *Service) installationView(ctx context.Context, in *Installation, week []*Job) api.CIInstallation {
	v := api.CIInstallation{ID: in.ID, AccountLogin: in.AccountLogin, AccountType: in.AccountType,
		AllowPublicRepos: in.AllowPublicRepos, PublicRepoUsers: append([]string{}, in.PublicRepoUsers...),
		Repositories: []api.CIRepository{}}
	if in.GitHubID != 0 {
		v.ManageURL = fmt.Sprintf("%s/settings/installations/%d", strings.TrimRight(s.gh.WebURL, "/"), in.GitHubID)
		if in.AccountType == "Organization" {
			v.ManageURL = fmt.Sprintf("%s/organizations/%s/settings/installations/%d", strings.TrimRight(s.gh.WebURL, "/"), in.AccountLogin, in.GitHubID)
		}
	} else if len(in.Repos) > 0 {
		v.ManageURL = in.Repos[0].HTMLURL + "/settings/hooks"
	}
	for _, r := range s.repos(ctx, in) {
		cr := api.CIRepository{FullName: r.FullName, Private: r.Private, HTMLURL: r.HTMLURL, Status: "ready"}
		if !r.Private {
			cr.Status = "public-off"
			if in.AllowPublicRepos {
				cr.Status = "public-users"
				if len(in.PublicRepoUsers) == 0 {
					cr.Status = "ready"
				}
			}
		}
		for _, j := range week { // newest first
			if j.Repo != r.FullName {
				continue
			}
			cr.Jobs7d++
			if cr.LastState == nil {
				cr.LastState, cr.LastAt, cr.LastError = ptr(j.State), ptr(j.QueuedAt), j.Error
			}
		}
		v.Repositories = append(v.Repositories, cr)
	}
	return v
}

func median(xs []float64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	sort.Float64s(xs)
	m := xs[len(xs)/2]
	if len(xs)%2 == 0 {
		m = (xs[len(xs)/2-1] + xs[len(xs)/2]) / 2
	}
	return &m
}

// Overview backs GET /ci for the Ship account ownerID.
func (s *Service) Overview(ctx context.Context, ownerID string, q OverviewQuery) (api.CIOverview, error) {
	out := api.CIOverview{Envelope: api.Envelope{OK: true, Type: "ci.overview"}, Installations: []api.CIInstallation{}, Jobs: []api.CIJob{}}
	ins, err := s.store.ListInstallations(ctx, ownerID)
	if err != nil {
		return out, err
	}
	now := s.cfg.Now().UTC()
	week, err := s.store.ListJobs(ctx, JobFilter{OwnerID: ownerID, Since: now.AddDate(0, 0, -7)})
	if err != nil {
		return out, err
	}
	all, err := s.store.ListJobs(ctx, JobFilter{OwnerID: ownerID})
	if err != nil {
		return out, err
	}
	repoCount := 0
	for _, in := range ins {
		v := s.installationView(ctx, in, week)
		repoCount += len(v.Repositories)
		out.Installations = append(out.Installations, v)
	}

	// setup steps
	anySuccess := false
	for _, j := range all {
		if j.State == api.CISuccess {
			anySuccess = true
			break
		}
	}
	steps := []api.CISetupStep{
		{ID: "install", Title: "Install the Ship CI GitHub App (or connect a repository)", Done: len(ins) > 0},
		{ID: "repositories", Title: "Give it at least one repository", Done: repoCount > 0},
		{ID: "workflow", Title: "Set runs-on: ship in a workflow", Done: len(all) > 0, Detail: "jobs: { test: { runs-on: ship } }"},
		{ID: "first-pass", Title: "See a job pass", Done: anySuccess},
	}
	out.Setup = api.CISetup{Complete: true, Steps: steps, Problems: []api.CIProblem{}}
	for _, st := range steps {
		if !st.Done {
			out.Setup.Complete = false
			out.Setup.Next = ptr(st.ID)
			break
		}
	}
	probs := map[string]*api.CIProblem{}
	var order []string
	for _, j := range week {
		if (j.State != api.CIRefused && j.State != api.CIFailed) || j.Error == nil {
			continue
		}
		k := j.Repo + "\x00" + *j.Error
		if p := probs[k]; p != nil {
			p.Count++
			continue
		}
		probs[k] = &api.CIProblem{JobID: j.ID, Repo: j.Repo, Message: *j.Error, At: j.QueuedAt, Count: 1}
		order = append(order, k)
	}
	for _, k := range order {
		out.Setup.Problems = append(out.Setup.Problems, *probs[k])
	}

	// stats (7 days)
	var waits, runs []float64
	done, ok := 0, 0
	perDay := map[string]*api.CIDay{}
	for i := 6; i >= 0; i-- {
		d := now.AddDate(0, 0, -i).Format(time.DateOnly)
		perDay[d] = &api.CIDay{Day: d}
	}
	for _, j := range week {
		out.Stats.Jobs++
		if j.State == api.CIRunning {
			out.Stats.Running++
		}
		if j.WaitSeconds != nil {
			waits = append(waits, *j.WaitSeconds)
		}
		if j.RunSeconds != nil {
			runs = append(runs, *j.RunSeconds)
		}
		if j.CostDollars != nil {
			out.Stats.CostDollars += *j.CostDollars
		}
		switch j.State {
		case api.CISuccess:
			done++
			ok++
		case api.CIFailure:
			done++
		}
		if d := perDay[j.QueuedAt.Format(time.DateOnly)]; d != nil {
			switch j.State {
			case api.CISuccess:
				d.Success++
			case api.CIFailure, api.CIFailed:
				d.Failure++
			default:
				d.Other++
			}
		}
	}
	if done > 0 {
		out.Stats.SuccessRate = ptr(float64(ok) / float64(done))
	}
	out.Stats.MedianWaitSeconds, out.Stats.MedianRunSeconds = median(waits), median(runs)
	for i := 6; i >= 0; i-- {
		out.Stats.PerDay = append(out.Stats.PerDay, *perDay[now.AddDate(0, 0, -i).Format(time.DateOnly)])
	}

	// filtered job list
	state := q.State
	if state == "" {
		state = "all"
	}
	out.Filter.State = state
	if q.Account != "" {
		out.Filter.Account = &q.Account
	}
	if q.Repo != "" {
		out.Filter.Repo = &q.Repo
	}
	limit := q.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	for _, j := range all {
		if (q.Account != "" && !strings.EqualFold(repoOwner(j.Repo), q.Account)) || (q.Repo != "" && j.Repo != q.Repo) {
			continue
		}
		active, failed := containsFold(activeStates, j.State), containsFold(failedStates, j.State)
		out.Counts.All++
		if active {
			out.Counts.Active++
		}
		if failed {
			out.Counts.Failed++
		}
		if (state == "active" && !active) || (state == "failed" && !failed) || len(out.Jobs) >= limit {
			continue
		}
		out.Jobs = append(out.Jobs, j.CIJob)
	}
	return out, nil
}

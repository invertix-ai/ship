package ci

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ErrNotFound is returned by Store implementations for a missing record.
var ErrNotFound = errors.New("ci: not found")

// Installation links a GitHub App installation (or one repository via a PAT) to the Ship
// account that pays for its jobs.
type Installation struct {
	ID               string    `json:"id"` // GitHub installation id in decimal, or "pat:<owner>/<repo>"
	GitHubID         int64     `json:"githubId"`
	OwnerID          string    `json:"ownerId"` // Ship user or org id billed for the jobs
	LinkedBy         string    `json:"linkedBy"`
	AccountLogin     string    `json:"accountLogin"`
	AccountType      string    `json:"accountType"`     // Organization | User
	Token            string    `json:"token,omitempty"` // PAT mode only: encrypt at rest
	Repos            []Repo    `json:"repos"`
	ReposAt          time.Time `json:"reposAt"`
	AllowPublicRepos bool      `json:"allowPublicRepos"`
	PublicRepoUsers  []string  `json:"publicRepoUsers"`
	CreatedAt        time.Time `json:"createdAt"`
}

// Job is a CI job record.
type Job struct {
	api.CIJob
	OwnerID          string     `json:"ownerId"`
	InstallationID   string     `json:"installationId"`
	GitHubJobID      int64      `json:"githubJobId"`
	Labels           []string   `json:"labels"`
	From             string     `json:"from,omitempty"`
	Debug            bool       `json:"debug,omitempty"`
	Sender           string     `json:"sender"`
	RunnerName       string     `json:"runnerName"`
	SandboxCreatedAt *time.Time `json:"sandboxCreatedAt,omitempty"`
	KeepUntil        *time.Time `json:"keepUntil,omitempty"`
	Log              string     `json:"log,omitempty"` // cached once finished
}

// JobFilter selects jobs; empty fields match all. Results are newest first.
type JobFilter struct {
	OwnerID       string
	Repo          string
	Account       string // repo owner login
	States        []string
	SandboxStates []string
	Since         time.Time
	Limit         int
}

// Store persists installations and jobs. Store each record as a JSON blob; index jobs by
// githubJobId, runnerName, ownerId and queuedAt.
type Store interface {
	PutInstallation(ctx context.Context, in *Installation) error
	GetInstallation(ctx context.Context, id string) (*Installation, error)
	ListInstallations(ctx context.Context, ownerID string) ([]*Installation, error) // "" = all
	DeleteInstallation(ctx context.Context, id string) error
	PutJob(ctx context.Context, j *Job) error
	GetJob(ctx context.Context, id string) (*Job, error)
	GetJobByGitHubID(ctx context.Context, githubJobID int64) (*Job, error)
	GetJobByRunner(ctx context.Context, runnerName string) (*Job, error)
	ListJobs(ctx context.Context, f JobFilter) ([]*Job, error)
}

// MemStore is an in-memory Store.
type MemStore struct {
	mu    sync.Mutex
	insts map[string]Installation
	jobs  map[string]Job
}

func NewMemStore() *MemStore {
	return &MemStore{insts: map[string]Installation{}, jobs: map[string]Job{}}
}

func (m *MemStore) PutInstallation(_ context.Context, in *Installation) error {
	m.mu.Lock()
	c := *in
	c.Repos = append([]Repo(nil), in.Repos...)
	c.PublicRepoUsers = append([]string(nil), in.PublicRepoUsers...)
	m.insts[in.ID] = c
	m.mu.Unlock()
	return nil
}

func (m *MemStore) GetInstallation(_ context.Context, id string) (*Installation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.insts[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &in, nil
}

func (m *MemStore) ListInstallations(_ context.Context, ownerID string) ([]*Installation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Installation
	for _, in := range m.insts {
		if ownerID == "" || in.OwnerID == ownerID {
			c := in
			out = append(out, &c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) DeleteInstallation(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.insts, id)
	return nil
}

func (m *MemStore) PutJob(_ context.Context, j *Job) error {
	m.mu.Lock()
	c := *j
	c.Labels = append([]string(nil), j.Labels...)
	m.jobs[j.ID] = c
	m.mu.Unlock()
	return nil
}

func (m *MemStore) GetJob(_ context.Context, id string) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &j, nil
}

func (m *MemStore) find(pred func(Job) bool) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if pred(j) {
			c := j
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) GetJobByGitHubID(_ context.Context, id int64) (*Job, error) {
	return m.find(func(j Job) bool { return j.GitHubJobID == id })
}

func (m *MemStore) GetJobByRunner(_ context.Context, name string) (*Job, error) {
	if name == "" {
		return nil, ErrNotFound
	}
	return m.find(func(j Job) bool { return j.RunnerName == name })
}

func (m *MemStore) ListJobs(_ context.Context, f JobFilter) ([]*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := func(xs []string, x string) bool {
		if len(xs) == 0 {
			return true
		}
		for _, y := range xs {
			if y == x {
				return true
			}
		}
		return false
	}
	var out []*Job
	for _, j := range m.jobs {
		ss := ""
		if j.SandboxState != nil {
			ss = *j.SandboxState
		}
		if (f.OwnerID != "" && j.OwnerID != f.OwnerID) || (f.Repo != "" && j.Repo != f.Repo) ||
			(f.Account != "" && repoOwner(j.Repo) != f.Account) || !in(f.States, j.State) ||
			!in(f.SandboxStates, ss) || j.QueuedAt.Before(f.Since) {
			continue
		}
		c := j
		out = append(out, &c)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].QueuedAt.After(out[b].QueuedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

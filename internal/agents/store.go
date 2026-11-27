package agents

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ErrNotFound is returned by Store implementations for a missing record.
var ErrNotFound = errors.New("agents: not found")

// ConversationRecord is the stored form of a conversation.
type ConversationRecord struct {
	ID                string            `json:"id"`
	SandboxID         string            `json:"sandboxId"`
	CreatedAt         time.Time         `json:"createdAt"`
	LastPromptAt      *time.Time        `json:"lastPromptAt"`
	Prompts           int               `json:"prompts"`
	LastHarness       string            `json:"lastHarness"`
	LastModel         string            `json:"lastModel"`
	LastPromptPreview string            `json:"lastPromptPreview"`
	Sessions          map[string]string `json:"sessions"`       // harness -> native session id
	SessionHarness    string            `json:"sessionHarness"` // harness whose session holds the latest turn
	Transcript        []TranscriptEntry `json:"transcript"`     // carried to another harness on a switch
}

// TranscriptEntry is one side of a finished turn.
type TranscriptEntry struct {
	Role    string `json:"role"` // user | assistant
	Harness string `json:"harness"`
	Text    string `json:"text"`
}

// RunRecord is a prompt run plus what is needed to re-attach after a shipd restart.
type RunRecord struct {
	api.PromptRun
	Prompt string `json:"prompt"`
	Cwd    string `json:"cwd"`
	// Live state of the current harness process (status running).
	PID          int      `json:"pid"`
	StdoutOffset int64    `json:"stdoutOffset"` // at a line boundary
	StderrOffset int64    `json:"stderrOffset"`
	Steers       []string `json:"steers,omitempty"` // fallback steers waiting for the next process
}

// RunFilter selects runs. Active matches queued and running runs.
type RunFilter struct {
	SandboxID      string
	ConversationID string
	Active         bool
}

// Store persists conversations and prompt runs.
type Store interface {
	PutConversation(ctx context.Context, c *ConversationRecord) error
	GetConversation(ctx context.Context, sandboxID, id string) (*ConversationRecord, error)
	ListConversations(ctx context.Context, sandboxID string) ([]*ConversationRecord, error)
	PutRun(ctx context.Context, r *RunRecord) error
	GetRun(ctx context.Context, sandboxID, promptID string) (*RunRecord, error)
	// ListRuns returns runs oldest first. An empty SandboxID matches every sandbox.
	ListRuns(ctx context.Context, f RunFilter) ([]*RunRecord, error)
}

// EventSink appends agent events. The implementation assigns ID, Seq and Timestamp when
// they are zero and returns the stored event.
type EventSink interface {
	AppendEvent(ctx context.Context, sandboxID string, ev api.Event) (api.Event, error)
}

// EventFilter selects events for GET /sandboxes/{id}/events.
type EventFilter struct {
	Types          []string
	ConversationID string
	PromptID       string
	AfterSeq       int64
	Limit          int // default 100
}

// EventReader lists events. Service.Events uses it when the sink implements it.
type EventReader interface {
	ListEvents(ctx context.Context, sandboxID string, f EventFilter) ([]api.Event, error)
}

// Match reports whether an event passes a filter (for EventReader implementations).
func (f EventFilter) Match(ev api.Event) bool {
	if ev.Seq <= f.AfterSeq {
		return false
	}
	if len(f.Types) > 0 && !contains(f.Types, ev.Type) {
		return false
	}
	if f.ConversationID != "" && (ev.ConversationID == nil || *ev.ConversationID != f.ConversationID) {
		return false
	}
	if f.PromptID != "" && (ev.TaskID == nil || *ev.TaskID != f.PromptID) {
		return false
	}
	return true
}

// ---------- in-memory implementations ----------

// MemStore is an in-memory Store.
type MemStore struct {
	mu    sync.Mutex
	convs map[string]ConversationRecord
	runs  map[string]RunRecord
	order []string // run keys in insertion order
}

func NewMemStore() *MemStore {
	return &MemStore{convs: map[string]ConversationRecord{}, runs: map[string]RunRecord{}}
}

func key(a, b string) string { return a + "/" + b }

func cloneConv(c ConversationRecord) *ConversationRecord {
	s := map[string]string{}
	for k, v := range c.Sessions {
		s[k] = v
	}
	c.Sessions = s
	c.Transcript = append([]TranscriptEntry(nil), c.Transcript...)
	return &c
}

func (m *MemStore) PutConversation(_ context.Context, c *ConversationRecord) error {
	m.mu.Lock()
	m.convs[key(c.SandboxID, c.ID)] = *cloneConv(*c)
	m.mu.Unlock()
	return nil
}

func (m *MemStore) GetConversation(_ context.Context, sandboxID, id string) (*ConversationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[key(sandboxID, id)]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneConv(c), nil
}

func (m *MemStore) ListConversations(_ context.Context, sandboxID string) ([]*ConversationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*ConversationRecord
	for _, c := range m.convs {
		if c.SandboxID == sandboxID {
			out = append(out, cloneConv(c))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) PutRun(_ context.Context, r *RunRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := key(r.SandboxID, r.PromptID)
	if _, ok := m.runs[k]; !ok {
		m.order = append(m.order, k)
	}
	c := *r
	c.Steers = append([]string(nil), r.Steers...)
	m.runs[k] = c
	return nil
}

func (m *MemStore) GetRun(_ context.Context, sandboxID, promptID string) (*RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[key(sandboxID, promptID)]
	if !ok {
		return nil, ErrNotFound
	}
	return &r, nil
}

func (m *MemStore) ListRuns(_ context.Context, f RunFilter) ([]*RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*RunRecord
	for _, k := range m.order {
		r := m.runs[k]
		if f.SandboxID != "" && r.SandboxID != f.SandboxID {
			continue
		}
		if f.ConversationID != "" && (r.ConversationID == nil || *r.ConversationID != f.ConversationID) {
			continue
		}
		if f.Active && r.Status != StatusQueued && r.Status != StatusRunning {
			continue
		}
		out = append(out, &r)
	}
	return out, nil
}

// MemEvents is an in-memory EventSink and EventReader with per-sandbox sequences.
type MemEvents struct {
	mu     sync.Mutex
	events map[string][]api.Event
	Now    func() time.Time
	notify chan struct{}
}

func NewMemEvents() *MemEvents {
	return &MemEvents{events: map[string][]api.Event{}, Now: time.Now, notify: make(chan struct{})}
}

func (m *MemEvents) AppendEvent(_ context.Context, sandboxID string, ev api.Event) (api.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.events[sandboxID]
	ev.Seq = int64(len(list) + 1)
	ev.ID = fmt.Sprintf("evt_%d", ev.Seq)
	if ev.Timestamp == 0 {
		ev.Timestamp = m.Now().UnixMilli()
	}
	m.events[sandboxID] = append(list, ev)
	close(m.notify)
	m.notify = make(chan struct{})
	return ev, nil
}

func (m *MemEvents) ListEvents(_ context.Context, sandboxID string, f EventFilter) ([]api.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	var out []api.Event
	for _, ev := range m.events[sandboxID] {
		if f.Match(ev) {
			out = append(out, ev)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

// Changed returns a channel closed at the next append (for follow=1 in tests and dev).
func (m *MemEvents) Changed() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.notify
}

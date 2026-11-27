package guest

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// cmdRecord is the persisted form of one command: the public record plus what the agent
// needs to follow it across restarts.
type cmdRecord struct {
	api.CommandRecord
	User       string `json:"user,omitempty"`
	StdoutPath string `json:"stdoutPath"`
	StderrPath string `json:"stderrPath"`
	StartTicks uint64 `json:"startTicks,omitempty"` // /proc/<pid>/stat starttime, detects pid reuse
	BootID     string `json:"bootId,omitempty"`
	OOMKilled  bool   `json:"oomKilled,omitempty"`
	TimedOut   bool   `json:"timedOut,omitempty"`
}

// History keeps one JSON file per command in dir, plus an in-memory index.
type History struct {
	dir  string
	max  int
	mu   sync.Mutex
	recs map[string]*cmdRecord
}

func OpenHistory(dir string) (*History, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	h := &History{dir: dir, max: 5000, recs: map[string]*cmdRecord{}}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var r cmdRecord
		if json.Unmarshal(b, &r) == nil && r.CommandID != "" {
			h.recs[r.CommandID] = &r
		}
	}
	return h, nil
}

func (h *History) persist(r *cmdRecord) {
	b, _ := json.Marshal(r)
	_ = writeFileAtomic(filepath.Join(h.dir, r.CommandID+".json"), b, 0o644)
}

// Add stores a new record and prunes the oldest finished ones beyond the cap.
func (h *History) Add(r *cmdRecord) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cp := *r
	h.recs[r.CommandID] = &cp
	h.persist(&cp)
	if len(h.recs) > h.max {
		h.pruneLocked()
	}
}

func (h *History) pruneLocked() {
	all := h.sortedLocked()
	for i := len(all) - 1; i >= 0 && len(h.recs) > h.max; i-- {
		r := all[i]
		if r.Status == "running" {
			continue
		}
		delete(h.recs, r.CommandID)
		_ = os.Remove(filepath.Join(h.dir, r.CommandID+".json"))
		if r.StdoutPath != "" {
			_ = os.RemoveAll(filepath.Dir(r.StdoutPath))
		}
	}
}

// Update applies fn to the record and persists it. It returns the updated copy.
func (h *History) Update(id string, fn func(*cmdRecord)) (cmdRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.recs[id]
	if !ok {
		return cmdRecord{}, false
	}
	fn(r)
	h.persist(r)
	return *r, true
}

func (h *History) Get(id string) (cmdRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.recs[id]
	if !ok {
		return cmdRecord{}, false
	}
	return *r, true
}

// ByPID returns the newest record with this process id.
func (h *History) ByPID(pid int) (cmdRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var best *cmdRecord
	for _, r := range h.recs {
		if r.ProcessID != nil && *r.ProcessID == pid {
			if best == nil || r.StartedAt.After(best.StartedAt) {
				best = r
			}
		}
	}
	if best == nil {
		return cmdRecord{}, false
	}
	return *best, true
}

// Running returns copies of every record still marked running.
func (h *History) Running() []cmdRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []cmdRecord
	for _, r := range h.recs {
		if r.Status == "running" {
			out = append(out, *r)
		}
	}
	return out
}

func (h *History) sortedLocked() []*cmdRecord {
	all := make([]*cmdRecord, 0, len(h.recs))
	for _, r := range h.recs {
		all = append(all, r)
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].StartedAt.Equal(all[j].StartedAt) {
			return all[i].StartedAt.After(all[j].StartedAt)
		}
		return all[i].CommandID > all[j].CommandID
	})
	return all
}

// List returns records newest first. mode filters on the record mode ("commands" means
// every mode except "process"); q is a case-insensitive substring of the command; cursor is
// the commandId of the last item of the previous page.
func (h *History) List(mode, q string, limit int, cursor string) ([]api.CommandRecord, *string) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	q = strings.ToLower(q)
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.sortedLocked()
	start := 0
	if cursor != "" {
		for i, r := range all {
			if r.CommandID == cursor {
				start = i + 1
				break
			}
		}
	}
	out := []api.CommandRecord{}
	var next *string
	for _, r := range all[start:] {
		if !modeMatch(mode, r.Mode) || (q != "" && !strings.Contains(strings.ToLower(r.Command), q)) {
			continue
		}
		if len(out) == limit {
			id := out[len(out)-1].CommandID
			next = &id
			break
		}
		out = append(out, r.CommandRecord)
	}
	return out, next
}

func modeMatch(filter, mode string) bool {
	switch filter {
	case "", "all":
		return true
	case "commands":
		return mode != "process"
	default:
		return filter == mode
	}
}

const idAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"

func newID(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = idAlphabet[int(b[i])%len(idAlphabet)]
	}
	return prefix + string(b)
}

// writeFileAtomic writes via a temp file and rename so readers never see partial content.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

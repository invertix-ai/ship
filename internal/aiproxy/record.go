package aiproxy

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// UsageRecord is one proxied request. Stores aggregate it per sandbox, UTC day, credential
// and model (an UPSERT adding the counters works well in SQL).
type UsageRecord struct {
	SandboxID  string
	ProfileID  string
	OwnerID    string
	Day        string // YYYY-MM-DD, UTC
	Credential string // credential kind, or "custom:<NAME>"
	Model      string
	Requests   int64
	Errors     int64
	Usage
}

// UsageRecorder receives one record per proxied request.
type UsageRecorder interface {
	RecordUsage(ctx context.Context, rec UsageRecord) error
}

// UsageFilter selects aggregated rows. Empty fields match everything.
type UsageFilter struct {
	SandboxID string
	OwnerID   string
	ProfileID string
	Since     time.Time
}

// UsageQuerier reads aggregated rows back.
type UsageQuerier interface {
	QueryUsage(ctx context.Context, f UsageFilter) ([]UsageRecord, error)
}

// MemUsage is an in-memory UsageRecorder and UsageQuerier.
type MemUsage struct {
	mu   sync.Mutex
	rows map[[6]string]*UsageRecord
}

func NewMemUsage() *MemUsage { return &MemUsage{rows: map[[6]string]*UsageRecord{}} }

func (m *MemUsage) RecordUsage(_ context.Context, r UsageRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := [6]string{r.SandboxID, r.ProfileID, r.OwnerID, r.Day, r.Credential, r.Model}
	cur := m.rows[k]
	if cur == nil {
		c := r
		m.rows[k] = &c
		return nil
	}
	cur.Requests += r.Requests
	cur.Errors += r.Errors
	cur.Input += r.Input
	cur.Output += r.Output
	cur.CacheRead += r.CacheRead
	cur.CacheWrite += r.CacheWrite
	return nil
}

func (m *MemUsage) QueryUsage(_ context.Context, f UsageFilter) ([]UsageRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	since := ""
	if !f.Since.IsZero() {
		since = f.Since.UTC().Format(time.DateOnly)
	}
	var out []UsageRecord
	for _, r := range m.rows {
		if (f.SandboxID != "" && r.SandboxID != f.SandboxID) || (f.OwnerID != "" && r.OwnerID != f.OwnerID) ||
			(f.ProfileID != "" && r.ProfileID != f.ProfileID) || r.Day < since {
			continue
		}
		out = append(out, *r)
	}
	return out, nil
}

// SinceDays returns the start of the UTC day `days-1` days ago (days <= 0 means 30).
func SinceDays(now time.Time, days int) time.Time {
	if days <= 0 {
		days = 30
	}
	d := now.UTC().Truncate(24 * time.Hour)
	return d.AddDate(0, 0, -(days - 1))
}

func addTotals(t *api.AIUsageTotals, r UsageRecord) {
	t.Requests += r.Requests
	t.Errors += r.Errors
	t.InputTokens += r.Input
	t.OutputTokens += r.Output
	t.CacheReadTokens += r.CacheRead
	t.CacheWriteTokens += r.CacheWrite
}

// rows groups records by day, credential and model, sorted newest day first.
func rows(recs []UsageRecord) ([]api.AIUsageRow, api.AIUsageTotals) {
	type key struct{ day, cred, model string }
	agg := map[key]*api.AIUsageRow{}
	var tot api.AIUsageTotals
	for _, r := range recs {
		k := key{r.Day, r.Credential, r.Model}
		row := agg[k]
		if row == nil {
			row = &api.AIUsageRow{Day: r.Day, Credential: r.Credential, Model: r.Model}
			agg[k] = row
		}
		addTotals(&row.AIUsageTotals, r)
		addTotals(&tot, r)
	}
	out := make([]api.AIUsageRow, 0, len(agg))
	for _, r := range agg {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Day != b.Day {
			return a.Day > b.Day
		}
		if a.Credential != b.Credential {
			return a.Credential < b.Credential
		}
		return a.Model < b.Model
	})
	return out, tot
}

// SandboxUsage builds the GET /sandboxes/{id}/ai-usage response from that sandbox's records.
func SandboxUsage(sandboxID string, blocked, proxied bool, since time.Time, recs []UsageRecord) api.SandboxAIUsage {
	var mine []UsageRecord
	for _, r := range recs {
		if r.SandboxID == sandboxID {
			mine = append(mine, r)
		}
	}
	rs, tot := rows(mine)
	return api.SandboxAIUsage{Envelope: api.Envelope{OK: true, Type: "ai_usage.sandbox"},
		SandboxID: sandboxID, Blocked: blocked, Proxied: proxied, Since: since, Usage: rs, Totals: tot}
}

// AccountUsage builds the GET /ai-usage response. blocked (optional) reports a sandbox's
// ai-access state; every sandbox in the records is proxied by definition.
func AccountUsage(since time.Time, recs []UsageRecord, blocked func(sandboxID string) bool) api.AIUsage {
	bySandbox := map[string][]UsageRecord{}
	for _, r := range recs {
		bySandbox[r.SandboxID] = append(bySandbox[r.SandboxID], r)
	}
	ids := make([]string, 0, len(bySandbox))
	for id := range bySandbox {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := api.AIUsage{Envelope: api.Envelope{OK: true, Type: "ai_usage.account"}, Since: since,
		Sandboxes: []api.SandboxAIUsage{}}
	for _, id := range ids {
		b := blocked != nil && blocked(id)
		s := SandboxUsage(id, b, true, since, bySandbox[id])
		s.Envelope = api.Envelope{}
		out.Sandboxes = append(out.Sandboxes, s)
	}
	out.Usage, out.Totals = rows(recs)
	return out
}

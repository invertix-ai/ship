// Package wire connects internal/agents, internal/credentials and internal/aiproxy to core:
// SQLite-backed stores for those packages (on the store kv table) and adapters implementing
// core.AgentService and core.CredentialService.
package wire

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"

	"github.com/VishiATChoudhary/ship/internal/agents"
	"github.com/VishiATChoudhary/ship/internal/aiproxy"
	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/credentials"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

const (
	nsProfile = "cred.profile" // id -> Profile JSON
	nsProxy   = "cred.proxy"   // owner -> ProxySetting JSON
	nsGitHub  = "cred.github"  // org id -> sealed token
	nsToken   = "ai.token"     // token hash -> grant JSON
	nsSbToken = "ai.sbtoken"   // sandbox id -> sealed token
	nsUsage   = "ai.usage"     // owner|sandbox|profile|day|credential|model -> UsageRecord JSON
	nsConv    = "agents.conv"  // sandbox/id -> ConversationRecord JSON
	nsRun     = "agents.run"   // sandbox/promptId -> RunRecord JSON
)

// ---------- credentials.Store ----------

type credStore struct{ st *store.Store }

func (s credStore) GetProfile(ctx context.Context, id string) (*credentials.Profile, error) {
	b, err := s.st.KVGet(ctx, nsProfile, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, credentials.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return credentials.UnmarshalProfile(b)
}

func (s credStore) ListProfiles(ctx context.Context, ownerID string) ([]*credentials.Profile, error) {
	m, err := s.st.KVList(ctx, nsProfile, "")
	if err != nil {
		return nil, err
	}
	var out []*credentials.Profile
	for _, b := range m {
		p, err := credentials.UnmarshalProfile(b)
		if err != nil {
			continue
		}
		if ownerID == "" || p.OwnerID == ownerID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s credStore) PutProfile(ctx context.Context, p *credentials.Profile) error {
	b, err := credentials.MarshalProfile(p)
	if err != nil {
		return err
	}
	return s.st.KVPut(ctx, nsProfile, p.ID, b)
}

func (s credStore) DeleteProfile(ctx context.Context, id string) error {
	return s.st.KVDelete(ctx, nsProfile, id)
}

func (s credStore) GetProxy(ctx context.Context, ownerID string) (*credentials.ProxySetting, error) {
	b, err := s.st.KVGet(ctx, nsProxy, ownerID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, credentials.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var ps credentials.ProxySetting
	return &ps, json.Unmarshal(b, &ps)
}

func (s credStore) PutProxy(ctx context.Context, ps *credentials.ProxySetting) error {
	b, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	return s.st.KVPut(ctx, nsProxy, ps.OwnerID, b)
}

// ---------- aiproxy.Resolver + usage ----------

type grantRec struct {
	SandboxID string `json:"sandboxId"`
	ProfileID string `json:"profileId"`
	OwnerID   string `json:"ownerId"`
}

type resolver struct{ c *core.Core }

func (r resolver) ResolveToken(ctx context.Context, token string) (aiproxy.Grant, error) {
	b, err := r.c.Store().KVGet(ctx, nsToken, aiproxy.HashToken(token))
	if err != nil {
		return aiproxy.Grant{}, aiproxy.ErrUnknownToken
	}
	var g grantRec
	if json.Unmarshal(b, &g) != nil {
		return aiproxy.Grant{}, aiproxy.ErrUnknownToken
	}
	sb, err := r.c.Store().GetSandbox(ctx, g.SandboxID)
	if err != nil || sb.Deleted {
		return aiproxy.Grant{}, aiproxy.ErrUnknownToken
	}
	return aiproxy.Grant{SandboxID: g.SandboxID, ProfileID: g.ProfileID, OwnerID: g.OwnerID, Blocked: sb.AIBlocked}, nil
}

type usageStore struct {
	st *store.Store
	mu sync.Mutex
}

func usageKey(r aiproxy.UsageRecord) string {
	return strings.Join([]string{r.OwnerID, r.SandboxID, r.ProfileID, r.Day, r.Credential, r.Model}, "|")
}

func (u *usageStore) RecordUsage(ctx context.Context, rec aiproxy.UsageRecord) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	k := usageKey(rec)
	cur := rec
	if b, err := u.st.KVGet(ctx, nsUsage, k); err == nil {
		var prev aiproxy.UsageRecord
		if json.Unmarshal(b, &prev) == nil {
			cur = prev
			cur.Requests += rec.Requests
			cur.Errors += rec.Errors
			cur.Input += rec.Input
			cur.Output += rec.Output
			cur.CacheRead += rec.CacheRead
			cur.CacheWrite += rec.CacheWrite
		}
	}
	b, err := json.Marshal(cur)
	if err != nil {
		return err
	}
	return u.st.KVPut(ctx, nsUsage, k, b)
}

func (u *usageStore) QueryUsage(ctx context.Context, f aiproxy.UsageFilter) ([]aiproxy.UsageRecord, error) {
	prefix := ""
	if f.OwnerID != "" {
		prefix = f.OwnerID + "|"
	}
	m, err := u.st.KVList(ctx, nsUsage, prefix)
	if err != nil {
		return nil, err
	}
	since := f.Since.UTC().Format("2006-01-02")
	var out []aiproxy.UsageRecord
	for _, b := range m {
		var r aiproxy.UsageRecord
		if json.Unmarshal(b, &r) != nil {
			continue
		}
		if (f.SandboxID != "" && r.SandboxID != f.SandboxID) || (f.ProfileID != "" && r.ProfileID != f.ProfileID) {
			continue
		}
		if !f.Since.IsZero() && r.Day < since {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, nil
}

// ---------- agents.Store ----------

type agentStore struct{ st *store.Store }

func (s agentStore) PutConversation(ctx context.Context, c *agents.ConversationRecord) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.st.KVPut(ctx, nsConv, c.SandboxID+"/"+c.ID, b)
}

func (s agentStore) GetConversation(ctx context.Context, sandboxID, id string) (*agents.ConversationRecord, error) {
	b, err := s.st.KVGet(ctx, nsConv, sandboxID+"/"+id)
	if err != nil {
		return nil, agents.ErrNotFound
	}
	var c agents.ConversationRecord
	return &c, json.Unmarshal(b, &c)
}

func (s agentStore) ListConversations(ctx context.Context, sandboxID string) ([]*agents.ConversationRecord, error) {
	m, err := s.st.KVList(ctx, nsConv, sandboxID+"/")
	if err != nil {
		return nil, err
	}
	var out []*agents.ConversationRecord
	for _, b := range m {
		var c agents.ConversationRecord
		if json.Unmarshal(b, &c) == nil {
			out = append(out, &c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s agentStore) PutRun(ctx context.Context, r *agents.RunRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.st.KVPut(ctx, nsRun, r.SandboxID+"/"+r.PromptID, b)
}

func (s agentStore) GetRun(ctx context.Context, sandboxID, promptID string) (*agents.RunRecord, error) {
	b, err := s.st.KVGet(ctx, nsRun, sandboxID+"/"+promptID)
	if err != nil {
		return nil, agents.ErrNotFound
	}
	var r agents.RunRecord
	return &r, json.Unmarshal(b, &r)
}

func (s agentStore) ListRuns(ctx context.Context, f agents.RunFilter) ([]*agents.RunRecord, error) {
	prefix := ""
	if f.SandboxID != "" {
		prefix = f.SandboxID + "/"
	}
	m, err := s.st.KVList(ctx, nsRun, prefix)
	if err != nil {
		return nil, err
	}
	var out []*agents.RunRecord
	for _, b := range m {
		var r agents.RunRecord
		if json.Unmarshal(b, &r) != nil {
			continue
		}
		if f.ConversationID != "" && (r.ConversationID == nil || *r.ConversationID != f.ConversationID) {
			continue
		}
		if f.Active && r.Status != "queued" && r.Status != "running" {
			continue
		}
		out = append(out, &r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// eventSink appends agent events to the sandbox event log through core.
type eventSink struct{ c *core.Core }

func (e eventSink) AppendEvent(ctx context.Context, sandboxID string, ev api.Event) (api.Event, error) {
	return e.c.Emit(ctx, sandboxID, ev)
}

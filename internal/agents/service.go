// Package agents runs integrated coding agents (Claude Code, Codex, pi, OpenCode, Prime
// Agent, Kimi Code, Mistral Vibe) inside sandboxes: queues prompts per conversation, starts
// harness processes through the guest agent, normalizes their output into events, keeps the
// native session of each conversation, and handles steer, interrupt and sandbox stops.
package agents

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// TurnContext is what the host supplies for each harness start.
type TurnContext struct {
	Env map[string]string // extra env (HarnessEnv output, already in /etc/ship/env is fine too)
	Cwd string            // default working directory (first repo path); "" = /home/user
}

// Host is implemented by the server.
type Host interface {
	// Guest returns a client for the sandbox's guest agent (an error if it is not live).
	Guest(ctx context.Context, sandboxID string) (Guest, error)
	// PrepareTurn checks that the provider has a usable credential (return a
	// provider_not_configured error otherwise) and returns env and default cwd.
	PrepareTurn(ctx context.Context, sandboxID, provider string) (TurnContext, error)
	// SetRunning is called when a sandbox goes from no running turn to some (true), and back.
	SetRunning(sandboxID string, running bool)
	// KeepAlive is called at turn start and every Config.KeepAliveEvery while a turn runs,
	// to push the auto-stop deadline.
	KeepAlive(sandboxID string)
}

// Config tunes the service. Zero values get defaults.
type Config struct {
	DefaultProvider string        // "claude"
	MaxParallel     int           // running turns per sandbox; 24
	KeepAliveEvery  time.Duration // 1 min
	InterruptGrace  time.Duration // INT, then TERM after this, then KILL after this again; 5 s
	ExitWait        time.Duration // after a turn reports done, wait this long for exit before TERM; 15 s
	SteerAckWait    time.Duration // native steer not taken in after a turn ends: close stdin after; 20 s
	Catalog         *Catalog
	Now             func() time.Time
	Log             *slog.Logger
}

// Service is safe for concurrent use.
type Service struct {
	store  Store
	events EventSink
	host   Host
	cfg    Config

	mu        sync.Mutex // scheduling state
	cmu       sync.Mutex // serializes conversation read-modify-write
	sandboxes map[string]*sandboxRT
	closed    bool
	wg        sync.WaitGroup
}

type sandboxRT struct {
	running int
	convs   map[string]*convRT
	waiting []string // conversation ids with queued prompts and no running turn, FIFO
}

type convRT struct {
	queue  []string // prompt ids
	active *turn
}

// NewService builds the service. Call Recover once at startup to re-attach running turns.
func NewService(store Store, events EventSink, host Host, cfg Config) *Service {
	if cfg.DefaultProvider == "" {
		cfg.DefaultProvider = "claude"
	}
	if cfg.MaxParallel <= 0 {
		cfg.MaxParallel = 24
	}
	if cfg.KeepAliveEvery <= 0 {
		cfg.KeepAliveEvery = time.Minute
	}
	if cfg.InterruptGrace <= 0 {
		cfg.InterruptGrace = 5 * time.Second
	}
	if cfg.ExitWait <= 0 {
		cfg.ExitWait = 15 * time.Second
	}
	if cfg.SteerAckWait <= 0 {
		cfg.SteerAckWait = 20 * time.Second
	}
	if cfg.Catalog == nil {
		cfg.Catalog = DefaultCatalog()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Service{store: store, events: events, host: host, cfg: cfg, sandboxes: map[string]*sandboxRT{}}
}

func randID(prefix string) string {
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func ptr[T any](v T) *T { return &v }

func preview(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}

func (s *Service) sb(id string) *sandboxRT {
	rt := s.sandboxes[id]
	if rt == nil {
		rt = &sandboxRT{convs: map[string]*convRT{}}
		s.sandboxes[id] = rt
	}
	return rt
}

func (rt *sandboxRT) conv(id string) *convRT {
	c := rt.convs[id]
	if c == nil {
		c = &convRT{}
		rt.convs[id] = c
	}
	return c
}

func (s *Service) emit(ctx context.Context, sandboxID, promptID, convID, typ string, data map[string]any) {
	ev := api.Event{Type: typ, Timestamp: s.cfg.Now().UnixMilli(), Data: data}
	if promptID != "" {
		ev.TaskID = ptr(promptID)
	}
	if convID != "" {
		ev.ConversationID = ptr(convID)
	}
	if ev.Data == nil {
		ev.Data = map[string]any{}
	}
	if _, err := s.events.AppendEvent(context.WithoutCancel(ctx), sandboxID, ev); err != nil {
		s.cfg.Log.Warn("agents: append event", "sandbox", sandboxID, "type", typ, "err", err)
	}
}

// ---------- Prompt ----------

// Prompt validates and queues a prompt. The turn starts when its conversation is free and
// the sandbox is under its parallel cap.
func (s *Service) Prompt(ctx context.Context, sandboxID string, req api.PromptRequest) (api.PromptRun, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return api.PromptRun{}, errf(400, "invalid_prompt", "prompt is empty")
	}
	conv, err := s.pickConversation(ctx, sandboxID, req.New, req.ConversationID)
	if err != nil {
		return api.PromptRun{}, err
	}
	provider := req.Provider
	if provider == "" {
		provider = firstNonEmpty(conv.LastHarness, s.cfg.DefaultProvider)
	}
	h, ok := LookupHarness(provider)
	if !ok {
		return api.PromptRun{}, errf(400, "unknown_provider", "unknown provider %q", provider)
	}
	model := ""
	if req.Model != nil && *req.Model != "" {
		model = *req.Model
	} else if conv.LastHarness == h.ID && conv.LastModel != "" {
		model = conv.LastModel
	} else {
		model = s.cfg.Catalog.DefaultModel(h.ID)
	}
	effort := ""
	if req.ReasoningEffort != nil {
		effort = *req.ReasoningEffort
	}
	fast := req.Fast != nil && *req.Fast
	speed := req.Speed
	if speed == "" && fast {
		speed = "fast"
	}
	switch speed {
	case "", "standard", "fast", "ultrafast":
	default:
		return api.PromptRun{}, errf(400, "invalid_speed", "speed is standard, fast or ultrafast")
	}
	if err := s.cfg.Catalog.Validate(h.ID, model, effort, fast, speed); err != nil {
		return api.PromptRun{}, err
	}
	if _, err := s.host.PrepareTurn(ctx, sandboxID, h.ID); err != nil {
		return api.PromptRun{}, err
	}

	now := s.cfg.Now().UTC()
	id := randID("")
	run := &RunRecord{PromptRun: api.PromptRun{ID: "run_" + id, PromptID: "prm_" + id, SandboxID: sandboxID,
		Status: StatusQueued, CreatedAt: now, Provider: h.ID, Model: ptr(model), Speed: speed,
		ConversationID: ptr(conv.ID)}, Prompt: req.Prompt, Cwd: req.Cwd}
	if effort != "" {
		run.ReasoningEffort = ptr(effort)
	}
	if req.Fast != nil {
		run.Fast = ptr(*req.Fast)
	}

	s.cmu.Lock()
	if fresh, err := s.store.GetConversation(ctx, sandboxID, conv.ID); err == nil {
		conv = fresh
	}
	conv.Prompts++
	conv.LastPromptAt = &now
	conv.LastHarness = h.ID
	conv.LastModel = model
	conv.LastPromptPreview = preview(req.Prompt)
	err = s.store.PutConversation(ctx, conv)
	s.cmu.Unlock()
	if err != nil {
		return api.PromptRun{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return api.PromptRun{}, errf(503, "shutting_down", "shipd is shutting down")
	}
	if err := s.store.PutRun(ctx, run); err != nil {
		return api.PromptRun{}, err
	}
	s.emit(ctx, sandboxID, run.PromptID, conv.ID, "prompt.queued", map[string]any{
		"prompt": req.Prompt, "provider": h.ID, "model": model, "status": StatusQueued})
	rt := s.sb(sandboxID)
	c := rt.conv(conv.ID)
	c.queue = append(c.queue, run.PromptID)
	if c.active == nil && !contains(rt.waiting, conv.ID) {
		rt.waiting = append(rt.waiting, conv.ID)
	}
	s.scheduleLocked(sandboxID)
	return run.PromptRun, nil
}

// pickConversation returns a new conversation, the named one, or the current one.
func (s *Service) pickConversation(ctx context.Context, sandboxID string, isNew bool, id *string) (*ConversationRecord, error) {
	if id != nil && *id != "" {
		c, err := s.store.GetConversation(ctx, sandboxID, *id)
		if errors.Is(err, ErrNotFound) {
			return nil, errf(404, "conversation_not_found", "no conversation %q on this sandbox", *id)
		}
		return c, err
	}
	if !isNew {
		if c, err := s.current(ctx, sandboxID); err != nil || c != nil {
			return c, err
		}
	}
	return &ConversationRecord{ID: randID("conv_"), SandboxID: sandboxID, CreatedAt: s.cfg.Now().UTC(),
		Sessions: map[string]string{}}, nil
}

// current is the most recently prompted conversation (nil when there is none).
func (s *Service) current(ctx context.Context, sandboxID string) (*ConversationRecord, error) {
	cs, err := s.store.ListConversations(ctx, sandboxID)
	if err != nil || len(cs) == 0 {
		return nil, err
	}
	sort.SliceStable(cs, func(i, j int) bool { return lastAt(cs[i]).After(lastAt(cs[j])) })
	return cs[0], nil
}

func lastAt(c *ConversationRecord) time.Time {
	if c.LastPromptAt != nil {
		return *c.LastPromptAt
	}
	return c.CreatedAt
}

// scheduleLocked starts waiting conversations while the sandbox is under its cap.
func (s *Service) scheduleLocked(sandboxID string) {
	rt := s.sandboxes[sandboxID]
	if rt == nil || s.closed {
		return
	}
	for len(rt.waiting) > 0 && rt.running < s.cfg.MaxParallel {
		convID := rt.waiting[0]
		rt.waiting = rt.waiting[1:]
		c := rt.conv(convID)
		if c.active != nil || len(c.queue) == 0 {
			continue
		}
		promptID := c.queue[0]
		c.queue = c.queue[1:]
		t := s.newTurn(sandboxID, convID, promptID)
		c.active = t
		rt.running++
		if rt.running == 1 {
			s.host.SetRunning(sandboxID, true)
		}
		s.wg.Add(1)
		go s.runTurn(t, false)
	}
}

// turnDone releases the conversation and the parallel slot.
func (s *Service) turnDone(t *turn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rt := s.sandboxes[t.sandboxID]
	if rt == nil {
		return
	}
	c := rt.conv(t.convID)
	if c.active == t {
		c.active = nil
		rt.running--
		if rt.running == 0 {
			s.host.SetRunning(t.sandboxID, false)
		}
		if len(c.queue) > 0 && !contains(rt.waiting, t.convID) {
			rt.waiting = append(rt.waiting, t.convID)
		}
	}
	s.scheduleLocked(t.sandboxID)
}

// ---------- Steer ----------

// Steer sends a message to the running turn of a conversation (the most recent running one
// when conversation is nil).
func (s *Service) Steer(ctx context.Context, sandboxID string, req api.SteerRequest) (api.SteerResponse, error) {
	if strings.TrimSpace(req.Message) == "" {
		return api.SteerResponse{}, errf(400, "invalid_message", "message is empty")
	}
	s.mu.Lock()
	var t *turn
	if rt := s.sandboxes[sandboxID]; rt != nil {
		if req.Conversation != nil && *req.Conversation != "" {
			if c := rt.convs[*req.Conversation]; c != nil {
				t = c.active
			}
		} else {
			for _, c := range rt.convs {
				if c.active != nil && (t == nil || c.active.started.After(t.started)) {
					t = c.active
				}
			}
		}
	}
	s.mu.Unlock()
	if t == nil {
		return api.SteerResponse{}, errf(409, "no_running_turn", "the conversation has no running turn; use prompt to start one")
	}
	mode, err := t.steer(ctx, req.Message)
	if err != nil {
		return api.SteerResponse{}, err
	}
	s.emit(ctx, sandboxID, t.promptID, t.convID, "steer.accepted", map[string]any{
		"message": req.Message, "mode": mode, "native": mode == "native"})
	return api.SteerResponse{Envelope: api.Envelope{OK: true, Type: "prompt.steered"}, ID: sandboxID,
		ConversationID: t.convID, PromptID: t.promptID, Native: mode == "native", Mode: mode, Status: "steered"}, nil
}

// ---------- Interrupt ----------

// Interrupt stops the running turn and drops the queued prompts of one conversation, or of
// every conversation when conversation is "". It returns how many prompts it stopped.
func (s *Service) Interrupt(ctx context.Context, sandboxID, conversation string) (int, error) {
	var turns []*turn
	var dropped []string
	s.mu.Lock()
	if rt := s.sandboxes[sandboxID]; rt != nil {
		for id, c := range rt.convs {
			if conversation != "" && id != conversation {
				continue
			}
			if c.active != nil {
				turns = append(turns, c.active)
			}
			dropped = append(dropped, c.queue...)
			c.queue = nil
		}
	}
	s.mu.Unlock()
	if conversation != "" && len(turns) == 0 && len(dropped) == 0 {
		if _, err := s.store.GetConversation(ctx, sandboxID, conversation); errors.Is(err, ErrNotFound) {
			return 0, errf(404, "conversation_not_found", "no conversation %q on this sandbox", conversation)
		}
	}
	for _, id := range dropped {
		s.finishQueued(ctx, sandboxID, id, StatusInterrupted, "interrupted before it started")
	}
	for _, t := range turns {
		t.interrupt(false)
	}
	return len(turns) + len(dropped), nil
}

func (s *Service) finishQueued(ctx context.Context, sandboxID, promptID, status, msg string) {
	r, err := s.store.GetRun(ctx, sandboxID, promptID)
	if err != nil || r.Done {
		return
	}
	now := s.cfg.Now().UTC()
	r.Status, r.Done, r.FinishedAt = status, true, &now
	if msg != "" {
		r.Error = ptr(msg)
	}
	conv := ""
	if r.ConversationID != nil {
		conv = *r.ConversationID
	}
	s.emit(ctx, sandboxID, promptID, conv, "turn.interrupted", map[string]any{"reason": msg})
	_ = s.store.PutRun(ctx, r)
}

// SandboxStopped marks every queued and running prompt of a sandbox interrupted (the machine
// is going away). Conversations keep their sessions, so a later prompt resumes them.
func (s *Service) SandboxStopped(ctx context.Context, sandboxID string) {
	var turns []*turn
	var dropped []string
	s.mu.Lock()
	if rt := s.sandboxes[sandboxID]; rt != nil {
		for _, c := range rt.convs {
			if c.active != nil {
				turns = append(turns, c.active)
			}
			dropped = append(dropped, c.queue...)
			c.queue = nil
		}
		rt.waiting = nil
	}
	s.mu.Unlock()
	for _, id := range dropped {
		s.finishQueued(ctx, sandboxID, id, StatusInterrupted, "sandbox stopped")
	}
	for _, t := range turns {
		t.interrupt(true)
	}
	for _, t := range turns {
		<-t.done
	}
}

// Running reports whether a sandbox has a running turn.
func (s *Service) Running(sandboxID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rt := s.sandboxes[sandboxID]
	return rt != nil && rt.running > 0
}

// ---------- reads ----------

// Conversations lists the conversations of a sandbox, newest first.
func (s *Service) Conversations(ctx context.Context, sandboxID string) (api.ConversationList, error) {
	cs, err := s.store.ListConversations(ctx, sandboxID)
	if err != nil {
		return api.ConversationList{}, err
	}
	sort.SliceStable(cs, func(i, j int) bool { return lastAt(cs[i]).After(lastAt(cs[j])) })
	s.mu.Lock()
	rt := s.sandboxes[sandboxID]
	out := api.ConversationList{Envelope: api.Envelope{OK: true, Type: "conversation.list"}, ID: sandboxID,
		Conversations: []api.Conversation{}}
	for i, c := range cs {
		v := api.Conversation{ID: c.ID, CreatedAt: c.CreatedAt, LastPromptAt: c.LastPromptAt, Prompts: c.Prompts, Current: i == 0}
		if c.LastHarness != "" {
			v.LastHarness = ptr(c.LastHarness)
		}
		if c.LastModel != "" {
			v.LastModel = ptr(c.LastModel)
		}
		if c.LastPromptPreview != "" {
			v.LastPromptPreview = ptr(c.LastPromptPreview)
		}
		if rt != nil && rt.convs[c.ID] != nil && rt.convs[c.ID].active != nil {
			v.Running = true
		}
		out.Conversations = append(out.Conversations, v)
	}
	s.mu.Unlock()
	return out, nil
}

// GetPrompt returns one prompt run (GET /sandboxes/{id}/prompts/{promptId}).
func (s *Service) GetPrompt(ctx context.Context, sandboxID, promptID string) (api.PromptRun, error) {
	r, err := s.store.GetRun(ctx, sandboxID, promptID)
	if errors.Is(err, ErrNotFound) {
		return api.PromptRun{}, errf(404, "prompt_not_found", "no prompt %q on this sandbox", promptID)
	}
	if err != nil {
		return api.PromptRun{}, err
	}
	return r.PromptRun, nil
}

// Events lists agent events when the sink can read them back.
func (s *Service) Events(ctx context.Context, sandboxID string, f EventFilter) ([]api.Event, error) {
	r, ok := s.events.(EventReader)
	if !ok {
		return nil, errors.New("agents: event sink cannot list events")
	}
	return r.ListEvents(ctx, sandboxID, f)
}

// ProviderModels returns the catalog; connected and proxied fill ProviderInfo.Configured.
func (s *Service) ProviderModels(connected []string, proxied bool) api.ProviderModels {
	return s.cfg.Catalog.ProviderModels(connected, proxied)
}

// ---------- lifecycle ----------

// Recover re-attaches turns that were running when shipd stopped (from their saved stream
// offsets) and re-queues queued prompts. Call once at startup.
func (s *Service) Recover(ctx context.Context) error {
	runs, err := s.store.ListRuns(ctx, RunFilter{Active: true})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range runs {
		conv := ""
		if r.ConversationID != nil {
			conv = *r.ConversationID
		}
		rt := s.sb(r.SandboxID)
		c := rt.conv(conv)
		if r.Status == StatusRunning && r.PID > 0 && c.active == nil {
			t := s.newTurn(r.SandboxID, conv, r.PromptID)
			c.active = t
			rt.running++
			if rt.running == 1 {
				s.host.SetRunning(r.SandboxID, true)
			}
			s.wg.Add(1)
			go s.runTurn(t, true)
			continue
		}
		if r.Status == StatusRunning { // no process to attach to: run it again
			r.Status = StatusQueued
			_ = s.store.PutRun(ctx, r)
		}
		c.queue = append(c.queue, r.PromptID)
		if c.active == nil && !contains(rt.waiting, conv) {
			rt.waiting = append(rt.waiting, conv)
		}
	}
	for id := range s.sandboxes {
		s.scheduleLocked(id)
	}
	return nil
}

// Close detaches from every running turn without changing its state (the harness processes
// keep running in the sandboxes; Recover re-attaches after a restart) and waits.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	var turns []*turn
	for _, rt := range s.sandboxes {
		for _, c := range rt.convs {
			if c.active != nil {
				turns = append(turns, c.active)
			}
		}
	}
	s.mu.Unlock()
	for _, t := range turns {
		t.detach()
	}
	s.wg.Wait()
}

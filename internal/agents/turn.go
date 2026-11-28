package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// turn is one prompt run in flight. It may span several harness processes: a fallback
// steer interrupts the process and resumes the session with the steer text.
type turn struct {
	s                           *Service
	sandboxID, convID, promptID string
	started                     time.Time
	ctx                         context.Context
	cancel                      context.CancelFunc
	done                        chan struct{}

	mu           sync.Mutex
	h            *Harness
	guest        Guest
	pid          int
	stdinClosed  bool
	written      int  // user messages written to stdin of this process (prompt + native steers)
	acks         int  // user messages the harness took in
	terminalSeen bool // this process reported its turn done
	steers       []string
	restart      bool // interrupted to apply fallback steers
	interrupted  bool
	stopped      bool
	detached     bool
	exited       bool
	stderrTail   []byte
}

func (s *Service) newTurn(sandboxID, convID, promptID string) *turn {
	ctx, cancel := context.WithCancel(context.Background())
	return &turn{s: s, sandboxID: sandboxID, convID: convID, promptID: promptID, started: s.cfg.Now(),
		ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

// acc accumulates results over the processes of one turn.
type acc struct {
	usage    api.TokenUsage
	hasUsage bool
	result   string
	failed   string // error of the last process's turn, "" if none
	terminal bool   // the last process reported a terminal event
}

func (a *acc) add(o Out) {
	a.terminal = true
	if u, ok := o.Data["usage"].(map[string]any); ok {
		a.hasUsage = true
		a.usage.InputTokens += anyInt(u["inputTokens"])
		a.usage.OutputTokens += anyInt(u["outputTokens"])
		a.usage.CacheReadTokens += anyInt(u["cacheReadTokens"])
		a.usage.CacheWriteTokens += anyInt(u["cacheWriteTokens"])
		if c, ok := u["costUsd"].(float64); ok {
			a.usage.CostUSD += c
		}
	}
	if o.Type == "turn.failed" {
		a.failed = firstNonEmpty(str(o.Data, "error"), "the harness reported an error")
		return
	}
	a.failed = ""
	if r := str(o.Data, "result"); r != "" {
		a.result = r
	}
}

func anyInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	}
	return 0
}

func (s *Service) updateConv(ctx context.Context, sandboxID, convID string, fn func(c *ConversationRecord)) (*ConversationRecord, error) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	c, err := s.store.GetConversation(ctx, sandboxID, convID)
	if err != nil {
		return nil, err
	}
	if c.Sessions == nil {
		c.Sessions = map[string]string{}
	}
	fn(c)
	return c, s.store.PutConversation(ctx, c)
}

func (s *Service) runTurn(t *turn, reattach bool) {
	defer s.wg.Done()
	defer close(t.done)
	defer s.turnDone(t)
	ctx := t.ctx
	bg := context.WithoutCancel(ctx)

	run, err := s.store.GetRun(bg, t.sandboxID, t.promptID)
	if err != nil {
		s.cfg.Log.Error("agents: load run", "prompt", t.promptID, "err", err)
		return
	}
	conv, err := s.store.GetConversation(bg, t.sandboxID, t.convID)
	if err != nil {
		s.failRun(bg, t, run, "conversation not found")
		return
	}
	h, ok := LookupHarness(run.Provider)
	if !ok {
		s.failRun(bg, t, run, "unknown provider "+run.Provider)
		return
	}
	guest, err := s.host.Guest(ctx, t.sandboxID)
	if err != nil {
		if reattach {
			t.stopped = true // the machine is gone; the harness process went with it
			s.finalize(bg, t, run, h, &acc{}, -1, nil)
			return
		}
		s.failRun(bg, t, run, "sandbox not reachable: "+err.Error())
		return
	}
	t.mu.Lock()
	t.h, t.guest = h, guest
	t.mu.Unlock()

	stopKeep := make(chan struct{})
	defer close(stopKeep)
	go func() {
		tick := time.NewTicker(s.cfg.KeepAliveEvery)
		defer tick.Stop()
		for {
			s.host.KeepAlive(t.sandboxID)
			select {
			case <-tick.C:
			case <-stopKeep:
				return
			}
		}
	}()

	if !reattach {
		run.Status = StatusRunning
		_ = s.store.PutRun(bg, run)
		s.emit(bg, t.sandboxID, t.promptID, t.convID, "turn.started", map[string]any{
			"provider": h.ID, "model": deref(run.Model), "status": StatusRunning})
	}
	if len(run.Steers) > 0 { // fallback steers saved before a restart
		t.steers = append(t.steers, run.Steers...)
		run.Steers = nil
	}

	a := &acc{}
	spec := s.turnSpec(conv, h, run, run.Prompt)
	first := true
	exit := 0
	var ferr error
	for {
		if reattach && first {
			t.mu.Lock()
			t.pid, t.written, t.stdinClosed = run.PID, 1, !h.CloseOnDone
			t.mu.Unlock()
		} else if err := s.startProcess(t, run, conv, h, spec); err != nil {
			a.failed = err.Error()
			a.terminal = true
			break
		}
		first = false
		parser := h.NewParser()
		a.terminal = false
		exit, ferr = s.follow(t, run, h, parser, a)
		t.mu.Lock()
		t.exited = true
		quit := t.stopped || t.detached || t.interrupted
		t.mu.Unlock()
		if f, ok := parser.(Finisher); ok && !a.terminal && ferr == nil && !quit {
			for _, o := range f.Finish(exit) {
				s.handleOut(bg, t, run, h, a, o)
			}
		}
		t.mu.Lock()
		if quit || ferr != nil || len(t.steers) == 0 {
			t.mu.Unlock()
			break
		}
		steers := t.steers
		t.steers, t.restart, t.exited, t.terminalSeen = nil, false, false, false
		t.mu.Unlock()
		conv, _ = s.store.GetConversation(bg, t.sandboxID, t.convID)
		spec = s.turnSpec(conv, h, run, continuation(steers, run.Prompt, conv.SessionHarness == h.ID && conv.Sessions[h.ID] != ""))
	}
	s.finalize(bg, t, run, h, a, exit, ferr)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func continuation(steers []string, original string, hasSession bool) string {
	msg := "Continue what you were doing, with this new instruction from the user:\n\n" + strings.Join(steers, "\n\n")
	if !hasSession {
		msg = "Your task:\n\n" + original + "\n\nYou were interrupted while working on it. " + msg
	}
	return msg
}

const maxTranscript = 40 << 10

// turnSpec picks the native session to resume, or carries the transcript to a new session
// when the conversation switched harness (or the harness never reported a session).
func (s *Service) turnSpec(conv *ConversationRecord, h *Harness, run *RunRecord, prompt string) TurnSpec {
	spec := TurnSpec{Prompt: prompt, Model: deref(run.Model), Effort: deref(run.ReasoningEffort), Speed: run.Speed}
	spec.Fast = run.Fast != nil && *run.Fast
	if conv.SessionHarness == h.ID && conv.Sessions[h.ID] != "" {
		spec.SessionID = conv.Sessions[h.ID]
		return spec
	}
	if len(conv.Transcript) > 0 {
		var b strings.Builder
		for _, e := range conv.Transcript {
			who := "user"
			if e.Role == "assistant" {
				who = "assistant (" + e.Harness + ")"
			}
			fmt.Fprintf(&b, "[%s]: %s\n\n", who, e.Text)
		}
		tr := b.String()
		if len(tr) > maxTranscript {
			tr = "…" + tr[len(tr)-maxTranscript:]
		}
		spec.Prompt = "This conversation started earlier, possibly with another coding agent. The transcript so far:\n\n" +
			tr + "Continue from there. New request:\n\n" + prompt
	}
	if h.ChosenSession {
		spec.NewSessionID = newUUID()
	}
	return spec
}

func (s *Service) startProcess(t *turn, run *RunRecord, conv *ConversationRecord, h *Harness, spec TurnSpec) error {
	ctx := t.ctx
	tc, err := s.host.PrepareTurn(ctx, t.sandboxID, h.ID)
	if err != nil {
		return err
	}
	inv := h.Build(spec)
	env := map[string]string{}
	for k, v := range tc.Env {
		env[k] = v
	}
	for k, v := range inv.Env {
		env[k] = v
	}
	cwd := firstNonEmpty(run.Cwd, tc.Cwd, agentapi.HomeDir)
	det, err := t.guest.Exec(ctx, api.CommandRequest{Command: inv.Command, Cwd: cwd, Env: env, User: agentapi.DefaultUser,
		Detached: true, Stdin: inv.Stdin, KeepStdin: inv.KeepStdin})
	if err != nil {
		return fmt.Errorf("start %s: %w", h.Binary, err)
	}
	pid := det.ProcessID
	if pid == 0 {
		pid = det.PID
	}
	if h.ChosenSession && spec.SessionID == "" && spec.NewSessionID != "" {
		_, _ = s.updateConv(context.WithoutCancel(ctx), t.sandboxID, t.convID, func(c *ConversationRecord) {
			c.Sessions[h.ID], c.SessionHarness = spec.NewSessionID, h.ID
		})
	}
	t.mu.Lock()
	t.pid, t.written, t.acks, t.stdinClosed, t.terminalSeen, t.exited = pid, 1, 0, !inv.KeepStdin, false, false
	t.stderrTail = nil
	late := t.interrupted || t.stopped
	t.mu.Unlock()
	run.PID, run.StdoutOffset, run.StderrOffset = pid, 0, 0
	_ = s.store.PutRun(context.WithoutCancel(ctx), run)
	if late { // interrupted while starting
		go t.killSeq(false)
	}
	return nil
}

// follow reads the attach stream until the process exits, re-attaching from saved offsets
// when the stream breaks.
func (s *Service) follow(t *turn, run *RunRecord, h *Harness, p Parser, a *acc) (int, error) {
	bg := context.WithoutCancel(t.ctx)
	off, eoff := run.StdoutOffset, run.StderrOffset
	var buf []byte
	lastSave := time.Now()
	fails := 0
	for {
		st, err := t.guest.Stream(t.ctx, t.pid, off, eoff)
		reconnect := false
		if err == nil {
			for !reconnect {
				ev, err := st.Next()
				if err != nil {
					break
				}
				fails = 0
				switch ev.Type {
				case "stdout":
					buf = append(buf, ev.Data...)
					off = nextOff(ev, off)
					for {
						i := bytes.IndexByte(buf, '\n')
						if i < 0 {
							break
						}
						s.handleLine(bg, t, run, h, p, a, buf[:i])
						buf = buf[i+1:]
					}
				case "stderr":
					t.mu.Lock()
					t.stderrTail = append(t.stderrTail, ev.Data...)
					if len(t.stderrTail) > 4096 {
						t.stderrTail = t.stderrTail[len(t.stderrTail)-4096:]
					}
					t.mu.Unlock()
					eoff = nextOff(ev, eoff)
				case "exit":
					if len(bytes.TrimSpace(buf)) > 0 {
						s.handleLine(bg, t, run, h, p, a, buf)
					}
					st.Close()
					code := -1
					if ev.ExitCode != nil {
						code = *ev.ExitCode
					}
					return code, nil
				case "reconnect": // the agent ends long attaches; attach again from our offsets
					reconnect = true
				case "error":
					if ev.Status == "lost" || ev.Error == "process_not_found" {
						st.Close()
						return -1, errors.New(firstNonEmpty(ev.Message, ev.Error, "process lost"))
					}
				}
				if time.Since(lastSave) > time.Second {
					run.StdoutOffset, run.StderrOffset = off-int64(len(buf)), eoff
					_ = s.store.PutRun(bg, run)
					lastSave = time.Now()
				}
			}
			st.Close()
		}
		if reconnect && t.ctx.Err() == nil {
			continue
		}
		if t.ctx.Err() != nil {
			run.StdoutOffset, run.StderrOffset = off-int64(len(buf)), eoff
			_ = s.store.PutRun(bg, run)
			return -1, t.ctx.Err()
		}
		fails++
		if fails > 8 {
			if err == nil {
				err = errors.New("attach stream keeps closing")
			}
			return -1, err
		}
		select {
		case <-time.After(time.Duration(fails) * 250 * time.Millisecond):
		case <-t.ctx.Done():
		}
	}
}

func nextOff(ev api.CommandStreamEvent, cur int64) int64 {
	if ev.NextOffset > 0 {
		return ev.NextOffset
	}
	return cur + int64(len(ev.Data))
}

func (s *Service) handleLine(ctx context.Context, t *turn, run *RunRecord, h *Harness, p Parser, a *acc, line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	if !json.Valid(line) {
		s.emit(ctx, t.sandboxID, t.promptID, t.convID, "raw", map[string]any{"text": string(line), "provider": h.ID})
		return
	}
	for _, o := range p.Parse(line) {
		s.handleOut(ctx, t, run, h, a, o)
	}
}

func (s *Service) handleOut(ctx context.Context, t *turn, run *RunRecord, h *Harness, a *acc, o Out) {
	switch o.Type {
	case outSession:
		id := str(o.Data, "id")
		if id == "" {
			return
		}
		_, _ = s.updateConv(ctx, t.sandboxID, t.convID, func(c *ConversationRecord) {
			c.Sessions[h.ID], c.SessionHarness = id, h.ID
		})
	case outAck:
		t.mu.Lock()
		t.acks++
		if t.terminalSeen && t.acks > 1 {
			t.terminalSeen = false // a steer started a continued turn in the same session
		}
		t.mu.Unlock()
	case outReply:
		t.mu.Lock()
		g, pid, closed := t.guest, t.pid, t.stdinClosed
		t.mu.Unlock()
		if data := str(o.Data, "stdin"); data != "" && !closed && g != nil {
			if err := g.Stdin(ctx, pid, api.StdinRequest{Data: data}); err != nil {
				s.cfg.Log.Warn("agents: reply to harness", "prompt", t.promptID, "err", err)
			}
		}
	case "turn.completed", "turn.failed":
		a.add(o)
		t.onTerminal()
	default:
		if o.Data == nil {
			o.Data = map[string]any{}
		}
		o.Data["provider"] = h.ID
		s.emit(ctx, t.sandboxID, t.promptID, t.convID, o.Type, o.Data)
	}
}

// onTerminal runs when the process reports its turn done: stream-input harnesses get their
// stdin closed (once every steer was taken in), and a process that does not exit soon is
// stopped.
func (t *turn) onTerminal() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.terminalSeen = true
	if !t.h.CloseOnDone {
		go t.exitWatchdog()
		return
	}
	if t.stdinClosed {
		return
	}
	if t.acks >= t.written {
		t.closeStdinLocked()
		return
	}
	written := t.written
	time.AfterFunc(t.s.cfg.SteerAckWait, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.terminalSeen && !t.stdinClosed && !t.exited && t.written == written {
			t.closeStdinLocked()
		}
	})
}

func (t *turn) closeStdinLocked() {
	t.stdinClosed = true
	g, pid := t.guest, t.pid
	go func() {
		_ = g.Stdin(context.Background(), pid, api.StdinRequest{Close: true})
	}()
	go t.exitWatchdog()
}

func (t *turn) exitWatchdog() {
	select {
	case <-time.After(t.s.cfg.ExitWait):
	case <-t.done:
		return
	}
	t.mu.Lock()
	exited := t.exited
	t.mu.Unlock()
	if !exited {
		t.killSeq(true)
	}
}

// killSeq signals the harness: INT (skipped when fromTerm), then TERM, then KILL, each after
// InterruptGrace while the process is still alive.
func (t *turn) killSeq(fromTerm bool) {
	sigs := []string{"INT", "TERM", "KILL"}
	if fromTerm {
		sigs = sigs[1:]
	}
	for i, sig := range sigs {
		t.mu.Lock()
		g, pid, exited := t.guest, t.pid, t.exited
		t.mu.Unlock()
		if exited || g == nil || pid == 0 {
			return
		}
		_ = g.Signal(context.Background(), pid, sig)
		if i == len(sigs)-1 {
			return
		}
		select {
		case <-time.After(t.s.cfg.InterruptGrace):
		case <-t.done:
			return
		}
	}
}

// steer delivers a message: natively on stdin, or by restarting the process on the same
// session with the message (fallback), or after the process ends (late).
func (t *turn) steer(ctx context.Context, msg string) (string, error) {
	t.mu.Lock()
	if t.interrupted || t.stopped || t.detached {
		t.mu.Unlock()
		return "", errf(409, "no_running_turn", "the turn is stopping")
	}
	h := t.h
	if h != nil && h.NativeSteer && !t.stdinClosed && t.pid > 0 {
		t.written++
		g, pid := t.guest, t.pid
		late := t.terminalSeen
		t.mu.Unlock()
		err := g.Stdin(ctx, pid, api.StdinRequest{Data: h.SteerInput(msg)})
		if err == nil {
			if late {
				return "native-continued", nil
			}
			return "native", nil
		}
		// stdin is gone (for example stdin_closed after a guest agent restart): fall back to
		// interrupt and resume with the steer text.
		t.mu.Lock()
		t.written--
		t.stdinClosed = true
		if t.interrupted || t.stopped || t.detached {
			t.mu.Unlock()
			return "", errf(409, "no_running_turn", "the turn is stopping")
		}
	}
	t.steers = append(t.steers, msg)
	mode := "late"
	restart := false
	if h != nil && t.pid > 0 && !t.terminalSeen && !t.restart && !t.exited {
		t.restart, restart, mode = true, true, "fallback"
	}
	if h == nil || t.pid == 0 {
		mode = "fallback" // not started yet: the process will start with the steer queued after
	}
	t.mu.Unlock()
	if restart {
		go t.killSeq(false)
	}
	return mode, nil
}

// interrupt stops the turn. stopped means the sandbox is stopping.
func (t *turn) interrupt(stopped bool) {
	t.mu.Lock()
	if stopped {
		t.stopped = true
	} else {
		t.interrupted = true
	}
	t.steers = nil
	g, pid := t.guest, t.pid
	t.mu.Unlock()
	if stopped {
		if g != nil && pid > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = g.Signal(ctx, pid, "INT")
			cancel()
		}
		t.cancel()
		return
	}
	go t.killSeq(false)
}

func (t *turn) detach() {
	t.mu.Lock()
	t.detached = true
	t.mu.Unlock()
	t.cancel()
}

func (s *Service) failRun(ctx context.Context, t *turn, run *RunRecord, msg string) {
	s.finalize(ctx, t, run, nil, &acc{failed: msg, terminal: true}, -1, nil)
}

func (s *Service) finalize(ctx context.Context, t *turn, run *RunRecord, h *Harness, a *acc, exit int, ferr error) {
	t.mu.Lock()
	detached, stopped, interrupted := t.detached, t.stopped, t.interrupted
	tail := strings.TrimSpace(string(t.stderrTail))
	t.mu.Unlock()
	if detached {
		return // left running for Recover after a restart
	}
	status, errMsg := StatusFinished, ""
	switch {
	case stopped:
		status, errMsg = StatusInterrupted, "sandbox stopped"
	case interrupted:
		status = StatusInterrupted
	case a.failed != "":
		status, errMsg = StatusFailed, a.failed
		// Harnesses such as Mistral Vibe report setup errors only on stderr.
		if exit != 0 && tail != "" && !strings.Contains(errMsg, tail) {
			errMsg += ": " + lastLines(tail, 500)
		}
	case ferr != nil:
		status, errMsg = StatusFailed, "lost the harness process: "+ferr.Error()
	case a.terminal || exit == 0:
	default:
		status, errMsg = StatusFailed, fmt.Sprintf("the harness exited with code %d", exit)
		if tail != "" {
			errMsg += ": " + lastLines(tail, 500)
		}
	}
	now := s.cfg.Now().UTC()
	run.Status, run.Done, run.FinishedAt, run.PID, run.Steers = status, true, &now, 0, nil
	if errMsg != "" {
		run.Error = ptr(errMsg)
	}
	if a.result != "" {
		run.Result = ptr(a.result)
	}
	if a.hasUsage {
		u := a.usage
		run.Usage = &u
	}

	harness := run.Provider
	if h != nil {
		harness = h.ID
	}
	_, _ = s.updateConv(ctx, t.sandboxID, t.convID, func(c *ConversationRecord) {
		c.Transcript = append(c.Transcript, TranscriptEntry{Role: "user", Harness: harness, Text: clip(run.Prompt)})
		if a.result != "" {
			c.Transcript = append(c.Transcript, TranscriptEntry{Role: "assistant", Harness: harness, Text: clip(a.result)})
		}
		if n := len(c.Transcript); n > 60 {
			c.Transcript = c.Transcript[n-60:]
		}
	})

	data := map[string]any{"provider": harness, "status": status}
	if a.hasUsage {
		data["usage"] = map[string]any{"inputTokens": a.usage.InputTokens, "outputTokens": a.usage.OutputTokens,
			"cacheReadTokens": a.usage.CacheReadTokens, "cacheWriteTokens": a.usage.CacheWriteTokens, "costUsd": a.usage.CostUSD}
	}
	typ := "turn.completed"
	switch status {
	case StatusFinished:
		data["result"] = a.result
	case StatusFailed:
		typ = "turn.failed"
		data["error"] = errMsg
	case StatusInterrupted:
		typ = "turn.interrupted"
		if errMsg != "" {
			data["reason"] = errMsg
		}
	}
	// The terminal event goes in before the run reads as done, so a client that polls the
	// prompt until done always finds the event.
	s.emit(ctx, t.sandboxID, t.promptID, t.convID, typ, data)
	_ = s.store.PutRun(ctx, run)
}

// lastLines keeps the end of s, at most max bytes, starting at a line break when it can.
func lastLines(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[len(s)-max:]
	if i := strings.IndexByte(s, '\n'); i >= 0 && i < len(s)-1 {
		s = s[i+1:]
	}
	return "…" + s
}

func clip(s string) string {
	if len(s) > 8<<10 {
		return s[:8<<10] + "…"
	}
	return s
}

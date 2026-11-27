package agents

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// fakeProc is a simulated harness process driven by a script goroutine.
type fakeProc struct {
	pid     int
	req     api.CommandRequest
	mu      sync.Mutex
	out     []byte
	exited  bool
	code    int
	stdin   chan string
	closed  chan struct{}
	signals chan string
	once    sync.Once
}

func (p *fakeProc) write(s string) {
	p.mu.Lock()
	p.out = append(p.out, s...)
	p.mu.Unlock()
}

func (p *fakeProc) line(s string) { p.write(s + "\n") }

func (p *fakeProc) exit(code int) {
	p.mu.Lock()
	if !p.exited {
		p.exited, p.code = true, code
	}
	p.mu.Unlock()
}

// readStdin waits for one stdin chunk ("" when stdin closed or the process got a signal).
func (p *fakeProc) readStdin(timeout time.Duration) (string, bool) {
	select {
	case s := <-p.stdin:
		return s, true
	default:
	}
	select {
	case s := <-p.stdin:
		return s, true
	case <-p.closed:
		return "", false
	case <-time.After(timeout):
		return "", false
	}
}

func (p *fakeProc) waitClosed(timeout time.Duration) bool {
	select {
	case <-p.closed:
		return true
	case <-time.After(timeout):
		return false
	}
}

type script func(p *fakeProc)

type fakeGuest struct {
	t       *testing.T
	mu      sync.Mutex
	next    int
	procs   map[int]*fakeProc
	scripts []script // consumed in order, one per Exec
	execs   []api.CommandRequest
}

func newFakeGuest(t *testing.T, scripts ...script) *fakeGuest {
	return &fakeGuest{t: t, next: 100, procs: map[int]*fakeProc{}, scripts: scripts}
}

func (g *fakeGuest) Exec(_ context.Context, req api.CommandRequest) (*api.DetachedCommand, error) {
	g.mu.Lock()
	g.next++
	p := &fakeProc{pid: g.next, req: req, stdin: make(chan string, 100), closed: make(chan struct{}), signals: make(chan string, 10)}
	g.procs[p.pid] = p
	g.execs = append(g.execs, req)
	var sc script
	if len(g.scripts) > 0 {
		sc, g.scripts = g.scripts[0], g.scripts[1:]
	}
	g.mu.Unlock()
	if req.Stdin != "" {
		p.stdin <- req.Stdin
		if !req.KeepStdin {
			p.once.Do(func() { close(p.closed) })
		}
	}
	if sc == nil {
		sc = func(p *fakeProc) { p.exit(0) }
	}
	go sc(p)
	return &api.DetachedCommand{ProcessID: p.pid, PID: p.pid, Command: req.Command}, nil
}

func (g *fakeGuest) proc(pid int) *fakeProc {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.procs[pid]
}

func (g *fakeGuest) Stdin(_ context.Context, pid int, req api.StdinRequest) error {
	p := g.proc(pid)
	if p == nil {
		return io.ErrClosedPipe
	}
	if req.Data != "" {
		p.stdin <- req.Data
	}
	if req.Close {
		p.once.Do(func() { close(p.closed) })
	}
	return nil
}

func (g *fakeGuest) Signal(_ context.Context, pid int, sig string) error {
	if p := g.proc(pid); p != nil {
		p.signals <- sig
		p.once.Do(func() { close(p.closed) })
	}
	return nil
}

func (g *fakeGuest) Stream(ctx context.Context, pid int, off, _ int64) (CommandStream, error) {
	p := g.proc(pid)
	if p == nil {
		return nil, io.ErrClosedPipe
	}
	return &fakeStream{ctx: ctx, p: p, off: off}, nil
}

func (g *fakeGuest) execsSnapshot() []api.CommandRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]api.CommandRequest(nil), g.execs...)
}

type fakeStream struct {
	ctx  context.Context
	p    *fakeProc
	off  int64
	done bool
}

func (s *fakeStream) Next() (api.CommandStreamEvent, error) {
	for {
		if s.done {
			return api.CommandStreamEvent{}, io.EOF
		}
		if s.ctx.Err() != nil {
			return api.CommandStreamEvent{}, s.ctx.Err()
		}
		s.p.mu.Lock()
		n := int64(len(s.p.out))
		exited, code := s.p.exited, s.p.code
		var data string
		if n > s.off {
			data = string(s.p.out[s.off:])
		}
		s.p.mu.Unlock()
		if data != "" {
			s.off = n
			return api.CommandStreamEvent{Type: "stdout", Data: data, NextOffset: n}, nil
		}
		if exited {
			s.done = true
			return api.CommandStreamEvent{Type: "exit", ExitCode: &code, Status: "exited"}, nil
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (s *fakeStream) Close() error { return nil }

// fakeHost records lifecycle callbacks.
type fakeHost struct {
	mu        sync.Mutex
	guest     Guest
	guestErr  error
	running   []bool
	keepAlive int
	prepErr   error
}

func (h *fakeHost) Guest(context.Context, string) (Guest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.guest, h.guestErr
}

func (h *fakeHost) PrepareTurn(context.Context, string, string) (TurnContext, error) {
	return TurnContext{Env: map[string]string{"FROM_HOST": "1"}, Cwd: "/home/user/repo"}, h.prepErr
}

func (h *fakeHost) SetRunning(_ string, r bool) {
	h.mu.Lock()
	h.running = append(h.running, r)
	h.mu.Unlock()
}

func (h *fakeHost) KeepAlive(string) {
	h.mu.Lock()
	h.keepAlive++
	h.mu.Unlock()
}

type env struct {
	t      *testing.T
	svc    *Service
	store  *MemStore
	events *MemEvents
	host   *fakeHost
	guest  *fakeGuest
}

func newEnv(t *testing.T, cfg Config, scripts ...script) *env {
	t.Helper()
	g := newFakeGuest(t, scripts...)
	h := &fakeHost{guest: g}
	st, ev := NewMemStore(), NewMemEvents()
	if cfg.InterruptGrace == 0 {
		cfg.InterruptGrace = 50 * time.Millisecond
	}
	if cfg.ExitWait == 0 {
		cfg.ExitWait = 2 * time.Second
	}
	if cfg.SteerAckWait == 0 {
		cfg.SteerAckWait = 300 * time.Millisecond
	}
	svc := NewService(st, ev, h, cfg)
	t.Cleanup(svc.Close)
	return &env{t, svc, st, ev, h, g}
}

func (e *env) wait(promptID string) api.PromptRun {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := e.svc.GetPrompt(context.Background(), "sb1", promptID)
		if err == nil && r.Done {
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("prompt %s did not finish", promptID)
	return api.PromptRun{}
}

func (e *env) waitStatus(promptID, status string) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, _ := e.svc.GetPrompt(context.Background(), "sb1", promptID)
		if r.Status == status {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("prompt %s never reached %s", promptID, status)
}

func (e *env) types(promptID string) []string {
	evs, _ := e.svc.Events(context.Background(), "sb1", EventFilter{PromptID: promptID, Limit: 1000})
	var out []string
	for _, ev := range evs {
		out = append(out, ev.Type)
	}
	return out
}

func (e *env) eventsOf(promptID, typ string) []api.Event {
	evs, _ := e.svc.Events(context.Background(), "sb1", EventFilter{PromptID: promptID, Types: []string{typ}, Limit: 1000})
	return evs
}

func hasSeq(got []string, want ...string) bool {
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	return i == len(want)
}

func joined(xs []string) string { return strings.Join(xs, ",") }

// closedStdinGuest fails every stdin write after the first exec, like a re-adopted process.
type closedStdinGuest struct{ *fakeGuest }

func (g closedStdinGuest) Stdin(ctx context.Context, pid int, req api.StdinRequest) error {
	if req.Data != "" {
		return io.ErrClosedPipe
	}
	return g.fakeGuest.Stdin(ctx, pid, req)
}

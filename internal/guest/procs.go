package guest

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// maxLogBytes caps the log file of a sync or stream command (detached commands write
// straight to their files and are not capped).
const maxLogBytes = 64 << 20

// proc is a command started (or, after a restart, adopted) by this agent.
type proc struct {
	pid        int
	id         string
	stdoutPath string
	stderrPath string
	startTicks uint64

	stdinMu sync.Mutex
	stdin   io.WriteCloser // nil unless keepStdin

	done       chan struct{}
	killedByUs atomic.Bool
	timedOut   atomic.Bool
	outTrunc   atomic.Bool
}

func (p *proc) finished() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

type procTable struct {
	mu sync.Mutex
	m  map[int]*proc
}

func newProcTable() *procTable { return &procTable{m: map[int]*proc{}} }

func (t *procTable) get(pid int) *proc {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.m[pid]
}

func (t *procTable) put(p *proc) {
	t.mu.Lock()
	t.m[p.pid] = p
	t.mu.Unlock()
}

// running returns pid -> commandId for live processes (used by ps).
func (t *procTable) running() map[int]string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[int]string{}
	for pid, p := range t.m {
		if !p.finished() {
			out[pid] = p.id
		}
	}
	return out
}

// cappedWriter appends to a file up to max bytes and counts everything it was given.
type cappedWriter struct {
	f     *os.File
	max   int64
	n     int64
	trunc *atomic.Bool
}

func (w *cappedWriter) Write(b []byte) (int, error) {
	if room := w.max - w.n; room > 0 {
		k := int64(len(b))
		if k > room {
			k = room
			w.trunc.Store(true)
		}
		if _, err := w.f.Write(b[:k]); err != nil {
			return 0, err
		}
	} else if len(b) > 0 {
		w.trunc.Store(true)
	}
	w.n += int64(len(b))
	return len(b), nil
}

// resolveCwd returns an absolute working directory (default the user home).
func (s *Server) resolveCwd(cwd string, u *userInfo) (string, error) {
	if cwd == "" {
		return u.Home, nil
	}
	p := s.resolvePath(cwd)
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		return "", errf(http.StatusBadRequest, "invalid_cwd", "working directory %q does not exist", cwd)
	}
	return p, nil
}

// startCommand starts req in the given mode (sync | stream | detached) and records it.
func (s *Server) startCommand(req api.CommandRequest, mode string) (*proc, error) {
	if strings.TrimSpace(req.Command) == "" {
		return nil, errf(http.StatusBadRequest, "invalid_request", "command is required")
	}
	u, err := s.users.lookup(req.User)
	if err != nil {
		return nil, err
	}
	cwd, err := s.resolveCwd(req.Cwd, u)
	if err != nil {
		return nil, err
	}
	id := newID("cmd_")
	dir := filepath.Join(s.cfg.procDir(), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	p := &proc{id: id, stdoutPath: filepath.Join(dir, "stdout.log"), stderrPath: filepath.Join(dir, "stderr.log"), done: make(chan struct{})}
	outF, err := os.OpenFile(p.stdoutPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	errF, err := os.OpenFile(p.stderrPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		outF.Close()
		return nil, err
	}

	cmd := exec.Command("/bin/bash", "-lc", req.Command)
	cmd.Dir = cwd
	cmd.Env = s.baseEnv(u, req.Env)
	cmd.SysProcAttr = s.sysProcAttr(u, mode == "detached")
	if mode == "detached" {
		// The child owns the files, so output keeps flowing if the agent restarts.
		cmd.Stdout, cmd.Stderr = outF, errF
	} else {
		cmd.Stdout = &cappedWriter{f: outF, max: maxLogBytes, trunc: &p.outTrunc}
		cmd.Stderr = &cappedWriter{f: errF, max: maxLogBytes, trunc: &p.outTrunc}
		cmd.WaitDelay = time.Second // do not hang on grandchildren holding the pipes
	}
	var stdin io.WriteCloser
	if req.Stdin != "" || req.KeepStdin {
		if stdin, err = cmd.StdinPipe(); err != nil {
			outF.Close()
			errF.Close()
			return nil, err
		}
	}
	oomBefore := oomKills()
	startedAt := time.Now().UTC()
	rec := &cmdRecord{
		CommandRecord: api.CommandRecord{
			CommandID: id, SandboxID: s.sandboxID(), Command: req.Command, Cwd: cwd,
			Mode: mode, Status: "running", StartedAt: startedAt,
		},
		User: u.Name, StdoutPath: p.stdoutPath, StderrPath: p.stderrPath, BootID: bootID(),
	}
	if err := cmd.Start(); err != nil {
		outF.Close()
		errF.Close()
		now := time.Now().UTC()
		rec.Status, rec.FinishedAt = "failed", &now
		s.history.Add(rec)
		return nil, errf(http.StatusInternalServerError, "exec_failed", "start: %v", err)
	}
	if mode == "detached" {
		outF.Close() // the child has its own copies
		errF.Close()
	}
	p.pid = cmd.Process.Pid
	p.startTicks = procStartTicks(p.pid)
	rec.ProcessID = &p.pid
	rec.StartTicks = p.startTicks
	s.history.Add(rec)
	s.procs.put(p)

	if stdin != nil {
		if req.KeepStdin {
			p.stdin = stdin
		}
		go func() {
			if req.Stdin != "" {
				_, _ = io.WriteString(stdin, req.Stdin)
			}
			if !req.KeepStdin {
				stdin.Close()
			}
		}()
	}

	go func() {
		werr := cmd.Wait()
		if mode != "detached" {
			outF.Close()
			errF.Close()
		}
		code, sig := exitStatus(cmd.ProcessState, werr)
		oom := sig != nil && *sig == "SIGKILL" && !p.timedOut.Load() && !p.killedByUs.Load() && oomKills() > oomBefore
		s.finish(p, code, sig, oom)
	}()
	return p, nil
}

// finish records the end of p and releases waiters.
func (s *Server) finish(p *proc, code *int, sig *string, oom bool) {
	now := time.Now().UTC()
	outN, errN := fileSize(p.stdoutPath), fileSize(p.stderrPath)
	s.history.Update(p.id, func(r *cmdRecord) {
		r.ExitCode, r.Signal, r.FinishedAt = code, sig, &now
		r.StdoutBytes, r.StderrBytes = outN, errN
		r.OutputTruncated = r.OutputTruncated || p.outTrunc.Load()
		r.OOMKilled = oom
		r.TimedOut = p.timedOut.Load()
		switch {
		case p.timedOut.Load():
			r.Status = "timed_out"
		case p.killedByUs.Load():
			r.Status = "killed"
		case code == nil && sig == nil:
			r.Status = "lost"
		default:
			r.Status = "exited"
		}
	})
	p.stdinMu.Lock()
	if p.stdin != nil {
		p.stdin.Close()
		p.stdin = nil
	}
	p.stdinMu.Unlock()
	close(p.done)
}

func exitStatus(ps *os.ProcessState, werr error) (*int, *string) {
	if ps == nil {
		var ee *exec.ExitError
		if errors.As(werr, &ee) {
			ps = ee.ProcessState
		}
	}
	if ps == nil {
		c := -1
		return &c, nil
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		n := signalName(ws.Signal())
		return nil, &n
	}
	c := ps.ExitCode()
	return &c, nil
}

// signalGroup sends sig to the process group of p (pgid == pid), falling back to the pid.
func signalGroup(pid int, sig syscall.Signal) error {
	if err := syscall.Kill(-pid, sig); err == nil {
		return nil
	}
	return syscall.Kill(pid, sig)
}

// recoverProcesses runs at startup: commands left "running" by a previous agent are
// adopted when their process still exists, otherwise marked lost.
func (s *Server) recoverProcesses() {
	boot := bootID()
	for _, r := range s.history.Running() {
		pid := 0
		if r.ProcessID != nil {
			pid = *r.ProcessID
		}
		if s.procs.get(pid) != nil {
			continue
		}
		alive := pid > 0 && (r.BootID == "" || r.BootID == boot) && processAlive(pid, r.StartTicks)
		p := &proc{pid: pid, id: r.CommandID, stdoutPath: r.StdoutPath, stderrPath: r.StderrPath, startTicks: r.StartTicks, done: make(chan struct{})}
		if !alive {
			s.finish(p, nil, nil, false)
			continue
		}
		s.procs.put(p)
		go func() {
			for processAlive(p.pid, p.startTicks) {
				time.Sleep(time.Second)
			}
			// Not our child: the exit status is unknown.
			s.finish(p, nil, nil, false)
		}()
	}
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}

func (s *Server) sandboxID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applied != nil {
		return s.applied.SandboxID
	}
	return ""
}

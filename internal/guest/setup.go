package guest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

const setupScriptTimeout = 30 * time.Minute

// setupRunner clones repos and runs setup scripts in the background, one job at a time.
// Scripts run once per config generation; the state survives agent restarts.
type setupRunner struct {
	s     *Server
	jobMu sync.Mutex // serializes jobs

	mu      sync.Mutex
	st      *agentapi.SetupStatus
	lastGen int64 // generation whose scripts were started
}

type setupPersist struct {
	Generation int64                 `json:"generation"`
	Status     *agentapi.SetupStatus `json:"status"`
}

func newSetupRunner(s *Server) *setupRunner {
	r := &setupRunner{s: s}
	if b, err := os.ReadFile(s.cfg.setupState()); err == nil {
		var p setupPersist
		if json.Unmarshal(b, &p) == nil {
			r.lastGen, r.st = p.Generation, p.Status
			if r.st != nil && (r.st.State == "running" || r.st.State == "pending") {
				now := time.Now().UTC()
				r.st.State, r.st.Error, r.st.FinishedAt = "failed", "interrupted by an agent restart", &now
				r.persistLocked()
			}
		}
	}
	return r
}

func (r *setupRunner) persistLocked() {
	b, _ := json.Marshal(setupPersist{Generation: r.lastGen, Status: r.st})
	_ = writeFileAtomic(r.s.cfg.setupState(), b, 0o644)
}

func (r *setupRunner) status() *agentapi.SetupStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.st == nil {
		return nil
	}
	cp := *r.st
	return &cp
}

func (r *setupRunner) set(state, errMsg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := &agentapi.SetupStatus{State: state, Error: errMsg, LogPath: r.s.cfg.setupLog()}
	if state == "done" || state == "failed" {
		now := time.Now().UTC()
		st.FinishedAt = &now
	}
	r.st = st
	r.persistLocked()
}

// start launches the job for c and returns a channel closed when it ends.
func (r *setupRunner) start(c agentapi.Config) <-chan struct{} {
	done := make(chan struct{})
	r.mu.Lock()
	runScripts := c.RunSetup && c.Generation != r.lastGen && hasScripts(c)
	if runScripts {
		r.lastGen = c.Generation
	}
	r.mu.Unlock()
	if !runScripts && len(c.Repos) == 0 {
		close(done)
		return done
	}
	if runScripts {
		r.set("pending", "")
	}
	go func() {
		defer close(done)
		r.jobMu.Lock()
		defer r.jobMu.Unlock()
		if runScripts {
			r.set("running", "")
		}
		err := r.run(c, runScripts)
		switch {
		case !runScripts:
			if err != nil {
				r.s.log.Warn("repo clone failed", "err", err)
			}
		case err != nil:
			r.set("failed", err.Error())
		default:
			r.set("done", "")
		}
	}()
	return done
}

func hasScripts(c agentapi.Config) bool {
	if c.SetupScript != "" {
		return true
	}
	for _, rp := range c.Repos {
		if rp.SetupScript != "" {
			return true
		}
	}
	return false
}

var urlCredRe = regexp.MustCompile(`://[^/@\s]+@`)

func redactURL(u string) string { return urlCredRe.ReplaceAllString(u, "://***@") }

func (r *setupRunner) run(c agentapi.Config, runScripts bool) error {
	logf, err := os.OpenFile(r.s.cfg.setupLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer logf.Close()
	fmt.Fprintf(logf, "==> %s configuration generation %d\n", time.Now().UTC().Format(time.RFC3339), c.Generation)
	u, err := r.s.users.lookup("")
	if err != nil {
		return err
	}
	var firstErr error
	for _, rp := range c.Repos {
		if rp.CloneURL == "" || rp.Path == "" {
			continue
		}
		path := r.s.resolvePath(rp.Path)
		if _, err := os.Stat(path); err == nil {
			fmt.Fprintf(logf, "==> %s exists, not cloning\n", path)
			continue
		}
		fmt.Fprintf(logf, "==> git clone %s %s\n", redactURL(rp.CloneURL), path)
		if err := r.s.mkdirAllOwned(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		args := []string{"clone"}
		if rp.Branch != "" {
			args = append(args, "--branch", rp.Branch)
		}
		args = append(args, "--", rp.CloneURL, path)
		if err := r.runAs(u, logf, filepath.Dir(path), "git", args...); err != nil {
			fmt.Fprintf(logf, "==> clone failed: %v\n", err)
			if firstErr == nil {
				firstErr = fmt.Errorf("clone %s: %w", redactURL(rp.CloneURL), err)
			}
		}
	}
	if !runScripts {
		return firstErr
	}
	for i, rp := range c.Repos {
		if rp.SetupScript == "" {
			continue
		}
		dir := r.s.resolvePath(rp.Path)
		if err := r.script(u, logf, dir, fmt.Sprintf("repo-%d", i), rp.SetupScript); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("setup script for %s: %w", rp.Path, err)
		}
	}
	if c.SetupScript != "" {
		if err := r.script(u, logf, u.Home, "main", c.SetupScript); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("setup script: %w", err)
		}
	}
	fmt.Fprintf(logf, "==> setup finished: %v\n", errOrOK(firstErr))
	return firstErr
}

func errOrOK(err error) string {
	if err != nil {
		return err.Error()
	}
	return "ok"
}

// script writes body to a file and runs it with bash -l as u.
func (r *setupRunner) script(u *userInfo, logf io.Writer, dir, name, body string) error {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = u.Home
	}
	path := filepath.Join(r.s.cfg.StateDir, "setup-"+name+".sh")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		return err
	}
	fmt.Fprintf(logf, "==> running %s setup script in %s\n", name, dir)
	return r.runAs(u, logf, dir, "/bin/bash", "-l", path)
}

func (r *setupRunner) runAs(u *userInfo, out io.Writer, dir, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), setupScriptTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = r.s.baseEnv(u, map[string]string{"GIT_TERMINAL_PROMPT": "0"})
	cmd.SysProcAttr = r.s.sysProcAttr(u, false)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Cancel = func() error { return signalGroup(cmd.Process.Pid, 9) }
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

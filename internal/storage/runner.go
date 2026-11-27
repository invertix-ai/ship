package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
)

// Runner executes host commands. ExecRunner is the real one; tests use FakeRunner.
type Runner interface {
	// Run runs name with args and returns stdout. A non-zero exit returns an error that
	// includes stderr.
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	// Pipe runs a | b (for zfs send | zfs recv).
	Pipe(ctx context.Context, a, b []string) error
}

// ExecRunner runs commands with os/exec.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), &CmdError{Cmd: name + " " + strings.Join(args, " "), Stderr: strings.TrimSpace(stderr.String()), Err: err}
	}
	return stdout.Bytes(), nil
}

func (ExecRunner) Pipe(ctx context.Context, a, b []string) error {
	ca := exec.CommandContext(ctx, a[0], a[1:]...)
	cb := exec.CommandContext(ctx, b[0], b[1:]...)
	var ea, eb bytes.Buffer
	ca.Stderr, cb.Stderr = &ea, &eb
	pr, pw := io.Pipe()
	ca.Stdout, cb.Stdin = pw, pr
	if err := cb.Start(); err != nil {
		return err
	}
	errA := ca.Run()
	pw.CloseWithError(errA)
	errB := cb.Wait()
	if errA != nil {
		return &CmdError{Cmd: strings.Join(a, " "), Stderr: strings.TrimSpace(ea.String()), Err: errA}
	}
	if errB != nil {
		return &CmdError{Cmd: strings.Join(b, " "), Stderr: strings.TrimSpace(eb.String()), Err: errB}
	}
	return nil
}

// CmdError is a failed host command.
type CmdError struct {
	Cmd    string
	Stderr string
	Err    error
}

func (e *CmdError) Error() string {
	if e.Stderr != "" {
		return fmt.Sprintf("%s: %v: %s", e.Cmd, e.Err, e.Stderr)
	}
	return fmt.Sprintf("%s: %v", e.Cmd, e.Err)
}

func (e *CmdError) Unwrap() error { return e.Err }

// stderrContains reports whether err is a CmdError whose stderr contains s.
func stderrContains(err error, s string) bool {
	if ce, ok := err.(*CmdError); ok {
		return strings.Contains(ce.Stderr, s)
	}
	return false
}

// FakeRunner records commands and answers them with Handler (tests only, but exported so
// other packages can reuse it).
type FakeRunner struct {
	mu      sync.Mutex
	Calls   []string
	Handler func(cmd string) (string, error)
}

func (f *FakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	cmd := strings.TrimSpace(name + " " + strings.Join(args, " "))
	f.mu.Lock()
	f.Calls = append(f.Calls, cmd)
	h := f.Handler
	f.mu.Unlock()
	if h == nil {
		return nil, nil
	}
	out, err := h(cmd)
	return []byte(out), err
}

func (f *FakeRunner) Pipe(ctx context.Context, a, b []string) error {
	_, err := f.Run(ctx, strings.Join(a, " ")+" |", b...)
	return err
}

// Reset clears recorded calls.
func (f *FakeRunner) Reset() {
	f.mu.Lock()
	f.Calls = nil
	f.mu.Unlock()
}

// Joined returns all recorded calls, one per line.
func (f *FakeRunner) Joined() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.Calls, "\n")
}

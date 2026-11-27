package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/runtime"
)

// Runner executes one docker CLI invocation. Every docker call made by the driver goes
// through it, so tests can substitute a fake.
type Runner interface {
	// Run runs `docker args...`. Stdin and Stdout are optional. A non-zero exit returns an
	// *ExecError carrying stderr.
	Run(ctx context.Context, io IO, args ...string) error
}

// IO wires the standard streams of one invocation.
type IO struct {
	Stdin  io.Reader
	Stdout io.Writer
}

// ExecError is a failed docker invocation.
type ExecError struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *ExecError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("docker %s: %s", strings.Join(firstN(e.Args, 3), " "), msg)
}

func (e *ExecError) Unwrap() error { return e.Err }

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// CLIRunner runs the real docker binary.
type CLIRunner struct {
	Binary string // default "docker"
}

func (r CLIRunner) Run(ctx context.Context, sio IO, args ...string) error {
	bin := r.Binary
	if bin == "" {
		bin = "docker"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = sio.Stdin
	cmd.Stdout = sio.Stdout
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 64 << 10}
	if err := cmd.Run(); err != nil {
		return &ExecError{Args: args, Stderr: stderr.String(), Err: err}
	}
	return nil
}

// limitedWriter keeps at most n bytes and silently drops the rest.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// output runs a command and returns its trimmed stdout.
func (d *Driver) output(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	err := d.run.Run(ctx, IO{Stdout: &out}, args...)
	return strings.TrimSpace(out.String()), mapErr(err)
}

// exec runs a command, discarding stdout.
func (d *Driver) exec(ctx context.Context, args ...string) error {
	return mapErr(d.run.Run(ctx, IO{Stdout: io.Discard}, args...))
}

// notFoundMarkers are stderr fragments docker prints for a missing object.
var notFoundMarkers = []string{
	"No such container", "No such image", "No such object", "Could not find the file",
	"No such file or directory", "reference does not exist",
}

// mapErr turns docker "not found" failures into runtime.ErrNotFound (wrapped, so the
// docker message is kept).
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	var ee *ExecError
	if errors.As(err, &ee) {
		for _, m := range notFoundMarkers {
			if strings.Contains(ee.Stderr, m) {
				return fmt.Errorf("%w: %w", runtime.ErrNotFound, err)
			}
		}
	}
	return err
}

func stderrContains(err error, s string) bool {
	var ee *ExecError
	return errors.As(err, &ee) && strings.Contains(ee.Stderr, s)
}

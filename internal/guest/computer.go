package guest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// Display is the X display every desktop helper uses.
const Display = ":1"

// Computer drives the desktop with xdotool and takes screenshots. It is shared by the
// HTTP endpoints and `ship-agent mcp-computer`.
type Computer struct {
	Display string
	// Env is extra environment for helpers (XAUTHORITY etc.).
	Env []string
}

func NewComputer() *Computer { return &Computer{Display: Display} }

func (c *Computer) env() []string {
	return append(append(os.Environ(), "DISPLAY="+c.Display), c.Env...)
}

func (c *Computer) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = c.env()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// xdotoolArgs translates one action into xdotool arguments. A nil result with no error
// means the action needs no xdotool call (wait).
func xdotoolArgs(a agentapi.InputAction) ([]string, error) {
	pos := func() []string { return []string{"mousemove", "--sync", strconv.Itoa(a.X), strconv.Itoa(a.Y)} }
	hasPos := a.X != 0 || a.Y != 0
	btn := a.Button
	if btn <= 0 {
		btn = 1
	}
	var args []string
	switch a.Type {
	case "move":
		return pos(), nil
	case "click", "double_click", "right_click":
		if hasPos {
			args = pos()
		}
		if a.Type == "right_click" {
			btn = 3
		}
		args = append(args, "click")
		if a.Type == "double_click" {
			args = append(args, "--repeat", "2", "--delay", "80")
		}
		return append(args, strconv.Itoa(btn)), nil
	case "drag":
		return append(pos(), "mousedown", strconv.Itoa(btn),
			"mousemove", "--sync", strconv.Itoa(a.ToX), strconv.Itoa(a.ToY), "mouseup", strconv.Itoa(btn)), nil
	case "type":
		if a.Text == "" {
			return nil, fmt.Errorf("type needs text")
		}
		return []string{"type", "--delay", "12", "--", a.Text}, nil
	case "key":
		keys := strings.Fields(a.Text)
		if len(keys) == 0 {
			return nil, fmt.Errorf("key needs text, e.g. ctrl+l or Return")
		}
		return append([]string{"key", "--delay", "40", "--"}, keys...), nil
	case "scroll":
		if a.DeltaY == 0 {
			return nil, fmt.Errorf("scroll needs deltaY")
		}
		if hasPos {
			args = pos()
		}
		notches := a.DeltaY
		if notches >= 100 || notches <= -100 {
			notches /= 100 // pixel-style deltas
		}
		b := "5" // down
		if notches < 0 {
			b, notches = "4", -notches
		}
		return append(args, "click", "--repeat", strconv.Itoa(notches), "--delay", "30", b), nil
	case "wait":
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown action type %q", a.Type)
	}
}

// Do runs actions in order.
func (c *Computer) Do(ctx context.Context, actions []agentapi.InputAction) error {
	for i, a := range actions {
		args, err := xdotoolArgs(a)
		if err != nil {
			return fmt.Errorf("action %d: %w", i, err)
		}
		if a.Type == "wait" {
			ms := a.Ms
			if ms <= 0 {
				ms = 1000
			}
			select {
			case <-time.After(time.Duration(min(ms, 60000)) * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		if _, err := c.run(ctx, "xdotool", args...); err != nil {
			return fmt.Errorf("action %d: %w", i, err)
		}
	}
	return nil
}

// CursorPosition returns the pointer location.
func (c *Computer) CursorPosition(ctx context.Context) (int, int, error) {
	out, err := c.run(ctx, "xdotool", "getmouselocation", "--shell")
	if err != nil {
		return 0, 0, err
	}
	var x, y int
	for _, l := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(l, "X="); ok {
			x, _ = strconv.Atoi(v)
		}
		if v, ok := strings.CutPrefix(l, "Y="); ok {
			y, _ = strconv.Atoi(v)
		}
	}
	return x, y, nil
}

// Size returns the display size.
func (c *Computer) Size(ctx context.Context) (int, int, error) {
	out, err := c.run(ctx, "xdotool", "getdisplaygeometry")
	if err != nil {
		return 0, 0, err
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return 0, 0, fmt.Errorf("unexpected geometry %q", out)
	}
	w, _ := strconv.Atoi(f[0])
	h, _ := strconv.Atoi(f[1])
	return w, h, nil
}

// Screenshot returns a PNG of the root window, trying ImageMagick import, scrot, then
// xwd with a built-in converter.
func (c *Computer) Screenshot(ctx context.Context) ([]byte, error) {
	var errs []string
	if _, err := exec.LookPath("import"); err == nil {
		out, err := c.run(ctx, "import", "-silent", "-window", "root", "png:-")
		if err == nil && isPNG(out) {
			return out, nil
		}
		errs = append(errs, fmt.Sprint(err))
	}
	if _, err := exec.LookPath("scrot"); err == nil {
		tmp, _ := os.CreateTemp("", "ship-shot-*.png")
		tmp.Close()
		defer os.Remove(tmp.Name())
		if _, err := c.run(ctx, "scrot", "-o", tmp.Name()); err == nil {
			if b, err := os.ReadFile(tmp.Name()); err == nil && isPNG(b) {
				return b, nil
			}
		} else {
			errs = append(errs, err.Error())
		}
	}
	if _, err := exec.LookPath("xwd"); err == nil {
		out, err := c.run(ctx, "xwd", "-root", "-silent")
		if err == nil {
			png, err := xwdToPNG(out)
			if err == nil {
				return png, nil
			}
			errs = append(errs, "xwd decode: "+err.Error())
		} else {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) == 0 {
		return nil, fmt.Errorf("no screenshot tool found (install imagemagick, scrot or x11-apps)")
	}
	return nil, fmt.Errorf("screenshot failed: %s", strings.Join(errs, "; "))
}

func isPNG(b []byte) bool { return len(b) > 8 && string(b[1:4]) == "PNG" }

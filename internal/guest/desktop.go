package guest

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

const (
	vncPort   = 5901
	novncPort = 6080
)

type desktopState struct {
	mu      sync.Mutex
	started bool
	mode    string
	w, h    int
	streamK string                 // streamer settings it was started with (frame-ancestors, resize)
	tokens  *agentapi.StreamTokens // Selkies session tokens in use
	direct  []*exec.Cmd            // processes we started ourselves (no systemd units)
	browser *exec.Cmd
	rec     *exec.Cmd
	recIn   io.WriteCloser
	recPath string
	recDone chan struct{}
}

var desktopUnits = []string{"ship-desktop.service", "ship-vnc.service", "ship-novnc.service"}

// Default desktop size: 1080p, what the stream is tuned for.
const (
	defaultDesktopWidth  = 1920
	defaultDesktopHeight = 1080
)

func unitExists(name string) bool {
	out, err := runOut("systemctl", "list-unit-files", "--no-legend", name)
	return err == nil && out != ""
}

func xSocket(display string) string { return "/tmp/.X11-unix/X" + display[1:] }

func xReady(display string) bool {
	c, err := net.DialTimeout("unix", xSocket(display), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func waitFor(d time.Duration, f func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if f() {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return f()
}

func firstExisting(names ...string) string {
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

func (s *Server) handleDesktopStart(w http.ResponseWriter, r *http.Request) {
	var req agentapi.DesktopStartRequest
	if r.ContentLength != 0 {
		if err := decodeBody(r, &req); err != nil {
			fail(w, err)
			return
		}
	}
	info, err := s.startDesktop(req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func clampDim(v, def, lo, hi int) int {
	if v <= 0 {
		return def
	}
	return max(lo, min(v, hi))
}

func (s *Server) startDesktop(req agentapi.DesktopStartRequest) (agentapi.DesktopStreamInfo, error) {
	d := s.desktop
	d.mu.Lock()
	defer d.mu.Unlock()
	fail := func(err error) (agentapi.DesktopStreamInfo, error) { return agentapi.DesktopStreamInfo{}, err }
	wd, ht := clampDim(req.Width, defaultDesktopWidth, 320, 7680), clampDim(req.Height, defaultDesktopHeight, 240, 4320)
	mode := "desktop"
	if req.BrowserOnly {
		mode = "browser"
	}
	profile := req.ChromeProfile
	if profile == "" {
		profile = "default"
	}
	changed := d.started && (d.w != wd || d.h != ht || d.mode != mode)
	envFile := fmt.Sprintf("SHIP_DESKTOP_WIDTH=%d\nSHIP_DESKTOP_HEIGHT=%d\nSHIP_DESKTOP_MODE=%s\nSHIP_CHROME_PROFILE=%s\nSHIP_DESKTOP_VIEW_ONLY=%t\nDISPLAY=%s\n",
		wd, ht, mode, envFileQuote(profile), req.ViewOnly, Display) + streamEnv(req.FrameAncestors, req.Resize)
	if err := writeFileAtomic(filepath.Join(s.cfg.EtcShipDir, "desktop.env"), []byte(envFile), 0o644); err != nil {
		return fail(err)
	}
	if !s.cfg.System {
		return fail(errf(http.StatusServiceUnavailable, "desktop_unavailable", "desktop needs the agent to run as root inside a sandbox"))
	}
	// Selkies runs whenever it is installed, whatever stream was asked for: the control
	// and view-only links and the noVNC fallback then all work at once.
	stream := selkiesInstalled()
	if stream {
		if err := s.writeStreamSecrets(req.StreamTokens); err != nil {
			return fail(errf(http.StatusInternalServerError, "desktop_failed", "stream tokens: %v", err))
		}
	}
	// The streamer reads its settings at start only.
	streamK := fmt.Sprintf("%s|%t", req.FrameAncestors, req.Resize)
	restartStream := d.started && d.streamK != streamK
	useUnits := unitExists(desktopUnits[0])
	if useUnits {
		units := desktopUnits
		if stream && unitExists(streamUnit) {
			units = append(append([]string{}, desktopUnits...), streamUnit)
		}
		verb := "start"
		if changed {
			verb = "restart"
		}
		if err := runQuiet("systemctl", append([]string{verb}, units...)...); err != nil {
			return fail(errf(http.StatusInternalServerError, "desktop_failed", "%v", err))
		}
		if restartStream && !changed && len(units) > len(desktopUnits) {
			_ = runQuiet("systemctl", "restart", streamUnit)
		}
	} else {
		if changed || restartStream {
			d.stopDirect()
		}
		if err := s.startDirect(wd, ht, mode, req.ViewOnly); err != nil {
			return fail(errf(http.StatusInternalServerError, "desktop_failed", "%v", err))
		}
		if stream {
			if err := s.startStreamDirect(); err != nil {
				return fail(errf(http.StatusInternalServerError, "desktop_failed", "stream: %v", err))
			}
		}
	}
	waitFor(15*time.Second, func() bool { return xReady(Display) })
	if mode == "browser" {
		if err := s.ensureBrowser(profile, wd, ht, changed); err != nil {
			return fail(errf(http.StatusInternalServerError, "desktop_failed", "browser: %v", err))
		}
	}
	ready := waitFor(15*time.Second, func() bool { return portOpen("127.0.0.1:" + strconv.Itoa(novncPort)) })
	info := agentapi.DesktopStreamInfo{
		DesktopInfo: agentapi.DesktopInfo{OK: true, Display: Display, NoVNCPort: novncPort, VNCPort: vncPort, Mode: mode, Width: wd, Height: ht, Ready: ready},
		Stream:      agentapi.StreamVNC,
	}
	if stream {
		info.Stream, info.StreamPort = agentapi.StreamSelkies, agentapi.StreamPort
		info.StreamReady = waitFor(20*time.Second, func() bool { return portOpen("127.0.0.1:" + strconv.Itoa(agentapi.StreamPort)) })
		// The page the caller opens is the stream; "ready" follows it.
		info.Ready = info.StreamReady
	}
	d.started, d.w, d.h, d.mode, d.streamK = true, wd, ht, mode, streamK
	return info, nil
}

// spawn starts a long-running helper in its own session.
func (s *Server) spawn(asUser bool, name string, args ...string) (*exec.Cmd, error) {
	u, err := s.users.lookup("root")
	if asUser {
		u, err = s.users.lookup("")
	}
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(name, args...)
	cmd.Dir = u.Home
	cmd.Env = s.baseEnv(u, map[string]string{"DISPLAY": Display})
	cmd.SysProcAttr = s.sysProcAttr(u, true)
	logf, _ := os.OpenFile(filepath.Join(s.cfg.StateDir, "desktop.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if logf != nil {
		cmd.Stdout, cmd.Stderr = logf, logf
	}
	if err := cmd.Start(); err != nil {
		if logf != nil {
			logf.Close()
		}
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	go func() {
		_ = cmd.Wait()
		if logf != nil {
			logf.Close()
		}
	}()
	return cmd, nil
}

// startDirect starts Xvfb, a session, x11vnc and websockify without systemd units.
func (s *Server) startDirect(w, h int, mode string, viewOnly bool) error {
	d := s.desktop
	if !xReady(Display) {
		x := firstExisting("Xvfb")
		if x == "" {
			return fmt.Errorf("Xvfb is not installed")
		}
		// With the Selkies stream the browser resizes the screen; Xvfb cannot grow past
		// its first framebuffer, so it starts at 4K and is set to w x h below.
		fw, fh := w, h
		if selkiesInstalled() {
			fw, fh = max(w, 3840), max(h, 2160)
		}
		cmd, err := s.spawn(false, x, Display, "-screen", "0", fmt.Sprintf("%dx%dx24", fw, fh), "-nolisten", "tcp", "-ac", "+extension", "RANDR")
		if err != nil {
			return err
		}
		d.direct = append(d.direct, cmd)
		if !waitFor(10*time.Second, func() bool { return xReady(Display) }) {
			return fmt.Errorf("Xvfb did not start")
		}
		if fw != w || fh != h {
			resizeDisplay(w, h)
		}
		if mode == "desktop" {
			if sess := firstExisting("startxfce4", "openbox-session", "openbox"); sess != "" {
				if cmd, err := s.spawn(true, sess); err == nil {
					d.direct = append(d.direct, cmd)
				}
			}
		}
	}
	if !portOpen("127.0.0.1:" + strconv.Itoa(vncPort)) {
		if v := firstExisting("x11vnc"); v != "" {
			args := []string{"-display", Display, "-forever", "-shared", "-rfbport", strconv.Itoa(vncPort), "-nopw", "-quiet", "-localhost", "-xrandr", "newfbsize"}
			if viewOnly {
				args = append(args, "-viewonly")
			}
			if cmd, err := s.spawn(false, v, args...); err == nil {
				d.direct = append(d.direct, cmd)
			}
		}
	}
	if !portOpen("127.0.0.1:" + strconv.Itoa(novncPort)) {
		if ws := firstExisting("websockify"); ws != "" {
			web := "/usr/share/novnc"
			args := []string{strconv.Itoa(novncPort), "localhost:" + strconv.Itoa(vncPort)}
			if _, err := os.Stat(web); err == nil {
				args = append([]string{"--web", web}, args...)
			}
			if cmd, err := s.spawn(false, ws, args...); err == nil {
				d.direct = append(d.direct, cmd)
			}
		}
	}
	return nil
}

func (d *desktopState) stopDirect() {
	for i := len(d.direct) - 1; i >= 0; i-- {
		if p := d.direct[i].Process; p != nil {
			_ = signalGroup(p.Pid, 15)
		}
	}
	d.direct = nil
	if d.browser != nil && d.browser.Process != nil {
		_ = signalGroup(d.browser.Process.Pid, 15)
		d.browser = nil
	}
	waitFor(5*time.Second, func() bool { return !xReady(Display) })
}

// ensureBrowser starts Chrome/Chromium in kiosk mode on the display.
func (s *Server) ensureBrowser(profile string, w, h int, restart bool) error {
	d := s.desktop
	if d.browser != nil && d.browser.ProcessState == nil && !restart {
		if processAlive(d.browser.Process.Pid, 0) {
			return nil
		}
	}
	if d.browser != nil && d.browser.Process != nil {
		_ = signalGroup(d.browser.Process.Pid, 15)
	}
	bin := firstExisting("google-chrome", "google-chrome-stable", "chromium", "chromium-browser")
	if bin == "" {
		return fmt.Errorf("no Chrome or Chromium installed")
	}
	dir := filepath.Join(s.cfg.HomeDir, ".config", "ship-chrome", filepath.Base(profile))
	_ = s.mkdirAllOwned(dir, 0o700)
	cmd, err := s.spawn(true, bin, "--kiosk", "--no-first-run", "--no-default-browser-check", "--disable-session-crashed-bubble",
		"--user-data-dir="+dir, fmt.Sprintf("--window-size=%d,%d", w, h), "--window-position=0,0", "about:blank")
	if err != nil {
		return err
	}
	d.browser = cmd
	return nil
}

func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	png, err := NewComputer().Screenshot(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "desktop_unavailable", err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(png)))
	_, _ = w.Write(png)
}

func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	var req agentapi.InputRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	for i, a := range req.Actions {
		if _, err := xdotoolArgs(a); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_action", fmt.Sprintf("action %d: %v", i, err))
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if err := NewComputer().Do(ctx, req.Actions); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "input_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, api.SimpleResponse{Envelope: okEnv("desktop.input"), Success: true})
}

type recordRequest struct {
	Action string `json:"action"` // start | stop
	Path   string `json:"path,omitempty"`
}

type recordResponse struct {
	OK        bool   `json:"ok"`
	Path      string `json:"path"`
	Recording bool   `json:"recording"`
}

func (s *Server) handleRecord(w http.ResponseWriter, r *http.Request) {
	var req recordRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	d := s.desktop
	d.mu.Lock()
	defer d.mu.Unlock()
	switch req.Action {
	case "start":
		if d.rec != nil {
			writeJSON(w, http.StatusOK, recordResponse{OK: true, Path: d.recPath, Recording: true})
			return
		}
		path := req.Path
		if path == "" {
			path = "~/recordings/recording-" + time.Now().UTC().Format("20060102-150405") + ".mp4"
		}
		path = s.resolvePath(path)
		if err := s.mkdirAllOwned(filepath.Dir(path), 0o755); err != nil {
			fail(w, err)
			return
		}
		ff := firstExisting("ffmpeg")
		if ff == "" {
			writeErr(w, http.StatusServiceUnavailable, "desktop_unavailable", "ffmpeg is not installed")
			return
		}
		wd, ht, err := NewComputer().Size(r.Context())
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "desktop_unavailable", err.Error())
			return
		}
		cmd := exec.Command(ff, "-y", "-loglevel", "error", "-f", "x11grab", "-video_size", fmt.Sprintf("%dx%d", wd, ht),
			"-framerate", "15", "-i", Display, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", path)
		cmd.Env = append(os.Environ(), "DISPLAY="+Display)
		cmd.SysProcAttr = s.sysProcAttr(&userInfo{UID: os.Geteuid()}, true)
		in, err := cmd.StdinPipe()
		if err != nil {
			fail(w, err)
			return
		}
		if err := cmd.Start(); err != nil {
			writeErr(w, http.StatusInternalServerError, "record_failed", err.Error())
			return
		}
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		d.rec, d.recIn, d.recPath, d.recDone = cmd, in, path, done
		writeJSON(w, http.StatusOK, recordResponse{OK: true, Path: path, Recording: true})
	case "stop":
		if d.rec == nil {
			writeErr(w, http.StatusConflict, "not_recording", "no recording in progress")
			return
		}
		_, _ = io.WriteString(d.recIn, "q") // ffmpeg finalizes the mp4 on q
		select {
		case <-d.recDone:
		case <-time.After(10 * time.Second):
			_ = d.rec.Process.Signal(os.Interrupt)
			select {
			case <-d.recDone:
			case <-time.After(5 * time.Second):
				_ = d.rec.Process.Kill()
			}
		}
		path := d.recPath
		s.chownUser(path)
		d.rec, d.recIn, d.recDone = nil, nil, nil
		writeJSON(w, http.StatusOK, recordResponse{OK: true, Path: path, Recording: false})
	default:
		writeErr(w, http.StatusBadRequest, "invalid_request", `action must be "start" or "stop"`)
	}
}

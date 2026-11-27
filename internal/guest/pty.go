package guest

import (
	"bufio"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// handlePTY runs a login shell (or bash -lc cmd) on a pseudo terminal and exchanges
// frames (see pkg/agentapi/x_guest.go) over the upgraded connection.
func (s *Server) handlePTY(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	if cols <= 0 || cols > 1000 {
		cols = 80
	}
	if rows <= 0 || rows > 1000 {
		rows = 24
	}
	u, err := s.users.lookup(q.Get("user"))
	if err != nil {
		fail(w, err)
		return
	}
	var cmd *exec.Cmd
	if c := q.Get("cmd"); c != "" {
		cmd = exec.Command("/bin/bash", "-lc", c)
	} else {
		// argv[0] "-bash" makes it a login shell.
		cmd = exec.Command(u.Shell)
		cmd.Args = []string{"-" + baseName(u.Shell)}
	}
	cwd := u.Home
	if d := q.Get("cwd"); d != "" {
		if cwd, err = s.resolveCwd(d, u); err != nil {
			fail(w, err)
			return
		}
	}
	cmd.Dir = cwd
	cmd.Env = append(s.baseEnv(u, nil), "TERM=xterm-256color", "COLORTERM=truecolor")
	attr := s.sysProcAttr(u, true)
	attr.Setctty = true
	cmd.SysProcAttr = attr
	ptmx, err := pty.StartWithAttrs(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}, attr)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "exec_failed", "pty: "+err.Error())
		return
	}
	conn, br, ok := upgrade(w, r, agentapi.UpgradePTY)
	if !ok {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		ptmx.Close()
		return
	}
	s.runPTY(conn, br, ptmx, cmd)
}

func baseName(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}

func (s *Server) runPTY(conn net.Conn, br *bufio.Reader, ptmx *os.File, cmd *exec.Cmd) {
	defer conn.Close()
	var wmu sync.Mutex
	send := func(kind byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return agentapi.WriteFrame(conn, kind, p)
	}

	// client -> pty
	go func() {
		for {
			kind, p, err := agentapi.ReadFrame(br)
			if err != nil {
				// Client gone: hang up the terminal.
				_ = signalGroup(cmd.Process.Pid, syscall.SIGHUP)
				return
			}
			switch kind {
			case agentapi.FrameData:
				if _, err := ptmx.Write(p); err != nil {
					return
				}
			case agentapi.FrameResize:
				if c, r, err := agentapi.ParseResize(p); err == nil && c > 0 && r > 0 {
					_ = pty.Setsize(ptmx, &pty.Winsize{Cols: c, Rows: r})
				}
			}
		}
	}()

	// pty -> client
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if send(agentapi.FrameData, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return // EIO once the shell and its children closed the terminal
			}
		}
	}()

	err := cmd.Wait()
	code, sig := exitStatus(cmd.ProcessState, err)
	exit := 0
	if code != nil {
		exit = *code
	} else if sig != nil {
		exit = 128 + int(cmd.ProcessState.Sys().(syscall.WaitStatus).Signal())
	}
	select {
	case <-outDone:
	case <-time.After(time.Second):
		// A background child still holds the terminal: stop reading.
	}
	ptmx.Close()
	select {
	case <-outDone:
	case <-time.After(time.Second):
	}
	_ = send(agentapi.FrameExit, agentapi.ExitPayload(exit))
}

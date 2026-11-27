package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/coder/websocket"

	"github.com/VishiATChoudhary/ship/internal/agentclient"
	"github.com/VishiATChoudhary/ship/internal/core"
)

// acceptWS upgrades after auth; same-origin browsers and non-browser clients are accepted.
func acceptWS(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(1 << 20)
	return c, nil
}

// handlePTY: binary frames carry terminal data both ways; text frames are JSON control
// messages ({"type":"resize","cols","rows"} from the client; {"type":"exit","exitCode"} and
// {"type":"error","message"} from the server).
func (s *Server) handlePTY(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	_, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	user := q.Get("user")
	if user != "" && user != "user" && user != "root" {
		return core.BadRequest("user must be user or root")
	}
	ctx := context.WithoutCancel(r.Context())
	pty, err := cl.PTY(ctx, agentclient.PTYOptions{Cols: qInt(r, "cols", 80), Rows: qInt(r, "rows", 24), Cmd: q.Get("cmd"), User: user, Cwd: q.Get("cwd")})
	if err != nil {
		return core.AgentError(err)
	}
	defer pty.Close()
	ws, err := acceptWS(w, r)
	if err != nil {
		return nil
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		defer cancel()
		buf := make([]byte, 32<<10)
		for {
			n, err := pty.Read(buf)
			if n > 0 {
				if ws.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				msg := map[string]any{"type": "exit"}
				if code, ok := pty.ExitCode(); ok {
					msg["exitCode"] = code
				} else if !errors.Is(err, io.EOF) {
					msg = map[string]any{"type": "error", "message": err.Error()}
				}
				b, _ := json.Marshal(msg)
				_ = ws.Write(ctx, websocket.MessageText, b)
				ws.Close(websocket.StatusNormalClosure, "exit")
				return
			}
		}
	}()
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			return nil
		}
		if typ == websocket.MessageBinary {
			if _, err := pty.Write(data); err != nil {
				return nil
			}
			continue
		}
		var ctl struct {
			Type string `json:"type"`
			Cols int    `json:"cols"`
			Rows int    `json:"rows"`
			Data string `json:"data"`
		}
		if json.Unmarshal(data, &ctl) != nil {
			_, _ = pty.Write(data) // plain text input
			continue
		}
		switch ctl.Type {
		case "resize":
			if ctl.Cols > 0 && ctl.Rows > 0 {
				_ = pty.Resize(ctl.Cols, ctl.Rows)
			}
		case "input", "data":
			_, _ = pty.Write([]byte(ctl.Data))
		}
	}
}

// handleForward bridges a WebSocket (binary frames) to a TCP port inside the sandbox.
func (s *Server) handleForward(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if err != nil || port < 1 || port > 65535 {
		return core.BadRequest("port must be 1-65535")
	}
	return s.bridgeWS(w, r, p, port)
}

// handleSSHTunnel bridges a WebSocket to guest port 22 (ship ssh-proxy).
func (s *Server) handleSSHTunnel(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	return s.bridgeWS(w, r, p, 22)
}

func (s *Server) bridgeWS(w http.ResponseWriter, r *http.Request, p *core.Principal, port int) error {
	_, cl, err := s.agentFor(r, p, core.ActSandboxExec)
	if err != nil {
		return err
	}
	up, err := cl.Forward(context.WithoutCancel(r.Context()), "", port)
	if err != nil {
		return core.AgentError(err)
	}
	defer up.Close()
	ws, err := acceptWS(w, r)
	if err != nil {
		return nil
	}
	defer ws.CloseNow()
	nc := websocket.NetConn(r.Context(), ws, websocket.MessageBinary)
	core.Bridge(nc, up)
	return nil
}

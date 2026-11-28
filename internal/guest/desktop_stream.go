package guest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// The low-latency desktop stream is Selkies (H.264 over one WebSocket port, see
// images/sandbox/desktop-stream.sh). It runs next to noVNC, which stays as the fallback.

const (
	streamUnit       = "ship-stream.service"
	streamScript     = "/usr/local/lib/ship/desktop-stream.sh"
	streamTokensFile = "stream-tokens.json"
	streamMasterFile = "stream-master-token"
	streamFPS        = 60
)

// selkiesInstalled reports whether the image has the Selkies streamer.
func selkiesInstalled() bool {
	_, err := exec.LookPath("selkies")
	return err == nil
}

// resizeDisplay sets the X screen to w x h with Selkies' RandR helper (it adds the mode
// when missing). Xvfb runs with -ac, so the agent can do it as root.
func resizeDisplay(w, h int) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "selkies", "resize", strconv.Itoa(w)+"x"+strconv.Itoa(h))
	cmd.Env = append(os.Environ(), "DISPLAY="+Display)
	_ = cmd.Run()
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// streamEnv is the stream part of /etc/ship/desktop.env.
func streamEnv(ancestors string, resize bool) string {
	r := "0"
	if resize {
		r = "1"
	}
	return "SHIP_STREAM_PORT=" + strconv.Itoa(agentapi.StreamPort) + "\n" +
		"SHIP_STREAM_RESIZE=" + r + "\n" +
		"SHIP_STREAM_FPS=" + strconv.Itoa(streamFPS) + "\n" +
		"SHIP_STREAM_ANCESTORS=" + envFileQuote(sanitizeAncestors(ancestors)) + "\n" +
		"SHIP_STREAM_AUDIO=1\n"
}

// sanitizeAncestors keeps only origin-looking entries (scheme://host[:port]), so the
// value cannot smuggle other CSP directives into Selkies' header.
func sanitizeAncestors(s string) string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if !(strings.HasPrefix(p, "https://") || strings.HasPrefix(p, "http://")) {
			continue
		}
		if strings.ContainsAny(p, " ;'\"\n\r\t") || strings.Count(p, "/") != 2 {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, ",")
}

// tokenTable is the Selkies token file body (the format of its POST /api/tokens).
func tokenTable(t agentapi.StreamTokens) ([]byte, error) {
	table := map[string]map[string]any{}
	if t.Control != "" {
		table[t.Control] = map[string]any{"role": "controller"}
	}
	if t.View != "" && t.View != t.Control {
		table[t.View] = map[string]any{"role": "viewer"}
	}
	return json.MarshalIndent(table, "", "  ")
}

// writeStreamSecrets writes the token table and master token Selkies reads. Selkies
// requires the files to be owned by its user (or root) and writable by no one else.
// Without tokens from the control plane, the agent keeps a random pair for this boot.
func (s *Server) writeStreamSecrets(t *agentapi.StreamTokens) error {
	d := s.desktop
	if t == nil || t.Control == "" {
		if d.tokens == nil {
			d.tokens = &agentapi.StreamTokens{Control: randomHex(16), View: randomHex(16)}
		}
		t = d.tokens
	}
	d.tokens = t
	body, err := tokenTable(*t)
	if err != nil {
		return err
	}
	dir := s.cfg.EtcShipDir
	master := filepath.Join(dir, streamMasterFile)
	if _, err := os.Stat(master); err != nil {
		if err := writeFileAtomic(master, []byte(randomHex(32)), 0o600); err != nil {
			return err
		}
	}
	tokens := filepath.Join(dir, streamTokensFile)
	if old, err := os.ReadFile(tokens); err != nil || string(old) != string(body) {
		if err := writeFileAtomic(tokens, body, 0o600); err != nil {
			return err
		}
	}
	for _, p := range []string{master, tokens} {
		if err := s.chownTo(p, ""); err != nil {
			return err
		}
	}
	return nil
}

// startStreamDirect runs the streamer without systemd (dev images), with the settings
// from desktop.env.
func (s *Server) startStreamDirect() error {
	if _, err := os.Stat(streamScript); err != nil || portOpen("127.0.0.1:"+strconv.Itoa(agentapi.StreamPort)) {
		return nil
	}
	env := filepath.Join(s.cfg.EtcShipDir, "desktop.env")
	cmd, err := s.spawn(true, "/bin/bash", "-c", "set -a; . "+shellQuote(env)+"; set +a; exec "+streamScript)
	if err != nil {
		return err
	}
	s.desktop.direct = append(s.desktop.direct, cmd)
	return nil
}

package agentapi

import "github.com/VishiATChoudhary/ship/pkg/api"

// Desktop stream kinds (see api.DesktopStreamRequest).
const (
	StreamSelkies = api.DesktopStreamSelkies // H.264 over WebSocket (Selkies), the default
	StreamVNC     = api.DesktopStreamVNC     // noVNC, the fallback

	// StreamPort is where the Selkies client and stream WebSocket listen (loopback only).
	StreamPort = 6100
)

// DesktopStartRequest is the body of POST /v1/desktop/start. It is a superset of
// api.DesktopRequest, so older callers that send only that still work (and get the
// default stream, tokenless; the agent then makes its own tokens).
type DesktopStartRequest struct {
	api.DesktopRequest
	// Stream is "selkies" (default) or "vnc". Both servers run either way when installed;
	// this only decides what DesktopStreamInfo.Stream reports when Selkies is missing.
	Stream string `json:"stream,omitempty"`
	// StreamTokens are the Selkies session tokens for the control and view-only links.
	// The control plane derives them from its key so URLs can be rebuilt without asking.
	StreamTokens *StreamTokens `json:"streamTokens,omitempty"`
	// FrameAncestors lists origins (comma separated) allowed to embed the stream client
	// in a frame, such as the dashboard's.
	FrameAncestors string `json:"frameAncestors,omitempty"`
	// Resize lets the browser resize the desktop to its window (see api.DesktopStreamRequest).
	Resize bool `json:"resize,omitempty"`
}

// StreamTokens are the session tokens Selkies accepts (?token=): Control drives the
// keyboard and mouse, View only watches.
type StreamTokens struct {
	Control string `json:"control"`
	View    string `json:"view"`
}

// DesktopStreamInfo is the reply of POST /v1/desktop/start: DesktopInfo plus the stream.
type DesktopStreamInfo struct {
	DesktopInfo
	Stream      string `json:"stream"`               // what is served: selkies | vnc
	StreamPort  int    `json:"streamPort,omitempty"` // 6100 when Stream is selkies
	StreamReady bool   `json:"streamReady"`          // the stream port accepts connections
}

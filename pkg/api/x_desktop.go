package api

import (
	"fmt"
	"strings"
)

// Desktop stream kinds.
//
// selkies streams the desktop as H.264 (software x264) over one WebSocket on the
// sandbox's HTTPS URL, with the cursor drawn by the browser, clipboard, audio and resize
// to the browser window: it is the default. vnc is the older noVNC page (RFB over
// WebSocket), kept as a fallback.
const (
	DesktopStreamSelkies = "selkies"
	DesktopStreamVNC     = "vnc"
)

// DesktopStreamRequest is the body of POST /sandboxes/{id}/desktop: DesktopRequest plus
// the stream to open. The stream can also be given as ?stream=.
type DesktopStreamRequest struct {
	DesktopRequest
	Stream string `json:"stream,omitempty"` // selkies (default) | vnc
	// Resize lets the Selkies page resize the desktop to the browser window. Off by
	// default: the desktop keeps its size (1920x1080 unless width/height say otherwise),
	// which keeps screenshot coordinates stable for agents, and the page scales it.
	Resize bool `json:"resize,omitempty"`
}

// DesktopStreamResponse is DesktopResponse plus the stream details. DesktopURL opens
// the chosen stream; NoVNCURL is always the fallback page.
type DesktopStreamResponse struct {
	DesktopResponse
	Stream   string  `json:"stream"`             // selkies | vnc (vnc when the image has no Selkies)
	NoVNCURL *string `json:"novncUrl,omitempty"` // the noVNC page, when Stream is selkies
}

// NormalizeDesktopStream maps a user-given stream name to selkies or vnc. Empty means
// the default. "webrtc", "h264", "fast" and "low-latency" are accepted for selkies.
func NormalizeDesktopStream(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "default", DesktopStreamSelkies, "webrtc", "h264", "fast", "low-latency", "lowlatency":
		return DesktopStreamSelkies, nil
	case DesktopStreamVNC, "novnc":
		return DesktopStreamVNC, nil
	}
	return "", fmt.Errorf("stream must be %q or %q (got %q)", DesktopStreamSelkies, DesktopStreamVNC, s)
}

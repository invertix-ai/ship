package api

import "testing"

func TestNormalizeDesktopStream(t *testing.T) {
	for in, want := range map[string]string{"": "selkies", "Selkies": "selkies", "webrtc": "selkies", " h264 ": "selkies", "vnc": "vnc", "noVNC": "vnc"} {
		got, err := NormalizeDesktopStream(in)
		if err != nil || got != want {
			t.Errorf("NormalizeDesktopStream(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeDesktopStream("rdp"); err == nil {
		t.Error("rdp accepted")
	}
}

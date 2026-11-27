package agentapi

import (
	"bytes"
	"testing"
)

func TestFrames(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, FrameData, []byte("hello"))
	_ = WriteFrame(&buf, FrameResize, ResizePayload(120, 40))
	_ = WriteFrame(&buf, FrameExit, ExitPayload(-1))
	if got := buf.Bytes()[:5]; !bytes.Equal(got, []byte{'d', 0, 0, 0, 5}) {
		t.Fatalf("header %v", got)
	}
	k, p, err := ReadFrame(&buf)
	if err != nil || k != FrameData || string(p) != "hello" {
		t.Fatal(k, p, err)
	}
	k, p, _ = ReadFrame(&buf)
	c, r, err := ParseResize(p)
	if k != FrameResize || c != 120 || r != 40 || err != nil {
		t.Fatal(c, r, err)
	}
	k, p, _ = ReadFrame(&buf)
	code, err := ParseExit(p)
	if k != FrameExit || code != -1 || err != nil {
		t.Fatal(code, err)
	}
	if _, _, err := ReadFrame(bytes.NewReader([]byte{'d', 0xff, 0, 0, 0})); err != ErrFrameTooLarge {
		t.Fatal(err)
	}
}

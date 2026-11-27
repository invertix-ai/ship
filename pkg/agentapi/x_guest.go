package agentapi

// PTY framing (added by the guest builder, see /v1/pty).
//
// After the "ship-pty" upgrade both directions carry frames:
//
//	kind (1 byte) | length (4 bytes, big endian) | payload (length bytes)
//
// Kinds:
//
//	FrameData   'd'  client->agent: stdin bytes; agent->client: terminal output
//	FrameResize 'r'  client->agent: cols (uint16 BE) | rows (uint16 BE)
//	FrameExit   'x'  agent->client: exit code (int32 BE, 128+n when killed by signal n); last frame

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// MaxFramePayload bounds a single frame so a broken peer cannot make us allocate gigabytes.
const MaxFramePayload = 1 << 20

var ErrFrameTooLarge = errors.New("agentapi: frame too large")

// WriteFrame writes one frame. It is not safe for concurrent use on the same writer.
func WriteFrame(w io.Writer, kind byte, payload []byte) error {
	if len(payload) > MaxFramePayload {
		return ErrFrameTooLarge
	}
	buf := make([]byte, 5+len(payload))
	buf[0] = kind
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[5:], payload)
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads one frame.
func ReadFrame(r io.Reader) (kind byte, payload []byte, err error) {
	var hdr [5]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > MaxFramePayload {
		return 0, nil, ErrFrameTooLarge
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

// ResizePayload encodes a FrameResize payload.
func ResizePayload(cols, rows uint16) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:2], cols)
	binary.BigEndian.PutUint16(b[2:4], rows)
	return b
}

// ParseResize decodes a FrameResize payload.
func ParseResize(p []byte) (cols, rows uint16, err error) {
	if len(p) != 4 {
		return 0, 0, fmt.Errorf("agentapi: resize payload must be 4 bytes, got %d", len(p))
	}
	return binary.BigEndian.Uint16(p[0:2]), binary.BigEndian.Uint16(p[2:4]), nil
}

// ExitPayload encodes a FrameExit payload.
func ExitPayload(code int) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(int32(code)))
	return b
}

// ParseExit decodes a FrameExit payload.
func ParseExit(p []byte) (int, error) {
	if len(p) != 4 {
		return 0, fmt.Errorf("agentapi: exit payload must be 4 bytes, got %d", len(p))
	}
	return int(int32(binary.BigEndian.Uint32(p))), nil
}

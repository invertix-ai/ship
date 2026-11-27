package agentclient

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

func decodeJSON(r io.Reader, v any) error { return json.NewDecoder(r).Decode(v) }

// EventStream reads NDJSON api.CommandStreamEvent lines.
type EventStream struct {
	body io.ReadCloser
	sc   *bufio.Scanner
}

func newEventStream(body io.ReadCloser) *EventStream {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	return &EventStream{body: body, sc: sc}
}

// Next returns the next event, or io.EOF when the stream ended.
func (s *EventStream) Next() (api.CommandStreamEvent, error) {
	var ev api.CommandStreamEvent
	for s.sc.Scan() {
		line := s.sc.Bytes()
		if len(line) == 0 {
			continue
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return ev, fmt.Errorf("agentclient: bad stream line: %w", err)
		}
		return ev, nil
	}
	if err := s.sc.Err(); err != nil {
		return ev, err
	}
	return ev, io.EOF
}

func (s *EventStream) Close() error { return s.body.Close() }

// StreamResult is what Collect gathered from a stream.
type StreamResult struct {
	Stdout, Stderr []byte
	Exit           *api.CommandStreamEvent // nil if the stream ended without an exit event
	Reconnect      *api.CommandStreamEvent // set when the agent asked to reconnect
}

// Collect reads the whole stream, calling onEvent (if non-nil) for every event.
func (s *EventStream) Collect(onEvent func(api.CommandStreamEvent)) (*StreamResult, error) {
	defer s.Close()
	res := &StreamResult{}
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			return res, nil
		}
		if err != nil {
			return res, err
		}
		if onEvent != nil {
			onEvent(ev)
		}
		switch ev.Type {
		case "stdout":
			res.Stdout = append(res.Stdout, ev.Data...)
		case "stderr":
			res.Stderr = append(res.Stderr, ev.Data...)
		case "exit":
			e := ev
			res.Exit = &e
			return res, nil
		case "reconnect":
			e := ev
			res.Reconnect = &e
			return res, nil
		case "error":
			return res, fmt.Errorf("agentclient: stream error: %s %s", ev.Error, ev.Message)
		}
	}
}

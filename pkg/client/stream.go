package client

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
)

// Stream reads an NDJSON response one item at a time.
//
//	s, err := c.ExecStream(ctx, id, req)
//	defer s.Close()
//	for {
//		ev, err := s.Next()
//		if err == io.EOF { break }
//		...
//	}
type Stream[T any] struct {
	body io.ReadCloser
	sc   *bufio.Scanner
}

func newStream[T any](body io.ReadCloser) *Stream[T] {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	return &Stream[T]{body: body, sc: sc}
}

// Next returns the next item, or io.EOF when the server closed the stream.
func (s *Stream[T]) Next() (*T, error) {
	for s.sc.Scan() {
		line := s.sc.Bytes()
		if len(line) == 0 {
			continue
		}
		v := new(T)
		if err := json.Unmarshal(line, v); err != nil {
			return nil, fmt.Errorf("ship: decode stream line: %w", err)
		}
		return v, nil
	}
	if err := s.sc.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

// Close ends the stream.
func (s *Stream[T]) Close() error { return s.body.Close() }

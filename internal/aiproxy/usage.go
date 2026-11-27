package aiproxy

import (
	"bytes"
	"encoding/json"
)

// Usage is the token count one response reports. Input excludes cached input, so the four
// numbers add up the same way for every provider.
type Usage struct {
	Model      string
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
}

const maxJSONBody = 16 << 20

// meter watches response bytes as they stream to the client and extracts usage, from a JSON
// body (buffered up to 16 MB) or from SSE events (Anthropic message_start/message_delta,
// OpenAI chat chunks with usage, OpenAI Responses response.completed).
type meter struct {
	sse     bool
	body    bytes.Buffer
	line    []byte
	data    []byte
	u       Usage
	tooBig  bool
	scanned bool
}

func newMeter(contentType string) *meter {
	return &meter{sse: bytes.HasPrefix([]byte(contentType), []byte("text/event-stream"))}
}

func (m *meter) Write(p []byte) (int, error) {
	if !m.sse {
		if m.body.Len()+len(p) > maxJSONBody {
			m.tooBig = true
		} else {
			m.body.Write(p)
		}
		return len(p), nil
	}
	for _, c := range p {
		if c != '\n' {
			m.line = append(m.line, c)
			continue
		}
		m.sseLine(bytes.TrimSuffix(m.line, []byte("\r")))
		m.line = m.line[:0]
	}
	return len(p), nil
}

func (m *meter) sseLine(l []byte) {
	switch {
	case len(l) == 0:
		m.flushEvent()
	case bytes.HasPrefix(l, []byte("data:")):
		d := bytes.TrimPrefix(bytes.TrimPrefix(l, []byte("data:")), []byte(" "))
		if len(m.data) > 0 {
			m.data = append(m.data, '\n')
		}
		m.data = append(m.data, d...)
	}
}

func (m *meter) flushEvent() {
	d := bytes.TrimSpace(m.data)
	m.data = m.data[:0]
	if len(d) == 0 || d[0] != '{' {
		return // [DONE] and comments
	}
	var obj map[string]any
	if json.Unmarshal(d, &obj) == nil {
		m.apply(obj)
	}
}

// Finish returns the usage seen so far (call after the body is done).
func (m *meter) Finish() Usage {
	if m.sse {
		if len(m.line) > 0 {
			m.sseLine(m.line)
			m.line = nil
		}
		m.flushEvent()
	} else if !m.tooBig && !m.scanned {
		m.scanned = true
		var obj map[string]any
		if json.Unmarshal(m.body.Bytes(), &obj) == nil {
			m.apply(obj)
		}
	}
	return m.u
}

func (m *meter) apply(obj map[string]any) {
	for _, o := range []map[string]any{obj, sub(obj, "message"), sub(obj, "response")} {
		if o == nil {
			continue
		}
		if s, ok := o["model"].(string); ok && s != "" {
			m.u.Model = s
		}
		if u := sub(o, "usage"); u != nil {
			mergeUsage(&m.u, u)
		}
	}
}

func sub(o map[string]any, k string) map[string]any {
	v, _ := o[k].(map[string]any)
	return v
}

func num(o map[string]any, k string) int64 {
	if o == nil {
		return 0
	}
	f, _ := o[k].(float64)
	return int64(f)
}

func mergeUsage(dst *Usage, u map[string]any) {
	var in, out, cr, cw int64
	switch {
	case u["prompt_tokens"] != nil || u["completion_tokens"] != nil: // OpenAI chat completions
		cr = num(sub(u, "prompt_tokens_details"), "cached_tokens")
		in = num(u, "prompt_tokens") - cr
		out = num(u, "completion_tokens")
	case u["input_tokens_details"] != nil: // OpenAI Responses
		cr = num(sub(u, "input_tokens_details"), "cached_tokens")
		in = num(u, "input_tokens") - cr
		out = num(u, "output_tokens")
	default: // Anthropic (input_tokens already excludes cache)
		in = num(u, "input_tokens")
		out = num(u, "output_tokens")
		cr = num(u, "cache_read_input_tokens")
		cw = num(u, "cache_creation_input_tokens")
	}
	// Streaming events repeat cumulative counts, so keep the largest value of each field.
	dst.Input = max(dst.Input, in)
	dst.Output = max(dst.Output, out)
	dst.CacheRead = max(dst.CacheRead, cr)
	dst.CacheWrite = max(dst.CacheWrite, cw)
}

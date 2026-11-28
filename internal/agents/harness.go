package agents

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// TurnSpec is one harness invocation.
type TurnSpec struct {
	Prompt    string
	Model     string // "" = harness default
	Effort    string // API value: none|low|medium|high|xhigh|max ("" = default)
	Fast      bool
	Speed     string // standard|fast|ultrafast
	SessionID string // resume this native session when set
	// NewSessionID is a fresh id for harnesses that accept a caller-chosen session id on a
	// new conversation (claude --session-id, kimi --session).
	NewSessionID string
}

// Invocation is what to run inside the sandbox.
type Invocation struct {
	Command   string            // run with bash -lc as user
	Env       map[string]string // extra env for this command
	Stdin     string            // written to stdin right after start
	KeepStdin bool              // keep stdin open after Stdin (stream-input harnesses)
}

// Harness describes one integrated coding agent.
type Harness struct {
	ID      string
	Aliases []string
	Label   string
	Binary  string
	// NativeSteer: a steer is written to stdin of the running process (SteerInput).
	// Otherwise the service interrupts the turn and resumes the session with the steer text.
	NativeSteer bool
	SteerInput  func(text string) string
	// CloseOnDone: the harness reads a stream of input and keeps running until stdin
	// closes, so the service closes stdin once the turn is done.
	CloseOnDone bool
	// ChosenSession: TurnSpec.NewSessionID becomes the native session id of a new
	// conversation, so it is known before the harness reports it.
	ChosenSession bool
	Build         func(TurnSpec) Invocation
	NewParser     func() Parser
}

// Out is one normalized output of a parser. Types are the public agent event types
// (message, message.delta, reasoning, tool.call, tool.result, turn.completed, turn.failed,
// raw) plus internal markers that the service consumes and never stores:
//
//	_session  data.id: the native session id to resume later
//	_ack      a steer message was taken into the turn (claude --replay-user-messages, pi)
//	_reply    data.stdin: write this to the harness stdin now (pi extension dialog answers)
type Out struct {
	Type string
	Data map[string]any
}

const (
	outSession = "_session"
	outAck     = "_ack"
	outReply   = "_reply"
)

// Parser turns harness stdout lines into normalized outputs. A parser may also implement
// Finisher to produce the terminal event when the process exits without one.
type Parser interface {
	Parse(line []byte) []Out
}

// Finisher is called once at process exit.
type Finisher interface {
	Finish(exitCode int) []Out
}

var registry = map[string]*Harness{}
var aliases = map[string]string{}

func register(h *Harness) {
	registry[h.ID] = h
	aliases[h.ID] = h.ID
	for _, a := range h.Aliases {
		aliases[a] = h.ID
	}
}

func init() {
	for _, h := range []*Harness{claudeHarness(), codexHarness(), piHarness(piFlavorPi), piHarness(piFlavorPrime),
		opencodeHarness(), kimiHarness(), mistralHarness()} {
		register(h)
	}
}

// LookupHarness resolves a provider id or alias (claude-code, prime-agent, kimi-code).
func LookupHarness(provider string) (*Harness, bool) {
	id, ok := aliases[strings.ToLower(strings.TrimSpace(provider))]
	if !ok {
		return nil, false
	}
	return registry[id], true
}

// Harnesses lists every harness in a stable order.
func Harnesses() []*Harness {
	order := []string{"claude", "codex", "pi", "opencode", "prime", "kimi", "mistral"}
	out := make([]*Harness, 0, len(registry))
	for _, id := range order {
		if h, ok := registry[id]; ok {
			out = append(out, h)
		}
	}
	if len(out) != len(registry) { // anything registered but not in order
		var rest []string
		for id := range registry {
			if !contains(order, id) {
				rest = append(rest, id)
			}
		}
		sort.Strings(rest)
		for _, id := range rest {
			out = append(out, registry[id])
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// shq quotes a string for bash.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// cmdline joins argv into a bash command line, quoting what needs it.
func cmdline(argv ...string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a != "" && strings.IndexFunc(a, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,@+%", r))
		}) < 0 {
			parts[i] = a
		} else {
			parts[i] = shq(a)
		}
	}
	return strings.Join(parts, " ")
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[:8], h[8:12], h[12:16], h[16:20], h[20:])
}

// ---------- shared parse helpers ----------

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func obj(m map[string]any, k string) map[string]any {
	o, _ := m[k].(map[string]any)
	return o
}

func arr(m map[string]any, k string) []any {
	a, _ := m[k].([]any)
	return a
}

func i64(m map[string]any, k string) int64 {
	f, _ := m[k].(float64)
	return int64(f)
}

// textOf flattens a string or a list of {type:text,text} blocks.
func textOf(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var b strings.Builder
		for _, x := range t {
			if m, ok := x.(map[string]any); ok {
				if s := str(m, "text"); s != "" {
					if b.Len() > 0 {
						b.WriteString("\n")
					}
					b.WriteString(s)
				}
			} else if s, ok := x.(string); ok {
				b.WriteString(s)
			}
		}
		return b.String()
	case map[string]any:
		if s := str(t, "text"); s != "" {
			return s
		}
		if c, ok := t["content"]; ok {
			return textOf(c)
		}
	}
	return ""
}

func raw(m map[string]any) []Out { return []Out{{Type: "raw", Data: m}} }

func usageData(in, out, cacheRead, cacheWrite int64, cost float64) map[string]any {
	u := map[string]any{"inputTokens": in, "outputTokens": out, "cacheReadTokens": cacheRead, "cacheWriteTokens": cacheWrite}
	if cost > 0 {
		u["costUsd"] = cost
	}
	return u
}

// effortClamp maps the API effort names onto the subset a harness accepts.
func effortClamp(e string, m map[string]string) string {
	if v, ok := m[e]; ok {
		return v
	}
	return e
}

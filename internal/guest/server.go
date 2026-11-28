package guest

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Server is the guest agent. Create it with New and serve Handler().
type Server struct {
	cfg     Config
	log     *slog.Logger
	started time.Time

	history *History
	procs   *procTable
	users   *userCache

	mu      sync.Mutex
	applied *agentapi.Config // last applied config
	env     map[string]string
	setup   *setupRunner

	desktop *desktopState
	metrics *cpuSampler

	// newToken is set by /v1/reidentify and wins over cfg.Token and TokenPath.
	newToken atomic.Pointer[string]
}

// New loads persisted state (config, history) and marks commands from a previous agent
// run whose process is gone as lost.
func New(cfg Config, log *slog.Logger) (*Server, error) {
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	for _, d := range []string{cfg.StateDir, cfg.procDir(), cfg.historyDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	h, err := OpenHistory(cfg.historyDir())
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:     cfg,
		log:     log,
		started: time.Now(),
		history: h,
		procs:   newProcTable(),
		users:   newUserCache(cfg),
		env:     map[string]string{},
		desktop: &desktopState{},
		metrics: &cpuSampler{},
	}
	s.setup = newSetupRunner(s)
	if b, err := os.ReadFile(cfg.configPath()); err == nil {
		var c agentapi.Config
		if json.Unmarshal(b, &c) == nil {
			s.applied = &c
			s.env = cleanEnv(c.Env)
		}
	}
	s.recoverProcesses()
	return s, nil
}

func (s *Server) token() string {
	if t := s.newToken.Load(); t != nil {
		return *t
	}
	if s.cfg.Token != "" {
		return s.cfg.Token
	}
	b, err := os.ReadFile(s.cfg.TokenPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Handler returns the HTTP handler with bearer auth on every route.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/health", s.handleHealth)
	m.HandleFunc("POST /v1/configure", s.handleConfigure)
	m.HandleFunc("POST /v1/reidentify", s.handleReidentify)
	m.HandleFunc("POST /v1/exec", s.handleExec)
	m.HandleFunc("GET /v1/processes/{pid}", s.handleProcStatus)
	m.HandleFunc("GET /v1/processes/{pid}/stream", s.handleProcStream)
	m.HandleFunc("POST /v1/processes/{pid}/stdin", s.handleProcStdin)
	m.HandleFunc("POST /v1/processes/{pid}/signal", s.handleProcSignal)
	m.HandleFunc("DELETE /v1/processes/{pid}", s.handleProcKill)
	m.HandleFunc("GET /v1/history", s.handleHistoryList)
	m.HandleFunc("GET /v1/history/{commandId}", s.handleHistoryGet)
	m.HandleFunc("GET /v1/history/{commandId}/logs", s.handleHistoryLogs)
	m.HandleFunc("GET /v1/ps", s.handlePS)
	s.fileRoutes(m)
	m.HandleFunc("GET /v1/forward", s.handleForward)
	m.HandleFunc("GET /v1/pty", s.handlePTY)
	m.HandleFunc("GET /v1/ports", s.handlePorts)
	m.HandleFunc("POST /v1/sshkeys", s.handleSSHKeyAdd)
	m.HandleFunc("GET /v1/sshkeys", s.handleSSHKeys)
	m.HandleFunc("POST /v1/sync", s.handleSync)
	m.HandleFunc("GET /v1/metrics", s.handleMetrics)
	m.HandleFunc("POST /v1/desktop/start", s.handleDesktopStart)
	m.HandleFunc("GET /v1/desktop/screenshot", s.handleScreenshot)
	m.HandleFunc("POST /v1/desktop/input", s.handleInput)
	m.HandleFunc("POST /v1/desktop/record", s.handleRecord)
	m.HandleFunc("POST /v1/shutdown", s.handleShutdown)
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "no such endpoint: "+r.Method+" "+r.URL.Path)
	})
	return s.auth(m)
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := s.token()
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if want == "" || !ok || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or invalid agent token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------- response helpers ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, api.ErrorBody{
		OK: false, Type: "error", Status: status, Code: code, Message: msg,
		Error: api.ErrorDetail{Code: code, Message: msg, Status: status},
	})
}

// apiError carries an HTTP status and code through internal functions.
type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func errf(status int, code, format string, a ...any) error {
	return &apiError{status: status, code: code, msg: fmt.Sprintf(format, a...)}
}

// fail writes err, mapping apiError and common os errors.
func fail(w http.ResponseWriter, err error) {
	var ae *apiError
	switch {
	case errors.As(err, &ae):
		writeErr(w, ae.status, ae.code, ae.msg)
	case errors.Is(err, os.ErrNotExist):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, os.ErrPermission):
		writeErr(w, http.StatusForbidden, "permission_denied", err.Error())
	case errors.Is(err, os.ErrExist):
		writeErr(w, http.StatusConflict, "already_exists", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func decodeBody(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<20))
	if err := dec.Decode(v); err != nil {
		return errf(http.StatusBadRequest, "invalid_request", "invalid JSON body: %v", err)
	}
	return nil
}

func okEnv(typ string) api.Envelope { return api.Envelope{OK: true, Type: typ} }

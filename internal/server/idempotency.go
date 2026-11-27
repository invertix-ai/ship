package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"

	"github.com/VishiATChoudhary/ship/internal/core"
)

// idempotent makes a create endpoint safe to retry with an Idempotency-Key header: the first
// response (status < 500) is stored for 24 h and replayed for the same key and body.
func (s *Server) idempotent(h handler) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			return h(w, r, p)
		}
		if len(key) > 255 {
			return core.BadRequest("Idempotency-Key is too long")
		}
		body, err := rawJSON(r)
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		sum := sha256.Sum256(append([]byte(r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+"\n"), body...))
		fp := hex.EncodeToString(sum[:])
		scope := p.OrgID() + "/" + p.UserID()
		prev, err := s.c.Store().IdemBegin(r.Context(), scope, key, fp)
		if err != nil {
			return err
		}
		if prev != nil {
			if prev.Fingerprint != fp {
				return core.Errf(422, "idempotency_key_reused", "this Idempotency-Key was used with a different request")
			}
			if prev.Status == 0 {
				return core.Conflict("idempotency_in_progress", "a request with this Idempotency-Key is still in progress")
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Idempotent-Replayed", "true")
			w.WriteHeader(prev.Status)
			_, _ = w.Write(prev.Body)
			return nil
		}
		rec := &teeRecorder{ResponseWriter: w, status: 200}
		herr := h(rec, r, p)
		if herr != nil {
			// Render the error through the recorder so it is stored too (4xx only).
			s.writeErr(rec, r, herr)
		}
		ctx := context.WithoutCancel(r.Context())
		if rec.status >= 500 || rec.status == 429 {
			_ = s.c.Store().IdemDelete(ctx, scope, key)
		} else {
			_ = s.c.Store().IdemFinish(ctx, scope, key, rec.status, rec.buf.Bytes())
		}
		return nil
	}
}

type teeRecorder struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
	wrote  bool
}

func (t *teeRecorder) WriteHeader(code int) {
	if !t.wrote {
		t.status, t.wrote = code, true
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *teeRecorder) Write(b []byte) (int, error) {
	t.wrote = true
	if t.buf.Len() < 1<<20 {
		t.buf.Write(b)
	}
	return t.ResponseWriter.Write(b)
}

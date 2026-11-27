package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Error is a non-2xx answer of the Ship API.
type Error struct {
	Status     int            // HTTP status
	Code       string         // machine code, e.g. "not_found", "rate_limited", "no_ready_machine"
	Message    string         // human message
	RequestID  string         // server request id, for support
	RetryAfter time.Duration  // set on 429 and 503
	Details    map[string]any // optional structured details
}

func (e *Error) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code != "" {
		return fmt.Sprintf("ship: %s (%s, status %d)", msg, e.Code, e.Status)
	}
	return fmt.Sprintf("ship: %s (status %d)", msg, e.Status)
}

// AsError returns the *Error inside err, if any.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// IsNotFound reports whether err is a 404 answer.
func IsNotFound(err error) bool { return hasStatus(err, http.StatusNotFound) }

// IsUnauthorized reports whether err is a 401 answer.
func IsUnauthorized(err error) bool { return hasStatus(err, http.StatusUnauthorized) }

// IsConflict reports whether err is a 409 answer.
func IsConflict(err error) bool { return hasStatus(err, http.StatusConflict) }

// IsRateLimited reports whether err is a 429 answer.
func IsRateLimited(err error) bool { return hasStatus(err, http.StatusTooManyRequests) }

// HasCode reports whether err is an API error with the given code.
func HasCode(err error, code string) bool {
	e, ok := AsError(err)
	return ok && e.Code == code
}

func hasStatus(err error, status int) bool {
	e, ok := AsError(err)
	return ok && e.Status == status
}

// decodeError reads an error body (api.ErrorBody, or anything else) into *Error.
func decodeError(resp *http.Response) *Error {
	e := &Error{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-Id")}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var body api.ErrorBody
	if json.Unmarshal(b, &body) == nil {
		e.Code = firstNonEmpty(body.Code, body.Error.Code)
		e.Message = firstNonEmpty(body.Message, body.Error.Message)
		e.Details = body.Error.Details
		if body.RequestID != "" {
			e.RequestID = body.RequestID
		}
		if body.RetryAfterSeconds > 0 {
			e.RetryAfter = time.Duration(body.RetryAfterSeconds) * time.Second
		}
	}
	if e.Message == "" {
		e.Message = strings.TrimSpace(string(b))
		if len(e.Message) > 300 {
			e.Message = e.Message[:300]
		}
	}
	if e.RetryAfter == 0 {
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			e.RetryAfter = time.Duration(s) * time.Second
		}
	}
	if e.Code == "" {
		e.Code = defaultCode(resp.StatusCode)
	}
	return e
}

func defaultCode(status int) string {
	switch status {
	case 400:
		return "bad_request"
	case 401:
		return "unauthorized"
	case 403:
		return "forbidden"
	case 404:
		return "not_found"
	case 409:
		return "conflict"
	case 413:
		return "too_large"
	case 429:
		return "rate_limited"
	case 503:
		return "unavailable"
	}
	if status >= 500 {
		return "server_error"
	}
	return ""
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

package core

import (
	"errors"
	"fmt"
	"net/http"
)

// Error is a domain error with an HTTP status and an API error code. The server turns it
// into api.ErrorBody. Other packages can return any error implementing HTTPStatus() and
// ErrorCode() (and optionally ErrorDetails()) and the server maps it the same way.
type Error struct {
	Status     int
	Code       string
	Message    string
	Details    map[string]any
	RetryAfter int // seconds, for 429 and 503
}

func (e *Error) Error() string                { return e.Code + ": " + e.Message }
func (e *Error) HTTPStatus() int              { return e.Status }
func (e *Error) ErrorCode() string            { return e.Code }
func (e *Error) ErrorDetails() map[string]any { return e.Details }
func (e *Error) RetryAfterSeconds() int       { return e.RetryAfter }

func Errf(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func BadRequest(format string, args ...any) *Error {
	return Errf(http.StatusBadRequest, "invalid_request", format, args...)
}

func NotFound(what string) *Error {
	return Errf(http.StatusNotFound, "not_found", "%s not found", what)
}

func Forbidden(code, format string, args ...any) *Error {
	return Errf(http.StatusForbidden, code, format, args...)
}

func Conflict(code, format string, args ...any) *Error {
	return Errf(http.StatusConflict, code, format, args...)
}

var ErrNotImplemented = &Error{Status: http.StatusNotImplemented, Code: "not_implemented", Message: "this feature is not available on this server"}

// AsError extracts a *Error from err (nil when err is not one).
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return nil
}

func RateLimited(code string, retryAfter int, format string, args ...any) *Error {
	e := Errf(http.StatusTooManyRequests, code, format, args...)
	e.RetryAfter = retryAfter
	return e
}

func NoCapacity(format string, args ...any) *Error {
	e := Errf(http.StatusServiceUnavailable, "no_ready_machine", format, args...)
	e.RetryAfter = 10
	return e
}

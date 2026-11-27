package credentials

import (
	"errors"
	"fmt"
)

// Error is an API-mappable error. The server turns it into api.ErrorBody with Status and Code.
type Error struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *Error) Error() string     { return fmt.Sprintf("%s: %s", e.Code, e.Message) }
func (e *Error) HTTPStatus() int   { return e.Status }
func (e *Error) ErrorCode() string { return e.Code }
func (e *Error) ErrorDetails() map[string]any {
	return e.Details
}

func errf(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// IsCode reports whether err is an *Error with the given code.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

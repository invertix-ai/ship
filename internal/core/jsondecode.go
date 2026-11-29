package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"time"
)

// DecodeJSON strictly decodes a JSON request body into v. An empty body is allowed (v
// keeps zero values); a literal null, unknown fields and trailing data are rejected, so a
// misspelled option (detach for detached) fails loudly instead of being ignored. Error
// messages name JSON fields and types, never Go types.
func DecodeJSON(b []byte, v any) error {
	t := bytes.TrimSpace(b)
	if len(t) == 0 {
		return nil
	}
	if string(t) == "null" {
		return BadRequest("request body must be a JSON object, not null")
	}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return BadRequest("invalid JSON body: %s", jsonErrorMessage(err))
	}
	if _, err := dec.Token(); err != io.EOF {
		return BadRequest("invalid JSON body: unexpected data after the JSON value")
	}
	return nil
}

// jsonErrorMessage describes a decode error without the Go type names encoding/json puts
// in its messages ("Go struct field CreateSandboxRequest.ttlSeconds of type int").
func jsonErrorMessage(err error) string {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		field := te.Field
		if field == "" {
			field = "body"
		}
		return fmt.Sprintf("%s must be %s, not %s", field, jsonKind(te.Type), te.Value)
	}
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Sprintf("%s (at byte %d)", strings.TrimPrefix(se.Error(), "json: "), se.Offset)
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return "unexpected end of JSON"
	}
	return strings.TrimPrefix(err.Error(), "json: ")
}

// jsonKind names the JSON type a Go type decodes from.
func jsonKind(t reflect.Type) string {
	if t == nil {
		return "a valid value"
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool:
		return "a boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "an integer"
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "a non-negative integer"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.String:
		return "a string"
	case reflect.Slice, reflect.Array:
		return "an array"
	case reflect.Map, reflect.Struct:
		if t == reflect.TypeOf(time.Time{}) {
			return "an RFC 3339 timestamp string"
		}
		return "an object"
	}
	return "a valid value"
}

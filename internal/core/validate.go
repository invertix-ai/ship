package core

import (
	"strings"
	"unicode/utf8"
)

// Request size limits. They keep a single request from storing or forwarding unbounded
// data, and turn what would fail deep in the guest (an exec with a huge environment hits
// the kernel's argument limits) into a clear 400.
const (
	MaxNameLen       = 128       // sandbox, fork and other resource names, in characters
	MaxLabels        = 64        // labels per sandbox
	MaxLabelKeyLen   = 63        // label key, in characters
	MaxLabelValueLen = 256       // label value, in characters
	MaxEnvVars       = 512       // variables per request
	MaxEnvEntryBytes = 128 << 10 // one KEY=VALUE (Linux MAX_ARG_STRLEN is 128 KiB)
	MaxEnvBytes      = 256 << 10 // all KEY=VALUE pairs together
)

// ValidateEnv checks variable names and sizes.
func ValidateEnv(env map[string]string) error {
	if len(env) > MaxEnvVars {
		return BadRequest("env has %d variables (at most %d)", len(env), MaxEnvVars)
	}
	total := 0
	for k, v := range env {
		if !validEnvKey(k) {
			return BadRequest("invalid env var name %q", truncate(k, 64))
		}
		n := len(k) + 1 + len(v)
		if n > MaxEnvEntryBytes {
			return BadRequest("env var %s is %d bytes (at most %d)", k, n, MaxEnvEntryBytes)
		}
		total += n
	}
	if total > MaxEnvBytes {
		return BadRequest("env is %d bytes in total (at most %d)", total, MaxEnvBytes)
	}
	return nil
}

// ValidateName checks a resource name's length. field names it in the error.
func ValidateName(field, name string) error {
	if n := utf8.RuneCountInString(name); n > MaxNameLen {
		return BadRequest("%s is %d characters (at most %d)", field, n, MaxNameLen)
	}
	if strings.ContainsAny(name, "\x00\r\n") {
		return BadRequest("%s cannot contain control characters", field)
	}
	return nil
}

// ValidateLabels checks label count and sizes. An empty value is allowed (it deletes the
// label in an update).
func ValidateLabels(labels map[string]string) error {
	if len(labels) > MaxLabels {
		return BadRequest("%d labels (at most %d)", len(labels), MaxLabels)
	}
	for k, v := range labels {
		if k == "" {
			return BadRequest("label keys cannot be empty")
		}
		if n := utf8.RuneCountInString(k); n > MaxLabelKeyLen {
			return BadRequest("label key %q is %d characters (at most %d)", truncate(k, 64), n, MaxLabelKeyLen)
		}
		if n := utf8.RuneCountInString(v); n > MaxLabelValueLen {
			return BadRequest("label %s is %d characters (at most %d)", k, n, MaxLabelValueLen)
		}
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

package netpol

import (
	"fmt"
	"strings"
)

// Patterns is a set of domain allow entries. "example.com" matches exactly that name;
// "*.example.com" matches example.com and every name below it.
type Patterns struct {
	exact    map[string]bool
	suffixes map[string]bool // "example.com" for "*.example.com"
}

func NewPatterns(entries []string) Patterns {
	p := Patterns{exact: map[string]bool{}, suffixes: map[string]bool{}}
	for _, e := range entries {
		e = normalizeName(e)
		if s, ok := strings.CutPrefix(e, "*."); ok {
			p.suffixes[s] = true
		} else if e != "" {
			p.exact[e] = true
		}
	}
	return p
}

func (p Patterns) Empty() bool { return len(p.exact) == 0 && len(p.suffixes) == 0 }

// Match reports whether name (with or without trailing dot, any case) is allowed.
func (p Patterns) Match(name string) bool {
	name = normalizeName(name)
	if name == "" {
		return false
	}
	if p.exact[name] || p.suffixes[name] {
		return true
	}
	for i := 0; i < len(name); i++ {
		if name[i] == '.' && p.suffixes[name[i+1:]] {
			return true
		}
	}
	return false
}

// List returns the entries in their original pattern form, sorted.
func (p Patterns) List() []string {
	var out []string
	for e := range p.exact {
		out = append(out, e)
	}
	for s := range p.suffixes {
		out = append(out, "*."+s)
	}
	sortStrings(out)
	return out
}

func normalizeName(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

// ValidatePattern checks a domain entry: LDH labels (punycode allowed), at least two
// labels, an optional leading "*." and nothing else (no scheme, port or path).
func ValidatePattern(e string) error {
	n := normalizeName(e)
	n = strings.TrimPrefix(n, "*.")
	if n == "" || len(n) > 253 {
		return fmt.Errorf("netpol: bad domain %q", e)
	}
	labels := strings.Split(n, ".")
	if len(labels) < 2 {
		return fmt.Errorf("netpol: domain %q needs at least two labels", e)
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("netpol: bad domain %q", e)
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return fmt.Errorf("netpol: bad domain %q (write the bare name, punycode for IDNs)", e)
			}
		}
	}
	return nil
}

package core

import (
	"crypto/rand"
	"encoding/base32"
	"math/big"
	"strings"
)

var b32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// NewID returns prefix + "_" + 16 random lowercase base32 chars (80 bits).
func NewID(prefix string) string {
	b := make([]byte, 10)
	rand.Read(b)
	return prefix + "_" + b32.EncodeToString(b)
}

const alnum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// RandomString returns n random alphanumeric chars.
func RandomString(n int) string {
	var sb strings.Builder
	max := big.NewInt(int64(len(alnum)))
	for i := 0; i < n; i++ {
		v, _ := rand.Int(rand.Reader, max)
		sb.WriteByte(alnum[v.Int64()])
	}
	return sb.String()
}

// ClaimCode returns a human friendly code like "KXQT-4MZP" (no ambiguous chars).
func ClaimCode() string {
	const set = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	max := big.NewInt(int64(len(set)))
	var sb strings.Builder
	for i := 0; i < 8; i++ {
		if i == 4 {
			sb.WriteByte('-')
		}
		v, _ := rand.Int(rand.Reader, max)
		sb.WriteByte(set[v.Int64()])
	}
	return sb.String()
}

// DefaultSubdomain is the sandbox id without the underscore.
func DefaultSubdomain(id string) string { return strings.ReplaceAll(id, "_", "") }

// ValidSubdomain allows lowercase DNS labels without "-" followed by digits only at the end
// (the "-<port>" suffix is reserved for the port), 3 to 40 chars.
func ValidSubdomain(s string) bool {
	if len(s) < 3 || len(s) > 40 {
		return false
	}
	for i, c := range s {
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' && i > 0 && i < len(s)-1
		if !ok {
			return false
		}
	}
	return true
}

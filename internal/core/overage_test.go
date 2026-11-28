package core

import "testing"

func TestOverage(t *testing.T) {
	// pro plan: 200 h of the default type at $0.03/h = $6 included.
	for _, tc := range []struct {
		dollars, want float64
	}{{0, 0}, {5.99, 0}, {6, 0}, {7.5, 1.5}} {
		if got := overage(tc.dollars, 200*3600, 0.03); got != tc.want {
			t.Errorf("overage(%v) = %v, want %v", tc.dollars, got, tc.want)
		}
	}
}

//go:build !linux

package guest

func reseedRandom([]byte) error { return nil }

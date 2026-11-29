//go:build !unix

package session

// tightenPrivateDir is a no-op where Unix permission bits do not apply.
func tightenPrivateDir(string) error { return nil }

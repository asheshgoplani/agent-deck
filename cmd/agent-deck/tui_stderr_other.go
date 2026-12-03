//go:build !darwin

package main

// guardTUIStderr is a no-op off macOS: the libmalloc fork-child message it
// suppresses (issue #3412) is specific to macOS.
func guardTUIStderr() (restore func()) { return func() {} }

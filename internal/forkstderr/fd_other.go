//go:build !unix

package forkstderr

import "errors"

var errUnsupported = errors.New("forkstderr: not supported on this platform")

func dupCloexec(int) (int, error) { return -1, errUnsupported }

func dup2(int, int) error { return errUnsupported }

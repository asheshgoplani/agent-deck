//go:build !linux && !darwin

package tmux

import "errors"

func processIgnores(int) (uint64, error) { return 0, errors.New("signal masks are unsupported here") }

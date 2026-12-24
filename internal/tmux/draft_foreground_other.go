//go:build windows

package tmux

import "errors"

func paneForegroundPGID(panePID int) (int, error) {
	return 0, errors.New("pane foreground process verification is unsupported on windows")
}

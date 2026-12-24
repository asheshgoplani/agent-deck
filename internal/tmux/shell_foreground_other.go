//go:build windows

package tmux

import "errors"

var errNoTerminalGroups = errors.New("terminal process groups are unsupported on windows")

func terminalForegroundGroup(int) (int, error) { return 0, errNoTerminalGroups }

func processArgv(int) ([]string, error) { return nil, errNoTerminalGroups }

func openFiles(int) (map[int]string, error) { return nil, errNoTerminalGroups }

// shellAtPrompt: this system does not tell.
func shellAtPrompt(int) (atPrompt, known bool) { return false, false }

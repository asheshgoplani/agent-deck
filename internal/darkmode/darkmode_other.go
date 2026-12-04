//go:build !linux

package darkmode

import dark "github.com/thiagokokada/dark-mode-go"

func isDarkMode() (bool, error) { return dark.IsDarkMode() }

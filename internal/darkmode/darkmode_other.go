//go:build !linux

package darkmode

import (
	"context"

	dark "github.com/thiagokokada/dark-mode-go"
)

func isDarkMode() (bool, error) { return dark.IsDarkMode() }

func watchDarkMode(ctx context.Context) (<-chan bool, <-chan error, error) {
	return dark.WatchDarkMode(ctx)
}

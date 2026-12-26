//go:build !linux && !openbsd && !dragonfly && !solaris && !darwin && !freebsd && !netbsd

package fswatch

import (
	"os"
	"time"
)

func changeTime(os.FileInfo) time.Time { return time.Time{} }

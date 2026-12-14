// Package sqliteuri keeps filesystem paths separate from SQLite URI options.
package sqliteuri

import (
	"net/url"
	"path/filepath"
	"strings"
)

// File escapes a literal database path before callers append fixed options.
// Keep relative paths relative, including on the modernc driver.
func File(path string) string {
	u := url.URL{Path: filepath.ToSlash(path)}
	// SQLite interprets the first component of file://x/... as a host.
	if strings.HasPrefix(u.Path, "//") {
		u.Path = "/" + strings.TrimLeft(u.Path, "/")
	}
	return "file:" + u.EscapedPath()
}

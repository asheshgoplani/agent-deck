package session

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// Hook marker files (issue #3617 review rework): small per-instance files in
// the hooks directory that the hook handler writes from untrusted hook input.
// They are written through a unique O_EXCL temp file and an atomic rename
// that replaces the entry itself (a symlink at the path is replaced, never
// written through), with mode 0600 at most, also when the file already
// exists with a wider mode. They are read without following a symlink, only
// when regular, and with a size bound.

// WriteHookMarker atomically replaces path with data, mode 0600 at most.
func WriteHookMarker(path string, data []byte) error {
	return atomicfile.ReplacePrivate(path, data)
}

// ReadHookMarker reads at most limit bytes of the regular file at path. A
// symlink, a FIFO or any other non-regular file, and a file longer than
// limit, is an error. The open never blocks on a FIFO.
func ReadHookMarker(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("hook marker: not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("hook marker: larger than %d bytes", limit)
	}
	return data, nil
}

// Hook marker suffixes the hook handler writes once per dropped or deferred
// session, so a busy worker or child does not flood the lifecycle log. They
// are pruned with the instance's other hook artifacts.
const (
	// BgWorkerDroppedSuffix: a Claude background worker's hooks (#2683).
	BgWorkerDroppedSuffix = ".bg-worker-dropped"
	// ForeignClaudeHookSuffix: a hook from another Claude than the pane's own,
	// dropped or kept from the inbox (#3617).
	ForeignClaudeHookSuffix = ".foreign-claude-hook"
)

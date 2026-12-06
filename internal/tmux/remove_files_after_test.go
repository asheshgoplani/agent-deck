package tmux

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The tmux server deletes the files on its own after the delay, with paths
// that hold spaces, quotes, '#' and '$', and leaves other files alone.
func TestSession_RemoveFilesAfter(t *testing.T) {
	requireTmux(t)
	socket, _ := makeIsolatedServer(t)
	s := NewSession("remove-after", t.TempDir())
	s.SocketName = socket
	require.NoError(t, s.Start("sleep 60"))

	dir := filepath.Join(t.TempDir(), `odd 'dir' #{session_name} $HOME`)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	target := filepath.Join(dir, "a#b c.sh")
	other := filepath.Join(dir, "keep.sh")
	for _, p := range []string{target, other} {
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
	}
	require.NoError(t, s.RemoveFilesAfter(time.Second, []string{target}))
	// Not before the delay.
	_, err := os.Stat(target)
	require.NoError(t, err, "file removed before the delay")

	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(target); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tmux server did not remove %s", target)
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, err = os.Stat(other)
	require.NoError(t, err, "a file not named was removed")

	require.Error(t, s.RemoveFilesAfter(time.Second, []string{"bad\npath"}))
}

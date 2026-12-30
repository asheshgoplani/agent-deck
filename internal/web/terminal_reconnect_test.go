package web

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestTerminalReconnectInheritedSocket(t *testing.T) {
	dir := t.TempDir()
	const client = `#!/bin/sh
[ "$2" = "-S" ] && [ "$3" = "$EXPECTED_SOCKET" ] && [ "$4" = "has-session" ] || exit 2
echo "error connecting to $3 (No such file or directory)" >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(client), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	probe := func(path string) (bool, error) {
		t.Setenv("TMUX", path+",123,0")
		t.Setenv("EXPECTED_SOCKET", path)
		return tmuxSessionExists("worker", "")
	}

	if found, err := probe(filepath.Join(dir, "worker")); found || err != nil {
		t.Fatalf("missing socket: got (%v, %v), want session absent", found, err)
	}
	if found, err := probe(dir + "/team/../worker"); found || !errors.Is(err, tmux.ErrServerNotAnswering) {
		t.Fatalf("unclear socket path: got (%v, %v), want a retryable error", found, err)
	}
}

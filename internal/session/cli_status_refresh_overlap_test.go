package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// overlapTmux is a tmux whose list-windows and list-panes each announce
// themselves, then wait (bounded) for the other to announce, and record whether
// they saw it. Run one after another, the first never sees the second.
const overlapTmux = `#!/bin/sh
for a in "$@"; do
  [ "$a" = ";" ] && exit 1
done
for a in "$@"; do
  case "$a" in
    list-windows) me=w; other=p;;
    list-panes) me=p; other=w;;
  esac
done
[ -n "$me" ] || exit 0
: > "$OVERLAP_DIR/$me.started"
i=0
while [ $i -lt 300 ]; do
  if [ -e "$OVERLAP_DIR/$other.started" ]; then : > "$OVERLAP_DIR/$me.saw-other"; break; fi
  sleep 0.01
  i=$((i+1))
done
exit 0
`

// TestRefreshInstancesForCLIStatusWarmsCachesTogether: the session inventory
// and the pane-info cache are separate tmux clients that do not depend on each
// other, so a one-shot listing starts them together instead of paying one round
// trip after the other.
func TestRefreshInstancesForCLIStatusWarmsCachesTogether(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OVERLAP_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(overlapTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	inst := NewInstanceWithTool("overlap", t.TempDir(), "shell")
	RefreshInstancesForCLIStatus([]*Instance{inst})

	var saw []string
	for _, side := range []string{"w", "p"} {
		if _, err := os.Stat(filepath.Join(dir, side+".saw-other")); err == nil {
			saw = append(saw, side)
		}
	}
	if len(saw) != 2 {
		entries, _ := os.ReadDir(dir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("list-windows and list-panes did not each overlap the other (saw-other: %v; files: %s)", saw, strings.Join(names, ", "))
	}
}

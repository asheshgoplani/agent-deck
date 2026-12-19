package tmux

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This test only uses APIs that exist on the base commit, so the repo's
// red-on-base gate can run it against main and see the idle status-bar polling
// bug: on base, RefreshStatusBarImmediate always forks list-clients even right
// after the batched poll snapshot already listed the clients.
func TestRefreshStatusBarImmediate_UsesFreshPollSnapshotClients(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "argv.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_TMUX_LOG"
cmd=""
while [ $# -gt 0 ]; do
	case "$1" in
	-L|-S) shift 2 ;;
	-u) shift ;;
	*) cmd="$1"; shift; break ;;
	esac
done
if [ "$cmd" = "list-clients" ]; then
	printf '0|/dev/pts/fallback\n'
	exit 0
fi
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TMUX_LOG", logPath)
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	prevSocket := DefaultSocketName()
	SetDefaultSocketName("pollcache-base-statusbar")
	t.Cleanup(func() { SetDefaultSocketName(prevSocket) })
	prevPM := GetPipeManager()
	SetPipeManager(nil)
	t.Cleanup(func() { SetPipeManager(prevPM) })

	prevRun := pollSnapshotRun
	pollSnapshotRun = func(_ context.Context, _ string, args []string) ([]byte, error) {
		var b strings.Builder
		section := 0
		for i := 0; i < len(args); i++ {
			if args[i] == "display-message" && i+2 < len(args) && args[i+1] == "-p" {
				switch section {
				case 0:
					b.WriteString("agentdeck_a|1700000100|0|@1|main\n")
				case 1:
					b.WriteString("agentdeck_a|1700000100|claude|0|0|0|Claude\n")
				case 2:
					b.WriteString("agentdeck_a|0|/dev/pts/7\n")
				}
				b.WriteString(args[i+2] + "\n")
				section++
			}
		}
		return []byte(b.String()), nil
	}
	forgetPollSnapshot()
	invalidateSessionAndPaneCaches()
	invalidateWindowCache()
	t.Cleanup(func() {
		pollSnapshotRun = prevRun
		forgetPollSnapshot()
		invalidateSessionAndPaneCaches()
		invalidateWindowCache()
	})

	if err := takePollSnapshot(time.Now(), false); err != nil {
		t.Fatalf("takePollSnapshot: %v", err)
	}
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RefreshStatusBarImmediate(); err != nil {
		t.Fatalf("RefreshStatusBarImmediate: %v", err)
	}
	raw, _ := os.ReadFile(logPath)
	got := string(raw)
	if strings.Contains(got, "list-clients") {
		t.Fatalf("status bar refresh re-listed clients after a fresh snapshot: %q", got)
	}
	if !strings.Contains(got, "refresh-client") || !strings.Contains(got, "/dev/pts/7") {
		t.Fatalf("status bar refresh did not refresh the attached client: %q", got)
	}
}

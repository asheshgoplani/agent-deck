package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the file reader, prompt staging and the actual pane command together.
// The fake Codex records only a single positional argument after "--".
func TestLaunchCodexLongMessageFile(t *testing.T) {
	skipIfNoTmuxBinaryCLI(t)
	for _, kib := range []int{14, 64} {
		t.Run(fmt.Sprintf("%dKiB", kib), func(t *testing.T) {
			parallelSubprocessTest(t)
			home, bin, project := t.TempDir(), t.TempDir(), t.TempDir()
			env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TMUX_TMPDIR=" + t.TempDir()}
			runGroupCreate(t, home, "serial", "--max-concurrent", "1")
			writeFile(t, filepath.Join(bin, "codex"), `#!/bin/sh
while [ "$#" -gt 2 ]; do shift; done
[ "$#" -eq 2 ] && [ "$1" = -- ] || exit 1
printf '%s' "$2" > received
exec sleep 60
`, 0o700)
			file := filepath.Join(home, "kickoff.md")
			const prefix = "--flag 'quoted' \"$HOME\" $(echo hello) `date`\n"
			message := prefix + strings.Repeat("x", kib*1024-len(prefix))
			writeFile(t, file, message, 0o600)
			t.Cleanup(func() {
				runAgentDeckEnv(t, home, "", env, "session", "stop", "long-kickoff")
			})
			start := time.Now()
			_, stderr, code := runAgentDeckEnv(t, home, "", env, "launch", project,
				"-t", "long-kickoff", "-g", "serial", "-c", "codex", "--message-file", file, "--no-parent")
			if code != 0 {
				t.Fatalf("launch exited %d: %s", code, stderr)
			}
			got, err := os.ReadFile(filepath.Join(project, "received"))
			if err != nil || string(got) != message {
				t.Fatalf("Codex received %d bytes, want %d unchanged: %v", len(got), len(message), err)
			}
			t.Logf("delivered %d bytes in %s", len(got), time.Since(start))

			// A second kickoff at the group cap must still queue.
			t.Cleanup(func() {
				runAgentDeckEnv(t, home, "", env, "session", "stop", "next-kickoff")
			})
			stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "launch", project,
				"-t", "next-kickoff", "-g", "serial", "-c", "codex", "--message-file", file, "--no-parent", "--json")
			if code != 0 || !strings.Contains(stdout, `"status": "queued"`) {
				t.Fatalf("expected queued kickoff, got exit %d: %.300s %s", code, stdout, stderr)
			}
		})
	}
}

func TestLaunchCodexFailedMessageFileRollsBack(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(bin, "tmux"), `#!/bin/sh
case " $* " in
  *' has-session '*) echo "can't find session: $*" >&2; exit 1 ;;
  *' new-session '*) echo 'command too long' >&2; exit 1 ;;
esac
exit 0
`, 0o700)
	env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TMUX_TMPDIR=" + t.TempDir()}
	file := filepath.Join(home, "kickoff.md")
	writeFile(t, file, strings.Repeat("x", 14*1024), 0o600)
	stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "launch", t.TempDir(),
		"-t", "failed-kickoff", "-c", "codex", "--message-file", file, "--no-parent")
	if code == 0 || !strings.Contains(stdout+stderr, "command too long") {
		t.Fatalf("expected tmux rejection, got exit %d: %.500s", code, stdout+stderr)
	}
	list, stderr, code := runAgentDeckEnv(t, home, "", env, "list", "--json")
	if code != 0 || strings.Contains(list, "failed-kickoff") {
		t.Fatalf("failed launch retained a session: exit %d %.500s %s", code, list, stderr)
	}
}

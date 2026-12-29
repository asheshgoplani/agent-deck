package tmux

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// TestPrimePaneCaptures_RecordsServerPIDPerSocket pins the hook that lets the
// reviver's wedge warning (#3634) name the tmux SERVER pid of a socket whose
// file was later removed: a batched capture that the server answered prints
// its #{pid}, and that pid is kept for the socket it came from (and no other).
func TestPrimePaneCaptures_RecordsServerPIDPerSocket(t *testing.T) {
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	pids := map[string]string{"pidrec-a": "4242", "pidrec-b": "5151"}
	otherFmt := regexp.MustCompile(`#\{[a-z_]+\}`)
	withCaptureBatchRun(t, func(_ context.Context, socket string, args []string) ([]byte, error) {
		var out strings.Builder
		var cmd []string
		for _, a := range append(args, ";") {
			if a != ";" {
				cmd = append(cmd, a)
				continue
			}
			switch cmd[0] {
			case "capture-pane":
				fmt.Fprintf(&out, "frame of %s\n", cmd[2])
			case "display-message":
				line := strings.ReplaceAll(cmd[len(cmd)-1], "#{pid}", pids[socket])
				fmt.Fprintln(&out, otherFmt.ReplaceAllString(line, "1"))
			}
			cmd = nil
		}
		return []byte(out.String()), nil
	})
	sessions := append(batchSessions(2, "pidrec-a"), batchSessions(2, "pidrec-b")...)
	if got := PrimePaneCaptures(sessions); got != len(sessions) {
		t.Fatalf("primed %d of %d sessions", got, len(sessions))
	}
	for socket, want := range pids {
		pid, ok := RecordedServerPID(socket)
		if !ok || fmt.Sprint(pid) != want {
			t.Errorf("RecordedServerPID(%q) = %d, %v; want %s, true (the #{pid} its server printed)", socket, pid, ok, want)
		}
	}
	if pid, ok := RecordedServerPID("pidrec-never-queried"); ok {
		t.Errorf("RecordedServerPID for a socket nothing queried = %d, true; want unknown", pid)
	}
}

// TestRecordServerPID_KeyedByResolvedSocketPath checks the record follows the
// socket PATH tmux resolves, not just the -L name: the same name under another
// TMUX_TMPDIR is a different server.
func TestRecordServerPID_KeyedByResolvedSocketPath(t *testing.T) {
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	RecordServerPID("pidrec-path", 777)
	if pid, ok := RecordedServerPID("pidrec-path"); !ok || pid != 777 {
		t.Fatalf("RecordedServerPID = %d, %v; want 777, true", pid, ok)
	}
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	if pid, ok := RecordedServerPID("pidrec-path"); ok {
		t.Errorf("same -L name under another TMUX_TMPDIR reported pid %d; want unknown", pid)
	}
	RecordServerPID("pidrec-path", 0)
	if _, ok := RecordedServerPID("pidrec-path"); ok {
		t.Error("a non-positive pid was recorded")
	}
}

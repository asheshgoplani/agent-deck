package web

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/events"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"golang.org/x/sys/unix"
)

func reviewPanes(t *testing.T, rows []*session.Instance) {
	// The deck-test container holds a private copy of the lane worktree.
	base, err := os.MkdirTemp(".", "panes-")
	reviewOK(t, err)
	base, err = filepath.Abs(base)
	reviewOK(t, err)
	t.Setenv("TMUX_TMPDIR", base)
	dir := filepath.Join(base, fmt.Sprintf("tmux-%d", os.Getuid()))
	reviewOK(t, os.Mkdir(dir, 0700))
	args := []string{"-c", `set -eu
 sock=$1
 shift
 pane_tmux() { env -u TMUX -u TMUX_PANE tmux -S "$sock" "$@"; }
 close_panes() {
   for name do
     pane_tmux kill-session -t "=$name" 2>/dev/null || true
   done
 }
 trap 'close_panes "$@"' EXIT
 for name do pane_tmux -f /dev/null new-session -d -s "$name" /bin/sh; done
 pane_tmux list-panes -a -F '#{session_name}' | wc -l
 read -r finish || true
 `, "fixture", filepath.Join(dir, "default")}
	for _, row := range rows {
		args = append(args, row.GetTmuxSession().TmuxName())
	}
	cmd := exec.Command("bash", args...)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	reviewOK(t, err)
	stdout, err := cmd.StdoutPipe()
	reviewOK(t, err)
	reviewOK(t, cmd.Start())
	t.Cleanup(func() {
		stdin.Close()
		if e := cmd.Wait(); e != nil {
			t.Error(e)
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	reviewOK(t, err)
	if line != fmt.Sprintf("%d\n", len(rows)) {
		t.Fatalf("pane count: %q", line)
	}
}

func TestReviewMeasure(t *testing.T) {
	for _, second := range []string{"command-center", "state"} {
		t.Run(second, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			profile := "bench" + second
			db, err := session.NewStorageWithProfile(profile)
			reviewOK(t, err)
			t.Cleanup(func() { db.Close() })
			project := t.TempDir()
			hooks, cc := session.GetHooksDir(), conductorArtifactDir()
			for _, dir := range []string{hooks, cc} {
				reviewOK(t, os.MkdirAll(dir, 0700))
			}
			var rows []*session.Instance
			for i := range 48 {
				inst := session.NewInstanceWithGroupAndTool(fmt.Sprintf("test%02d", i), project, "team", "claude")
				inst.Status = session.StatusWaiting
				rows = append(rows, inst)
			}
			reviewPanes(t, rows)
			reviewOK(t, db.SaveWithGroups(rows, session.NewGroupTree(rows)))
			for _, inst := range rows {
				reviewOK(t, os.WriteFile(filepath.Join(hooks, inst.ID+".json"), []byte(fmt.Sprintf(`{"status":"waiting","event":"Stop","ts":%d}`, time.Now().Unix())), 0600))
			}
			bus, err := events.DirFor(profile)
			reviewOK(t, err)
			writer, err := events.Open(bus)
			reviewOK(t, err)
			t.Cleanup(func() { writer.Close() })
			_, err = writer.Commit("session.status", rows[0].ID, map[string]string{"status": "waiting"})
			reviewOK(t, err)
			svc := NewSessionDataService(profile)
			srv := NewServer(Config{Profile: profile, MenuData: NewMemoryMenuData(svc)})
			t.Cleanup(srv.stopVoiceProducer)
			t.Cleanup(srv.annotationReader.close)
			watcher, err := session.NewStatusFileWatcher(srv.notifyMenuChanged)
			reviewOK(t, err)
			go watcher.Start()
			t.Cleanup(watcher.Stop)
			ts := httptest.NewServer(srv.Handler())
			t.Cleanup(ts.Close)
			var snap MenuSnapshot
			reviewOK(t, json.Unmarshal([]byte(reviewRead(t, reviewConnect(t, ts, "menu"), "menu")), &snap))
			waiting := 0
			for _, item := range snap.Items {
				if item.Session != nil && item.Session.Status == session.StatusWaiting {
					waiting++
				}
			}
			if snap.TotalSessions != 48 || waiting != 48 {
				t.Fatalf("sessions=%d waiting=%d", snap.TotalSessions, waiting)
			}
			event := second
			if second == "state" {
				event = "hello"
			}
			reviewRead(t, reviewConnect(t, ts, second), event)
			time.Sleep(3500 * time.Millisecond)
			b, h, c := countDirectoryOpens(t, bus), countDirectoryOpens(t, hooks), countDirectoryOpens(t, cc)
			cpu := func() time.Duration {
				var ts unix.Timespec
				reviewOK(t, unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &ts))
				return time.Duration(ts.Nano())
			}
			start := cpu()
			time.Sleep(10 * time.Second)
			used := cpu() - start
			t.Logf("48 waiting sessions, 48 panes, menu + %s, 10s: bus=%d hooks=%d conductor=%d processCPU=%v", second, b(), h(), c(), used)
		})
	}
}

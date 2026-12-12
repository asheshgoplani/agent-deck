package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the storage reload and the same EnsureConfigured call as Enter.
// Count clients, not individual commands in a tmux command chain.
func TestPeerRenameReloadSetup(t *testing.T) {
	const live = "123|1700000000|$1|@2|%3|456|Bench"
	for _, tc := range []struct {
		name, identity, mouse string
		wantWrites            int
	}{
		{"unchanged", live, "on", 0},
		{"new server", strings.Replace(live, "123", "124", 1), "on", 5},
		{"new window", strings.Replace(live, "@2", "@6", 1), "on", 5},
		{"new session", strings.Replace(live, "$1", "$4", 1), "on", 5},
		{"new pane", strings.Replace(live, "%3", "%7", 1), "on", 5},
		{"respawn", strings.Replace(live, "456", "789", 1), "on", 5},
		{"options drifted", live, "off", 5},
		{"failed check", "", "on", 5},
		{"missing pane", strings.Replace(live, "%3", "", 1), "on", 5},
		{"failed initial setup", live, "on", 5},
		{"changed overrides", live, "on", 5},
		{"target renamed", live, "on", 5},
		{"new spawn", live, "on", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			const script = `#!/bin/sh
[ "$1" = -u ] && shift
[ "$1" = -L ] && [ "$2" = reload-test ] || exit 1
shift 2
case "$1" in
  has-session) exit 0 ;;
  set-option)
    echo "$1 $2 $3" >> "$WRITES"
    if [ "$4" = status ] && [ "$FAIL_BAR" = yes ]; then exit 1; fi
    ;;
  show-options) echo 'terminal-features[1] *:hyperlinks:extkeys' ;;
  display-message)
    [ -n "$LIVE" ] && [ "$4" = '=Bench:' ] || exit 1
    case "$5" in
      *'#{session_id}'*'#{window_id}'*'#{pane_id}'*'#{pane_pid}'*) printf '%s\n' "$LIVE" ;;
      *) exit 1 ;;
    esac
    case "$*" in *'show-options '*' mouse '*) printf 'mouse %s\n' "$MOUSE" ;; esac
    ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("WRITES", filepath.Join(dir, "writes"))
			t.Setenv("LIVE", live)
			t.Setenv("MOUSE", "on")
			writes := func() int {
				out, err := os.ReadFile(os.Getenv("WRITES"))
				if err != nil {
					t.Fatal(err)
				}
				return strings.Count(string(out), "set-option -t Bench\n")
			}
			rows := &StorageData{Instances: []*InstanceData{
				{ID: "target", Title: "Bench", TmuxSession: "Bench", TmuxSocketName: "reload-test", Status: StatusRunning, ProjectPath: dir},
				{ID: "peer", Title: "Peer00", TmuxSession: "Peer00", TmuxSocketName: "reload-test", Status: StatusRunning, ProjectPath: dir},
			}}
			load := func() []*Instance {
				instances, _, err := new(Storage).convertToInstances(rows)
				if err != nil {
					t.Fatal(err)
				}
				return instances
			}
			if tc.name == "failed initial setup" {
				t.Setenv("FAIL_BAR", "yes")
			}
			prev := load()
			prev[0].GetTmuxSession().EnsureConfigured()
			if got := writes(); got != 5 {
				t.Fatalf("initial setup launched %d clients, want 5", got)
			}
			prev[0].GetTmuxSession().EnsureConfigured()
			if got := writes(); got != 5 {
				t.Fatalf("warm reopen launched %d extra clients", got-5)
			}
			rows.Instances[1].Title = "Kilo00"
			switch tc.name {
			case "target renamed":
				rows.Instances[0].Title = "Other"
			case "new spawn":
				rows.Instances[0].LastStartedAt = time.Now()
			}
			next := load()
			if tc.name == "changed overrides" {
				next[0].GetTmuxSession().OptionOverrides = map[string]string{"escape-time": "20"}
			}
			CarryOverReloadState(prev, next)
			t.Setenv("FAIL_BAR", "no")
			t.Setenv("LIVE", tc.identity)
			t.Setenv("MOUSE", tc.mouse)
			start := time.Now()
			next[0].GetTmuxSession().EnsureConfigured()
			t.Logf("reopen after peer rename took %v", time.Since(start))
			next[0].GetTmuxSession().EnsureConfigured()
			if got := writes() - 5; got != tc.wantWrites {
				t.Fatalf("reopen after peer rename launched %d setup clients, want %d", got, tc.wantWrites)
			}
		})
	}
}

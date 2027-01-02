package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// Runs the real binary, so the starter's arguments pass through the same
// command path a boot uses, with and without the core registry.
func TestAutostartRunStartsEnabledSessionWithRealBinary(t *testing.T) {
	for name, extra := range map[string][]string{"registry": nil, "legacy": {envCoreRegistry + "=0"}} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			tmuxDir, err := os.MkdirTemp("", "ad-autostart-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cleanupPrivateTmux(t, tmuxDir) })
			env := append([]string{"TMUX_TMPDIR=" + tmuxDir}, extra...)
			run := func(want int, args ...string) map[string]any {
				t.Helper()
				stdout, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
				if code != want {
					t.Fatalf("%v: exit %d, want %d\n%s\n%s", args, code, want, stdout, stderr)
				}
				out := map[string]any{}
				if err := json.Unmarshal([]byte(stdout), &out); err != nil {
					t.Fatalf("%v: %v\n%s", args, err, stdout)
				}
				return out
			}
			add := func(title string) string {
				t.Helper()
				id, _ := run(0, "add", t.TempDir(), "-t", title, "-c", "sleep 300", "--json")["id"].(string)
				if id == "" {
					t.Fatalf("add %s returned no id", title)
				}
				return id
			}
			status := func(id string) any {
				t.Helper()
				return run(0, "session", "show", id, "--json")["tmux_session"]
			}
			chosen := add("chosen")
			// Its title is an id that no session has.
			decoy := add("00000000-1111111111")

			run(2, "session", "start", "00000000-1111111111", "--exact-id", "--json")
			if got := run(0, "session", "show", decoy, "--json")["status"]; got == "running" || got == "waiting" {
				t.Fatalf("exact id started a session by its title: status %v", got)
			}
			run(0, "autostart", "enable", chosen, "--json")
			res := run(0, "autostart", "run", "--once", "--json")
			t.Logf("first pass: %v; tmux %v", res, status(chosen))
			// A started session refuses a second start.
			if msg, _ := run(1, "session", "start", chosen, "--exact-id", "--json")["error"].(string); msg == "" {
				t.Fatal("the enabled session was not started")
			}
			run(0, "session", "stop", chosen, "--json")
			second := run(0, "autostart", "run", "--once", "--json")
			t.Logf("second pass: %v", second)
			if got := run(0, "session", "show", chosen, "--json")["status"]; got != "stopped" {
				t.Fatalf("a stopped session came back in the same boot: status %v", got)
			}
		})
	}
}

// New groups run one session at a time. After a reboot a sibling can still be
// stored as running although its pane is gone, and must not hold that slot.
func TestAutostartInCappedGroupWithRealBinary(t *testing.T) {
	for name, extra := range map[string][]string{"registry": nil, "legacy": {envCoreRegistry + "=0"}} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			tmuxDir, err := os.MkdirTemp("", "ad-autostart-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cleanupPrivateTmux(t, tmuxDir) })
			env := append([]string{"TMUX_TMPDIR=" + tmuxDir}, extra...)
			run := func(want int, args ...string) map[string]any {
				t.Helper()
				stdout, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
				if code != want {
					t.Fatalf("%v: exit %d, want %d\n%s\n%s", args, code, want, stdout, stderr)
				}
				out := map[string]any{}
				if err := json.Unmarshal([]byte(stdout), &out); err != nil {
					t.Fatalf("%v: %v\n%s", args, err, stdout)
				}
				return out
			}
			run(0, "group", "create", "serial", "--json")
			add := func(title string) string {
				t.Helper()
				id, _ := run(0, "add", t.TempDir(), "-t", title, "-g", "serial", "-c", "sleep 300", "--json")["id"].(string)
				if id == "" {
					t.Fatalf("add %s returned no id", title)
				}
				return id
			}
			status := func(id string) any {
				t.Helper()
				return run(0, "session", "show", id, "--json")["status"]
			}
			pass := func() map[string]any {
				t.Helper()
				profiles, _ := run(0, "autostart", "run", "--once", "--json")["profiles"].(map[string]any)
				res, _ := profiles["default"].(map[string]any)
				if res == nil {
					t.Fatal("no pass result for the default profile")
				}
				return res
			}

			sibling, first, second := add("sibling"), add("first"), add("second")
			// Reboot: the sibling's row says running, its tmux server is gone.
			run(0, "session", "start", sibling, "--json")
			testutil.KillTmuxServersUnder(tmuxDir)
			db := openSubprocessDB(t, home)
			if err := db.WriteStatus(sibling, "running", "shell"); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			run(0, "autostart", "enable", first, "--json")
			if res := pass(); res["started"] != float64(1) {
				t.Fatalf("a dead sibling held the slot: %v", res)
			}

			// first is live now, so the group is really full.
			run(0, "autostart", "enable", second, "--json")
			if res := pass(); res["started"] != float64(0) || res["failed"] != float64(1) {
				t.Fatalf("the cap was ignored: %v", res)
			}
			if got := status(second); got == "queued" || got == "running" {
				t.Fatalf("a refused autostart left status %v", got)
			}
			run(0, "session", "stop", first, "--json")
		})
	}
}

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// `list --all --json` rows carry the same fields and the same live status as
// `-p <profile> list --json` (status, substate, archived, last_activity_at,
// profile...), so one call can list every profile of a host. Before, the
// all-profiles rows were a stored-fields-only subset: no status, no archived
// flag, no activity time.
func TestListAllJSON_RowsMatchSingleProfileRows(t *testing.T) {
	parallelSubprocessTest(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home := t.TempDir()
	tmuxDir := shortTempDir(t, "adla")
	env := []string{"TMUX_TMPDIR=" + tmuxDir}
	t.Cleanup(func() { testutil.KillTmuxServersUnder(tmuxDir) })

	run := func(extra []string, args ...string) string {
		t.Helper()
		stdout, stderr, code := runAgentDeckEnv(t, home, "", append(append([]string{}, env...), extra...), args...)
		if code != 0 {
			t.Fatalf("%v: exit %d\nstdout: %s\nstderr: %s", args, code, stdout, stderr)
		}
		return stdout
	}

	// Two profiles, each with a running, a stopped and an archived row.
	type seeded struct{ profile, title, kind string }
	seeds := []seeded{
		{"default", "alpha-run", "running"},
		{"default", "beta-stop", "stopped"},
		{"default", "gamma-arch", "archived"},
		{"work", "delta-run", "running"},
		{"work", "eps-stop", "stopped"},
		{"work", "zeta-arch", "archived"},
	}
	for _, s := range seeds {
		dir := filepath.Join(home, "proj", s.title)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		run(nil, "-p", s.profile, "add", dir, "-t", s.title, "-c", "bash", "-g", "grp-"+s.profile)
		run(nil, "-p", s.profile, "session", "start", s.title)
		switch s.kind {
		case "stopped":
			run(nil, "-p", s.profile, "session", "stop", s.title)
		case "archived":
			run(nil, "-p", s.profile, "session", "stop", s.title)
			run(nil, "-p", s.profile, "session", "archive", s.title)
		}
	}
	t.Cleanup(func() {
		for _, s := range seeds {
			runAgentDeckEnv(t, home, "", env, "-p", s.profile, "session", "stop", s.title)
		}
	})
	// A profile that cannot be loaded is skipped, never fatal.
	broken := filepath.Join(home, ".agent-deck", "profiles", "broken")
	if err := os.MkdirAll(broken, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, "state.db"), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Let a just-started shell settle so two listings read the same status.
	time.Sleep(2 * time.Second)

	decode := func(args []string, out string) []map[string]any {
		t.Helper()
		var rows []map[string]any
		if err := json.Unmarshal([]byte(out), &rows); err != nil || rows == nil {
			t.Fatalf("%v: want a JSON array, got %q (err %v)", args, out, err)
		}
		return rows
	}
	byTitle := func(rows []map[string]any) map[string]map[string]any {
		m := map[string]map[string]any{}
		for _, r := range rows {
			title, _ := r["title"].(string)
			m[title] = r
		}
		return m
	}
	keys := func(r map[string]any) string {
		var ks []string
		for k := range r {
			// Volatile between two calls: who is attached, and when a
			// waiting row started waiting.
			if k == "viewers" || k == "waiting_since" {
				continue
			}
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return strings.Join(ks, ",")
	}

	for _, mode := range []struct {
		name string
		env  []string
	}{
		{"registry", nil},
		{"legacy", []string{envCoreRegistry + "=0"}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			allArgs := []string{"list", "--all", "--json"}
			all := byTitle(decode(allArgs, run(mode.env, allArgs...)))

			for _, s := range seeds {
				row, ok := all[s.title]
				if !ok {
					t.Fatalf("%s missing from list --all --json: %v", s.title, all)
				}
				if row["profile"] != s.profile {
					t.Errorf("%s profile = %v, want %q", s.title, row["profile"], s.profile)
				}
				status, _ := row["status"].(string)
				archived, hasArchived := row["archived"].(bool)
				lastActivity, _ := row["last_activity_at"].(string)
				if status == "" {
					t.Errorf("%s: no status in list --all --json row: %v", s.title, row)
				}
				if !hasArchived {
					t.Errorf("%s: no archived flag in list --all --json row: %v", s.title, row)
				}
				if lastActivity == "" {
					t.Errorf("%s: no last_activity_at in list --all --json row: %v", s.title, row)
				}
				switch s.kind {
				case "running":
					if status == "stopped" || status == "error" || status == "" || archived {
						t.Errorf("%s: live session reads status %q archived %v", s.title, status, archived)
					}
				case "stopped":
					if status != "stopped" || archived {
						t.Errorf("%s: status %q archived %v, want stopped, not archived", s.title, status, archived)
					}
				case "archived":
					if !archived {
						t.Errorf("%s: archived = false, want true", s.title)
					}
				}
			}

			// Same fields and the same status as the single-profile listing.
			for _, profile := range []string{"default", "work"} {
				oneArgs := []string{"-p", profile, "list", "--json"}
				one := decode(oneArgs, run(mode.env, oneArgs...))
				for _, want := range one {
					title := want["title"].(string)
					got := all[title]
					if got == nil {
						t.Errorf("%s (profile %s) missing from list --all --json", title, profile)
						continue
					}
					if keys(got) != keys(want) {
						t.Errorf("%s: list --all --json fields\n  %s\nwant (from -p %s list --json)\n  %s", title, keys(got), profile, keys(want))
					}
					for _, field := range []string{"id", "status", "substate", "archived", "profile", "group", "tool", "status_source"} {
						if got[field] != want[field] {
							t.Errorf("%s: %s = %v in list --all --json, %v in -p %s list --json", title, field, got[field], want[field], profile)
						}
					}
				}
			}

			// --no-archived drops the archived rows and keeps the others.
			naArgs := []string{"list", "--all", "--json", "--no-archived"}
			na := byTitle(decode(naArgs, run(mode.env, naArgs...)))
			for _, s := range seeds {
				_, listed := na[s.title]
				if listed == (s.kind == "archived") {
					t.Errorf("--no-archived: %s (%s) listed = %v", s.title, s.kind, listed)
				}
				if listed {
					if st, _ := na[s.title]["status"].(string); st == "" {
						t.Errorf("--no-archived: %s has no status", s.title)
					}
				}
			}
		})
	}
}

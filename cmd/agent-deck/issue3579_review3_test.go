package main

import (
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #3579 re-review (security): a profile name is a literal directory name. A
// name with %XX, '#' or '?' must not make SQLite open a different file, so
// it can neither reach a database outside the profiles directory nor create
// one there.
func TestIssue3579URINamesStayInTheProfilesDir(t *testing.T) {
	const dotdot = "%2e%2e%2f%2e%2e%2f%2e%2e%2f%2e%2e%2f"
	t.Run("existing outside database", func(t *testing.T) {
		home := t.TempDir()
		victim := filepath.Join(home, "victim", "state.db")
		if err := os.MkdirAll(filepath.Dir(victim), 0o700); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", victim)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE foreign_app (x)"); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		name := dotdot + "victim"
		if _, stderr, code := runAgentDeck(t, home, "profile", "create", name); code != 0 {
			t.Fatalf("profile create: %s", stderr)
		}
		for _, args := range [][]string{{"list", "--json"}, {"group", "list"}} {
			if _, stderr, code := runAgentDeck(t, home, append([]string{"-p", name}, args...)...); code != 0 {
				t.Errorf("%v: exit %d, stderr %q", args, code, stderr)
			}
		}
		if got := sqliteTables(t, victim); len(got) != 1 || got[0] != "foreign_app" {
			t.Fatalf("a database outside the profiles directory was rewritten: tables %v", got)
		}
	})
	t.Run("new outside database", func(t *testing.T) {
		home := t.TempDir()
		name := dotdot + "pwned.db#"
		if _, stderr, code := runAgentDeck(t, home, "profile", "create", name); code != 0 {
			t.Fatalf("profile create: %s", stderr)
		}
		if _, stderr, code := runAgentDeck(t, home, "-p", name, "list", "--json"); code != 0 {
			t.Errorf("list: exit %d, stderr %q", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(home, "pwned.db")); !os.IsNotExist(err) {
			t.Fatalf("a file outside the profiles directory was created (stat: %v)", err)
		}
	})
	// No file appears outside the named profile's own directory, for
	// existing-only reads of a missing profile and for creation alike.
	for _, name := range []string{"a%2fb", dotdot + "x", "x#", "q?mode=rwc", "50%"} {
		t.Run("contained "+name, func(t *testing.T) {
			home := t.TempDir()
			profiles := filepath.Join(home, ".local", "share", "agent-deck", "profiles")
			if _, stderr, code := runAgentDeck(t, home, "profile", "create", "default"); code != 0 {
				t.Fatalf("create default: %s", stderr)
			}
			before := filesUnder(t, home)
			if _, _, code := runAgentDeck(t, home, "-p", name, "list", "--json"); code == 0 {
				t.Errorf("unknown profile %q was accepted", name)
			}
			if added := newFiles(before, filesUnder(t, home)); len(added) != 0 {
				t.Errorf("a read of unknown profile %q created %v", name, added)
			}
			if _, stderr, code := runAgentDeck(t, home, "-p", name, "group", "create", "g1"); code != 0 {
				t.Fatalf("group create: exit %d, stderr %q", code, stderr)
			}
			// Its store goes in its own directory; nothing lands in another
			// profile's directory or outside agent-deck's own roots.
			own := filepath.Join(profiles, name) + string(filepath.Separator)
			for _, f := range newFiles(before, filesUnder(t, home)) {
				inProfiles := strings.HasPrefix(f, profiles+string(filepath.Separator))
				inRoots := false
				for _, r := range []string{".local/share/agent-deck", ".config", ".cache", ".agent-deck"} {
					inRoots = inRoots || strings.HasPrefix(f, filepath.Join(home, r)+string(filepath.Separator))
				}
				// The default profile's WAL sidecars may appear on any open.
				defaultSidecar := strings.HasPrefix(f, filepath.Join(profiles, "default", "state.db-"))
				if (inProfiles && !strings.HasPrefix(f, own) && !defaultSidecar) || !inRoots {
					t.Errorf("creating profile %q wrote %s outside its directory", name, f)
				}
			}
			stdout, stderr, code := runAgentDeck(t, home, "-p", name, "group", "list", "--json")
			if code != 0 || !strings.Contains(stdout, "g1") {
				t.Fatalf("group list: exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
}

// Profiles whose names hold '#' or '%' keep their data, as on main.
func TestIssue3579URINamesKeepWorking(t *testing.T) {
	for _, name := range []string{"team#2", "p%41", "100%"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			if _, stderr, code := runAgentDeck(t, home, "-p", name, "group", "create", "g1"); code != 0 {
				t.Fatalf("group create: exit %d, stderr %q", code, stderr)
			}
			stdout, stderr, code := runAgentDeck(t, home, "-p", name, "group", "list", "--json")
			if code != 0 || !strings.Contains(stdout, "g1") {
				t.Fatalf("group list: exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			if _, stderr, code := runAgentDeck(t, home, "-p", name, "list", "--json"); code != 0 {
				t.Fatalf("list: exit %d, stderr %q", code, stderr)
			}
		})
	}
}

// Every unknown-profile and storage-open error is printed through one
// sanitizer, with control characters in the profile name and in the data
// path (the split-root and stat errors carry both).
func TestIssue3579ProfileErrorsAreSanitized(t *testing.T) {
	const name = "a\x1b]0;pwned\x07b"
	home := filepath.Join(t.TempDir(), "h\x1b[2Jome\x07")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Run("split root", func(t *testing.T) {
		legacy := filepath.Join(home, ".agent-deck")
		xdg := filepath.Join(home, ".local", "share", "agent-deck")
		seedStoreCLI(t, legacy, cliTestProfile, 1)
		seedStoreCLI(t, xdg, name, 1)
		stdout, stderr, code := runAgentDeck(t, home, "-p", name, "list", "--json")
		if code == 0 || !strings.Contains(stderr, "migrate-paths") || strings.ContainsAny(stdout+stderr, "\x1b\x07") {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
	t.Run("stat error", func(t *testing.T) {
		home := filepath.Join(home, "stat")
		for _, root := range []string{".agent-deck", ".local/share/agent-deck"} {
			dir := filepath.Join(home, root, "profiles")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		stdout, stderr, code := runAgentDeck(t, home, "-p", name, "list")
		if code == 0 || stderr == "" || strings.ContainsAny(stdout+stderr, "\x1b\x07") {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
}

// Read-only commands open existing-only: an unknown profile is refused with
// the unknown-profile error and nothing named after it is created anywhere.
func TestIssue3579ReadCommandsRefuseUnknownProfile(t *testing.T) {
	for _, args := range [][]string{
		{"trace"},
		{"trace", "stats"},
		{"trace", "ingest"},
		{"events", "stats"},
		{"list", "--cached", "--json"},
		{"inbox", "export"},
		{"inbox", "export", "--json"},
		{"session", "start", "x"},
		{"session", "stop", "x"},
		{"session", "restart", "x"},
		{"ask", "list"},
		{"stats"},
		{"stats", "security"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := t.TempDir()
			for _, p := range []string{"default", "personal"} {
				if _, stderr, code := runAgentDeck(t, home, "profile", "create", p); code != 0 {
					t.Fatalf("create %s: %s", p, stderr)
				}
			}
			stdout, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE=fresh"}, args...)
			if code == 0 || !strings.Contains(stderr, `unknown profile "fresh"`) {
				t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
			}
			_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
				if err == nil && strings.Contains(d.Name(), "fresh") {
					t.Errorf("%v created %s", args, p)
				}
				return nil
			})
		})
	}
}

// The trace hook resolves its profile once: the profile it checks is the
// one it writes. A name inferred from CLAUDE_CONFIG_DIR that falls back to
// the default profile spools under default, never under the inferred name.
func TestIssue3579TraceHookChecksAndWritesOneProfile(t *testing.T) {
	home := t.TempDir()
	if _, stderr, code := runAgentDeck(t, home, "profile", "create", "default"); code != 0 {
		t.Fatalf("create default: %s", stderr)
	}
	env := []string{
		"AGENTDECK_PROFILE=",
		"CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude-ghost"),
		"AGENTDECK_INSTANCE_ID=callback-test",
		"AGENTDECK_TRACE=metadata",
	}
	stdin := `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash"}`
	if _, stderr, code := runAgentDeckEnv(t, home, stdin, env, "trace", "hook"); code != 0 {
		t.Fatalf("trace hook: exit %d, stderr %q", code, stderr)
	}
	assertNoProfileDir(t, home, "ghost")
}

// The create hint is a command that works: `profile create help` prints
// help instead of creating a profile, so such a name gets no hint.
func TestIssue3579HintIsUsable(t *testing.T) {
	for _, name := range []string{"help"} {
		home := t.TempDir()
		_, stderr, code := runAgentDeck(t, home, "-p", name, "list")
		if code == 0 || !strings.Contains(stderr, "unknown profile") || strings.Contains(stderr, "Create it with") {
			t.Errorf("-p %q: exit %d, stderr %q", name, code, stderr)
		}
	}
}

// Remembering a kimi-hooks answer never creates a profile store.
func TestIssue3579KimiDecisionCreatesNoStore(t *testing.T) {
	home := t.TempDir()
	env := []string{"KIMI_CODE_HOME=" + filepath.Join(home, "kimi")}
	if _, stderr, code := runAgentDeckEnv(t, home, "", env, "kimi-hooks", "install"); code != 0 {
		t.Fatalf("kimi-hooks install: exit %d, stderr %q", code, stderr)
	}
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "state.db" {
			t.Errorf("kimi-hooks install created %s", p)
		}
		return nil
	})
}

func sqliteTables(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func filesUnder(t *testing.T, root string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out[p] = true
		}
		return nil
	})
	return out
}

func newFiles(before, after map[string]bool) []string {
	var out []string
	for f := range after {
		if !before[f] {
			out = append(out, f)
		}
	}
	return out
}

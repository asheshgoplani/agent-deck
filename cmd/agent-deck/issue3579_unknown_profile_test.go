package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestIssue3579UnknownProfile(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  string
		args []string
	}{
		{"flag", "", []string{"-p", "personnal", "list", "--json"}},
		{"env", "personnal", []string{"list", "--json"}},
		{"status", "personal", []string{"--profile=personnal", "status"}},
		{"session", "personnal", []string{"session", "show", "missing"}},
		{"send", "personnal", []string{"session", "send", "missing", "--", "--help"}},
		{"usage", "personnal", []string{"usage"}},
		{"inbox", "personnal", []string{"inbox", "list"}},
		{"global flag", "personnal", []string{"--run-hooks", "ls"}},
		{"watcher", "personnal", []string{"watcher", "list"}},
		{"group", "personnal", []string{"group", "list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			for _, name := range []string{"personal", "default"} {
				if _, stderr, code := runAgentDeck(t, home, "profile", "create", name); code != 0 {
					t.Fatalf("create %s: %s", name, stderr)
				}
			}
			start := time.Now()
			stdout, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE=" + tc.env}, tc.args...)
			t.Logf("%v in %s: exit %d, stdout %q, stderr %q", tc.args, time.Since(start), code, stdout, stderr)
			const want = "unknown profile \"personnal\"; existing profiles: default, personal. Create it with: agent-deck profile create personnal\n"
			if code == 0 || stdout != "" || stderr != want {
				t.Errorf("want nonzero exit, empty stdout and stderr %q", want)
			}
			for _, root := range []string{".agent-deck", ".local/share/agent-deck"} {
				dir := filepath.Join(home, root, "profiles", "personnal")
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Errorf("unexpected profile directory %s (stat: %v)", dir, err)
				}
			}
		})
	}
}

func TestIssue3579ProfileCreation(t *testing.T) {
	_, project := setupLaunchGroupResolveTest(t) // puts a fake tmux on PATH
	for _, tc := range []struct {
		name string
		env  string
		args []string
	}{
		{"explicit", "work", []string{"profile", "create", "work", "--json"}},
		{"add", "other", []string{"-p", "work", "add", project, "-c", "shell", "--no-parent", "--json"}},
		{"launch", "work", []string{"launch", project, "-c", "shell", "-g", "new", "--no-wait", "--no-parent", "--json"}},
		// Review findings: documented first-use flows that create the profile.
		{"conductor setup", "work", []string{"conductor", "setup", "ops", "--json", "--no-heartbeat", "--no-orders"}},
		{"try", "work", []string{"try", "exp1", "-c", "shell", "--json"}},
		{"group create", "work", []string{"group", "create", "g1", "--json"}},
		{"watcher create", "work", []string{"watcher", "create", "webhook", "--name", "w1", "--port", "18793"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			stdout, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE=" + tc.env}, tc.args...)
			const notice = "created new profile \"work\"\n"
			wantJSON := tc.args[len(tc.args)-1] == "--json"
			if code != 0 || (wantJSON && !json.Valid([]byte(stdout))) || strings.Count(stderr, notice) != 1 {
				t.Fatalf("creation: exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			if _, stderr, code := runAgentDeck(t, home, "-p", "work", "list", "--json"); code != 0 || strings.Contains(stderr, notice) {
				t.Fatalf("existing profile: exit %d, stderr %q", code, stderr)
			}
		})
	}
}

func TestIssue3579ProfileFallbacks(t *testing.T) {
	home := t.TempDir()
	if _, stderr, code := runAgentDeck(t, home, "-p", "default", "list"); code != 0 {
		t.Fatalf("fresh default: %s", stderr)
	}
	env := []string{"AGENTDECK_PROFILE=", "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude-ghost")}
	_, stderr, code := runAgentDeckEnv(t, home, "", env, "list")
	if code != 0 || !strings.Contains(stderr, `falling back to profile "default"`) {
		t.Fatalf("inferred profile: exit %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".local/share/agent-deck/profiles/ghost")); !os.IsNotExist(err) {
		t.Fatalf("inferred profile created: %v", err)
	}
}

func TestIssue3579TUICreation(t *testing.T) {
	notice := []byte(`created new profile "fresh"`)
	out, _, _ := issue3105Run(t, channelsCLIBinary(t), []string{"-p", "fresh"}, func(out []byte) bool {
		return bytes.Contains(out, []byte("\x1b[?1049h"))
	})
	if count := bytes.Count(out, notice); count != 1 {
		t.Fatalf("TUI printed %d creation notices, want 1", count)
	}
}

func TestIssue3579ProfileHintQuotesInput(t *testing.T) {
	home := t.TempDir()
	_, stderr, code := runAgentDeck(t, home, "-p", "work; echo oops", "list")
	if code == 0 || !strings.Contains(stderr, "agent-deck profile create 'work; echo oops'") {
		t.Fatalf("unsafe creation hint: %q", stderr)
	}
}

func TestIssue3579StatusCallbacks(t *testing.T) {
	for command, payload := range map[string]string{
		"hook-handler": `{"hook_event_name":"turn_start","source":"pi","cwd":"/tmp"}`,
		"codex-notify": `{"type":"agent-turn-complete"}`,
	} {
		t.Run(command, func(t *testing.T) {
			home := t.TempDir()
			env := []string{"AGENTDECK_PROFILE=unconfigured", "AGENTDECK_INSTANCE_ID=callback-test"}
			_, stderr, code := runAgentDeckEnv(t, home, payload, env, command)
			if code != 0 {
				t.Fatalf("callback exited %d: %s", code, stderr)
			}
			root := filepath.Join(home, ".local/share/agent-deck")
			if _, err := os.Stat(filepath.Join(root, "hooks/callback-test.json")); err != nil {
				t.Fatalf("missing instance status: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "profiles/unconfigured")); !os.IsNotExist(err) {
				t.Fatalf("unexpected profile directory: %v", err)
			}
		})
	}
}

// Commands that never open the selected profile's session store are not
// subject to the profile rule (#3579 review): they keep working under a
// stale or mistyped AGENTDECK_PROFILE and create nothing.
func TestIssue3579CommandsWithoutTheStore(t *testing.T) {
	for _, args := range [][]string{
		{"remote", "list"},
		{"conductor", "status"},
		{"doctor"},
		{"system", "stats", "--json"},
		{"pi-hooks", "status", "--json"},
		{"__complete", "profiles"},
		{"try", "--list"},
		// Help never needs the store, wherever the help token is.
		{"session", "help"},
		{"worktree", "checkpoint", "save", "--help"},
		{"inbox", "dead-letter", "list", "--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := t.TempDir()
			_, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE=personnal"}, args...)
			if strings.Contains(stderr, "unknown profile") {
				t.Fatalf("%v rejected the profile (exit %d): %q", args, code, stderr)
			}
			assertNoProfileDir(t, home, "personnal")
		})
	}
}

// A completion reader or a hook never creates the profile it runs under,
// including when a help token follows the completion kind (#3579 review).
func TestIssue3579QuietReadersCreateNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stdin string
		env   []string
		args  []string
	}{
		{"complete sessions", "", nil, []string{"__complete", "sessions", "--help"}},
		{"complete groups", "", nil, []string{"__complete", "groups"}},
		{"claude session start", `{"hook_event_name":"SessionStart","session_id":"s1","cwd":"/tmp"}`,
			[]string{"AGENTDECK_INSTANCE_ID=callback-test"}, []string{"hook-handler"}},
		{"claude prompt", `{"hook_event_name":"UserPromptSubmit","session_id":"s1","cwd":"/tmp"}`,
			[]string{"AGENTDECK_INSTANCE_ID=callback-test", "AGENTDECK_TRACE=metadata"}, []string{"hook-handler"}},
		{"trace hook", `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash"}`,
			[]string{"AGENTDECK_INSTANCE_ID=callback-test", "AGENTDECK_TRACE=metadata"}, []string{"trace", "hook"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			env := append([]string{"AGENTDECK_PROFILE=unconfigured"}, tc.env...)
			stdout, stderr, code := runAgentDeckEnv(t, home, tc.stdin, env, tc.args...)
			if code != 0 || strings.Contains(stderr, "unknown profile") {
				t.Fatalf("%v: exit %d, stdout %q, stderr %q", tc.args, code, stdout, stderr)
			}
			if strings.HasPrefix(tc.args[0], "__complete") && stdout != "" {
				t.Fatalf("completion printed candidates for a missing profile: %q", stdout)
			}
			assertNoProfileDir(t, home, "unconfigured")
		})
	}
}

// Conductor metadata can name a profile that was deleted. Reading it must
// report that, not recreate the profile (#3579 review).
func TestIssue3579StaleConductorMetadata(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	if _, stderr, code := runAgentDeck(t, home, "profile", "create", "default"); code != 0 {
		t.Fatalf("create default: %s", stderr)
	}
	dir, err := session.ConductorNameDir("ops")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := `{"name":"ops","agent":"claude","profile":"gone","heartbeat_enabled":false,"heartbeat_interval":15}`
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runAgentDeck(t, home, "conductor", "status", "--json")
	if code != 0 || !strings.Contains(stdout, `"profile_missing": true`) {
		t.Errorf("status: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	stdout, stderr, code = runAgentDeck(t, home, "conductor", "list")
	if code != 0 || !strings.Contains(stdout, "profile missing") {
		t.Errorf("list: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, stderr, code = runAgentDeck(t, home, "conductor", "teardown", "ops"); code != 0 {
		t.Errorf("teardown: exit %d, stderr %q", code, stderr)
	}
	assertNoProfileDir(t, home, "gone")
}

// A profile whose store sits under the other data root gets that root's
// explanation, not a "profile create" hint that cannot work (#3579 review).
func TestIssue3579SplitStoreProfile(t *testing.T) {
	home := t.TempDir()
	legacyRoot := filepath.Join(home, ".agent-deck")
	xdgRoot := filepath.Join(home, ".local", "share", "agent-deck")
	seedStoreCLI(t, legacyRoot, cliTestProfile, 3)
	seedStoreCLI(t, xdgRoot, cliTestProfile, 0)
	seedStoreCLI(t, xdgRoot, "stranded", 1)
	stdout, stderr, code := runAgentDeck(t, home, "-p", "stranded", "list", "--json")
	if code == 0 || strings.Contains(stderr, "profile create stranded") || !strings.Contains(stdout+stderr, "migrate-paths") {
		t.Fatalf("split store: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(legacyRoot, "profiles", "stranded")); !os.IsNotExist(err) {
		t.Fatalf("second store created under the active root: %v", err)
	}
}

// The create hint names exactly the profile it would create; a name that
// cannot be created as written gets no hint (#3579 review).
func TestIssue3579HintOnlyForCreatableNames(t *testing.T) {
	for _, name := range []string{"../../../../tmp/evil", "a\x1b[31mb"} {
		home := t.TempDir()
		_, stderr, code := runAgentDeck(t, home, "-p", name, "list")
		if code == 0 || !strings.Contains(stderr, "unknown profile") || strings.Contains(stderr, "profile create") ||
			strings.Contains(stderr, "\x1b[") {
			t.Errorf("-p %q: exit %d, stderr %q", name, code, stderr)
		}
		if _, err := os.Stat("/tmp/evil"); err == nil {
			t.Errorf("profile store created outside the profiles directory")
		}
	}
}

// Error text that carries a name from the filesystem never reaches the
// terminal raw (#3579 review, security).
func TestIssue3579StoreErrorIsEscaped(t *testing.T) {
	home := t.TempDir()
	const name = "a\x1b]0;pwned\x07b"
	for _, root := range []string{".agent-deck", ".local/share/agent-deck"} {
		dir := filepath.Join(home, root, "profiles")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		// A file where the profile directory should be: stat fails with
		// ENOTDIR on a path that holds the control characters.
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, code := runAgentDeck(t, home, "-p", name, "list")
	if code == 0 || strings.ContainsAny(stdout+stderr, "\x1b\x07") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func assertNoProfileDir(t *testing.T, home, name string) {
	t.Helper()
	for _, root := range []string{".agent-deck", ".local/share/agent-deck"} {
		dir := filepath.Join(home, root, "profiles", name)
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("unexpected profile directory %s (stat: %v)", dir, err)
		}
	}
}

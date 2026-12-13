package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		{"remote", "personnal", []string{"remote", "list"}},
		{"conductor", "personnal", []string{"conductor", "status"}},
		{"global flag", "personnal", []string{"--run-hooks", "ls"}},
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			stdout, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE=" + tc.env}, tc.args...)
			const notice = "created new profile \"work\"\n"
			if code != 0 || !json.Valid([]byte(stdout)) || strings.Count(stderr, notice) != 1 {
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

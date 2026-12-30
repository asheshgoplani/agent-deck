package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteSessionCommandUnsupported(t *testing.T) {
	old := "Error: unknown session command: command\nUsage: agent-deck session <command> [options]\n..."
	if !remoteSessionCommandUnsupported([]string{"session", "command", "abc", "/model opus"}, 1, old) {
		t.Fatal("older remote reply must be detected")
	}
	if remoteSessionCommandUnsupported([]string{"session", "command", "abc", "/model opus"}, 1, "Error: session not found") {
		t.Fatal("other remote errors must pass through unchanged")
	}
	if remoteSessionCommandUnsupported([]string{"session", "show", "abc"}, 1, old) {
		t.Fatal("only session command must trigger the older-remote message")
	}
	if remoteSessionCommandUnsupported([]string{"session", "command", "abc", "/model opus"}, 0, old) {
		t.Fatal("exit code 0 must never trigger the older-remote message")
	}
	if !isSessionCommandArgs([]string{"session", "command", "abc", "/model opus"}) ||
		isSessionCommandArgs([]string{"command"}) ||
		isSessionCommandArgs([]string{"session", "commands"}) {
		t.Fatal("isSessionCommandArgs must match exactly session command")
	}
}

func TestRemoteSessionCommandUnsupportedMessageAndJSON(t *testing.T) {
	msg := remoteSessionCommandUnsupportedMessage("lab", "1.16.10")
	if strings.Count(msg, "\n") != 0 ||
		!strings.Contains(msg, `remote "lab" runs v1.16.10 without session command`) ||
		!strings.Contains(msg, "agent-deck remote update lab") {
		t.Fatalf("message = %q", msg)
	}
	if unk := remoteSessionCommandUnsupportedMessage("lab", ""); !strings.Contains(unk, "unknown agent-deck version") {
		t.Fatalf("unknown version message = %q", unk)
	}
	var got struct {
		Error         string `json:"error"`
		Remote        string `json:"remote"`
		RemoteVersion string `json:"remote_version"`
	}
	if err := json.Unmarshal(remoteSessionCommandUnsupportedJSON("lab", "1.16.10"), &got); err != nil {
		t.Fatal(err)
	}
	if got.Remote != "lab" || got.RemoteVersion != "1.16.10" || got.Error != msg {
		t.Fatalf("json = %+v", got)
	}
	if err := json.Unmarshal(remoteSessionCommandUnsupportedJSON("lab", ""), &got); err != nil ||
		got.RemoteVersion != remoteVersionUnknown || !strings.Contains(got.Error, "unknown agent-deck version") {
		t.Fatalf("unknown version json = %+v (%v)", got, err)
	}
}

// fakeSessionCommandSSH installs an `ssh` shim on PATH that simulates either
// an older remote without `session command` or a current remote returning
// distinct JSON payloads and exit codes (0, 1, 2).
func fakeSessionCommandSSH(t *testing.T, mode string) string {
	t.Helper()
	shim := t.TempDir()
	log := filepath.Join(shim, "calls.log")
	var body string
	switch mode {
	case "old":
		body = `#!/bin/sh
for cmd; do :; done
printf '%s\n' "$cmd" >> ` + log + `
case "$cmd" in
  *" version")
    printf 'Agent Deck v1.16.10\n'
    exit 0 ;;
  *"'session' 'command'"*)
    printf 'Usage: agent-deck session <command> [options]\n\nCommands:\n  show <id>   Show session\n'
    printf 'Error: unknown session command: command\n' >&2
    exit 1 ;;
esac
printf 'unexpected remote command: %s\n' "$cmd" >&2
exit 1
`
	case "current":
		body = `#!/bin/sh
for cmd; do :; done
printf '%s\n' "$cmd" >> ` + log + `
case "$cmd" in
  *"'session' 'command'"*"'ok-id'"*"'/model opus'"*)
    printf '{"ok":true,"session":"api","session_id":"ok-id","command":"/model opus","kind":"model","before":"Sonnet 5.6","after":"Opus 5.6","evidence":["Set model to Opus 5.6 for this session only"],"steps":["verified"]}\n'
    exit 0 ;;
  *"'session' 'command'"*"'bad-model-id'"*"'/model nope'"*)
    printf '{"ok":false,"session":"api","session_id":"bad-model-id","command":"/model nope","kind":"model","before":"Opus 5.6","after":"","evidence":[],"steps":[],"code":"unknown_model","error":"the /model picker has no entry for nope"}\n'
    exit 1 ;;
  *"'session' 'command'"*"'missing-id'"*"'/model opus'"*)
    printf '{"ok":false,"command":"/model opus","kind":"model","before":"","after":"","evidence":[],"steps":[],"code":"not_found","error":"session not found: missing-id"}\n'
    exit 2 ;;
esac
printf 'unexpected remote command: %s\n' "$cmd" >&2
exit 1
`
	default:
		t.Fatalf("unknown fake ssh mode %q", mode)
	}
	if err := os.WriteFile(filepath.Join(shim, "ssh"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func setupRemoteLabHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	cfg := filepath.Join(home, ".config", "agent-deck", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("[remotes.lab]\nhost = 'test-host'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestRemoteSessionCommand_OlderRemoteDegrades(t *testing.T) {
	home := setupRemoteLabHome(t)
	callLog := fakeSessionCommandSSH(t, "old")

	stdout, stderr, code := runAgentDeck(t, home, "remote", "lab", "session", "command", "abc", "/model opus")
	if code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout must stay empty (no remote usage dump): %q", stdout)
	}
	want := `remote "lab" runs v1.16.10 without session command; update it with 'agent-deck remote update lab'`
	if strings.TrimSpace(stderr) != "Error: "+want {
		t.Fatalf("stderr = %q, want one line %q", stderr, "Error: "+want)
	}

	stdout, stderr, code = runAgentDeck(t, home, "remote", "lab", "session", "command", "abc", "/model opus", "--json")
	if code != 1 {
		t.Fatalf("--json exit = %d, want 1\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if strings.Contains(stderr, "unknown session command") || strings.Contains(stdout, "Usage:") {
		t.Fatalf("raw remote output leaked\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	var got struct {
		Error         string `json:"error"`
		Remote        string `json:"remote"`
		RemoteVersion string `json:"remote_version"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("--json stdout is not valid JSON: %v\n%s", err, stdout)
	}
	if got.Error != want || got.Remote != "lab" || got.RemoteVersion != "1.16.10" {
		t.Fatalf("--json = %+v", got)
	}

	calls, _ := os.ReadFile(callLog)
	if !strings.Contains(string(calls), "'session' 'command'") || !strings.Contains(string(calls), " version") {
		t.Fatalf("expected session command call and version probe, got:\n%s", calls)
	}
}

func TestRemoteSessionCommand_ExitCodeAndJSONPassthrough(t *testing.T) {
	home := setupRemoteLabHome(t)
	_ = fakeSessionCommandSSH(t, "current")

	t.Run("success exit 0", func(t *testing.T) {
		stdout, stderr, code := runAgentDeck(t, home, "remote", "lab", "session", "command", "ok-id", "/model opus", "--json")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		var res struct {
			OK    bool   `json:"ok"`
			After string `json:"after"`
		}
		if err := json.Unmarshal([]byte(stdout), &res); err != nil || !res.OK || res.After != "Opus 5.6" {
			t.Fatalf("unexpected JSON passthrough: err=%v stdout=%q", err, stdout)
		}
	})

	t.Run("unknown_model exit 1", func(t *testing.T) {
		stdout, stderr, code := runAgentDeck(t, home, "remote", "lab", "session", "command", "bad-model-id", "/model nope", "--json")
		if code != 1 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		var res struct {
			OK   bool   `json:"ok"`
			Code string `json:"code"`
		}
		if err := json.Unmarshal([]byte(stdout), &res); err != nil || res.OK || res.Code != "unknown_model" {
			t.Fatalf("unexpected JSON passthrough: err=%v stdout=%q", err, stdout)
		}
	})

	t.Run("not_found exit 2", func(t *testing.T) {
		stdout, stderr, code := runAgentDeck(t, home, "remote", "lab", "session", "command", "missing-id", "/model opus", "--json")
		if code != 2 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		var res struct {
			OK   bool   `json:"ok"`
			Code string `json:"code"`
		}
		if err := json.Unmarshal([]byte(stdout), &res); err != nil || res.OK || res.Code != "not_found" {
			t.Fatalf("unexpected JSON passthrough: err=%v stdout=%q", err, stdout)
		}
	})

	t.Run("refused inputs never contact ssh", func(t *testing.T) {
		callLog := fakeSessionCommandSSH(t, "current")
		for _, args := range [][]string{
			{"remote", "lab", "session", "command", "ok-id", "/login"},
			{"remote", "lab", "session", "command", "ok-id", "/logout"},
			{"remote", "lab", "session", "command", "ok-id", "/compact"},
			{"remote", "lab", "session", "command", "ok-id", "/model opus", "--background"},
			{"remote", "lab", "session", "command", "ok-id", "/model opus", "-p", "other"},
			{"remote", "lab", "session", "command", "ok-id", "/model opus; id"},
			{"remote", "lab", "session", "command", "-worker", "/model opus"},
		} {
			stdout, stderr, code := runAgentDeck(t, home, args...)
			if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "Error:") {
				t.Fatalf("args=%v: want exit 2 with Error on stderr, got code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
			}
		}
		if data, err := os.ReadFile(callLog); err == nil && len(data) > 0 {
			t.Fatalf("refused commands must never invoke ssh, log:\n%s", data)
		}
	})
}

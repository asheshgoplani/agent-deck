package remotemodeltest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRemoteSessionCommandModelSwitchReachesHost verifies that
// `agent-deck remote <host> session command <id> "/model opus" --json`
// forwards the /model command over SSH and returns the host's JSON and exit 0.
func TestRemoteSessionCommandModelSwitchReachesHost(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "agent-deck")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "github.com/asheshgoplani/agent-deck/cmd/agent-deck")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build cmd/agent-deck: %v\n%s", err, out)
	}

	home := t.TempDir()
	cfgPath := filepath.Join(home, ".config", "agent-deck", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("[remotes.lab]\nhost = 'test-host'\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	shimDir := t.TempDir()
	callLog := filepath.Join(shimDir, "calls.log")
	sshScript := `#!/bin/sh
for cmd; do :; done
printf '%s\n' "$cmd" >> ` + callLog + `
case "$cmd" in
  *"'session' 'command'"*"'abc'"*"'/model opus'"*)
    printf '{"ok":true,"session":"api","session_id":"abc","command":"/model opus","kind":"model","before":"Sonnet 5.6","after":"Opus 5.6","evidence":["Set model to Opus 5.6 for this session only"],"steps":["verified"]}\n'
    exit 0 ;;
esac
printf 'unexpected remote command: %s\n' "$cmd" >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(shimDir, "ssh"), []byte(sshScript), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin, "remote", "lab", "session", "command", "abc", "/model opus", "--json")
	cmd.Dir = home
	for _, kv := range os.Environ() {
		key := strings.SplitN(kv, "=", 2)[0]
		if key == "HOME" || key == "PATH" || strings.HasPrefix(key, "XDG_") || strings.HasPrefix(key, "AGENTDECK_") || strings.HasPrefix(key, "TMUX") {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"AGENTDECK_SKIP_UPDATE_CHECK=1",
	)

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("remote lab session command failed: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}

	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("fake ssh was never invoked: %v", err)
	}
	if !strings.Contains(string(calls), "'session' 'command'") || !strings.Contains(string(calls), "'/model opus'") {
		t.Fatalf("ssh did not receive forwarded session command: %s", calls)
	}

	var got struct {
		OK    bool   `json:"ok"`
		After string `json:"after"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || !got.OK || got.After != "Opus 5.6" {
		t.Fatalf("unexpected JSON response: err=%v stdout=%q", err, stdout.String())
	}
}

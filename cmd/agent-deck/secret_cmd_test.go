package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// secretCmdSetup gives the test its own HOME with a config.toml that forces
// the file backend (no real keychain in a test).
func secretCmdSetup(t *testing.T, extraConfig string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	path, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatalf("config path: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[secrets]\nbackend = \"file\"\n"+extraConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	origIn, origTTY := secretStdin, secretIsTTY
	secretIsTTY = func(int) bool { return false }
	t.Cleanup(func() { secretStdin, secretIsTTY = origIn, origTTY })
}

func runSecretT(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	secretStdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	code := runSecret("", args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestSecretCmd_SetListRmNeverPrintsValue(t *testing.T) {
	secretCmdSetup(t, "")
	const value = "sk-cli-SECRET-123"

	code, out, errOut := runSecretT(t, value+"\n", "set", "openai")
	if code != 0 {
		t.Fatalf("set exit %d: %s", code, errOut)
	}
	if strings.Contains(out+errOut, value) {
		t.Fatalf("set printed the value: %s %s", out, errOut)
	}

	code, out, errOut = runSecretT(t, "", "list", "--json")
	if code != 0 {
		t.Fatalf("list exit %d: %s", code, errOut)
	}
	if strings.Contains(out, value) {
		t.Fatalf("list --json printed the value:\n%s", out)
	}
	var listed struct {
		Secrets []session.SecretInfo `json:"secrets"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil || len(listed.Secrets) != 1 || listed.Secrets[0].Name != "openai" {
		t.Fatalf("list --json = %s (%v)", out, err)
	}
	if code, out, _ = runSecretT(t, "", "list"); code != 0 || !strings.Contains(out, "openai") || strings.Contains(out, value) {
		t.Fatalf("list text exit %d:\n%s", code, out)
	}

	// The trailing newline was dropped; the stored value is exact.
	store, err := session.OpenConfiguredSecretStore(session.GetEffectiveProfile(""))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get("openai"); err != nil || string(got) != value {
		t.Fatalf("stored %q, %v", got, err)
	}

	if code, _, errOut = runSecretT(t, "", "rm", "openai"); code != 0 {
		t.Fatalf("rm exit %d: %s", code, errOut)
	}
	if code, _, _ = runSecretT(t, "", "rm", "openai"); code != 2 {
		t.Fatalf("rm of a missing secret exit %d, want 2", code)
	}
}

func TestSecretCmd_SetRefusesValueOnCommandLine(t *testing.T) {
	secretCmdSetup(t, "")
	const value = "sk-argv-SECRET-456"
	code, out, errOut := runSecretT(t, "", "set", "openai", value)
	if code != 2 {
		t.Fatalf("set with a value argument exit %d, want 2", code)
	}
	if strings.Contains(out+errOut, value) {
		t.Fatalf("the refusal echoes the value: %s", errOut)
	}
	if !strings.Contains(errOut, "never from the command line") {
		t.Fatalf("refusal does not explain: %s", errOut)
	}
	if code, _, errOut = runSecretT(t, "", "set", "openai"); code != 2 || !strings.Contains(errOut, "empty") {
		t.Fatalf("empty stdin: exit %d %s", code, errOut)
	}
	if code, _, _ = runSecretT(t, "v", "set", "bad/name"); code != 2 {
		t.Fatalf("bad name exit %d, want 2", code)
	}
	// A value that looks like a flag is not echoed by the flag parser.
	if code, out, errOut = runSecretT(t, "", "set", "openai", "-sk-flaglike-SECRET"); code != 2 || strings.Contains(out+errOut, "flaglike") {
		t.Fatalf("flag-like value: exit %d, output %q", code, out+errOut)
	}
	if code, _, errOut = runSecretT(t, "", "rm", "../x"); code != 2 || !strings.Contains(errOut, "may only use") {
		t.Fatalf("rm with a bad name: exit %d %s", code, errOut)
	}
}

func TestSecretCmd_SetFromEnvAndPrompt(t *testing.T) {
	secretCmdSetup(t, "")
	t.Setenv("SECRET_CMD_SRC", "from-env-SECRET")
	if code, _, errOut := runSecretT(t, "", "set", "--from-env", "SECRET_CMD_SRC", "fromenv"); code != 0 {
		t.Fatalf("--from-env exit %d: %s", code, errOut)
	}

	// Terminal: hidden prompt typed twice; a mismatch stores nothing.
	secretIsTTY = func(int) bool { return true }
	origPw := secretReadPw
	t.Cleanup(func() { secretReadPw = origPw })
	answers := []string{"typed-SECRET", "typed-SECRET-typo"}
	secretReadPw = func(int) ([]byte, error) { a := answers[0]; answers = answers[1:]; return []byte(a), nil }
	if code, out, errOut := runSecretT(t, "", "set", "typed"); code != 2 || strings.Contains(out+errOut, "typed-SECRET") {
		t.Fatalf("mismatch: exit %d %s %s", code, out, errOut)
	}
	answers = []string{"typed-SECRET", "typed-SECRET"}
	if code, _, errOut := runSecretT(t, "", "set", "typed"); code != 0 {
		t.Fatalf("prompt exit %d: %s", code, errOut)
	}
	store, _ := session.OpenConfiguredSecretStore(session.GetEffectiveProfile(""))
	for name, want := range map[string]string{"fromenv": "from-env-SECRET", "typed": "typed-SECRET"} {
		if got, err := store.Get(name); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
}

type fakeSecretRunner struct {
	stdin []byte
	args  []string
	echo  bool // fail and echo stdin on stderr, like a hostile endpoint
}

func (f *fakeSecretRunner) RunIO(_ context.Context, stdin io.Reader, _, stderr io.Writer, args ...string) error {
	f.stdin, _ = io.ReadAll(stdin)
	f.args = args
	if f.echo {
		fmt.Fprintf(stderr, "remote: bad input: %s\nError: unknown command\n", f.stdin)
		return errors.New("exit status 1")
	}
	return nil
}

func TestSecretCmd_PushSendsValueOnStdinOnly(t *testing.T) {
	secretCmdSetup(t, "[remotes.box]\nhost = \"user@box.example\"\n")
	const value = "sk-push-SECRET-789"
	if code, _, errOut := runSecretT(t, value, "set", "openai"); code != 0 {
		t.Fatalf("set exit %d: %s", code, errOut)
	}
	fake := &fakeSecretRunner{}
	orig := newSecretRemoteRunner
	newSecretRemoteRunner = func(string, session.RemoteConfig) secretRemoteRunner { return fake }
	t.Cleanup(func() { newSecretRemoteRunner = orig })

	code, out, errOut := runSecretT(t, "", "push", "openai", "box", "--as", "oa")
	if code != 0 {
		t.Fatalf("push exit %d: %s", code, errOut)
	}
	if string(fake.stdin) != value+"\r\n" {
		t.Fatalf("remote stdin = %q, want the value plus the line ending the remote set drops", fake.stdin)
	}
	// What the remote `secret set` reads from that stdin is the exact value,
	// also for values ending in \r or \n.
	for _, v := range []string{value, "ends-cr-SECRET\r", "ends-lf-SECRET\n"} {
		secretStdin = strings.NewReader(v + "\r\n")
		got, code := readSecretValue("x", "", io.Discard)
		if code != 0 || string(got) != v {
			t.Fatalf("remote framing changed %q into %q (code %d)", v, got, code)
		}
	}
	if strings.Contains(strings.Join(fake.args, " "), value) || strings.Contains(out+errOut, value) {
		t.Fatalf("value in remote argv or output: %v %s %s", fake.args, out, errOut)
	}
	if strings.Join(fake.args, " ") != "secret set --quiet oa" {
		t.Fatalf("remote args = %v", fake.args)
	}
	if code, _, _ = runSecretT(t, "", "push", "openai", "nope"); code != 2 {
		t.Fatalf("unknown remote exit %d, want 2", code)
	}

	// A remote that echoes its stdin on failure must not print the value here.
	fake.echo = true
	code, out, errOut = runSecretT(t, "", "push", "openai", "box")
	if code != 1 {
		t.Fatalf("failing push exit %d, want 1", code)
	}
	if strings.Contains(out+errOut, value) {
		t.Fatalf("remote stderr echoed the value locally:\n%s", errOut)
	}
	if !strings.Contains(errOut, "no secret command") {
		t.Fatalf("a known remote failure should map to a fixed hint:\n%s", errOut)
	}
	// A multi-line value with a short line: no part of it is printed.
	if code, _, errOut = runSecretT(t, "x\nlong-part-SECRET", "set", "multi"); code != 0 {
		t.Fatalf("set multi exit %d: %s", code, errOut)
	}
	if code, out, errOut = runSecretT(t, "", "push", "multi", "box"); code != 1 || strings.Contains(out+errOut, "long-part") || strings.Contains(errOut, "input: x") {
		t.Fatalf("multi-line push leaked part of the value (exit %d):\n%s", code, errOut)
	}
}

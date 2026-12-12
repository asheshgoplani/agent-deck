package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runBridgeNonUTF8 imports the embedded bridge.py with a fake agent-deck CLI
// first on PATH (fakeCLI is its bash body) and runs pyBody with `bridge` and
// `tmp` (a scratch dir) in scope. The snippet prints OK on success.
func runBridgeNonUTF8(t *testing.T, locale, fakeCLI, pyBody string) (string, error) {
	t.Helper()
	py := findPython3()
	if py == "" {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bridge.py"), []byte(conductorBridgePy), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "agent-deck"), []byte("#!/bin/bash\n"+fakeCLI), 0o700); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	script := `
import sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))
sys.path.insert(0, sys.argv[1])
tmp = sys.argv[2]
import bridge
` + pyBody + `
print("OK")
`
	cmd := exec.Command(py, "-I", "-c", script, dir, t.TempDir())
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LC_ALL="+locale, "LANG="+locale)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Regression for #920 (lost again in #1406, CRM defect 513): the bridge read
// child-process output in text mode with strict decoding, so one non-UTF-8
// byte (ANSI art, a truncated multibyte char, locale-encoded output) raised
// UnicodeDecodeError: run_cli crashed the bridge, and a hook that printed such
// a byte was reported as failed. Every row feeds invalid UTF-8 through the
// real code path and wants the call to succeed with the bad bytes replaced
// (U+FFFD), not dropped and not fatal.
func TestBridgeChildOutputSurvivesNonUTF8Bytes(t *testing.T) {
	// \xff\xfe is never valid UTF-8; \xe9 is Latin-1 e-acute.
	fake := `
printf '\xff\xfe \x1b[31mred\x1b[0m {"content": "caf\xe9 reply", "status": "idle"}\n'
printf 'warn \xff\n' >&2
`
	cases := []struct {
		name string
		py   string
	}{
		{"run_cli stdout and stderr", `
r = bridge.run_cli("status")
assert r.returncode == 0, r
assert "red" in r.stdout and "�" in r.stdout, repr(r.stdout)
assert "warn �" in r.stderr, repr(r.stderr)
`},
		{"run_cli with stdin", `
r = bridge.run_cli("session", "send", "x", input_text="hello")
assert r.returncode == 0 and "�" in r.stdout, r
`},
		{"get_session_status", `
s = bridge.get_session_status("conductor-ops")
assert isinstance(s, str), s
`},
		{"get_session_output", `
s = bridge.get_session_output("conductor-ops")
assert "red" in s, repr(s)
`},
		{"run_hook", `
import os, pathlib
hook = pathlib.Path(tmp) / "hook.sh"
hook.write_bytes(b"#!/bin/sh\nprintf 'hook \\377 ok\\n'\nprintf 'err \\376\\n' >&2\nexit 0\n")
os.chmod(hook, 0o700)
code, out, err = bridge.run_hook(hook, {"profile": "p"})
assert code == 0, (code, out, err)
assert out == "hook � ok\n", repr(out)
assert err == "err �\n", repr(err)
`},
	}
	for _, locale := range []string{"C.UTF-8", "C"} {
		for _, tc := range cases {
			t.Run(locale+"/"+tc.name, func(t *testing.T) {
				out, err := runBridgeNonUTF8(t, locale, fake, tc.py)
				if err != nil || !strings.Contains(out, "OK") {
					t.Fatalf("bridge failed on non-UTF-8 child output (#920): %v\n%s", err, out)
				}
			})
		}
	}
}

package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runBridgeWithFakeCLI imports the embedded bridge.py with a fake agent-deck
// on PATH (fakeCLI is its bash body) and runs pyBody with `bridge` in scope.
// The snippet prints OK on success.
func runBridgeWithFakeCLI(t *testing.T, fakeCLI, pyBody string) (string, error) {
	t.Helper()
	py := findPython3()
	if py == "" {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bridge.py"), []byte(conductorBridgePy), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "agent-deck"), []byte("#!/bin/bash\n"+fakeCLI), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `
import sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))
sys.path.insert(0, sys.argv[1])
import bridge
` + pyBody + `
print("OK")
`
	cmd := exec.Command(py, "-c", script, dir)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LC_ALL=C.UTF-8")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Regression for #921: the bridge read `session output -q`, a raw pane
// capture, so Telegram received the statusline frame instead of the
// assistant's reply. It must read the structured `content` of --json output.
func TestRegression_Issue921_BridgeSessionOutputReturnsReplyNotPane(t *testing.T) {
	fake := `
for a in "$@"; do
  if [ "$a" = "--json" ]; then
    printf '{"content": "  REAL-REPLY-921  ", "role": "assistant"}\n'
    exit 0
  fi
done
printf '%s\n' '── claude-opus · ctx 41%% · statusline frame ──'
`
	cases := []struct {
		name string
		py   string
	}{
		{"issue921 get_session_output", `
got = bridge.get_session_output("conductor-ops", profile="work")
assert got == "REAL-REPLY-921", "get_session_output = %r" % (got,)
`},
		{"issue921 get_session_output_state", `
got, _gen = bridge.get_session_output_state("conductor-ops", profile=None)
assert got == "REAL-REPLY-921", "get_session_output_state = %r" % (got,)
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runBridgeWithFakeCLI(t, fake, tc.py)
			if err != nil || !strings.Contains(out, "OK") {
				t.Fatalf("bridge returned the pane frame instead of the reply: %v\n%s", err, out)
			}
		})
	}
}

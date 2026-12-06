package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Regression for #425: heartbeat.sh parsed `conductor status --json` with GNU
// sed alternation (\(true\|false\)), which BSD sed on macOS rejects, so the
// enabled check always failed and no heartbeat was ever sent.
//
// The script runs here against a sed that behaves like BSD sed for GNU-only
// BRE escapes (\| \+ \?): it refuses them. A heartbeat that depends on those
// extensions then never fires, exactly as on macOS.
func TestRegression_Issue425_HeartbeatWorksWithoutGNUSed(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	realSed, err := exec.LookPath("sed")
	if err != nil {
		t.Skip("sed not available")
	}
	cases := []struct {
		name      string
		heartbeat string
		status    string
		wantSend  bool
	}{
		{"issue425 idle conductor gets a heartbeat", "true", "idle", true},
		{"issue425 waiting conductor gets a heartbeat", "true", "waiting", true},
		{"busy conductor is left alone", "true", "running", false},
		{"heartbeat disabled sends nothing", "false", "idle", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)
			conductorDir, err := ConductorNameDir("ops")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(conductorDir, 0o755); err != nil {
				t.Fatal(err)
			}

			bin := filepath.Join(home, "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			sent := filepath.Join(home, "sent.log")
			fake := `#!/bin/bash
while [ "$1" = "-p" ]; do shift 2; done
case "$1 $2" in
  "conductor status") printf '{\n  "conductors": [\n    {\n      "name": "ops",\n      "heartbeat": ` + tc.heartbeat + `\n    }\n  ]\n}\n' ;;
  "session show") printf '{\n  "id": "x",\n  "status": "` + tc.status + `"\n}\n' ;;
  "conductor heartbeat-tick") echo "[HEARTBEAT] [ops] Status: 1 waiting." ;;
  "session send") printf '%s\n' "$4" >> "` + sent + `" ;;
esac
`
			bsdSed := `#!/bin/bash
for a in "$@"; do
  case "$a" in
    *'\|'*|*'\+'*|*'\?'*) echo "sed: RE error: GNU-only escape in $a" >&2; exit 1 ;;
  esac
done
exec "` + realSed + `" "$@"
`
			for name, body := range map[string]string{"agent-deck": fake, "sed": bsdSed} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			script := filepath.Join(home, "heartbeat.sh")
			if err := os.WriteFile(script, []byte(renderConductorHeartbeatScript("ops", "default")), 0o755); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("bash", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("heartbeat.sh: %v\n%s", err, out)
			}
			data, _ := os.ReadFile(sent)
			gotSend := strings.Contains(string(data), "[HEARTBEAT]")
			if gotSend != tc.wantSend {
				t.Fatalf("heartbeat sent = %v, want %v (sent log %q)", gotSend, tc.wantSend, data)
			}
		})
	}
}

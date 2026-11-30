package terminal

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Every ssh the attach launcher runs must end its options before the
// destination, so the destination is only ever read as a host.
func TestBuildAttachCommand_SSHEndsOptionsBeforeHost(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "argv.log")
	// The fake ssh logs each call's argv; it fails the mosh-server probe so
	// the mosh path also falls back to (and logs) the ssh attach.
	fakeSSH := "#!/bin/sh\n{ echo '----'; for a in \"$@\"; do printf '%s\\n' \"$a\"; done; } >> \"$OUT\"\ncase \"$*\" in *'command -v'*) exit 1;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(fakeSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, transport := range []string{"ssh", "mosh"} {
		if err := os.WriteFile(out, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		remote := &RemoteAttach{Host: "me@box", AgentDeckPath: "agent-deck", Transport: transport}
		command := BuildAttachCommand(AttachRequest{Name: "s1", Remote: remote})
		cmd := exec.Command("/bin/sh", "-c", "exec "+command)
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "OUT=" + out}
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", transport, err, b)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		calls := strings.Split(strings.TrimPrefix(strings.TrimSpace(string(data)), "----\n"), "\n----\n")
		want := map[string]int{"ssh": 1, "mosh": 2}[transport]
		if len(calls) != want {
			t.Fatalf("%s: %d ssh calls, want %d: %q", transport, len(calls), want, data)
		}
		for _, call := range calls {
			argv := strings.Split(call, "\n")
			found := false
			for idx, a := range argv {
				if a == "me@box" {
					found = true
					if idx == 0 || argv[idx-1] != "--" {
						t.Fatalf("%s: host must follow \"--\"; ssh argv %q", transport, argv)
					}
				}
			}
			if !found {
				t.Fatalf("%s: host missing from ssh argv %q", transport, argv)
			}
		}
	}
}

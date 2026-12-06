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

// mosh reads options up to its "--" (`mosh [options] [--] host [command...]`),
// so the "--" must come before the host: an option-shaped host, or a remote
// command word, is then never one of mosh's own options.
func TestMoshArgsEndOptionsBeforeHost(t *testing.T) {
	argv := []string{"agent-deck", "-p", "w", "session", "attach", "s1"}
	for _, args := range [][]string{
		MoshArgs("me@box", "", argv),
		MoshArgs("me@box", "/opt/mosh-server", argv),
		MoshArgsWithSSHConfig("me@box", "", "/tmp/cfg", argv),
	} {
		end := -1
		for i, a := range args {
			if a == "--" {
				end = i
				break
			}
		}
		if end < 0 || end+1 >= len(args) || args[end+1] != "me@box" {
			t.Fatalf("mosh argv must be [options] -- host command...: %q", args)
		}
		for _, a := range args[:end] {
			if !strings.HasPrefix(a, "--") {
				t.Fatalf("only mosh options may precede \"--\": %q in %q", a, args)
			}
		}
		if got := args[end+2:]; strings.Join(got, "\x00") != strings.Join(argv, "\x00") {
			t.Fatalf("remote command after host = %q, want %q", got, argv)
		}
	}
}

// The attach launcher builds no command for a host ssh or mosh would read as
// an option, on every transport and on the local-CLI delegation path.
func TestBuildAttachCommand_RefusesOptionShapedHost(t *testing.T) {
	for _, host := range []string{"-oProxyCommand=true", " --ssh=true", "--client=true", "me@box extra", "\t"} {
		for _, remote := range []*RemoteAttach{
			{Host: host, AgentDeckPath: "agent-deck"},
			{Host: host, AgentDeckPath: "agent-deck", Transport: "mosh"},
			{Host: host, LocalCLI: "/bin/agent-deck", RemoteName: "lab"},
		} {
			if got := BuildAttachCommand(AttachRequest{Name: "s1", Remote: remote}); got != "" {
				t.Errorf("host %q (%+v): attach command %q, want none", host, remote, got)
			}
		}
	}
	if got := BuildAttachCommand(AttachRequest{Name: "s1", Remote: &RemoteAttach{Host: "me@box", Transport: "mosh"}}); got == "" {
		t.Fatal("a valid host must still build an attach command")
	}
}

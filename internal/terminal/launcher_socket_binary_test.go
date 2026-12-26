package terminal

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A socket with its own [tmux.binaries] entry is attached with that binary,
// like every other tmux call on the socket: a tmux client only talks to a
// server of its own version, so the bare "tmux" on PATH cannot attach to a
// newer server. The embedded terminal and the new-window launchers both go
// through BuildAttachCommand.
func TestBuildAttachCommand_UsesSocketBinary(t *testing.T) {
	host := hostTmuxForTest(t)
	tmux.SetSocketBinaries(map[string]string{"next": "/opt/tmux 3.6a/bin/tmux"})
	t.Cleanup(func() { tmux.SetSocketBinaries(nil) })

	got := BuildAttachCommand(AttachRequest{Name: "myproj", SocketName: "next", ForceUTF8: true})
	want := "'/opt/tmux 3.6a/bin/tmux' -u -L 'next' attach -t 'myproj'"
	if got != want {
		t.Fatalf("configured socket:\n got=%q\nwant=%q", got, want)
	}

	// A socket without an entry, and the default server, use the resolved host client.
	if got := BuildAttachCommand(AttachRequest{Name: "myproj", SocketName: "agentdeck"}); got != host+" -L 'agentdeck' -N attach -t 'myproj'" {
		t.Fatalf("unconfigured socket = %q", got)
	}
	if got := BuildAttachCommand(AttachRequest{Name: "myproj"}); got != host+" -N attach -t 'myproj'" {
		t.Fatalf("default server = %q", got)
	}
}

func localTmuxStub(t *testing.T, version string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho 'tmux "+version+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return exe
}

// hostTmuxForTest returns the quoted executable expected in local commands.
func hostTmuxForTest(t *testing.T) string {
	t.Helper()
	exe := localTmuxStub(t, "3.8a")
	t.Setenv("PATH", filepath.Dir(exe))
	return shellQuote(exe)
}

func TestBuildAttachCommand_LocalVersionGate(t *testing.T) {
	for _, tc := range []struct{ host, configured string }{
		{"3.1c", "3.8a"},
		{"3.8a", "3.1c"},
	} {
		t.Run("host-"+tc.host, func(t *testing.T) {
			host := localTmuxStub(t, tc.host)
			configured := localTmuxStub(t, tc.configured)
			t.Setenv("PATH", filepath.Dir(host))
			tmux.SetSocketBinaries(map[string]string{"next": configured})
			t.Cleanup(func() { tmux.SetSocketBinaries(nil) })
			for _, socket := range []string{"", "next"} {
				exe, version := host, tc.host
				if socket != "" {
					exe, version = configured, tc.configured
				}
				for _, utf8 := range []bool{false, true} {
					for _, target := range []string{"work", "work:2"} {
						want := shellQuote(exe)
						if utf8 {
							want += " -u"
						}
						if socket != "" {
							want += " -L 'next'"
						}
						if version == "3.8a" {
							want += " -N"
						}
						want += " attach -t " + shellQuote(target)
						got := BuildAttachCommand(AttachRequest{Name: target, SocketName: socket, ForceUTF8: utf8})
						if got != want {
							t.Errorf("got %q, want %q", got, want)
						}
					}
				}
			}
		})
	}
}

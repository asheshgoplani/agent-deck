//go:build !windows

package web

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestTmuxAttachCommand_NoStartServer: the web terminal's attach carries
// tmux's -N on tmux 3.2+ (#3634). Without it, a refused connect to a busy
// server makes tmux unlink that server's live socket and start an empty
// server over it, after which every session on it looks stopped. An older
// tmux, which has no -N, keeps today's argv. Other web tmux commands never
// gain it.
func TestTmuxAttachCommand_NoStartServer(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    []string
	}{
		{"3.6a", []string{"-u", "-L", "web3634", "-N", "attach-session", "-t", "my-session"}},
		{"3.1c", []string{"-u", "-L", "web3634", "attach-session", "-t", "my-session"}},
	} {
		bin := filepath.Join(t.TempDir(), "tmux")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'tmux "+tc.version+"'\n"), 0o755); err != nil { // #nosec G306 -- test stub must be executable
			t.Fatal(err)
		}
		tmux.SetSocketBinaries(map[string]string{"web3634": bin})
		t.Cleanup(func() { tmux.SetSocketBinaries(nil) })

		got := tmuxAttachCommand("my-session", "web3634").Args[1:]
		if !slices.Equal(got, tc.want) {
			t.Errorf("tmux %s: web attach argv\n got:  %q\n want: %q", tc.version, got, tc.want)
		}
		probe := tmuxCommand("web3634", "has-session", "-t", "my-session").Args[1:]
		if slices.Contains(probe, "-N") {
			t.Errorf("tmux %s: has-session gained -N: %q", tc.version, probe)
		}
	}
}

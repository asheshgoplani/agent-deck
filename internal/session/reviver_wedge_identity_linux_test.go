package session

import (
	"bufio"
	"os/exec"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestWedgeRemedy_UnverifiedLivePID(t *testing.T) {
	for _, name := range []string{"", "tmux-helper"} {
		t.Run("comm="+name, func(t *testing.T) {
			const socket = "wedge-unverified"
			wedgeSocketPath(t, socket)
			// Give a live child an empty or misleading Linux command name.
			cmd := exec.Command("sh", "-c", `printf '%s\n' "$1" > /proc/self/comm && echo ready && read -r line`, "sh", name)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
			if !bufio.NewScanner(stdout).Scan() {
				t.Fatal("child did not set comm")
			}
			tmux.RecordServerPID(socket, cmd.Process.Pid)
			advice := wedgeRemedyOnSocket(t, socket)
			if strings.Contains(advice, "USR1") || strings.Contains(advice, "exited") || !strings.Contains(advice, "verify") {
				t.Errorf("unverified server identity: %s", advice)
			}
		})
	}
}

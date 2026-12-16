package tmux_test

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// slowEchoShell is a shell-shaped program whose echo of what is typed
// arrives delay seconds late (an ssh hop, a loaded host): it prints "$ ",
// then echoes each input chunk after the delay, and on an Enter prints
// R3_RAN and a fresh prompt. With echo "never" it echoes nothing.
func slowEchoShell(delay string) string {
	echo := `printf %s "$c"`
	ran := `printf "%s\nR3_RAN\n\$ " "${c%%"$CR"*}"`
	if delay == "never" {
		delay, echo, ran = "0", ":", `printf "\nR3_RAN\n\$ "`
	}
	return fmt.Sprintf(`sh -c 'CR=$(printf "\r"); printf "\$ "; stty -echo -icanon -icrnl min 1; while :; do c=$(dd bs=256 count=1 2>/dev/null); sleep %s; case "$c" in *"$CR"*) %s;; *) %s;; esac; done'`, delay, ran, echo)
}

// Fable round-3 finding 2, and the open native-SSH CI flake: in a real tmux
// pane, the gated shell send waits for a late echo before Enter (it used to
// look once, 100 ms after the paste), and still presses no Enter when the
// echo never completes.
func TestRound3_RealPaneSlowEchoStillSubmits(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	for _, delay := range []string{"0.3", "0.9", "never"} {
		t.Run("echo "+delay, func(t *testing.T) {
			g := &gateServer{t: t, socket: fmt.Sprintf("ad-r3echo-%d", time.Now().UnixNano()%1_000_000_000)}
			g.run("new-session", "-d", "-s", "gate", "-x", "120", "-y", "30", slowEchoShell(delay))
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", g.socket, "kill-session", "-t", "gate").Run() })
			g.waitFor("gate:0.0", func(s string) bool { return strings.HasSuffix(strings.TrimSpace(s), "$") })
			time.Sleep(300 * time.Millisecond)
			sess := &tmux.Session{Name: "gate", SocketName: g.socket}
			err := send.Gated(sess, send.GateShell).SendKeysAndEnter("echo R3_SLOW_ECHO")
			time.Sleep(1200 * time.Millisecond)
			out := g.capture("gate:0.0")
			if delay == "never" {
				var refused *send.InputBoundaryError
				if !errors.As(err, &refused) || !refused.Typed || strings.Contains(out, "R3_RAN") {
					t.Fatalf("echo never completes: err=%v, want the Enter withheld and the text reported typed\n%s", err, out)
				}
				return
			}
			if err != nil || !strings.Contains(out, "R3_RAN") {
				t.Fatalf("echo %ss late: err=%v, want the line submitted\n%s", delay, err, out)
			}
		})
	}
}

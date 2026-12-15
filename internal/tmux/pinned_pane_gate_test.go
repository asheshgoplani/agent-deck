package tmux_test

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// gatedSend is an automated submit of message into the pane s points at,
// through the shared submit every send path uses. A raw *tmux.Session is
// gated there with the shell family's rule.
func gatedSend(s *tmux.Session, message string) error {
	_, err := send.TypeAndSubmitReport(s, message, 0, false, false, nil)
	return err
}

// Codex review finding 3: the pane a send judged and the pane it wrote to
// could differ, and the check ran before transport preparation. These run a
// real tmux server on a private -L socket.

const gateMenuScript = `printf 'Apply these changes?\n\342\226\270 1. Apply\n  2. Discard\n'; sleep 600`

type gateServer struct {
	t      *testing.T
	socket string
}

func newGateServer(t *testing.T) *gateServer {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	g := &gateServer{t: t, socket: fmt.Sprintf("ad-gate-%d", time.Now().UnixNano()%1_000_000_000)}
	g.run("new-session", "-d", "-s", "gate", "-x", "120", "-y", "30", "env PS1='$ ' sh")
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", g.socket, "kill-session", "-t", "gate").Run() })
	g.waitFor("gate:0.0", func(s string) bool { return strings.HasSuffix(strings.TrimSpace(s), "$") })
	return g
}

func (g *gateServer) run(args ...string) string {
	g.t.Helper()
	out, err := exec.Command("tmux", append([]string{"-L", g.socket}, args...)...).CombinedOutput()
	if err != nil {
		g.t.Fatalf("tmux %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (g *gateServer) capture(target string) string {
	out, _ := exec.Command("tmux", "-L", g.socket, "capture-pane", "-p", "-t", target).Output()
	return string(out)
}

func (g *gateServer) waitFor(target string, ok func(string) bool) {
	g.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok(g.capture(target)) {
		if time.Now().After(deadline) {
			g.t.Fatalf("pane %s never reached the expected frame; it shows:\n%s", target, g.capture(target))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The operator switches to another pane, one showing a menu, after the send
// looked at the agent's pane and before its keys go out. The keys must still
// go to the pane that was judged.
func TestGatedSend_KeysGoToThePaneThatWasJudged(t *testing.T) {
	g := newGateServer(t)
	agent := g.run("display-message", "-p", "-t", "gate", "#{pane_id}")
	menu := g.run("split-window", "-P", "-F", "#{pane_id}", "-t", "gate", gateMenuScript)
	g.waitFor(menu, func(s string) bool { return strings.Contains(s, "2. Discard") })
	g.run("select-pane", "-t", agent)

	var once sync.Once
	tmux.SetKeySenderHookForTest(t, func(args []string) {
		if len(args) > 0 && (args[0] == "send-keys" || args[0] == "paste-buffer") {
			once.Do(func() { _ = exec.Command("tmux", "-L", g.socket, "select-pane", "-t", menu).Run() })
		}
	})
	sess := &tmux.Session{Name: "gate", SocketName: g.socket}
	err := gatedSend(sess, "echo PINNED_OK")

	if strings.Contains(g.capture(menu), "PINNED_OK") {
		t.Fatalf("the keys went to the menu pane the operator switched to; err=%v; menu pane:\n%s", err, g.capture(menu))
	}
	if err != nil {
		t.Fatalf("send into the judged, ready pane failed: %v", err)
	}
	g.waitFor(agent, func(s string) bool { return strings.Contains(s, "\nPINNED_OK") })
}

// The agent's pane turns into a menu while the transport stages the paste
// buffer (after the old check, before the paste). The gate runs after
// staging, so the paste never goes out.
func TestGatedSend_CheckRunsAfterTransportPreparation(t *testing.T) {
	g := newGateServer(t)
	agent := g.run("display-message", "-p", "-t", "gate", "#{pane_id}")

	var mu sync.Mutex
	var after []string
	staged := false
	tmux.SetKeySenderHookForTest(t, func(args []string) {
		if len(args) == 0 {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if staged {
			after = append(after, args[0])
			return
		}
		if args[0] == "load-buffer" {
			staged = true
			_ = exec.Command("tmux", "-L", g.socket, "respawn-pane", "-k", "-t", agent, gateMenuScript).Run()
			g.waitFor(agent, func(s string) bool { return strings.Contains(s, "2. Discard") })
		}
	})
	sess := &tmux.Session{Name: "gate", SocketName: g.socket}
	err := gatedSend(sess, "first line\nsecond line")

	mu.Lock()
	defer mu.Unlock()
	if !staged {
		t.Fatalf("a multi-line send did not stage a paste buffer; err=%v", err)
	}
	for _, cmd := range after {
		if cmd == "paste-buffer" || cmd == "send-keys" {
			t.Fatalf("after the menu was drawn the transport still ran %q (commands after staging: %v); err=%v", cmd, after, err)
		}
	}
	if err == nil {
		t.Fatal("send into a menu reported success")
	}
}

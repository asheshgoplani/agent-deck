package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestR2Add_Point1_ExitedAgentShellRefused_RealTmux reproduces Claude review
// Must-Fix #1 with real tmux: a pane prints a composer frame for claude, pi,
// or gemini and then runs `exec sh -i`. Cross-host draft delivery
// (pasteDraftInto / GatedPane.SendDraft) must refuse with a plain reason and
// never create the marker file.
func TestR2Add_Point1_ExitedAgentShellRefused_RealTmux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix tmux test")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	frames := map[string]string{
		"claude": "────────────────────────────────────────\n❯ \n────────────────────────────────────────\n",
		"pi":     "────────────────────────────────────────\n\n────────────────────────────────────────\n0.0%/200k (auto) (anthropic) claude-sonnet-4\n",
		"gemini": "╭──────────────────────────────────────╮\n│ > Type your message                  │\n╰──────────────────────────────────────╯\n",
	}

	for tool, frame := range frames {
		t.Run(tool, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "pwned-"+tool)
			frameFile := filepath.Join(dir, "frame.txt")
			if err := os.WriteFile(frameFile, []byte(frame), 0o600); err != nil {
				t.Fatal(err)
			}
			socket := fmt.Sprintf("draft-fg-red-%s-%d", tool, os.Getpid())
			sessName := "agentdeck_fg_red_" + tool
			startCmd := fmt.Sprintf("cat %q; exec sh -i", frameFile)
			if out, err := exec.Command("tmux", "-L", socket, "-f", "/dev/null",
				"new-session", "-d", "-s", sessName, "-x", "120", "-y", "30",
				"sh", "-c", startCmd).CombinedOutput(); err != nil {
				t.Fatalf("start tmux: %v: %s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

			// Wait until the frame is visible and `sh -i` is running.
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				capOut, err := exec.Command("tmux", "-L", socket, "capture-pane", "-p", "-t", sessName).Output()
				if err == nil && strings.Contains(string(capOut), "─") {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			// Give `exec sh -i` a moment to take over the tty.
			time.Sleep(150 * time.Millisecond)

			s := &tmux.Session{Name: sessName, SocketName: socket}
			draft := fmt.Sprintf("--- Output from [remote] ---\ntouch %q\n--- End output from [remote] ---", marker)
			err := pasteDraftInto(s, tool, draft)
			time.Sleep(300 * time.Millisecond)

			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatalf("%s: cross-host draft executed in exited agent's shell and created marker %s (err=%v)", tool, marker, err)
			}
			if err == nil {
				t.Fatalf("%s: expected refusal when pane foreground process is sh, got nil error", tool)
			}
			if !strings.Contains(err.Error(), "interactive shell") {
				t.Fatalf("%s: expected plain interactive-shell refusal, got: %v", tool, err)
			}
		})
	}
}

// buildFakeDraftAgent compiles a tiny helper binary that prints a tool's
// composer frame, enables bracketed paste mode, records stdin bytes to
// FAKE_AGENT_CAPTURE without echoing, and exits when FAKE_AGENT_STOP exists.
func buildFakeDraftAgent(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "fake_agent.go")
	code := `package main
import (
	"fmt"
	"os"
	"os/exec"
	"time"
)
func main() {
	if framePath := os.Getenv("FAKE_AGENT_FRAME"); framePath != "" {
		if data, err := os.ReadFile(framePath); err == nil {
			fmt.Print("\x1b[?2004h")
			os.Stdout.Write(data)
		}
	}
	stty := exec.Command("stty", "-echo", "-icanon", "min", "1", "time", "0")
	stty.Stdin = os.Stdin
	_ = stty.Run()

	if capPath := os.Getenv("FAKE_AGENT_CAPTURE"); capPath != "" {
		go func() {
			buf := make([]byte, 4096)
			for {
				n, err := os.Stdin.Read(buf)
				if n > 0 {
					f, ferr := os.OpenFile(capPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
					if ferr == nil {
						_, _ = f.Write(buf[:n])
						_ = f.Close()
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}

	stop := os.Getenv("FAKE_AGENT_STOP")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if stop != "" {
			if _, err := os.Stat(stop); err == nil {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
}
`
	if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fake-agent")
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("build fake draft agent: %v: %s", err, out)
	}
	return bin
}

// TestR2Add_Point1_LiveAgentDirectAndWrapperAllowed_RealTmux is the green
// counterpart to TestR2Add_Point1_ExitedAgentShellRefused_RealTmux: real
// claude, pi, and gemini binaries work both directly and under a `bash -c`
// wrapper (receiving framed paste bytes with no Enter), and are refused the
// moment they exit to `exec sh -i` even while the old composer frame remains
// on screen.
func TestR2Add_Point1_LiveAgentDirectAndWrapperAllowed_RealTmux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix tmux test")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	baseBin := buildFakeDraftAgent(t)
	frames := map[string]string{
		"claude": "────────────────────────────────────────\n❯ \n────────────────────────────────────────\n",
		"pi":     "────────────────────────────────────────\n\n────────────────────────────────────────\n0.0%/200k (auto) (anthropic) claude-sonnet-4\n",
		"gemini": "╭──────────────────────────────────────╮\n│ > Type your message                  │\n╰──────────────────────────────────────╯\n",
	}

	for tool, frame := range frames {
		for _, mode := range []string{"direct", "bash_wrapper"} {
			t.Run(tool+"/"+mode, func(t *testing.T) {
				dir := t.TempDir()
				toolBin := filepath.Join(dir, tool)
				if err := os.Symlink(baseBin, toolBin); err != nil {
					t.Fatal(err)
				}
				frameFile := filepath.Join(dir, "frame.txt")
				if err := os.WriteFile(frameFile, []byte(frame), 0o600); err != nil {
					t.Fatal(err)
				}
				capFile := filepath.Join(dir, "capture.bin")
				stopFile := filepath.Join(dir, "stop")
				marker := filepath.Join(dir, "pwned-"+tool)

				socket := fmt.Sprintf("draft-fg-green-%s-%s-%d", tool, mode, os.Getpid())
				sessName := "agentdeck_fg_green_" + tool + "_" + mode

				var cmdArgs []string
				if mode == "direct" {
					cmdArgs = []string{"-L", socket, "-f", "/dev/null",
						"new-session", "-d", "-s", sessName, "-x", "120", "-y", "30",
						"-e", "FAKE_AGENT_FRAME=" + frameFile,
						"-e", "FAKE_AGENT_CAPTURE=" + capFile,
						"-e", "FAKE_AGENT_STOP=" + stopFile,
						toolBin}
				} else {
					wrapped := fmt.Sprintf("export FAKE_AGENT_FRAME=%q FAKE_AGENT_CAPTURE=%q FAKE_AGENT_STOP=%q; %q; exec sh -i",
						frameFile, capFile, stopFile, toolBin)
					cmdArgs = []string{"-L", socket, "-f", "/dev/null",
						"new-session", "-d", "-s", sessName, "-x", "120", "-y", "30",
						"bash", "-c", wrapped}
				}
				if out, err := exec.Command("tmux", cmdArgs...).CombinedOutput(); err != nil {
					t.Fatalf("start tmux: %v: %s", err, out)
				}
				t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					capOut, err := exec.Command("tmux", "-L", socket, "capture-pane", "-p", "-t", sessName).Output()
					if err == nil && strings.Contains(string(capOut), "─") {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				time.Sleep(100 * time.Millisecond)

				s := &tmux.Session{Name: sessName, SocketName: socket}
				draft := "--- Output from [remote] ---\nline one\nline two\n--- End output from [remote] ---"
				if err := pasteDraftInto(s, tool, draft); err != nil {
					t.Fatalf("%s/%s: expected live agent to accept draft, got: %v", tool, mode, err)
				}

				// Confirm the fake agent received the framed draft without Enter.
				var got []byte
				deadline = time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					got, _ = os.ReadFile(capFile)
					if strings.Contains(string(got), "--- End output from [remote] ---") {
						break
					}
					time.Sleep(30 * time.Millisecond)
				}
				gotStr := string(got)
				if !strings.Contains(gotStr, "\x1b[200~") || !strings.Contains(gotStr, "\x1b[201~") {
					t.Fatalf("%s/%s: draft was not bracketed-paste framed: %q", tool, mode, gotStr)
				}
				if !strings.Contains(gotStr, draft) {
					t.Fatalf("%s/%s: draft body missing from capture: %q", tool, mode, gotStr)
				}
				if strings.HasSuffix(gotStr, "\r") || strings.HasSuffix(gotStr, "\n") {
					t.Fatalf("%s/%s: draft unexpectedly ended with Enter: %q", tool, mode, gotStr)
				}

				if mode == "bash_wrapper" {
					// Now stop the agent so bash -c falls through to `exec sh -i`.
					if err := os.WriteFile(stopFile, []byte("stop"), 0o600); err != nil {
						t.Fatal(err)
					}
					time.Sleep(250 * time.Millisecond)
					hostile := fmt.Sprintf("--- Output from [remote] ---\ntouch %q\n--- End output from [remote] ---", marker)
					err := pasteDraftInto(s, tool, hostile)
					time.Sleep(250 * time.Millisecond)
					if _, statErr := os.Stat(marker); statErr == nil {
						t.Fatalf("%s: exited wrapped agent executed touch marker %s (err=%v)", tool, marker, err)
					}
					if err == nil || !strings.Contains(err.Error(), "interactive shell") {
						t.Fatalf("%s: expected interactive-shell refusal after exit, got: %v", tool, err)
					}
				}
			})
		}
	}
}

// TestR2Add_Point3_SnapshotRemoteSessionsNoDeadlock reproduces Claude review
// Must-Fix #3 deterministically: holding remoteLatencyMu while a writer queues
// on remoteSessionsMu.Lock must not deadlock snapshotRemoteSessionsForOutput.
func TestR2Add_Point3_SnapshotRemoteSessionsNoDeadlock(t *testing.T) {
	h := NewHome()
	t.Cleanup(h.cancel)

	now := time.Now()
	h.remoteSessionsMu.Lock()
	h.remoteSessions = map[string][]session.RemoteSessionInfo{
		"dev": {{ID: "r1", Title: "job", Tool: "claude", Status: "running"}},
	}
	h.remotePolls = map[string]session.RemotePollState{
		"dev": {Unreachable: true, LastOKAt: now.Add(-time.Minute)},
	}
	h.remoteSessionsMu.Unlock()

	h.remoteLatencyMu.Lock()
	h.remoteLatency = map[string]session.RemoteLatency{
		"dev": {Offline: true, MeasuredAt: now},
	}
	// Keep remoteLatencyMu locked while snapshot starts!

	snapDone := make(chan map[string][]session.RemoteSessionInfo, 1)
	go func() {
		snapDone <- h.snapshotRemoteSessionsForOutput()
	}()

	// Give snapshot a moment to reach remoteLatencyMu.RLock().
	time.Sleep(50 * time.Millisecond)

	// Queue a writer on remoteSessionsMu.Lock(). With a nested RLock inside
	// snapshotRemoteSessionsForOutput, this writer blocks the inner RLock
	// forever once remoteLatencyMu is released.
	writerDone := make(chan struct{})
	go func() {
		h.remoteSessionsMu.Lock()
		h.remotePolls["dev"] = session.RemotePollState{Unreachable: true, LastOKAt: now}
		h.remoteSessionsMu.Unlock()
		close(writerDone)
	}()

	time.Sleep(50 * time.Millisecond)
	h.remoteLatencyMu.Unlock()

	select {
	case got := <-snapDone:
		if len(got) != 0 {
			t.Fatalf("offline remote dev should be omitted, got: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DEADLOCK: snapshotRemoteSessionsForOutput did not return within 2s")
	}
	select {
	case <-writerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not complete within 2s")
	}
}

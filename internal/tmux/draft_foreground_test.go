package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

func TestVerifyForegroundGroup(t *testing.T) {
	tests := []struct {
		name       string
		family     string
		fgProcs    []procowner.ProcInfo
		cmds       map[int]procowner.ProcCommand
		wantErrSub string
	}{
		{
			name:   "direct claude binary passes",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 200, PPID: 100, PGID: 200, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				200: {PPID: 100, Args: []string{"/usr/local/bin/claude", "--session-id", "abc"}},
			},
		},
		{
			name:   "linux native versioned claude binary passes",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 201, PPID: 100, PGID: 201, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				201: {PPID: 100, Args: []string{"/home/u/.local/share/claude/versions/2.1.92", "--resume"}},
			},
		},
		{
			name:   "node hosting gemini-cli passes",
			family: "gemini",
			fgProcs: []procowner.ProcInfo{
				{PID: 202, PPID: 100, PGID: 202, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				202: {PPID: 100, Args: []string{"node", "/usr/lib/node_modules/@google/gemini-cli/dist/index.js"}},
			},
		},
		{
			name:   "bun hosting pi-coding-agent passes",
			family: "pi",
			fgProcs: []procowner.ProcInfo{
				{PID: 203, PPID: 100, PGID: 203, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				203: {PPID: 100, Args: []string{"bun", "/opt/pi-coding-agent/cli.js"}},
			},
		},
		{
			name:   "bash -c wrapper with live claude child passes",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 100, PPID: 1, PGID: 100, State: "S"},
				{PID: 200, PPID: 100, PGID: 100, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				100: {PPID: 1, Args: []string{"bash", "-c", `export FOO=1; claude; exec "$SHELL" -i`}},
				200: {PPID: 100, Args: []string{"/usr/local/bin/claude"}},
			},
		},
		{
			name:   "bwrap sandbox with live claude child passes",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 100, PPID: 1, PGID: 100, State: "S"},
				{PID: 200, PPID: 100, PGID: 100, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				100: {PPID: 1, Args: []string{"bwrap", "--ro-bind", "/", "/", "claude"}},
				200: {PPID: 100, Args: []string{"claude"}},
			},
		},
		{
			name:   "exited agent replaced by sh -i refused",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 100, PPID: 1, PGID: 100, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				100: {PPID: 1, Args: []string{"sh", "-i"}},
			},
			wantErrSub: "interactive shell (sh)",
		},
		{
			name:   "login interactive bash refused",
			family: "pi",
			fgProcs: []procowner.ProcInfo{
				{PID: 100, PPID: 1, PGID: 100, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				100: {PPID: 1, Args: []string{"-bash"}},
			},
			wantErrSub: "interactive shell (bash)",
		},
		{
			name:   "interactive shell alongside agent in fg group refused",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 100, PPID: 1, PGID: 100, State: "S"},
				{PID: 200, PPID: 100, PGID: 100, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				100: {PPID: 1, Args: []string{"claude"}},
				200: {PPID: 100, Args: []string{"sh", "-i"}},
			},
			wantErrSub: "interactive shell (sh)",
		},
		{
			name:   "non-ancestor bash -c child in fg group refused",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 100, PPID: 1, PGID: 100, State: "S"},
				{PID: 200, PPID: 100, PGID: 100, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				100: {PPID: 1, Args: []string{"claude"}},
				200: {PPID: 100, Args: []string{"bash", "-c", "read x"}},
			},
			wantErrSub: "unexpected shell (bash)",
		},
		{
			name:   "docker exec sandbox refused because container foreground is opaque",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 100, PPID: 1, PGID: 100, State: "S"},
				{PID: 200, PPID: 100, PGID: 100, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				100: {PPID: 1, Args: []string{"bash", "-c", "stty susp undef; docker exec -it ctr bash -c claude"}},
				200: {PPID: 100, Args: []string{"docker", "exec", "-it", "ctr", "bash", "-c", "claude"}},
			},
			wantErrSub: "inside container",
		},
		{
			name:   "ssh session refused because remote foreground is opaque",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 200, PPID: 100, PGID: 200, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				200: {PPID: 100, Args: []string{"ssh", "-t", "box", "claude"}},
			},
			wantErrSub: "cannot verify remote",
		},
		{
			name:   "spoofed node -e with claude positional arg refused",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 200, PPID: 100, PGID: 200, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				200: {PPID: 100, Args: []string{"node", "-e", "require('repl').start()", "claude"}},
			},
			wantErrSub: "not claude",
		},
		{
			name:   "wrong agent family refused",
			family: "gemini",
			fgProcs: []procowner.ProcInfo{
				{PID: 200, PPID: 100, PGID: 200, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				200: {PPID: 100, Args: []string{"claude"}},
			},
			wantErrSub: "not gemini",
		},
		{
			name:   "stopped agent (Ctrl-Z) refused",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 200, PPID: 100, PGID: 200, State: "T"},
			},
			cmds: map[int]procowner.ProcCommand{
				200: {PPID: 100, Args: []string{"claude"}},
			},
			wantErrSub: "not claude",
		},
		{
			name:   "unreadable cmdline fails closed",
			family: "claude",
			fgProcs: []procowner.ProcInfo{
				{PID: 200, PPID: 100, PGID: 200, State: "D"},
			},
			cmds: map[int]procowner.ProcCommand{
				200: {PPID: 100, ArgsUnknown: true},
			},
			wantErrSub: "unreadable",
		},
		{
			name:       "empty foreground group fails closed",
			family:     "claude",
			fgProcs:    nil,
			cmds:       map[int]procowner.ProcCommand{},
			wantErrSub: "no live foreground process",
		},
		{
			name:   "shell family never verifiable as draft agent",
			family: "shell",
			fgProcs: []procowner.ProcInfo{
				{PID: 200, PPID: 100, PGID: 200, State: "S"},
			},
			cmds: map[int]procowner.ProcCommand{
				200: {PPID: 100, Args: []string{"bash"}},
			},
			wantErrSub: "no verifiable agent",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyForegroundGroup(tc.family, tc.fgProcs, tc.cmds)
			if tc.wantErrSub == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErrSub)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErrSub)) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSub)
			}
		})
	}
}

// TestVerifyDraftForegroundAgent_RealTmux verifies live foreground process
// inspection against a real tmux pane running a real binary directly, under a
// `bash -c` wrapper, and after the binary exits to `exec sh -i`.
func TestVerifyDraftForegroundAgent_RealTmux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix tmux test")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	binDir := t.TempDir()
	src := filepath.Join(binDir, "agent.go")
	code := `package main
import (
	"os"
	"time"
)
func main() {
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
	claudeBin := filepath.Join(binDir, "claude")
	if out, err := exec.Command("go", "build", "-o", claudeBin, src).CombinedOutput(); err != nil {
		t.Fatalf("build fake claude: %v: %s", err, out)
	}

	t.Run("bash -c wrapper passes while claude lives and refuses after exec sh -i", func(t *testing.T) {
		socket := fmt.Sprintf("fg-live-%d", os.Getpid())
		sessName := "agentdeck_fg_live"
		stopFile := filepath.Join(t.TempDir(), "stop")
		cmd := fmt.Sprintf("FAKE_AGENT_STOP=%q %q; exec sh -i", stopFile, claudeBin)
		if out, err := exec.Command("tmux", "-L", socket, "-f", "/dev/null",
			"new-session", "-d", "-s", sessName, "bash", "-c", cmd).CombinedOutput(); err != nil {
			t.Fatalf("start tmux: %v: %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

		s := &Session{Name: sessName, SocketName: socket}
		pinned, err := s.PinPane()
		if err != nil {
			t.Fatalf("PinPane: %v", err)
		}

		// Wait for fake claude to start under bash -c.
		deadline := time.Now().Add(3 * time.Second)
		var lastErr error
		for time.Now().Before(deadline) {
			if lastErr = pinned.VerifyDraftForegroundAgent("claude"); lastErr == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if lastErr != nil {
			t.Fatalf("expected live claude under bash -c to pass, got: %v", lastErr)
		}

		// Wrong tool must still refuse while claude is running.
		if err := pinned.VerifyDraftForegroundAgent("gemini"); err == nil {
			t.Fatal("expected gemini check to refuse a live claude pane")
		}

		// Tell fake claude to exit so bash -c runs `exec sh -i`.
		if err := os.WriteFile(stopFile, []byte("stop"), 0o600); err != nil {
			t.Fatal(err)
		}
		deadline = time.Now().Add(3 * time.Second)
		var exitedErr error
		for time.Now().Before(deadline) {
			exitedErr = pinned.VerifyDraftForegroundAgent("claude")
			if exitedErr != nil && strings.Contains(exitedErr.Error(), "interactive shell") {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if exitedErr == nil || !strings.Contains(exitedErr.Error(), "interactive shell") {
			t.Fatalf("expected interactive shell refusal after agent exited, got: %v", exitedErr)
		}
	})
}

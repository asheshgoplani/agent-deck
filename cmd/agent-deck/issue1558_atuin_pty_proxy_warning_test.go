//go:build !windows

package main

import (
	"bytes"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type issue1558LockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *issue1558LockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *issue1558LockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Regression for #1558: under atuin's pty-proxy (which sets
// ATUIN_PTY_PROXY_ACTIVE) the TUI could not render or launch any tool and
// gave no hint why. Starting the TUI there must print a warning on stderr
// that names atuin pty-proxy and the `atuin init` replacement.
func TestRegression_Issue1558_TUIWarnsUnderAtuinPTYProxy(t *testing.T) {
	parallelSubprocessTest(t)
	bin := channelsCLIBinary(t)
	for _, val := range []string{"1", "true"} {
		t.Run("issue1558 ATUIN_PTY_PROXY_ACTIVE="+val, func(t *testing.T) {
			home := t.TempDir()
			cmd := exec.Command(bin)
			cmd.Env = agentDeckTestEnv(home, []string{
				"ATUIN_PTY_PROXY_ACTIVE=" + val,
				"AGENT_DECK_ALLOW_NO_TTY=1",
				"AGENTDECK_SKIP_UPDATE_CHECK=1",
				"TERM=dumb",
			})
			var stderr issue1558LockedBuffer
			cmd.Stderr = &stderr
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatalf("start binary: %v", err)
			}
			t.Cleanup(func() { terminateTUI(cmd) })

			deadline := time.Now().Add(20 * time.Second)
			for {
				out := stderr.String()
				if strings.Contains(out, "incompatible with atuin pty-proxy") && strings.Contains(out, "atuin init") {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("TUI started under atuin pty-proxy printed no atuin warning on stderr; stderr: %q", out)
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
}

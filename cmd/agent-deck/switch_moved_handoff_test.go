package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

func TestMovedAccountBeforeHandoff(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("live pane process environment")
	}
	for _, verb := range []string{"set", "switch"} {
		t.Run(verb, func(t *testing.T) {
			home := intendedSwitchHome(t)
			project := filepath.Join(home, "proj")
			const account = "work"
			old := filepath.Join(home, ".claude-"+account)
			next := filepath.Join(home, "next")
			const sid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
			turn := func(text string) string {
				return fmt.Sprintf(`{"type":"user","sessionId":"%s","message":{"role":"user","content":"%s"}}`+"\n", sid, text)
			}
			write := func(dir, body string) string {
				path := filepath.Join(dir, "projects", session.ConvertToClaudeDirName(project), sid+".jsonl")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte(body), 0600))
				return path
			}
			first := turn("one")
			live := write(old, first+turn("two"))
			short := write(next, first)
			bin := filepath.Join(home, "bin")
			require.NoError(t, os.MkdirAll(bin, 0700))
			require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(`#!/bin/bash
case " $* " in
 *" --resume "*|*" --session-id "*) exec -a claude sleep 120;;
 *) echo '2.1.0 (Claude Code)';;
esac
`), 0700))
			require.NoError(t, os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\necho codex-cli 0.150.0\n"), 0700))
			cli := func(args ...string) (string, int) {
				out, stderr, code := runAgentDeckEnv(t, home, "", []string{"PATH=" + bin + ":" + os.Getenv("PATH")}, args...)
				return out + stderr, code
			}
			id := addTestSession(t, home, project, "worker")
			runSetOK(t, home, id, "account", account)
			runSetOK(t, home, id, "claude-session-id", sid)
			out, code := cli("session", "start", id)
			require.Zero(t, code, out)
			t.Cleanup(func() { cli("session", "stop", id) })
			cfg := filepath.Join(home, ".agent-deck", "config.toml")
			b, err := os.ReadFile(cfg)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(cfg, []byte(strings.ReplaceAll(string(b), old, next)), 0600))
			if verb == "set" {
				out, code = cli("session", "set", id, "account", "personal")
			} else {
				out, code = cli("session", "switch", id, "--to-harness", "codex", "--confirm-context-loss", "--no-start")
			}
			require.NotZero(t, code, out)
			for _, s := range []string{old, next, "switch-account"} {
				require.Contains(t, out, s)
			}
			for p, want := range map[string]string{live: first + turn("two"), short: first} {
				got, err := os.ReadFile(p)
				require.NoError(t, err)
				require.Equal(t, want, string(got))
			}
		})
	}
}

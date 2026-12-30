package main

import (
	"encoding/json"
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
	for _, verb := range []string{"strip-set", "strip-undo", "strip-switch", "strip-missing", "strip-unknown", "older", "older-json", "clear", "clear-json", "blocked", "missing", "different", "switch-divergent", "switch-dangling", "identical", "extended", "empty", "undo", "undo-later", "undo-empty", "rename", "alias", "switch", "switch-after-set", "switch-extended", "dangling"} {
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
			body := first + turn("two")
			if strings.HasPrefix(verb, "strip-") {
				body = first + `{"type":"bridge-session"}` + "\n" + `{"type":"history-suppression"}` + "\n" + turn("two")
			}
			if verb == "undo-empty" || verb == "empty" {
				body = ""
			}
			live := filepath.Join(old, "projects", session.ConvertToClaudeDirName(project), sid+".jsonl")
			if body != "" {
				write(old, body)
			}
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
			target := "personal"
			personal := filepath.Join(home, ".claude-"+target)
			config := strings.ReplaceAll(string(b), old, next)
			want := body
			if strings.HasPrefix(verb, "strip-") {
				out, code = cli("session", "set", id, "account", target)
				require.Zero(t, code, out)
				if strings.Contains(out, "Warning:") {
					t.Errorf("unexpected warning: %s", out)
				}
				carried, err := os.ReadFile(filepath.Join(personal, "projects", session.ConvertToClaudeDirName(project), sid+".jsonl"))
				require.NoError(t, err)
				require.Equal(t, first+turn("two"), string(carried))
				if verb == "strip-set" {
					return
				}
				if verb == "strip-switch" {
					out, code = cli("session", "switch", id, "--to-harness", "codex", "--confirm-context-loss", "--no-start")
					require.Zero(t, code, out)
					return
				}
				if verb == "strip-missing" {
					write(old, body+turn("three"))
				}
				if verb == "strip-unknown" {
					write(old, body+`{"type":"future-record"}`+"\n")
				}
				out, code = cli("session", "set", id, "account", account)
				require.Zero(t, code, out)
				if verb == "strip-undo" {
					require.NotContains(t, out, "Warning:")
				} else {
					require.Contains(t, out, "Warning:")
					require.Contains(t, out, ".bak-")
				}
				return
			}
			switch verb {
			case "clear", "clear-json":
				target = ""
				personal = filepath.Join(home, ".claude")
				write(next, first)
			case "blocked":
				write(next, first)
				require.NoError(t, os.WriteFile(filepath.Join(personal, "projects"), []byte("blocked"), 0600))
			case "older", "older-json", "switch":
				write(next, first)
			case "different", "switch-divergent":
				write(next, turn("other"))
			case "identical":
				write(next, body)
			case "extended", "switch-extended":
				want += turn("three")
				write(next, want)
			case "undo", "undo-later", "undo-empty", "switch-after-set":
				runSetOK(t, home, id, "account", target)
				target = account
				config = string(b)
				if verb == "undo-later" || verb == "switch-after-set" {
					body += turn("three")
					want = body
					write(old, body)
				}
			case "rename", "alias":
				target = "job"
				config = strings.ReplaceAll(string(b), "profiles.work.", "profiles.job.")
				if verb == "alias" {
					require.NoError(t, os.Symlink(old, next))
					config = strings.ReplaceAll(config, old, next)
				}
			case "dangling", "switch-dangling":
				require.NoError(t, os.Rename(old, next))
				require.NoError(t, os.Symlink(filepath.Join(home, "absent"), old))
			}
			require.NoError(t, os.WriteFile(cfg, []byte(config), 0600))
			if strings.HasPrefix(verb, "switch") {
				out, code = cli("session", "switch", id, "--to-harness", "codex", "--confirm-context-loss", "--no-start")
			} else {
				args := []string{"session", "set", id, "account", target}
				if strings.HasSuffix(verb, "-json") {
					args = append(args, "--json")
				}
				stdout, stderr, status := runAgentDeckEnv(t, home, "", []string{"PATH=" + bin + ":" + os.Getenv("PATH")}, args...)
				out, code = stdout+stderr, status
				if verb == "blocked" {
					require.Contains(t, stderr, "conversation not migrated")
					require.Equal(t, 1, strings.Count(stderr, "Warning:"))
				}
				if strings.HasSuffix(verb, "-json") {
					var result map[string]any
					require.NoError(t, json.Unmarshal([]byte(stdout), &result))
					require.Contains(t, result["warning"], "Back up both histories")
				} else if verb == "older" || verb == "missing" || verb == "different" {
					require.Equal(t, 1, strings.Count(stderr, "Back up both histories"), out)
					require.NotContains(t, out, "Conversation migrated")
				}
			}
			switch verb {
			case "older", "older-json", "clear", "clear-json", "blocked", "missing", "different":
				require.Zero(t, code, out)
				require.Contains(t, out, old)
				require.Contains(t, out, personal)
				require.Contains(t, out, "Stop the session.")
				require.Contains(t, out, "then start the session.")
				require.NotContains(t, out, "switch-account")
				require.Contains(t, out, "Back up both histories")
			case "undo-later":
				require.Zero(t, code, out)
				backups, err := filepath.Glob(live + ".bak-*")
				require.NoError(t, err)
				require.Len(t, backups, 1)
				require.Contains(t, out, backups[0])
				require.Contains(t, out, "Back up both histories")
				live = backups[0]
			case "undo":
				require.Zero(t, code, out)
				require.NotContains(t, out, "Warning:")
			case "switch-divergent":
				require.NotZero(t, code, out)
				require.Contains(t, out, old)
				require.Contains(t, out, next)
				require.Contains(t, out, "switch-account")
			case "switch", "switch-dangling", "switch-after-set", "switch-extended":
				require.Zero(t, code, out)
				found := false
				require.NoError(t, filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
					if err == nil && info.Name() == "portable-context.txt" {
						data, err := os.ReadFile(path)
						require.NoError(t, err)
						last := "two"
						if verb != "switch" && verb != "switch-dangling" {
							last = "three"
						}
						require.Contains(t, string(data), last)
						found = true
					}
					return err
				}))
				require.True(t, found)
			default:
				require.Zero(t, code, out)
				if target == "personal" && want != "" {
					got, err := os.ReadFile(filepath.Join(personal, "projects", session.ConvertToClaudeDirName(project), sid+".jsonl"))
					require.NoError(t, err)
					require.Equal(t, want, string(got))
				} else {
					require.NotContains(t, out, "Conversation migrated")
				}
			}
			if !strings.HasSuffix(verb, "dangling") && body != "" {
				got, err := os.ReadFile(live)
				require.NoError(t, err)
				require.Equal(t, body, string(got))
			}
		})
	}
}

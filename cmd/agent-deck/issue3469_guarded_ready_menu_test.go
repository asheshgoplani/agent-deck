package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// PR #3469 review F1. The readiness wait a Codex send runs before it types
// stopped passing at an open Codex menu (issue #3463). A guarded send
// (--require-input-prompt) must still refuse at once with delivery
// menu_open and "no keys typed", which the send queue classifies as not sent
// and retries, instead of waiting out --timeout and failing as a plain
// readiness timeout (which the queue records as typed, outcome unknown).
// These run the real `session send` against a real tmux pane drawing the
// menu, so they exercise the path the queue's child takes.

const issue3469CodexApproval = "  Would you like to run the following command?\n" +
	"  $ ls -la\n" +
	"› 1. Yes, proceed (y)\n" +
	"  2. No, and tell Codex what to do differently (esc)\n" +
	"\n" +
	"  Press enter to confirm or esc to cancel\n"

const issue3469CodexHooksReview = "  Hooks need review\n" +
	"  1 hook is new or changed.\n" +
	"  Hooks can run outside the sandbox after you trust them.\n" +
	"\n" +
	"› 1. Review hooks\n" +
	"  2. Trust all and continue\n" +
	"  3. Continue without trusting (hooks won't run)\n" +
	"\n" +
	"  enter confirm · esc skip\n"

const issue3469HelperEnv = "AGENT_DECK_ISSUE3469_HELPER_PROCESS"

// TestIssue3469GuardedSendHelperProcess is re-exec'd by
// TestIssue3469_GuardedSendAtCodexMenuRefusesUntyped: handleSessionSend
// exits the process on a refusal.
func TestIssue3469GuardedSendHelperProcess(t *testing.T) {
	if os.Getenv(issue3469HelperEnv) != "1" {
		return
	}
	profile := os.Getenv("AGENT_DECK_ISSUE3469_PROFILE")
	title := os.Getenv("AGENT_DECK_ISSUE3469_TITLE")
	paneFile := os.Getenv("AGENT_DECK_ISSUE3469_PANE_FILE")
	message := os.Getenv("AGENT_DECK_ISSUE3469_MESSAGE")

	inst := session.NewInstanceWithTool(title, t.TempDir(), "codex")
	inst.Status = session.StatusRunning
	inst.GroupPath = session.DefaultGroupPath
	sess := inst.GetTmuxSession()
	// cat echoes what is typed, so a message typed into the menu shows up.
	if err := sess.Start("sh -c 'cat \"" + paneFile + "\"; exec cat'"); err != nil {
		t.Fatalf("start pane: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		pane, _ := sess.CapturePaneFresh()
		if strings.Contains(pane, "› 1.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("menu never rendered: %q", pane)
		}
		time.Sleep(50 * time.Millisecond)
	}
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	if err := saveSessionData(storage, []*session.Instance{inst}, nil); err != nil {
		t.Fatalf("seed save: %v", err)
	}
	if err := storage.Close(); err != nil {
		t.Fatalf("close seed storage: %v", err)
	}
	report := func() {
		time.Sleep(500 * time.Millisecond)
		pane, _ := sess.CapturePaneFresh()
		if strings.Contains(pane, message) {
			os.Stderr.WriteString("ISSUE3469_TYPED_INTO_MENU\n")
		}
		_ = sess.Kill()
	}
	cliExitHook = func(int) { report() }
	handleSessionSend(profile, []string{
		// The queue child's flags (childSendArgs), plus --codex-composer-fallback:
		// the fixture pane has no Codex rollout identity to accept against.
		"--json", "--queue-worker", "--require-input-prompt", "--codex-composer-fallback", "--timeout", "30s", title, message,
	})
	report()
	os.Exit(0)
}

func TestIssue3469_GuardedSendAtCodexMenuRefusesUntyped(t *testing.T) {
	skipIfNoTmuxBinaryCLI(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	for name, pane := range map[string]string{
		"approval":     issue3469CodexApproval,
		"hooks-review": issue3469CodexHooksReview,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paneFile := filepath.Join(t.TempDir(), "pane.txt")
			if err := os.WriteFile(paneFile, []byte(pane), 0o600); err != nil {
				t.Fatal(err)
			}
			const message = "ISSUE3469 GUARDED MESSAGE MUST NOT BE TYPED"
			var env []string
			for _, e := range os.Environ() {
				if strings.HasPrefix(e, "HOME=") || strings.HasPrefix(e, "XDG_") || strings.HasPrefix(e, "AGENTDECK_PROFILE=") {
					continue
				}
				env = append(env, e)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIssue3469GuardedSendHelperProcess$")
			cmd.Env = append(env,
				issue3469HelperEnv+"=1",
				"AGENT_DECK_TASK6_HELPER_PROCESS=1",
				"HOME="+home,
				"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
				"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
				"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
				"AGENT_DECK_ISSUE3469_PROFILE=_test_issue3469_"+name,
				"AGENT_DECK_ISSUE3469_TITLE=issue3469-"+name,
				"AGENT_DECK_ISSUE3469_PANE_FILE="+paneFile,
				"AGENT_DECK_ISSUE3469_MESSAGE="+message,
			)
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			start := time.Now()
			_ = cmd.Run() // a refusal exits 1
			elapsed := time.Since(start)

			if strings.Contains(stderr.String(), "ISSUE3469_TYPED_INTO_MENU") {
				t.Fatalf("the guarded send typed into the Codex menu; stdout:\n%s", stdout.String())
			}
			out := stdout.String()
			if i := strings.Index(out, "{"); i >= 0 {
				out = out[i:]
			}
			var result map[string]interface{}
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &result); err != nil {
				t.Fatalf("no JSON verdict (%v); stdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
			}
			if result["delivery"] != deliveryMenuOpen {
				t.Fatalf("delivery=%v, want %q; verdict=%v", result["delivery"], deliveryMenuOpen, result)
			}
			if reason, _ := result["error"].(string); !strings.Contains(reason, "no keys typed") {
				t.Fatalf("error=%q does not say nothing was typed", reason)
			}
			if outcome, _ := classifyChild(result, 1); outcome != childNotSent {
				t.Fatalf("queue outcome=%v, want not sent; verdict=%v", outcome, result)
			}
			// The pane takes ~3 s to read ready; the timeout is 30 s.
			if elapsed > 20*time.Second {
				t.Fatalf("refused after %s; a guarded send must refuse at once, not wait for the menu", elapsed)
			}
		})
	}
}

// Review F4 sibling: the prompt guard reads a Codex menu under a usage-limit
// banner as a menu, so it never types into the picker.
func TestIssue3469_PromptGuardSeesCodexMenuUnderBanner(t *testing.T) {
	pane := "■ You've hit your usage limit. To continue using Codex, start a free\n" +
		"trial of Plus today (https://chatgpt.com/explore/plus), or try again at Oct 10th, 2026 8:03 AM.\n" +
		"› Ask Codex to do anything\n" +
		"  Your current model is rate limited for this account.\n" +
		"› 1. Switch to gpt-5.6-luna                 Fast and affordable agentic coding model.\n" +
		"  2. Keep current model\n" +
		"  Press enter to confirm or esc to go back\n"
	guard := &promptGuardTarget{sendRetryTarget: &mockSendRetryTarget{panes: []string{pane}}, tool: "codex"}
	if err := guard.beforeBatch(); err == nil || !guard.menuOpen {
		t.Fatalf("err=%v menuOpen=%v, want a menu refusal", err, guard.menuOpen)
	}
}

package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Spawn diagnostics redact credential-shaped values (a sensitive variable's
// value, a --api-key value, an Authorization header) as well as the prompt.
// A short prompt can be a word inside such a value ("test" in sk_test_...).
// Cutting the prompt out must never leave part of the secret behind: the
// credential redaction has to see the value whole.

type promptInSecretCase struct {
	prompt  string
	command string
	secret  string // a part of the secret that only the secret carries
}

func promptInSecretCases() map[string]promptInSecretCase {
	return map[string]promptInSecretCase{
		"stripe key": {
			prompt:  "test",
			command: `export STRIPE_API_KEY=sk_test_51HabcSECRETBODY; exec claude --session-id u 'test'`,
			secret:  "51HabcSECRETBODY",
		},
		"token variable": {
			prompt:  "live",
			command: `export API_TOKEN=live-SECRET; exec claude --session-id u 'live'`,
			secret:  "SECRET",
		},
		"api-key option": {
			prompt:  "live",
			command: `exec claude --api-key live-SECRET --session-id u 'live'`,
			secret:  "SECRET",
		},
		"api-key option with =": {
			prompt:  "live",
			command: `exec claude --api-key=live-SECRET --session-id u 'live'`,
			secret:  "SECRET",
		},
		"authorization header": {
			prompt:  "fix",
			command: `exec claude --header 'Authorization: Bearer fix.SECRET' --session-id u 'fix'`,
			secret:  "SECRET",
		},
	}
}

func assertNoSecret(t *testing.T, where, got, secret string) {
	t.Helper()
	if strings.Contains(got, secret) {
		t.Errorf("%s carries the secret %q:\n%s", where, secret, got)
	}
}

// The prepare-failure and tmux-start-failure records, their display, the
// lifecycle log and the error a failed start returns (and logs) must not keep
// any part of a secret the prompt is a word of.
func TestSpawnDiagnostics_PromptWordInsideSecretKeepsSecretRedacted(t *testing.T) {
	for name, tc := range promptInSecretCases() {
		t.Run(name, func(t *testing.T) {
			withTempHome(t)
			inst := &Instance{ID: "prompt-in-secret", Title: "t", Tool: "claude", StartupQuery: tc.prompt}
			t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
			if !strings.Contains(tc.command, tc.secret) {
				t.Fatalf("precondition: fixture lost the secret: %s", tc.command)
			}

			inst.recordPrepareFailure(tc.command, errors.New("wrapper failed near "+tc.command))
			rec := inst.SpawnFailure()
			if rec == nil || rec.Reason != "prepare_failed" {
				t.Fatalf("precondition: no prepare_failed record, got %+v", rec)
			}
			assertNoSecret(t, "prepare-failure record command", rec.Command, tc.secret)
			assertNoSecret(t, "prepare-failure record output", rec.DyingOutput, tc.secret)
			assertNoSecret(t, "prepare-failure display", rec.FormatForDisplay(), tc.secret)
			if rec.Command != spawnPromptWithheldCommand {
				t.Errorf("record command is not withheld whole:\n%s", rec.Command)
			}

			inst.recordTmuxStartFailure(tc.command, errors.New("tmux failed: "+tc.command))
			rec = inst.SpawnFailure()
			if rec == nil || rec.Reason != "tmux_start_failed" {
				t.Fatalf("precondition: no tmux_start_failed record, got %+v", rec)
			}
			assertNoSecret(t, "tmux-failure record command", rec.Command, tc.secret)
			assertNoSecret(t, "tmux-failure record output", rec.DyingOutput, tc.secret)
			assertNoSecret(t, "tmux-failure display", rec.FormatForDisplay(), tc.secret)
			assertNoSecret(t, "lifecycle log", readLifecycleLog(t), tc.secret)

			// The diagnostic command a start computes is what the sinks get.
			assertNoSecret(t, "diagnostic command", inst.spawnDiagnosticCommand(tc.command), tc.secret)
		})
	}
}

// The fast-death watcher's record and its spawn_died_fast log line, and the
// ownership receipt claimed at spawn, must not keep any part of a secret the
// prompt is a word of either.
func TestSpawnDiagnostics_FastDeathAndReceiptKeepSecretRedacted(t *testing.T) {
	skipIfNoTmuxBinary(t)
	n := 0
	for name, tc := range promptInSecretCases() {
		n++
		t.Run(name, func(t *testing.T) {
			isolatedHomeDir(t)
			readLog := captureDebugLog(t)
			inst := NewInstance(fmt.Sprintf("prompt-in-secret-%d", n), "/tmp")
			inst.ID = fmt.Sprintf("prompt-in-secret-watch-%d", n)
			inst.Tool = "claude"
			inst.StartupQuery = tc.prompt
			inst.tmuxSession = tmux.NewSession(inst.Title, "/tmp")
			inst.tmuxSession.OptionOverrides = map[string]string{"remain-on-exit": "on"}
			inst.tmuxSession.RunCommandAsInitialProcess = true
			t.Cleanup(func() {
				inst.bumpSpawnGenAndBarrier()
				_ = inst.tmuxSession.Kill()
				inst.waitForFastDeathWatchers()
				_ = inst.AbandonOwnership()
				clearSpawnFailureRecord(inst.ID)
			})
			if err := inst.tmuxSession.Start("sleep 60"); err != nil {
				t.Fatalf("tmux start: %v", err)
			}
			gen, wake := inst.newSpawnGenWatch()
			inst.claimOwnershipAtSpawn(tc.command, gen, wake)
			inst.startFastDeathWatcher(tc.command, gen, wake, inst.tmuxSession, inst.ID, inst.Tool, sessionLog, "", "")

			status := inst.OwnershipStatus()
			if status.LoadErr != nil || status.Receipt == nil {
				t.Fatalf("precondition: no ownership receipt (err %v)", status.LoadErr)
			}
			assertNoSecret(t, "ownership receipt command", status.Receipt.Command, tc.secret)

			if err := inst.tmuxSession.SendCtrlC(); err != nil {
				t.Fatalf("send ctrl-c: %v", err)
			}
			var rec *SpawnFailureRecord
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				if rec = inst.SpawnFailure(); rec != nil && rec.Reason == "spawn_died_fast" {
					break
				}
				time.Sleep(150 * time.Millisecond)
			}
			if rec == nil || rec.Reason != "spawn_died_fast" {
				t.Fatalf("precondition: no spawn_died_fast record within the deadline, got %+v", rec)
			}
			assertNoSecret(t, "fast-death record command", rec.Command, tc.secret)
			assertNoSecret(t, "fast-death display", rec.FormatForDisplay(), tc.secret)

			var logged bool
			for _, line := range strings.Split(readLog(), "\n") {
				if strings.Contains(line, `"spawn_died_fast"`) {
					logged = true
					assertNoSecret(t, "spawn_died_fast log line", line, tc.secret)
				}
			}
			if !logged {
				t.Error("precondition: the watcher did not log spawn_died_fast")
			}
		})
	}
}

// hiddenCauseError has a fixed text but unwraps to an error that may carry
// anything.
type hiddenCauseError struct{ inner error }

func (e *hiddenCauseError) Error() string { return "start refused" }
func (e *hiddenCauseError) Unwrap() error { return e.inner }

// A StartWithMessage whose start succeeds but whose message delivery fails
// with an error that quotes the message must return that error with the
// message withheld, as every other failed start does.
func TestSpawnDiagnostics_StartWithMessageSendFailureErrorWithholdsMessage(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := isolatedHomeDir(t)
	installClaudeHooks(t, home)
	prev := startMessageSender
	startMessageSender = func(_ *Instance, message string) error {
		return fmt.Errorf("failed to send message: the composer did not clear\ncomposer still shows %q", message)
	}
	t.Cleanup(func() { startMessageSender = prev })

	projectPath := filepath.Join(home, "send-project")
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithTool("guard-test", projectPath, "claude")
	inst.ClaudeSessionID = ""
	inst.ID = "prompt-redact-msg-sendfail"
	inst.Wrapper = "sh -c 'sleep 30' sh {command}"
	t.Cleanup(func() {
		_ = inst.Kill()
		_ = inst.AbandonOwnership()
		clearSpawnFailureRecord(inst.ID)
	})

	err := inst.StartWithMessage(promptRedactionMessage)
	if err == nil || !strings.Contains(err.Error(), "failed to send message") {
		t.Fatalf("precondition: the message delivery must fail, got %v", err)
	}
	assertNoPromptText(t, "returned error", err.Error())
	if !errorWithheldPromptLine(err) {
		t.Errorf("returned error does not mark the withheld line: %q", err.Error())
	}
}

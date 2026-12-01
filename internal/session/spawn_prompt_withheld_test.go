package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// When a session carries any prompt text (a startup query, a replayed
// DeepSeek task, a StartWithMessage message), spawn diagnostics keep no part
// of the launch command: every sink stores the fixed withheld marker. Cutting
// the prompt out of a command can leave pieces behind (a prompt that holds a
// quoted credential value is spelled differently inside the command), so the
// command is not kept at all. A session with no prompt keeps the command with
// its credential values redacted.

// wantWithheldCommand is the exact text every command sink stores for a
// session with a prompt.
const wantWithheldCommand = "[command-withheld]"

// quotedCredentialPrompt is a prompt that itself holds a quoted credential
// value. Neither word of the value may reach a diagnostic.
const quotedCredentialPrompt = "login with PASSWORD='hunter2 SECRET'"

var quotedCredentialWords = []string{"hunter2", "SECRET"}

func assertNoCredentialWords(t *testing.T, where, got string) {
	t.Helper()
	for _, w := range quotedCredentialWords {
		if strings.Contains(got, w) {
			t.Errorf("%s carries %q:\n%s", where, w, got)
		}
	}
}

func recordJSON(t *testing.T, rec *SpawnFailureRecord) string {
	t.Helper()
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	return string(data)
}

func assertWithheldCommand(t *testing.T, where, got string) {
	t.Helper()
	if got != wantWithheldCommand {
		t.Errorf("%s is not the withheld marker %q:\n%s", where, wantWithheldCommand, got)
	}
}

// The prepare-failure and tmux-start-failure sinks, for every shape a command
// carrying the prompt takes: the bare launch command, a bash -c wrapper, and
// a StartWithMessage message typed by a send-keys prelude in the middle of
// the command. The error quotes the command too.
func TestSpawnDiagnostics_PromptWithQuotedCredentialWithholdsCommand(t *testing.T) {
	bare := `exec claude --session-id "abc" ` + shellescape.Quote(quotedCredentialPrompt)
	mid := `(sleep 2; tmux send-keys -l -t "$S" -- ` + shellescape.Quote(quotedCredentialPrompt) +
		` \; send-keys Enter) & exec claude --session-id "abc"`
	for name, tc := range map[string]struct {
		query, message, command string
	}{
		"startup query, bare":         {quotedCredentialPrompt, "", bare},
		"startup query, bash -c":      {quotedCredentialPrompt, "", "bash -c " + shellescape.Quote(bare)},
		"message in the middle":       {"", quotedCredentialPrompt, mid},
		"message, command without it": {"", quotedCredentialPrompt, `exec claude --session-id "abc"`},
	} {
		t.Run(name, func(t *testing.T) {
			withTempHome(t)
			inst := &Instance{ID: "prompt-withheld-sinks", Title: "t", Tool: "claude", StartupQuery: tc.query}
			t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
			var extra []string
			if tc.message != "" {
				extra = []string{tc.message}
			}

			inst.recordPrepareFailure(tc.command, errors.New("wrapper failed near "+tc.command), extra...)
			rec := inst.SpawnFailure()
			if rec == nil || rec.Reason != "prepare_failed" {
				t.Fatalf("precondition: no prepare_failed record, got %+v", rec)
			}
			assertWithheldCommand(t, "prepare-failure record command", rec.Command)
			assertNoCredentialWords(t, "prepare-failure record", recordJSON(t, rec))
			assertNoCredentialWords(t, "prepare-failure display", rec.FormatForDisplay())

			inst.recordTmuxStartFailure(tc.command, errors.New("tmux failed: "+tc.command), extra...)
			rec = inst.SpawnFailure()
			if rec == nil || rec.Reason != "tmux_start_failed" {
				t.Fatalf("precondition: no tmux_start_failed record, got %+v", rec)
			}
			assertWithheldCommand(t, "tmux-failure record command", rec.Command)
			assertNoCredentialWords(t, "tmux-failure record", recordJSON(t, rec))
			assertNoCredentialWords(t, "tmux-failure display", rec.FormatForDisplay())
			assertNoCredentialWords(t, "lifecycle log", readLifecycleLog(t))
		})
	}
}

// Real starts whose tmux spawn fails (the project directory is gone): Start
// and StartWithMessage with the prompt as the startup query, StartWithMessage
// with it as the message, and a restart, whose debug log names the command it
// starts. The record command is the marker, and the record, the lifecycle log,
// the debug log and the returned error carry no word of the credential value.
func TestSpawnDiagnostics_PromptWithQuotedCredentialWithheldOnFailedStart(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for name, tc := range map[string]struct {
		query string
		run   func(*Instance) error
	}{
		"Start":                     {quotedCredentialPrompt, (*Instance).Start},
		"StartWithMessage, query":   {quotedCredentialPrompt, func(i *Instance) error { return i.StartWithMessage("reply pong") }},
		"StartWithMessage, message": {"", func(i *Instance) error { return i.StartWithMessage(quotedCredentialPrompt) }},
		"Restart":                   {quotedCredentialPrompt, (*Instance).Restart},
	} {
		t.Run(name, func(t *testing.T) {
			home := isolatedHomeDir(t)
			installClaudeHooks(t, home)
			inst := newGuardInstance(t, home)
			inst.ID = "prompt-withheld-start"
			inst.StartupQuery = tc.query
			t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
			if err := os.RemoveAll(inst.ProjectPath); err != nil {
				t.Fatal(err)
			}
			readLog := captureDebugLog(t)

			err := tc.run(inst)
			if err == nil {
				_ = inst.Kill()
				t.Fatal("precondition: the spawn must fail at tmux")
			}
			assertNoCredentialWords(t, "returned error", err.Error())
			rec := inst.SpawnFailure()
			if rec == nil || rec.Reason != "tmux_start_failed" {
				t.Fatalf("precondition: want a tmux_start_failed record, got %+v", rec)
			}
			assertWithheldCommand(t, "record command", rec.Command)
			assertNoCredentialWords(t, "record", recordJSON(t, rec))
			assertNoCredentialWords(t, "display", rec.FormatForDisplay())
			assertNoCredentialWords(t, "lifecycle log", readLifecycleLog(t))
			got := readLog()
			assertNoCredentialWords(t, "debug log", got)
			if name == "Restart" {
				var found bool
				for _, line := range strings.Split(got, "\n") {
					if strings.Contains(line, `"restart_starting_new_session"`) {
						found = true
						if !strings.Contains(line, `"command":"`+wantWithheldCommand+`"`) {
							t.Errorf("restart_starting_new_session does not log the withheld marker:\n%s", line)
						}
					}
				}
				if !found {
					t.Fatalf("precondition: restart_starting_new_session was not logged:\n%s", got)
				}
			}
		})
	}
}

// The ownership receipt claimed at spawn, the fast-death record and its
// spawn_died_fast log line, for a real pane that dies after the claim.
func TestSpawnDiagnostics_PromptWithQuotedCredentialWithheldFromReceiptAndFastDeath(t *testing.T) {
	skipIfNoTmuxBinary(t)
	bare := `exec claude --session-id "abc" ` + shellescape.Quote(quotedCredentialPrompt)
	for n, tc := range []struct {
		name           string
		query, message string
	}{
		{"startup query", quotedCredentialPrompt, ""},
		{"message", "", quotedCredentialPrompt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatedHomeDir(t)
			readLog := captureDebugLog(t)
			inst := NewInstance(fmt.Sprintf("prompt-withheld-watch-%d", n), "/tmp")
			inst.ID = fmt.Sprintf("prompt-withheld-watch-%d", n)
			inst.Tool = "claude"
			inst.StartupQuery = tc.query
			var extra []string
			if tc.message != "" {
				extra = []string{tc.message}
			}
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
			inst.claimOwnershipAtSpawn(bare, gen, wake, extra...)
			inst.startFastDeathWatcher(bare, gen, wake, inst.tmuxSession, inst.ID, inst.Tool, sessionLog, "", "", extra...)

			status := inst.OwnershipStatus()
			if status.LoadErr != nil || status.Receipt == nil {
				t.Fatalf("precondition: no ownership receipt (err %v)", status.LoadErr)
			}
			assertWithheldCommand(t, "ownership receipt command", status.Receipt.Command)
			if data, err := json.Marshal(status.Receipt); err == nil {
				assertNoCredentialWords(t, "ownership receipt", string(data))
			}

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
			assertWithheldCommand(t, "fast-death record command", rec.Command)
			assertNoCredentialWords(t, "fast-death record", recordJSON(t, rec))
			assertNoCredentialWords(t, "lifecycle log", readLifecycleLog(t))
			var logged bool
			for _, line := range strings.Split(readLog(), "\n") {
				if strings.Contains(line, `"spawn_died_fast"`) {
					logged = true
					assertNoCredentialWords(t, "spawn_died_fast log line", line)
					if !strings.Contains(line, `"command":"`+wantWithheldCommand+`"`) {
						t.Errorf("spawn_died_fast does not log the withheld marker:\n%s", line)
					}
				}
			}
			if !logged {
				t.Error("precondition: the watcher did not log spawn_died_fast")
			}
		})
	}
}

// A short prompt that is a word inside a credential value: the command is
// withheld whole, so no part of the value is kept. The same command for a
// session with no prompt keeps its words with the value redacted, as before.
func TestSpawnDiagnostics_StripeKeyWithPromptWordIsWithheld(t *testing.T) {
	const command = `export STRIPE_API_KEY=sk_test_51HabcSECRETBODY; exec claude --session-id u 'test'`
	const secret = "51HabcSECRETBODY"

	withTempHome(t)
	inst := &Instance{ID: "prompt-withheld-stripe", Title: "t", Tool: "claude", StartupQuery: "test"}
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
	inst.recordPrepareFailure(command, errors.New("wrapper failed near "+command))
	rec := inst.SpawnFailure()
	if rec == nil || rec.Reason != "prepare_failed" {
		t.Fatalf("precondition: no prepare_failed record, got %+v", rec)
	}
	assertWithheldCommand(t, "prepare-failure record command", rec.Command)
	assertNoSecret(t, "prepare-failure record", recordJSON(t, rec), secret)
	inst.recordTmuxStartFailure(command, errors.New("tmux failed: "+command))
	rec = inst.SpawnFailure()
	if rec == nil || rec.Reason != "tmux_start_failed" {
		t.Fatalf("precondition: no tmux_start_failed record, got %+v", rec)
	}
	assertWithheldCommand(t, "tmux-failure record command", rec.Command)
	assertNoSecret(t, "tmux-failure record", recordJSON(t, rec), secret)
	assertNoSecret(t, "lifecycle log", readLifecycleLog(t), secret)

	plain := &Instance{ID: "prompt-withheld-stripe-noprompt", Title: "t", Tool: "claude"}
	t.Cleanup(func() { clearSpawnFailureRecord(plain.ID) })
	plain.recordTmuxStartFailure(command, errors.New("tmux failed"))
	rec = plain.SpawnFailure()
	if rec == nil {
		t.Fatal("precondition: no record for the session without a prompt")
	}
	assertNoSecret(t, "no-prompt record command", rec.Command, secret)
	if !strings.Contains(rec.Command, "STRIPE_API_KEY=") || !strings.Contains(rec.Command, "--session-id u 'test'") {
		t.Errorf("a session without a prompt should keep its command, credential redacted:\n%s", rec.Command)
	}
}

// The redacted error a failed spawn returns hands out no typed cause through
// errors.As, whether or not the session has a prompt: a cause can carry a
// credential (or the prompt) in its fields and its text. errors.Is still
// answers for sentinel values.
func TestSpawnDiagnostics_RedactedErrorDoesNotHandOutTypedCauses(t *testing.T) {
	const secret = "SECRETH"
	for name, query := range map[string]string{
		"with a prompt":    promptRedactionQuery,
		"without a prompt": "",
	} {
		t.Run(name, func(t *testing.T) {
			inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
			inst.StartupQuery = query

			cause := &fs.PathError{Op: "open", Path: "--api-key=" + secret, Err: fs.ErrNotExist}
			hidden := &hiddenCauseError{inner: cause}
			for what, raw := range map[string]error{
				"cause in the text":         fmt.Errorf("start failed: %w", cause),
				"cause behind a clean text": fmt.Errorf("start failed: %w", hidden),
			} {
				err := inst.spawnPromptError(raw)
				if strings.Contains(err.Error(), secret) {
					t.Errorf("%s: returned error text carries the credential: %q", what, err.Error())
				}
				for _, e := range []error{err, fmt.Errorf("failed to start tmux session: %w", err)} {
					var pathErr *fs.PathError
					if errors.As(e, &pathErr) {
						t.Errorf("%s: errors.As handed out the typed cause %q", what, pathErr.Path)
					}
					var hc *hiddenCauseError
					if errors.As(e, &hc) {
						t.Errorf("%s: errors.As handed out the hidden cause", what)
					}
					if !errors.Is(e, fs.ErrNotExist) {
						t.Errorf("%s: errors.Is no longer finds the sentinel", what)
					}
					for u := errors.Unwrap(e); u != nil; u = errors.Unwrap(u) {
						if strings.Contains(u.Error(), secret) {
							t.Errorf("%s: an unwrapped error carries the credential: %q", what, u.Error())
						}
					}
				}
			}
		})
	}
}

// A restart of a live Claude session with a known conversation id respawns
// its pane: the session layer logs the respawn command (respawn_pane_claude)
// and the tmux layer logs the arguments it hands to tmux
// (respawn_pane_executing). For a session with a prompt both log the withheld
// marker, and the debug log carries no word of the credential value.
func TestSpawnDiagnostics_RestartRespawnLogWithholdsCommand(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := isolatedHomeDir(t)
	installClaudeHooks(t, home)
	inst := newGuardInstance(t, home)
	inst.ID = "prompt-withheld-respawn"
	inst.ClaudeSessionID = "aaaaaaaa-1111-4222-8333-444444444444"
	inst.StartupQuery = quotedCredentialPrompt
	inst.tmuxSession = tmux.NewSession(inst.Title, inst.ProjectPath)
	t.Cleanup(func() {
		_ = inst.Kill()
		_ = inst.AbandonOwnership()
		clearSpawnFailureRecord(inst.ID)
	})
	if err := inst.tmuxSession.Start("sleep 60"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	readLog := captureDebugLog(t)
	if err := inst.Restart(); err != nil {
		t.Logf("restart returned %v", err)
	}
	// RespawnPane hands escalation to a goroutine; let it settle before the
	// log is swapped back.
	time.Sleep(200 * time.Millisecond)
	got := readLog()
	for _, event := range []string{`"respawn_pane_claude"`, `"respawn_pane_executing"`} {
		var found bool
		for _, line := range strings.Split(got, "\n") {
			if !strings.Contains(line, event) {
				continue
			}
			found = true
			if !strings.Contains(line, wantWithheldCommand) {
				t.Errorf("%s does not log the withheld marker:\n%s", event, line)
			}
			if strings.Contains(line, "--resume") || strings.Contains(line, "--session-id") {
				t.Errorf("%s logs part of the command:\n%s", event, line)
			}
		}
		if !found {
			t.Fatalf("precondition: %s was not logged:\n%s", event, got)
		}
	}
	assertNoCredentialWords(t, "debug log", got)
}

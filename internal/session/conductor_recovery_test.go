package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func recoveryFixture(t *testing.T, conductor bool) (*Instance, string) {
	t.Helper()
	skipIfNoTmuxBinary(t)
	isolateUserHomeForShellRestart(t)
	home := os.Getenv("HOME")
	capture := filepath.Join(home, "input")
	script := filepath.Join(home, "claude")
	body := "#!/bin/sh\nprintf '\\033[2J\\033[H❯ '\nwhile IFS= read -r line; do printf '%s\\n' \"$line\" >> '" + capture + "'; printf '\\033[2J\\033[H❯ '; done\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithTool("recovery-test", home, "claude")
	inst.Command = script
	inst.IsConductor = conductor
	t.Cleanup(func() {
		if inst.tmuxSession != nil {
			if t.Failed() {
				pane, err := inst.tmuxSession.CapturePaneFresh()
				t.Logf("pane=%q err=%v command=%s", pane, err, inst.Command)
			}
			// Join the fast-death watcher Start left polling tmux: run on,
			// it lands in a later test's tmux start count and can write
			// into this test's HOME after its TempDir cleanup begins.
			joinSpawnWatchers(t, inst)
			_ = inst.tmuxSession.Kill()
		}
	})
	return inst, capture
}

func assertRecoveryTurns(t *testing.T, capture string, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	var text string
	for {
		b, _ := os.ReadFile(capture)
		text = string(b)
		if strings.Count(text, "[CONDUCTOR RECOVERY]") == want || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := strings.Count(text, "[CONDUCTOR RECOVERY]"); got != want {
		t.Fatalf("recovery turns = %d, want %d; captured %q", got, want, text)
	}
	if want > 0 {
		for _, term := range []string{"inbox drain self", "state.json", "live", "external", "already-authorized", "completed", "blockers"} {
			if !strings.Contains(text, term) {
				t.Errorf("recovery turn lacks %q: %s", term, text)
			}
		}
	}
}

func TestConductorRecoveryLifecycle(t *testing.T) {
	inst, capture := recoveryFixture(t, true)
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 1)
	// A known conversation uses respawn-pane; a missing one recreates tmux.
	if err := inst.Restart(); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 2)
	if err := inst.tmuxSession.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := inst.Restart(); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 3)
}

func TestConductorRecoveryOrdinarySession(t *testing.T) {
	inst, capture := recoveryFixture(t, false)
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	if err := inst.Restart(); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 0)
}

func TestConductorRecoverySuppressedSpawn(t *testing.T) {
	inst, capture := recoveryFixture(t, true)
	old := instanceSpawnLockAcquireFn
	instanceSpawnLockAcquireFn = func(id string) (func(), error) {
		recordInstanceSpawn(id) // Another caller won while this one waited.
		return func() {}, nil
	}
	t.Cleanup(func() { instanceSpawnLockAcquireFn = old })
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	if err := inst.Restart(); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 0)
}

func TestConductorRecoveryDraftDoesNotFailSpawn(t *testing.T) {
	inst, capture := recoveryFixture(t, true)
	b, err := os.ReadFile(inst.Command)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inst.Command, []byte(strings.ReplaceAll(string(b), "❯ ", "❯ operator draft")), 0700); err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatalf("successful process spawn must survive recovery refusal: %v", err)
	}
	if inst.LastStartedAt.IsZero() || !inst.Exists() {
		t.Fatal("successful spawn lost its lifecycle state")
	}
	assertRecoveryTurns(t, capture, 0)
	if warning := inst.ConductorRecoveryWarning(); !strings.Contains(warning, "not sent") {
		t.Fatalf("missing refusal warning: %q", warning)
	}
}

// Issue #3062: the pane goes on showing the body after the Enter. The body gets one
// Enter, and the warning says that it is not confirmed.
func TestConductorRecoveryPressesEnterOnce(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes for several seconds; runs in CI without -short")
	inst, capture := recoveryFixture(t, false)
	body := "#!/bin/sh\nprintf '\\033[2J\\033[H❯ '\nwhile IFS= read -r line; do printf 'enter\\n' >> '" + capture + "'; printf '\\033[2J\\033[H❯ %s' \"$line\"; done\n"
	if err := os.WriteFile(inst.Command, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	inst.IsConductor = true
	if err := inst.wakeConductorAfterSpawn(); err == nil || !strings.Contains(err.Error(), "not confirmed: Enter was pressed") {
		t.Fatalf("a body that stays in the composer: %v", err)
	}
	b, err := os.ReadFile(capture)
	if err != nil || string(b) != "enter\n" {
		t.Fatalf("expected one Enter, got %q (%v)", b, err)
	}
}

type fakeRecoveryPane struct {
	looks int
	frame func(looks int) (string, error)
}

func (p *fakeRecoveryPane) CapturePaneFresh() (string, error) {
	p.looks++
	return p.frame(p.looks)
}

func fastRecoverySubmitTimings(t *testing.T) {
	t.Helper()
	window, poll := conductorRecoveryClearWindow, conductorRecoveryClearPoll
	conductorRecoveryClearWindow = 30 * time.Millisecond
	conductorRecoveryClearPoll = 5 * time.Millisecond
	t.Cleanup(func() {
		conductorRecoveryClearWindow, conductorRecoveryClearPoll = window, poll
	})
}

func TestConductorRecoverySubmitConfirmed(t *testing.T) {
	const message = conductorRecoveryMessage + " Recovery token: tok-3062."
	bodyFrame := "❯ " + message
	for _, tc := range []struct {
		name    string
		frame   func(looks int) (string, error)
		wantErr string
	}{
		{"cleared", func(int) (string, error) { return "❯ ", nil }, ""},
		{"still shown for a while", func(n int) (string, error) {
			if n < 3 {
				return bodyFrame, nil
			}
			return "❯ ", nil
		}, ""},
		{"never clears", func(int) (string, error) { return bodyFrame, nil }, "Enter was pressed and the input box still showed the message"},
		{"operator draft", func(int) (string, error) { return "❯ operator draft", nil }, "other input"},
		{"body plus operator text", func(int) (string, error) { return bodyFrame + " and more", nil }, "other input"},
		{"unreadable pane", func(int) (string, error) { return "", errors.New("capture failed") }, "unreadable"},
		{"blank pane", func(int) (string, error) { return "", nil }, "unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastRecoverySubmitTimings(t)
			err := confirmConductorRecoverySubmitted(&fakeRecoveryPane{frame: tc.frame}, "claude", message)
			if (err != nil) != (tc.wantErr != "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err=%v, want %q", err, tc.wantErr)
			}
		})
	}
}

// The recovery is typed on a screen that has stood still for a second, or after a
// limit on one that never does (issue #3062: an Enter into a screen that Claude
// drew anew after its start was lost).
func TestConductorRecoveryWaitsForAStillScreen(t *testing.T) {
	still, limit := conductorRecoveryStill, conductorRecoveryStillLimit
	conductorRecoveryStill, conductorRecoveryStillLimit = 700*time.Millisecond, 2*time.Second
	t.Cleanup(func() { conductorRecoveryStill, conductorRecoveryStillLimit = still, limit })
	var rows testutil.Rows
	for name, tc := range map[string]struct {
		changes  time.Duration // the screen changes until then
		from, to time.Duration
	}{
		"still from the start":    {0, 700 * time.Millisecond, 1500 * time.Millisecond},
		"drawn anew for a second": {time.Second, 1600 * time.Millisecond, 2500 * time.Millisecond},
		"never still":             {time.Hour, 2 * time.Second, 3 * time.Second},
	} {
		rows.Add(name, func(t *testing.T) {
			start := time.Now()
			pane := &fakeRecoveryPane{frame: func(looks int) (string, error) {
				if time.Since(start) < tc.changes {
					return fmt.Sprintf("line %d\n❯ ", looks), nil
				}
				return "line\n❯ ", nil
			}}
			err := waitForConductorRecoveryPrompt(pane, "claude", 10*time.Second)
			if took := time.Since(start); err != nil || took < tc.from || took > tc.to {
				t.Errorf("took %v, error %v; want %v to %v", took, err, tc.from, tc.to)
			}
		})
	}
	rows.Run(t, 3)
}

// A half-drawn screen of a restarted Claude ends in an old message, which is not a
// draft. A draft in the box refuses once it stands, and one that changes is never taken
// for an empty box. Nothing is typed while it looks.
func TestConductorRecoveryTellsADraftFromAHalfDrawnScreen(t *testing.T) {
	still := conductorRecoveryStill
	conductorRecoveryStill = 300 * time.Millisecond
	t.Cleanup(func() { conductorRecoveryStill = still })
	raw, err := os.ReadFile("testdata/claude-half-drawn-after-restart.txt")
	if err != nil {
		t.Fatal(err)
	}
	half, rule := string(raw), strings.Repeat("─", 40)
	if draft, visible := conductorRecoveryReader("claude")(half, tmux.StripANSI); !visible || draft == "" {
		t.Fatal("the old message on the recorded screen does not read like a draft")
	}
	box := func(text string) string {
		return "● LAB-OK\n\n" + rule + "\n❯ " + text + "\n" + rule + "\n  ? for shortcuts\n"
	}
	var rows testutil.Rows
	for name, tc := range map[string]struct {
		tool  string
		frame func(looks int) string
		limit time.Duration
		want  string // of the error
	}{
		"half drawn once":            {"claude", func(n int) string { return map[bool]string{true: half, false: box("")}[n <= 1] }, 10 * time.Second, ""},
		"half drawn twice":           {"claude", func(n int) string { return map[bool]string{true: half, false: box("")}[n <= 2] }, 10 * time.Second, ""},
		"half drawn five times":      {"claude", func(n int) string { return map[bool]string{true: half, false: box("")}[n <= 5] }, 10 * time.Second, ""},
		"half drawn in between":      {"claude", func(n int) string { return map[bool]string{true: half, false: box("")}[n == 2] }, 10 * time.Second, ""},
		"never a frame":              {"claude", func(int) string { return half }, 2 * time.Second, "no safe empty composer"},
		"a draft":                    {"claude", func(int) string { return box("my own words") }, 10 * time.Second, "composer occupied"},
		"a draft, codex":             {"codex", func(int) string { return "› my own words\n\n  ? for shortcuts" }, 10 * time.Second, "composer occupied"},
		"somebody types":             {"claude", func(n int) string { return box(strings.Repeat("word ", n) + ".") }, 2 * time.Second, "no safe empty composer"},
		"somebody types, then stops": {"claude", func(n int) string { return box(strings.Repeat("word ", min(n, 6)) + ".") }, 10 * time.Second, "composer occupied"},
	} {
		rows.Add(name, func(t *testing.T) {
			pane := &fakeRecoveryPane{frame: func(looks int) (string, error) { return tc.frame(looks), nil }}
			err := waitForConductorRecoveryPrompt(pane, tc.tool, tc.limit)
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v, want %q", err, tc.want)
			}
		})
	}
	rows.Run(t, 9)
}

// The Enter goes out once the composer has held the whole message for a moment.
func TestConductorRecoveryEnterWaitsForTheWholeText(t *testing.T) {
	const message = conductorRecoveryMessage + " Recovery token: tok-3062."
	limit := conductorRecoveryWriteLimit
	conductorRecoveryWriteLimit = time.Second
	t.Cleanup(func() { conductorRecoveryWriteLimit = limit })
	half, whole := "❯ "+message[:len(message)/2], "❯ "+message
	for name, tc := range map[string]struct {
		frame func(looks int) string
		want  bool
	}{
		"whole":                       {func(int) string { return whole }, true},
		"it comes in slowly":          {func(n int) string { return []string{half, whole}[min(n/4, 1)] }, true},
		"half of it for good":         {func(int) string { return half }, false},
		"gone and back all the while": {func(n int) string { return []string{whole, "❯ "}[n%2] }, false},
	} {
		pane := &fakeRecoveryPane{frame: func(n int) (string, error) { return tc.frame(n), nil }}
		raw, err := pane.CapturePaneFresh()
		if ok, why := conductorRecoveryFirstEnterCheck(pane, "claude", message)(raw, err); ok != tc.want {
			t.Errorf("%s: Enter %v (%v), want %v", name, ok, why, tc.want)
		}
	}
}

func TestConductorRecoveryComposerIsBodyWrapped(t *testing.T) {
	message := conductorRecoveryMessage + " Recovery token: tok-3062."
	// An unframed pane wraps the body without indentation.
	var wrapped []string
	line := "❯ " + message
	for len(line) > 80 {
		wrapped = append(wrapped, line[:80])
		line = line[80:]
	}
	wrapped = append(wrapped, line)
	pane := strings.Join(wrapped, "\n")
	if got := classifyConductorRecoveryComposer("claude", pane, nil, message); got != recoveryComposerHoldsBody {
		t.Fatalf("wrapped body classified %v", got)
	}
	if got := classifyConductorRecoveryComposer("claude", pane+"\noperator line", nil, message); got != recoveryComposerOther {
		t.Fatalf("body with trailing text classified %v", got)
	}
}

func TestConductorRecoveryMenuNeverReceivesInput(t *testing.T) {
	inst, capture := recoveryFixture(t, false)
	b, err := os.ReadFile(inst.Command)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inst.Command, []byte(strings.ReplaceAll(string(b), "❯ ", "❯ \\nEnter to select")), 0700); err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	inst.IsConductor = true
	if err := inst.wakeConductorAfterSpawn(); err == nil {
		t.Error("interactive menu authorized recovery input")
	}
	assertRecoveryTurns(t, capture, 0)
}

func TestConductorRecoveryExplicitMessage(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes for several seconds; runs in CI without -short")
	inst, capture := recoveryFixture(t, true)
	// A regular explicit initial message owns the one initial turn. Put its
	// prompt in the existing launch helper's bottom-of-pane scan window.
	script, err := os.ReadFile(inst.Command)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inst.Command, []byte(strings.ReplaceAll(string(script), "\\033[H", "\\033[40;1H")), 0700); err != nil {
		t.Fatal(err)
	}
	if err := inst.StartWithMessage("operator task"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(b)) != "operator task" {
		t.Fatalf("explicit message changed or duplicated: %q", b)
	}
	assertRecoveryTurns(t, capture, 0)
}

func TestConductorRecoverySlowStartup(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes for several seconds; runs in CI without -short")
	inst, capture := recoveryFixture(t, true)
	b, err := os.ReadFile(inst.Command)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), "#!/bin/sh\n", "#!/bin/sh\nsleep 21\n", 1))
	if err := os.WriteFile(inst.Command, b, 0700); err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 1)
}

func TestConductorRecoveryFreshFrameGuards(t *testing.T) {
	for _, tc := range []struct {
		name, tool, pane string
		safe             bool
	}{
		{"claude empty", "claude", "❯ ", true},
		{"claude draft", "claude", "❯ operator draft", false},
		{"claude busy overrides prompt", "claude", "✳ Working… (esc to interrupt)\n❯ ", false},
		{"claude menu", "claude", "❯ \nEnter to select", false},
		{"codex empty", "codex", "› ", true},
		{"codex draft", "codex", "› operator draft", false},
		{"codex legacy unscopable", "codex", "codex> operator draft", false},
		{"codex approval", "codex", "Continue?", false},
		{"codex busy", "codex", "• Working (2s • esc to interrupt)\n› ", false},
		{"blank", "claude", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := conductorRecoveryPromptSafe(tc.tool, tc.pane); got != tc.safe {
				t.Fatalf("safe=%v, want %v", got, tc.safe)
			}
		})
	}
}

func TestConductorRecoveryEmptyMessageAndDurableState(t *testing.T) {
	inst, capture := recoveryFixture(t, true)
	state := filepath.Join(inst.ProjectPath, "state.json")
	saved := []byte(`{"completed":["already-delivered"],"running":["existing-child"],"pending":["authorized-task"]}`)
	if err := os.WriteFile(state, saved, 0600); err != nil {
		t.Fatal(err)
	}
	if err := inst.StartWithMessage(""); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 1)
	got, err := os.ReadFile(state)
	if err != nil || string(got) != string(saved) {
		t.Fatalf("lifecycle rewrote durable work: %q, %v", got, err)
	}
	if err := inst.RestartWithEnv(map[string]string{"RECOVERY_FIXTURE": "1"}); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 2)
}

func TestConductorRecoverySerializesWithOtherSenders(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes for several seconds; runs in CI without -short")
	inst, capture := recoveryFixture(t, true)
	lock, err := AcquireSendLock(inst.ID, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() { time.Sleep(3 * time.Second); lock.Release(); close(released) }()
	t.Cleanup(func() { <-released })
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	assertRecoveryTurns(t, capture, 1)
}

func TestConductorRecoveryTurnConfig(t *testing.T) {
	no, yes := false, true
	for _, tc := range []struct {
		name string
		s    *ConductorSettings
		want bool
	}{
		{"nil settings", nil, true},
		{"key absent", &ConductorSettings{}, true},
		{"explicit true", &ConductorSettings{RecoveryTurn: &yes}, true},
		{"explicit false", &ConductorSettings{RecoveryTurn: &no}, false},
	} {
		if got := tc.s.RecoveryTurnEnabled(); got != tc.want {
			t.Errorf("%s: RecoveryTurnEnabled=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestConductorRecoveryOptOut(t *testing.T) {
	inst, capture := recoveryFixture(t, true)
	path, err := GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[conductor]\nrecovery_turn = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	if err := inst.Restart(); err != nil {
		t.Fatal(err)
	}
	// Give a wrongly enabled wake time to land before asserting zero.
	time.Sleep(2 * time.Second)
	assertRecoveryTurns(t, capture, 0)
	if warning := inst.ConductorRecoveryWarning(); warning != "" {
		t.Fatalf("opt-out must not warn: %q", warning)
	}
}

// lateRecoveryClaude takes every key at once and draws it LATE seconds later. It
// logs what its box held at each Enter.
const lateRecoveryClaude = `import os, select, sys, time, tty
late, log = float(sys.argv[1]), sys.argv[2]
tty.setraw(0)
draft, due = '', None
def draw(): sys.stdout.write('\x1b[2J\x1b[H\u276f ' + draft); sys.stdout.flush()
draw()
while True:
    if due and time.monotonic() >= due: due = None; draw()
    if not select.select([0], [], [], 0.01)[0]: continue
    for ch in os.read(0, 65536).decode('utf-8', 'replace'):
        if ch == '\r':
            with open(log, 'a') as f: f.write('ENTER ' + draft + '\n')
            draft, due = '', None; draw()
        elif ch >= ' ': draft += ch; due = due or time.monotonic() + late
`

func TestConductorRecoveryTextDrawnLate(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes for several seconds; runs in CI without -short")
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	for _, tc := range []struct {
		late   string
		enters int
	}{{"0", 1}, {"0.3", 1}, {"1", 1}, {"2", 1}, {"60", 0}} {
		t.Run(tc.late, func(t *testing.T) {
			inst, capture := recoveryFixture(t, false)
			fake := filepath.Join(t.TempDir(), "late.py")
			if err := os.WriteFile(fake, []byte(lateRecoveryClaude), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(inst.Command, []byte("#!/bin/sh\nexec python3 -I '"+fake+"' "+tc.late+" '"+capture+"'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := inst.Start(); err != nil {
				t.Fatal(err)
			}
			inst.IsConductor = true
			err := inst.wakeConductorAfterSpawn()
			b, _ := os.ReadFile(capture)
			if n := strings.Count(string(b), "ENTER "); n != tc.enters || n != strings.Count(string(b), "ENTER [CONDUCTOR RECOVERY]") {
				t.Errorf("%d Enters, want %d: %q", n, tc.enters, b)
			}
			if tc.enters == 1 && err != nil || tc.enters == 0 && (err == nil || !strings.Contains(err.Error(), "typed, not submitted")) {
				t.Errorf("answer: %v", err)
			}
		})
	}
}

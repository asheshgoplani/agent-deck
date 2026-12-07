package ui

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
	tea "github.com/charmbracelet/bubbletea"
)

// stubRestartTarget makes the pre-arm check pass (or fail with probeErr)
// without stat'ing or running anything; the real checks are exercised by
// TestRestartDeck_PreArmCheck*.
func stubRestartTarget(t *testing.T, checkErr, probeErr error) *int {
	t.Helper()
	probes := new(int)
	prevCheck, prevProbe := checkRestartExecutable, probeRestartTarget
	checkRestartExecutable = func(string) error { return checkErr }
	probeRestartTarget = func(string) (string, error) {
		*probes++
		if probeErr != nil {
			return "", probeErr
		}
		return "1.16.1", nil
	}
	t.Cleanup(func() { checkRestartExecutable, probeRestartTarget = prevCheck, prevProbe })
	return probes
}

func newRestartTestHome(t *testing.T) *Home {
	t.Helper()
	stubRestartTarget(t, nil, nil)
	stubStatBinary(t, fpAt(1, 1), nil)
	prevOrphan := orphanCheck
	orphanCheck = func(string) string { return "" }
	t.Cleanup(func() { orphanCheck = prevOrphan })
	h := NewHome()
	h.initialLoading = false
	h.width, h.height = 80, 24
	h.binaryWatch = newBinaryWatch("/bin/agent-deck", "1.16.0", fpAt(1, 1))
	return h
}

// stubStatBinary makes the per-tick stat of the fake executable answer fp
// (the file "exists" and is unchanged) or err.
func stubStatBinary(t *testing.T, fp binaryFingerprint, err error) {
	t.Helper()
	prev := statBinary
	statBinary = func(string) (binaryFingerprint, error) { return fp, err }
	t.Cleanup(func() { statBinary = prev })
}

func assertRestartBlocked(t *testing.T, h *Home, wantReason string) {
	t.Helper()
	_, cmd := h.tryRestartDeck()
	if h.restartRequested || h.isQuitting {
		t.Fatalf("restart should be refused (%s), got requested=%v quitting=%v", wantReason, h.restartRequested, h.isQuitting)
	}
	if cmd != nil {
		t.Fatalf("refused restart must not schedule a quit command")
	}
	if h.err == nil || !strings.Contains(h.err.Error(), "restart blocked") || !strings.Contains(h.err.Error(), wantReason) {
		t.Fatalf("footer error = %v, want it to mention %q", h.err, wantReason)
	}
	if _, ok := h.RestartTarget(); ok {
		t.Fatal("RestartTarget must stay unset after a refused restart")
	}
}

// TestRestartDeck_RefusedWhileDialogOpen pins the modal guard: with any
// overlay up the key only produces a footer message.
func TestRestartDeck_RefusedWhileDialogOpen(t *testing.T) {
	h := newRestartTestHome(t)
	h.jumpMode = true
	assertRestartBlocked(t, h, "close the open dialog")

	h = newRestartTestHome(t)
	h.insertMode = true
	assertRestartBlocked(t, h, "close the open dialog")
}

// TestRestartDeck_RefusedWhileSessionActionInFlight pins the in-flight
// guard for every tracked action map plus a tmux attach in progress.
func TestRestartDeck_RefusedWhileSessionActionInFlight(t *testing.T) {
	arm := map[string]func(h *Home){
		"launching":     func(h *Home) { h.launchingSessions["s"] = time.Now() },
		"resuming":      func(h *Home) { h.resumingSessions["s"] = time.Now() },
		"forking":       func(h *Home) { h.forkingSessions["s"] = time.Now() },
		"setup running": func(h *Home) { h.setupRunningSessions["s"] = time.Now() },
		"creating":      func(h *Home) { h.creatingSessions["s"] = &CreatingSession{} },
		"remote restart": func(h *Home) {
			h.remoteRestarting["op"] = struct{}{}
		},
		"attaching": func(h *Home) { h.isAttaching.Store(true) },
	}
	for name, fn := range arm {
		t.Run(name, func(t *testing.T) {
			h := newRestartTestHome(t)
			fn(h)
			assertRestartBlocked(t, h, "session action is still running")
		})
	}
}

// TestRestartDeck_ArmsQuitSequence pins the happy path: a clean home screen
// arms the restart, shows the shutdown splash and schedules the quit tick,
// and RestartTarget hands main() the fingerprinted executable path.
func TestRestartDeck_ArmsQuitSequence(t *testing.T) {
	h := newRestartTestHome(t)
	_, cmd := h.tryRestartDeck()
	if !h.restartRequested || !h.isQuitting {
		t.Fatalf("requested=%v quitting=%v, want both true", h.restartRequested, h.isQuitting)
	}
	if cmd == nil {
		t.Fatal("expected the quit sequence to be scheduled")
	}
	exe, ok := h.RestartTarget()
	if !ok || exe != "/bin/agent-deck" {
		t.Fatalf("RestartTarget = %q, %v; want the fingerprinted path", exe, ok)
	}
	if !strings.Contains(h.View(), "Restarting") {
		t.Fatal("splash should say Restarting while a restart is armed")
	}
	// A second press while the sequence runs is a no-op with a message.
	_, cmd = h.tryRestartDeck()
	if cmd != nil || h.err == nil || !strings.Contains(h.err.Error(), "already in progress") {
		t.Fatalf("second press: cmd=%v err=%v", cmd, h.err)
	}
}

// TestRestartDeck_KeyRoutingHonorsRebinding pins that the default ctrl+t
// reaches the handler and that a rebound restart_deck key moves it.
func TestRestartDeck_KeyRoutingHonorsRebinding(t *testing.T) {
	h := newRestartTestHome(t)
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyCtrlT})
	if !h.restartRequested {
		t.Fatal("default ctrl+t should request a restart")
	}

	h = newRestartTestHome(t)
	h.hotkeys = resolveHotkeys(map[string]string{"restart_deck": "ctrl+y"})
	h.hotkeyLookup, h.blockedHotkeys = buildHotkeyLookup(h.hotkeys)
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyCtrlT})
	if h.restartRequested {
		t.Fatal("ctrl+t must be inert once restart_deck is rebound")
	}
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyCtrlY})
	if !h.restartRequested {
		t.Fatal("rebound ctrl+y should request a restart")
	}
}

// TestRestartTarget_UnsetWithoutRequest pins that main() never execs unless
// the user pressed the key.
func TestRestartTarget_UnsetWithoutRequest(t *testing.T) {
	h := &Home{}
	if exe, ok := h.RestartTarget(); ok || exe != "" {
		t.Fatalf("RestartTarget = %q, %v on a fresh Home", exe, ok)
	}
	if err := ExecSelf("", RestartHandoff{}); err == nil {
		t.Fatal("ExecSelf with an empty path must fail instead of exec'ing")
	}
}

// newAutoRestartTestHome is a clean home with a newer build already on
// disk and the default settings (auto_restart on).
func newAutoRestartTestHome(t *testing.T) *Home {
	t.Helper()
	stubUpdateSettings(t, session.UpdateSettings{})
	h := newRestartTestHome(t)
	h.binaryWatch.observe(fpAt(2, 2))
	h.binaryWatch.recordProbe(fpAt(2, 2), "1.16.1", nil)
	return h
}

// TestAutoRestart_ArmsQuitWhenIdle pins the no-key path: with a newer
// build on disk and nothing blocking, a tick arms the same restart the
// key would.
func TestAutoRestart_ArmsQuitWhenIdle(t *testing.T) {
	h := newAutoRestartTestHome(t)
	cmd := h.maybeAutoRestart()
	if cmd == nil || !h.restartRequested || !h.isQuitting {
		t.Fatalf("cmd=%v requested=%v quitting=%v, want the quit sequence armed", cmd, h.restartRequested, h.isQuitting)
	}
	if exe, ok := h.RestartTarget(); !ok || exe != "/bin/agent-deck" {
		t.Fatalf("RestartTarget = %q, %v", exe, ok)
	}
	if h.err != nil {
		t.Fatalf("auto restart must not set a footer error, got %v", h.err)
	}
	// The next tick is a no-op while the sequence runs.
	if again := h.maybeAutoRestart(); again != nil {
		t.Fatal("restart must not be armed twice")
	}
}

// TestAutoRestart_WaitsQuietlyWhileBlocked pins that a blocked restart
// neither errors nor gives up: the banner stays and the next idle tick
// restarts.
func TestAutoRestart_WaitsQuietlyWhileBlocked(t *testing.T) {
	h := newAutoRestartTestHome(t)
	h.jumpMode = true
	for i := 0; i < 3; i++ {
		if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested {
			t.Fatalf("tick %d: blocked restart must wait", i)
		}
	}
	if h.err != nil {
		t.Fatalf("waiting must not show a footer error, got %v", h.err)
	}
	if !strings.Contains(h.renderUpdateBannerText(), "restarting when idle (ctrl+t now)") {
		t.Fatalf("banner = %q, want the restarting-when-idle wording", h.renderUpdateBannerText())
	}
	h.jumpMode = false
	if cmd := h.maybeAutoRestart(); cmd == nil || !h.restartRequested {
		t.Fatal("once unblocked the restart must be armed")
	}

	h = newAutoRestartTestHome(t)
	h.launchingSessions["s"] = time.Now()
	if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested || h.err != nil {
		t.Fatalf("session action in flight: cmd=%v requested=%v err=%v", cmd, h.restartRequested, h.err)
	}
}

// TestAutoRestart_RespectsSettingAndInstallState pins auto_restart=false
// (banner keeps the manual wording, tick never restarts) and that nothing
// happens while the file on disk is still the running build.
func TestAutoRestart_RespectsSettingAndInstallState(t *testing.T) {
	h := newAutoRestartTestHome(t)
	stubUpdateSettings(t, session.UpdateSettings{AutoRestart: boolPtr(false)})
	if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested {
		t.Fatal("auto_restart=false must never restart on its own")
	}
	if got := h.renderUpdateBannerText(); !strings.Contains(got, "press ctrl+t to restart agent-deck") {
		t.Fatalf("banner with auto_restart off = %q", got)
	}
	// The key still works.
	if _, cmd := h.tryRestartDeck(); cmd == nil || !h.restartRequested {
		t.Fatal("manual restart must still work with auto_restart off")
	}

	stubUpdateSettings(t, session.UpdateSettings{})
	h = newRestartTestHome(t)
	if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested {
		t.Fatal("no newer build on disk: nothing to restart into")
	}
}

// TestRestartEnv_RoundTrip pins the hand-off: stale copies are dropped,
// both values survive, and parse reads back exactly what build wrote.
func TestRestartEnv_RoundTrip(t *testing.T) {
	env := buildRestartEnv([]string{"PATH=/bin", restartSelectEnv + "=stale", RestartedFromEnv + "=0.0.1"},
		RestartHandoff{SelectedID: "sess-42", OldVersion: "1.16.0"})
	want := []string{"PATH=/bin", restartSelectEnv + "=sess-42", RestartedFromEnv + "=1.16.0"}
	if strings.Join(env, "\n") != strings.Join(want, "\n") {
		t.Fatalf("env = %q, want %q", env, want)
	}
	lookup := func(key string) string {
		for _, kv := range env {
			if k, v, ok := strings.Cut(kv, "="); ok && k == key {
				return v
			}
		}
		return ""
	}
	if got := parseRestartEnv(lookup); got != (RestartHandoff{SelectedID: "sess-42", OldVersion: "1.16.0"}) {
		t.Fatalf("parseRestartEnv = %+v", got)
	}
	// Nothing selected: only the version travels.
	env = buildRestartEnv([]string{"A=1"}, RestartHandoff{OldVersion: "1.16.0"})
	if len(env) != 2 || env[1] != RestartedFromEnv+"=1.16.0" {
		t.Fatalf("env without selection = %q", env)
	}
	// The process-level consume reads and unsets both.
	t.Setenv(restartSelectEnv, "sess-7")
	t.Setenv(RestartedFromEnv, "1.15.0")
	if got := consumeRestartEnv(); got != (RestartHandoff{SelectedID: "sess-7", OldVersion: "1.15.0"}) {
		t.Fatalf("consumeRestartEnv = %+v", got)
	}
	if os.Getenv(restartSelectEnv) != "" || os.Getenv(RestartedFromEnv) != "" {
		t.Fatal("consumeRestartEnv must unset both variables so children never inherit them")
	}
}

// TestRestartHandoff_AppliedAfterFirstLoad pins that the new process puts
// the cursor back on the handed-over session and shows the version notice
// once.
func TestRestartHandoff_AppliedAfterFirstLoad(t *testing.T) {
	home, inst := buildFocusHome(t)
	home.groupTree.CollapseGroup("beta")
	home.rebuildFlatItems()
	home.restartHandoff = RestartHandoff{SelectedID: inst[3].ID, OldVersion: "1.15.0"}
	home.applyRestartHandoff()
	if idx := home.flatItemIndexByID(inst[3].ID); idx < 0 || home.cursor != idx {
		t.Fatalf("cursor = %d, want the handed-over session revealed at %d", home.cursor, idx)
	}
	if home.err == nil || !strings.Contains(home.err.Error(), "restarted into v") || !strings.Contains(home.err.Error(), "(was v1.15.0)") {
		t.Fatalf("notice = %v", home.err)
	}
	if home.restartHandoff != (RestartHandoff{}) {
		t.Fatal("hand-off must be cleared after it was applied")
	}
	// RestartHandoff() on the old side names the selected session.
	if got := home.RestartHandoff(); got.SelectedID != inst[3].ID || got.OldVersion != Version {
		t.Fatalf("RestartHandoff() = %+v", got)
	}
}

// TestRestartHandoff_WarnsAboutShadowingCopy pins the post-flip restart
// path: a process restarted into a new version scans PATH off the loop and
// puts an older agent-deck copy that comes first on PATH in the footer with
// the fix; a fresh start (no hand-off) runs no scan.
func TestRestartHandoff_WarnsAboutShadowingCopy(t *testing.T) {
	home, _ := buildFocusHome(t)
	var scannedFor string
	orig := pathShadowScan
	pathShadowScan = func(version string) []update.ShadowCopy {
		scannedFor = version
		return []update.ShadowCopy{{Path: "/usr/local/bin/agent-deck", Version: "1.16.3", Installed: version, Remove: "sudo rm /usr/local/bin/agent-deck"}}
	}
	t.Cleanup(func() { pathShadowScan = orig })

	if cmd := home.applyRestartHandoff(); cmd != nil {
		t.Fatal("no hand-off: no PATH scan")
	}

	home.restartHandoff = RestartHandoff{OldVersion: "1.15.0"}
	cmd := home.applyRestartHandoff()
	if cmd == nil {
		t.Fatal("restart into a new version must scan PATH")
	}
	msg := cmd()
	if scannedFor != Version {
		t.Fatalf("scanned against %q, want the running version %q", scannedFor, Version)
	}
	home.Update(msg)
	if home.err == nil {
		t.Fatal("no footer warning")
	}
	for _, want := range []string{"restarted into v" + Version + " (was v1.15.0)", "/usr/local/bin/agent-deck", "v1.16.3", "comes first on PATH", "sudo rm /usr/local/bin/agent-deck", "agent-deck doctor"} {
		if !strings.Contains(home.err.Error(), want) {
			t.Fatalf("footer %q lacks %q", home.err.Error(), want)
		}
	}

	// A clean PATH leaves the restart notice alone.
	pathShadowScan = func(string) []update.ShadowCopy { return nil }
	home.restartHandoff = RestartHandoff{OldVersion: "1.15.0"}
	home.Update(home.applyRestartHandoff()())
	if home.err == nil || !strings.Contains(home.err.Error(), "(was v1.15.0)") {
		t.Fatalf("clean PATH replaced the restart notice: %v", home.err)
	}
}

// TestRestartDeck_RefusedWhileFeedbackDialogOpen pins that the feedback
// textarea counts as a dialog for the restart guard: neither the key nor
// the auto path may exec while the user is typing feedback.
func TestRestartDeck_RefusedWhileFeedbackDialogOpen(t *testing.T) {
	h := newRestartTestHome(t)
	h.feedbackDialog.Show(Version, nil, nil)
	if !h.hasModalVisible() {
		t.Fatal("an open feedback dialog must count as a visible modal")
	}
	assertRestartBlocked(t, h, "close the open dialog first")

	h = newAutoRestartTestHome(t)
	h.feedbackDialog.Show(Version, nil, nil)
	if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested || h.isQuitting {
		t.Fatal("auto restart must wait while the feedback dialog is open")
	}
	h.feedbackDialog.Hide()
	if cmd := h.maybeAutoRestart(); cmd == nil || !h.restartRequested {
		t.Fatal("once the feedback dialog is closed the restart must be armed")
	}
}

// TestRestartDeck_PreArmCheckRefusesBadTarget runs the real executable
// check against files on disk: a missing, empty or non-executable target
// refuses the restart while the TUI is still alive, with the reason in
// the footer, and never reaches the dry probe.
func TestRestartDeck_PreArmCheckRefusesBadTarget(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		make func(path string)
		want string
	}{
		{"missing", func(string) {}, "no such file"},
		{"empty", func(p string) { _ = os.WriteFile(p, nil, 0o755) }, "is empty"},
		{"not executable", func(p string) { _ = os.WriteFile(p, []byte("x"), 0o644) }, "is not executable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-"))
			tc.make(path)
			h := newAutoRestartTestHome(t)
			h.binaryWatch.execPath = path
			probes := stubRestartTarget(t, nil, nil)
			checkRestartExecutable = update.CheckExecutable

			assertRestartBlocked(t, h, "new binary is not runnable")
			if !strings.Contains(h.err.Error(), tc.want) {
				t.Fatalf("footer = %v, want it to mention %q", h.err, tc.want)
			}
			if *probes != 0 {
				t.Fatalf("dry probe ran %d times on a target that failed the stat check", *probes)
			}

			h.err = nil
			if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested || h.isQuitting {
				t.Fatal("auto restart must not arm on a bad target")
			}
			if h.err == nil || !strings.Contains(h.err.Error(), "still running v"+Version) {
				t.Fatalf("auto path must show the failure and the still-running version, got %v", h.err)
			}
		})
	}
}

// TestRestartDeck_PreArmCheckRefusesFailedDryRun pins the dry probe: a
// target that passes the stat check but does not answer `version` is
// refused, the old build keeps running, and the auto path does not re-run
// the probe on every tick.
func TestRestartDeck_PreArmCheckRefusesFailedDryRun(t *testing.T) {
	h := newAutoRestartTestHome(t)
	probes := stubRestartTarget(t, nil, errors.New("exit status 78"))
	assertRestartBlocked(t, h, "new binary failed its dry run (exit status 78)")
	if *probes != 1 {
		t.Fatalf("probe ran %d times for one key press, want 1", *probes)
	}

	h.err = nil
	for i := 0; i < 3; i++ {
		if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested || h.isQuitting {
			t.Fatalf("tick %d: auto restart must not arm on a failed dry run", i)
		}
	}
	if *probes != 2 {
		t.Fatalf("probe ran %d times over three ticks, want one more (then a hold)", *probes)
	}
	if h.err == nil || !strings.Contains(h.err.Error(), "failed its dry run") {
		t.Fatalf("auto path must show the dry-run failure, got %v", h.err)
	}

	// Once the probe passes (the hold elapsed and the file answers), the
	// restart is armed as usual.
	h.autoRestartHoldUntil = time.Time{}
	probeRestartTarget = func(string) (string, error) { return "1.16.1", nil }
	if cmd := h.maybeAutoRestart(); cmd == nil || !h.restartRequested {
		t.Fatal("a target that passes the dry run must be armed")
	}
}

// TestRestartDeck_PreArmCheckPassesRealBinary runs the real check and the
// real dry probe against a script that answers `version`, so the happy
// path is covered end to end without a Go binary.
func TestRestartDeck_PreArmCheckPassesRealBinary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-deck")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'Agent Deck v1.16.1'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := newAutoRestartTestHome(t)
	h.binaryWatch.execPath = path
	checkRestartExecutable = update.CheckExecutable
	probeRestartTarget = update.ProbeBinaryVersion
	if _, cmd := h.tryRestartDeck(); cmd == nil || !h.restartRequested {
		t.Fatalf("a runnable target that answers version must be armed, err=%v", h.err)
	}
	if exe, ok := h.RestartTarget(); !ok || exe != path {
		t.Fatalf("RestartTarget = %q, %v", exe, ok)
	}
}

// captureUILog routes uiLog into a buffer for one test and returns it.
func captureUILog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := uiLog
	uiLog = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { uiLog = prev })
	return &buf
}

// TestRestart_DeferredWhileUnattendedUpdateRuns pins the v1.16.11 rollout
// fix: the TUI's periodic check spawned `update --unattended`, the binary
// on disk changed, and auto_restart re-exec'd the TUI while that child was
// still sweeping the remotes. The child died (its stdout pipe went away
// with the old image) and stayed a zombie. Now neither the auto path nor
// the key restarts while the child runs; both resume once it has exited.
func TestRestart_DeferredWhileUnattendedUpdateRuns(t *testing.T) {
	logs := captureUILog(t)
	h := newAutoRestartTestHome(t)
	h.autoInstallInFlight = "1.16.1"
	h.autoInstallAttempts = map[string]time.Time{"1.16.1": time.Now().Add(-3 * time.Second)}

	for i := 0; i < 3; i++ {
		if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested || h.isQuitting {
			t.Fatalf("tick %d: auto restart must wait for the update child (cmd=%v requested=%v)", i, cmd, h.restartRequested)
		}
	}
	if h.err != nil {
		t.Fatalf("deferral is not an error, got footer %v", h.err)
	}
	if got := logs.String(); !strings.Contains(got, `"msg":"tui_restart_deferred_for_update"`) || !strings.Contains(got, `"updating_to":"1.16.1"`) {
		t.Fatalf("log = %s, want one tui_restart_deferred_for_update line naming the version", got)
	}
	if strings.Count(logs.String(), "tui_restart_deferred_for_update") != 1 {
		t.Fatalf("deferral must be logged once per autoRestartLogEvery, got:\n%s", logs.String())
	}
	assertRestartQueued(t, h, "restart queued after the update")
	h.restartQueued = false // keep this test on the auto path
	h.err = nil

	// The child exits: the finished handler clears the flag and the next
	// tick arms the restart.
	h.err = nil
	h.handleUnattendedInstallFinished(unattendedInstallFinishedMsg{version: "1.16.1", output: "ok"})
	if h.autoInstallInFlight != "" {
		t.Fatalf("inFlight = %q after the child exited", h.autoInstallInFlight)
	}
	if cmd := h.maybeAutoRestart(); cmd == nil || !h.restartRequested {
		t.Fatal("once the update child has exited the restart must be armed")
	}
}

// assertRestartQueued pins the key press during an unattended update run:
// it is not refused, it queues the restart and says so in the footer.
func assertRestartQueued(t *testing.T, h *Home, wantMsg string) {
	t.Helper()
	_, cmd := h.tryRestartDeck()
	if h.restartRequested || h.isQuitting || cmd != nil {
		t.Fatalf("queued restart must not start yet (requested=%v quitting=%v cmd=%v)", h.restartRequested, h.isQuitting, cmd)
	}
	if !h.restartQueued {
		t.Fatal("key press during the update run must queue the restart")
	}
	if h.err == nil || h.err.Error() != wantMsg {
		t.Fatalf("footer = %v, want %q", h.err, wantMsg)
	}
	if strings.Contains(h.err.Error(), "blocked") {
		t.Fatalf("queued is not blocked: %v", h.err)
	}
}

// TestAutoRestart_WaitsForAskDialog: an open ask dialog is a modal like any
// other. An automatic restart must not tear it down while the owner is
// answering (whatever they typed would be lost), and must go ahead once it
// closes.
func TestAutoRestart_WaitsForAskDialog(t *testing.T) {
	h := newAutoRestartTestHome(t)
	h.askDialog = &AskDialog{visible: true}
	if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested {
		t.Fatal("automatic restart fired while an ask dialog was open")
	}
	if reason := h.restartBlockReason(); reason == "" {
		t.Fatal("an open ask dialog must block a restart")
	}
	h.askDialog.visible = false
	if cmd := h.maybeAutoRestart(); cmd == nil || !h.restartRequested {
		t.Fatal("restart must go ahead once the ask dialog closes")
	}
}

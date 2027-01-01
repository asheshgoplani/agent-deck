package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/autostart"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

var autostartTestSeq atomic.Int64

func uniqueAutostartTestProfile(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("autostart-cli-%d-%d", time.Now().UnixNano(), autostartTestSeq.Add(1))
	t.Cleanup(func() {
		if dir, err := session.GetProfileDir(name); err == nil {
			_ = os.RemoveAll(dir)
		}
	})
	return name
}

func TestAutostartRegisteredInCommandAndCompletionTrees(t *testing.T) {
	if !commandRegistry["autostart"] {
		t.Fatal("autostart missing from commandRegistry")
	}
	found := false
	for _, n := range completionTree {
		if n.name == "autostart" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("autostart missing from completionTree")
	}
}

func TestWriteAutostartTableDisplayWidth(t *testing.T) {
	rows := []autostart.Row{
		{ID: "s1", Title: "日本語セッション名", Enabled: true, Session: "running", BootState: "handled"},
		{ID: "s2", Title: strings.Repeat("a", 60), Enabled: false, Session: "stopped", BootState: "-"},
	}
	var buf bytes.Buffer
	if err := writeAutostartTable(&buf, rows); err != nil {
		t.Fatalf("writeAutostartTable: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "AUTOSTART") || !strings.Contains(out, "日本語セッション名") {
		t.Fatalf("unexpected table output:\n%s", out)
	}
	if !strings.Contains(out, "...") {
		t.Fatalf("expected long title to be truncated with ellipsis:\n%s", out)
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestWriteAutostartTablePropagatesWriteError(t *testing.T) {
	wantErr := errors.New("broken pipe")
	if err := writeAutostartTable(failingWriter{err: wantErr}, nil); !errors.Is(err, wantErr) {
		t.Fatalf("empty rows err = %v, want %v", err, wantErr)
	}
	rows := []autostart.Row{{ID: "s1", Title: "desk", Enabled: true, Session: "running", BootState: "handled"}}
	if err := writeAutostartTable(failingWriter{err: wantErr}, rows); !errors.Is(err, wantErr) {
		t.Fatalf("non-empty rows err = %v, want %v", err, wantErr)
	}
}

// (l) A zero exit alone cannot establish that the session started.
func TestAutostartRejectsUnsuccessfulZeroExitJSON(t *testing.T) {
	for _, stdout := range []string{
		"",
		"not JSON",
		`null`,
		`{}`,
		`{"success":false}`,
		`{"success":false,"status":"queued"}`,
		`{"success":"true"}`,
		`{"success":true,"error":"spawn failed"}`,
		`{"success":true} trailing`,
	} {
		got, err := parseSessionStartOutcome([]byte(stdout), nil, nil)
		if got != autostart.StartOutcomeFailed || err == nil {
			t.Errorf("stdout=%q outcome=%v err=%v", stdout, got, err)
		}
	}
}

func TestParseSessionStartOutcome(t *testing.T) {
	signalErr := exec.Command("/bin/sh", "-c", "kill -TERM $$").Run()
	var exitErr *exec.ExitError
	if !errors.As(signalErr, &exitErr) || exitErr.ExitCode() >= 0 {
		t.Fatalf("expected signal termination, got %v", signalErr)
	}
	cases := []struct {
		name    string
		stdout  string
		stderr  string
		runErr  error
		want    autostart.StartOutcome
		wantErr bool
	}{
		{
			name:   "started",
			stdout: `{"success":true,"id":"abc","title":"pm"}`,
			want:   autostart.StartOutcomeStarted,
		},
		{
			name:   "queued_at_group_cap",
			stdout: `{"success":true,"id":"abc","status":"queued","max_concurrent":1}`,
			want:   autostart.StartOutcomeQueued,
		},
		{
			name:   "already_running",
			stdout: `{"success":false,"error":"session 'pm' is already running"}`,
			runErr: errors.New("exit status 1"),
			want:   autostart.StartOutcomeAlreadyRunning,
		},
		{
			name:    "spawned_then_save_failed",
			stdout:  `{"success":false,"error":"failed to save session state: disk full"}`,
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeSpawnedUnsaved,
			wantErr: true,
		},
		{
			name:    "title_echo_already_running_not_false_positive",
			stdout:  `{"success":false,"error":"failed to start session: session \"already running X\" was archived while this start waits"}`,
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeFailed,
			wantErr: true,
		},
		{
			name:    "wrapped_already_running_not_false_positive",
			stdout:  `{"success":false,"error":"failed to start session: wrapper: session 'pm' is already running"}`,
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeFailed,
			wantErr: true,
		},
		{
			name:    "generic_start_failure",
			stdout:  `{"success":false,"error":"tmux failed to launch"}`,
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeFailed,
			wantErr: true,
		},
		{
			name:   "success_despite_wait_delay",
			stdout: `{"success":true}`,
			runErr: exec.ErrWaitDelay,
			want:   autostart.StartOutcomeStarted,
		},
		{
			name:   "queued_despite_wait_delay",
			stdout: `{"success":true,"status":"queued"}`,
			runErr: exec.ErrWaitDelay,
			want:   autostart.StartOutcomeQueued,
		},
		{
			name:    "plain_stderr",
			stderr:  "SQLITE_BUSY",
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeFailed,
			wantErr: true,
		},
		{
			name:    "plain_stdout",
			stdout:  "cannot open configuration",
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeFailed,
			wantErr: true,
		},
		{
			name:    "empty_failure",
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeFailed,
			wantErr: true,
		},
		{
			name:    "malformed_failure",
			stdout:  `{"success":`,
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeFailed,
			wantErr: true,
		},
		{
			name:    "plain_post_spawn_failure",
			stderr:  "Error: failed to save session state: disk full\n",
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeSpawnedUnsaved,
			wantErr: true,
		},
		{
			name:   "plain_already_running",
			stderr: "Error: session 'pm' is already running\n",
			runErr: errors.New("exit status 1"),
			want:   autostart.StartOutcomeAlreadyRunning,
		},
		{
			name:    "spawn_unverified_is_uncertain",
			stdout:  `{"success":false,"reason":"spawn_unverified","error":"failed to start session: probe timed out"}`,
			runErr:  errors.New("exit status 1"),
			want:    autostart.StartOutcomeUncertain,
			wantErr: true,
		},
		{
			name:    "timeout",
			runErr:  context.DeadlineExceeded,
			want:    autostart.StartOutcomeUncertain,
			wantErr: true,
		},
		{
			name:    "signal",
			runErr:  signalErr,
			want:    autostart.StartOutcomeUncertain,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSessionStartOutcome([]byte(tc.stdout), []byte(tc.stderr), tc.runErr)
			if got != tc.want {
				t.Fatalf("outcome = %v, want %v (err=%v)", got, tc.want, err)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

// Run the real session-start handler in a child so its normal exitCLI path
// and the arguments constructed by cliAutostartStarter are both exercised.
func TestAutostartExactIDCommandBoundary(t *testing.T) {
	if len(os.Args) > 3 && os.Args[2] == "--" {
		args := os.Args[3:]
		if len(args) < 5 || args[0] != "-p" || args[2] != "session" || args[3] != "start" {
			t.Fatalf("unexpected child arguments: %q", args)
		}
		// Verify the child sees the parent's title-decoy fixture rather than
		// an empty isolated HOME so omitting --exact-id would actually match it.
		st, loaded, _, err := loadSessionData(args[1])
		if err != nil {
			t.Fatalf("child loadSessionData: %v", err)
		}
		_ = st.Close()
		if decoy, _, _ := ResolveSession(args[4], loaded); decoy == nil {
			t.Fatalf("child sandbox missing title-decoy fixture for %q", args[4])
		}
		handleSessionStart(args[1], args[4:])
		return
	}

	profile := uniqueAutostartTestProfile(t)
	dir := t.TempDir()
	selected := session.NewInstance("selected", dir)
	other := session.NewInstance(selected.ID, dir)
	other.Tool = "shell"
	store, err := autostartStoreForProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	sessions := map[string]autostart.SessionInfo{
		selected.ID: {ID: selected.ID, Title: selected.Title},
		other.ID:    {ID: other.ID, Title: other.Title},
	}
	if _, err := store.Enable(selected.ID, sessions); err != nil {
		t.Fatal(err)
	}

	// The selected session disappeared after enable. Only the opted-out
	// session whose title equals the missing ID remains in storage.
	delete(sessions, selected.ID)
	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatal(err)
	}
	remaining := []*session.Instance{other}
	if err := storage.SaveWithGroups(remaining, session.NewGroupTree(remaining)); err != nil {
		_ = storage.Close()
		t.Fatal(err)
	}
	_ = storage.Close()

	check, loaded, _, err := loadSessionData(profile)
	if err != nil {
		t.Fatal(err)
	}
	_ = check.Close()
	fallback, _, _ := ResolveSession(selected.ID, loaded)
	if fallback == nil || fallback.ID != other.ID {
		t.Fatal("fixture does not exercise title fallback")
	}

	// Keep a regression from spawning a real tmux session.
	marker := filepath.Join(dir, "spawned")
	t.Setenv("AUTOSTART_TEST_SPAWN", marker)
	tmux := `#!/bin/sh
for arg in "$@"; do
	case "$arg" in
		new-session|new) : > "$AUTOSTART_TEST_SPAWN" ;;
	esac
done
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(tmux), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_DECK_TASK6_HELPER_PROCESS", "1")
	original := autostartCommandContext
	t.Cleanup(func() { autostartCommandContext = original })
	var child *exec.Cmd
	autostartCommandContext = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		childArgs := append([]string{"-test.run=^TestAutostartExactIDCommandBoundary$", "--"}, args...)
		child = exec.CommandContext(ctx, exe, childArgs...)
		return child
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	outcome, err := (cliAutostartStarter{profile: profile}).StartSession(ctx, selected.ID)
	if child == nil || child.ProcessState == nil || child.ProcessState.ExitCode() != 2 {
		t.Fatalf("expected exact-ID lookup failure: outcome=%v err=%v", outcome, err)
	}
	if outcome != autostart.StartOutcomeFailed || err == nil || !strings.Contains(err.Error(), selected.ID) {
		t.Fatalf("unexpected missing-ID result: outcome=%v err=%v", outcome, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("attempted to spawn the title match: %v", err)
	}
}

func TestHandleAutostartEnableDisableAndList(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)

	// Create an isolated profile with two local sessions.
	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	defer func() { _ = storage.Close() }()

	inst1 := session.NewInstance("alpha-desk", tmp)
	inst1.Tool = "shell"
	inst2 := session.NewInstance("beta-desk", tmp)
	inst2.Tool = "shell"
	instances := []*session.Instance{inst1, inst2}
	tree := session.NewGroupTree(instances)
	if err := storage.SaveWithGroups(instances, tree); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	origBootID := autostartBootIDFunc
	t.Cleanup(func() { autostartBootIDFunc = origBootID })
	autostartBootIDFunc = func() (string, error) { return "test-boot-42", nil }

	// Before enabling anything, `list` omits AUTOSTART column and `session show` omits Autostart.
	listBefore := captureStdout(t, func() { cliList(profile, nil) })
	if strings.Contains(listBefore, "AUTOSTART") {
		t.Fatalf("list table should omit AUTOSTART column when nothing is enabled:\n%s", listBefore)
	}
	showBefore := captureStdout(t, func() { handleSessionShow(profile, []string{inst1.ID}) })
	if strings.Contains(showBefore, "Autostart:") {
		t.Fatalf("session show should omit Autostart when disabled:\n%s", showBefore)
	}

	// Enable alpha-desk via JSON output.
	enableOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"enable", "alpha-desk", "--json"})
	})
	var enableResp map[string]interface{}
	if err := json.Unmarshal([]byte(enableOut), &enableResp); err != nil {
		t.Fatalf("unmarshal enable json (%q): %v", enableOut, err)
	}
	if enableResp["autostart"] != true || enableResp["id"] != inst1.ID {
		t.Fatalf("unexpected enable json: %+v", enableResp)
	}

	// `autostart list --json` reports alpha-desk enabled and beta-desk disabled.
	listOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"list", "--json"})
	})
	var listResp struct {
		Profile string          `json:"profile"`
		BootID  string          `json:"boot_id"`
		Rows    []autostart.Row `json:"rows"`
	}
	if err := json.Unmarshal([]byte(listOut), &listResp); err != nil {
		t.Fatalf("unmarshal list json (%q): %v", listOut, err)
	}
	if listResp.Profile != profile || listResp.BootID != "test-boot-42" || len(listResp.Rows) != 2 {
		t.Fatalf("unexpected list response: %+v", listResp)
	}
	if !listResp.Rows[0].Enabled || listResp.Rows[0].Title != "alpha-desk" || listResp.Rows[1].Enabled {
		t.Fatalf("unexpected rows: %+v", listResp.Rows)
	}

	// `agent-deck list` (table & JSON) and `session show` (text & JSON) reflect autostart.
	cliListTable := captureStdout(t, func() { cliList(profile, nil) })
	if !strings.Contains(cliListTable, "AUTOSTART") {
		t.Fatalf("expected AUTOSTART column in `list` output:\n%s", cliListTable)
	}
	legacyListTable := captureStdout(t, func() { handleList(profile, nil) })
	if legacyListTable != cliListTable {
		t.Fatalf("legacy handleList diverged from cliList:\n--- cliList ---\n%s\n--- handleList ---\n%s", cliListTable, legacyListTable)
	}

	cliListJSON := captureStdout(t, func() { cliList(profile, []string{"--json"}) })
	var listedRows []struct {
		ID        string `json:"id"`
		Autostart bool   `json:"autostart"`
	}
	if err := json.Unmarshal([]byte(cliListJSON), &listedRows); err != nil {
		t.Fatalf("unmarshal list --json (%q): %v", cliListJSON, err)
	}
	gotListAuto := map[string]bool{}
	for _, r := range listedRows {
		gotListAuto[r.ID] = r.Autostart
	}
	if !gotListAuto[inst1.ID] || gotListAuto[inst2.ID] {
		t.Fatalf("unexpected list --json autostart flags: %+v", gotListAuto)
	}

	showEnabled := captureStdout(t, func() { handleSessionShow(profile, []string{inst1.ID}) })
	if !strings.Contains(showEnabled, "Autostart: on") {
		t.Fatalf("expected 'Autostart: on' in session show:\n%s", showEnabled)
	}
	showEnabledJSON := captureStdout(t, func() { handleSessionShow(profile, []string{inst1.ID, "--json"}) })
	var showResp map[string]interface{}
	if err := json.Unmarshal([]byte(showEnabledJSON), &showResp); err != nil {
		t.Fatalf("unmarshal session show --json (%q): %v", showEnabledJSON, err)
	}
	if showResp["autostart"] != true {
		t.Fatalf("expected autostart=true in session show --json, got %+v", showResp["autostart"])
	}
	showDisabledJSON := captureStdout(t, func() { handleSessionShow(profile, []string{inst2.ID, "--json"}) })
	var showOffResp map[string]interface{}
	if err := json.Unmarshal([]byte(showDisabledJSON), &showOffResp); err != nil {
		t.Fatalf("unmarshal disabled session show --json: %v", err)
	}
	if _, present := showOffResp["autostart"]; present {
		t.Fatalf("expected autostart omitted for disabled session in session show --json, got %+v", showOffResp["autostart"])
	}

	// Disable alpha-desk and verify visibility clears again.
	disableOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"disable", "alpha-desk", "--json"})
	})
	var disableResp map[string]interface{}
	if err := json.Unmarshal([]byte(disableOut), &disableResp); err != nil {
		t.Fatalf("unmarshal disable json (%q): %v", disableOut, err)
	}
	if disableResp["autostart"] != false || disableResp["was_enabled"] != true {
		t.Fatalf("unexpected disable json: %+v", disableResp)
	}
	listAfterDisable := captureStdout(t, func() { cliList(profile, nil) })
	if strings.Contains(listAfterDisable, "AUTOSTART") {
		t.Fatalf("list table should omit AUTOSTART after disabling all sessions:\n%s", listAfterDisable)
	}
}

func TestHandleAutostartEnableOnStoppedSessionStartsAtNextBoot(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)

	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	defer func() { _ = storage.Close() }()

	inst := session.NewInstance("stopped-desk", tmp)
	inst.Tool = "shell"
	inst.Status = session.StatusStopped
	t.Cleanup(inst.ClearObservedStop)
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	// Before enabling, a stopped session without an observed-stop mark stays off.
	before, err := loadAutostartLocalSessions(profile, nil)
	if err != nil {
		t.Fatalf("loadAutostartLocalSessions before enable: %v", err)
	}
	if !before[inst.ID].DeliberatelyStopped {
		t.Fatalf("expected stopped session before enable to have DeliberatelyStopped=true, got %+v", before[inst.ID])
	}

	// Enabling a stopped session schedules it for the next boot and says so in
	// both text and --json output.
	textOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"enable", "stopped-desk"})
	})
	if !strings.Contains(textOut, "start at the next boot") {
		t.Fatalf("expected text output to say session will start at the next boot, got %q", textOut)
	}

	jsonOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"enable", "stopped-desk", "--json"})
	})
	var resp map[string]interface{}
	if err := json.Unmarshal([]byte(jsonOut), &resp); err != nil {
		t.Fatalf("unmarshal json (%q): %v", jsonOut, err)
	}
	note, _ := resp["note"].(string)
	if !strings.Contains(note, "start at the next boot") {
		t.Fatalf("expected next-boot note in enable JSON response, got %+v", resp)
	}
	if flagVal, _ := resp["start_on_next_boot"].(bool); !flagVal {
		t.Fatalf("expected start_on_next_boot=true in enable JSON response, got %+v", resp)
	}

	afterEnable, err := loadAutostartLocalSessions(profile, nil)
	if err != nil {
		t.Fatalf("loadAutostartLocalSessions after enable: %v", err)
	}
	if afterEnable[inst.ID].DeliberatelyStopped {
		t.Fatalf("expected enable on stopped session to allow next-boot start, got %+v", afterEnable[inst.ID])
	}

	// A deliberate stop after enable keeps the session off again.
	if err := inst.Kill(); err != nil {
		t.Fatalf("Kill after enable: %v", err)
	}
	afterStop, err := loadAutostartLocalSessions(profile, nil)
	if err != nil {
		t.Fatalf("loadAutostartLocalSessions after stop: %v", err)
	}
	if !afterStop[inst.ID].DeliberatelyStopped {
		t.Fatalf("expected stop after enable to keep session off, got %+v", afterStop[inst.ID])
	}
}

func TestLoadAutostartLocalSessionsReconcilesStaleRunning(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)
	past := time.Now().Add(-5 * time.Minute)

	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	enabledInst := session.NewInstance("crashed-enabled", tmp)
	enabledInst.Tool = "shell"
	enabledInst.Status = session.StatusRunning
	enabledInst.CreatedAt = past

	disabledInst := session.NewInstance("crashed-disabled-opencode", tmp)
	disabledInst.Tool = "opencode"
	disabledInst.Status = session.StatusRunning
	disabledInst.CreatedAt = past

	instances := []*session.Instance{enabledInst, disabledInst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		_ = storage.Close()
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.Close()

	// Read-only load (nil enabledIDs) must NOT mutate state.db.
	if _, err := loadAutostartLocalSessions(profile, nil); err != nil {
		t.Fatalf("loadAutostartLocalSessions(nil): %v", err)
	}
	stCheck, loaded, _, err := loadSessionData(profile)
	if err != nil {
		t.Fatalf("loadSessionData: %v", err)
	}
	_ = stCheck.Close()
	for _, inst := range loaded {
		if inst.Status != session.StatusRunning {
			t.Fatalf("read-only load should preserve stored status for %s, got %q", inst.Title, inst.Status)
		}
	}

	// Reconciling load heals only enabled stale running rows.
	store, err := autostartStoreForProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	sessions := map[string]autostart.SessionInfo{
		enabledInst.ID: {ID: enabledInst.ID, Title: enabledInst.Title},
	}
	if _, err := store.Enable(enabledInst.ID, sessions); err != nil {
		t.Fatal(err)
	}
	provider := cliAutostartProvider{profile: profile, store: store}
	if _, err := provider.ListLocalSessions(context.Background()); err != nil {
		t.Fatalf("ListLocalSessions: %v", err)
	}
	stAfter, _, _, err := loadSessionData(profile)
	if err != nil {
		t.Fatalf("loadSessionData after heal: %v", err)
	}
	statuses, err := stAfter.GetDB().ReadAllStatuses()
	_ = stAfter.Close()
	if err != nil {
		t.Fatalf("ReadAllStatuses: %v", err)
	}
	if got := statuses[enabledInst.ID].Status; got != string(session.StatusError) {
		t.Fatalf("expected enabled stale running row healed to StatusError, got %q", got)
	}
	if got := statuses[disabledInst.ID].Status; got != string(session.StatusRunning) {
		t.Fatalf("expected non-enabled session to keep stored status %q, got %q", session.StatusRunning, got)
	}
}

func TestStaleRunningAcrossToolsStaysEligibleAfterListAndRefresh(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)
	past := time.Now().Add(-5 * time.Minute)

	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}

	makeStale := func(title, tool string) *session.Instance {
		inst := session.NewInstance(title, tmp)
		inst.Tool = tool
		inst.Status = session.StatusRunning
		inst.CreatedAt = past
		return inst
	}
	shellInst := makeStale("stale-shell", "shell")
	claudeNoHook := makeStale("stale-claude-no-hook", "claude")
	claudeWaiting := makeStale("stale-claude-waiting", "claude")
	opencodeInst := makeStale("stale-opencode", "opencode")
	disabledOpencode := makeStale("disabled-opencode", "opencode")

	// Write a non-clean-exit waiting hook status file for claudeWaiting so
	// classifyTerminatedPaneFor would return StatusStopped on a dead pane.
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		_ = storage.Close()
		t.Fatalf("mkdir hooks dir: %v", err)
	}
	hookFile := filepath.Join(hooksDir, claudeWaiting.ID+".json")
	hookJSON, _ := json.Marshal(map[string]interface{}{
		"status": "waiting",
		"event":  "Stop",
		"ts":     past.Unix(),
	})
	if err := os.WriteFile(hookFile, hookJSON, 0o600); err != nil {
		_ = storage.Close()
		t.Fatalf("write hook status: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(hookFile) })

	instances := []*session.Instance{shellInst, claudeNoHook, claudeWaiting, opencodeInst, disabledOpencode}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		_ = storage.Close()
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.Close()

	// Enable autostart for the four test sessions only; leave disabledOpencode off.
	store, err := autostartStoreForProfile(profile)
	if err != nil {
		t.Fatalf("autostartStoreForProfile: %v", err)
	}
	allInfo, err := loadAutostartLocalSessions(profile, nil)
	if err != nil {
		t.Fatalf("loadAutostartLocalSessions(nil): %v", err)
	}
	for _, id := range []string{shellInst.ID, claudeNoHook.ID, claudeWaiting.ID, opencodeInst.ID} {
		if _, err := store.Enable(id, allInfo); err != nil {
			t.Fatalf("Enable(%s): %v", id, err)
		}
	}

	provider := cliAutostartProvider{profile: profile, store: store}
	if _, err := provider.ListLocalSessions(context.Background()); err != nil {
		t.Fatalf("ListLocalSessions: %v", err)
	}
	stDB, _, _, err := loadSessionData(profile)
	if err != nil {
		t.Fatalf("loadSessionData: %v", err)
	}
	dbStatuses, err := stDB.GetDB().ReadAllStatuses()
	_ = stDB.Close()
	if err != nil {
		t.Fatalf("ReadAllStatuses: %v", err)
	}
	if got := dbStatuses[disabledOpencode.ID].Status; got != string(session.StatusRunning) {
		t.Fatalf("disabled opencode session should keep stored status %q, got %q", session.StatusRunning, got)
	}
	for _, tc := range []struct {
		name string
		id   string
	}{
		{"shell", shellInst.ID},
		{"claude_no_hook", claudeNoHook.ID},
		{"claude_waiting_hook", claudeWaiting.ID},
		{"opencode", opencodeInst.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dbStatuses[tc.id].Status; got != string(session.StatusError) {
				t.Fatalf("%s: expected persisted DB status=%q, got %q", tc.name, session.StatusError, got)
			}
			info, ok, err := provider.RefreshSession(context.Background(), tc.id)
			if err != nil || !ok {
				t.Fatalf("RefreshSession(%s): ok=%v err=%v", tc.name, ok, err)
			}
			if info.DeliberatelyStopped {
				t.Fatalf("%s: expected DeliberatelyStopped=false after ListLocalSessions+RefreshSession, got %+v", tc.name, info)
			}
			if info.Exists {
				t.Fatalf("%s: expected Exists=false, got %+v", tc.name, info)
			}
		})
	}
}

func TestPersistStaleRunningProbeErrorLeavesRowUntouched(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)
	past := time.Now().Add(-5 * time.Minute)

	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	inst := session.NewInstance("probe-err-desk", tmp)
	inst.Tool = "shell"
	inst.Status = session.StatusRunning
	inst.CreatedAt = past
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		_ = storage.Close()
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.Close()

	store, err := autostartStoreForProfile(profile)
	if err != nil {
		t.Fatalf("autostartStoreForProfile: %v", err)
	}
	allInfo, err := loadAutostartLocalSessions(profile, nil)
	if err != nil {
		t.Fatalf("loadAutostartLocalSessions(nil): %v", err)
	}
	if _, err := store.Enable(inst.ID, allInfo); err != nil {
		t.Fatalf("Enable: %v", err)
	}

	origProbe := autostartProbeSessionFn
	t.Cleanup(func() { autostartProbeSessionFn = origProbe })
	autostartProbeSessionFn = func(*session.Instance) (bool, error) {
		return false, errors.New("tmux has-session probe timed out")
	}

	provider := cliAutostartProvider{profile: profile, store: store}
	if _, err := provider.ListLocalSessions(context.Background()); err == nil {
		t.Fatal("expected ListLocalSessions to fail when tmux probe returns an error")
	}

	// Row must remain untouched in state.db when the probe fails.
	stAfterErr, _, _, err := loadSessionData(profile)
	if err != nil {
		t.Fatalf("loadSessionData after probe err: %v", err)
	}
	statuses, err := stAfterErr.GetDB().ReadAllStatuses()
	_ = stAfterErr.Close()
	if err != nil {
		t.Fatalf("ReadAllStatuses: %v", err)
	}
	if got := statuses[inst.ID].Status; got != string(session.StatusRunning) {
		t.Fatalf("expected row untouched (%q) on probe error, got %q", session.StatusRunning, got)
	}

	// Next pass once the probe succeeds heals the row to StatusError.
	autostartProbeSessionFn = func(*session.Instance) (bool, error) { return false, nil }
	if _, err := provider.ListLocalSessions(context.Background()); err != nil {
		t.Fatalf("ListLocalSessions after probe recovery: %v", err)
	}
	stRecovered, _, _, err := loadSessionData(profile)
	if err != nil {
		t.Fatalf("loadSessionData after recovery: %v", err)
	}
	statuses, err = stRecovered.GetDB().ReadAllStatuses()
	_ = stRecovered.Close()
	if err != nil {
		t.Fatalf("ReadAllStatuses after recovery: %v", err)
	}
	if got := statuses[inst.ID].Status; got != string(session.StatusError) {
		t.Fatalf("expected row healed to %q after probe recovers, got %q", session.StatusError, got)
	}
}

// A restart can leave status, tool and acknowledgment fields unchanged.
func TestAutostartPreservesRunningUpdateDuringProbe(t *testing.T) {
	profile := uniqueAutostartTestProfile(t)
	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storage.Close() }()

	inst := session.NewInstance("running-update", t.TempDir())
	inst.Tool = "shell"
	inst.Status = session.StatusRunning
	inst.CreatedAt = time.Now().Add(-5 * time.Minute)
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		t.Fatal(err)
	}

	store, err := autostartStoreForProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	sessions := map[string]autostart.SessionInfo{
		inst.ID: {ID: inst.ID, Title: inst.Title},
	}
	if _, err := store.Enable(inst.ID, sessions); err != nil {
		t.Fatal(err)
	}
	provider := cliAutostartProvider{profile: profile, store: store}
	selection, err := provider.selection()
	if err != nil {
		t.Fatal(err)
	}

	original := autostartProbeSessionFn
	t.Cleanup(func() { autostartProbeSessionFn = original })
	probed := false
	autostartProbeSessionFn = func(*session.Instance) (bool, error) {
		probed = true
		db := storage.GetDB()
		if err := db.WriteStatus(inst.ID, string(session.StatusStopped), "shell"); err != nil {
			t.Fatal(err)
		}
		if err := db.WriteStatus(inst.ID, string(session.StatusRunning), "shell"); err != nil {
			t.Fatal(err)
		}
		// ReadAllStatuses exposes hook_lag only. A different tool_data
		// change must also invalidate the sampled verdict.
		if err := db.WriteToolDataExtra(inst.ID, "restart_generation", json.RawMessage(`1`)); err != nil {
			t.Fatal(err)
		}
		return false, nil
	}

	inst.Status = session.StatusError
	concurrent, err := persistStaleRunningIfCurrent(storage, instances, selection)
	if err != nil || !concurrent || !probed {
		t.Fatalf("probed=%v concurrent=%v err=%v", probed, concurrent, err)
	}
	statuses, err := storage.GetDB().ReadAllStatuses()
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses[inst.ID]; got.Status != string(session.StatusRunning) || got.Tool != "shell" {
		t.Fatalf("same-tool restart overwritten: %+v", got)
	}

	// A change after the caller's last read must fail the UPDATE itself.
	db := storage.GetDB()
	row, err := db.ReadStatusSnapshot(inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WriteToolDataExtra(inst.ID, "restart_generation", json.RawMessage(`2`)); err != nil {
		t.Fatal(err)
	}
	applied, err := db.WriteStatusIfUnchanged(row, string(session.StatusError))
	if err != nil || applied {
		t.Fatalf("post-read update overwritten: applied=%v err=%v", applied, err)
	}
	row, err = db.ReadStatusSnapshot(inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	applied, err = db.WriteStatusIfUnchanged(row, string(session.StatusError))
	if err != nil || !applied {
		t.Fatalf("unchanged stale row not healed: applied=%v err=%v", applied, err)
	}
}

func TestAutostartForeignServerObservation(t *testing.T) {
	originalForeign := autostartForeignServerFn
	originalExists := autostartExistsFn
	originalProbe := autostartProbeSessionFn
	t.Cleanup(func() {
		autostartForeignServerFn = originalForeign
		autostartExistsFn = originalExists
		autostartProbeSessionFn = originalProbe
	})
	autostartForeignServerFn = func(*session.Instance) bool { return true }
	autostartExistsFn = func(*session.Instance) bool { return false }
	autostartProbeSessionFn = func(*session.Instance) (bool, error) { return false, nil }

	profile := uniqueAutostartTestProfile(t)
	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storage.Close() }()
	inst := session.NewInstance("foreign-server", t.TempDir())
	inst.Tool = "shell"
	inst.Status = session.StatusRunning
	inst.CreatedAt = time.Now().Add(-5 * time.Minute)
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		t.Fatal(err)
	}

	info, stale := instanceToAutostartInfo(inst)
	if !info.ForeignServer || info.Exists || stale {
		t.Fatalf("foreign absence misclassified: info=%+v stale=%v", info, stale)
	}

	store, err := autostartStoreForProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(inst.ID, map[string]autostart.SessionInfo{inst.ID: info}); err != nil {
		t.Fatal(err)
	}
	selection, err := (cliAutostartProvider{profile: profile, store: store}).selection()
	if err != nil {
		t.Fatal(err)
	}
	// The server can become foreign after the initial stale classification.
	inst.Status = session.StatusError
	concurrent, err := persistStaleRunningIfCurrent(storage, instances, selection)
	if err != nil || !concurrent {
		t.Fatalf("foreign probe accepted: concurrent=%v err=%v", concurrent, err)
	}
	rows, err := storage.GetDB().ReadAllStatuses()
	if err != nil || rows[inst.ID].Status != string(session.StatusRunning) {
		t.Fatalf("foreign row changed: rows=%+v err=%v", rows, err)
	}
}

func TestLoadAutostartSessionRejudgesConcurrentChanges(t *testing.T) {
	for _, mode := range []string{"dead", "live", "unstable"} {
		t.Run(mode, func(t *testing.T) {
			profile := uniqueAutostartTestProfile(t)
			storage, err := session.OpenStorage(profile, session.MayCreateProfile)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = storage.Close() }()
			inst := session.NewInstance("refresh-race", t.TempDir())
			inst.Tool = "shell"
			inst.Status = session.StatusRunning
			inst.CreatedAt = time.Now().Add(-5 * time.Minute)
			instances := []*session.Instance{inst}
			if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
				t.Fatal(err)
			}
			store, err := autostartStoreForProfile(profile)
			if err != nil {
				t.Fatal(err)
			}
			sessions := map[string]autostart.SessionInfo{
				inst.ID: {ID: inst.ID, Title: inst.Title},
			}
			if _, err := store.Enable(inst.ID, sessions); err != nil {
				t.Fatal(err)
			}
			provider := cliAutostartProvider{profile: profile, store: store}
			selection, err := provider.selection()
			if err != nil {
				t.Fatal(err)
			}

			originalProbe := autostartProbeSessionFn
			originalExists := autostartExistsFn
			originalForeign := autostartForeignServerFn
			t.Cleanup(func() {
				autostartProbeSessionFn = originalProbe
				autostartExistsFn = originalExists
				autostartForeignServerFn = originalForeign
			})
			probes := 0
			live := false
			autostartExistsFn = func(*session.Instance) bool { return live }
			autostartForeignServerFn = func(*session.Instance) bool { return false }
			autostartProbeSessionFn = func(*session.Instance) (bool, error) {
				probes++
				switch mode {
				case "dead":
					return false, storage.GetDB().WriteStatus(inst.ID, string(session.StatusError), inst.Tool)
				case "live":
					live = true
					return true, nil
				default:
					value := json.RawMessage(fmt.Sprintf("%d", probes))
					return false, storage.GetDB().WriteToolDataExtra(inst.ID, "restart_generation", value)
				}
			}

			info, exists, err := loadAutostartSession(profile, inst.ID, selection)
			if mode == "unstable" {
				if !errors.Is(err, autostart.ErrSessionUnstable) || probes != 3 {
					t.Fatalf("unstable refresh: probes=%d info=%+v err=%v", probes, info, err)
				}
				return
			}
			if err != nil || !exists || info.ID != inst.ID || probes != 1 {
				t.Fatalf("lost session: probes=%d exists=%v info=%+v err=%v", probes, exists, info, err)
			}
			if info.Exists != (mode == "live") || info.DeliberatelyStopped {
				t.Fatalf("incorrect refreshed verdict: %+v", info)
			}
		})
	}
}

func TestPersistStaleRunningPreservesConcurrentStop(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)

	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	defer func() { _ = storage.Close() }()

	inst := session.NewInstance("raced-stop", tmp)
	inst.Tool = "shell"
	inst.Status = session.StatusRunning
	inst.CreatedAt = time.Now().Add(-5 * time.Minute)
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	// Simulate a concurrent `session stop` committing StatusStopped (with no
	// observed-stop mark) after the autostart pass loaded its stale running snapshot.
	applied, err := storage.GetDB().WriteStatusIfCurrent(inst.ID, string(session.StatusRunning), string(session.StatusStopped), inst.Tool)
	if err != nil || !applied {
		t.Fatalf("simulate concurrent stop: applied=%v err=%v", applied, err)
	}

	store, err := autostartStoreForProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	sessions := map[string]autostart.SessionInfo{
		inst.ID: {ID: inst.ID, Title: inst.Title},
	}
	if _, err := store.Enable(inst.ID, sessions); err != nil {
		t.Fatal(err)
	}
	provider := cliAutostartProvider{profile: profile, store: store}
	selection, err := provider.selection()
	if err != nil {
		t.Fatal(err)
	}
	inst.Status = session.StatusError
	concurrent, err := persistStaleRunningIfCurrent(storage, []*session.Instance{inst}, selection)
	if err != nil {
		t.Fatalf("persistStaleRunningIfCurrent: %v", err)
	}
	if !concurrent {
		t.Fatal("expected concurrent=true when DB status changed to stopped")
	}

	// Verify the concurrent StatusStopped survived in state.db and reload sees it.
	info, ok, err := loadAutostartSession(profile, inst.ID, nil)
	if err != nil || !ok {
		t.Fatalf("loadAutostartSession: ok=%v err=%v", ok, err)
	}
	if !info.DeliberatelyStopped {
		t.Fatalf("expected concurrent stop preserved (DeliberatelyStopped=true), got %+v", info)
	}
}

func TestShouldDropClaudeConfigDirPrecedence(t *testing.T) {
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("AGENTDECK_PROFILE", "")
	cfgDir := filepath.Join(cfgHome, "agent-deck")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	cfgPath := filepath.Join(cfgDir, "config.toml")

	// Empty config: non-scratch env is preserved, worker-scratch is dropped.
	if err := os.WriteFile(cfgPath, []byte(""), 0o644); err != nil {
		t.Fatalf("write empty config: %v", err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/custom-claude")
	if shouldDropClaudeConfigDir("demo") {
		t.Fatal("expected shell CLAUDE_CONFIG_DIR preserved when config.toml has no config_dir")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(cfgHome, ".agent-deck", "worker-scratch", "abc"))
	if !shouldDropClaudeConfigDir("demo") {
		t.Fatal("expected worker-scratch CLAUDE_CONFIG_DIR to be dropped")
	}

	// Profile config_dir wins over shell env, while unconfigured sibling profile keeps shell env.
	if err := os.WriteFile(cfgPath, []byte("[profiles.demo.claude]\nconfig_dir = \"~/claude-demo\"\n"), 0o644); err != nil {
		t.Fatalf("write profile config: %v", err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/other")
	if !shouldDropClaudeConfigDir("demo") {
		t.Fatal("expected profile config_dir to drop ambient CLAUDE_CONFIG_DIR")
	}
	if shouldDropClaudeConfigDir("other") {
		t.Fatal("expected unconfigured sibling profile to preserve ambient CLAUDE_CONFIG_DIR")
	}

	// Global [claude].config_dir wins over shell env for every profile.
	if err := os.WriteFile(cfgPath, []byte("[claude]\nconfig_dir = \"~/claude-global\"\n"), 0o644); err != nil {
		t.Fatalf("write global config: %v", err)
	}
	if !shouldDropClaudeConfigDir("other") {
		t.Fatal("expected global [claude].config_dir to drop ambient CLAUDE_CONFIG_DIR")
	}

	// Cross-profile invocation drops ambient CLAUDE_CONFIG_DIR even when config.toml is empty.
	if err := os.WriteFile(cfgPath, []byte(""), 0o644); err != nil {
		t.Fatalf("write empty config: %v", err)
	}
	t.Setenv("AGENTDECK_PROFILE", "work")
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/work-claude")
	if !shouldDropClaudeConfigDir("demo") {
		t.Fatal("expected cross-profile AGENTDECK_PROFILE to drop ambient CLAUDE_CONFIG_DIR")
	}
	if shouldDropClaudeConfigDir("work") {
		t.Fatal("expected same-profile AGENTDECK_PROFILE to preserve ambient CLAUDE_CONFIG_DIR when config is empty")
	}
}

func TestLoadAutostartOlderBinaryStopStaysOffAndObservedEndRecovers(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)

	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	// 1. Session stopped by an older agent-deck binary: state.db says stopped,
	//    no observed-stop marker exists. Must fail closed (stay off at boot).
	olderStop := session.NewInstance("older-binary-stop", tmp)
	olderStop.Tool = "opencode"
	olderStop.Status = session.StatusStopped
	olderStop.CreatedAt = time.Now().Add(-5 * time.Minute)
	t.Cleanup(olderStop.ClearObservedStop)

	// 2. OpenCode session whose pane vanished on reboot and was observed by the
	//    daemon/TUI (StatusStopped + matching current-generation observed-stop).
	observedReboot := session.NewInstance("opencode-daemon-observed", tmp)
	observedReboot.Tool = "opencode"
	observedReboot.Status = session.StatusStopped
	observedReboot.CreatedAt = time.Now().Add(-5 * time.Minute)
	t.Cleanup(observedReboot.ClearObservedStop)
	observedReboot.RecordObservedStop(session.SpawnGeneration(observedReboot.ID))

	// 3. OpenCode session still marked StatusRunning in state.db when autostart
	//    looks first: even though autostart's own UpdateStatus classifies the
	//    gone pane as StatusStopped, the saved pre-check status governs.
	autostartFirst := session.NewInstance("opencode-autostart-first", tmp)
	autostartFirst.Tool = "opencode"
	autostartFirst.Status = session.StatusRunning
	autostartFirst.CreatedAt = time.Now().Add(-5 * time.Minute)
	t.Cleanup(autostartFirst.ClearObservedStop)

	instances := []*session.Instance{olderStop, observedReboot, autostartFirst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		_ = storage.Close()
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.Close()

	sessions, err := loadAutostartLocalSessions(profile, nil)
	if err != nil {
		t.Fatalf("loadAutostartLocalSessions: %v", err)
	}
	if !sessions[olderStop.ID].DeliberatelyStopped {
		t.Fatalf("expected stop made by older binary (no observed-stop mark) to stay off, got %+v", sessions[olderStop.ID])
	}
	if sessions[observedReboot.ID].DeliberatelyStopped {
		t.Fatalf("expected daemon-observed OpenCode end to recover, got %+v", sessions[observedReboot.ID])
	}
	if sessions[autostartFirst.ID].DeliberatelyStopped {
		t.Fatalf("expected OpenCode with saved StatusRunning to recover when autostart looks first, got %+v", sessions[autostartFirst.ID])
	}
}

func TestHandleAutostartRunSkipsAuthHeldSession(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)

	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	inst := session.NewInstance("auth-held-claude", tmp)
	inst.Tool = "claude"
	inst.Status = session.StatusError
	inst.CreatedAt = time.Now().Add(-5 * time.Minute)
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		_ = storage.Close()
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.Close()

	dataDir, err := agentpaths.DataDir()
	if err != nil {
		t.Fatalf("DataDir: %v", err)
	}
	holdDir := filepath.Join(dataDir, "runtime", "auth-hold")
	if err := os.MkdirAll(holdDir, 0o700); err != nil {
		t.Fatalf("mkdir auth-hold: %v", err)
	}
	holdPath := filepath.Join(holdDir, inst.ID+".json")
	t.Cleanup(func() { _ = os.Remove(holdPath) })
	rec := session.AuthHoldRecord{
		InstanceID: inst.ID,
		Tool:       "claude",
		Reason:     session.AuthHoldReasonDeath,
		Evidence:   "API Error: 401",
		Timestamp:  time.Now().Unix(),
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(holdPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	_ = captureStdout(t, func() {
		handleAutostart(profile, []string{"enable", "auth-held-claude", "--json"})
	})

	origBoot := autostartBootIDFunc
	t.Cleanup(func() { autostartBootIDFunc = origBoot })
	autostartBootIDFunc = func() (string, error) { return "boot-auth-hold", nil }

	origCmd := autostartCommandContext
	t.Cleanup(func() { autostartCommandContext = origCmd })
	started := false
	autostartCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		started = true
		return exec.CommandContext(ctx, name, args...)
	}

	out := captureStdout(t, func() {
		handleAutostart(profile, []string{"run", "--once", "--json"})
	})
	if started {
		t.Fatal("expected auth-held session not to invoke session start")
	}
	var resp struct {
		Success  bool                            `json:"success"`
		Profiles map[string]autostart.PassResult `json:"profiles"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("unmarshal run output (%q): %v", out, err)
	}
	got := resp.Profiles[profile]
	if got.AuthHeld != 1 || got.Started != 0 || got.Failed != 0 {
		t.Fatalf("unexpected pass result for auth-held session: %+v", got)
	}
	if len(got.AuthHoldNotes) != 1 || !strings.Contains(got.AuthHoldNotes[0], "/login") {
		t.Fatalf("expected auth hold note naming /login, got %v", got.AuthHoldNotes)
	}
}

func TestPersistStaleRunningRejectsTmuxRouteMismatch(t *testing.T) {
	tmp := t.TempDir()
	profile := uniqueAutostartTestProfile(t)

	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		t.Fatalf("OpenStorage: %v", err)
	}
	defer func() { _ = storage.Close() }()

	inst := session.NewInstance("rebound-session", tmp)
	inst.Tool = "shell"
	inst.Status = session.StatusRunning
	inst.CreatedAt = time.Now().Add(-5 * time.Minute)
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	store, err := autostartStoreForProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(inst.ID, map[string]autostart.SessionInfo{
		inst.ID: {ID: inst.ID, Title: inst.Title},
	}); err != nil {
		t.Fatal(err)
	}
	selection, err := (cliAutostartProvider{profile: profile, store: store}).selection()
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a concurrent tmux rebind changing the persisted tmux_session name
	// after the in-memory Instance was loaded.
	if _, err := storage.GetDB().DB().Exec(`UPDATE instances SET tmux_session = ? WHERE id = ?`, "agentdeck_rebound_new", inst.ID); err != nil {
		t.Fatalf("update tmux_session: %v", err)
	}

	origProbe := autostartProbeSessionFn
	t.Cleanup(func() { autostartProbeSessionFn = origProbe })
	probed := false
	autostartProbeSessionFn = func(*session.Instance) (bool, error) {
		probed = true
		return false, nil
	}

	inst.Status = session.StatusError
	concurrent, err := persistStaleRunningIfCurrent(storage, []*session.Instance{inst}, selection)
	if err != nil {
		t.Fatalf("persistStaleRunningIfCurrent: %v", err)
	}
	if !concurrent {
		t.Fatal("expected concurrent=true when DB tmux_session changed")
	}
	if probed {
		t.Fatal("expected probe to be skipped on tmux route mismatch")
	}
}

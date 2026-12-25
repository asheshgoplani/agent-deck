package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	writeAutostartTable(&buf, rows)
	out := buf.String()
	if !strings.Contains(out, "AUTOSTART") || !strings.Contains(out, "日本語セッション名") {
		t.Fatalf("unexpected table output:\n%s", out)
	}
	if !strings.Contains(out, "...") {
		t.Fatalf("expected long title to be truncated with ellipsis:\n%s", out)
	}
}

func TestParseSessionStartOutcome(t *testing.T) {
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

type stubServiceRunner struct {
	calls [][]string
}

func (s *stubServiceRunner) Run(argv ...string) (string, error) {
	s.calls = append(s.calls, append([]string(nil), argv...))
	if len(argv) >= 4 && argv[0] == "systemctl" && argv[2] == "is-enabled" {
		return "enabled\n", nil
	}
	if len(argv) >= 4 && argv[0] == "systemctl" && argv[2] == "is-active" {
		return "active\n", nil
	}
	if len(argv) >= 2 && argv[0] == "loginctl" && argv[1] == "show-user" {
		return "yes\n", nil
	}
	return "", nil
}

func TestHandleAutostartEnableDisableListAndServiceLifecycle(t *testing.T) {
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

	// Stub host service config, runner, and boot ID so nothing touches the host.
	origRunner := autostartServiceRunner
	origBootID := autostartBootIDFunc
	origCfgFn := autostartServiceCfgFn
	origUninstallCfgFn := autostartUninstallCfgFn
	t.Cleanup(func() {
		autostartServiceRunner = origRunner
		autostartBootIDFunc = origBootID
		autostartServiceCfgFn = origCfgFn
		autostartUninstallCfgFn = origUninstallCfgFn
	})

	runner := &stubServiceRunner{}
	autostartServiceRunner = runner
	autostartBootIDFunc = func() (string, error) { return "test-boot-42", nil }
	makeCfg := func(p string) (autostart.ServiceConfig, error) {
		return autostart.ServiceConfig{
			GOOS:           "linux",
			Exe:            "/usr/local/bin/agent-deck",
			UID:            1000,
			Username:       "testuser",
			Home:           tmp,
			Path:           "/usr/local/bin:/usr/bin:/bin",
			Term:           "xterm-256color",
			SystemdUserDir: filepath.Join(tmp, "systemd-user"),
			Profile:        p,
		}, nil
	}
	autostartServiceCfgFn = makeCfg
	autostartUninstallCfgFn = func() (autostart.ServiceConfig, error) { return makeCfg("") }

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

	// List JSON reports alpha-desk enabled and beta-desk disabled.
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

	// Install dry-run writes nothing to disk and does not include linger unless requested.
	dryOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"install", "--dry-run"})
	})
	if !strings.Contains(dryOut, autostart.SystemdServiceName) || strings.Contains(dryOut, "enable-linger") {
		t.Fatalf("unexpected default dry-run output:\n%s", dryOut)
	}
	if _, err := os.Stat(filepath.Join(tmp, "systemd-user", autostart.SystemdServiceName)); !os.IsNotExist(err) {
		t.Fatalf("dry-run should not write unit file, stat err=%v", err)
	}

	// Install dry-run with --enable-linger shows loginctl enable-linger explicitly.
	dryLingerOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"install", "--enable-linger", "--dry-run"})
	})
	if !strings.Contains(dryLingerOut, "loginctl enable-linger testuser") {
		t.Fatalf("expected enable-linger in --enable-linger --dry-run output:\n%s", dryLingerOut)
	}

	// Real install (against stub runner) writes unit file and status reports enabled.
	_ = captureStdout(t, func() {
		handleAutostart(profile, []string{"install", "--json"})
	})
	statusOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"status", "--json"})
	})
	var statusResp struct {
		Enabled int                     `json:"enabled"`
		Pending int                     `json:"pending"`
		Service autostart.ServiceStatus `json:"service"`
	}
	if err := json.Unmarshal([]byte(statusOut), &statusResp); err != nil {
		t.Fatalf("unmarshal status json (%q): %v", statusOut, err)
	}
	if statusResp.Enabled != 1 || statusResp.Pending != 1 || !statusResp.Service.Installed || !statusResp.Service.Enabled {
		t.Fatalf("unexpected status response: %+v", statusResp)
	}

	// Disable alpha-desk and uninstall service.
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

	_ = captureStdout(t, func() {
		handleAutostart(profile, []string{"uninstall", "--json"})
	})
	if _, err := os.Stat(filepath.Join(tmp, "systemd-user", autostart.SystemdServiceName)); !os.IsNotExist(err) {
		t.Fatalf("expected unit removed on uninstall, stat err=%v", err)
	}
}

func TestHandleAutostartEnableStoppedSessionNotesManualStart(t *testing.T) {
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
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTree(instances)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	out := captureStdout(t, func() {
		handleAutostart(profile, []string{"enable", "stopped-desk", "--json"})
	})
	var resp map[string]interface{}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("unmarshal json (%q): %v", out, err)
	}
	note, _ := resp["note"].(string)
	if !strings.Contains(note, "stopped") || !strings.Contains(note, "manually") {
		t.Fatalf("expected stopped-session note in enable response, got %+v", resp)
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

	// Reconciling load heals ONLY enabled stale running rows; non-enabled rows
	// (e.g., an OpenCode session without autostart) keep their stored status.
	enabledIDs := map[string]struct{}{enabledInst.ID: {}}
	if _, err := loadAutostartLocalSessions(profile, enabledIDs); err != nil {
		t.Fatalf("loadAutostartLocalSessions(enabled): %v", err)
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

	// Simulate a concurrent `session stop` committing StatusStopped after the
	// autostart pass loaded its stale running snapshot.
	applied, err := storage.GetDB().WriteStatusIfCurrent(inst.ID, string(session.StatusRunning), string(session.StatusStopped), inst.Tool)
	if err != nil || !applied {
		t.Fatalf("simulate concurrent stop: applied=%v err=%v", applied, err)
	}

	inst.Status = session.StatusError
	concurrent, err := persistStaleRunningIfCurrent(storage, []*session.Instance{inst})
	if err != nil {
		t.Fatalf("persistStaleRunningIfCurrent: %v", err)
	}
	if !concurrent {
		t.Fatal("expected concurrent=true when DB status changed to stopped")
	}

	// Verify the concurrent StatusStopped survived in state.db and reload sees it.
	info, ok, err := loadAutostartSession(profile, inst.ID, false)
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
}

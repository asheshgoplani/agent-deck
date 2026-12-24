package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/autostart"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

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

type stubServiceRunner struct {
	calls [][]string
}

func (s *stubServiceRunner) Run(argv ...string) (string, error) {
	s.calls = append(s.calls, append([]string(nil), argv...))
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
	profile := "autostart-cli-test"

	// Create an isolated profile with two local sessions and one archived session.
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
	t.Cleanup(func() {
		autostartServiceRunner = origRunner
		autostartBootIDFunc = origBootID
		autostartServiceCfgFn = origCfgFn
	})

	runner := &stubServiceRunner{}
	autostartServiceRunner = runner
	autostartBootIDFunc = func() (string, error) { return "test-boot-42", nil }
	autostartServiceCfgFn = func(p string) (autostart.ServiceConfig, error) {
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

	// Install dry-run writes nothing to disk.
	dryOut := captureStdout(t, func() {
		handleAutostart(profile, []string{"install", "--dry-run"})
	})
	if !strings.Contains(dryOut, autostart.SystemdServiceName) {
		t.Fatalf("dry-run missing service name:\n%s", dryOut)
	}
	if _, err := os.Stat(filepath.Join(tmp, "systemd-user", autostart.SystemdServiceName)); !os.IsNotExist(err) {
		t.Fatalf("dry-run should not write unit file, stat err=%v", err)
	}

	// Real install (against stub runner) writes unit file and status reports active.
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
	if statusResp.Enabled != 1 || statusResp.Pending != 1 || !statusResp.Service.Installed || !statusResp.Service.Active {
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

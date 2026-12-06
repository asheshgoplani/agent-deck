package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// The session layer arms Session.DiagnosticRedactor with the prompt texts of
// the spawn. Every log line Start and RespawnPane write with a working
// directory, an error, launcher output or the respawn command must pass
// through it: those lines reach the debug log, which must never carry a
// prompt.

const diagRedactorSecret = "zebra launch plan"

func diagRedactorSession(t *testing.T, workDir string) *Session {
	t.Helper()
	s := NewSession("test-diagredact-"+randomServerSuffix(t), workDir)
	s.DiagnosticRedactor = func(text string) string {
		return strings.ReplaceAll(text, diagRedactorSecret, "[redacted]")
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-session", "-t", s.Name).Run() })
	return s
}

func diagRedactorCaptureLog(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	logging.Shutdown()
	logging.Init(logging.Config{Debug: true, LogDir: dir, Level: "debug", Format: "json"})
	t.Cleanup(func() { logging.Shutdown(); logging.Init(logging.Config{}) })
	return func() string {
		data, err := os.ReadFile(filepath.Join(dir, "debug.log"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read debug log: %v", err)
		}
		return string(data)
	}
}

// Every launcher tier fails and prints a line that quotes the secret. The
// fallback warnings log that output.
func TestDiagnosticRedactor_SystemdFallbackLogs(t *testing.T) {
	original := execCommand
	execCommand = func(name string, arg ...string) *exec.Cmd {
		if name == "systemd-run" || name == "tmux" {
			return exec.Command("sh", "-c", `printf '%s\n' "$0"; exit 1`, "unit failed near "+diagRedactorSecret)
		}
		return exec.Command(name, arg...)
	}
	t.Cleanup(func() { execCommand = original })
	readLog := diagRedactorCaptureLog(t)

	s := diagRedactorSession(t, "/tmp")
	s.LaunchAs = "service"
	if err := s.Start(""); err == nil {
		t.Fatal("precondition: every tier must fail")
	}
	got := readLog()
	for _, event := range []string{"tmux_systemd_run_fallback", "tmux_systemd_run_scope_fallback_failed"} {
		if !strings.Contains(got, event) {
			t.Fatalf("precondition: %s was not logged:\n%s", event, got)
		}
	}
	if strings.Contains(got, diagRedactorSecret) {
		t.Errorf("a fallback log line carries the secret:\n%s", got)
	}
}

// A working directory that does not exist is refused and logged with the
// requested path.
func TestDiagnosticRedactor_RefusedWorkDirLog(t *testing.T) {
	readLog := diagRedactorCaptureLog(t)
	s := diagRedactorSession(t, filepath.Join(t.TempDir(), diagRedactorSecret))
	if err := s.Start(""); err == nil {
		t.Fatal("precondition: a missing working directory must be refused")
	}
	got := readLog()
	if !strings.Contains(got, "tmux_start_refused_bad_workdir") {
		t.Fatalf("precondition: the refusal was not logged:\n%s", got)
	}
	if strings.Contains(got, diagRedactorSecret) {
		t.Errorf("the refusal log line carries the secret:\n%s", got)
	}
}

// RespawnPane logs the command it hands to tmux and the output tmux returns.
func TestDiagnosticRedactor_RespawnPaneLogs(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skipf("no tmux binary available: %v", err)
	}
	s := diagRedactorSession(t, "/tmp")
	if err := s.Start(""); err != nil {
		t.Fatalf("start: %v", err)
	}
	readLog := diagRedactorCaptureLog(t)
	if err := s.RespawnPane("sleep 30 # " + diagRedactorSecret); err != nil {
		t.Fatalf("respawn: %v", err)
	}
	// RespawnPane hands escalation to a goroutine; let it settle before the
	// log is swapped back.
	time.Sleep(200 * time.Millisecond)
	got := readLog()
	if !strings.Contains(got, "respawn_pane_executing") {
		t.Fatalf("precondition: the respawn was not logged:\n%s", got)
	}
	if strings.Contains(got, diagRedactorSecret) {
		t.Errorf("a respawn log line carries the secret:\n%s", got)
	}
}

// With DiagnosticCommand set, RespawnPane logs it in place of the command it
// hands to tmux: no part of that command reaches the log, whatever the line
// redactor would leave of it.
func TestDiagnosticRedactor_RespawnPaneLogsWithheldCommand(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skipf("no tmux binary available: %v", err)
	}
	const marker = "[command-withheld]"
	s := NewSession("test-diagredact-"+randomServerSuffix(t), "/tmp")
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-session", "-t", s.Name).Run() })
	s.DiagnosticRedactor = func(text string) string { return text }
	s.DiagnosticCommand = marker
	if err := s.Start(""); err != nil {
		t.Fatalf("start: %v", err)
	}
	readLog := diagRedactorCaptureLog(t)
	if err := s.RespawnPane("sleep 30 # login with PASSWORD='hunter2 SECRET'"); err != nil {
		t.Fatalf("respawn: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	got := readLog()
	var found bool
	for _, line := range strings.Split(got, "\n") {
		if !strings.Contains(line, "respawn_pane_executing") {
			continue
		}
		found = true
		if !strings.Contains(line, marker) {
			t.Errorf("respawn_pane_executing does not log the withheld marker:\n%s", line)
		}
	}
	if !found {
		t.Fatalf("precondition: the respawn was not logged:\n%s", got)
	}
	for _, w := range []string{"hunter2", "SECRET", "sleep 30"} {
		if strings.Contains(got, w) {
			t.Errorf("a respawn log line carries %q:\n%s", w, got)
		}
	}
}

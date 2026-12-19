package session

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestFreshResumeLogPath(t *testing.T) {
	requireTmux(t)
	home := isolatedHomeDir(t)
	setupStubClaudeOnPATH(t, home)
	inst := newClaudeInstanceForDispatch(t, home)
	inst.ClaudeSessionID = ""
	// A valid directory name can contain a Unicode line separator.
	path := filepath.Join(home, "one\u2028two")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	inst.ProjectPath = path
	buf := captureSessionLog(t)
	if err := inst.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	lines := resumeLogLines(t, buf)
	if len(lines) != 1 {
		t.Fatalf("got %d resume records, want one", len(lines))
	}
	if got, want := lines[0]["path"], filepath.Join(home, "one�two"); got != want {
		t.Errorf("log path = %q, want %q", got, want)
	}
	if inst.ProjectPath != path {
		t.Errorf("project path changed to %q", inst.ProjectPath)
	}
}

func TestConductorEnvWarningLogFields(t *testing.T) {
	h := &captureAttrsHandler{attrs: map[string]string{}}
	prev := sessionLog
	sessionLog = slog.New(h)
	t.Cleanup(func() { sessionLog = prev })
	inst := &Instance{IsConductor: true, ConductorName: "one\r\ntwo"}
	inst.conductorEnvExports(false, nil)
	if got := h.attrs["conductor"]; got != `one\r\ntwo` {
		t.Errorf("conductor field = %q, want escaped line breaks", got)
	}
}

func TestRestartCommandLogFields(t *testing.T) {
	inst := &Instance{}
	got := inst.spawnCommandLogValue("export MODE=sample && echo one\r\ntwo\u0085three")
	if want := `export MODE=*** && echo one\r\ntwo�three`; got != want {
		t.Errorf("command field = %q, want %q", got, want)
	}
}

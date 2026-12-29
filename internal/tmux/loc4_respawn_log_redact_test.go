package tmux

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLOC4_RespawnPaneLogRedactsEnvValues pins LOC-4 for the tmux layer: the
// respawn_pane_executing debug line records the full respawn argv, which
// carries the session's env prelude. It must keep the variable name and hide
// the value.
func TestLOC4_RespawnPaneLogRedactsEnvValues(t *testing.T) {
	binDir := t.TempDir()
	fakeTmux := filepath.Join(binDir, "tmux")
	// Every tmux call (has-session, list-panes, respawn-pane, …) succeeds
	// instantly, so the test needs no tmux server.
	if err := os.WriteFile(fakeTmux, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake tmux: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	buf := &bytes.Buffer{}
	orig := mcpLog
	mcpLog = slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { mcpLog = orig })

	const secret = "loc4-respawn-SECRET-value"
	s := NewSession("loc4-respawn-redact", t.TempDir())
	t.Cleanup(s.stopEscalation)
	if err := s.RespawnPane("export LOC4_API_KEY='" + secret + "' && exec sleep 300"); err != nil {
		t.Fatalf("RespawnPane: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "respawn_pane_executing") {
		t.Fatalf("respawn_pane_executing line not logged:\n%s", out)
	}
	if strings.Contains(out, secret) {
		t.Errorf("respawn log leaked the env value:\n%s", out)
	}
	if !strings.Contains(out, "LOC4_API_KEY=***") {
		t.Errorf("respawn log should keep the env name as LOC4_API_KEY=***:\n%s", out)
	}
}

// A diagnostic override bypasses command redaction. Its final value must
// still be safe to display after a JSON reader decodes the argv array.
func TestRespawnLogSanitizesDiagnosticCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	buf := &bytes.Buffer{}
	orig := mcpLog
	mcpLog = slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { mcpLog = orig })
	s := NewSession("respawn-diagnostic", dir)
	t.Cleanup(s.stopEscalation)
	s.DiagnosticCommand = "one\r\ntwo"
	if err := s.RespawnPane("echo original"); err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if !strings.Contains(line, "respawn_pane_executing") {
			continue
		}
		var rec struct{ Args []string }
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if len(rec.Args) == 0 || rec.Args[len(rec.Args)-1] != `one\r\ntwo` {
			t.Errorf("diagnostic argv = %q, want escaped line breaks", rec.Args)
		}
		return
	}
	t.Fatal("missing respawn_pane_executing record")
}

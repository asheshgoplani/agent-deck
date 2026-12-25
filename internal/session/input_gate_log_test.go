package session

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// loggedRecord ends logging to dir and returns the first record named msg.
func loggedRecord(t *testing.T, dir, msg string) map[string]any {
	t.Helper()
	logging.Shutdown()
	f, err := os.Open(filepath.Join(dir, "debug.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var rec map[string]any
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec["msg"] == msg {
			return rec
		}
	}
	t.Fatalf("no %s record was logged", msg)
	return nil
}

func logToDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logging.Init(logging.Config{LogDir: dir, Debug: true, Level: "debug"})
	t.Cleanup(logging.Shutdown)
	return dir
}

// The tool of a session is free text (CLI, web API, config.toml). The warning
// about a custom tool without prompt patterns must keep it on one line.
func TestGatedPane_CustomToolWarningKeepsToolOnOneLine(t *testing.T) {
	isolatedHomeDir(t)
	dir := logToDir(t)

	const tool = "gate-log\r\ntest\u2028tool"
	t.Cleanup(func() { customGateWarned.Delete(tool) })
	GatedPane(nil, tool)

	rec := loggedRecord(t, dir, "input_gate_custom_tool_without_prompt_patterns")
	if want := `gate-log\r\ntest` + "\ufffd" + `tool`; rec["tool"] != want {
		t.Errorf("tool = %q, want %q", rec["tool"], want)
	}
}

// The notice about an inherited channel variable names the conductor. A title
// is cleaned when it is set, a row from an older version may not be.
func TestInheritedEnv_NoticeStaysOnOneLogLine(t *testing.T) {
	newLaunchEnvRigOn(t, "bash", "clean", "claude", fromSessionServer("DISCORD_STATE_DIR"))
	dir := logToDir(t)
	inst := NewInstanceWithTool("kid", t.TempDir(), "claude")
	inst.Title = "conductor-one\r\ntwo"
	inst.dropInheritedEnv()

	notice, _ := loggedRecord(t, dir, "inherited_channel_env")["notice"].(string)
	if !strings.Contains(notice, `[conductors.one\r\ntwo.claude.env]`) || strings.ContainsAny(notice, "\r\n") {
		t.Errorf("notice = %q, want the conductor name on one line", notice)
	}
}

package session

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// The tool of a session is free text (CLI, web API, config.toml). The warning
// about a custom tool without prompt patterns must keep it on one line.
func TestGatedPane_CustomToolWarningKeepsToolOnOneLine(t *testing.T) {
	isolatedHomeDir(t)
	dir := t.TempDir()
	logging.Init(logging.Config{LogDir: dir, Debug: true, Level: "debug"})
	t.Cleanup(logging.Shutdown)

	const tool = "gate-log\r\ntest\u2028tool"
	t.Cleanup(func() { customGateWarned.Delete(tool) })
	GatedPane(nil, tool)
	logging.Shutdown()

	f, err := os.Open(filepath.Join(dir, "debug.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var rec map[string]any
		if json.Unmarshal(sc.Bytes(), &rec) != nil || rec["msg"] != "input_gate_custom_tool_without_prompt_patterns" {
			continue
		}
		if want := `gate-log\r\ntest` + "\ufffd" + `tool`; rec["tool"] != want {
			t.Errorf("tool = %q, want %q", rec["tool"], want)
		}
		return
	}
	t.Fatal("no warning was logged")
}

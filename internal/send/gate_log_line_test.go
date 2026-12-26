package send

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// A refused send is one line in the log file, in both formats and whatever the
// tool is called: a name with line breaks starts no line of its own.
func TestARefusedSendIsOneLogLine(t *testing.T) {
	fake := `{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"made_up"}`
	for _, format := range []string{"json", "text"} {
		for _, end := range []string{"\n", "\r\n", "\r", "\u2028"} {
			dir := t.TempDir()
			logging.Init(logging.Config{LogDir: dir, Format: format, Debug: true})
			t.Cleanup(logging.Shutdown)
			pane := &flipPane{flipped: true, menu: "Apply these changes?\n▸ 1. Apply\n  2. Discard\n"}
			if err := Gated(pane, "one"+end+fake+end+"two").SendKeysChunked("hello"); err == nil {
				t.Fatal("typed into an open menu")
			}
			logging.Shutdown()
			raw, err := os.ReadFile(filepath.Join(dir, "debug.log"))
			if err != nil {
				t.Fatal(err)
			}
			log := strings.TrimSuffix(string(raw), "\n")
			if log == "" || strings.ContainsAny(log, "\n\r\u2028") || !strings.Contains(log, "input_gate_refused") || !strings.Contains(log, "made_up") {
				t.Errorf("%s, %q: want one line, got %q", format, end, raw)
			}
			var rec map[string]any
			if format == "json" && (json.Unmarshal([]byte(log), &rec) != nil || rec["msg"] != "input_gate_refused") {
				t.Errorf("%q: not the refusal's record: %q", end, log)
			}
		}
	}
}

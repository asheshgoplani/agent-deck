package send

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// A refused send records the tool name. Gated accepts any name, so one with
// line breaks must stay on one line for whoever reads the decoded record.
func TestInputGate_RefusalLogKeepsToolOnOneLine(t *testing.T) {
	var buf bytes.Buffer
	prev := gateLog
	gateLog = slog.New(slog.NewJSONHandler(&buf, nil))
	t.Cleanup(func() { gateLog = prev })

	pane := &flipPane{
		flipped: true,
		menu:    "Apply these changes?\n▸ 1. Apply\n  2. Discard\n",
	}
	if err := Gated(pane, "one\r\ntwo\u2028three").SendKeysChunked("hello"); err == nil {
		t.Fatal("typed into an open menu")
	}
	var rec map[string]string
	first, _, _ := strings.Cut(buf.String(), "\n")
	if err := json.Unmarshal([]byte(first), &rec); err != nil {
		t.Fatalf("no refusal record in %q: %v", buf.String(), err)
	}
	if want := `one\r\ntwo` + "\ufffd" + `three`; rec["msg"] != "input_gate_refused" || rec["tool"] != want {
		t.Errorf("record = %q, want input_gate_refused with tool %q", rec, want)
	}
}

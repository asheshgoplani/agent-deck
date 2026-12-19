package session

import (
	"strings"
	"testing"
)

const previewSrcLink = "\x1b]8;id=w;https://evil.example/x\x07CLICK\x1b]8;;\x07"

// The fallback text is stored data: PreviewFullSource says it is not pane
// output and no field carries an escape sequence.
func TestPreviewFullFallbackIsStoredAndClean(t *testing.T) {
	inst := NewInstanceWithTool("src", t.TempDir(), "claude")
	rec := SpawnFailureRecord{InstanceID: inst.ID, Tool: "claude " + previewSrcLink,
		Command: "claude " + previewSrcLink, Reason: "x " + previewSrcLink,
		DyingOutput: "out " + previewSrcLink, ElapsedMs: 5}
	if err := writeSpawnFailureRecord(rec); err != nil {
		t.Fatal(err)
	}
	got, fromPane, err := inst.PreviewFullSource()
	if err != nil || fromPane || got == "" {
		t.Fatalf("got=%q fromPane=%v err=%v", got, fromPane, err)
	}
	if strings.Contains(got, "\x1b]") {
		t.Errorf("spawn-failure fallback carries an OSC: %q", got)
	}
	if err := writeAuthHoldRecord(AuthHoldRecord{InstanceID: inst.ID, Reason: AuthHoldReasonDeath, Evidence: "ev " + previewSrcLink}); err != nil {
		t.Fatal(err)
	}
	got, fromPane, _ = inst.PreviewFullSource()
	if fromPane || strings.Contains(got, "\x1b]") || !strings.Contains(got, "authentication required") {
		t.Errorf("auth-hold fallback: fromPane=%v %q", fromPane, got)
	}
}

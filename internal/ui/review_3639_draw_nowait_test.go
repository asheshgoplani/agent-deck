package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Ported from the round-seven review probes.

// The picker shows its source's title when the source is missing from the
// render snapshot and its lock is free: Show captures the source's label
// with the targets', without waiting.
func TestReview3639PickerSourceTitleOutsideSnapshot(t *testing.T) {
	h, origin, _, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	other.SetStatusThreadSafe(session.StatusIdle)
	h.refreshSessionRenderSnapshot([]*session.Instance{other})
	issue3639Select(t, h, origin.ID)
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if got := h.sessionPickerDialog.View(); !strings.Contains(got, `Source: "experiment base"`) {
		t.Errorf("picker without a source snapshot did not show the available source title:\n%s", got)
	}
}

// The local fork preview names an origin missing from the render snapshot
// without waiting on the origin's lock.
func TestReview3639LocalOriginWithoutSnapshotDoesNotWait(t *testing.T) {
	h, origin, fork, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.embeddedLayout = false
	h.refreshSessionRenderSnapshot([]*session.Instance{fork, other})
	issue3639Select(t, h, fork.ID)

	release := origin.HoldLockForTest()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.renderPreviewPane(100, 30)
	}()
	select {
	case <-done:
		release()
	case <-time.After(time.Second):
		release()
		<-done
		t.Error("fork preview waited on its origin's lock when the origin was missing from the snapshot")
	}
}

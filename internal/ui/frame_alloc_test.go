package ui

import (
	"testing"

	"github.com/charmbracelet/x/vt"
)

// TestFrameAllocsReport reports allocations per Home.View() for a plain main
// screen and for the embedded terminal and attached preview with links on
// screen. It measures, it does not gate: the numbers go in the log.
func TestFrameAllocsReport(t *testing.T) {
	if testing.Short() {
		t.Skip("measurement only")
	}
	plain, _, _ := armHomeWithOneSession(t)

	emb, _, _ := armHomeWithOneSession(t)
	emb.embeddedLayout, emb.embeddedMode = true, true
	emb.sessionInput = &SessionInputRouter{}
	rect := emb.embeddedPaneRect()
	emu := vt.NewSafeEmulator(max(rect.Width, 40), max(rect.Height, 5))
	defer emu.Close()
	if _, err := emu.WriteString(frameLinkContent()); err != nil {
		t.Fatal(err)
	}
	emb.embeddedTerminal = &embeddedTerminal{emulator: emu, dirty: make(chan struct{}, 1)}

	prev, inst, _ := armHomeWithOneSession(t)
	prev.embeddedLayout = true
	inst.SetStatusThreadSafe("idle")
	prev.previewCacheMu.Lock()
	prev.previewCache[inst.ID] = frameLinkContent()
	prev.previewCacheMu.Unlock()

	for _, c := range []struct {
		name string
		h    *Home
	}{{"plain main screen", plain}, {"embedded terminal with links", emb}, {"attached preview with links", prev}} {
		_ = c.h.View()
		n := testing.AllocsPerRun(200, func() { _ = c.h.View() })
		t.Logf("allocs/frame %-30s %.0f", c.name, n)
	}
}

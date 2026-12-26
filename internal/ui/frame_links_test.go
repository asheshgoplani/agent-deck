package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// The embedded terminal and the attached-pane preview draw the OSC 8 links
// the agent printed (8c2a7d7d, 12dd4800). Both tag the links the vt
// emulator renders as the deck's own (termtext.TagLinks); the frame filter
// keeps only tagged links, re-emitted from checked parts without the tag, and
// each row closes its own links.

const frameLinkURL = "https://example.invalid/report?line=2"

func frameLinkContent() string {
	return ansi.SetHyperlink(frameLinkURL, "id=r1") + "LINKTEXT" + ansi.SetHyperlink("") +
		" \x1b[38;2;10;20;30mTRUE\x1b[0m 漢字 😀\r\n" +
		ansi.SetHyperlink("file:///tmp/a.go") + "FILELINK" + ansi.SetHyperlink("") + "\r\n"
}

// frameOwnOrLink matches what a frame may hold besides text: the deck's own
// escapes and OSC 8 openers and closers in CleanFrame's form.
var frameOwnOrLink = regexp.MustCompile(`\x1b\[[0-9;:]*m|\x1b\[r|\x1b\[\?7[lh]|\x1b\[K|\x1b\]8;[A-Za-z0-9=:_.-]*;(?:(?:https?|file)://[!-~]+)?\x07`)

// assertFrameLinks checks the frame holds the emulator's links, nothing but
// the deck's own escapes and links, and no link left open at a row's end.
func assertFrameLinks(t *testing.T, frame string) {
	t.Helper()
	for _, want := range []string{
		ansi.SetHyperlink(frameLinkURL, "id=r1") + "LINKTEXT",
		ansi.SetHyperlink("file:///tmp/a.go") + "FILELINK",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("frame lost the link %q", want)
		}
	}
	assertFrameClean(t, "links", frameOwnOrLink.ReplaceAllString(frame, ""))
	for i, row := range strings.Split(frame, "\n") {
		if rowLeavesLinkOpen(row) {
			t.Errorf("row %d leaves a link open: %q", i, row)
		}
	}
}

func TestHomeViewKeepsEmbeddedTerminalLinks(t *testing.T) {
	h, _, _ := armHomeWithOneSession(t)
	h.embeddedLayout = true
	h.embeddedMode = true
	h.sessionInput = &SessionInputRouter{}
	rect := h.embeddedPaneRect()
	emu := vt.NewSafeEmulator(max(rect.Width, 40), max(rect.Height, 5))
	defer emu.Close()
	if _, err := emu.WriteString(frameLinkContent()); err != nil {
		t.Fatal(err)
	}
	h.embeddedTerminal = &embeddedTerminal{emulator: emu, dirty: make(chan struct{}, 1)}
	assertFrameLinks(t, h.View())
}

func TestHomeViewKeepsAttachedPanePreviewLinks(t *testing.T) {
	h, inst, _ := armHomeWithOneSession(t)
	h.embeddedLayout = true
	inst.SetStatusThreadSafe("idle")
	h.previewCacheMu.Lock()
	h.previewCache[inst.ID] = frameLinkContent()
	h.previewCacheMu.Unlock()
	assertFrameLinks(t, h.View())
}

// A row whose fitting cuts off its link closer still ends with the link
// closed, so the link cannot reach into the next row.
func TestClampClosesLinkCutByWidth(t *testing.T) {
	in := "\x1b]8;;https://e.com\x07" + strings.Repeat("x", 40) + "\x1b]8;;\x07\nnext"
	out := clampViewToViewport(in, 10, 2)
	rows := strings.Split(out, "\n")
	if !strings.Contains(rows[0], "\x1b]8;;https://e.com\x07") {
		t.Fatalf("link lost: %q", rows[0])
	}
	for i, row := range rows {
		if rowLeavesLinkOpen(row) {
			t.Fatalf("row %d leaves the link open: %q", i, row)
		}
	}
}

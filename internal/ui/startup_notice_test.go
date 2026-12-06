package ui

import (
	"errors"
	"testing"
)

// A startup notice (the web server's legacy assistant tokens) is shown in the
// footer once, when sessions first load, and does not hide a footer message
// that is already there.
func TestStartupNotice_ShownOnceInFooter(t *testing.T) {
	h := &Home{}
	h.AddStartupNotice("Re-issue this token: 1 assistant token from an older agent-deck")
	h.applyStartupNotice()
	if h.err == nil || h.err.Error() != "Re-issue this token: 1 assistant token from an older agent-deck" {
		t.Fatalf("footer = %v, want the startup notice", h.err)
	}
	h.err = nil
	h.applyStartupNotice()
	if h.err != nil {
		t.Fatalf("startup notice shown twice: %v", h.err)
	}

	busy := &Home{}
	busy.err = errors.New("earlier error")
	busy.AddStartupNotice("notice")
	busy.applyStartupNotice()
	if busy.err.Error() != "earlier error" {
		t.Fatalf("startup notice replaced an existing footer message: %v", busy.err)
	}
	busy.err = nil
	busy.applyStartupNotice()
	if busy.err == nil || busy.err.Error() != "notice" {
		t.Fatalf("queued notice not shown once the footer was free: %v", busy.err)
	}
}

// Two notices (a weak owner token and legacy assistant tokens) share one
// footer line.
func TestStartupNotice_SeveralShareTheFooter(t *testing.T) {
	h := &Home{}
	h.AddStartupNotice("weak token")
	h.AddStartupNotice("legacy tokens")
	h.applyStartupNotice()
	if h.err == nil || h.err.Error() != "weak token | legacy tokens" {
		t.Fatalf("footer = %v, want both notices", h.err)
	}
}

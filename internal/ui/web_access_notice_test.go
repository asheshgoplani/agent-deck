package ui

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// OLD-W-1: the web /?token= link (and the --no-auth warning) has its own
// footer row: it stays until Esc hides it, never shows a cut token, and the
// token never reaches the debug log, whatever else logs footer text.

const webNoticeToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func webLinkNoticeForTest() WebAccessNotice {
	return WebAccessNotice{
		Text:   "Web: open http://127.0.0.1:8420/?token=" + webNoticeToken,
		Secret: webNoticeToken,
		Short:  "Web token: ~/.local/share/agent-deck/web-default-token (quit to see the /?token= link agent-deck web printed)",
	}
}

func captureWebNoticeUILog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := uiLog
	uiLog = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { uiLog = prev })
	return &buf
}

// WT-1: footer text folded into another footer message (noticeError) or any
// later footer error/notice that carries the token is logged redacted, for
// the whole life of the TUI, not only the first startup log line.
func TestWebAccessNotice_TokenNeverLogged(t *testing.T) {
	logged := captureWebNoticeUILog(t)
	h := &Home{}
	h.SetWebAccessNotice(webLinkNoticeForTest())
	h.AddStartupNotice("weak token")
	h.applyStartupNotice()
	h.setError(noticeError(h.err, "setup script failed"))
	h.setError(noticeError(errors.New("Web: open http://127.0.0.1:8420/?token="+webNoticeToken), "fork notice"))
	h.setNotice("copied %s", "http://127.0.0.1:8420/?token="+webNoticeToken)
	h.Update(WebNoticeMsg{Text: "Web: " + webNoticeToken})

	if strings.Contains(logged.String(), webNoticeToken) {
		t.Fatalf("debug log recorded the token: %s", logged.String())
	}
	if !strings.Contains(logged.String(), "?token=<redacted>; fork notice") {
		t.Fatalf("debug log = %s, want the folded message with the token redacted", logged.String())
	}
	if h.err != nil && strings.Contains(h.err.Error(), "weak token") && strings.Contains(h.err.Error(), webNoticeToken) {
		t.Fatal("the link went into the footer error line, where other messages fold into it")
	}
}

func webNoticeView(t *testing.T, h *Home) string {
	t.Helper()
	return ansi.Strip(h.View())
}

// WT-2: the link outlives the 5 s footer auto-dismiss and goes away on Esc.
func TestWebAccessNotice_StaysUntilEsc(t *testing.T) {
	captureWebNoticeUILog(t)
	h := newTestHomeWithItems(200, 40, nil)
	h.SetWebAccessNotice(webLinkNoticeForTest())
	h.AddStartupNotice("weak token")
	h.applyStartupNotice()
	link := "http://127.0.0.1:8420/?token=" + webNoticeToken
	if !strings.Contains(webNoticeView(t, h), link) {
		t.Fatalf("link not on screen:\n%s", webNoticeView(t, h))
	}
	h.errTime = time.Now().Add(-time.Minute)
	h.Update(tickMsg(time.Now()))
	if h.err != nil {
		t.Fatalf("footer error not auto-dismissed: %v", h.err)
	}
	if !strings.Contains(webNoticeView(t, h), link) {
		t.Fatalf("link gone with the 5 s footer auto-dismiss:\n%s", webNoticeView(t, h))
	}
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(webNoticeView(t, h), "?token=") {
		t.Fatalf("link still on screen after Esc:\n%s", webNoticeView(t, h))
	}
}

// WT-2: on a row too narrow for the whole link, the footer says where the
// token is instead of showing a cut token that the server would refuse.
func TestWebAccessNotice_NarrowRowNeverCutsTheToken(t *testing.T) {
	captureWebNoticeUILog(t)
	link := "http://127.0.0.1:8420/?token=" + webNoticeToken
	fullLine := "Web: open " + link
	for _, width := range []int{60, 80, 100, len(fullLine) - 1, len(fullLine), len(fullLine) + 5} {
		h := newTestHomeWithItems(width, 30, nil)
		h.SetWebAccessNotice(webLinkNoticeForTest())
		view := webNoticeView(t, h)
		for i, line := range strings.Split(view, "\n") {
			// A line with any part of the token must hold the whole link.
			if strings.Contains(line, webNoticeToken[:8]) && !strings.Contains(line, link) {
				t.Fatalf("width %d line %d shows a cut token: %q", width, i, line)
			}
		}
		if width < len(fullLine) {
			if strings.Contains(view, webNoticeToken[:8]) {
				t.Fatalf("width %d: link cannot fit, yet part of the token is shown:\n%s", width, view)
			}
			if !strings.Contains(view, "Web token: ~/.local/share/agent-deck/web-default") {
				t.Fatalf("width %d: footer does not say where the token is:\n%s", width, view)
			}
		} else if !strings.Contains(view, link) {
			t.Fatalf("width %d: the whole link fits but is not shown:\n%s", width, view)
		}
	}
	wide := newTestHomeWithItems(200, 30, nil)
	wide.SetWebAccessNotice(webLinkNoticeForTest())
	if !strings.Contains(webNoticeView(t, wide), "http://127.0.0.1:8420/?token="+webNoticeToken) {
		t.Fatalf("wide terminal does not show the whole link:\n%s", webNoticeView(t, wide))
	}
}

// WT-4 (round 1): the --no-auth warning is shown even when another footer
// message is up at first load, and it has the same own row.
func TestWebAccessNotice_NoAuthWarningShownWhenFooterBusy(t *testing.T) {
	captureWebNoticeUILog(t)
	h := newTestHomeWithItems(200, 30, nil)
	h.err = errors.New("earlier error")
	h.errTime = time.Now()
	h.SetWebAccessNotice(WebAccessNotice{Text: "WARNING: web --no-auth: no owner token", Warning: true})
	h.applyStartupNotice()
	view := webNoticeView(t, h)
	if !strings.Contains(view, "WARNING: web --no-auth: no owner token") || !strings.Contains(view, "earlier error") {
		t.Fatalf("want both the earlier footer error and the --no-auth warning:\n%s", view)
	}
}

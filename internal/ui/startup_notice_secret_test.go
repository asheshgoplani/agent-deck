package ui

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// OLD-W-1: the web /?token= link is shown in the TUI footer, but the footer
// text also goes to the debug log, which must never record the token.
func TestStartupNotice_SecretShownNotLogged(t *testing.T) {
	var buf bytes.Buffer
	prev := uiLog
	uiLog = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { uiLog = prev })

	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	h := &Home{}
	h.AddStartupNotice("weak token")
	h.AddSecretStartupNotice("Web: open http://127.0.0.1:8420/?token="+token, token)
	h.applyStartupNotice()
	if h.err == nil || h.err.Error() != "weak token | Web: open http://127.0.0.1:8420/?token="+token {
		t.Fatalf("footer = %v, want both notices with the full link", h.err)
	}
	logged := buf.String()
	if strings.Contains(logged, token) {
		t.Fatalf("debug log recorded the token: %s", logged)
	}
	if !strings.Contains(logged, "?token=<redacted>") {
		t.Fatalf("debug log = %s, want the notice with the token redacted", logged)
	}
}

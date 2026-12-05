package ui

import "testing"

// A web server notice (a failed-auth lock starting) shows in the footer.
func TestWebNoticeMsg_ShownInFooter(t *testing.T) {
	h := &Home{}
	h.Update(WebNoticeMsg{Text: "Web: someone is guessing your web token"})
	if h.err == nil || h.err.Error() != "Web: someone is guessing your web token" {
		t.Fatalf("footer = %v, want the web notice", h.err)
	}
}

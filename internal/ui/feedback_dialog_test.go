package ui

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/feedback"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// fakeGhSender captures calls to Sender.GhCmd / BrowserCmd / ClipboardCmd so tests can
// assert that the TUI confirm flow (#679 follow-up for v1.7.37) never fires a gh post or
// a silent clipboard/browser fallback unless the user explicitly consented with 'y'.
type fakeGhSender struct {
	ghCalls      int
	ghArgs       [][]string
	ghErr        error
	browserCalls int
	clipCalls    int
}

// ghOut answers like gh for feedback.Sender.Post: the Feedback category
// lookup, then createDiscussion.
func (f *fakeGhSender) ghOut(args ...string) ([]byte, error) {
	if err := f.gh(args...); err != nil {
		return nil, err
	}
	if strings.Contains(strings.Join(args, " "), "createDiscussion") {
		return []byte(`{"data":{"createDiscussion":{"discussion":{"url":"https://github.com/asheshgoplani/agent-deck/discussions/3601"}}}}`), nil
	}
	return []byte(`{"data":{"repository":{"id":"R_x","feedback":{"id":"DIC_fb"},"general":{"id":"DIC_gen"}}}}`), nil
}

func (f *fakeGhSender) gh(args ...string) error {
	f.ghCalls++
	// copy to avoid aliasing with caller's slice
	a := make([]string, len(args))
	copy(a, args)
	f.ghArgs = append(f.ghArgs, a)
	return f.ghErr
}
func (f *fakeGhSender) browser(_ string) error { f.browserCalls++; return nil }
func (f *fakeGhSender) clip(_ string) error    { f.clipCalls++; return nil }

func newDialogWithFakeSender(t *testing.T, version string) (*FeedbackDialog, *fakeGhSender) {
	t.Helper()
	fs := &fakeGhSender{}
	sender := &feedback.Sender{
		GhCmd:          fs.gh,
		GhOutput:       fs.ghOut,
		BrowserCmd:     fs.browser,
		ClipboardCmd:   fs.clip,
		IsHeadlessFunc: func() bool { return true },
	}
	d := NewFeedbackDialog()
	d.Show(version, &feedback.State{FeedbackEnabled: true, MaxShows: 3}, sender)
	return d, fs
}

func dialogAtStepConfirm(t *testing.T, version, comment string) (*FeedbackDialog, *fakeGhSender) {
	t.Helper()
	d, fs := newDialogWithFakeSender(t, version)
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if d.step != stepComment {
		t.Fatalf("setup: expected stepComment after rating key, got %d", d.step)
	}
	d.commentInput.SetValue(comment)
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if d.step != stepConfirm {
		t.Fatalf("setup: expected stepConfirm after Enter, got %d", d.step)
	}
	return d, fs
}

// TestFeedbackDialog_InitiallyHidden verifies NewFeedbackDialog() returns a dialog that is not visible.
func TestFeedbackDialog_InitiallyHidden(t *testing.T) {
	d := NewFeedbackDialog()
	if d == nil {
		t.Fatal("NewFeedbackDialog() returned nil")
	}
	if d.IsVisible() {
		t.Error("expected dialog to be hidden initially, but IsVisible() returned true")
	}
}

// TestFeedbackDialog_ShowMakesVisible verifies Show() makes the dialog visible.
func TestFeedbackDialog_ShowMakesVisible(t *testing.T) {
	d := NewFeedbackDialog()
	st := &feedback.State{FeedbackEnabled: true, MaxShows: 3, ShownCount: 1}
	sender := feedback.NewSender()
	d.Show("1.5.1", st, sender)
	if !d.IsVisible() {
		t.Error("expected dialog to be visible after Show(), but IsVisible() returned false")
	}
}

// TestFeedbackDialog_RatingKey_AdvancesToComment verifies pressing '3' at stepRating transitions to stepComment.
func TestFeedbackDialog_RatingKey_AdvancesToComment(t *testing.T) {
	d := NewFeedbackDialog()
	st := &feedback.State{FeedbackEnabled: true, MaxShows: 3, ShownCount: 1}
	sender := feedback.NewSender()
	d.Show("1.5.1", st, sender)

	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if d.step != stepComment {
		t.Errorf("expected step to be stepComment (%d), got %d", stepComment, d.step)
	}
	if d.rating != 3 {
		t.Errorf("expected rating to be 3, got %d", d.rating)
	}
}

// TestFeedbackDialog_AllRatingKeys verifies keys '1'-'5' store the correct integer rating.
func TestFeedbackDialog_AllRatingKeys(t *testing.T) {
	cases := []struct {
		key    rune
		rating int
	}{
		{'1', 1},
		{'2', 2},
		{'3', 3},
		{'4', 4},
		{'5', 5},
	}
	for _, tc := range cases {
		d := NewFeedbackDialog()
		st := &feedback.State{FeedbackEnabled: true, MaxShows: 3, ShownCount: 1}
		sender := feedback.NewSender()
		d.Show("1.5.1", st, sender)

		d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{tc.key}})
		if d.rating != tc.rating {
			t.Errorf("key '%c': expected rating %d, got %d", tc.key, tc.rating, d.rating)
		}
		if d.step != stepComment {
			t.Errorf("key '%c': expected stepComment (%d), got %d", tc.key, stepComment, d.step)
		}
	}
}

// TestFeedbackDialog_OptOutKey verifies pressing 'n' at stepRating hides dialog and records opt-out.
func TestFeedbackDialog_OptOutKey(t *testing.T) {
	d := NewFeedbackDialog()
	st := &feedback.State{FeedbackEnabled: true, MaxShows: 3, ShownCount: 1}
	sender := feedback.NewSender()
	d.Show("1.5.1", st, sender)

	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if d.IsVisible() {
		t.Error("expected dialog to be hidden after opt-out, but IsVisible() returned true")
	}
	if st.FeedbackEnabled {
		t.Error("expected FeedbackEnabled to be false after opt-out, but it is still true")
	}
}

// TestFeedbackDialog_EscAtRating_HidesWithoutOptOut verifies Esc at stepRating hides without opt-out.
func TestFeedbackDialog_EscAtRating_HidesWithoutOptOut(t *testing.T) {
	d := NewFeedbackDialog()
	st := &feedback.State{FeedbackEnabled: true, MaxShows: 3, ShownCount: 1}
	sender := feedback.NewSender()
	d.Show("1.5.1", st, sender)

	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if d.IsVisible() {
		t.Error("expected dialog to be hidden after Esc, but IsVisible() returned true")
	}
	if !st.FeedbackEnabled {
		t.Error("expected FeedbackEnabled to remain true after Esc, but it was set to false")
	}
}

// TestFeedbackDialog_EnterAtComment_TransitionsToConfirm verifies that Enter at stepComment
// no longer posts silently — it must route through the new stepConfirm disclosure (v1.7.37,
// closing the TUI side of the #679 privacy gap).
func TestFeedbackDialog_EnterAtComment_TransitionsToConfirm(t *testing.T) {
	d, fs := newDialogWithFakeSender(t, "1.7.37")
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if d.step != stepComment {
		t.Fatalf("expected stepComment after rating key, got %d", d.step)
	}

	d.commentInput.SetValue("scrollback fix")
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyEnter})

	if d.step != stepConfirm {
		t.Errorf("expected stepConfirm after Enter at stepComment, got %d", d.step)
	}
	if fs.ghCalls != 0 {
		t.Errorf("expected zero gh calls before user confirms, got %d", fs.ghCalls)
	}
	if fs.browserCalls != 0 || fs.clipCalls != 0 {
		t.Errorf("expected no browser/clipboard side-effects before confirm, got browser=%d clip=%d",
			fs.browserCalls, fs.clipCalls)
	}
}

// TestFeedbackDialog_Confirm_N_DismissesWithoutSend verifies pressing 'n' at stepConfirm
// routes to stepDismissed and never touches gh/browser/clipboard.
func TestFeedbackDialog_Confirm_N_DismissesWithoutSend(t *testing.T) {
	d, fs := dialogAtStepConfirm(t, "1.7.37", "hi")
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if d.step != stepDismissed {
		t.Errorf("expected stepDismissed after 'n', got %d", d.step)
	}
	if fs.ghCalls != 0 {
		t.Errorf("expected no gh calls on decline, got %d", fs.ghCalls)
	}
	if fs.browserCalls != 0 || fs.clipCalls != 0 {
		t.Errorf("expected no silent fallback, got browser=%d clip=%d", fs.browserCalls, fs.clipCalls)
	}
}

// TestFeedbackDialog_Confirm_Esc_DismissesWithoutSend verifies Esc at stepConfirm cancels cleanly.
func TestFeedbackDialog_Confirm_Esc_DismissesWithoutSend(t *testing.T) {
	d, fs := dialogAtStepConfirm(t, "1.7.37", "hi")
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if d.step != stepDismissed {
		t.Errorf("expected stepDismissed after Esc, got %d", d.step)
	}
	if fs.ghCalls != 0 {
		t.Errorf("expected no gh calls on Esc, got %d", fs.ghCalls)
	}
}

// TestFeedbackDialog_Confirm_Y_TransitionsToSent verifies 'y' advances to stepSent and
// that executing the returned tea.Cmd's sendCmd hits gh (directly, no fallback).
func TestFeedbackDialog_Confirm_Y_TransitionsToSent(t *testing.T) {
	d, fs := dialogAtStepConfirm(t, "1.7.37", "scrollback fix")
	d, cmd := d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if d.step != stepSent {
		t.Errorf("expected stepSent after 'y', got %d", d.step)
	}
	if cmd == nil {
		t.Fatal("expected non-nil tea.Cmd from y-confirm")
	}
	// Directly exercise the dialog's sendCmd (bypassing tea.Batch plumbing) to confirm
	// it uses GhCmd directly and not the 3-tier fallback.
	msg := d.sendCmd(d.commentInput.Value())()
	if fs.ghCalls == 0 {
		t.Error("expected gh to be called after y-confirm")
	}
	if fs.browserCalls != 0 || fs.clipCalls != 0 {
		t.Errorf("expected NO silent fallback on success path, got browser=%d clip=%d",
			fs.browserCalls, fs.clipCalls)
	}
	sm, ok := msg.(feedbackSentMsg)
	if !ok {
		t.Fatalf("expected feedbackSentMsg, got %T", msg)
	}
	if sm.err != nil {
		t.Errorf("expected nil err on gh success, got %v", sm.err)
	}
	// Feedback threads: the post opens its own discussion and never
	// comments on the shared hub (#600), which mailed every earlier poster.
	all := fmt.Sprint(fs.ghArgs)
	if !strings.Contains(all, "createDiscussion") {
		t.Errorf("expected a createDiscussion call, got %v", fs.ghArgs)
	}
	if strings.Contains(all, feedback.DiscussionNodeID) || strings.Contains(all, "addDiscussionComment") {
		t.Errorf("post must not touch the hub discussion, got %v", fs.ghArgs)
	}
	if sm.result.Category != feedback.FeedbackCategorySlug || sm.result.URL != "https://github.com/asheshgoplani/agent-deck/discussions/3601" {
		t.Errorf("expected the new thread in the result, got %+v", sm.result)
	}
}

// TestFeedbackDialog_OnSent_SuccessShowsThreadAndMailTip verifies the success
// view names the new thread and tells the poster to answer on the page, not
// by e-mail reply (a mailed reply can carry the poster's signature).
func TestFeedbackDialog_OnSent_SuccessShowsThreadAndMailTip(t *testing.T) {
	d, _ := dialogAtStepConfirm(t, "1.16.44", "x")
	d.SetSize(80, 30)
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	d.OnSent(feedbackSentMsg{gen: d.gen, result: feedback.PostResult{URL: "https://github.com/asheshgoplani/agent-deck/discussions/3601", Category: feedback.FeedbackCategorySlug}})
	v := d.View()
	for _, want := range []string{"Posted", "https://github.com/asheshgoplani/agent-deck/discussions/3601", "not by e-mail reply"} {
		if !strings.Contains(v, want) {
			t.Errorf("success view missing %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "#600") {
		t.Errorf("success view must not claim #600 for an own thread:\n%s", v)
	}
}

// TestFeedbackDialog_OnSent_GeneralFallbackNamesGeneral: while the Feedback
// category does not exist the thread opens in General, and a success
// without a usable URL names that category, never the hub.
func TestFeedbackDialog_OnSent_GeneralFallbackNamesGeneral(t *testing.T) {
	d, _ := dialogAtStepConfirm(t, "1.16.44", "x")
	d.SetSize(80, 30)
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	d.OnSent(feedbackSentMsg{gen: d.gen, result: feedback.PostResult{Category: feedback.FallbackCategorySlug}})
	v := d.View()
	if !strings.Contains(v, "the General category") {
		t.Errorf("success view should name the General category:\n%s", v)
	}
	if strings.Contains(v, "#600") {
		t.Errorf("success view must never point at the hub (#600):\n%s", v)
	}
}

// TestFeedbackDialog_CommentStepSaysPublic: while the user types the free
// text, the dialog says it will be public, before the confirm step.
func TestFeedbackDialog_CommentStepSaysPublic(t *testing.T) {
	d, _ := newDialogWithFakeSender(t, "1.16.44")
	d.SetSize(100, 30)
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}})
	if d.step != stepComment {
		t.Fatalf("after '4', expected stepComment, got %v", d.step)
	}
	if v := d.View(); !strings.Contains(v, "Public: anyone on GitHub can read it.") {
		t.Errorf("comment step must say the comment is public:\n%s", v)
	}
}

// TestFeedbackDialog_SendCmd_NoSilentFallback_OnGhError verifies gh errors surface as
// feedbackSentMsg{err:...} and do NOT trigger browser/clipboard fallback (v1.7.37).
func TestFeedbackDialog_SendCmd_NoSilentFallback_OnGhError(t *testing.T) {
	d, fs := dialogAtStepConfirm(t, "1.7.37", "anything")
	fs.ghErr = errors.New("gh: not authenticated")

	msg := d.sendCmd("anything")()

	sm, ok := msg.(feedbackSentMsg)
	if !ok {
		t.Fatalf("expected feedbackSentMsg, got %T", msg)
	}
	if sm.err == nil {
		t.Error("expected gh error to surface, got nil (silent failure would be a regression)")
	}
	if fs.browserCalls != 0 || fs.clipCalls != 0 {
		t.Errorf("expected NO silent fallback on gh error, got browser=%d clip=%d",
			fs.browserCalls, fs.clipCalls)
	}
}

// TestFeedbackDialog_ConfirmView_ContainsDisclosure verifies View() at stepConfirm shows
// the URL, the "PUBLICLY" warning, the authenticated gh login (with @-prefix), and the
// exact body that will be posted.
func TestFeedbackDialog_ConfirmView_ContainsDisclosure(t *testing.T) {
	orig := ghUserLogin
	ghUserLogin = func() string { return "testuser" }
	defer func() { ghUserLogin = orig }()

	d, _ := dialogAtStepConfirm(t, "1.7.37", "scrollback fix")
	v := d.View()

	mustContain := []string{
		"PUBLICLY",
		"a new discussion \"Feedback: v1.7.37 | 3/5 | " + runtime.GOOS + "\"",
		"in the Feedback category of asheshgoplani/agent-deck",
		"(General until that category exists)",
		"everyone who ever left feedback",
		"@testuser",
		"scrollback fix",
		"1.7.37",
	}
	for _, s := range mustContain {
		if !strings.Contains(v, s) {
			t.Errorf("stepConfirm view missing %q\nFull view:\n%s", s, v)
		}
	}
}

// TestFeedbackDialog_ConfirmView_FallsBackWhenGhLoginEmpty verifies the view degrades
// gracefully when gh is unauthenticated or unavailable (no "@<login>" rendered).
func TestFeedbackDialog_ConfirmView_FallsBackWhenGhLoginEmpty(t *testing.T) {
	orig := ghUserLogin
	ghUserLogin = func() string { return "" }
	defer func() { ghUserLogin = orig }()

	d, _ := dialogAtStepConfirm(t, "1.7.37", "bug")
	v := d.View()

	if strings.Contains(v, "@") && !strings.Contains(v, "@asheshgoplani") {
		// Allowed: URL contains "asheshgoplani" but no user-@-handle should render.
		if strings.Contains(v, "As:     @") {
			t.Errorf("expected no @<login> when ghUserLogin empty, got:\n%s", v)
		}
	}
	if !strings.Contains(v, "your GitHub account") {
		t.Errorf("expected generic 'your GitHub account' fallback, got:\n%s", v)
	}
}

// TestFeedbackDialog_OnSent_ErrorRendersInSentView verifies that when gh fails, the
// stepSent view shows an explicit error message instead of the "Sent! Thanks..." text.
func TestFeedbackDialog_OnSent_ErrorRendersInSentView(t *testing.T) {
	d, _ := dialogAtStepConfirm(t, "1.7.37", "x")
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	d.OnSent(feedbackSentMsg{gen: d.gen, err: errors.New("gh api: authentication required")})

	v := d.View()
	lv := strings.ToLower(v)
	if !strings.Contains(lv, "error") {
		t.Errorf("expected 'error' in stepSent view on gh failure, got:\n%s", v)
	}
	if !strings.Contains(lv, "not sent") && !strings.Contains(lv, "not posted") {
		t.Errorf("expected 'not sent'/'not posted' phrasing on gh failure, got:\n%s", v)
	}
	if strings.Contains(lv, "thanks for the feedback") {
		t.Errorf("expected no success text on gh failure, got:\n%s", v)
	}
}

// TestFeedbackDialog_OnSent_SuccessRendersPostedMessage verifies that the success view
// mentions the Discussion number so users know where it landed.
func TestFeedbackDialog_OnSent_SuccessRendersPostedMessage(t *testing.T) {
	d, _ := dialogAtStepConfirm(t, "1.7.37", "x")
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	d.OnSent(feedbackSentMsg{gen: d.gen, err: nil})

	v := d.View()
	if !strings.Contains(v, "Posted") {
		t.Errorf("expected 'Posted' on success view, got:\n%s", v)
	}
	if strings.Contains(v, "#600") {
		t.Errorf("success view must never point at the hub (#600):\n%s", v)
	}
}

// TestFeedbackDialog_ViewNonEmpty verifies View() returns non-empty string when visible, empty when hidden.
func TestFeedbackDialog_ViewNonEmpty(t *testing.T) {
	d := NewFeedbackDialog()
	st := &feedback.State{FeedbackEnabled: true, MaxShows: 3, ShownCount: 1}
	sender := feedback.NewSender()

	// Hidden: should return empty string
	if v := d.View(); v != "" {
		t.Errorf("expected empty View() when hidden, got %q", v)
	}

	// Visible: should return non-empty string
	d.Show("1.5.1", st, sender)
	if v := d.View(); v == "" {
		t.Error("expected non-empty View() when visible, got empty string")
	}
}

// TestFeedbackDialog_OnDemandShortcut verifies that Show() makes the dialog visible
// when called for a previously-rated version (ctrl+e bypasses ShouldShow's
// LastRatedVersion / ShownCount checks).
//
// v1.7.38: the opt-out case used to assert "Show() on FeedbackEnabled=false still
// shows" — that contract is reversed. Show() now no-ops on opted-out state as a
// belt-and-braces guard against a caller forgetting the ShouldShow gate. The ctrl+e
// handler re-enables FeedbackEnabled BEFORE calling Show() (see home.go ctrl+e
// handler + TestV1738_FeedbackDialog_Show_NoOpWhenOptedOut).
func TestFeedbackDialog_OnDemandShortcut(t *testing.T) {
	sender := feedback.NewSender()

	// Case 1: LastRatedVersion matches current version (auto-popup would block this).
	d1 := NewFeedbackDialog()
	st1 := &feedback.State{
		FeedbackEnabled:  true,
		LastRatedVersion: "1.5.1", // already rated this version
		MaxShows:         3,
		ShownCount:       1,
	}
	d1.Show("1.5.1", st1, sender)
	if !d1.IsVisible() {
		t.Error("case 1: expected dialog to be visible after on-demand Show() even though LastRatedVersion matches, but IsVisible() returned false")
	}
}

// dialogAtStepComment returns a dialog that has been rated and is waiting for
// a comment.
func dialogAtStepComment(t *testing.T, version string) (*FeedbackDialog, *fakeGhSender) {
	t.Helper()
	d, fs := newDialogWithFakeSender(t, version)
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if d.step != stepComment {
		t.Fatalf("setup: expected stepComment after rating key, got %d", d.step)
	}
	return d, fs
}

// TestFeedbackDialog_CommentNewlineKeys verifies the comment box takes more
// than one line: Shift+Enter (relayed as shiftEnterMarker), Ctrl+J and
// Alt+Enter insert a line break and stay on stepComment, and plain Enter
// still continues to the confirm step with the whole multi-line comment.
func TestFeedbackDialog_CommentNewlineKeys(t *testing.T) {
	cases := []struct {
		name string
		key  tea.KeyMsg
	}{
		{"shift+enter", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{shiftEnterMarker}}},
		{"ctrl+j", tea.KeyMsg{Type: tea.KeyCtrlJ}},
		{"alt+enter", tea.KeyMsg{Type: tea.KeyEnter, Alt: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := dialogAtStepComment(t, "1.16.44")
			d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("first")})
			d, _ = d.Update(tc.key)
			if d.step != stepComment {
				t.Fatalf("%s should add a line break, but the step moved to %d", tc.name, d.step)
			}
			d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("second")})
			if got, want := d.commentInput.Value(), "first\nsecond"; got != want {
				t.Fatalf("comment after %s = %q, want %q", tc.name, got, want)
			}

			d, _ = d.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if d.step != stepConfirm {
				t.Fatalf("plain Enter should continue to stepConfirm, got %d", d.step)
			}
			if d.pendingComment != "first\nsecond" {
				t.Errorf("pendingComment = %q, want the multi-line comment", d.pendingComment)
			}
			if !strings.HasSuffix(d.pendingBody, "\nfirst\nsecond") {
				t.Errorf("pendingBody = %q, want it to end with the multi-line comment", d.pendingBody)
			}
		})
	}
}

// TestFeedbackDialog_CommentWidthFillsBox verifies the comment box wraps at
// the dialog's inner width (box width minus padding), not at the textarea's
// 40-column default that left the right half of the box empty, and that a
// long comment never widens the box past the terminal.
func TestFeedbackDialog_CommentWidthFillsBox(t *testing.T) {
	cases := []struct {
		name      string
		termWidth int
		showFirst bool
	}{
		{"wide terminal", 200, true},
		{"80 columns", 80, true},
		{"80 columns, size before show", 80, false},
		{"narrow terminal", 50, true},
		{"very narrow terminal", 30, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeGhSender{}
			sender := &feedback.Sender{GhCmd: fs.gh, GhOutput: fs.ghOut, BrowserCmd: fs.browser, ClipboardCmd: fs.clip}
			st := &feedback.State{FeedbackEnabled: true, MaxShows: 3}
			d := NewFeedbackDialog()
			if tc.showFirst {
				d.Show("1.16.44", st, sender)
				d.SetSize(tc.termWidth, 40)
			} else {
				d.SetSize(tc.termWidth, 40)
				d.Show("1.16.44", st, sender)
			}
			d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})

			boxWidth := fitDialogWidth(scaledDialogWidth(80, dialogMaxWidth, tc.termWidth), 40, tc.termWidth)
			want := boxWidth - 4 // Padding(1, 2): two cells each side
			if got := d.commentInput.Width(); got != want {
				t.Errorf("comment width = %d, want %d (inner width of a %d-wide box)", got, want, boxWidth)
			}

			d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(strings.Repeat("word ", 60))})
			for _, line := range strings.Split(strings.TrimRight(d.View(), "\n"), "\n") {
				if w := lipgloss.Width(line); w > tc.termWidth {
					t.Fatalf("view line is %d cells wide on a %d-column terminal:\n%s", w, tc.termWidth, line)
				}
				if w := lipgloss.Width(strings.TrimLeft(line, " ")); w > boxWidth+dialogBorderWidth {
					t.Fatalf("box line is %d cells wide, want at most %d:\n%s", w, boxWidth+dialogBorderWidth, line)
				}
			}
		})
	}
}

// TestFeedbackDialog_FailedSendKeepsComment verifies a comment whose gh post
// failed is not lost: the error view says so, and reopening the dialog
// (ctrl+e) puts the same text back in the comment box. A successful post
// clears it.
func TestFeedbackDialog_FailedSendKeepsComment(t *testing.T) {
	cases := []struct {
		name     string
		ghErr    error
		wantKept bool
	}{
		{"gh fails", errors.New("gh: not authenticated"), true},
		{"gh succeeds", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const comment = "line one\nline two"
			d, fs := dialogAtStepConfirm(t, "1.16.44", comment)
			fs.ghErr = tc.ghErr
			d, cmd := d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
			if cmd == nil {
				t.Fatal("expected a send command after y")
			}
			msg, ok := d.sendCmd(d.pendingComment)().(feedbackSentMsg)
			if !ok {
				t.Fatal("sendCmd did not return a feedbackSentMsg")
			}
			d.OnSent(msg)
			if tc.wantKept && !strings.Contains(strings.ToLower(d.View()), "kept") {
				t.Errorf("error view should say the comment was kept, got:\n%s", d.View())
			}
			d.Hide() // the auto-dismiss timer

			d.Show("1.16.44", &feedback.State{FeedbackEnabled: true, MaxShows: 3}, d.sender)
			if d.commentInput.Value() != "" {
				t.Errorf("rating step should not show a comment yet, got %q", d.commentInput.Value())
			}
			d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
			got := d.commentInput.Value()
			if tc.wantKept && got != comment {
				t.Errorf("comment after reopening = %q, want the unsent %q", got, comment)
			}
			if !tc.wantKept && got != "" {
				t.Errorf("comment after a successful post = %q, want empty", got)
			}
		})
	}
}

// TestFeedbackDialog_ConfirmView_FitsEightyColumns verifies the longer
// feedback-thread disclosure (title, category, notify line) and the success
// view stay inside an 80-column terminal without wrapping the Where lines.
func TestFeedbackDialog_ConfirmView_FitsEightyColumns(t *testing.T) {
	d, _ := dialogAtStepConfirm(t, "1.17.0-rc1+dirty", "x")
	d.SetSize(80, 40)
	views := map[string]string{"confirm": d.View()}
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	d.OnSent(feedbackSentMsg{gen: d.gen, result: feedback.PostResult{URL: "https://github.com/asheshgoplani/agent-deck/discussions/123456", Category: feedback.FeedbackCategorySlug}})
	views["sent"] = d.View()
	for name, v := range views {
		for _, line := range strings.Split(v, "\n") {
			if w := lipgloss.Width(line); w > 80 {
				t.Errorf("%s view line is %d cells wide:\n%s", name, w, line)
			}
		}
	}
	if !strings.Contains(views["confirm"], "in the Feedback category of asheshgoplani/agent-deck") {
		t.Errorf("Where line wrapped or missing:\n%s", views["confirm"])
	}
}

package ui

// Slow gh in the feedback dialog. The E2E run against the GitHub API
// (feedback-e2e-20261211, PR 3493 @0b86ef42) showed the dialog closing 2s
// after y, while gh was still running: a failure never showed "Not sent"
// and a success never showed its link. These tests run the dialog's real
// tea.Cmds (send and the close timer) in real time against a slow fake gh
// and feed the messages to Home in the order they arrive, as Bubble Tea does.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/feedback"
)

// slowGh answers like gh after a delay per call; failAll makes every call
// fail. calls counts gh calls.
type slowGh struct {
	mu      sync.Mutex
	delay   time.Duration
	failAll bool
	calls   int
}

func (g *slowGh) out(args ...string) ([]byte, error) {
	g.mu.Lock()
	g.calls++
	g.mu.Unlock()
	time.Sleep(g.delay)
	if g.failAll {
		return nil, errors.New("exit status 1: dial tcp: i/o timeout")
	}
	q := strings.Join(args, " ")
	if strings.Contains(q, "createDiscussion") {
		return []byte(`{"data":{"createDiscussion":{"discussion":{"url":"https://github.com/asheshgoplani/agent-deck/discussions/3601"}}}}`), nil
	}
	// The Feedback category does not exist yet (as on the real repository
	// today), so the post goes to General.
	return []byte(`{"data":{"repository":{"id":"R_x","feedback":null,"general":{"id":"DIC_gen"}}},"errors":[{"type":"NOT_FOUND","path":["repository","feedback"]}]}`), errors.New("exit status 1")
}

func (g *slowGh) n() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func slowHome(t *testing.T, sender *feedback.Sender) *Home {
	t.Helper()
	h := newTestHomeWithItems(120, 40, nil)
	d := NewFeedbackDialog()
	d.Show("1.16.44", &feedback.State{FeedbackEnabled: true, MaxShows: 3}, sender)
	h.feedbackDialog = d
	return h
}

// drive runs cmd (and every cmd Home returns while handling its results)
// concurrently, feeding each message to h in arrival order. after is
// called with each message once h has handled it. It returns when no cmd
// is left or the deadline passes.
func drive(t *testing.T, h *Home, cmd tea.Cmd, deadline time.Duration, after func(tea.Msg)) {
	t.Helper()
	msgs := make(chan tea.Msg, 16)
	pending := 0
	var start func(c tea.Cmd)
	start = func(c tea.Cmd) {
		if c == nil {
			return
		}
		pending++
		go func() { msgs <- c() }()
	}
	start(cmd)
	stop := time.After(deadline)
	for pending > 0 {
		select {
		case m := <-msgs:
			pending--
			if b, ok := m.(tea.BatchMsg); ok {
				for _, c := range b {
					start(c)
				}
				continue
			}
			if m == nil {
				continue
			}
			_, next := h.Update(m)
			if after != nil {
				after(m)
			}
			start(next)
		case <-stop:
			return
		}
	}
}

// typeAndConfirm rates 2, types comment and presses Enter then y; it
// returns the cmd y produced.
func typeAndConfirm(t *testing.T, h *Home, comment string) tea.Cmd {
	t.Helper()
	old := ghUserLogin
	ghUserLogin = func() string { return "octocat" }
	t.Cleanup(func() { ghUserLogin = old })
	d := h.feedbackDialog
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	d.commentInput.SetValue(comment)
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyEnter})
	d, cmd := d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	h.feedbackDialog = d
	if d.step != stepSent {
		t.Fatalf("setup: expected stepSent after y, got %d", d.step)
	}
	return cmd
}

// A gh that fails after 3 seconds: the dialog stays up showing "Posting"
// until then, then shows one "Not sent" line (and that the text is kept),
// and only then closes.
func TestFeedbackSlowPost_FailureAfter3sStillShowsNotSent(t *testing.T) {
	g := &slowGh{delay: 3 * time.Second, failAll: true}
	h := slowHome(t, &feedback.Sender{GhOutput: g.out})
	cmd := typeAndConfirm(t, h, "slow network text")

	sawNotSent := false
	drive(t, h, cmd, 10*time.Second, func(m tea.Msg) {
		switch m.(type) {
		case feedbackDismissMsg:
			if !sawNotSent {
				t.Errorf("dialog closed before the post finished (gh calls so far: %d)", g.n())
			}
		case feedbackSentMsg:
			v := h.feedbackDialog.View()
			if !h.feedbackDialog.IsVisible() || !strings.Contains(v, "Not sent") {
				t.Errorf("the failed post must show Not sent; visible=%v view:\n%s", h.feedbackDialog.IsVisible(), v)
			}
			if strings.Count(v, "Not sent") != 1 || !strings.Contains(strings.ToLower(v), "kept") {
				t.Errorf("want exactly one Not sent line and that the text is kept, got:\n%s", v)
			}
			sawNotSent = true
		}
	})
	if !sawNotSent {
		t.Fatal("the send never finished")
	}
	if h.feedbackDialog.IsVisible() {
		t.Error("the dialog should close after showing the result")
	}
	if g.n() != 1 {
		t.Errorf("a failed lookup must not be retried or followed by a post, got %d gh calls", g.n())
	}
	// The text is kept for ctrl+e.
	h.feedbackDialog.Show("1.16.44", &feedback.State{FeedbackEnabled: true, MaxShows: 3}, h.feedbackDialog.sender)
	d, _ := h.feedbackDialog.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if got := d.commentInput.Value(); got != "slow network text" {
		t.Errorf("comment after reopening = %q, want the unsent text", got)
	}
}

// A gh that takes 0.8s per call and succeeds: the link is shown.
func TestFeedbackSlowPost_SuccessAt800msPerCallShowsLink(t *testing.T) {
	g := &slowGh{delay: 800 * time.Millisecond}
	h := slowHome(t, &feedback.Sender{GhOutput: g.out})
	cmd := typeAndConfirm(t, h, "slow but ok")

	sawLink := false
	drive(t, h, cmd, 10*time.Second, func(m tea.Msg) {
		switch m.(type) {
		case feedbackDismissMsg:
			if !sawLink {
				t.Errorf("dialog closed before the post finished (gh calls so far: %d)", g.n())
			}
		case feedbackSentMsg:
			v := h.feedbackDialog.View()
			if !h.feedbackDialog.IsVisible() || !strings.Contains(v, "discussions/3601") || !strings.Contains(v, "Posted") {
				t.Errorf("the post must show its link; visible=%v view:\n%s", h.feedbackDialog.IsVisible(), v)
			}
			sawLink = true
		}
	})
	if !sawLink {
		t.Fatal("the send never finished")
	}
	if g.n() != 2 {
		t.Errorf("want one lookup and one create, got %d gh calls", g.n())
	}
}

// A gh that never answers: at the cap the dialog says "Not sent (timed
// out)", keeps the text and closes; the hanging gh gets the cancelled
// context.
func TestFeedbackSlowPost_HardCapTimesOut(t *testing.T) {
	old := feedbackPostTimeout
	feedbackPostTimeout = 300 * time.Millisecond
	t.Cleanup(func() { feedbackPostTimeout = old })

	ctxDone := make(chan struct{}, 1)
	sender := &feedback.Sender{
		GhOutputContext: func(ctx context.Context, args ...string) ([]byte, error) {
			<-ctx.Done()
			ctxDone <- struct{}{}
			return nil, ctx.Err()
		},
	}
	h := slowHome(t, sender)
	cmd := typeAndConfirm(t, h, "never answered")

	sawTimeout := false
	drive(t, h, cmd, 5*time.Second, func(m tea.Msg) {
		if _, ok := m.(feedbackSentMsg); ok {
			v := h.feedbackDialog.View()
			if !h.feedbackDialog.IsVisible() || !strings.Contains(v, "Not sent (timed out)") {
				t.Errorf("want Not sent (timed out); visible=%v view:\n%s", h.feedbackDialog.IsVisible(), v)
			}
			sawTimeout = true
		}
	})
	if !sawTimeout {
		t.Fatal("the cap never fired")
	}
	select {
	case <-ctxDone:
	case <-time.After(time.Second):
		t.Error("the hanging gh was not given the cancelled context")
	}
	if h.feedbackDialog.unsentComment != "never answered" {
		t.Errorf("the text must be kept after a timeout, got %q", h.feedbackDialog.unsentComment)
	}
}

// Esc while the post is in flight closes the dialog at once and keeps the
// text. With a runner that cannot be interrupted: Esc during the lookup
// stops the post before the create (text kept); Esc during the create lets
// it land, and its success clears the text (it was sent). A failure that
// lands afterwards keeps it.
func TestFeedbackSlowPost_EscWhilePostingKeepsText(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fail     bool
		escAfter time.Duration // gh takes 300ms per call
		wantKept bool
		wantGh   int
	}{
		{"esc during lookup, post stops", false, 100 * time.Millisecond, true, 1},
		{"esc during create, post lands", false, 450 * time.Millisecond, false, 2},
		{"esc during lookup, gh fails", true, 100 * time.Millisecond, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &slowGh{delay: 300 * time.Millisecond, failAll: tc.fail}
			h := slowHome(t, &feedback.Sender{GhOutput: g.out})
			cmd := typeAndConfirm(t, h, "esc text")
			result := make(chan tea.Msg, 1)
			go func() { result <- cmd() }()
			time.Sleep(tc.escAfter)

			d, _ := h.feedbackDialog.Update(tea.KeyMsg{Type: tea.KeyEsc})
			h.feedbackDialog = d
			if d.IsVisible() {
				t.Fatal("Esc while posting must close the dialog")
			}
			if d.unsentComment != "esc text" {
				t.Fatalf("Esc while posting must keep the text, got %q", d.unsentComment)
			}
			select {
			case m := <-result:
				h.Update(m)
			case <-time.After(5 * time.Second):
				t.Fatal("the post never returned")
			}
			if h.feedbackDialog.IsVisible() {
				t.Error("a late result must not reopen the dialog")
			}
			kept := h.feedbackDialog.unsentComment == "esc text"
			if kept != tc.wantKept {
				t.Errorf("text kept=%v after the late result, want %v", kept, tc.wantKept)
			}
			if g.n() != tc.wantGh {
				t.Errorf("gh calls = %d, want %d", g.n(), tc.wantGh)
			}
		})
	}
}

// A result or close timer from an earlier post must not touch a dialog the
// user reopened since.
func TestFeedbackSlowPost_StaleMessagesIgnoredAfterReopen(t *testing.T) {
	g := &slowGh{delay: 200 * time.Millisecond, failAll: true}
	h := slowHome(t, &feedback.Sender{GhOutput: g.out})
	cmd := typeAndConfirm(t, h, "first")
	d, _ := h.feedbackDialog.Update(tea.KeyMsg{Type: tea.KeyEsc})
	h.feedbackDialog = d
	d.Show("1.16.44", &feedback.State{FeedbackEnabled: true, MaxShows: 3}, d.sender)
	drive(t, h, cmd, 5*time.Second, nil)
	if !h.feedbackDialog.IsVisible() || h.feedbackDialog.step != stepRating {
		t.Fatalf("the reopened dialog must stay at the rating step, visible=%v step=%d", h.feedbackDialog.IsVisible(), h.feedbackDialog.step)
	}
	if h.feedbackDialog.unsentComment != "first" {
		t.Errorf("the earlier failed text must still be kept, got %q", h.feedbackDialog.unsentComment)
	}
}

// The cap hitting the create call: the discussion may exist, so the dialog
// must not say "Not sent"; it says it may have been sent and where to look.
func TestFeedbackSlowPost_TimeoutDuringCreateSaysMayHaveBeenSent(t *testing.T) {
	old := feedbackPostTimeout
	feedbackPostTimeout = 300 * time.Millisecond
	t.Cleanup(func() { feedbackPostTimeout = old })
	sender := &feedback.Sender{
		GhOutputContext: func(ctx context.Context, args ...string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " "), "createDiscussion") {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []byte(`{"data":{"repository":{"id":"R_x","feedback":{"id":"DIC_fb"},"general":{"id":"DIC_gen"}}}}`), nil
		},
	}
	h := slowHome(t, sender)
	cmd := typeAndConfirm(t, h, "maybe sent")
	saw := false
	drive(t, h, cmd, 5*time.Second, func(m tea.Msg) {
		if _, ok := m.(feedbackSentMsg); ok {
			v := h.feedbackDialog.View()
			if !strings.Contains(v, "may have been sent") || strings.Contains(v, "Not sent") {
				t.Errorf("a create stopped by the cap must say it may have been sent, not Not sent:\n%s", v)
			}
			saw = true
		}
	})
	if !saw {
		t.Fatal("the cap never fired")
	}
}

// Esc while posting stops the post: the running gh gets the cancelled
// context at once, and the text is kept.
func TestFeedbackSlowPost_EscCancelsThePost(t *testing.T) {
	started := make(chan struct{}, 1)
	cancelled := make(chan struct{}, 1)
	sender := &feedback.Sender{
		GhOutputContext: func(ctx context.Context, args ...string) ([]byte, error) {
			started <- struct{}{}
			<-ctx.Done()
			cancelled <- struct{}{}
			return nil, ctx.Err()
		},
	}
	h := slowHome(t, sender)
	cmd := typeAndConfirm(t, h, "stop me")
	result := make(chan tea.Msg, 1)
	go func() { result <- cmd() }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the post never started")
	}
	d, _ := h.feedbackDialog.Update(tea.KeyMsg{Type: tea.KeyEsc})
	h.feedbackDialog = d
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("Esc while posting did not cancel the running gh")
	}
	m := (<-result).(feedbackSentMsg)
	if !errors.Is(m.err, errFeedbackPostCancelled) {
		t.Errorf("a post stopped by Esc before the create must report cancelled, got %v", m.err)
	}
	h.Update(m)
	if h.feedbackDialog.IsVisible() || h.feedbackDialog.unsentComment != "stop me" {
		t.Errorf("after Esc: visible=%v kept=%q", h.feedbackDialog.IsVisible(), h.feedbackDialog.unsentComment)
	}
}

// A close timer from an earlier opening (here: the decline at the confirm
// step) must not close the dialog the user reopened since.
func TestFeedbackSlowPost_StaleCloseTimerIgnored(t *testing.T) {
	h := newTestHomeWithItems(120, 40, nil)
	d, _ := dialogAtStepConfirm(t, "1.16.44", "x")
	h.feedbackDialog = d
	d, timer := d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if timer == nil {
		t.Fatal("decline must start the close timer")
	}
	d.Show("1.16.44", &feedback.State{FeedbackEnabled: true, MaxShows: 3}, d.sender)
	h.Update(timer()) // fires after 2s
	if !h.feedbackDialog.IsVisible() {
		t.Error("a close timer from before the reopen closed the reopened dialog")
	}
}

// A result from an earlier opening must not replace what a newer post in
// flight shows.
func TestFeedbackSlowPost_StaleResultDoesNotReplaceNewPost(t *testing.T) {
	g := &slowGh{delay: 3 * time.Second}
	h := slowHome(t, &feedback.Sender{GhOutput: g.out})
	_ = typeAndConfirm(t, h, "second post")
	h.Update(feedbackSentMsg{err: errors.New("exit status 1"), comment: "first post", gen: h.feedbackDialog.gen - 1})
	v := h.feedbackDialog.View()
	if !strings.Contains(v, "Posting via gh") || strings.Contains(v, "Not sent") {
		t.Errorf("a stale result replaced the post in flight:\n%s", v)
	}
}

// A stale failure does not overwrite a newer kept text.
func TestFeedbackSlowPost_StaleFailureKeepsNewerText(t *testing.T) {
	d, _ := newDialogWithFakeSender(t, "1.16.44")
	d.unsentComment = "newer"
	d.OnSent(feedbackSentMsg{err: errors.New("exit status 1"), comment: "older", gen: d.gen - 1})
	if d.unsentComment != "newer" {
		t.Errorf("kept text = %q, want the newer text", d.unsentComment)
	}
}

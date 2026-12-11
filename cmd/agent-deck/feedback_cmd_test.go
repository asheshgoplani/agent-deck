package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/feedback"
)

// feedbackMocks wraps a *feedback.Sender plus counters so the test
// matrix for issue #679 can assert (a) whether GhCmd was called,
// (b) that clipboard/browser fallbacks are NEVER called from the CLI,
// and (c) the final error / stdout.
type feedbackMocks struct {
	sender      *feedback.Sender
	ghCalled    bool
	ghFailErr   error
	clipCalled  bool
	browserCall bool
	lastGhArgs  []string
	ghCalls     [][]string
	// categoryMissing makes the Feedback category lookup answer
	// NOT_FOUND, as before the owner creates the category. General
	// still resolves.
	categoryMissing bool
}

func newFeedbackMocks() *feedbackMocks {
	m := &feedbackMocks{}
	m.sender = &feedback.Sender{
		GhCmd: func(args ...string) error {
			m.ghCalled = true
			m.lastGhArgs = append([]string(nil), args...)
			return m.ghFailErr
		},
		GhOutput: func(args ...string) ([]byte, error) {
			m.ghCalled = true
			m.lastGhArgs = append([]string(nil), args...)
			m.ghCalls = append(m.ghCalls, m.lastGhArgs)
			if m.ghFailErr != nil {
				return nil, m.ghFailErr
			}
			q := strings.Join(args, " ")
			switch {
			case strings.Contains(q, "createDiscussion"):
				return []byte(`{"data":{"createDiscussion":{"discussion":{"url":"https://github.com/asheshgoplani/agent-deck/discussions/3601"}}}}`), nil
			case strings.Contains(q, "addDiscussionComment"):
				return []byte(`{"data":{"addDiscussionComment":{"comment":{"url":"https://github.com/asheshgoplani/agent-deck/discussions/600#discussioncomment-9"}}}}`), nil
			case m.categoryMissing && strings.Contains(q, "discussionCategory"):
				return []byte(`{"data":{"repository":{"id":"R_x","feedback":null,"general":{"id":"DIC_gen"}}},"errors":[{"type":"NOT_FOUND","path":["repository","feedback"]}]}`), errors.New("exit status 1")
			default:
				return []byte(`{"data":{"repository":{"id":"R_x","feedback":{"id":"DIC_fb"},"general":{"id":"DIC_gen"}}}}`), nil
			}
		},
		BrowserCmd: func(url string) error {
			m.browserCall = true
			return nil
		},
		ClipboardCmd: func(text string) error {
			m.clipCalled = true
			return nil
		},
		IsHeadlessFunc: func() bool { return true },
	}
	return m
}

// pipeInput writes the given lines (joined with \n) to an os.Pipe and
// returns the read end. The caller installs it as os.Stdin.
func pipeInput(t *testing.T, lines ...string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() failed: %v", err)
	}
	go func() {
		defer w.Close()
		for _, line := range lines {
			fmt.Fprintln(w, line)
		}
	}()
	return r
}

// withStdin installs r as os.Stdin and returns a restore func.
func withStdin(t *testing.T, r *os.File) func() {
	t.Helper()
	orig := os.Stdin
	os.Stdin = r
	return func() { os.Stdin = orig }
}

// withFeedbackLogin overrides ghUserLogin for the test duration.
func withFeedbackLogin(t *testing.T, login string) func() {
	t.Helper()
	prev := ghUserLogin
	ghUserLogin = func() string { return login }
	return func() { ghUserLogin = prev }
}

// ──────────────────────────────────────────────────────────────────
// #679 follow-up: prompts must print to out BEFORE stdin blocks, so
// an interactive user actually sees the question at the cursor. The
// legacy tests above use a strings.Builder writer — that type buffers
// silently, hiding any output-ordering bug. This test pairs io.Pipes
// for BOTH stdin and stdout so the ordering is observable: we read
// from out first (which blocks until the function writes "Rating"),
// THEN send "q" to stdin to let the goroutine exit cleanly. If the
// function buffered its output (the v1.7.35 bug), outR.Read would
// never return and the test would time out.
// ──────────────────────────────────────────────────────────────────
func TestFeedback_PromptPrintsBeforeStdinBlocks(t *testing.T) {
	isolateFeedbackHome(t)
	defer withFeedbackLogin(t, "octocat")()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	m := newFeedbackMocks()
	done := make(chan error, 1)
	go func() {
		err := handleFeedbackWithSender([]string{}, "1.7.36", m.sender, inR, outW)
		_ = outW.Close()
		done <- err
	}()

	// Read from out — must return with "Rating" text before we write
	// anything to inW. If production code buffers output, this Read
	// blocks until the function returns, which is after stdin reads.
	buf := make([]byte, 256)
	readDone := make(chan struct{})
	var n int
	var readErr error
	go func() {
		n, readErr = outR.Read(buf)
		close(readDone)
	}()

	select {
	case <-readDone:
		// fall through
	case <-time.After(2 * time.Second):
		t.Fatal("Rating prompt did not reach out pipe within 2s — output is buffered")
	}
	if readErr != nil {
		t.Fatalf("read from out pipe: %v", readErr)
	}
	if !strings.Contains(string(buf[:n]), "Rating") {
		t.Errorf("first out-pipe read must contain 'Rating' prompt; got %q", string(buf[:n]))
	}

	// Drain any further output so the writer-goroutine can make progress.
	go func() { _, _ = io.Copy(io.Discard, outR) }()

	// Release stdin with "q" so the function returns.
	_, _ = inW.Write([]byte("q\n"))
	_ = inW.Close()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("handleFeedbackWithSender returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handleFeedbackWithSender did not return within 2s after stdin close")
	}
}

// ──────────────────────────────────────────────────────────────────
// #679 test matrix (a) — rating + comment + 'n' on confirm prompt.
// GhCmd NOT called, state IS saved, stdout contains 'Not posted.'
// ──────────────────────────────────────────────────────────────────
func TestIssue679_ConfirmN_DoesNotPost(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "4", "great tool", "n"))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	var stdout strings.Builder

	if err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout); err != nil {
		t.Fatalf("handleFeedbackWithSender returned error: %v", err)
	}
	if m.ghCalled {
		t.Error("GhCmd must NOT be called when user answers 'n' on confirm")
	}
	if !strings.Contains(stdout.String(), "Not posted.") {
		t.Errorf("stdout should contain 'Not posted.'\n---\n%s", stdout.String())
	}

	// State was saved before the disclosure prompt — rating persisted.
	st, _ := feedback.LoadState()
	if st.LastRatedVersion != "1.7.35" {
		t.Errorf("LastRatedVersion should be saved as '1.7.35' even on decline, got %q", st.LastRatedVersion)
	}
}

// ──────────────────────────────────────────────────────────────────
// (b) rating + comment + 'y' + gh success → GhCmd called with graphql
//
//	createDiscussion args; stdout names the new thread.
//
// ──────────────────────────────────────────────────────────────────
func TestIssue679_ConfirmY_GhSuccess_Posts(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "5", "bug report", "y"))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	var stdout strings.Builder

	if err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout); err != nil {
		t.Fatalf("handleFeedbackWithSender returned error: %v", err)
	}
	if !m.ghCalled {
		t.Fatal("GhCmd must be called when user confirms with 'y'")
	}
	joined := strings.Join(m.lastGhArgs, " ")
	if !strings.Contains(joined, "graphql") {
		t.Errorf("gh args must include 'graphql': %v", m.lastGhArgs)
	}
	// Feedback threads: the post opens its own discussion and never
	// comments on the shared hub (#600), which mailed every earlier poster.
	if !strings.Contains(joined, "createDiscussion") {
		t.Errorf("gh must open a new discussion (createDiscussion): %v", m.lastGhArgs)
	}
	if strings.Contains(joined, feedback.DiscussionNodeID) {
		t.Errorf("gh args must NOT target the hub discussion %s: %v", feedback.DiscussionNodeID, m.lastGhArgs)
	}
	if want := "title=" + feedback.FormatTitle("1.7.35", 5, runtime.GOOS); !strings.Contains(joined, want) {
		t.Errorf("gh args must carry the title %q: %v", want, m.lastGhArgs)
	}
	expectedBody := feedback.FormatComment("1.7.35", 5, runtime.GOOS, runtime.GOARCH, "bug report")
	if !strings.Contains(joined, expectedBody) {
		t.Errorf("gh args must include FormatComment body verbatim\nwant substring: %q\ngot: %q", expectedBody, joined)
	}
	if m.clipCalled {
		t.Error("ClipboardCmd must NOT be called from the CLI flow")
	}
	if m.browserCall {
		t.Error("BrowserCmd must NOT be called from the CLI flow")
	}
	if !strings.Contains(stdout.String(), "Posted: https://github.com/asheshgoplani/agent-deck/discussions/3601") {
		t.Errorf("stdout should name the new thread\n---\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "rather\nthan by e-mail reply") {
		t.Errorf("stdout should advise answering on the page, not by e-mail\n---\n%s", stdout.String())
	}
}

// Until the owner creates the Feedback category the CLI opens the thread
// in General. It never comments on the hub (#600), which mailed everyone
// who ever left feedback.
func TestFeedbackThreads_CategoryMissing_FallsBackToGeneral(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "4", "ok", "y"))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	m.categoryMissing = true
	var stdout strings.Builder
	if err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout); err != nil {
		t.Fatalf("handleFeedbackWithSender returned error: %v", err)
	}
	for _, c := range m.ghCalls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "addDiscussionComment") || strings.Contains(joined, feedback.DiscussionNodeID) {
			t.Errorf("fallback must never comment on the hub: %v", c)
		}
	}
	// One lookup (both categories at once) and one create: the E2E run
	// showed three sequential gh calls outlasting the TUI dialog.
	if len(m.ghCalls) != 2 {
		t.Errorf("fallback must take one lookup and one create, got %d calls: %v", len(m.ghCalls), m.ghCalls)
	}
	if !strings.Contains(strings.Join(m.lastGhArgs, " "), "cat=DIC_gen") {
		t.Errorf("fallback must open the thread in General: %v", m.lastGhArgs)
	}
	if !strings.Contains(strings.Join(m.lastGhArgs, " "), "createDiscussion") {
		t.Errorf("fallback must open its own discussion: %v", m.lastGhArgs)
	}
	if !strings.Contains(stdout.String(), "Posted: https://github.com/asheshgoplani/agent-deck/discussions/3601") {
		t.Errorf("stdout should name the new thread\n---\n%s", stdout.String())
	}
	// The disclosure shown before 'y' names the General fallback and no
	// longer mentions the hub.
	if !strings.Contains(stdout.String(), "(General until that category exists)") {
		t.Errorf("disclosure must name the General fallback\n---\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "#600") || strings.Contains(stdout.String(), "discussions/600") {
		t.Errorf("disclosure must not mention the hub any more\n---\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "only you and the maintainers") {
		t.Errorf("disclosure must not promise a private audience\n---\n%s", stdout.String())
	}
}

// ──────────────────────────────────────────────────────────────────
// (c) 'y' + gh failure → GhCmd called, clipboard/browser NOT called,
//
//	error surfaced (non-zero exit path), stdout has recovery hint.
//
// ──────────────────────────────────────────────────────────────────
func TestIssue679_ConfirmY_GhFailure_NoFallback(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "3", "meh", "y"))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	m.ghFailErr = errors.New("gh: authentication required")
	var stdout strings.Builder

	err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout)
	if err == nil {
		t.Fatal("handleFeedbackWithSender must return an error when gh fails (non-zero exit)")
	}
	if !m.ghCalled {
		t.Error("GhCmd must still be called before failing")
	}
	if m.clipCalled {
		t.Error("ClipboardCmd must NOT be called on gh failure — no silent fallback")
	}
	if m.browserCall {
		t.Error("BrowserCmd must NOT be called on gh failure — no silent fallback")
	}
	out := stdout.String()
	if !strings.Contains(out, "could not post via gh") {
		t.Errorf("stdout should state gh post failure\n---\n%s", out)
	}
	if !strings.Contains(out, "gh auth status") {
		t.Errorf("stdout should mention 'gh auth status' recovery hint\n---\n%s", out)
	}
}

// ──────────────────────────────────────────────────────────────────
// (d) empty line on confirm → default-N → GhCmd NOT called.
// ──────────────────────────────────────────────────────────────────
func TestIssue679_EmptyConfirm_DefaultNo(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "4", "", ""))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	var stdout strings.Builder

	if err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout); err != nil {
		t.Fatalf("handleFeedbackWithSender returned error: %v", err)
	}
	if m.ghCalled {
		t.Error("GhCmd must NOT be called on empty confirm (default is N)")
	}
	if !strings.Contains(stdout.String(), "Not posted.") {
		t.Errorf("stdout should contain 'Not posted.'\n---\n%s", stdout.String())
	}
}

// ──────────────────────────────────────────────────────────────────
// (e) 'Y' uppercase → treated as yes.
// ──────────────────────────────────────────────────────────────────
func TestIssue679_Confirm_UppercaseY(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "4", "comment", "Y"))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	var stdout strings.Builder

	if err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout); err != nil {
		t.Fatalf("handleFeedbackWithSender returned error: %v", err)
	}
	if !m.ghCalled {
		t.Error("uppercase 'Y' must be accepted as yes")
	}
}

// ──────────────────────────────────────────────────────────────────
// (f) ' y ' with whitespace → accepted after trim.
// ──────────────────────────────────────────────────────────────────
func TestIssue679_Confirm_WhitespaceY(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "4", "comment", " y "))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	var stdout strings.Builder

	if err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout); err != nil {
		t.Fatalf("handleFeedbackWithSender returned error: %v", err)
	}
	if !m.ghCalled {
		t.Error("' y ' with whitespace must be accepted after trim")
	}
}

// ──────────────────────────────────────────────────────────────────
// Disclosure preview must show the exact body that will be posted —
// this is the core trust guarantee of #679. We render a comment with
// a distinctive marker and assert every line appears in stdout.
// ──────────────────────────────────────────────────────────────────
func TestIssue679_Disclosure_PreviewMatchesFormatComment(t *testing.T) {
	isolateFeedbackHome(t)
	comment := "ZEBRA-MARKER-ROSETTA-PINE"
	defer withStdin(t, pipeInput(t, "2", comment, "n"))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	var stdout strings.Builder

	if err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout); err != nil {
		t.Fatalf("handleFeedbackWithSender returned error: %v", err)
	}
	body := feedback.FormatComment("1.7.35", 2, runtime.GOOS, runtime.GOARCH, comment)
	out := stdout.String()
	for _, line := range strings.Split(body, "\n") {
		if !strings.Contains(out, line) {
			t.Errorf("preview must contain FormatComment line verbatim\nmissing line: %q\n---\n%s", line, out)
		}
	}
}

// ──────────────────────────────────────────────────────────────────
// Disclosure must show the fetched login as '@<login>', mention PUBLIC,
// the Discussion URL, and the gh CLI.
// ──────────────────────────────────────────────────────────────────
func TestIssue679_Disclosure_ShowsLogin(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "4", "x", "n"))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	var stdout strings.Builder
	_ = handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout)

	out := stdout.String()
	if !strings.Contains(out, "@octocat") {
		t.Errorf("disclosure should include '@octocat'\n---\n%s", out)
	}
	if !strings.Contains(out, "PUBLIC") {
		t.Errorf("disclosure should call out that the post is PUBLIC\n---\n%s", out)
	}
	if !strings.Contains(out, "https://github.com/asheshgoplani/agent-deck/discussions") || !strings.Contains(out, "in the Feedback category") {
		t.Errorf("disclosure should link to the discussions and name the Feedback category\n---\n%s", out)
	}
	if !strings.Contains(out, "public on GitHub") {
		t.Errorf("the comment prompt must say the comment is public\n---\n%s", out)
	}
	if !strings.Contains(out, "new discussion titled \"Feedback: v1.7.35 | 4/5 | "+runtime.GOOS+"\"") {
		t.Errorf("disclosure should name the new thread's title\n---\n%s", out)
	}
	if !strings.Contains(out, "gh") {
		t.Errorf("disclosure should mention the gh CLI\n---\n%s", out)
	}
}

// ──────────────────────────────────────────────────────────────────
// Login lookup fallback: empty login → 'your GitHub account', no '@' prefix.
// ──────────────────────────────────────────────────────────────────
func TestIssue679_Disclosure_LoginFallback(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "4", "x", "n"))()
	defer withFeedbackLogin(t, "")()

	m := newFeedbackMocks()
	var stdout strings.Builder
	_ = handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout)

	out := stdout.String()
	if !strings.Contains(out, "your GitHub account") {
		t.Errorf("disclosure should fall back to 'your GitHub account' when login lookup fails\n---\n%s", out)
	}
	if strings.Contains(out, "As:     @") {
		t.Errorf("disclosure should omit the @ prefix when login lookup fails\n---\n%s", out)
	}
}

// ──────────────────────────────────────────────────────────────────
// Legacy opt-out behavior ('n' at rating prompt) stays intact.
// v1.7.38: isolate HOME so the opt-out doesn't leak to the real
// ~/.agent-deck/ — the opt-out now persists to config.toml as well,
// and the prior "restore state.json only" pattern no longer covers
// the full footprint.
// ──────────────────────────────────────────────────────────────────
func TestIssue679_OptOut_Unchanged(t *testing.T) {
	isolateFeedbackHome(t)
	defer withStdin(t, pipeInput(t, "n"))()
	defer withFeedbackLogin(t, "octocat")()

	m := newFeedbackMocks()
	var stdout strings.Builder
	if err := handleFeedbackWithSender([]string{}, "1.7.35", m.sender, os.Stdin, &stdout); err != nil {
		t.Fatalf("handleFeedbackWithSender returned error: %v", err)
	}
	if m.ghCalled {
		t.Error("GhCmd must NOT be called on opt-out")
	}
	st, _ := feedback.LoadState()
	if st.FeedbackEnabled {
		t.Error("opt-out must set FeedbackEnabled=false")
	}
}

package ui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/feedback"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// syncOptOutToConfig mirrors the in-memory opt-out into ~/.agent-deck/config.toml
// so the decision is visible to the user when they inspect the config file.
// Overridable for tests; production wiring writes via session.SaveUserConfig.
var syncOptOutToConfig = func() {
	cfg, err := session.LoadUserConfig()
	if err != nil || cfg == nil || cfg.Feedback.Disabled {
		return
	}
	cfg.Feedback.Disabled = true
	_ = session.SaveUserConfig(cfg)
}

type feedbackStep int

const (
	stepRating feedbackStep = iota
	stepComment
	stepConfirm
	stepSent
	stepDismissed
)

// feedbackSentMsg is returned by the async send tea.Cmd when the send completes.
// comment is the text that was sent, so a failed post can keep it for a retry
// even if the dialog was reopened while gh was still running.
// gen is the dialog generation the post was started in: a result from an
// earlier opening of the dialog does not change what the user sees now.
type feedbackSentMsg struct {
	err     error
	comment string
	result  feedback.PostResult
	gen     int
}

// feedbackDismissMsg is returned by the 2-second auto-dismiss timer. It
// closes the dialog only in the generation that started it.
type feedbackDismissMsg struct{ gen int }

// feedbackPostTimeout caps one post: past it gh is killed, the dialog says
// the post was not sent (timed out), or that it may have been sent when the
// cap hit the create call, and keeps the text. A variable for tests.
var feedbackPostTimeout = 20 * time.Second

// errFeedbackPostTimedOut is the error a post gets at feedbackPostTimeout
// before the create call started: nothing was sent.
var errFeedbackPostTimedOut = errors.New("timed out")

// errFeedbackPostCancelled is the error a post gets when Esc stopped it
// before the create call started.
var errFeedbackPostCancelled = errors.New("cancelled")

// ghUserLogin returns the authenticated GitHub account login from the local `gh` CLI,
// or "" on any error. Used by stepConfirm to show users which account will carry the
// post before they consent (issue #679, v1.7.37 TUI fix). Overridable for tests.
var ghUserLogin = func() string {
	out, err := exec.Command("gh", "api", "user", "-q", ".login", "--hostname", "github.com").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// FeedbackDialog is a self-contained in-app feedback popup.
type FeedbackDialog struct {
	visible      bool
	step         feedbackStep
	rating       int
	commentInput textarea.Model
	width        int
	height       int
	version      string
	state        *feedback.State
	sender       *feedback.Sender

	// Captured before entering stepConfirm so the disclosure view and the eventual
	// gh post operate on the same snapshot.
	pendingComment string
	pendingBody    string
	ghLogin        string

	// sentErr is populated by OnSent after a y-confirm send resolves; stepSent's
	// view renders either a success line or an explicit error line off it.
	sentErr    error
	sentResult bool // true once OnSent has been called with a feedbackSentMsg
	sentPost   feedback.PostResult

	// unsentComment holds a comment whose gh post failed, timed out or was
	// left with Esc while in flight. It survives Hide and Show, and the next
	// comment step starts from it, so a retry (ctrl+e) does not mean typing
	// it again.
	unsentComment string

	// gen counts Show calls; posts and close timers carry the gen they
	// started in, so a late one cannot change a reopened dialog.
	gen int
	// posting is true from y until the post's result arrives. The dialog
	// stays open while it is true: the close timer starts only once the
	// result is on screen.
	posting bool
	// cancelPost stops the post in flight (Esc while posting); nil when
	// none is.
	cancelPost context.CancelFunc
}

// feedbackCommentCharLimit caps the comment at well under GitHub's 65536
// character comment limit and the kernel's per-argument limit for the gh call.
const feedbackCommentCharLimit = 4000

// NewFeedbackDialog creates a new FeedbackDialog in hidden state.
func NewFeedbackDialog() *FeedbackDialog {
	ta := newTextarea()
	ta.ShowLineNumbers = false
	ta.Prompt = ""
	ta.CharLimit = feedbackCommentCharLimit
	ta.Blur()
	d := &FeedbackDialog{commentInput: ta}
	d.layout()
	return d
}

// IsVisible returns true when the dialog is shown.
func (d *FeedbackDialog) IsVisible() bool {
	return d.visible
}

// Show displays the dialog for the given version, state, and sender.
//
// v1.7.38: when the state is opted-out (FeedbackEnabled=false), Show() is a
// silent no-op. Every auto-prompt caller is gated on ShouldShow already, which
// checks FeedbackEnabled — this is belt-and-braces so a new caller that forgets
// the ShouldShow gate cannot accidentally re-prompt an opted-out user.
// Explicit "open on demand" paths (e.g. ctrl+e) must re-enable the state
// BEFORE calling Show(); the dialog itself does not carry a re-enable UI.
func (d *FeedbackDialog) Show(version string, st *feedback.State, sender *feedback.Sender) {
	if st != nil && !st.FeedbackEnabled {
		return
	}
	d.visible = true
	d.gen++
	d.posting = false
	d.cancelPost = nil
	d.step = stepRating
	d.rating = 0
	d.version = version
	d.state = st
	d.sender = sender
	d.pendingComment = ""
	d.pendingBody = ""
	d.ghLogin = ""
	d.sentErr = nil
	d.sentResult = false
	d.sentPost = feedback.PostResult{}
	d.commentInput.SetValue("")
	d.commentInput.Blur()
	d.layout()
}

// Hide hides the dialog and resets internal state.
func (d *FeedbackDialog) Hide() {
	d.visible = false
	d.commentInput.Blur()
	d.commentInput.SetValue("")
}

// SetSize updates the dialog dimensions so it can center itself.
func (d *FeedbackDialog) SetSize(width, height int) {
	d.width = width
	d.height = height
	d.layout()
}

// dialogWidth is the value passed to the box's lipgloss .Width(). 80 cols
// keeps the disclosure URL (62 chars) on a single line after the "  Where:  "
// prefix, border, and padding. On a terminal narrower than the box it shrinks
// to fit (the right border used to fall off screen); the URL then word-wraps
// onto its own row whole. On a terminal wider than 80 columns it grows
// (scaledDialogWidth).
func (d *FeedbackDialog) dialogWidth() int {
	return fitDialogWidth(scaledDialogWidth(80, dialogMaxWidth, d.width), 40, d.width)
}

// innerWidth is the content width inside the box: lipgloss counts the
// Padding(1, 2) inside .Width() and draws the border outside it.
func (d *FeedbackDialog) innerWidth() int { return max(1, d.dialogWidth()-4) }

// layout sizes the comment box to the dialog: full inner width, so text wraps
// at the box edge rather than at the textarea's 40-column default, and a few
// rows so a multi-line comment stays visible.
func (d *FeedbackDialog) layout() {
	d.commentInput.SetWidth(d.innerWidth())
	rows := 6
	if d.height > 0 {
		// The comment step's other rows (border, padding, heading, blank
		// lines, placeholder, hint) take 11 lines.
		rows = min(6, max(2, d.height-11))
	}
	d.commentInput.SetHeight(rows)
}

// isFeedbackNewlineKey reports whether msg adds a line break to the comment
// instead of continuing. Bubble Tea v1 has no Shift+Enter key, so it arrives
// as shiftEnterMarker from the CSI u / modifyOtherKeys reader (issue #1093);
// Ctrl+J and Alt+Enter work on terminals that send plain CR for Shift+Enter.
func isFeedbackNewlineKey(msg tea.KeyMsg) bool {
	if isShiftEnterKey(msg) {
		return true
	}
	switch msg.String() {
	case "ctrl+j", "alt+enter":
		return true
	}
	return false
}

// OnSent records the result of a send attempt so stepSent can render success or
// an explicit error message. Called by the TUI runtime on feedbackSentMsg.
//
// The dialog stays open while a post is in flight, so the result is always
// shown; OnSent returns the close timer, which starts only now. A result
// from an earlier opening of the dialog changes only the kept text: a
// failure keeps its text unless a newer one is kept already, a success of
// the kept text clears it.
func (d *FeedbackDialog) OnSent(msg feedbackSentMsg) tea.Cmd {
	stale := msg.gen != d.gen
	switch {
	case msg.err != nil && (!stale || d.unsentComment == ""):
		d.unsentComment = msg.comment
	case msg.err == nil && d.unsentComment == msg.comment:
		d.unsentComment = ""
	}
	if stale {
		return nil
	}
	d.posting = false
	d.cancelPost = nil
	d.sentErr = msg.err
	d.sentResult = true
	d.sentPost = msg.result
	if !d.visible || d.step != stepSent {
		return nil
	}
	return d.dismissAfter2s()
}

// Update handles key events for the dialog.
func (d *FeedbackDialog) Update(msg tea.KeyMsg) (*FeedbackDialog, tea.Cmd) {
	if !d.visible {
		return d, nil
	}

	switch d.step {
	case stepRating:
		switch msg.String() {
		case "1", "2", "3", "4", "5":
			rating := int(msg.Runes[0] - '0')
			d.rating = rating
			feedback.RecordRating(d.state, d.version, rating)
			_ = feedback.SaveState(d.state)
			d.step = stepComment
			d.commentInput.SetValue(d.unsentComment)
			d.commentInput.Focus()
		case "n":
			feedback.RecordOptOut(d.state, d.version)
			_ = feedback.SaveState(d.state)
			syncOptOutToConfig()
			d.Hide()
		case "esc":
			d.Hide()
		}

	case stepComment:
		if isFeedbackNewlineKey(msg) {
			d.commentInput.InsertString("\n")
			return d, nil
		}
		switch msg.Type {
		case tea.KeyEnter:
			// Capture the comment + build the exact body that will be posted.
			// Do NOT send yet — advance to stepConfirm so the user sees the
			// disclosure (URL, gh login, full body) before anything leaves
			// this machine. See v1.7.37 / issue #679.
			d.pendingComment = d.commentInput.Value()
			d.pendingBody = feedback.FormatComment(d.version, d.rating, runtime.GOOS, runtime.GOARCH, d.pendingComment)
			d.ghLogin = ghUserLogin()
			// The comment now travels in pendingComment; a failed post
			// stores it again from feedbackSentMsg.
			d.unsentComment = ""
			d.step = stepConfirm
			return d, nil
		case tea.KeyEsc:
			// Esc at stepComment cancels — no post, no silent fallback.
			d.step = stepDismissed
			return d, d.dismissAfter2s()
		default:
			var cmd tea.Cmd
			d.commentInput, cmd = d.commentInput.Update(msg)
			return d, cmd
		}

	case stepConfirm:
		switch msg.String() {
		case "y", "Y":
			// The dialog stays open showing "Posting via gh..." until the
			// result arrives (OnSent starts the close timer), so a slow gh
			// can never hide the outcome.
			d.step = stepSent
			d.posting = true
			return d, d.sendCmd(d.pendingComment)
		default:
			// Anything else — 'n', 'N', Esc, Enter, stray keys — declines.
			// v1.7.38: decline at disclosure is a persistent opt-out, not a
			// one-shot dismiss. Matches the CLI's "Post this? [y/N]" path.
			feedback.RecordOptOut(d.state, d.version)
			_ = feedback.SaveState(d.state)
			syncOptOutToConfig()
			d.step = stepDismissed
			return d, d.dismissAfter2s()
		}

	case stepSent:
		// Esc closes at once. While the post is in flight it also stops
		// it (gh is killed) and keeps the text; OnSent clears the text if
		// the post had landed after all. The result does not reopen the
		// dialog.
		if msg.Type == tea.KeyEsc {
			if d.posting {
				d.unsentComment = d.pendingComment
				if d.cancelPost != nil {
					d.cancelPost()
				}
			}
			d.Hide()
		}

	case stepDismissed:
		// Timer handles the rest; consume keys silently.
	}

	return d, nil
}

// sendCmd returns a tea.Cmd that posts the feedback via feedback.Sender.PostContext, which
// opens its own thread in the Feedback category (General until that category
// exists; never a comment on #600). It deliberately bypasses Sender.Send() — that path has a 3-tier
// clipboard/browser fallback which would silently publish feedback even when the
// user's `gh` is broken. On the confirm-y path we want: gh succeeds → post; gh fails
// → surface the error, post nothing.
//
// The post's context starts now and is capped at feedbackPostTimeout; Esc
// cancels it (d.cancelPost). Either way gh is killed and PostContext returns
// soon after, so the Cmd runs the post synchronously and no goroutine
// outlives it.
func (d *FeedbackDialog) sendCmd(comment string) tea.Cmd {
	sender, version, rating, gen := d.sender, d.version, d.rating, d.gen
	ctx, cancel := context.WithTimeout(context.Background(), feedbackPostTimeout)
	d.cancelPost = cancel
	return func() tea.Msg {
		defer cancel()
		res, err := sender.PostContext(ctx, version, rating, runtime.GOOS, runtime.GOARCH, comment)
		if err != nil && !errors.Is(err, feedback.ErrPostUnconfirmed) {
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				err = errFeedbackPostTimedOut
			case errors.Is(ctx.Err(), context.Canceled):
				err = errFeedbackPostCancelled
			}
		}
		return feedbackSentMsg{err: err, comment: comment, result: res, gen: gen}
	}
}

// dismissAfter2s returns a tea.Cmd that fires feedbackDismissMsg for this
// generation of the dialog after 2 seconds.
func (d *FeedbackDialog) dismissAfter2s() tea.Cmd {
	gen := d.gen
	return tea.Tick(2*time.Second, func(_ time.Time) tea.Msg {
		return feedbackDismissMsg{gen: gen}
	})
}

// DismissGen reports whether a close timer from generation gen may close
// the dialog now.
func (d *FeedbackDialog) DismissGen(gen int) bool { return d.visible && gen == d.gen }

// View renders the dialog. Returns "" when hidden.
func (d *FeedbackDialog) View() string {
	if !d.visible {
		return ""
	}

	dialogWidth := d.dialogWidth()

	titleStyle := lipgloss.NewStyle().Foreground(ColorAccent).Bold(true)
	textStyle := lipgloss.NewStyle().Foreground(ColorText)
	dimStyle := lipgloss.NewStyle().Foreground(ColorTextDim)
	greenStyle := lipgloss.NewStyle().Foreground(ColorGreen).Bold(true)
	warnStyle := lipgloss.NewStyle().Foreground(ColorAccent).Bold(true)
	errStyle := lipgloss.NewStyle().Foreground(ColorRed).Bold(true)

	var content string
	switch d.step {
	case stepRating:
		title := titleStyle.Render("How's agent-deck v" + d.version + "? (1-5)")
		scale := textStyle.Render("1😞  2😐  3🙂  4😀  5🤩")
		hint := dimStyle.Render("[n] No thanks  [Esc] Ask later")
		content = lipgloss.JoinVertical(lipgloss.Left, title, "", scale, "", hint)

	case stepComment:
		emoji := feedback.RatingEmoji(d.rating)
		header := titleStyle.Render("Thanks! " + emoji + "  Add a comment? (optional)")
		publicNote := dimStyle.Render(feedbackCommentPublicNote)
		var commentView string
		if d.commentInput.Value() == "" {
			commentView = lipgloss.JoinVertical(lipgloss.Left,
				dimStyle.Render("type a comment, then press Enter..."),
				d.commentInput.View(),
			)
		} else {
			commentView = d.commentInput.View()
		}
		hint := dimStyle.Render("[Enter] Continue  [Shift+Enter/Ctrl+J] New line  [Esc] Cancel")
		content = lipgloss.JoinVertical(lipgloss.Left, header, publicNote, "", commentView, "", hint)

	case stepConfirm:
		content = d.renderConfirmView(warnStyle, textStyle, dimStyle)

	case stepSent, stepDismissed:
		content = d.renderSentView(greenStyle, errStyle, dimStyle)
	}

	dialogBox := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ColorAccent).
		Padding(1, 2).
		Width(dialogWidth).
		Render(content)

	if d.width > 0 && d.height > 0 {
		dialogHeight := lipgloss.Height(dialogBox)
		dialogW := lipgloss.Width(dialogBox)

		padLeft := (d.width - dialogW) / 2
		if padLeft < 0 {
			padLeft = 0
		}
		padTop := (d.height - dialogHeight) / 2
		if padTop < 0 {
			padTop = 0
		}

		var b strings.Builder
		for i := 0; i < padTop; i++ {
			b.WriteString("\n")
		}
		for _, line := range strings.Split(dialogBox, "\n") {
			b.WriteString(strings.Repeat(" ", padLeft))
			b.WriteString(line)
			b.WriteString("\n")
		}
		return b.String()
	}

	return dialogBox
}

// feedbackCommentPublicNote tells the user, while typing, that the comment
// is public. The confirm step then shows the exact text before anything is
// sent.
const feedbackCommentPublicNote = "Public: anyone on GitHub can read it. You see the exact post before it is sent."

// renderConfirmView builds the disclosure block shown before any gh post fires. It
// mirrors the CLI's renderFeedbackDisclosure wording so both surfaces give users the
// same information (URL, gh login, full body preview) before requiring an explicit y.
func (d *FeedbackDialog) renderConfirmView(warnStyle, textStyle, dimStyle lipgloss.Style) string {
	asLine := "  As:     your GitHub account   (visible to anyone on the discussion page)"
	if d.ghLogin != "" {
		asLine = fmt.Sprintf("  As:     @%s   (your own GitHub account — visible publicly)", d.ghLogin)
	}

	warning := warnStyle.Render("This feedback will be posted PUBLICLY on GitHub.")

	details := textStyle.Render(strings.Join([]string{
		"  Where:  a new discussion \"" + feedback.FormatTitle(d.version, d.rating, runtime.GOOS) + "\"",
		"          in the Feedback category of asheshgoplani/agent-deck",
		"          (General until that category exists)",
		"  Notify: replies reach you and whoever joins your thread,",
		"          not everyone who ever left feedback",
		"  How:    via the `gh` CLI (already authenticated on this machine)",
		asLine,
	}, "\n"))

	bodyHeader := textStyle.Render("Exact content that will be posted:")
	var bodyLines []string
	for _, line := range strings.Split(d.pendingBody, "\n") {
		bodyLines = append(bodyLines, "    "+line)
	}
	bodyPreview := textStyle.Render(strings.Join(bodyLines, "\n"))

	hint := dimStyle.Render("[y] Post    [n/Esc] Don't send")

	return lipgloss.JoinVertical(lipgloss.Left,
		warning,
		"",
		details,
		"",
		bodyHeader,
		bodyPreview,
		"",
		hint,
	)
}

// renderSentView shows the outcome of the send. Until OnSent fires the view shows a
// neutral "posting..." line; after OnSent it shows either success (with Discussion
// number) or the explicit error path — NEVER the ambiguous "Sent!" without a result.
func (d *FeedbackDialog) renderSentView(greenStyle, errStyle, dimStyle lipgloss.Style) string {
	if d.step == stepDismissed && !d.sentResult {
		return dimStyle.Render("Not posted.")
	}
	if !d.sentResult {
		return lipgloss.JoinVertical(lipgloss.Left,
			dimStyle.Render("Posting via gh..."),
			"",
			dimStyle.Render("[Esc] Stop and close (your text is kept)"),
		)
	}
	if d.sentErr != nil {
		retry := "Check `gh auth status` and try again with ctrl+e."
		if d.unsentComment != "" {
			retry = "Your comment is kept. Check `gh auth status` and press ctrl+e to try again."
		}
		if errors.Is(d.sentErr, feedback.ErrPostUnconfirmed) {
			return lipgloss.JoinVertical(lipgloss.Left,
				errStyle.Render("Timed out while posting: it may have been sent."),
				"",
				dimStyle.Render("Check "+feedback.DiscussionURL),
				dimStyle.Render("before trying again; your comment is kept for ctrl+e."),
			)
		}
		notSent := "Error: could not post via gh. Not sent."
		if errors.Is(d.sentErr, errFeedbackPostTimedOut) {
			notSent = "Error: could not post via gh. Not sent (timed out)."
		}
		return lipgloss.JoinVertical(lipgloss.Left,
			errStyle.Render(notSent),
			"",
			dimStyle.Render(retry),
		)
	}
	where := d.sentPost.URL
	if where == "" {
		where = "the Feedback category"
		if d.sentPost.Category == feedback.FallbackCategorySlug {
			where = "the General category"
		}
	}
	return lipgloss.JoinVertical(lipgloss.Left,
		greenStyle.Render("Posted. Thanks!"),
		dimStyle.Render(where),
		dimStyle.Render("Replies come by e-mail; answer on the page, not by e-mail reply,"),
		dimStyle.Render("so your mail signature stays private."),
	)
}

// restylePlaceholders re-applies the palette's placeholder colour to the
// inputs this FeedbackDialog keeps, after a live theme switch.
func (d *FeedbackDialog) restylePlaceholders() {
	if d == nil {
		return
	}
	restyleTextarea(&d.commentInput)
}

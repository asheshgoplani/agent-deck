package send

import (
	"strings"
	"time"
)

// IsComposerPlaceholder reports whether the visible composer text is Claude's
// idle-suggestion placeholder rather than operator input. Claude renders hint
// suggestions in the empty composer, e.g.:
//
//	❯ Try "write a test for <filepath>"
//
// Treating these as operator drafts would make every automated send hold and
// Ctrl+C an actually-empty composer (issue #1409).
//
// While a turn runs with input queued behind it, Claude shows its own hint in
// the empty composer instead:
//
//	❯ Press up to edit queued messages
//
// That is Claude's acknowledgement of earlier queued input, not a draft;
// reading it as one refused every further send to a busy target (ASK-95).
func IsComposerPlaceholder(text string) bool {
	t := strings.TrimSpace(text)
	if strings.EqualFold(t, ClaudeQueuedHint) {
		return true
	}
	// Exactly one quoted example: `Try "a" more "b"` is typed text.
	return strings.HasPrefix(t, `Try "`) && strings.HasSuffix(t, `"`) && strings.Count(t, `"`) == 2
}

// ClaudeQueuedHint is the composer placeholder Claude Code renders while it
// holds input behind the running turn.
const ClaudeQueuedHint = "Press up to edit queued messages"

// ComposerDraft returns the normalized operator draft sitting in the visible
// composer, and whether a composer is visible at all.
//
// raw must be the pane capture with ANSI attributes INTACT (tmux capture-pane
// -e, which CapturePaneFresh already requests). The SGR dim attribute is the
// only thing distinguishing Claude's prompt autosuggestion from real operator
// input, so stripping before this call loses the discriminator. strip removes
// ANSI for text extraction only (pass tmux.StripANSI; nil means identity).
//
// Both of Claude's non-input composer states report an empty draft:
//
//	❯ Try "write a test for <filepath>"     idle hint (plain text)
//	❯ <ESC>[2mrun the tests again<ESC>[0m   autosuggestion (dim)
func ComposerDraft(raw string, strip func(string) string) (draft string, composerVisible bool) {
	d, v := newComposerDraft(raw, strip)
	if composerFramed(raw) {
		return d, v
	}
	// Outside a validated frame the composer reads empty only when the
	// mainline reader agrees (see composer_mainline.go).
	md, mv := mainlineComposerDraft(raw, strip)
	return combineDrafts(d, v, md, mv)
}

func newComposerDraft(raw string, strip func(string) string) (draft string, composerVisible bool) {
	if strip == nil {
		strip = func(s string) string { return s }
	}
	if ComposerFrameRejected(strip(raw)) {
		// Border lines that are not Claude's composer: report the box as
		// holding text so every caller refuses to type or press Enter.
		return ComposerFrameUnreadable, true
	}
	// Checked against the raw bytes: a suggestion is not content, so it is
	// never saved, cleared or restored.
	if newComposerBodyIsSuggestion(raw) {
		return "", true
	}
	// The prompt reader stops at the first blank row (and, without a
	// frame, at the prompt row). The composer reads as empty only when
	// the WHOLE input region is empty or a placeholder too: an empty or
	// hint-shaped first paragraph must not hide text below it (issue
	// #3649 review). When in doubt it is a draft.
	region := composerRegionText(raw, strip)
	body, ok := CurrentComposerPrompt(strip(raw))
	if !ok && region == "" {
		return "", false
	}
	body = NormalizePromptText(body)
	if body == "" || IsComposerPlaceholder(body) {
		if region == "" || (IsComposerPlaceholder(region) && !composerRegionVetoesHint(raw)) {
			return "", true
		}
		return region, true
	}
	return body, true
}

// ComposerShowsQueuedHint reports whether the visible composer shows Claude's
// queued-messages hint: it holds no draft, but input is waiting behind the
// turn. Same raw/strip contract as ComposerDraft.
func ComposerShowsQueuedHint(raw string, strip func(string) string) bool {
	if strip == nil {
		strip = func(s string) string { return s }
	}
	body, ok := CurrentComposerPrompt(strip(raw))
	return ok && strings.EqualFold(NormalizePromptText(body), ClaudeQueuedHint)
}

// ComposerHasDraft reports whether the visible composer holds operator input.
// This is the shared "is the composer busy?" check automated senders must run
// before injecting keystrokes into the pane (issue #1409). Same raw/strip
// contract as ComposerDraft.
func ComposerHasDraft(raw string, strip func(string) string) bool {
	draft, visible := ComposerDraft(raw, strip)
	return visible && draft != ""
}

// ComposerGuardTarget is the minimal pane surface GuardComposerDraft needs to
// hold an automated send while an operator draft occupies the composer.
// *tmux.Session satisfies it.
type ComposerGuardTarget interface {
	CapturePaneFresh() (string, error)
}

// ComposerGuardOptions tunes GuardComposerDraft. All bounds are mandatory so
// the guard can never hold a delivery indefinitely.
type ComposerGuardOptions struct {
	// HoldWait is the maximum time to wait for an operator draft to clear on
	// its own (operator submits or erases it) before refusing delivery.
	HoldWait time.Duration
	// PollInterval is the capture cadence during the hold phase.
	// Defaults to 250ms when <= 0.
	PollInterval time.Duration
	// ClearWait is retained for caller compatibility. The guard never clears
	// operator input, so this value is ignored.
	ClearWait time.Duration
	// Strip is applied to raw captured pane content before composer
	// introspection (pass tmux.StripANSI). nil means identity.
	Strip func(string) string
	// Draft reads the operator draft out of a raw capture for the target's
	// TUI, with ComposerDraft's contract. nil means ComposerDraft (Claude);
	// Codex targets pass CodexComposerDraft (issue #2536).
	Draft ComposerDraftReader
	// FullBody, when non-nil, reads the composer's whole body; it decides
	// ComposerGuardResult.ComposerEmpty (a draft reader may stop at the
	// first paragraph). nil means ComposerEmpty follows Draft.
	FullBody ComposerFullBodyReader
}

// ComposerDraftReader extracts the operator draft from a raw (ANSI-bearing)
// pane capture and reports whether a composer is visible at all.
type ComposerDraftReader func(raw string, strip func(string) string) (draft string, composerVisible bool)

// ComposerGuardResult reports what the guard did.
type ComposerGuardResult struct {
	// Held is the total wall-clock time the guard spent before returning.
	Held time.Duration
	// Refused means the composer remains occupied or could not be captured.
	// Callers must return without typing or pressing Enter.
	Refused bool
	// Legacy delivery metadata remains zero: operator input is preserved in
	// place, never saved, cleared, or restored by automated delivery.
	SavedDraft   string
	DraftCleared bool
	ClearFailed  bool
	// ComposerPasteMarkerFree is true when the guard's LAST successful
	// capture showed a composer holding no "[Pasted text …]" marker. It is
	// the pre-send provenance evidence the attribution gate needs to tell
	// agent-deck's own collapsed paste apart from a foreign one parked in the
	// composer (issue #1777): with no marker there before the send, a marker
	// seen afterwards can only be the one our own paste created. False
	// whenever the guard could not establish that (capture failure, or a
	// marker still present), which fails safe — the gate then withholds the
	// Enter nudge.
	ComposerPasteMarkerFree bool
	// SuggestionShown is true when the guard's last successful capture
	// showed a Claude prompt suggestion in the (empty) composer. The caller
	// types its message over it and must confirm, before pressing Enter,
	// that the composer now holds that message rather than the suggestion
	// (TypedComposerCheck).
	SuggestionShown bool
	// ComposerEmpty is true when the guard's last successful capture showed
	// a VISIBLE composer holding no draft (a prompt suggestion or Claude's
	// placeholder counts as empty), read through ComposerGuardOptions.FullBody
	// when set. It is the provenance ObserveComposer needs before it may
	// call a leftover verified (text in the input box after the send that
	// matches what we typed is then ours), and it expires the leftover
	// record. False for an unscopable pane.
	ComposerEmpty bool
}

// saveReconfirmDelay is the settle time before the save-step re-capture. A
// suggestion sampled in the sub-frame where its text is painted but the dim
// SGR has not landed reads as an operator draft (issue #1777); one frame of
// settle is enough for the attribute to land before re-classification.
const saveReconfirmDelay = 50 * time.Millisecond

// composerProvenanceFree reports whether raw is safe pre-send evidence that
// no foreign paste marker is parked in the composer — the same guarantee
// ComposerPasteMarkerFree promises callers (issue #1777 provenance).
//
// A VISIBLE, EMPTY composer proves it directly. An UNSCOPABLE pane
// (!visible — codex/cursor, or a transiently unreadable Claude pane) must
// NOT be folded into that case: ComposerHoldsPasteMarker makes the OPPOSITE
// call on purpose for !visible, falling back to a whole-pane scan, because
// "no composer to scope to" yields no usable provenance on its own. Before
// this fix GuardComposerDraft (the producer for the highest-volume send
// path) granted provenance on any !visible read regardless, disagreeing
// with ComposerHoldsPasteMarker on the identical pane state and letting a
// foreign marker that renders later be misattributed as ours (#1778 review
// finding 2). Mirror ComposerHoldsPasteMarker's choice here so the two
// producers of this evidence never disagree.
func composerProvenanceFree(raw string, strip func(string) string, read ComposerDraftReader) bool {
	draft, visible := read(raw, strip)
	if visible {
		return draft == ""
	}
	return !ComposerHoldsPasteMarker(raw, strip)
}

// GuardComposerDraft holds an automated send while operator input occupies
// the composer. At the bound it rechecks once for an autosuggestion redraw,
// then refuses delivery without changing the draft. Capture failure also
// refuses delivery. It never sends an interrupt or other keystroke.
func GuardComposerDraft(t ComposerGuardTarget, opts ComposerGuardOptions) ComposerGuardResult {
	strip := opts.Strip
	if strip == nil {
		strip = func(s string) string { return s }
	}
	read := opts.Draft
	if read == nil {
		read = ComposerDraft
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}

	start := time.Now()
	deadline := start.Add(opts.HoldWait)

	for {
		raw, err := t.CapturePaneFresh()
		if err != nil {
			// An unreadable pane cannot authorize input.
			return ComposerGuardResult{Held: time.Since(start), Refused: true}
		}
		if composerProvenanceFree(raw, strip, read) {
			return clearComposerResult(start, raw, strip, read, opts.FullBody)
		}
		if !time.Now().Before(deadline) {
			break
		}
		sleepFor := poll
		if remaining := time.Until(deadline); remaining < sleepFor {
			sleepFor = remaining
		}
		if sleepFor > 0 {
			time.Sleep(sleepFor)
		}
	}

	// A redraw can paint suggestion text before its dim attributes arrive.
	// Reclassify one settled frame without modifying the composer.
	time.Sleep(saveReconfirmDelay)
	raw, err := t.CapturePaneFresh()
	if err == nil && composerProvenanceFree(raw, strip, read) {
		return clearComposerResult(start, raw, strip, read, opts.FullBody)
	}
	return ComposerGuardResult{Held: time.Since(start), Refused: true}
}

// clearComposerResult is GuardComposerDraft's go-ahead for the capture raw.
func clearComposerResult(start time.Time, raw string, strip func(string) string, read ComposerDraftReader, full ComposerFullBodyReader) ComposerGuardResult {
	draft, visible := read(raw, strip)
	empty := visible && draft == ""
	if full != nil {
		body, ok := full(raw, strip)
		empty = ok && FullBodyEmpty(body)
	}
	// A chip or a displaced cursor in the box is never empty, whatever its
	// text looks like.
	empty = empty && !composerRegionVetoesHint(raw)
	return ComposerGuardResult{
		Held:                    time.Since(start),
		ComposerPasteMarkerFree: true,
		SuggestionShown:         ComposerBodyIsSuggestion(raw),
		ComposerEmpty:           empty,
	}
}

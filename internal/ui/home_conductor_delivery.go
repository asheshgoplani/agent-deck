package ui

import (
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// deliveryQueue returns the queue that delivers watcher health alerts to
// conductor panes, creating it on first use.
func (h *Home) deliveryQueue() *conductorQueue {
	h.conductorDeliveriesOnce.Do(func() {
		h.conductorDeliveries = newConductorQueue(h.sendToConductor)
	})
	return h.conductorDeliveries
}

// conductorHeartbeatDeliver types the /clear and the heartbeat into a
// conductor pane. Tests replace it.
var conductorHeartbeatDeliver = func(p *tmux.Session, tool, body string) error { return deliverToConductorPane(p, tool, body) }

// agentDeliveryOverBudget reports whether an enforced cost budget
// ([costs.budgets] enforce = true) refuses an agent-initiated delivery the
// TUI types into inst's pane itself (the heartbeat after a clear-on-compact,
// a watcher health alert), with the reason. Group limits sum the sessions of
// instances in inst's exact group.
func (h *Home) agentDeliveryOverBudget(inst *session.Instance, instances []*session.Instance) (string, bool) {
	if inst == nil || !h.costBudget.Enforced() {
		return "", false
	}
	ids := []string{inst.ID}
	for _, other := range instances {
		if other != nil && other.ID != inst.ID && other.GroupPath == inst.GroupPath {
			ids = append(ids, other.ID)
		}
	}
	r, err := h.costBudget.CheckSend(inst.ID, inst.GroupPath, ids)
	if err != nil || r.Action != costs.BudgetActionStop {
		return "", false
	}
	return r.Describe(), true
}

// budgetSessions returns the sessions the budget gate looks at: the loaded
// ones, or for a headless engine owner (which loads none) the ones in
// storage. Nil without an enforced budget, so nothing is read then.
func (h *Home) budgetSessions() []*session.Instance {
	if !h.costBudget.Enforced() {
		return nil
	}
	h.instancesMu.RLock()
	loaded := append([]*session.Instance(nil), h.instances...)
	h.instancesMu.RUnlock()
	if len(loaded) > 0 || !h.headless || h.storage == nil {
		return loaded
	}
	instances, _, err := h.storage.LoadWithGroups()
	if err != nil {
		return nil
	}
	return instances
}

// sessionByID finds id in instances, or nil.
func sessionByID(instances []*session.Instance, id string) *session.Instance {
	for _, inst := range instances {
		if inst != nil && inst.ID == id {
			return inst
		}
	}
	return nil
}

// conductorSendLockWait bounds how long a health alert waits for another
// send to the conductor to finish (session.SendTargetLockWait; a var so tests
// can shorten it).
var conductorSendLockWait = session.SendTargetLockWait

// stopConductorDeliveries starts no further health alert, waits up to wait
// for the one in flight (so a quit does not leave a pasted message without
// its Enter) and drops the rest: the next engine owner restates each
// watcher's state. The queue is created here if no alert made it yet: a relay
// callback still running past the engine's stop (a health alert reading the
// database, say) must find it stopped, not create it and start delivering
// after the owner lock is gone (#2530).
func (h *Home) stopConductorDeliveries(wait time.Duration) {
	h.deliveryQueue().stop(wait)
}

// conductorPane returns the session id and tmux session of the named
// conductor, or a nil session when that conductor is not loaded or has no
// tmux session. Alerts look it up off the UI goroutine while Update may
// rewrite h.instances, so the lookup holds the read lock for the whole scan.
// A headless Home reads the sessions from storage instead (#2530).
func (h *Home) conductorPane(conductorName string) (string, *tmux.Session) {
	id, _, ts := h.conductorTarget(conductorName)
	return id, ts
}

// conductorTarget is conductorPane plus the conductor's tool, which picks
// the input gate its delivery is typed through.
func (h *Home) conductorTarget(conductorName string) (string, string, *tmux.Session) {
	if h.headless {
		return h.conductorPaneFromStorage(conductorName)
	}
	h.instancesMu.RLock()
	defer h.instancesMu.RUnlock()
	return findConductorTarget(h.instances, conductorName)
}

// conductorPaneFromStorage looks a conductor up for a headless
// (`web --no-tui`) engine owner, which runs no Bubble Tea loop to load
// h.instances (#2530). It reads the sessions from storage on every delivery
// and leaves h.instances alone: replacing them here
// (HydrateInstancesFromStorage) could swap the registry under a web mutation
// in progress (WebMutator.beginHeadlessTx), and a conductor restarted since
// the last delivery is found under its current tmux session.
func (h *Home) conductorPaneFromStorage(conductorName string) (string, string, *tmux.Session) {
	if h.storage == nil {
		return "", "", nil
	}
	instances, _, err := h.storage.LoadWithGroups()
	if err != nil {
		uiLog.Warn("watcher_delivery_conductor_lookup_failed",
			slog.String("conductor_session", session.ConductorSessionTitle(conductorName)),
			slog.String("error", err.Error()))
		return "", "", nil
	}
	return findConductorTarget(instances, conductorName)
}

// configuredToolPane is a conductor's tmux session that reports the tool its
// instance is configured with, so delivery reads that agent's composer even
// when the launch command names a wrapper.
type configuredToolPane struct {
	*tmux.Session
	tool string
}

func (p configuredToolPane) DetectTool() string { return p.tool }

// conductorToolPane wraps ts with the configured tool of the conductor
// instance id. When the instance is not loaded (a headless owner, a lookup
// race) ts is returned as is and answers from its launch command.
func (h *Home) conductorToolPane(id string, ts *tmux.Session) guardableConductorPane {
	if !h.headless {
		h.instancesMu.RLock()
		inst := sessionByID(h.instances, id)
		h.instancesMu.RUnlock()
		if inst != nil && inst.Tool != "" {
			return configuredToolPane{Session: ts, tool: inst.Tool}
		}
	}
	return ts
}

// findConductorTarget returns the id, tool and tmux session of the
// non-archived conductor named conductorName, or a nil session when there is
// none or it has no tmux session. The stored conductor name wins over the
// title, so a decorated or renamed conductor still receives its deliveries.
// An archived session keeps the conductor's identity but is not the
// conductor any more, and it may come before the live one.
func findConductorTarget(instances []*session.Instance, conductorName string) (string, string, *tmux.Session) {
	for _, inst := range instances {
		// Title and ArchivedAt are written under the instance's own lock
		// (SetTitleThreadSafe, SetArchivedAtThreadSafe), not instancesMu:
		// renames, title sync, archive and restart run off the UI goroutine.
		if !inst.IsConductorNamed(conductorName, inst.GetTitleThreadSafe()) || inst.IsArchived() {
			continue
		}
		if ts := inst.GetTmuxSession(); ts != nil && ts.TmuxName() != "" {
			return inst.ID, inst.Tool, ts
		}
		return "", "", nil
	}
	return "", "", nil
}

// deliverToConductorPane sends msg into a conductor's tmux pane and verifies it
// was actually submitted, then returns. A raw single
// `send-keys <msg> Enter` races the inner agent's input handler: tmux 3.2+ wraps the
// literal text in bracketed-paste markers (\e[200~…\e[201~) and the trailing
// Enter lands in the same PTY buffer as the paste-end marker, so async TUIs
// (Ink/Node.js, curses, ratatui) can swallow it — the message is typed into the composer but never sent. That
// is exactly how routed messages get silently dropped once this native
// send-keys path is the sole delivery route (no external bridge).
//
// Two layers, agent-agnostic where possible:
//   - SendKeysAndEnter separates the literal text from a delayed Enter, which
//     fixes the paste/Enter race for any bracketed-paste TUI.
//   - A verify loop confirms submission. The tool-agnostic signal is the
//     session status flipping to "active" (the status detector handles both
//     claude and codex), proving the agent accepted the input and began work.
//     For an introspectable composer (claude's prompt marker) it additionally
//     re-presses Enter while the message is still shown unsent and treats a
//     cleared composer as submitted. A pane whose composer cannot be
//     identified gets no fallback Enter (#3660).
//
// Best-effort: returns an error only when no submission signal is seen within
// the budget, so the caller can log the drop instead of failing silently.
// Intended to run inside a goroutine.
//
// Issue #1409: delivery is composer-guarded — a pane whose composer holds a
// half-typed operator draft is held briefly, then refused without modifying it.
//
// Every key, the paste, the Enter and every retry Enter, goes through the
// input gate for tool (send.Gated): one pinned pane, captured and judged
// immediately before each batch. A pane that shows anything but the
// conductor's composer, a trust or approval menu included, gets no keys
// (PR #3619).
func deliverToConductorPane(p guardableConductorPane, tool, msg string) error {
	return deliverToConductorPaneGated(p, tool, msg, conductorComposerGuardOptions(), 40, 250*time.Millisecond)
}

// deliverToConductorPaneGated is deliverToConductorPane with the guard and
// verify budgets exposed for tests.
//
// Both send guards apply: the input gate (#3619) judges the pane before
// every write, and the verify loop (#3660) reads the conductor tool's own
// composer and never presses a blind Enter. The gated pane reports the same
// tool to that loop (gatedToolPane), so both read the pane as one agent; an
// empty tool falls back to what p reports (configuredToolPane, or the launch
// command). Either guard refusing means no key.
func deliverToConductorPaneGated(p guardableConductorPane, tool, msg string, guardOpts send.ComposerGuardOptions, maxChecks int, checkDelay time.Duration) error {
	if tool == "" {
		tool = conductorPaneTool(p)
	}
	return deliverToConductorPaneGuarded(gatedToolPane{GatedPane: session.GatedPane(p, tool), tool: tool}, msg, guardOpts, maxChecks, checkDelay)
}

// gatedToolPane is a conductor's input-gated pane that reports the
// conductor's tool, so the composer reader and dialog checks of the verify
// loop match the gate's family.
type gatedToolPane struct {
	*send.GatedPane
	tool string
}

func (p gatedToolPane) DetectTool() string { return p.tool }

// clearConductorAndHeartbeat rechecks the composer independently for each
// delivery. A failed clear must never be followed by a heartbeat.
func clearConductorAndHeartbeat(deliver func(string) error, heartbeat string, settle time.Duration) error {
	if err := deliver("/clear"); err != nil {
		return err
	}
	if settle > 0 {
		time.Sleep(settle)
	}
	return deliver(heartbeat)
}

// conductorComposerGuardOptions are the production bounds of the watcher/
// health-alert composer guard. Dispatch runs in a goroutine, so a generous
// 5s hold costs nothing on the UI thread; the guard is a single pane capture
// when the composer is empty.
func conductorComposerGuardOptions() send.ComposerGuardOptions {
	return send.ComposerGuardOptions{
		HoldWait:     5 * time.Second,
		PollInterval: 250 * time.Millisecond,
		ClearWait:    time.Second,
		Strip:        tmux.StripANSI,
	}
}

// deliverToConductorPaneGuarded waits for operator input to clear naturally.
// If it remains or cannot be read, refuse before sending any input. The
// composer is read with the conductor tool's own reader (conductorDraftReader)
// unless guardOpts names one.
func deliverToConductorPaneGuarded(p guardableConductorPane, msg string, guardOpts send.ComposerGuardOptions, maxChecks int, checkDelay time.Duration) error {
	tool := conductorPaneTool(p)
	if guardOpts.Draft == nil {
		guardOpts.Draft = conductorDraftReader(tool)
	}
	guard := send.GuardComposerDraft(p, guardOpts)
	if guard.Refused {
		return fmt.Errorf("message not sent: composer is occupied or unreadable; existing draft preserved")
	}
	// guard.ComposerPasteMarkerFree is the #1777 provenance the verify loop
	// needs: the guard's pre-send capture saw a composer with no
	// "[Pasted text …]" marker, so a marker seen during verification is the
	// collapsed rendering of OUR framed multi-line payload (issue #1855).
	return deliverToConductorPaneForTool(p, tool, msg, guard.ComposerPasteMarkerFree, maxChecks, checkDelay)
}

// toolNamedPane is a pane that knows which agent runs in it. *tmux.Session
// answers from its launch command; sendToConductor wraps it with the
// conductor instance's configured tool.
type toolNamedPane interface {
	DetectTool() string
}

// conductorPaneTool is the agent running in p, or "" when p cannot say
// (read as Claude, the default conductor agent).
func conductorPaneTool(p any) string {
	if t, ok := p.(toolNamedPane); ok {
		return t.DetectTool()
	}
	return ""
}

// conductorDraftReader reads the composer of the conductor's own agent, as
// the CLI's composerDraftReaderFor does: pi's editor box is two plain rules
// with no prompt marker, which Claude's reader reports as an unreadable
// frame, and Codex has its own reader (#2536).
func conductorDraftReader(tool string) send.ComposerDraftReader {
	switch {
	case tool == session.ConductorAgentPi:
		return send.PiComposerDraft
	case tool != "" && !session.IsClaudeCompatible(tool) && session.IsCodexCompatible(tool):
		return send.CodexComposerDraft
	}
	return send.ComposerDraft
}

// conductorPane is the slice of *tmux.Session that reliable delivery needs.
// Declaring it as an interface keeps the verify-retry loop unit-testable with a
// fake pane (mirrors the sendRetryTarget interface used by the CLI send path).
type conductorPane interface {
	SendKeysAndEnter(string) error
	SendEnter() error
	CapturePaneFresh() (string, error)
	GetStatus() (string, error)
}

// guardableConductorPane extends conductorPane with the surfaces the #1409
// composer guard needs. *tmux.Session satisfies it.
type guardableConductorPane interface {
	conductorPane
}

// deliverToConductorPaneAttributed is deliverToConductorPane with the verify
// budget exposed for tests and the #1777 paste-marker provenance explicit;
// production callers use the default budget (~10s). ownPasteMarker carries
// the caller's pre-send observation that the composer held no "[Pasted text …]"
// marker, which is what makes a marker seen during verification attributable
// to this delivery's own bracketed-paste collapse (issue #1855) rather than
// to a foreign paste parked in the composer.
func deliverToConductorPaneAttributed(p conductorPane, msg string, ownPasteMarker bool, maxChecks int, checkDelay time.Duration) error {
	return deliverToConductorPaneForTool(p, conductorPaneTool(p), msg, ownPasteMarker, maxChecks, checkDelay)
}

// pressAgain presses Enter once more while still accepts the pane in a look right
// before the key. A pane it does not accept gets no key, which is no error.
func pressAgain(p conductorPane, still func(raw string) bool) error {
	last, ok := p.(interface{ SendEnterLast(func() error) error })
	if !ok {
		return p.SendEnter()
	}
	gone := false
	err := last.SendEnterLast(func() error {
		raw, err := p.CapturePaneFresh()
		if gone = err != nil || !still(raw); gone {
			return errors.New("the input box does not hold the message any more")
		}
		return nil
	})
	if gone {
		return nil
	}
	return err
}

// deliverToConductorPaneForTool types msg and confirms it was submitted.
//
// It re-presses Enter only when the pane positively shows the conductor's
// composer holding the text it just typed, and never while a dialog, picker
// or permission prompt is on screen: Enter there picks the highlighted
// option ("1. Yes"). A pane it cannot read that way (no composer it can
// identify, a frame that is not the composer, a dialog) gets no key at all:
// the loop keeps looking until the budget runs out, then reports the
// message as not confirmed and leaves whatever was typed where it is.
func deliverToConductorPaneForTool(p conductorPane, tool, msg string, ownPasteMarker bool, maxChecks int, checkDelay time.Duration) error {
	if err := p.SendKeysAndEnter(msg); err != nil {
		return err
	}
	attrib := send.EnterAttribution{Message: msg, OwnPasteMarker: ownPasteMarker}
	sawUnsent := false
	for i := 0; i < maxChecks; i++ {
		if checkDelay > 0 {
			time.Sleep(checkDelay)
		}

		// Tool-agnostic success: the status detector recognizes claude and codex
		// "active", so a transition to active proves the Enter was accepted and
		// the agent began processing the message.
		if status, err := p.GetStatus(); err == nil && status == "active" {
			return nil
		}

		raw, err := p.CapturePaneFresh()
		if err != nil {
			continue
		}
		content := tmux.StripANSI(raw)
		if conductorDialogOpen(tool, content) {
			// A dialog or picker owns the keyboard: Enter would answer it.
			// Wait for it to close; never press.
			continue
		}

		if !conductorReadsClaudeComposer(tool) {
			// Pi and Codex: read the box with the tool's own reader.
			draft, visible := conductorDraftReader(tool)(raw, tmux.StripANSI)
			// What the box shows as typed: Codex's input rows without its
			// footer, which Codex 0.167 draws after a blank row.
			typed := draft
			if tool != session.ConductorAgentPi {
				typed, _ = send.CodexComposerInput(raw, tmux.StripANSI)
			}
			switch {
			case !visible:
				// No composer identified: no key.
			case send.DraftIsOurMessage(typed, msg):
				sawUnsent = true
				if err := pressAgain(p, func(raw string) bool {
					draft, visible := conductorDraftReader(tool)(raw, tmux.StripANSI)
					if tool != session.ConductorAgentPi {
						draft, _ = send.CodexComposerInput(raw, tmux.StripANSI)
					}
					return visible && send.DraftIsOurMessage(draft, msg)
				}); err != nil {
					return fmt.Errorf("retry enter: %w", err)
				}
			case draft == "":
				// The box is shown empty: our message left it.
				return nil
			}
			continue
		}

		if send.ComposerFrameRejected(content) {
			// Border lines that are not Claude's composer: the input box
			// cannot be located, so neither an Enter nor a "submitted"
			// reading can be trusted.
			continue
		}
		switch {
		case send.ComposerHoldsUnsentMessage(raw, msg, tmux.StripANSI):
			// The composer still holds the message: the trailing Enter was
			// swallowed, so re-press it. Surface a tmux rejection
			// immediately rather than letting it masquerade as a timeout. A
			// prompt suggestion that echoes msg is not our stuck message: it
			// falls through to the "composer rendered" arm, never an Enter.
			sawUnsent = true
			if err := pressAgain(p, func(raw string) bool {
				return attrib.BoxShowsOurs(send.Captured(raw), tmux.StripANSI)
			}); err != nil {
				return fmt.Errorf("retry enter: %w", err)
			}
		case conductorComposerHoldsPasteMarker(raw):
			// The composer holds a "[Pasted text …]" marker instead of the
			// message body. Since the transport frames every multi-line
			// payload as a bracketed paste (issue #1855), this is the NORMAL
			// delivered-but-unsubmitted shape of our own send — but only
			// provenance can say so, because the marker hides the content.
			// NudgeEnter presses Enter only when the collapse is attributable
			// (ownPasteMarker); otherwise it withholds, this case confirms
			// nothing, and the loop times out honestly.
			if attrib.NudgeEnter(p, send.Captured(raw), tmux.StripANSI) {
				sawUnsent = true
			}
		case sawUnsent || send.HasCurrentComposerPrompt(content):
			// The composer previously held the message and is now clear, or a
			// composer is rendered without our message: submitted.
			return nil
		}
		// Otherwise no composer is identified (#3660): no blind Enter. The
		// delayed Enter of SendKeysAndEnter is the only one such a pane gets;
		// the status signal above still confirms it.
	}
	return fmt.Errorf("watcher dispatch not confirmed submitted (status never active, composer still pending) after %s", time.Duration(maxChecks)*checkDelay)
}

// conductorComposerHoldsPasteMarker reports a paste marker inside a visible
// Claude composer. It does not fall back to the whole pane: with no composer
// identified there is nothing an Enter may be pressed into.
func conductorComposerHoldsPasteMarker(raw string) bool {
	draft, visible := send.ComposerDraft(raw, tmux.StripANSI)
	return visible && draft != send.ComposerFrameUnreadable && send.HasUnsentPastedPrompt(draft)
}

// conductorDialogOpen reports a selection dialog, picker or permission prompt
// at the bottom of the pane (stripped content): a highlighted numbered option,
// an "Enter to confirm" / "Esc to cancel" footer, or the tool's interactive
// menu substate. Claude's menu detector always runs: a wrapped Claude
// conductor can report its tool as "shell".
//
// For a Claude-read pane whose bottom-most frame is Claude's composer
// (send.ComposerBounds), the transcript above the frame is output: it may
// show dialog text (Claude's session survey, a reply quoting "❯ 1. Yes" or
// "Esc to cancel") while the composer owns the keyboard. So the dialog
// checks read the frame and what is drawn under it, plus only the rows
// above it that a dialog draws itself (dialogChromeRow). A numbered option
// anywhere under the frame is a dialog. A dialog drawn in place of the
// composer leaves no valid frame, and the whole pane is read as before.
func conductorDialogOpen(tool, content string) bool {
	if conductorReadsClaudeComposer(tool) {
		lines := strings.Split(content, "\n")
		if top, bottom := send.ComposerBounds(lines); top >= 0 {
			for _, row := range lines[bottom+1:] {
				if numberedOptionRow.MatchString(row) {
					// A dialog's option under the frame: the frame is
					// drawn inside a dialog, not Claude's composer.
					return true
				}
			}
			for _, row := range lines[max(0, top-dialogChromeReach):top] {
				if dialogChromeRow(row) {
					// The frame sits right under a dialog's own rows.
					return true
				}
			}
			content = strings.Join(lines[top:], "\n")
		}
	}
	if send.DialogOpen(content) || session.InteractiveMenuOpen(session.ConductorAgentClaude, content) {
		return true
	}
	return tool != "" && tool != session.ConductorAgentClaude && session.InteractiveMenuOpen(tool, content)
}

// numberedOptionRow is a dialog's numbered option, highlighted or not
// ("❯ 1. Yes", "   2. No, and tell Claude what to do differently"). Claude
// draws none under its composer.
var numberedOptionRow = regexp.MustCompile(`^[\s\x{00a0}]*(?:[❯›][\s\x{00a0}]*)?\d+\.\s`)

// dialogChromeReach is how far above the composer frame dialogChromeRow
// looks: a tall AskUserQuestion's highlighted option sits up to about 20
// rows above its bottom.
const dialogChromeReach = 24

// dialogChromeRow reports a row drawn by a dialog itself, not by a reply in
// the transcript: a highlighted numbered option at the dialog's indent of at
// most one column (" ❯ 1. Yes"), or a row that starts with a key hint
// ("Enter to confirm · Esc to cancel") at an indent of at most two. Reply
// text starts with "⏺ " or continues two columns in, so a reply that quotes
// a highlighted option, or quotes the hint inside a sentence, is not one.
func dialogChromeRow(row string) bool {
	t := strings.TrimLeft(row, " ")
	indent := len(row) - len(t)
	if indent <= 1 && numberedOptionRow.MatchString(t) && (strings.HasPrefix(t, "❯") || strings.HasPrefix(t, "›")) {
		return true
	}
	l := strings.ToLower(t)
	return indent <= 2 && (strings.HasPrefix(l, "enter to ") || strings.HasPrefix(l, "esc to "))
}

// conductorReadsClaudeComposer reports a conductor whose composer is read
// with Claude's reader: anything but pi and Codex (conductorDraftReader).
func conductorReadsClaudeComposer(tool string) bool {
	return tool != session.ConductorAgentPi && (tool == "" || session.IsClaudeCompatible(tool) || !session.IsCodexCompatible(tool))
}

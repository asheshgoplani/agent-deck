package session

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// One reconciliation turn, not a replay of previous user messages or inbox
// records. The conductor retains responsibility for checking durable receipts
// before it resumes any side effect.
const conductorRecoveryMessage = "[CONDUCTOR RECOVERY] Run one bounded recovery turn: drain your durable inbox with agent-deck inbox drain self --json; read ./state.json and saved task/handoff records; reconcile them with live child sessions and external completion receipts. Continue only already-authorized unfinished work. Do not repeat completed actions, resend delivered messages, or relaunch work already running. Preserve completion/dedup records. Report blockers; if nothing actionable remains, wait."

// IsConductorRecoveryMessage reports the text of an input box that begins with the
// recovery message.
func IsConductorRecoveryMessage(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), "[CONDUCTOR RECOVERY] ")
}

const conductorRecoveryReadyTimeout = 60 * time.Second

// conductorRecoveryTarget is the conductor's pane behind the input gate
// (send.Gated): every key the recovery types goes to one pinned pane, judged
// immediately before each batch.
type conductorRecoveryTarget struct{ pane *send.GatedPane }

// CapturePaneFresh trims terminal padding, not meaningful rows: small fresh
// prompts can be followed by more blank rows than the shared composer scan
// window.
func (t conductorRecoveryTarget) CapturePaneFresh() (string, error) {
	raw, err := t.pane.CapturePaneFresh()
	return strings.TrimRight(raw, " \t\r\n"), err
}

// ConductorRecoveryWarning reports a recovery failure separately from a
// successful process spawn, so callers still persist the new lifecycle state.
func (i *Instance) ConductorRecoveryWarning() string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.conductorRecoveryWarning
}

func (i *Instance) recoverConductorAfterSpawn() {
	err := i.wakeConductorAfterSpawn()
	warning := ""
	if err != nil {
		warning = err.Error()
	}
	i.mu.Lock()
	i.conductorRecoveryWarning, i.firstMessageWarning = warning, ""
	i.mu.Unlock()
	if err != nil {
		sessionLog.Warn("conductor_recovery_incomplete", slog.String("instance_id", i.ID), slog.String("reason", warning))
	}
}

// Synchronous under the spawn lock: no CLI-exit race or second generation
// replacing this target during delivery. No inbox records are consumed here.
func (i *Instance) wakeConductorAfterSpawn() error {
	if !i.IsConductor {
		return nil
	}
	if i.skipRecoveryTurn {
		sessionLog.Info("conductor_recovery_skipped", slog.String("instance_id", i.ID), slog.String("reason", "idle build refresh"))
		return nil
	}
	if !conductorRecoveryTurnEnabled() {
		sessionLog.Info("conductor_recovery_disabled", slog.String("instance_id", i.ID))
		return nil
	}
	if !IsClaudeCompatible(i.Tool) && !IsCodexCompatible(i.Tool) {
		return fmt.Errorf("conductor process started but recovery was not sent: %s has no verified empty-composer guard", i.Tool)
	}
	if i.tmuxSession == nil {
		return fmt.Errorf("conductor process started but recovery target is unavailable")
	}
	lock, err := AcquireSendLock(i.ID, 5*time.Second)
	if err != nil {
		return fmt.Errorf("conductor process started but recovery send lock failed: %w", err)
	}
	defer lock.Release()
	target := conductorRecoveryTarget{GatedPane(i.tmuxSession, i.Tool)}
	if err := waitForConductorRecoveryPrompt(target, i.Tool, conductorRecoveryReadyTimeout); err != nil {
		return fmt.Errorf("conductor process started but recovery was not sent: %w", err)
	}
	// Recheck the pane immediately before input. Never clear a draft or send an
	// interrupt.
	draft := send.ComposerDraftReader(send.ComposerDraft)
	if IsCodexCompatible(i.Tool) {
		draft = send.CodexComposerDraft // every row in the box is someone's text
	}
	guard := send.GuardComposerDraft(target, send.ComposerGuardOptions{Strip: tmux.StripANSI, Draft: draft})
	if guard.Refused {
		return fmt.Errorf("conductor process started but recovery was not sent: composer occupied or unreadable")
	}
	raw, err := target.CapturePaneFresh()
	if err != nil || !conductorRecoveryPromptSafe(i.Tool, raw) {
		return fmt.Errorf("conductor process started but recovery was not sent: no safe empty composer")
	}
	// Verify the complete bounded body BEFORE Enter. If a remount swallows
	// bytes, leave the draft untouched and report uncertainty, never retype it.
	message := conductorRecoveryMessage + " Recovery token: " + GenerateID() + "."
	//
	// The first Enter needs the composer itself to hold exactly the body
	// (classifyConductorRecoveryComposer), not the body anywhere on the
	// screen: a menu that echoes it is not the composer.
	err = target.pane.SendKeysAndEnterChecked(message, target.CapturePaneFresh, conductorRecoveryFirstEnterCheck(target, i.Tool, message))
	var refused *send.InputBoundaryError
	switch atGate := errors.As(err, &refused); {
	case err == nil:
	case target.pane.EnterPressed():
		return fmt.Errorf("conductor process started but recovery is not confirmed: Enter was pressed; look at the session before you send it again: %w", err)
	case atGate && !refused.Typed:
		return fmt.Errorf("conductor process started but recovery was not sent: %w", err)
	case atGate, errors.Is(err, errRecoveryNotWhole):
		return fmt.Errorf("conductor process started but recovery is typed, not submitted: %w; press Enter in the session to send it, or clear it", err)
	default:
		return fmt.Errorf("conductor process started but recovery submission is uncertain (not retried): %w", err)
	}
	return confirmConductorRecoverySubmitted(target, i.Tool, message)
}

var errRecoveryNotWhole = errors.New("the input box did not show exactly the message, so no Enter was pressed")

// conductorRecoveryFirstEnterCheck is the check before the recovery's first
// Enter: the composer itself must hold exactly the body
// (classifyConductorRecoveryComposer), not the body somewhere on the screen.
// Text echoed in a menu or the transcript is not the composer. The composer must
// go on holding it for conductorRecoveryWritten.
func conductorRecoveryFirstEnterCheck(target send.ComposerGuardTarget, tool, message string) tmux.PostPasteCheck {
	return func(raw string, captureErr error) (bool, error) {
		var since time.Time
		for start := time.Now(); ; raw, captureErr = target.CapturePaneFresh() {
			holds := captureErr == nil && classifyConductorRecoveryComposer(tool, raw, nil, message) == recoveryComposerHoldsBody
			switch {
			case !holds:
				since = time.Time{}
			case since.IsZero():
				since = time.Now()
			case time.Since(since) >= conductorRecoveryWritten:
				return true, nil
			}
			if time.Since(start) >= conductorRecoveryWriteLimit {
				if captureErr != nil {
					return false, captureErr
				}
				return false, errRecoveryNotWhole
			}
			time.Sleep(conductorRecoveryClearPoll)
		}
	}
}

// Bounds for confirming the recovery turn left the composer. Variables so
// tests can shorten them.
var (
	conductorRecoveryClearWindow = 5 * time.Second
	conductorRecoveryStill       = time.Second
	conductorRecoveryStillLimit  = 5 * time.Second
	conductorRecoveryWritten     = 300 * time.Millisecond
	conductorRecoveryWriteLimit  = 5 * time.Second
	conductorRecoveryClearPoll   = 100 * time.Millisecond
)

type conductorRecoveryComposerState int

const (
	recoveryComposerUnreadable conductorRecoveryComposerState = iota
	recoveryComposerEmpty
	recoveryComposerHoldsBody
	recoveryComposerOther
)

// confirmConductorRecoverySubmitted waits for the verified recovery body to
// leave the composer (issue #3062). An empty composer proves it was submitted
// or queued. The body got its one Enter; a composer that still shows it after
// the clear window, holds anything else or is unreadable is reported as
// uncertain.
func confirmConductorRecoverySubmitted(target send.ComposerGuardTarget, tool, message string) error {
	deadline := time.Now().Add(conductorRecoveryClearWindow)
	state := recoveryComposerUnreadable
	for time.Now().Before(deadline) {
		time.Sleep(conductorRecoveryClearPoll)
		raw, err := target.CapturePaneFresh()
		if state = classifyConductorRecoveryComposer(tool, raw, err, message); state == recoveryComposerEmpty {
			return nil
		}
	}
	switch state {
	case recoveryComposerHoldsBody:
		return fmt.Errorf("conductor process started but recovery is not confirmed: Enter was pressed and the input box still showed the message; look at the session before you send it again")
	case recoveryComposerOther:
		return fmt.Errorf("conductor process started but recovery submission is uncertain (not retried): composer holds other input")
	default:
		return fmt.Errorf("conductor process started but recovery submission is uncertain (not retried): composer unreadable")
	}
}

// classifyConductorRecoveryComposer reads one fresh frame. Only a composer
// whose whole content is the verified recovery body still holds it.
func classifyConductorRecoveryComposer(tool, raw string, captureErr error, message string) conductorRecoveryComposerState {
	if captureErr != nil {
		return recoveryComposerUnreadable
	}
	draft, visible := conductorRecoveryReader(tool)(raw, tmux.StripANSI)
	if !visible {
		return recoveryComposerUnreadable
	}
	if draft == "" {
		return recoveryComposerEmpty
	}
	if IsCodexCompatible(tool) {
		if codexComposerIsBody(raw, message) {
			return recoveryComposerHoldsBody
		}
		return recoveryComposerOther
	}
	if conductorRecoveryComposerIsBody(tmux.StripANSI(raw), draft, message) {
		return recoveryComposerHoldsBody
	}
	return recoveryComposerOther
}

// conductorRecoveryComposerIsBody compares whitespace-insensitively, since
// the pane wraps the long body. A framed composer yields the whole body as
// the draft. Without a frame the draft is only the prompt line, so the text
// from that line to the bottom of the pane must be the body and nothing else.
func conductorRecoveryComposerIsBody(content, draft, message string) bool {
	compact := func(s string) string { return strings.Join(strings.Fields(s), "") }
	want := compact(message)
	if compact(draft) == want {
		return true
	}
	lines := strings.Split(content, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimLeft(lines[i], " \t")
		for _, marker := range []string{"❯", "›"} {
			if strings.HasPrefix(trimmed, marker) {
				tail := trimmed[len(marker):] + "\n" + strings.Join(lines[i+1:], "\n")
				return compact(tail) == want
			}
		}
	}
	return false
}

// conductorRecoveryTurnEnabled reads [conductor].recovery_turn. An unreadable
// config keeps the default (on), matching how the rest of the conductor
// settings fall back.
func conductorRecoveryTurnEnabled() bool {
	cfg, err := LoadUserConfig()
	if err != nil || cfg == nil {
		return true
	}
	return cfg.Conductor.RecoveryTurnEnabled()
}

func conductorRecoveryPromptSafe(tool, raw string) bool {
	draft, visible := conductorRecoveryReader(tool)(raw, tmux.StripANSI)
	if !visible || draft != "" {
		return false
	}
	if IsClaudeCompatible(tool) {
		tool = "claude"
	}
	if IsCodexCompatible(tool) {
		tool = "codex"
	}
	detector := tmux.NewPromptDetector(tool)
	content := tmux.StripANSI(raw)
	if !detector.HasPrompt(content) {
		return false
	}
	switch detector.ClassifySubstate(content) {
	case tmux.SubstateNone, tmux.SubstateIdleAtEmptyPrompt:
		return true
	default:
		return false
	}
}

// A wall-clock deadline (rather than a poll-count budget) also bounds slow
// tmux captures. Require three consecutive fresh empty frames after startup, and
// a screen that stands still: Claude can draw its screen anew right after a
// restart and drop an Enter that comes in then (issue #3062). A screen that never
// stands still, with a clock on it, is taken after conductorRecoveryStillLimit.
// Somebody's draft refuses once the same one has shown in three looks in a row; a
// draft that changes is never taken for an empty box.
func waitForConductorRecoveryPrompt(target send.ComposerGuardTarget, tool string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	ready, last := 0, ""
	occupied, held := 0, "" // looks in a row that showed held in the input box
	var since, still time.Time
	for time.Now().Before(deadline) {
		raw, err := target.CapturePaneFresh()
		if err == nil {
			if draft, visible := conductorRecoveryReader(tool)(raw, tmux.StripANSI); visible && draft != "" {
				// A half-drawn screen can end in an old message of the conversation,
				// which reads like a draft. Claude's draft stands in a frame.
				ready = 0
				switch {
				case IsClaudeCompatible(tool) && !send.ComposerFramed(tmux.StripANSI(raw)):
					occupied = 0
				case occupied > 0 && draft == held:
					occupied++
				default:
					occupied, held = 1, draft
				}
				if occupied >= 3 {
					return fmt.Errorf("composer occupied")
				}
				time.Sleep(200 * time.Millisecond)
				continue
			}
			occupied = 0
			detectorTool := tool
			if IsClaudeCompatible(tool) {
				detectorTool = "claude"
			}
			if IsCodexCompatible(tool) {
				detectorTool = "codex"
			}
			if tmux.NewPromptDetector(detectorTool).ClassifySubstate(tmux.StripANSI(raw)) == tmux.SubstateInteractiveMenu {
				return fmt.Errorf("interactive menu requires operator input")
			}
			if conductorRecoveryPromptSafe(tool, raw) {
				if ready++; ready == 1 {
					since = time.Now()
				}
				if ready == 1 || raw != last {
					last, still = raw, time.Now()
				}
			} else {
				ready = 0
			}
			if ready >= 3 && (time.Since(still) >= conductorRecoveryStill || time.Since(since) >= conductorRecoveryStillLimit) {
				return nil
			}
		} else {
			ready, occupied = 0, 0
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("no safe empty composer within %s", timeout)
}

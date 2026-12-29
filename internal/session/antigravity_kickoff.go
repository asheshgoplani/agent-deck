package session

import (
	"fmt"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
)

// An Antigravity kickoff belongs to the pane process launched for it.
// A respawn can reuse the pane and a later process can reuse the PID.
var kickoffRun = func(i *Instance) string {
	ts := i.GetTmuxSession()
	if ts == nil || ts.IsPaneDead() {
		return ""
	}
	pane, err := ts.PinPane()
	if err != nil {
		return ""
	}
	pid, err := ts.PrimaryPanePID()
	if err != nil {
		return ""
	}
	start := restartProcessStart(pid)
	if start == "" {
		return ""
	}
	return fmt.Sprintf("%s/%d/%s", pane.ID(), pid, start)
}

// KickoffRun is set only while the queued start sink accepts a deferred
// kickoff. Normal group-queued starts can wait for a future spawn.
func (i *Instance) KickoffRun() string { return i.kickoffRun }

// KickoffHold is checked by the worker and by the input gate before each batch.
func (i *Instance) KickoffHold(run string) string {
	if !IsAntigravityCompatible(i.Tool) || run == "" || kickoffRun(i) != run {
		return "Antigravity exited or the launch changed"
	}
	return ""
}

var kickoffNow = time.Now

// Only a launch message can be deferred. In particular /fork must finish
// synchronously before any prompt can be sent to a child.
func (i *Instance) sendStartMessage(message string) error {
	if !IsAntigravityCompatible(i.Tool) {
		return i.sendMessageWhenReady(message)
	}
	run := kickoffRun(i)
	if run == "" {
		return fmt.Errorf("cannot identify the Antigravity launch; first message not sent")
	}
	// Keep the usual readiness budget. Bound each poll so a dead pane does
	// not leave launch waiting for the remainder of the ten minutes.
	const poll = 5 * time.Second
	deadline := kickoffNow().Add(send.DefaultAgentReadyTimeout)
	for remaining := deadline.Sub(kickoffNow()); remaining > 0; remaining = deadline.Sub(kickoffNow()) {
		err := launchReadyWait(i.tmuxSession, PromptDetectorTool(i.Tool), min(poll, remaining), send.PromptGates{AntigravityComposer: true})
		if why := i.KickoffHold(run); why != "" {
			return fmt.Errorf("%s; first message not sent", why)
		}
		if err == nil {
			return i.sendReadyMessage(message, run)
		}
	}
	profile, dir := i.owningStore()
	if dir == "" || queuedMessageSink == nil {
		return fmt.Errorf("Antigravity composer not ready; no send queue for the first message")
	}
	i.kickoffRun = run
	defer func() { i.kickoffRun = "" }()
	if err := queuedMessageSink(profile, dir, i, message); err != nil {
		return fmt.Errorf("Antigravity composer not ready; queueing first message: %w", err)
	}
	i.noteFirstMessage("Antigravity first message queued for this launch; check the session for workspace trust, sign-in or setup prompts")
	return nil
}

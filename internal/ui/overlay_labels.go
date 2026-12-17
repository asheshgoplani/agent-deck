package ui

import (
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// overlayLabel is what the `/` search and the send-output picker draw for a
// session. title and tool are cleaned for the terminal; the stored values are
// never rewritten.
type overlayLabel struct {
	title  string
	tool   string
	status session.Status
}

// overlayLabels gives an overlay its session labels without reading an
// Instance's fields in View: a web rename (WebMutator.UpdateSession) writes
// them from another goroutine, and a status sweep holds Instance.mu as a
// writer across tmux calls (#1753). View reads the published render snapshot
// (lock-free), then a label held from the last time the overlay was filled on
// the update loop, then the session's immutable ID.
type overlayLabels struct {
	// snapshot is the Home's render snapshot (an atomic load); nil when the
	// overlay is not wired to a Home.
	snapshot func() map[string]sessionRenderState
	held     map[*session.Instance]overlayLabel
}

// fromSnapshot is the published label for inst, if the snapshot has it.
func (l *overlayLabels) fromSnapshot(inst *session.Instance) (overlayLabel, bool) {
	if l.snapshot == nil || inst == nil {
		return overlayLabel{}, false
	}
	state, ok := l.snapshot()[inst.ID]
	if !ok {
		return overlayLabel{}, false
	}
	return overlayLabel{title: state.title, tool: termtext.CleanField(state.tool), status: state.status}, true
}

// hold captures, on the update loop, a label for each item the snapshot does
// not have yet (a session added since the last refresh). It only reads a
// session whose lock is free right now, so filling an overlay never waits on
// a status sweep either; a busy one is drawn by its ID until the snapshot
// catches up.
func (l *overlayLabels) hold(items []*session.Instance) {
	l.held = nil
	for _, inst := range items {
		if inst == nil {
			continue
		}
		if _, ok := l.fromSnapshot(inst); ok {
			continue
		}
		title, tool, status, ok := inst.TryLabelsThreadSafe()
		if !ok {
			continue
		}
		if l.held == nil {
			l.held = make(map[*session.Instance]overlayLabel)
		}
		l.held[inst] = overlayLabel{title: termtext.CleanField(title), tool: termtext.CleanField(tool), status: status}
	}
}

// label is what View draws for inst. It never takes Instance.mu.
func (l *overlayLabels) label(inst *session.Instance) overlayLabel {
	if lbl, ok := l.fromSnapshot(inst); ok {
		return lbl
	}
	if lbl, ok := l.held[inst]; ok {
		return lbl
	}
	if inst == nil {
		return overlayLabel{}
	}
	return overlayLabel{title: termtext.CleanField(inst.ID)}
}

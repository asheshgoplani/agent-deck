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
	// path is the stored project path, raw; the search row cleans the tail
	// it draws. Empty when nothing was captured (snapshot without it, busy).
	path string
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
	// held is each item's fields as last copied on the update loop (raw,
	// stored values), under a lock that was free at that moment.
	held map[*session.Instance]session.DisplayFields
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
	return overlayLabel{title: state.title, tool: termtext.CleanField(state.tool), status: state.status, path: state.fields.ProjectPath}, true
}

// hold copies, on the update loop, each item's fields (title, tool, path,
// status) for the overlay to match and draw. It only reads a session whose
// lock is free right now (TryDisplayFieldsThreadSafe), so filling or
// filtering an overlay never waits on a status sweep or a web edit; a busy
// session keeps the copy held from the last pass, if any.
func (l *overlayLabels) hold(items []*session.Instance) {
	prev := l.held
	l.held = make(map[*session.Instance]session.DisplayFields, len(items))
	for _, inst := range items {
		if inst == nil {
			continue
		}
		if f, ok := inst.TryDisplayFieldsThreadSafe(); ok {
			l.held[inst] = f
		} else if f, ok := prev[inst]; ok {
			l.held[inst] = f
		}
	}
}

// searchFields is what the `/` filter matches inst on, never read from the
// Instance itself: the copy hold took on the update loop, else the render
// snapshot's, else only the session's immutable ID (a busy session the
// snapshot has not seen yet is found by its ID, which is also what View
// draws for it, and by no status word).
func (l *overlayLabels) searchFields(inst *session.Instance) session.SearchFields {
	if f, ok := l.held[inst]; ok {
		return session.SearchFields{Title: f.Title, ProjectPath: f.ProjectPath, Tool: f.Tool, Status: f.Status}
	}
	if l.snapshot != nil {
		if state, ok := l.snapshot()[inst.ID]; ok {
			f := state.fields
			return session.SearchFields{Title: f.Title, ProjectPath: f.ProjectPath, Tool: f.Tool, Status: state.status}
		}
	}
	return session.SearchFields{Title: inst.ID}
}

// label is what View draws for inst. It never takes Instance.mu.
func (l *overlayLabels) label(inst *session.Instance) overlayLabel {
	if lbl, ok := l.fromSnapshot(inst); ok {
		if f, held := l.held[inst]; held {
			lbl.path = f.ProjectPath
		}
		return lbl
	}
	if f, ok := l.held[inst]; ok {
		return overlayLabel{title: termtext.CleanField(f.Title), tool: termtext.CleanField(f.DisplayTool), status: f.Status, path: f.ProjectPath}
	}
	if inst == nil {
		return overlayLabel{}
	}
	return overlayLabel{title: termtext.CleanField(inst.ID)}
}

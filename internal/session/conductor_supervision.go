package session

import "strings"

// Issue #3781: which conductor's heartbeat counts a session.
//
// The heartbeat used to match group names (group "<name>" or "<name>/..."),
// while launch and the docs put children in a project group. A conductor then
// saw none of its children, or saw those of a conductor whose groups start
// with its own name. The rule is now, for a session that is not a conductor
// itself:
//
//  1. It belongs to the nearest conductor above it: the one it reports to
//     (reportTargetIDIn, the link its inbox records follow), directly or
//     through other workers. A link is single-valued, so no session is
//     counted twice.
//  2. A session with no conductor above it keeps the group rule: it belongs to
//     the conductor its top-level group is named after.
//
// `conductor heartbeat-tick` asks Counts; the Python bridge reads the same
// answer from supervised_by in `list --json`, so the two cannot drift apart.

// maxSupervisionDepth bounds the walk up the links; links are a few levels
// deep, a longer chain is a loop.
const maxSupervisionDepth = 32

// ConductorSupervision answers the question for one profile's sessions.
type ConductorSupervision struct {
	byID       map[string]*Instance
	conductors map[string]string // session ID -> conductor name
	names      map[string]bool
}

// NewConductorSupervision indexes instances, all sessions of one profile
// (archived ones included: a link may lead through them).
func NewConductorSupervision(instances []*Instance) *ConductorSupervision {
	s := &ConductorSupervision{
		byID:       make(map[string]*Instance, len(instances)),
		conductors: map[string]string{},
		names:      map[string]bool{},
	}
	for _, inst := range instances {
		if inst == nil {
			continue
		}
		s.byID[inst.ID] = inst
		// Flagged sessions retain their identity across rename and archival.
		// Superseded parents still route their descendants to the same name.
		if name := inst.ListedConductorName(); name != "" {
			s.conductors[inst.ID] = name
			s.names[name] = true
		}
	}
	// Only use a canonical legacy title when no flagged identity exists.
	// A decorated worker or second instance is never a fallback supervisor.
	for _, inst := range instances {
		if inst == nil || inst.IsConductor {
			continue
		}
		title := inst.GetTitleThreadSafe()
		name := ConductorNameFromTitle(title)
		if name == "" || s.names[name] || title != ConductorSessionTitle(name) || !IsConductorSetup(name) {
			continue
		}
		if FindConductorInstance(instances, name) == inst {
			s.conductors[inst.ID] = name
			s.names[name] = true
		}
	}
	return s
}

// Counts reports whether the heartbeat of the named conductor counts inst.
// Archived sessions and conductors never count.
func (s *ConductorSupervision) Counts(name string, inst *Instance) bool {
	return name != "" && s.supervisor(inst) == name && !inst.IsArchived()
}

// ListedSupervisor is the supervised_by value of a session listing: the
// conductor inst belongs to, or "" when the profile has none for it. Archived
// sessions keep theirs, the listing marks them as archived.
func (s *ConductorSupervision) ListedSupervisor(inst *Instance) string {
	if len(s.names) == 0 {
		return ""
	}
	if name := s.supervisor(inst); s.names[name] {
		return name
	}
	return ""
}

func (s *ConductorSupervision) supervisor(inst *Instance) string {
	if inst == nil || s.conductors[inst.ID] != "" {
		return ""
	}
	if name := s.conductorAbove(inst, func(i *Instance) string { return i.reportTargetIDIn(s.byID) }); name != "" {
		return name
	}
	// The launcher was detached from the conductor, the worker's own parent
	// link was not.
	if name := s.conductorAbove(inst, func(i *Instance) string { return strings.TrimSpace(i.ParentSessionID) }); name != "" {
		return name
	}
	top, _, _ := strings.Cut(inst.GroupPath, "/")
	return top
}

func (s *ConductorSupervision) conductorAbove(inst *Instance, up func(*Instance) string) string {
	for range maxSupervisionDepth {
		inst = s.byID[up(inst)]
		if inst == nil {
			return ""
		}
		if name := s.conductors[inst.ID]; name != "" {
			return name
		}
	}
	return ""
}

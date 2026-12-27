package session

import (
	"fmt"
	"strings"
	"testing"
)

func supervisionInstance(id, group, parent, reportsTo string) *Instance {
	return &Instance{ID: id, Title: id, GroupPath: group, ParentSessionID: parent, ReportsTo: reportsTo}
}

func supervisionConductor(name, parent string) *Instance {
	return &Instance{ID: "c-" + name, Title: "conductor-" + name, GroupPath: "conductor",
		ParentSessionID: parent, IsConductor: true, ConductorName: name}
}

func TestConductorSupervision_Links(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	isolateConfigHomeXDG(t)
	renamed := supervisionConductor("ops", "")
	renamed.Title = "🎙 my helper"
	shaped := supervisionInstance("shaped", "x", "c-ops", "")
	shaped.Title = "conductor-notes" // a worker, no conductor of that name is set up
	instances := []*Instance{
		renamed,
		supervisionConductor("side", "c-ops"),
		shaped,
		supervisionInstance("direct", "x", "c-ops", ""),
		supervisionInstance("of-side-nested", "x", "c-ops", "c-side"), // nest_under_parent: tree parent is ops, launched by side
		supervisionInstance("of-side", "ops", "", "c-side"),
		supervisionInstance("below-shaped", "x", "", "shaped"),
		supervisionInstance("detached", "x", "", ""),
		supervisionInstance("kept-parent", "x", "c-ops", "detached"), // launcher left the conductor, the tree parent stayed
		supervisionInstance("loop-a", "ops/deep", "loop-b", ""),
		supervisionInstance("loop-b", "x", "loop-a", ""),
		supervisionInstance("self", "side", "self", "self"),
		nil,
	}
	s := NewConductorSupervision(instances)
	for id, want := range map[string]string{
		"c-ops": "", "c-side": "", "shaped": "ops",
		"direct": "ops", "of-side-nested": "side", "of-side": "side", "below-shaped": "ops",
		"detached": "", "kept-parent": "ops", "loop-a": "ops", "loop-b": "", "self": "side",
	} {
		inst := s.byID[id]
		if got := s.ListedSupervisor(inst); got != want {
			t.Errorf("%s: supervised by %q, want %q", id, got, want)
		}
		for _, name := range []string{"ops", "side"} {
			if got := s.Counts(name, inst); got != (want == name) {
				t.Errorf("%s: Counts(%s) = %v, want %v", id, name, got, want == name)
			}
		}
	}
	if s.Counts("", s.byID["detached"]) || s.Counts("ops", nil) || s.ListedSupervisor(nil) != "" {
		t.Error("an empty name or a nil session matched")
	}
	if got := NewConductorSupervision([]*Instance{supervisionInstance("w", "ops", "", "")}); got.ListedSupervisor(instances[7]) != "" {
		t.Error("a profile without conductors lists a supervisor")
	}
}

// Past the limit a tick names what is new first and says how many it left out;
// up to the limit the text is the plain sorted list.
func TestBuildHeartbeatTick_LongListIsBounded(t *testing.T) {
	in := HeartbeatTickInput{Name: "ops"}
	add := func(title string, status Status) {
		in.Sessions = append(in.Sessions, HeartbeatSessionView{Title: title, Status: status, Path: "/src/" + title})
	}
	for i := range heartbeatListLimit {
		add(fmt.Sprintf("w%03d", i), StatusWaiting)
	}
	msg, state := BuildHeartbeatTick(in, HeartbeatTickState{})
	if strings.Contains(msg, " more (") || strings.Count(msg, "(project: ") != heartbeatListLimit {
		t.Fatalf("a list at the limit must be complete: %s", msg)
	}
	for i := heartbeatListLimit; i < 500; i++ {
		add(fmt.Sprintf("w%03d", i), StatusWaiting)
	}
	msg, state = BuildHeartbeatTick(in, state)
	if !strings.Contains(msg, "500 waiting") || !strings.Contains(msg, "Waiting sessions: w020 ") || !strings.Contains(msg, "and 480 more (see `agent-deck session children`).") {
		t.Fatalf("long list: %s", msg)
	}
	if again, _ := BuildHeartbeatTick(in, state); again != "" {
		t.Fatalf("an unchanged long list was sent again: %s", again)
	}
	add("a-crash", StatusError)
	add("zz-new", StatusWaiting)
	msg, _ = BuildHeartbeatTick(in, state)
	if !strings.Contains(msg, "Waiting sessions: zz-new ") || !strings.Contains(msg, "Error sessions: a-crash (project: /src/a-crash).") {
		t.Fatalf("the new sessions must be named: %s", msg)
	}
	if len(msg) > 2000 {
		t.Fatalf("tick is %d bytes", len(msg))
	}
}

func TestConductorSupervision_ConfiguredCollision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	isolateConfigHomeXDG(t)
	if err := SaveConductorMeta(&ConductorMeta{Name: "billing", Profile: "default"}); err != nil {
		t.Fatal(err)
	}
	ops, billing := supervisionConductor("ops", ""), supervisionConductor("billing", "")
	billing.Title = "renamed"
	for _, title := range []string{"conductor-billing", "🎙 conductor-billing"} {
		worker := supervisionInstance("worker", "billing", ops.ID, "")
		worker.Title = title
		child := supervisionInstance("child", "billing", worker.ID, "")
		s := NewConductorSupervision([]*Instance{worker, child, ops, billing})
		for _, row := range []*Instance{worker, child} {
			if s.ListedSupervisor(row) != "ops" || !s.Counts("ops", row) || s.Counts("billing", row) {
				t.Errorf("%s %s routed to %q", title, row.ID, s.ListedSupervisor(row))
			}
		}
	}
}
func TestBuildHeartbeatTick_TransitionAboveLimit(t *testing.T) {
	in := HeartbeatTickInput{Name: "ops"}
	for i := 0; i < 20; i++ {
		in.Sessions = append(in.Sessions, HeartbeatSessionView{Title: fmt.Sprintf("a%02d", i), Status: StatusError})
	}
	in.Sessions = append(in.Sessions, HeartbeatSessionView{Title: "zz;last", Status: StatusWaiting})
	_, prior := BuildHeartbeatTick(in, HeartbeatTickState{})
	in.Sessions[20].Status = StatusError
	msg, _ := BuildHeartbeatTick(in, prior)
	if !strings.Contains(msg, "Error sessions: zz;last ") {
		t.Errorf("lost new error: %s", msg)
	}
}

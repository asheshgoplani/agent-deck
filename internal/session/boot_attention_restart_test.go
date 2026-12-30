package session

import (
	"testing"
	"time"
)

// attentionBoot is a wrapped Claude child in a confirmed quiet boot, polled at
// waiting: the parent has heard nothing yet.
type attentionBoot struct {
	*untokenedBoot
	st map[string]string
}

func newAttentionBoot(t *testing.T) *attentionBoot {
	t.Helper()
	b := newUntokenedBoot(t, time.Now().Add(-60*time.Second))
	b.boot(t, "waiting", time.Now().Add(-30*time.Second))
	return &attentionBoot{b, map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}}
}

func (a *attentionBoot) poll() { a.d.recordTerminalTurns("default", a.byID, a.st, nil) }

func (a *attentionBoot) show(p Substate) {
	a.pane = p
	a.poll()
}

// pass is one daemon pass over a child whose pane reads as pane. With restart
// it is the first pass of a new daemon; with busy a timed-out refresh holds
// the child's lock for the whole pass.
func (a *attentionBoot) pass(restart bool, pane Substate, busy bool) {
	a.t.Helper()
	if restart {
		a.restartDaemon()
	}
	a.pane = pane
	run := func() {
		if restart {
			a.d.seedTurnBaseline("default", a.byID, a.st)
		}
		a.poll()
	}
	if !busy {
		run()
		return
	}
	a.child.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
	}()
	select {
	case <-done:
		a.child.mu.Unlock()
	case <-time.After(5 * time.Second):
		a.child.mu.Unlock()
		<-done
		a.t.Fatal("the pass blocked on the busy instance")
	}
}

// eachPass runs f with and without a daemon restart, for a pass that reads the
// child's pane as shown, one that finds no recognisable pane and one that finds
// the child busy.
func eachPass(t *testing.T, shown Substate, f func(t *testing.T, a *attentionBoot, pass func())) {
	for _, restart := range []bool{false, true} {
		for _, c := range []struct {
			name string
			pane Substate
			busy bool
		}{{"readable", shown, false}, {"unknown pane", SubstateNone, false}, {"busy", shown, true}} {
			name := "running daemon/" + c.name
			if restart {
				name = "restart/" + c.name
			}
			t.Run(name, func(t *testing.T) {
				a := newAttentionBoot(t)
				f(t, a, func() { a.pass(restart, c.pane, c.busy) })
			})
		}
	}
}

// A menu the daemon saw answered never hides the next one.
func TestBootAttentionRestart_AnsweredMenuThenNewMenuWakes(t *testing.T) {
	for name, shown := range map[string]Substate{
		"still clear":   SubstateIdleAtEmptyPrompt,
		"new menu open": SubstateInteractiveMenu,
	} {
		t.Run(name, func(t *testing.T) {
			eachPass(t, shown, func(t *testing.T, a *attentionBoot, pass func()) {
				a.show(SubstateInteractiveMenu)
				a.wantWakes(t, 1, "the first menu")
				a.show(SubstateIdleAtEmptyPrompt)
				pass()
				a.show(SubstateInteractiveMenu)
				a.poll()
				a.wantWakes(t, 2, "a new menu after the answered one")
			})
		})
	}
}

// The same when the status changes with the answer: the poll key changes too.
func TestBootAttentionRestart_AnsweredAtAnotherStatusThenNewMenuWakes(t *testing.T) {
	eachPass(t, SubstateIdleAtEmptyPrompt, func(t *testing.T, a *attentionBoot, pass func()) {
		a.show(SubstateInteractiveMenu)
		a.wantWakes(t, 1, "the first menu")
		a.st[a.child.ID] = "idle"
		a.show(SubstateIdleAtEmptyPrompt)
		a.st[a.child.ID] = "waiting"
		a.poll()
		pass()
		a.show(SubstateInteractiveMenu)
		a.poll()
		a.wantWakes(t, 2, "a new menu after the answered one")
	})
}

// A menu that stays open is told once, and once seen answered it does not hide
// a later one.
func TestBootAttentionRestart_OpenMenuIsNotRepeated(t *testing.T) {
	eachPass(t, SubstateInteractiveMenu, func(t *testing.T, a *attentionBoot, pass func()) {
		a.show(SubstateInteractiveMenu)
		a.wantWakes(t, 1, "the menu")
		pass()
		a.show(SubstateInteractiveMenu)
		a.poll()
		a.wantWakes(t, 1, "the menu still open")
		a.show(SubstateIdleAtEmptyPrompt)
		a.show(SubstateInteractiveMenu)
		a.wantWakes(t, 2, "a later menu")
	})
}

// An answered permission request stays the last blocking event in the hook
// history. It is neither told again nor does it hide the menu after it.
func TestBootAttentionRestart_AnsweredRequestThenNewMenuWakes(t *testing.T) {
	eachPass(t, SubstateIdleAtEmptyPrompt, func(t *testing.T, a *attentionBoot, pass func()) {
		a.hookEvent("PermissionRequest", time.Now().Add(-10*time.Second))
		a.show(SubstateInteractiveMenu)
		a.wantWakes(t, 1, "the request")
		a.show(SubstateIdleAtEmptyPrompt)
		pass()
		a.poll()
		a.wantWakes(t, 1, "the answered request")
		a.show(SubstateInteractiveMenu)
		a.poll()
		a.wantWakes(t, 2, "a new menu after the answered request")
	})
}

// request opens a permission request at at and has the parent told of it.
// fileFirst is a poll that reads the hook file before the handler appended the
// history line: the wake then names the file's time, not the line's.
func (a *attentionBoot) request(t *testing.T, at time.Time, fileFirst bool) {
	t.Helper()
	a.pane = SubstateInteractiveMenu
	if fileFirst {
		a.hook = &HookStatus{Status: "waiting", Event: "PermissionRequest", UpdatedAt: at.Truncate(time.Second), ReceivedAt: at}
	} else {
		a.hookEvent("PermissionRequest", at)
	}
	a.poll()
	a.wantWakes(t, 1, "the request")
	if fileFirst {
		appendHookHistoryLine(t, a.child.ID, "PermissionRequest", at.Add(20*time.Millisecond))
	}
}

func TestBootAttentionRestart_OpenRequestIsNotRepeated(t *testing.T) {
	for name, fileFirst := range map[string]bool{"told by its history line": false, "told by its hook file": true} {
		t.Run(name, func(t *testing.T) {
			eachPass(t, SubstateInteractiveMenu, func(t *testing.T, a *attentionBoot, pass func()) {
				a.request(t, time.Now().Add(-3*time.Second), fileFirst)
				pass()
				a.show(SubstateInteractiveMenu)
				a.poll()
				a.wantWakes(t, 1, "the request still open")
			})
		})
	}
}

// A second request of the same kind, 1 s after the told one.
func TestBootAttentionRestart_NearbySecondRequestWakes(t *testing.T) {
	for name, fileFirst := range map[string]bool{"told by its history line": false, "told by its hook file": true} {
		t.Run(name, func(t *testing.T) {
			eachPass(t, SubstateInteractiveMenu, func(t *testing.T, a *attentionBoot, pass func()) {
				at := time.Now().Add(-3 * time.Second)
				a.request(t, at, fileFirst)
				if fileFirst {
					a.poll() // the running daemon reads the line that landed
				}
				a.hookEvent("PermissionRequest", at.Add(time.Second))
				pass()
				a.show(SubstateInteractiveMenu)
				a.poll()
				a.wantWakes(t, 2, "a second request")
			})
		})
	}
}

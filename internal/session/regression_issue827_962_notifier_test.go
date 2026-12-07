package session

import (
	"os"
	"runtime"
	"testing"
	"time"
)

// seedNotifierRegistry writes a parent and one child (muted or not) into a
// fresh profile under an isolated HOME.
func seedNotifierRegistry(t *testing.T, profile string, mutedChild bool) (parent, child *Instance) {
	t.Helper()
	inboxTestHome(t)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	defer storage.Close()
	now := time.Now()
	parent = &Instance{ID: "parent-" + profile, Title: "orchestrator", ProjectPath: "/tmp/p", GroupPath: DefaultGroupPath, Tool: "shell", Status: StatusWaiting, CreatedAt: now}
	child = &Instance{ID: "child-" + profile, Title: "worker", ProjectPath: "/tmp/c", GroupPath: DefaultGroupPath, ParentSessionID: parent.ID, Tool: "shell", Status: StatusWaiting, CreatedAt: now, NoTransitionNotify: mutedChild}
	if err := storage.SaveWithGroups([]*Instance{parent, child}, nil); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}
	return parent, child
}

func openFDCount(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("read /proc/self/fd: %v", err)
	}
	return len(entries)
}

// Regression for #827: the notify-daemon opened a Storage (SQLite handle) per
// dispatch on its registry-read paths and never closed it, leaking ~34 fds a
// minute until the daemon wedged. Every per-event registry read on the
// notifier path must close what it opens.
func TestRegression_Issue827_NotifierRegistryReadsDoNotLeakFDs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses /proc/self/fd")
	}
	const iterations = 100
	cases := []struct {
		name string
		call func(n *TransitionNotifier, ev TransitionNotificationEvent)
	}{
		{"issue827 resolveParentIDForInbox", func(n *TransitionNotifier, ev TransitionNotificationEvent) {
			_, _, _, _ = n.resolveParentIDForInbox(ev)
		}},
		{"issue827 commsNames", func(n *TransitionNotifier, ev TransitionNotificationEvent) {
			_ = commsNames(ev.Profile)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := "_test-827"
			_, child := seedNotifierRegistry(t, profile, false)
			n := NewTransitionNotifier()
			ev := TransitionNotificationEvent{ChildSessionID: child.ID, ChildTitle: child.Title, Profile: profile, FromStatus: "running", ToStatus: "waiting", Timestamp: time.Now()}

			for i := 0; i < 3; i++ { // warm-up: lazy package state
				tc.call(n, ev)
			}
			runtime.GC()
			before := openFDCount(t)
			for i := 0; i < iterations; i++ {
				tc.call(n, ev)
			}
			runtime.GC()
			after := openFDCount(t)
			if growth := after - before; growth > 10 {
				t.Fatalf("%d calls grew open fds by %d (%d -> %d); each call leaks a Storage handle", iterations, growth, before, after)
			}
		})
	}
}

// Regression for #962 (v3): a transition/completion for a child that was muted
// (`set-transition-notify off`) was still replayed into the parent's inbox.
// Every delivery path, including the daemon's completion replay, must consult
// the child's current registry entry and drop muted children.
func TestRegression_Issue962_MutedChildIsNotReplayedToParent(t *testing.T) {
	cases := []struct {
		name    string
		deliver func(t *testing.T, profile string, child *Instance)
	}{
		{"issue962 daemon completion replay", func(t *testing.T, profile string, child *Instance) {
			if err := WriteCompletionRecord(CompletionRecord{ChildID: child.ID, Title: child.Title, Profile: profile, Status: "ok", Summary: "done-962", FinishedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			d := NewTransitionDaemon()
			for i := 0; i < 3; i++ {
				d.ReplayUnackedCompletions(profile)
			}
		}},
		{"issue962 finished event", func(t *testing.T, profile string, child *Instance) {
			n := NewTransitionNotifier()
			n.NotifyFinished(TransitionNotificationEvent{ChildSessionID: child.ID, ChildTitle: child.Title, Profile: profile, DoneStatus: "ok", DoneSummary: "done-962", Timestamp: time.Now()})
		}},
		{"issue962 transition event", func(t *testing.T, profile string, child *Instance) {
			n := NewTransitionNotifier()
			n.NotifyTransition(TransitionNotificationEvent{ChildSessionID: child.ID, ChildTitle: child.Title, Profile: profile, FromStatus: "running", ToStatus: "waiting", Timestamp: time.Now()})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := "_test-962"
			parent, child := seedNotifierRegistry(t, profile, true)
			tc.deliver(t, profile, child)
			if got := readInboxLines(t, parent.ID); len(got) != 0 {
				t.Fatalf("muted child's event reached the parent inbox: %+v", got)
			}
		})
	}
}

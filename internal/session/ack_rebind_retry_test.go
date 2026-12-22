package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func setTmuxRebindHook(t *testing.T, f func()) {
	t.Helper()
	testHookBeforeTmuxRebind = f
	t.Cleanup(func() { testHookBeforeTmuxRebind = nil })
}

// visitDuringRebind starts a visit at the last point a tmux binding switch
// can be interleaved and waits until the visit has sampled the binding.
// The visit then holds at its mark write until resume is closed.
func visitDuringRebind(t *testing.T, inst *Instance) (resume chan struct{}, accepted chan bool) {
	t.Helper()
	decided := make(chan struct{})
	resume = make(chan struct{})
	accepted = make(chan bool, 1)
	setMarkSeenHook(t, func() {
		close(decided)
		<-resume
	})
	setTmuxRebindHook(t, func() {
		testHookBeforeTmuxRebind = nil // once
		go func() { accepted <- inst.AcknowledgeVisit() }()
		select {
		case <-decided:
		case <-time.After(5 * time.Second):
			t.Error("the visit could not sample the binding during the switch")
		}
	})
	return resume, accepted
}

// A tmux binding switch retires the old object and publishes the new one
// in one step under Instance.mu: a visit sampled around the switch can never
// pair the old object with a revision taken after its retirement (Codex
// round 10, finding 1).
func TestLocalVisitCannotUseRetiredBindingAfterRecreate(t *testing.T) {
	inst := newIssue2361Instance(t, "ack-rebind-recreate")
	inst.SetStatusThreadSafe(StatusWaiting)
	old := inst.GetTmuxSession()
	t.Cleanup(func() { _ = old.Kill() })
	old.ResetAcknowledged()

	resume, accepted := visitDuringRebind(t, inst)
	inst.recreateTmuxSession()
	close(resume)

	require.NotSame(t, old, inst.GetTmuxSession())
	require.False(t, inst.GetTmuxSession().IsAcknowledged(), "the replacement pane starts unseen")
	select {
	case ok := <-accepted:
		require.False(t, ok || old.IsAcknowledged() || !inst.AcknowledgedAt().IsZero(),
			"the retired object accepted the visit: accepted=%t old seen=%t instance stamped=%t",
			ok, old.IsAcknowledged(), !inst.AcknowledgedAt().IsZero())
	case <-time.After(5 * time.Second):
		t.Fatal("the visit did not return after the replacement")
	}
}

// The failure restore uses the same ordering: a visit decided on the
// replacement the restore drops writes nothing to it and stamps nothing on
// the instance bound back to the previous session.
func TestLocalVisitCannotUseRetiredBindingAfterRestore(t *testing.T) {
	inst := newIssue2361Instance(t, "ack-rebind-restore")
	inst.SetStatusThreadSafe(StatusWaiting)
	prev := inst.GetTmuxSession()
	prev.ResetAcknowledged()
	inst.recreateTmuxSession() // the replacement never starts: restore binds prev back
	repl := inst.GetTmuxSession()
	require.NotSame(t, prev, repl)

	resume, accepted := visitDuringRebind(t, inst)
	inst.restoreTmuxBindingOnFailure(prev, false)
	close(resume)

	require.Same(t, prev, inst.GetTmuxSession())
	require.False(t, prev.IsAcknowledged(), "the restored binding was marked by a visit decided on the replacement")
	select {
	case ok := <-accepted:
		require.False(t, ok || repl.IsAcknowledged() || !inst.AcknowledgedAt().IsZero(),
			"the dropped replacement accepted the visit: accepted=%t replacement seen=%t instance stamped=%t",
			ok, repl.IsAcknowledged(), !inst.AcknowledgedAt().IsZero())
	case <-time.After(5 * time.Second):
		t.Fatal("the visit did not return after the restore")
	}
}

// A hook-only retry never waits on Instance.mu: Kill holds it across its
// tmux command, so a contended retry is dropped (Codex round 10, finding 2).
func TestLocalVisitRetryDoesNotWaitOnKillIO(t *testing.T) {
	inst := newIssue2361Instance(t, "ack-retry-kill")
	inst.SetStatusThreadSafe(StatusWaiting)
	pane := inst.GetTmuxSession()
	pane.ResetAcknowledged()

	realTmux, err := exec.LookPath("tmux")
	require.NoError(t, err)
	dir := t.TempDir()
	started, gate := filepath.Join(dir, "started"), filepath.Join(dir, "release")
	shim := "#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = kill-session ]; then\n    : > '" + started +
		"'\n    while [ ! -f '" + gate + "' ]; do sleep 0.01; done\n  fi\ndone\nexec '" + realTmux + "' \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte(shim), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	decided := make(chan struct{})
	resume := make(chan struct{})
	visited := make(chan struct{})
	killed := make(chan struct{})
	var killErr error
	setMarkSeenHook(t, func() {
		pane.BumpAckGeneration() // a hook record only: the visit retries
		close(decided)
		<-resume
	})
	go func() {
		inst.AcknowledgeVisit()
		close(visited)
	}()
	t.Cleanup(func() { <-visited })
	t.Cleanup(func() { close(resume) })
	t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o600) })

	select {
	case <-decided:
	case <-time.After(5 * time.Second):
		t.Fatal("the visit did not reach its first decision")
	}
	go func() {
		killErr = inst.Kill()
		close(killed)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(gate, nil, 0o600)
		<-killed
	})
	require.Eventually(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	}, 3*time.Second, time.Millisecond, "kill-session did not start")

	// Wake the first decision: its mark fails on the hook bump, and the
	// next Instance.mu acquisition is the retry's.
	select {
	case resume <- struct{}{}:
	case <-time.After(time.Second):
		t.Fatal("could not resume the visit")
	}
	select {
	case <-visited:
	case <-time.After(750 * time.Millisecond):
		stacks := make([]byte, 1<<20)
		n := runtime.Stack(stacks, true)
		for _, stack := range strings.Split(string(stacks[:n]), "\n\n") {
			if strings.Contains(stack, "(*Instance).markSeen") {
				t.Log(stack)
			}
		}
		t.Error("the hook-only retry waited on kill-session holding Instance.mu")
	}

	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	<-killed
	require.NoError(t, killErr)
	<-visited
	require.False(t, pane.IsAcknowledged(), "the killed pane remains unseen")
	require.True(t, inst.AcknowledgedAt().IsZero(), "the dropped visit published no time")
}

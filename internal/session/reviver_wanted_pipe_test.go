package session

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func wantedPipeReviver(t *testing.T, want func(string) bool, revived *int) *Reviver {
	t.Helper()
	r := pipeReviver(t, want, revived)
	r.TmuxExists = func(string, string) bool { return true }
	return r
}

// pipeReviver keeps NewReviver's tmux probes.
func pipeReviver(t *testing.T, want func(string) bool, revived *int) *Reviver {
	t.Helper()
	prev := tmux.GetPipeManager()
	pm := tmux.NewPipeManager(context.Background(), nil)
	pm.SetWantPipe(want)
	tmux.SetPipeManager(pm)
	t.Cleanup(func() {
		tmux.SetPipeManager(prev)
		pm.Close()
	})

	r := NewReviver()
	r.ReviveAction = func(*Instance) error { *revived++; return nil }
	r.Breaker = NewReviveBreaker(nil)
	r.AuthHeld = nil
	r.Log = nil
	return r
}

// Only attached and recently focused sessions hold pipes; a missing pipe elsewhere is expected.
func TestReviver_DeadPipeCountsOnlyWhenWanted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  Status
		wanted  bool
		class   RevivalClass
		revived int
	}{
		{"unwanted running session stays alive", StatusRunning, false, ClassAlive, 0},
		{"wanted session with a dead pipe is revived", StatusWaiting, true, ClassErrored, 1},
		{"stored error is revived even when unwanted", StatusError, false, ClassErrored, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			revived := 0
			r := wantedPipeReviver(t, func(string) bool { return tc.wanted }, &revived)
			r.ConfirmAfter = 0

			out := r.ReviveAll([]*Instance{newReviverTestInstance("wanted-pipe", tc.status)})

			if out[0].Class != tc.class {
				t.Errorf("class = %v, want %v", out[0].Class, tc.class)
			}
			if revived != tc.revived {
				t.Errorf("ReviveAction called %d times, want %d", revived, tc.revived)
			}
		})
	}
}

// Focus moving away during the confirm wait leaves nothing for Connect to do.
func TestReviver_ConfirmDropsPipeNoLongerWanted(t *testing.T) {
	wanted := true
	revived := 0
	r := wantedPipeReviver(t, func(string) bool { return wanted }, &revived)
	r.sleep = func(time.Duration) { wanted = false }

	out := r.ReviveAll([]*Instance{newReviverTestInstance("focus-moved", StatusWaiting)})

	if out[0].Class != ClassAlive {
		t.Errorf("class = %v, want %v", out[0].Class, ClassAlive)
	}
	if revived != 0 {
		t.Errorf("ReviveAction called %d times, want 0", revived)
	}
}

// A stored error that lands during the confirm wait is revived like any other stored error.
func TestReviver_ConfirmKeepsErrorSetDuringWait(t *testing.T) {
	for _, tc := range []struct {
		name    string
		during  func(wanted, alive *bool)
		class   RevivalClass
		revived int
	}{
		{"pipe no longer wanted", func(wanted, _ *bool) { *wanted = false }, ClassErrored, 1},
		{"pipe came up", func(_, alive *bool) { *alive = true }, ClassErrored, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wanted, alive := true, false
			revived := 0
			r := wantedPipeReviver(t, func(string) bool { return wanted }, &revived)
			r.PipeAlive = func(string) bool { return alive }
			inst := newReviverTestInstance("error-during-wait", StatusWaiting)
			r.sleep = func(time.Duration) {
				tc.during(&wanted, &alive)
				inst.SetStatusThreadSafe(StatusError)
			}

			out := r.ReviveAll([]*Instance{inst})

			if out[0].Class != tc.class {
				t.Errorf("class = %v, want %v", out[0].Class, tc.class)
			}
			if revived != tc.revived {
				t.Errorf("ReviveAction called %d times, want %d", revived, tc.revived)
			}
		})
	}
}

// A tmux session that exits during the confirm wait is dead, through NewReviver's per-sweep socket listing.
func TestReviver_ConfirmRecheckOutlivesSweepListing(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for i, tc := range []struct {
		name  string
		after Status
	}{
		{"status turned to error", StatusError},
		{"status unchanged", StatusWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := fmt.Sprintf("adconfirm%d-%d", os.Getpid(), i)
			onSocket := func(args ...string) {
				t.Helper()
				if out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("tmux %v: %v (%s)", args, err, out)
				}
			}
			inst := newReviverTestInstance("gone-during-wait", StatusWaiting)
			inst.TmuxSocketName = socket
			name := instanceTmuxName(inst)
			onSocket("new-session", "-d", "-s", name, "sh", "-c", "sleep 3600")
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

			revived := 0
			r := pipeReviver(t, func(string) bool { return true }, &revived)
			r.sleep = func(time.Duration) {
				onSocket("kill-session", "-t", name)
				inst.SetStatusThreadSafe(tc.after)
			}

			out := r.ReviveAll([]*Instance{inst})

			if out[0].Class != ClassDead {
				t.Errorf("class = %v, want %v", out[0].Class, ClassDead)
			}
			if revived != 0 {
				t.Errorf("ReviveAction called %d times, want 0", revived)
			}
		})
	}
}

// The status poller writes Status under inst.mu while the reviver classifies, confirms and heals on its own goroutine; only -race can fail this test.
func TestReviver_ReadsStatusUnderLock(t *testing.T) {
	prev := tmux.GetPipeManager()
	tmux.SetPipeManager(nil)
	t.Cleanup(func() { tmux.SetPipeManager(prev) })

	inst := newReviverTestInstance("status-race", StatusRunning)
	r := &Reviver{
		TmuxExists:   func(string, string) bool { return true },
		PipeAlive:    func(string) bool { return false },
		ReviveAction: defaultReviveAction,
		ConfirmAfter: time.Nanosecond,
		sleep:        func(time.Duration) {},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			inst.SetStatusThreadSafe(StatusWaiting)
			inst.SetStatusThreadSafe(StatusError)
		}
	}()
	for i := 0; i < 200; i++ {
		r.ReviveAll([]*Instance{inst})
	}
	<-done
}

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A send whose target never becomes ready types nothing, so it must say so
// (delivery not_ready) and the queue must retry it, then report it failed.
// It used to carry no verdict, and the queue settled it as typed.

const (
	notReadyHelperEnv = "AGENT_DECK_NOT_READY_HELPER_PROCESS"
	notReadyMessage   = "NOT READY MESSAGE"
	notReadyProbe     = "~"

	notReadyRule = "──────────────────────────────\n"
	// An idle Antigravity pane with two timers, and the folder-trust menu that
	// replaces its footer.
	antigravityTimersPane = notReadyRule + ">\n" + notReadyRule +
		"  ● [16:57:58] 25m timer running\n  ● [19:15:46] cron (7 10 26 12 *) running\n" + notReadyRule
	antigravityTimersReady = antigravityTimersPane + "? for shortcuts          auto · 2 task(s) · /tasks\n"
	antigravityTimersTrust = antigravityTimersPane + "Trust this folder?\n> Yes\n  No\n"
)

// TestNotReadyHelperProcess is re-exec'd by TestNotReady_SendTypesNothing:
// it runs the real `session send`, which exits the process on a failure. The
// pane records every byte it is sent.
func TestNotReadyHelperProcess(t *testing.T) {
	if os.Getenv(notReadyHelperEnv) != "1" {
		return
	}
	dir, profile := os.Getenv("AGENT_DECK_NOT_READY_DIR"), "_test_not_ready"
	inst := session.NewInstanceWithTool("not-ready", dir, os.Getenv("AGENT_DECK_NOT_READY_TOOL"))
	inst.Status = session.StatusRunning
	inst.GroupPath = session.DefaultGroupPath
	sess := inst.GetTmuxSession()
	// An agent runs as the pane's program, not typed at a shell prompt.
	sess.RunCommandAsInitialProcess = true
	if err := sess.Start("sh -c 'stty raw opost -echo; cat " + dir + "/pane; exec cat > " + dir + "/typed'"); err != nil {
		t.Fatalf("start pane: %v", err)
	}
	cliExitHook = func(int) { _ = sess.Kill() }
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSessionData(storage, []*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	_ = storage.Close()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		// cat creates the file once the pane is drawn.
		if _, err := os.Stat(filepath.Join(dir, "typed")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pane never started")
		}
	}
	// One key with no Enter: the recorder must show text that was typed but
	// never submitted, or an empty recording proves nothing.
	if err := sess.SendKeys(notReadyProbe); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if got, _ := os.ReadFile(filepath.Join(dir, "typed")); string(got) == notReadyProbe {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pane does not record a key without Enter")
		}
	}
	handleSessionSend(profile, []string{"--json", "--queue-worker", "--timeout", "8s", inst.ID, os.Getenv("AGENT_DECK_NOT_READY_MESSAGE")})
	_ = sess.Kill()
	os.Exit(0)
}

func TestNotReady_SendTypesNothing(t *testing.T) {
	skipIfNoTmuxBinaryCLI(t)
	for _, tc := range []struct {
		name, tool, pane, message string
		typed                     bool
	}{
		{"antigravity trust menu", "antigravity", antigravityTimersTrust, notReadyMessage, false},
		{"claude without a composer", "claude", "starting up\n", notReadyMessage, false},
		// The control: the same pane with its footer back is typed into.
		{"antigravity idle with timers", "antigravity", antigravityTimersReady, notReadyMessage, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "pane"), []byte(tc.pane), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestNotReadyHelperProcess$")
			for _, e := range os.Environ() {
				if !strings.HasPrefix(e, "HOME=") && !strings.HasPrefix(e, "XDG_") && !strings.HasPrefix(e, "AGENTDECK_PROFILE=") {
					cmd.Env = append(cmd.Env, e)
				}
			}
			cmd.Env = append(cmd.Env, "HOME="+filepath.Join(dir, "home"), notReadyHelperEnv+"=1", "AGENT_DECK_TASK6_HELPER_PROCESS=1",
				"AGENT_DECK_NOT_READY_DIR="+dir, "AGENT_DECK_NOT_READY_TOOL="+tc.tool, "AGENT_DECK_NOT_READY_MESSAGE="+tc.message)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			stdout, err := cmd.Output()
			typed, readErr := os.ReadFile(filepath.Join(dir, "typed"))
			if readErr != nil {
				t.Fatalf("pane input: %v\nstdout: %s\nstderr: %s", readErr, stdout, stderr.String())
			}
			if tc.typed {
				if !strings.Contains(string(typed), tc.message) {
					t.Fatalf("pane got %q, want the message\nstdout: %s\nstderr: %s", typed, stdout, stderr.String())
				}
				return
			}
			if err == nil {
				t.Fatalf("send to a pane that was never ready exited 0: %s", stdout)
			}
			if string(typed) != notReadyProbe {
				t.Fatalf("typed %q into a pane that was never ready", typed)
			}
			var result map[string]interface{}
			if i := strings.Index(string(stdout), "{"); i < 0 || json.Unmarshal(stdout[i:], &result) != nil {
				t.Fatalf("no JSON verdict\nstdout: %s\nstderr: %s", stdout, stderr.String())
			}
			if result["delivery"] != "not_ready" || result["code"] != ErrCodeInvalidOperation {
				t.Fatalf("verdict = %v, want delivery not_ready and code %s", result, ErrCodeInvalidOperation)
			}
			if result["confirmation"] != send.ConfirmationFailed {
				t.Fatalf("confirmation = %v, want %q (verdict = %v)", result["confirmation"], send.ConfirmationFailed, result)
			}
			if submitted, ok := result["submitted"].(bool); !ok || submitted {
				t.Fatalf("submitted = %v (present=%v), want false (verdict = %v)", result["submitted"], ok, result)
			}
			if outcome, _ := classifyChild(result, 1); outcome != childNotSent {
				t.Fatalf("queue outcome = %v, want not sent", outcome)
			}
		})
	}
}

// TestNotReady_QueueRetriesThenFails drives the real queue worker: not_ready
// is retried until the budget ends and then failed, or delivered if the target
// settles. A failure after the first write is typed once and never retried.
func TestNotReady_QueueRetriesThenFails(t *testing.T) {
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "20ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	const notReady = `{"success":false,"delivery":"not_ready","error":"timeout waiting for agent: x"}`
	f := newRetryFixture(t, "_test_not_ready_queue")
	for _, tc := range []struct {
		name       string
		results    []string // one per attempt, the last repeats
		state      string
		retried    bool
		wantReason string
	}{
		{"never ready", []string{notReady}, sendqueue.StateFailed, true, "not_ready"},
		{"ready on the second attempt", []string{notReady, `{"success":true,"submitted":true,"delivery":"submitted"}`}, "", true, ""},
		{"send-keys failed after a write", []string{`{"success":false,"delivery":"send_failed","error":"x"}`}, sendqueue.StateTyped, false, "outcome unknown"},
		{"no evidence after typing", []string{`{"success":false,"delivery":"no_evidence","error":"x"}`}, sendqueue.StateTyped, false, "outcome unknown"},
		// On a non-transcript target, typed_not_submitted settles as failed
		// (never retried) with "typed, not submitted: ...".
		{"typed, not submitted", []string{`{"success":false,"delivery":"typed_not_submitted","error":"x"}`}, sendqueue.StateFailed, false, "typed, not submitted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			prev := sendChild
			t.Cleanup(func() { sendChild = prev })
			sendChild = func(_, _, _, resultPath string) (int, func() int, error) {
				result := tc.results[min(calls, len(tc.results)-1)]
				calls++
				_ = os.WriteFile(resultPath, []byte(result), 0o600)
				code := 1
				if strings.Contains(result, `"success":true`) {
					code = 0
				}
				return 4242, func() int { return code }, nil
			}
			rec := f.queue(t, time.Second, "cli")
			deliverQueued(f.profile, f.dir, rec)
			got, err := sendqueue.Load(f.dir, rec.SendID)
			if err != nil {
				t.Fatal(err)
			}
			if (calls > 1) != tc.retried {
				t.Errorf("%d attempts, want retried = %v", calls, tc.retried)
			}
			if tc.state != "" && got.State != tc.state {
				t.Errorf("state = %q, want %q", got.State, tc.state)
			}
			if tc.state == "" && got.State == sendqueue.StateFailed {
				t.Errorf("failed although the second attempt was submitted: %q", got.Reason)
			}
			if !strings.Contains(got.Reason, tc.wantReason) {
				t.Errorf("reason = %q, want %q in it", got.Reason, tc.wantReason)
			}
		})
	}
}

// TestNotReady_DeadlineFreeQueueCapsRetriesAndUnblocksNext: a deadline-free
// queued record (such as a watcher outbox event with no delivery_deadline)
// hitting repeated not_ready refusals on a live target reaches a terminal
// failed state instead of retrying forever and starving subsequent queued
// records for the same target.
func TestNotReady_DeadlineFreeQueueCapsRetriesAndUnblocksNext(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "20ms")
	t.Setenv("AGENTDECK_SEND_RETRY_BACKOFF_MAX", "40ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	f := newRetryFixture(t, "_test_not_ready_deadline_free")

	first, err := sendqueue.Enqueue(f.profile, f.dir, sendqueue.Send{
		SessionID: f.target.ID, SessionTitle: f.target.Title, Tool: f.target.Tool,
		Running: true, Message: "stuck-first", Sender: "watcher:hook",
		Key: "watcher:w-hook:not-ready-1", WaitWhileStopped: true,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	second, err := sendqueue.Enqueue(f.profile, f.dir, sendqueue.Send{
		SessionID: f.target.ID, SessionTitle: f.target.Title, Tool: f.target.Tool,
		Running: true, Message: "ready-second", Sender: "watcher:hook",
		Key: "watcher:w-hook:not-ready-2", WaitWhileStopped: true,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	const notReady = `{"success":false,"delivery":"not_ready","confirmation":"failed","submitted":false,"error":"timeout waiting for agent: stuck"}`
	const submitted = `{"success":true,"submitted":true,"confirmation":"confirmed","delivery":"submitted"}`
	advance := useNotReadyClock(t)
	prev := sendChild
	t.Cleanup(func() { sendChild = prev })
	sendChild = func(_, _, message, resultPath string) (int, func() int, error) {
		if message == "ready-second" {
			_ = os.WriteFile(resultPath, []byte(submitted), 0o600)
			return 4242, func() int { return 0 }, nil
		}
		advance(time.Minute)
		_ = os.WriteFile(resultPath, []byte(notReady), 0o600)
		return 4242, func() int { return 1 }, nil
	}

	done := make(chan struct{})
	go func() { runSendWorker(f.profile, f.dir, f.target.ID); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker retried deadline-free not_ready record past timeout and starved later queued records")
	}

	gotFirst, err := sendqueue.Load(f.dir, first.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if gotFirst.State != sendqueue.StateFailed || !gotFirst.Final() {
		t.Fatalf("first record = state %q final=%v attempts=%d reason=%q; want terminal failed", gotFirst.State, gotFirst.Final(), gotFirst.Attempts, gotFirst.Reason)
	}
	if gotFirst.Attempts != 11 || gotFirst.NotReadyRefusals != 11 {
		t.Fatalf("first record = %+v; want failure ten minutes after the first refusal", gotFirst)
	}
	if !strings.Contains(gotFirst.Reason, "not_ready") || !strings.Contains(gotFirst.Reason, "nothing was typed") {
		t.Fatalf("first record reason = %q; want not_ready and nothing was typed", gotFirst.Reason)
	}

	gotSecond, err := sendqueue.Load(f.dir, second.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if gotSecond.State != sendqueue.StateSubmitted || gotSecond.Attempts != 1 {
		t.Fatalf("second record = state %q attempts=%d reason=%q; want submitted on attempt 1 (not starved)", gotSecond.State, gotSecond.Attempts, gotSecond.Reason)
	}
}

// TestNotReady_StoppedConductorWaitRemainsUncapped: the live-target not_ready
// refusal cap must not disturb the deliberate wait for a stopped conductor
// with WaitWhileStopped and no deadline.
func TestNotReady_StoppedConductorWaitRemainsUncapped(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "20ms")
	t.Setenv("AGENTDECK_SEND_RETRY_BACKOFF_MAX", "30ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	f := newStoppedTargetFixture(t, "_test_not_ready_stopped_conductor")
	starts := stubChild(t, 0)
	rec := f.queueWatcherEvent(t, 0)
	// It was refused while the target still ran, long before the stop.
	rec, err := sendqueue.Update(f.dir, rec.SendID, time.Now(), func(r *sendqueue.Record) {
		r.FirstNotReadyAt, r.NotReadyRefusals = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), 1
	})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() { deliverQueued(f.profile, f.dir, rec); close(done) }()
	// Longer than many stopped polls (well past any live-target not_ready cap).
	time.Sleep(400 * time.Millisecond)

	waiting, err := sendqueue.Load(f.dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(starts()); n != 0 || waiting.State != sendqueue.StateQueued || waiting.TargetStatus != targetStatusStopped || waiting.Attempts != 0 {
		t.Fatalf("while conductor is stopped: %d child starts, record %+v; want still queued with 0 attempts", n, waiting)
	}
	if waiting.FirstNotReadyAt != "" || waiting.NotReadyRefusals != 0 {
		t.Fatalf("time spent stopped counts against the not_ready limit: %+v", waiting)
	}

	if err := f.target.GetTmuxSession().Start("bash"); err != nil {
		t.Fatalf("start conductor pane: %v", err)
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("worker did not deliver once stopped conductor started")
	}
	got, err := sendqueue.Load(f.dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != sendqueue.StateSubmitted || got.Attempts != 1 {
		t.Fatalf("after conductor started: state=%q attempts=%d reason=%q; want submitted on attempt 1", got.State, got.Attempts, got.Reason)
	}
}

// TestNotReady_ShorterDeadlineStillFailsBeforeAttemptCap: a record with a
// deadline shorter than the live-target not_ready attempt cap still fails
// when its deadline passes.
func TestNotReady_ShorterDeadlineStillFailsBeforeAttemptCap(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "40ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	f := newRetryFixture(t, "_test_not_ready_short_deadline")

	const notReady = `{"success":false,"delivery":"not_ready","confirmation":"failed","submitted":false,"error":"timeout waiting for agent: x"}`
	prev := sendChild
	t.Cleanup(func() { sendChild = prev })
	sendChild = func(_, _, _, resultPath string) (int, func() int, error) {
		time.Sleep(60 * time.Millisecond)
		_ = os.WriteFile(resultPath, []byte(notReady), 0o600)
		return 4242, func() int { return 1 }, nil
	}

	rec := f.queue(t, 150*time.Millisecond, "cli")
	deliverQueued(f.profile, f.dir, rec)
	got, err := sendqueue.Load(f.dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != sendqueue.StateFailed || got.Attempts >= 5 {
		t.Fatalf("record = state %q attempts=%d reason=%q; want failed by deadline before 5 attempts", got.State, got.Attempts, got.Reason)
	}
	if !strings.Contains(got.Reason, "retry budget ran out") || !strings.Contains(got.Reason, "not_ready") {
		t.Fatalf("reason = %q; want deadline retry budget reason mentioning not_ready", got.Reason)
	}
}

// TestNotReady_RefusalCountPersistsAcrossRestartAndInterleavedRefusal: a
// deadline-free record keeps its not_ready count on disk across worker
// restarts and cannot livelock by interleaving another refusal such as
// target_busy between not_ready attempts.
func TestNotReady_RefusalCountPersistsAcrossRestartAndInterleavedRefusal(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "20ms")
	t.Setenv("AGENTDECK_SEND_RETRY_BACKOFF_MAX", "40ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	f := newRetryFixture(t, "_test_not_ready_persist")
	advance := useNotReadyClock(t)

	rec, err := sendqueue.Enqueue(f.profile, f.dir, sendqueue.Send{
		SessionID: f.target.ID, SessionTitle: f.target.Title, Tool: f.target.Tool,
		Running: true, Message: "interleaved", Sender: "watcher:hook",
		Key: "watcher:w-hook:not-ready-persist", WaitWhileStopped: true,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	const notReady = `{"success":false,"delivery":"not_ready","confirmation":"failed","submitted":false,"error":"timeout waiting for agent: stuck"}`
	const busy = `{"success":false,"delivery":"target_busy","confirmation":"failed","submitted":false,"error":"target busy"}`
	seq := []string{notReady, busy, notReady, notReady}
	calls := 0
	prev := sendChild
	t.Cleanup(func() { sendChild = prev })
	sendChild = func(_, _, _, resultPath string) (int, func() int, error) {
		res := notReady
		if calls < len(seq) {
			res = seq[calls]
		}
		calls++
		_ = os.WriteFile(resultPath, []byte(res), 0o600)
		return 4242, func() int { return 1 }, nil
	}

	set := func(fn func(*sendqueue.Record)) error {
		r, err := sendqueue.Update(f.dir, rec.SendID, time.Now(), fn)
		if err == nil {
			*rec = *r
		}
		return err
	}
	for i := 0; i < len(seq); i++ {
		if !typeQueued(f.profile, f.dir, rec, f.target, []*session.Instance{f.target}, "waiting", "", 0, set) {
			t.Fatal("typeQueued failed")
		}
		if rec.State != sendqueue.StateQueued {
			t.Fatalf("attempt %d unexpectedly ended send: %+v", i+1, rec)
		}
	}

	// Reload from disk to simulate a restarted worker resuming the record.
	reloaded, err := sendqueue.Load(f.dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.NotReadyRefusals != 3 || reloaded.FirstNotReadyAt == "" {
		t.Fatalf("lost refusal history on reload: %+v", reloaded)
	}
	advance(10 * time.Minute)
	done := make(chan struct{})
	go func() { deliverQueued(f.profile, f.dir, reloaded); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("restarted worker did not fail after reaching not_ready cap")
	}

	got, err := sendqueue.Load(f.dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != sendqueue.StateFailed || got.Attempts != 5 || got.NotReadyRefusals != 4 {
		t.Fatalf("record = %+v; want failure on the first not_ready after the elapsed limit", got)
	}
}

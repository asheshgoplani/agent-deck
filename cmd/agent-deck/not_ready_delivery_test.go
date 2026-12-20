package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
				t.Fatalf("verdict = %v, want delivery not_ready", result)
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
		{"typed, not submitted", []string{`{"success":false,"delivery":"typed_not_submitted","error":"x"}`}, sendqueue.StateTyped, false, "outcome unknown"},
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

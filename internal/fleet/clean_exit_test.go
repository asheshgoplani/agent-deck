package fleet

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3603: a session the user quit with /exit can still be stored as
// waiting/running/error (no status pass ran after the quit). Its pane is gone,
// so without a reconcile `fleet recover` would plan and relaunch an agent the
// user closed on purpose. A real crash must still be recovered.
func TestAssessSkipsConfirmedDownCleanExit(t *testing.T) {
	tests := []struct {
		name          string
		cleanExit     func(*session.Instance) bool
		wantCands     []string
		wantClean     []string
		wantSkipped   int
		wantAlive     int
		wantMassDeath bool
	}{
		{
			name:        "clean exit is skipped, crash stays a candidate",
			cleanExit:   func(inst *session.Instance) bool { return inst.Title == "quit" },
			wantCands:   []string{"crashed"},
			wantClean:   []string{"quit"},
			wantSkipped: 1,
			wantAlive:   1,
		},
		{
			name:      "nil seam reconciles nothing",
			cleanExit: nil,
			wantCands: []string{"crashed", "quit"},
			wantAlive: 1,
		},
		{
			// The seam is read for confirmed-down rows only: a live pane is
			// alive whatever its hook file says.
			name:      "live session is never asked",
			cleanExit: func(inst *session.Instance) bool { return inst.Title == "live" },
			wantCands: []string{"crashed", "quit"},
			wantAlive: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instances := []*session.Instance{
				testInstance("live", session.StatusRunning),
				testInstance("quit", session.StatusWaiting),
				testInstance("crashed", session.StatusError),
			}
			d := newTestDetector(aliveOnly("live"))
			d.CleanExit = tt.cleanExit

			as := d.Assess(instances)

			if got := strings.Join(candidateTitles(as), ","); got != strings.Join(tt.wantCands, ",") {
				t.Errorf("candidates = %q, want %q", got, strings.Join(tt.wantCands, ","))
			}
			var clean []string
			for _, c := range as.CleanExits {
				clean = append(clean, c.Title())
			}
			if got := strings.Join(clean, ","); got != strings.Join(tt.wantClean, ",") {
				t.Errorf("clean exits = %q, want %q", got, strings.Join(tt.wantClean, ","))
			}
			if as.Down != len(tt.wantCands) {
				t.Errorf("Down = %d, want %d", as.Down, len(tt.wantCands))
			}
			if as.Skipped != tt.wantSkipped {
				t.Errorf("Skipped = %d, want %d", as.Skipped, tt.wantSkipped)
			}
			if as.Alive != tt.wantAlive {
				t.Errorf("Alive = %d, want %d", as.Alive, tt.wantAlive)
			}
		})
	}
}

// A clean-exit record can land after the assessment (the sweep runs for
// minutes). The pre-restart re-check must skip that session without consuming
// an attempt, and still restart the crashed one.
func TestRecoverSkipsCandidateThatCleanExitedBeforeItsTurn(t *testing.T) {
	tests := []struct {
		name         string
		cleanExit    func(*session.Instance) bool
		wantRestarts []string
		wantFormat   string
		wantReason   string
	}{
		{
			name:         "quit before its turn is skipped",
			cleanExit:    func(inst *session.Instance) bool { return inst.Title == "quit-later" },
			wantRestarts: []string{"crashed"},
			wantFormat:   "down=2 attempted=1 recovered=1 unverified=0 failed=0 skipped=1",
			wantReason:   "user quit it (clean exit) before the sweep reached it",
		},
		{
			name:         "nil seam restarts both",
			cleanExit:    nil,
			wantRestarts: []string{"quit-later", "crashed"},
			wantFormat:   "down=2 attempted=2 recovered=2 unverified=0 failed=0 skipped=0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &recorder{}
			rec := newTestRecoverer(r, func(*session.Instance) VerifyReport { return bootedReport() })
			rec.StillDown = func(*session.Instance) bool { return true }
			rec.CleanExit = tt.cleanExit

			sum := rec.Recover(downAssessment("quit-later", "crashed"))

			if got := strings.Join(r.restarts, ","); got != strings.Join(tt.wantRestarts, ",") {
				t.Fatalf("restarts = %q, want %q", got, strings.Join(tt.wantRestarts, ","))
			}
			if got := sum.Format(); got != tt.wantFormat {
				t.Errorf("Format() = %q, want %q", got, tt.wantFormat)
			}
			if tt.wantReason != "" {
				if sum.Results[0].Outcome != OutcomeSkipped || sum.Results[0].Reason != tt.wantReason {
					t.Errorf("first result = %+v, want skipped with reason %q", sum.Results[0], tt.wantReason)
				}
				// No attempt was consumed, so the crashed one boots without a gap.
				if len(r.sleeps) != 0 {
					t.Errorf("sleeps = %v, want none (the skip is not a boot)", r.sleeps)
				}
			}
		})
	}
}

// The default seams read the real hook file through
// (*session.Instance).HookRecordsCleanExit. HOME is isolated by TestMain.
func TestDefaultCleanExitSeamReadsHookFile(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name   string
		record string
		want   bool
	}{
		{
			name: "SessionEnd prompt_input_exit is a clean exit",
			record: fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d}`,
				now.Unix(), now.UnixNano()),
			want: true,
		},
		{
			name:   "dead SessionEnd is a crash",
			record: fmt.Sprintf(`{"status":"dead","event":"SessionEnd","ts":%d}`, now.Unix()),
			want:   false,
		},
		{
			name: "conversation switch is not a clean exit",
			record: fmt.Sprintf(`{"status":"dead","exit_disposition":"conversation_switch","event":"SessionEnd","ts":%d,"received_at_ns":%d}`,
				now.Unix(), now.UnixNano()),
			want: false,
		},
		{
			name: "Stop waiting record is not a clean exit",
			record: fmt.Sprintf(`{"status":"waiting","event":"Stop","ts":%d,"received_at_ns":%d}`,
				now.Unix(), now.UnixNano()),
			want: false,
		},
		{name: "no hook file is not a clean exit", record: "", want: false},
	}
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks dir: %v", err)
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inst := testInstance(fmt.Sprintf("clean-exit-seam-%d", i), session.StatusWaiting)
			if tt.record != "" {
				if err := os.WriteFile(filepath.Join(hooksDir, inst.ID+".json"), []byte(tt.record), 0o600); err != nil {
					t.Fatalf("write hook file: %v", err)
				}
			}

			d := NewDetector()
			if d.CleanExit == nil {
				t.Fatal("NewDetector().CleanExit is nil, want it wired to HookRecordsCleanExit")
			}
			if got := d.CleanExit(inst); got != tt.want {
				t.Errorf("NewDetector().CleanExit = %v, want %v", got, tt.want)
			}
			rec := NewRecoverer()
			if rec.CleanExit == nil {
				t.Fatal("NewRecoverer().CleanExit is nil, want it wired to HookRecordsCleanExit")
			}
			if got := rec.CleanExit(inst); got != tt.want {
				t.Errorf("NewRecoverer().CleanExit = %v, want %v", got, tt.want)
			}
		})
	}
}

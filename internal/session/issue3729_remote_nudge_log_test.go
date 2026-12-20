package session

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// #3729: ParseRemoteUpdateLogOutcome maps remote update.log JSON lines for
// nudge runs into structured outcomes while staying bounded and resilient to
// malformed, truncated, or untrusted lines.
func TestParseRemoteUpdateLogOutcome_AllOutcomes(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	line := func(offset time.Duration, trigger string, pid int, msg, extra string) string {
		ts := base.Add(offset).Format(time.RFC3339)
		if extra != "" {
			extra = "," + extra
		}
		return fmt.Sprintf(`{"time":%q,"level":"INFO","msg":%q,"component":"update","trigger":%q,"pid":%d%s}`, ts, msg, trigger, pid, extra)
	}

	t.Run("installed after retry", func(t *testing.T) {
		log := strings.Join([]string{
			"truncated-partial-first-line-from-tail-c",
			line(-10*time.Minute, "nudge", 100, "unattended_check_failed", `"err":"old failure"`),
			line(1*time.Second, "timer", 101, "unattended_check_failed", `"err":"timer failure ignored"`),
			line(2*time.Second, "nudge", 200, "unattended_update_start", `"current":"1.16.43"`),
			line(3*time.Second, "nudge", 200, "unattended_check_retry_scheduled", `"reason":"rate_limit","err":"GitHub API rate limit exceeded"`),
			line(4*time.Second, "nudge", 200, "unattended_update_done", `"installed":"1.16.44"`),
		}, "\n")
		got, ok := ParseRemoteUpdateLogOutcome([]byte(log), base)
		if !ok {
			t.Fatal("expected outcome")
		}
		if got.Status != "installed" || !got.OK || got.InstalledVersion != "1.16.44" || !got.IsTerminal() {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("retrying is non-terminal", func(t *testing.T) {
		log := strings.Join([]string{
			line(1*time.Second, "nudge", 201, "unattended_update_start", `"current":"1.16.43"`),
			line(2*time.Second, "nudge", 201, "unattended_check_retry_scheduled", `"reason":"rate_limit","err":"GitHub API rate limit exceeded"`),
		}, "\n")
		got, ok := ParseRemoteUpdateLogOutcome([]byte(log), base)
		if !ok || got.Status != "retrying" || !got.OK || got.IsTerminal() || !strings.Contains(got.Detail, "rate limit") {
			t.Fatalf("got = %+v ok=%v", got, ok)
		}
	})

	t.Run("hygiene failure supersedes install done", func(t *testing.T) {
		log := strings.Join([]string{
			line(1*time.Second, "nudge", 202, "unattended_install_done", `"installed":"1.16.44"`),
			line(2*time.Second, "nudge", 202, "unattended_hygiene_failed", `"err":"launchctl bootstrap failed\u001b[31m\n"`),
		}, "\n")
		got, ok := ParseRemoteUpdateLogOutcome([]byte(log), base)
		if !ok || got.Status != "failed" || got.OK || !got.IsTerminal() {
			t.Fatalf("got = %+v ok=%v", got, ok)
		}
		if strings.Contains(got.Error, "\x1b") || !strings.Contains(got.Error, "launchctl bootstrap failed") {
			t.Fatalf("unsanitized error = %q", got.Error)
		}
	})

	t.Run("current and skipped reasons", func(t *testing.T) {
		cur, ok := ParseRemoteUpdateLogOutcome([]byte(line(2*time.Second, "nudge-fallback", 300, "unattended_skipped", `"reason":"current"`)), base)
		if !ok || cur.Status != "current" || !cur.OK || !cur.IsTerminal() {
			t.Fatalf("current = %+v ok=%v", cur, ok)
		}
		skip, ok := ParseRemoteUpdateLogOutcome([]byte(line(2*time.Second, "nudge", 301, "unattended_skipped", `"reason":"auto_install_off"`)), base)
		if !ok || skip.Status != "skipped" || !skip.OK || skip.Detail != "auto_install_off" || !skip.IsTerminal() {
			t.Fatalf("skipped = %+v ok=%v", skip, ok)
		}
	})

	t.Run("clock skew tolerance and oversize truncation", func(t *testing.T) {
		pad := bytes.Repeat([]byte("garbage\n"), (maxRemoteUpdateLogBytes/8)+10)
		// 1 minute earlier than controller's nudgeAt is within the 2m skew window.
		entry := line(-1*time.Minute, "nudge", 400, "unattended_check_failed", `"err":"rate limit"`)
		data := append(pad, []byte("\n"+entry+"\n")...)
		got, ok := ParseRemoteUpdateLogOutcome(data, base)
		if !ok || got.Status != "failed" || got.OK || got.Error != "rate limit" {
			t.Fatalf("got = %+v ok=%v", got, ok)
		}
	})
}

type stubUpdateLogFetcher struct {
	data  []byte
	err   error
	calls int
}

func (f *stubUpdateLogFetcher) FetchUpdateLogTail(context.Context) ([]byte, error) {
	f.calls++
	return f.data, f.err
}

// #3729: PollRemoteNudgeOutcome tracks a pending nudge from nudged -> retrying
// -> failed (or installed), stops polling once terminal, and never overwrites
// a newer nudge pass.
func TestPollRemoteNudgeOutcome_LifecycleAndConcurrencyGuard(t *testing.T) {
	setupSessionXDGPathEnv(t)
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	if err := RecordRemoteNudges("1.16.44", []NudgeResult{{Name: "lab", Outcome: NudgeOutcomeSent}}, t0); err != nil {
		t.Fatal(err)
	}

	// Poll 1: remote is still retrying -> record becomes "retrying" and stays pending.
	retryingLog := fmt.Sprintf(`{"time":%q,"msg":"unattended_check_retry_scheduled","trigger":"nudge","pid":9,"err":"GitHub API rate limit exceeded"}`+"\n", t0.Add(5*time.Second).Format(time.RFC3339))
	fetcher := &stubUpdateLogFetcher{data: []byte(retryingLog)}
	rec, updated := PollRemoteNudgeOutcome(context.Background(), "lab", fetcher, t0.Add(30*time.Second))
	if !updated || rec.Outcome != "retrying" || rec.RemoteOutcome != "retrying" || !rec.OK {
		t.Fatalf("poll 1: updated=%v rec=%+v", updated, rec)
	}
	if _, stillPending := PendingRemoteNudge("lab", t0.Add(time.Minute)); !stillPending {
		t.Fatal("retrying outcome must stay pending for the next poll")
	}

	// Poll 2: remote failed -> terminal, ok=false, error populated.
	failedLog := retryingLog + fmt.Sprintf(`{"time":%q,"msg":"unattended_check_failed","trigger":"nudge","pid":9,"err":"GitHub API rate limit exceeded"}`+"\n", t0.Add(2*time.Minute).Format(time.RFC3339))
	fetcher.data = []byte(failedLog)
	rec, updated = PollRemoteNudgeOutcome(context.Background(), "lab", fetcher, t0.Add(3*time.Minute))
	if !updated || rec.Outcome != "failed" || rec.RemoteOutcome != "failed" || rec.OK || !strings.Contains(rec.Error, "rate limit") {
		t.Fatalf("poll 2: updated=%v rec=%+v", updated, rec)
	}

	// Poll 3: terminal outcome must not invoke SSH again.
	callsBefore := fetcher.calls
	if _, updated := PollRemoteNudgeOutcome(context.Background(), "lab", fetcher, t0.Add(4*time.Minute)); updated || fetcher.calls != callsBefore {
		t.Fatalf("terminal outcome must not poll again: updated=%v calls=%d->%d", updated, callsBefore, fetcher.calls)
	}

	// Concurrency guard: a new nudge at t1 must not be overwritten by a stale
	// outcome carrying t0.
	t1 := t0.Add(time.Hour)
	if err := RecordRemoteNudges("1.16.45", []NudgeResult{{Name: "lab", Outcome: NudgeOutcomeSent}}, t1); err != nil {
		t.Fatal(err)
	}
	if _, saved, err := RecordRemoteNudgeOutcome("lab", t0, RemoteNudgeOutcome{Status: "failed", OK: false, Error: "stale"}); err != nil || saved {
		t.Fatalf("stale poll must not overwrite newer nudge: saved=%v err=%v", saved, err)
	}
	latest := LoadRemoteNudges()
	if len(latest) != 1 || latest[0].AskedVersion != "1.16.45" || latest[0].Outcome != "nudged" {
		t.Fatalf("newer nudge clobbered: %+v", latest)
	}
}

func TestSSHRunner_FetchUpdateLogTail_CommandCapAndHostValidation(t *testing.T) {
	var gotCmd string
	big := bytes.Repeat([]byte("x"), maxRemoteUpdateLogBytes+500)
	r := &SSHRunner{
		Host: "u@remote",
		remoteExecFn: func(_ context.Context, remoteCmd string, stdin []byte) ([]byte, error) {
			gotCmd = remoteCmd
			if stdin != nil {
				t.Errorf("unexpected stdin")
			}
			return big, nil
		},
	}
	out, err := r.FetchUpdateLogTail(context.Background())
	if err != nil {
		t.Fatalf("FetchUpdateLogTail: %v", err)
	}
	if gotCmd != remoteUpdateLogTailCmd {
		t.Fatalf("remoteCmd = %q, want %q", gotCmd, remoteUpdateLogTailCmd)
	}
	if len(out) != maxRemoteUpdateLogBytes {
		t.Fatalf("len(out) = %d, want capped at %d", len(out), maxRemoteUpdateLogBytes)
	}

	// Host validation must refuse option-injection hosts when using real SSH.
	bad := &SSHRunner{Host: "-oProxyCommand=evil"}
	if _, err := bad.FetchUpdateLogTail(context.Background()); err == nil {
		t.Fatal("expected ValidateSSHHost to reject option-injection host")
	}
}

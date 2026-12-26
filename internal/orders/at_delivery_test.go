package orders

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestReminderOnceMissedWhileBusy(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	h := reminderHarness(t, "2027-01-09 10:17 UTC\ndo: lunch", due.Add(-time.Hour))
	h.fail = errors.New("busy")
	if h.tick(due.Add(58*time.Minute)) != ResultSendFailed ||
		h.tick(due.Add(59*time.Minute-15*time.Second)) != ResultSendFailed ||
		h.tick(due.Add(59*time.Minute)) != ResultNotDue || h.tick(due.Add(time.Hour)) != ResultSendFailed {
		t.Fatal("expected failure")
	}
	h.fail = nil
	env := h.env(due.Add(time.Hour + time.Second))
	var notices []string
	env.Notify = func(text string) error {
		notices = append(notices, text)
		if len(notices) <= 5 {
			return errors.New("outbox unavailable")
		}
		return nil
	}
	var attempts []int
	for i := 0; i <= 31; i++ {
		out, err := Tick(env)
		if err != nil || len(out) != 1 || i == 30 && out[0].Result != ResultSkipped {
			t.Fatal(out, err)
		}
		if len(notices) > len(attempts) {
			attempts = append(attempts, i)
		}
		env.Now = env.Now.Add(time.Minute)
	}
	log, _ := os.ReadFile(filepath.Join(h.dir, LogFileName))
	if !reflect.DeepEqual(attempts, []int{0, 1, 3, 7, 15, 30}) || strings.Count(string(log), "\n") != 4 ||
		strings.Count(string(log), "human outbox") != 2 || notices[0] != notices[5] ||
		!strings.Contains(notices[0], "x scheduled for 2027-01-09T10:17:00Z. lunch") {
		t.Fatal(attempts, notices, string(log))
	}
	if h.tick(due) != ResultNotDue || len(h.sent) != 0 {
		t.Fatal("rollback reopened a skipped one-time reminder")
	}
	s := LoadState(h.dir)["x"]
	if s.Reminder.Done || s.Reminder.NextAt != nil || !s.Reminder.SkippedAt.Equal(due) {
		t.Fatalf("missed once: %+v", s)
	}
}

func TestReminderLastDayBackoff(t *testing.T) {
	due := time.Date(2027, 1, 10, 7, 30, 0, 0, time.UTC)
	h := reminderHarness(t, "23:30 America/Los_Angeles\nexpires: 2027-01-09", due.Add(-time.Hour))
	env := h.env(due)
	env.Loc = time.UTC
	var attempts []int
	var notices []string
	env.Send = func(_, _ string) (SendResult, error) {
		attempts = append(attempts, int(env.Now.Sub(due)/time.Minute))
		return SendResult{Delivered: true, Unclear: true}, nil
	}
	env.Notify = func(s string) error { notices = append(notices, s); return nil }
	for i := 0; i <= 61; i++ {
		env.Now = due.Add(time.Duration(i) * time.Minute)
		if _, err := Tick(env); err != nil {
			t.Fatal(err)
		}
	}
	log, _ := os.ReadFile(filepath.Join(h.dir, LogFileName))
	if !reflect.DeepEqual(attempts, []int{0, 1, 3, 7, 15, 30, 45, 60}) ||
		len(notices) != 1 || notices[0] != "Missed reminder x scheduled for 2027-01-09T23:30:00-08:00." ||
		strings.Count(string(log), "\n") != 2 || !strings.Contains(string(log), "skipped") {
		t.Fatal(attempts, notices, string(log))
	}
	env.Now = due.AddDate(0, 0, 1)
	if out, err := Tick(env); err != nil || len(out) != 1 || out[0].Result != ResultExpired || len(notices) != 1 {
		t.Fatal(out, err, notices)
	}
	h = reminderHarness(t, "01:00 Asia/Tokyo\nexpires: 2027-01-09", due.AddDate(0, 0, -2))
	env = h.env(time.Date(2027, 1, 9, 16, 0, 0, 0, time.UTC))
	env.Loc = time.UTC
	if _, err := Tick(env); err != nil || len(h.sent) != 0 {
		t.Fatal("catch-up passed expiry")
	}
}

func TestReminderRefusalBeforeCatchUp(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	h := reminderHarness(t, "10:17 UTC", due.Add(-time.Hour))
	h.muted = true
	if h.tick(due) != ResultNotDelivered {
		t.Fatal("expected refusal")
	}
	h.muted = false
	env := h.env(due.AddDate(0, 0, 2))
	var notices []string
	env.Notify = func(text string) error {
		notices = append(notices, text)
		return nil
	}
	if out, err := Tick(env); err != nil || len(out) != 1 || out[0].Result != ResultWoke {
		t.Fatalf("catch-up: %v, %v", out, err)
	}
	env.Now = due.AddDate(0, 0, 3).Add(2 * time.Hour)
	if out, err := Tick(env); err != nil || len(out) != 1 || out[0].Result != ResultSkipped {
		t.Fatalf("sleep: %v, %v", out, err)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], due.Format(time.RFC3339)) || len(h.sent) != 1 {
		t.Fatalf("notices %v, sends %v", notices, h.sent)
	}
}

func TestReminderBrokenOutboxKeepsNextSlot(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	h := reminderHarness(t, "10:17 UTC", due.Add(-time.Hour))
	h.fail = errors.New("busy")
	if h.tick(due) != ResultSendFailed {
		t.Fatal("expected failure")
	}
	h.fail = nil
	env := h.env(due.Add(2 * time.Hour))
	env.Notify = func(string) error { return errors.New("outbox unavailable") }
	if out, err := Tick(env); err != nil || len(out) != 1 || out[0].Result != ResultSendFailed {
		t.Fatalf("notice: %v, %v", out, err)
	}
	// The last failed notice sets a wait that reaches past the next slot.
	next := due.AddDate(0, 0, 1)
	env.Now = next.Add(-time.Minute)
	if _, err := Tick(env); err != nil {
		t.Fatal(err)
	}
	env.Now = next
	if out, err := Tick(env); err != nil || len(out) != 1 || out[0].Result != ResultWoke || len(h.sent) != 1 {
		t.Fatalf("next day: %v, %v, sent %v", out, err, h.sent)
	}
	if s := LoadState(h.dir)["x"].Reminder; s.Notice != "" || !s.LastAt.Equal(next) {
		t.Fatalf("state: %+v", s)
	}
	log, _ := os.ReadFile(filepath.Join(h.dir, LogFileName))
	if strings.Count(string(log), "notice dropped") != 1 {
		t.Fatal(string(log))
	}
}

func TestReminderNeverCommitsBeforeSend(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	h := reminderHarness(t, "10:17 UTC", due.Add(-time.Hour))
	env := h.env(due)
	env.Send = func(name, text string) (SendResult, error) {
		s := LoadState(h.dir)[name]
		if s == nil || s.Reminder == nil || s.Reminder.LastAt != nil ||
			!s.Reminder.NextAt.Equal(due) || !s.LastWake.IsZero() {
			t.Fatalf("changed state before delivery: %+v", s)
		}
		if strings.Contains(text, "Late reminder") {
			t.Fatal("on-time send marked late")
		}
		return SendResult{Delivered: true, Unclear: true}, nil
	}
	out, err := Tick(env)
	if err != nil || len(out) != 1 || out[0].Result != ResultNotDelivered {
		t.Fatalf("ambiguous response: %+v %v", out, err)
	}
	if h.tick(due.Add(time.Minute)) != ResultWoke || len(h.sent) != 1 || LoadState(h.dir)["x"].Reminder.Notice != "" {
		t.Fatal("ambiguous delivery was not retried")
	}
}

func TestReminderAndCheckShareOneTick(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	h := reminderHarness(t, "10:17 UTC\n\n"+ciOrder, due.Add(-time.Hour))
	if got := h.tick(due); got != "woke,baseline" {
		t.Fatal(got)
	}
	if h.runs != 1 || len(h.sent) != 1 {
		t.Fatal("reminder ran a check or swallowed a check baseline")
	}
	h.value = "red"
	if got := h.tick(due.Add(15 * time.Minute)); got != "not-due,woke" {
		t.Fatal(got)
	}
	if h.runs != 2 || len(h.sent) != 2 {
		t.Fatal("changed check did not wake independently")
	}
}

func TestReminderLockAndFirstTickAfterSleep(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	h := reminderHarness(t, "10:17 UTC", due.Add(-time.Hour))
	release, err := Lock(h.dir, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Tick(h.env(due))
	release()
	if !errors.Is(err, ErrLocked) || len(h.sent) != 0 {
		t.Fatal("concurrent tick sent a reminder")
	}
	if h.tick(due.Add(25*time.Minute)) != ResultWoke || len(h.sent) != 1 {
		t.Fatal("lost the first occurrence while asleep")
	}
	if !strings.Contains(h.sent[0], "2027-01-09T10:17:00Z") {
		t.Fatal("missing original time")
	}
	for _, tool := range []string{"Claude", "Codex", "Antigravity"} {
		if strings.Contains(h.sent[0], tool) {
			t.Fatalf("agent-specific instructions: %s", h.sent[0])
		}
	}
}

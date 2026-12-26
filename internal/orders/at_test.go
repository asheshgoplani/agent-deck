package orders

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func reminderUTC(t *testing.T) {
	old := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = old })
}

func TestReminderFormat(t *testing.T) {
	reminderUTC(t)
	for _, body := range []string{
		"at:", "at: 24:00 UTC", "at: 09:60 UTC", "at: 9:00 UTC", "at: 08:00 Bad/Zone",
		"at: Fri-Xxx 09:00 UTC", "at: 2027-02-29 09:00 UTC", "at: 09:00 UTC extra",
		"at: 09:00 UTC\nat: 10:00 UTC", "at: 09:00 UTC\ncheck: true", "at: 09:00 Local",
		"at: 09:00 UTC\nevery: 15m", "active: 08:00-10:00 UTC\nat: 09:00 UTC", "at: 09:00 UTC\nmax_wakes_per_day: 6",
		"at: 2027-03-28 02:30 Europe/Berlin",
		"at: 09:00 UTC\n## x\ncheck: true", "at: 09:00 UTC\n## x\nat: 10:00 UTC",
	} {
		if list, errs := Parse("## x\n" + body); len(errs) == 0 || len(list) != 0 {
			t.Errorf("accepted %q", body)
		}
	}
	text, err := Add(sampleOrders, Order{Name: "lunch", At: "13:33 Europe/Berlin", Do: "eat"})
	if err != nil {
		t.Fatal(err)
	}
	list, errs := Parse(text)
	if len(errs) != 0 || len(list) != 2 || list[0].Check != "cat ci.txt" ||
		Format(list[1]) != "## lunch\nat: 13:33 Europe/Berlin\ndo: eat" {
		t.Fatalf("%s: %v", text, errs)
	}
	for _, br := range []string{"\r", "\n"} {
		for _, o := range []Order{
			{Name: "x" + br, Check: "true"}, {Name: "x", Check: "true" + br}, {Name: "x", At: "13:33 UTC" + br},
			{Name: "x", Check: "true", Active: "08:00-10:00 UTC" + br}, {Name: "x", Check: "true", Expires: "2027-01-01" + br},
			{Name: "x", Check: "true", Do: br}, {Name: "x", Check: "true", AskFirst: br}, {Name: "x", Check: "true", Status: "paused" + br},
		} {
			if _, err := Add("", o); err == nil {
				t.Errorf("accepted %+v", o)
			}
		}
	}
	if got := list[1].slotTime(time.Date(2027, 1, 9, 12, 33, 0, 0, time.UTC)); got != "2027-01-09T13:33:00+01:00" {
		t.Fatal(got)
	}
	list, errs = Parse("## x\nat: lunch break\ncheck: true\nat: 25:00\nat: 09:00")
	if len(errs) != 0 || len(list) != 1 || list[0].Check != "true" || list[0].At != "" {
		t.Fatal(list, errs)
	}
	_, errs = Parse("## x\nat: 09:00")
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "at: 13:33 Europe/Berlin") {
		t.Fatal(errs)
	}
	_, errs = Parse("# notes\n## x\ncheck: true\nat: 09:00 UTC")
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "line 4") {
		t.Fatal(errs)
	}
}

func reminderHarness(t *testing.T, body string, added time.Time) *harness {
	t.Helper()
	reminderUTC(t)
	text := "## x\nat: " + body + "\n"
	h := newHarness(t, text)
	list, errs := Parse(text)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := SeedReminder(h.dir, list[0], added); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestReminderCalendar(t *testing.T) {
	// All input instants are UTC. Each tick reloads the file and JSON.
	for _, c := range []struct{ spec, added, due, next string }{
		{"13:33 Europe/Berlin", "01-08 12:34", "01-09 12:33", "01-10 12:33"},
		{"Sun 11:47 UTC", "01-09 11:47", "01-10 11:47", "01-17 11:47"},
		{"Mon-Fri 09:00 UTC", "01-08 09:01", "01-11 09:00", "01-12 09:00"},
		{"02:30 Europe/Berlin", "03-27 02:00", "03-28 01:00", "03-29 00:30"},
		{"Sun 02:30 Europe/Berlin", "03-27 02:00", "03-28 01:00", "04-04 00:30"},
		{"02:30 Europe/Berlin", "10-30 02:00", "10-31 00:30", "11-01 01:30"},
	} {
		t.Run(c.spec+c.added, func(t *testing.T) {
			at := func(s string) time.Time {
				v, err := time.Parse("2006-01-02 15:04", "2027-"+s)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			start, due := at(c.added), at(c.due)
			h := reminderHarness(t, c.spec, start)
			if h.tick(start) != ResultNotDue || !LoadState(h.dir)["x"].Reminder.NextAt.Equal(due) {
				t.Fatal("wrong first slot")
			}
			if h.tick(due.Add(-time.Second)) != ResultNotDue || h.tick(due) != ResultWoke {
				t.Fatal("early or missing reminder")
			}
			if strings.HasPrefix(c.added, "03-") && (!strings.Contains(h.sent[0], "02:30") ||
				!strings.Contains(h.sent[0], "03:00:00+02:00") || h.tick(at("03-28 01:30")) != ResultNotDue) {
				t.Fatalf("wrong gap delivery: %v", h.sent)
			}
			for _, now := range []time.Time{due, due.Add(time.Hour), start, due} {
				if h.tick(now) != ResultNotDue {
					t.Fatalf("replayed at %v", now)
				}
			}
			r := LoadState(h.dir)["x"].Reminder
			if !r.NextAt.Equal(at(c.next)) || !r.LastAt.Equal(due) || len(h.sent) != 1 || h.runs != 0 {
				t.Fatalf("after rollback: %+v sends=%d runs=%d", r, len(h.sent), h.runs)
			}
		})
	}
}

func TestReminderCatchUp(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	for _, delay := range []time.Duration{time.Hour, time.Hour + time.Second} {
		h := reminderHarness(t, "10:17 UTC", due.AddDate(-2, 0, 0))
		now := due.Add(delay)
		got := h.tick(now)
		r := LoadState(h.dir)["x"].Reminder
		if delay == time.Hour {
			if got != ResultWoke || len(h.sent) != 1 || !strings.Contains(h.sent[0], "Late reminder scheduled for 2027-01-09T10:17:00Z") ||
				!r.SkippedAt.Equal(due.AddDate(0, 0, -1)) {
				t.Fatalf("catch-up: %s %v %+v", got, h.sent, r)
			}
		} else if got != ResultSkipped || len(h.sent) != 0 || !r.SkippedAt.Equal(due) {
			t.Fatalf("stale: %s %v %+v", got, h.sent, r)
		}
		if !r.NextAt.Equal(due.AddDate(0, 0, 1)) || h.tick(now) != ResultNotDue || h.tick(due) != ResultNotDue {
			t.Fatal("backlog replayed")
		}
	}
}

func TestReminderRetriesUntilConfirmed(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	h := reminderHarness(t, "2027-01-09 10:17 UTC\ndo: $(false)\nask_first: posting", due.Add(-time.Hour))
	h.fail = errors.New("busy")
	if h.tick(due) != ResultSendFailed {
		t.Fatal("busy send consumed")
	}
	h.fail, h.muted = nil, true
	if h.tick(due.Add(time.Minute)) != ResultNotDelivered {
		t.Fatal("muted send consumed")
	}
	s := LoadState(h.dir)["x"]
	if s.Reminder.Done || s.Reminder.LastAt != nil || !s.Reminder.NextAt.Equal(due) || !s.LastWake.IsZero() {
		t.Fatalf("premature commit: %+v", s)
	}
	s.WakeDay, s.WakesToday, s.CapNoticed = "2027-01-09", 99, true
	if err := SaveState(h.dir, State{"x": s}); err != nil {
		t.Fatal(err)
	}
	h.muted = false
	now := due.Add(3 * time.Minute)
	if h.tick(now) != ResultWoke || h.tick(due) != ResultDone || len(h.sent) != 1 || h.runs != 0 {
		t.Fatalf("once: %v", h.sent)
	}
	if !strings.HasPrefix(h.sent[0], "[ORDER x] Late reminder") {
		t.Fatal(h.sent[0])
	}
	for _, want := range []string{"Do: $(false)", "posting", "agent-deck conductor notify", "NEED:", "Do not add or change orders"} {
		if !strings.Contains(h.sent[0], want) {
			t.Errorf("missing %q in %s", want, h.sent[0])
		}
	}
	s = LoadState(h.dir)["x"]
	if !s.LastWake.Equal(now) || !s.Reminder.LastAt.Equal(due) || s.Reminder.NextAt != nil || !s.Reminder.Done {
		t.Fatalf("after delivery: %+v", s)
	}
}

func TestReminderGuards(t *testing.T) {
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	h := reminderHarness(t, "10:17 UTC\nstatus: paused", due.Add(-time.Hour))
	if h.tick(due) != ResultPaused || WriteFile(h.dir, "## x\nat: 10:17 UTC\n") != nil ||
		h.tick(due.Add(time.Minute)) != ResultNotDue || len(h.sent) != 0 || h.tick(due.AddDate(0, 0, 1)) != ResultWoke {
		t.Fatal("paused slot replayed or next slot lost")
	}
	h = newHarness(t, "## x\nat: 10:17 UTC\n\n"+ciOrder)
	path := filepath.Join(h.dir, StateFileName)
	for _, file := range []string{path + ".corrupt", path} {
		if err := os.WriteFile(file, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.tick(due); got != "not-due,baseline" || len(h.sent) != 0 || !LoadState(h.dir)["x"].Reminder.NextAt.Equal(due.AddDate(0, 0, 1)) {
		t.Fatal(got)
	}
	h.value = "red"
	if got := h.tick(due.Add(15 * time.Minute)); got != "not-due,woke" {
		t.Fatal(got)
	}
	data, _ := os.ReadFile(path + ".corrupt")
	log, _ := os.ReadFile(filepath.Join(h.dir, LogFileName))
	if string(data) != path || strings.Count(string(log), StateFileName) != 1 || h.runs != 2 || len(h.sent) != 1 {
		t.Fatal(string(data), string(log), h.runs, h.sent)
	}
}

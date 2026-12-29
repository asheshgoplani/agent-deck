package orders

import (
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	ReminderGrace = time.Hour
	ResultSkipped = "skipped"
	ResultDone    = "done"
)

type schedule struct {
	loc    *time.Location
	until  string
	days   [7]bool
	minute time.Duration
	once   *time.Time
}

// Local is the zone of this machine. Tests swap it instead of time.Local:
// running timers read that global, so writing it is a data race.
var Local = time.Local

// HostZone resolves Local once when adding a reminder or displaying a list.
func HostZone() string {
	link, _ := os.Readlink("/etc/localtime")
	data, _ := os.ReadFile("/etc/timezone")
	for _, z := range []string{Local.String(), strings.TrimPrefix(os.Getenv("TZ"), ":"), link, strings.TrimSpace(string(data))} {
		if _, name, ok := strings.Cut(z, "/zoneinfo/"); ok {
			z = name
		}
		if _, err := time.LoadLocation(z); err == nil && z != "" && z != "Local" {
			return z
		}
	}
	return ""
}

func parseAt(spec string) (schedule, error) {
	var a schedule
	bad := fmt.Errorf("at requires [Mon, Mon-Fri or YYYY-MM-DD] HH:MM and an IANA zone, e.g. at: 13:33 Europe/Berlin, got %q", spec)
	f := strings.Fields(spec)
	if len(f) == 0 {
		return a, bad
	}
	var selector string
	if !strings.Contains(f[0], ":") {
		selector, f = f[0], f[1:]
	}
	if len(f) != 2 || len(f[0]) != 5 || f[1] == "Local" {
		return a, bad
	}
	clock, err := time.Parse("15:04", f[0])
	if err != nil {
		return a, bad
	}
	a.minute = time.Duration(clock.Hour()*60+clock.Minute()) * time.Minute
	a.loc, err = time.LoadLocation(f[1])
	if err != nil {
		return a, fmt.Errorf("unknown at time zone %q", f[1])
	}
	if day, err := time.Parse("2006-01-02", selector); err == nil {
		a.once = a.on(day, false)
		if a.once == nil {
			return a, fmt.Errorf("at time %q does not exist in %s", spec, a.loc)
		}
		return a, nil
	}
	if selector == "" {
		selector = "Sun-Sat"
	}
	first, last, span := strings.Cut(selector, "-")
	if !span {
		last = first
	}
	names := map[string]int{"Sun": 0, "Mon": 1, "Tue": 2, "Wed": 3, "Thu": 4, "Fri": 5, "Sat": 6}
	i, ok := names[first]
	end, valid := names[last]
	if !ok || !valid {
		return a, bad
	}
	for ; ; i = (i + 1) % 7 {
		a.days[i] = true
		if i == end {
			return a, nil
		}
	}
}

// day is a calendar date represented by UTC midnight. Try the offsets in
// chronological order so a fold always uses its first match.
func (a schedule) on(day time.Time, shiftGap bool) *time.Time {
	wall := day.Add(a.minute)
	for t := wall.Add(-24 * time.Hour).In(a.loc); !t.After(wall.Add(24 * time.Hour)); {
		_, offset := t.Zone()
		candidate := wall.Add(-time.Duration(offset) * time.Second).In(a.loc)
		_, actual := candidate.Zone()
		if actual == offset {
			return &candidate
		}
		_, end := t.ZoneBounds()
		if end.IsZero() || !end.After(t) {
			break
		}
		// With the old offset we'd land at or past the transition.
		// If the new clock has passed wall, use the transition itself.
		if shiftGap && !candidate.Before(end) {
			_, next := end.Zone()
			resume := end.UTC().Add(time.Duration(next) * time.Second)
			if wall.Before(resume) && resume.Before(day.AddDate(0, 0, 1)) {
				return &end
			}
		}
		t = end
	}
	return nil
}

// find searches inclusively, one calendar day at a time. Even after years
// offline we search from now, never replay the intervening days.
func (a schedule) find(from time.Time, step int) *time.Time {
	if a.once != nil {
		if step > 0 && a.once.Before(from) || step < 0 && a.once.After(from) {
			return nil
		}
		return a.once
	}
	y, m, d := from.In(a.loc).Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	// Catch up only through the last eligible calendar day.
	if step < 0 && a.until != "" && day.Format("2006-01-02") > a.until {
		day, _ = time.Parse("2006-01-02", a.until)
	}
	for ; day.Year() >= 0 && day.Year() <= 9999; day = day.AddDate(0, 0, step) {
		if !a.days[day.Weekday()] {
			continue
		}
		t := a.on(day, true)
		if t != nil && (step > 0 && !t.Before(from) || step < 0 && !t.After(from)) {
			return t
		}
	}
	return nil
}

// AtState belongs to a single schedule. LastAt is the last settled slot,
// whether delivered or skipped. LastWake remains the actual send time.
type AtState struct {
	At        string     `json:"at"`
	NextAt    *time.Time `json:"next_at"`
	LastAt    *time.Time `json:"last_at"`
	SkippedAt *time.Time `json:"skipped_at,omitempty"`
	Done      bool       `json:"done,omitempty"`
	Notice    string     `json:"notice,omitempty"` // pending urgent text for NextAt
	RetryAt   *time.Time `json:"retry_at,omitempty"`
}

// Without a saved slot, never infer a delivery opportunity from file timestamps.
func (o Order) ReminderInfo(s *OrderState, now time.Time) AtState {
	if s != nil && s.Reminder != nil && s.Reminder.At == o.At {
		return *s.Reminder
	}
	r := AtState{At: o.At, NextAt: o.when.find(now.Add(time.Nanosecond), 1)}
	if r.NextAt == nil {
		r.LastAt, r.SkippedAt = o.when.once, o.when.once
	}
	return r
}

// SeedReminder takes a parsed order under the edit lock on add or resume.
func SeedReminder(dir string, o Order, now time.Time) error {
	r := o.ReminderInfo(nil, now)
	if r.NextAt == nil && o.Status != StatusPaused {
		return fmt.Errorf("order %q: at time is in the past", o.Name)
	}
	st, err := readState(dir)
	if err != nil {
		return err
	}
	if s := st[o.Name]; o.Status == StatusPaused && s != nil && s.Reminder != nil && s.Reminder.At == o.At && s.Reminder.NextAt == nil {
		return nil // already settled
	}
	st[o.Name] = &OrderState{Reminder: &r}
	return SaveState(dir, st)
}

func (o Order) ReminderStatus(r AtState) string {
	switch {
	case o.Status == StatusPaused:
		return ResultPaused
	case r.NextAt != nil && o.Expired(*r.NextAt, o.when.loc):
		return ResultExpired
	case r.Done:
		return ResultDone
	}
	return StatusActive
}

func (o Order) missed(due time.Time) string {
	return strings.TrimSpace(fmt.Sprintf("Missed reminder %s scheduled for %s. %s", o.Name, o.slotTime(due), o.Do))
}

func tickReminder(env Env, o Order, s *OrderState, events *[]Outcome, save func() error) (Outcome, error) {
	out := Outcome{Order: o.Name, Result: ResultNotDue}
	a := o.when
	if s.Reminder == nil || s.Reminder.At != o.At {
		info := o.ReminderInfo(nil, env.Now)
		*s = OrderState{Reminder: &info}
		if err := save(); err != nil {
			return out, err
		}
	}
	r := s.Reminder
	if status := o.ReminderStatus(*r); status != StatusActive {
		out.Result, out.quiet = status, status == ResultExpired
		return out, nil
	}
	if r.NextAt == nil || env.Now.Before(*r.NextAt) {
		return out, nil
	}

	end := r.NextAt.Add(ReminderGrace)
	latest := a.find(env.Now, -1)
	newer := latest != nil && latest.After(*r.NextAt)
	if r.RetryAt != nil && !newer && env.Now.Add(dueGrace).Before(*r.RetryAt) {
		return out, nil
	}
	// Handle a refusal before a newer slot can supersede NextAt.
	if r.Notice != "" && env.Now.After(end) {
		// Only outbox retries can be scheduled beyond the grace hour.
		retrying := r.RetryAt != nil && r.RetryAt.After(end)
		if !retrying {
			s.SendFails = 0
			*events = append(*events, Outcome{Order: o.Name, Result: ResultSkipped, Detail: o.slotTime(*r.NextAt)})
		}
		err := fmt.Errorf("not configured")
		if env.Notify != nil {
			err = env.Notify(r.Notice)
		}
		if err != nil && newer {
			// A broken outbox must not hold back the next reminder.
			*events = append(*events, Outcome{Order: o.Name, Result: ResultSendFailed, Detail: "human outbox: notice dropped: " + oneLine(err.Error())})
			err, retrying = nil, false
		}
		if err != nil {
			out.Result, out.Detail, out.quiet = ResultSendFailed, "human outbox: "+oneLine(err.Error()), retrying
			s.SendFails++
			next := env.Now.Add(sendBackoff(s.SendFails, 15*time.Minute))
			r.RetryAt = &next
			return out, save()
		}
		if retrying {
			*events = append(*events, Outcome{Order: o.Name, Result: ResultSkipped, Detail: "human outbox: notice queued"})
		}
		out.quiet = true // the missed slot is already logged
		r.Notice, r.RetryAt, s.SendFails = "", nil, 0
	}

	// Jump directly to the newest due slot. Retain the latest skip even
	// when the newest slot succeeds or needs a retry.
	due := *r.NextAt
	if newer {
		r.SkippedAt = a.find(latest.Add(-time.Second), -1)
		r.LastAt, r.NextAt = r.SkippedAt, latest
		due = *latest
		out.quiet = false
		if err := save(); err != nil {
			return out, err
		}
	}
	out.Detail = due.Format(time.RFC3339)
	if env.Now.Sub(due) > ReminderGrace {
		r.SkippedAt = &due
		out.Result = ResultSkipped
	} else {
		reply, err := env.Send(o.Name, reminderText(o, due, env.Now))
		if err != nil || reply.Unclear || !reply.Delivered {
			out.Result, out.Detail = ResultNotDelivered, reply.Detail
			if err != nil {
				out.Result, out.Detail = ResultSendFailed, oneLine(err.Error())
			}
			out.quiet = r.Notice != ""
			if !out.quiet {
				r.Notice = o.missed(due)
			}
			s.SendFails++
			next := env.Now.Add(sendBackoff(s.SendFails, 15*time.Minute))
			if end := due.Add(ReminderGrace); next.After(end) {
				next = end
			}
			r.RetryAt = &next
			return out, save()
		}
		r.Notice = ""
		s.LastWake = env.Now
		r.Done = a.once != nil
		out.Result = ResultWoke
	}
	r.RetryAt, s.SendFails = nil, 0
	r.LastAt = &due
	r.NextAt = a.find(due.Add(time.Second), 1)
	return out, save()
}

func (a schedule) shifted(t time.Time) bool {
	t = t.In(a.loc)
	return time.Duration(t.Hour()*60+t.Minute())*time.Minute != a.minute
}

func (o Order) slotTime(due time.Time) string {
	stamp := due.In(o.when.loc).Format(time.RFC3339)
	if o.when.shifted(due) {
		stamp += " (requested " + o.At + ")"
	}
	return stamp
}

func reminderText(o Order, due, now time.Time) string {
	label := "Reminder"
	if now.Sub(due) >= time.Minute {
		label = "Late reminder"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s] %s scheduled for %s.\n", WakePrefix, o.Name, label, o.slotTime(due))
	if o.Do != "" {
		fmt.Fprintf(&b, "Do: %s\n", o.Do)
	} else {
		fmt.Fprintf(&b, "Do: remind the owner about %s.\n", o.Name)
	}
	if o.AskFirst != "" {
		fmt.Fprintf(&b, "Before %s, ask the owner with a NEED: line.\n", o.AskFirst)
	}
	b.WriteString("Use agent-deck conductor notify to reach the owner. Nobody is watching this turn. ")
	b.WriteString("Use NEED: for permission. Do not add or change orders from this run.")
	return b.String()
}

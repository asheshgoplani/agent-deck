package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// Issue #3338: a session that reports to nobody (a --no-parent launch, a
// handed-over session, a launch from a shell or another harness) had no
// per-session completion on the CLI, so agents scraped its pane for the
// ===AGENTDECK_DONE=== line. On the alternate screen (Codex, Claude Code's
// fullscreen TUI) tmux keeps no scrollback, so a done line that scrolled off
// was lost. The notify-daemon already records every session's completion in
// the completion ledger, linked or not; `session show --json` and
// `session wait` read the done line from that record, never from the pane.

// sessionDone is the completion the daemon recorded for one session.
type sessionDone struct {
	Status  string
	Summary string
	At      time.Time // when the completion was recorded (done_at)
	// Latest is At, or the later turn that repeated the same done line
	// (the ledger counts an identical repeat instead of re-recording it).
	Latest time.Time
}

// ledgerProfile is the profile name the ledger is keyed on: the one session
// storage resolves to, so an inferred profile that falls back to another
// matches the entries the daemon writes for the sessions this CLI loads.
func ledgerProfile(profile string) string {
	if p, err := session.ResolveProfileForStorageQuiet(profile); err == nil && p != "" {
		return p
	}
	return session.GetEffectiveProfile(profile)
}

// ledgerDone reads a session's recorded completion, scoped to the profile:
// the ledger is host-wide, and an entry of another profile, or with no
// profile, is not this session's (fail closed, as the #2539 export does).
func ledgerDone(profile, id string) (sessionDone, bool) {
	e, ok := session.ReadLedgerEntry(id)
	if !ok || e.Status == "" || e.ChildID != id {
		return sessionDone{}, false
	}
	if strings.TrimSpace(e.Profile) == "" || e.Profile != ledgerProfile(profile) {
		return sessionDone{}, false
	}
	d := sessionDone{Status: e.Status, Summary: e.Summary, At: e.FinishedAt, Latest: e.FinishedAt}
	if e.LastRepeatAt.After(d.Latest) {
		d.Latest = e.LastRepeatAt
	}
	return d, true
}

// doneAtString formats a completion time the way `session children` does.
func doneAtString(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.Format(time.RFC3339)
}

// addDoneJSON adds done_status, done_summary and done_at (the names
// `session children --json` uses) when the session has a recorded completion.
func addDoneJSON(m map[string]interface{}, profile, id string) (sessionDone, bool) {
	d, ok := ledgerDone(profile, id)
	if !ok {
		return d, false
	}
	m["done_status"] = d.Status
	m["done_summary"] = d.Summary
	if at := doneAtString(d.At); at != "" {
		m["done_at"] = at
	}
	return d, true
}

// Exit codes of `session wait`. 1 is a usage or load error and 2 an unknown
// session, as everywhere else in the CLI.
const (
	waitExitOK      = 0 // every session finished with status=ok
	waitExitFailed  = 4 // every session finished, at least one with status=fail
	waitExitEnded   = 5 // a session went to error/stopped or was removed without a new completion
	waitExitTimeout = 6 // --timeout passed first
)

// waitEndedGrace is how long a session must stay error/stopped/removed with
// no new completion before the wait reports it ended. A worker that prints
// its done line and exits at once is gone before the daemon has written its
// ledger entry; a status can also read error for one poll.
const waitEndedGrace = 10 * time.Second

// waitState is one poll's view of one session.
type waitState struct {
	Exists  bool
	Title   string
	Status  string
	Done    sessionDone
	HasDone bool
}

// waitTarget is a session `session wait` follows, resolved once at start.
type waitTarget struct {
	ID    string
	Title string
}

// waitEvent is one JSONL line of `session wait --json`.
type waitEvent struct {
	Event       string   `json:"event"` // done | ended | removed | timeout
	ID          string   `json:"id,omitempty"`
	Title       string   `json:"title,omitempty"`
	Status      string   `json:"status,omitempty"`
	DoneStatus  string   `json:"done_status,omitempty"`
	DoneSummary string   `json:"done_summary,omitempty"`
	DoneAt      string   `json:"done_at,omitempty"`
	Pending     []string `json:"pending,omitempty"`
}

// waitDeps is what runSessionWait needs from the world; tests replace it.
type waitDeps struct {
	probe func(ids []string) (map[string]waitState, error)
	now   func() time.Time
	sleep func(time.Duration)
}

// runSessionWait polls until every target has a completion at or after since,
// has ended without one (for waitEndedGrace), or the timeout passes. timeout 0
// waits without limit.
func runSessionWait(targets []waitTarget, since time.Time, timeout, interval time.Duration, deps waitDeps, jsonOut bool, w io.Writer) int {
	emit := func(ev waitEvent) {
		if jsonOut {
			b, _ := json.Marshal(ev)
			_, _ = fmt.Fprintln(w, string(b))
			return
		}
		// Text mode prints titles and summaries a session wrote: control
		// characters (escape sequences, newlines) are dropped so they cannot
		// drive the reader's terminal or forge lines.
		ev.Title, ev.DoneSummary = termtext.CleanField(ev.Title), termtext.CleanField(ev.DoneSummary)
		switch ev.Event {
		case "done":
			line := fmt.Sprintf("done %s (%s): %s", ev.Title, ev.ID, ev.DoneStatus)
			if ev.DoneSummary != "" {
				line += " - " + ev.DoneSummary
			}
			_, _ = fmt.Fprintln(w, line)
		case "ended":
			_, _ = fmt.Fprintf(w, "ended %s (%s): status %s, no new completion recorded\n", ev.Title, ev.ID, ev.Status)
		case "removed":
			_, _ = fmt.Fprintf(w, "removed %s (%s): the session no longer exists\n", ev.Title, ev.ID)
		case "timeout":
			_, _ = fmt.Fprintf(w, "timeout: still waiting on %s\n", strings.Join(ev.Pending, ", "))
		}
	}

	pending := make([]waitTarget, len(targets))
	copy(pending, targets)
	start := deps.now()
	anyFail, anyEnded := false, false
	failures := 0
	endedSince := map[string]time.Time{}
	const maxConsecutiveFailures = 5
	for {
		ids := make([]string, len(pending))
		for i, t := range pending {
			ids[i] = t.ID
		}
		states, err := deps.probe(ids)
		if err != nil {
			failures++
			if failures >= maxConsecutiveFailures {
				_, _ = fmt.Fprintf(os.Stderr, "session wait: %v\n", err)
				return 1
			}
		} else {
			failures = 0
			next := pending[:0]
			for _, t := range pending {
				st := states[t.ID]
				title := t.Title
				if st.Title != "" {
					title = st.Title
				}
				ended := !st.Exists || st.Status == "error" || st.Status == "stopped"
				if !ended {
					delete(endedSince, t.ID)
				} else if _, seen := endedSince[t.ID]; !seen {
					endedSince[t.ID] = deps.now()
				}
				switch {
				case st.HasDone && !st.Done.Latest.Before(since):
					emit(waitEvent{Event: "done", ID: t.ID, Title: title, Status: st.Status,
						DoneStatus: st.Done.Status, DoneSummary: st.Done.Summary, DoneAt: doneAtString(st.Done.At)})
					if st.Done.Status != "ok" {
						anyFail = true
					}
				case ended && deps.now().Sub(endedSince[t.ID]) >= waitEndedGrace:
					if st.Exists {
						emit(waitEvent{Event: "ended", ID: t.ID, Title: title, Status: st.Status})
					} else {
						emit(waitEvent{Event: "removed", ID: t.ID, Title: title})
					}
					anyEnded = true
				default:
					next = append(next, t)
				}
			}
			pending = next
			if len(pending) == 0 {
				switch {
				case anyEnded:
					return waitExitEnded
				case anyFail:
					return waitExitFailed
				default:
					return waitExitOK
				}
			}
		}
		if timeout > 0 && deps.now().Sub(start) >= timeout {
			names := make([]string, len(pending))
			for i, t := range pending {
				names[i] = t.ID
			}
			emit(waitEvent{Event: "timeout", Pending: names})
			return waitExitTimeout
		}
		deps.sleep(interval)
	}
}

// parseWaitSince reads --since: "now" (the default), "any" (a completion
// already recorded counts) or an RFC 3339 time. "now" is cut to the whole
// second, the precision a completion is stamped with, and a completion at
// since counts, so one recorded in the second the wait starts is not missed.
func parseWaitSince(v string, now time.Time) (time.Time, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "now":
		return now.Truncate(time.Second), nil
	case "any":
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
	if err != nil {
		return time.Time{}, fmt.Errorf("--since must be now, any or an RFC 3339 time (e.g. 2026-11-30T10:00:00Z), got %q", v)
	}
	return t, nil
}

// probeWaitStates is the live probe: a fresh registry read per poll, the
// status pass `session children` uses (its status check may look at the
// pane, as every CLI status does), and the completion ledger, which alone
// decides done.
func probeWaitStates(profile string) func(ids []string) (map[string]waitState, error) {
	return func(ids []string) (map[string]waitState, error) {
		instances, release, err := openSessionInstances(profile)
		if err != nil {
			return nil, err
		}
		defer release()
		byID := make(map[string]*session.Instance, len(instances))
		for _, inst := range instances {
			if inst != nil {
				byID[inst.ID] = inst
			}
		}
		var live []*session.Instance
		for _, id := range ids {
			if inst := byID[id]; inst != nil {
				live = append(live, inst)
			}
		}
		session.RefreshInstancesForCLIStatus(live)
		var pass session.StatusUpdatePass
		out := make(map[string]waitState, len(ids))
		for _, id := range ids {
			st := waitState{}
			if inst := byID[id]; inst != nil {
				_ = pass.UpdateStatusOnly(inst)
				st.Exists = true
				st.Title = inst.Title
				st.Status = StatusString(inst.Status)
			}
			st.Done, st.HasDone = ledgerDone(profile, id)
			out[id] = st
		}
		return out, nil
	}
}

func handleSessionWait(profile string, args []string) {
	fs := flag.NewFlagSet("session wait", flag.ContinueOnError)
	sinceFlag := fs.String("since", "now", "Count only a completion stamped at or after this: now (to the second), any, or an RFC 3339 time")
	timeout := fs.Duration("timeout", time.Hour, "Give up after this long (exit 6); 0 waits without limit")
	interval := fs.Duration("interval", 2*time.Second, "Poll interval")
	jsonOutput := fs.Bool("json", false, "Print one JSON event per line (done, ended, removed, timeout)")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session wait <id|title>... [options]")
		fmt.Println()
		fmt.Println("Wait until each session records a completion (its ===AGENTDECK_DONE=== line).")
		fmt.Println("The done line is read from the notify-daemon's completion ledger, never from")
		fmt.Println("the pane, so it works for sessions with no parent and on the alternate screen")
		fmt.Println("(Codex, fullscreen Claude).")
		fmt.Println()
		fmt.Println("Exit codes: 0 all finished ok, 4 all finished and one or more with status=fail,")
		fmt.Println("5 a session stayed error/stopped or was removed for 10s without a new completion,")
		fmt.Println("6 timeout, 2 unknown session, 1 usage or load error.")
		fmt.Println()
		fmt.Println("--since now (default) ignores a completion stamped before the second the wait")
		fmt.Println("started (a completion is stamped when its turn ended), so a worker that finished")
		fmt.Println("just before is missed: take the time before you launch or send and pass it, or")
		fmt.Println("use --since any for a session whose recorded completion is the one you want.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Printf("  t=$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ); agent-deck launch . -t w1 -no-parent -c codex -m \"...\"\n")
		fmt.Println("  agent-deck session wait w1 --since \"$t\" --timeout 30m --json")
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, false)
	if fs.NArg() == 0 {
		out.Error("session wait needs at least one session id or title", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if *interval < 200*time.Millisecond {
		out.Error("--interval must be at least 200ms", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if *timeout < 0 {
		out.Error("--timeout must not be negative", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	since, err := parseWaitSince(*sinceFlag, time.Now())
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	instances, release, err := openSessionInstances(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}
	var targets []waitTarget
	seen := map[string]bool{}
	for _, ident := range fs.Args() {
		inst, errMsg, errCode := ResolveSession(ident, instances)
		if inst == nil {
			release()
			out.Error(errMsg, errCode)
			if errCode == ErrCodeNotFound {
				exitCLI(2)
			}
			exitCLI(1)
		}
		if !seen[inst.ID] {
			seen[inst.ID] = true
			targets = append(targets, waitTarget{ID: inst.ID, Title: inst.Title})
		}
	}
	release()

	if note := noNotifyDaemonNote(session.ReadWriterStatus()); note != "" {
		fmt.Fprintln(os.Stderr, "warning: "+note)
	}

	code := runSessionWait(targets, since, *timeout, *interval, waitDeps{
		probe: probeWaitStates(profile),
		now:   time.Now,
		sleep: time.Sleep,
	}, *jsonOutput, os.Stdout)
	exitCLI(code)
}

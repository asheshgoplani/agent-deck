package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// handleSessionAck marks a waiting session seen without attaching to it
// (#3823). It applies the rule `session attach` applies before it shows a
// session: only a waiting (yellow) session turns seen, a running, starting,
// idle or stopped one is left alone. The visit time is taken before the
// status is read, so a turn that ends after that moment stays unseen.
// Nothing is typed into the session and its terminal is never resized.
func handleSessionAck(profile string, args []string) {
	fs := flag.NewFlagSet("session ack", flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("q", false, "Quiet mode")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session ack <id|title> [options]")
		fmt.Println()
		fmt.Println("Mark a waiting session as seen without attaching to it. A waiting (yellow)")
		fmt.Println("session turns idle (grey); a running, starting, idle or stopped one is left")
		fmt.Println("as it is. Nothing is typed into the session and its terminal is not resized.")
		fmt.Println()
		fmt.Println("A turn that ends after the command starts stays unseen: it is a turn you")
		fmt.Println("have not looked at yet.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck session ack worker")
		fmt.Println("  agent-deck session ack worker --json")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, *quiet)

	if fs.NArg() < 1 {
		fs.Usage()
		out.Error("session is required", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if fs.NArg() > 1 {
		fs.Usage()
		out.Error("only one session may be given", ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// The store stays open: the visit is written through it.
	storage, instances, _, err := loadSessionData(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}
	defer func() { _ = storage.Close() }()

	inst, errMsg, errCode := ResolveSession(fs.Arg(0), instances)
	if inst == nil {
		out.Error(errMsg, errCode)
		if errCode == ErrCodeNotFound {
			exitCLI(2)
		}
		exitCLI(1)
		return // unreachable, satisfies staticcheck SA5011
	}

	// The visit time comes first, as in attach: a turn that ends after it
	// stays unseen.
	acked, err := acknowledgeSessionVisit(storage, inst, time.Now())
	if err != nil {
		out.Error(fmt.Sprintf("failed to mark session seen: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// The visit can be recorded while a turn that ended after it keeps the
	// session waiting. This process holds the visit it just made in memory,
	// which a later `list` does not, so the status is read from a fresh load
	// of the store, the way `list` derives it.
	status := inst.GetStatusThreadSafe()
	if acked {
		status = statusAfterVisit(profile, inst.ID, status)
	}

	data := map[string]interface{}{
		"success":       true,
		"session_id":    inst.ID,
		"session_title": inst.Title,
		"acknowledged":  acked,
		"status":        string(status),
	}
	if acked && status == session.StatusWaiting {
		// Not an error: the visit is recorded, and the turn that ended after it
		// is one the user has not looked at yet.
		out.Success(fmt.Sprintf("Recorded your visit to '%s'; a turn that ended after it is still waiting", inst.Title), data)
		return
	}
	if acked {
		out.Success(fmt.Sprintf("Marked '%s' as seen", inst.Title), data)
		return
	}
	// Not an error: the rule is "only a waiting session turns seen", and the
	// session was not waiting. Quiet mode still says so on stderr.
	msg := fmt.Sprintf("'%s' was not marked seen (not waiting or state changed)", inst.Title)
	out.Success(msg, data)
	out.QuietNotice(msg)
}

// statusAfterVisit returns the status a fresh `list` of the profile shows for
// id, or fallback when that cannot be read.
func statusAfterVisit(profile, id string, fallback session.Status) session.Status {
	storage, instances, _, err := loadSessionData(profile)
	if err != nil {
		return fallback
	}
	defer func() { _ = storage.Close() }()
	for _, fresh := range instances {
		if fresh.ID != id {
			continue
		}
		session.RefreshInstancesForCLIStatus([]*session.Instance{fresh})
		var pass session.StatusUpdatePass
		_ = pass.UpdateStatusOnly(fresh)
		_ = fresh.Substate()
		return fresh.GetStatusThreadSafe()
	}
	return fallback
}

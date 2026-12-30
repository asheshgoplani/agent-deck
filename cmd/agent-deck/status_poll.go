package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Match one remote agent's existing subprocess budget across independent
// clients of the same host. Bound the wait behind a stalled listing.
const statusPollSlots = remoteAgentMaxConcurrent

// Linux PSI reports the share of time at least one task was stalled on
// memory. Use the recent ten-second average so a single reclaim hiccup does
// not throttle a host. Other systems retain the ordinary concurrency cap.
var statusPollPressure = func() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	data, err := os.ReadFile("/proc/pressure/memory")
	return err == nil && highMemoryPressure(string(data))
}

func highMemoryPressure(psi string) bool {
	for line := range strings.SplitSeq(psi, "\n") {
		if rest, ok := strings.CutPrefix(line, "some avg10="); ok {
			value, _, _ := strings.Cut(rest, " ")
			pct, err := strconv.ParseFloat(value, 64)
			return err == nil && pct >= 10 && pct <= 100
		}
	}
	return false
}

// A normal check claims one slot. A pressured check needs every slot, so
// even a normal check still finishing in a higher slot blocks new work.
// Closing the descriptors (including on process death) releases the locks.
// Keep the empty files in place so every process locks the same inodes.
func tryStatusPoll(dir string, pressure bool) (release func(), err error) {
	var held []*os.File
	closeAll := func() {
		for _, f := range held {
			_ = f.Close()
		}
	}
	for n := range statusPollSlots {
		path := filepath.Join(dir, fmt.Sprintf("status-poll-%d.lock", n))
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
		if err != nil {
			closeAll()
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil {
			_ = f.Close()
			if !pressure && errors.Is(err, syscall.EWOULDBLOCK) {
				continue
			}
			closeAll()
			return nil, err
		}
		held = append(held, f)
		if !pressure {
			break
		}
	}
	if len(held) == 0 {
		return nil, syscall.EWOULDBLOCK
	}
	return closeAll, nil
}

func beginStatusPoll(profile string, allProfiles, syncPoll bool) (func(), bool) {
	// Unknown-profile reads must create no files. Let the command report
	// its normal error without first creating the shared cache or locks.
	if !allProfiles && session.CheckProfileExists(profile) != nil {
		return func() {}, true
	}

	dir, err := ensureEffectiveCacheDir()
	if err == nil {
		deadline := time.Now().Add(5 * time.Second)
		for {
			release, err := tryStatusPoll(dir, statusPollPressure())
			if err == nil {
				return release, true
			}
			if !errors.Is(err, syscall.EWOULDBLOCK) {
				break
			}
			remaining := time.Until(deadline)
			if remaining <= 0 {
				// Only the explicit remote sync protocol can retry a failed poll
				// without treating the stored state as a new observation.
				if syncPoll {
					fmt.Fprintln(os.Stderr, "status checks busy, retry later")
					exitCLI(75)
					return func() {}, false
				}
				fmt.Fprintln(os.Stderr, "Live checks busy. Showing stored session states.")
				return func() {}, false
			}
			time.Sleep(min(remaining, 75*time.Millisecond+rand.N(75*time.Millisecond))) //nolint:gosec // G404: retry jitter does not require secure randomness
		}
	}
	// A read-only cache or unsupported locking must not disable status.
	return func() {}, true
}

// Keep list's ordinary array shape. An empty array has no row to mark,
// so stderr also identifies stored results. A status change timestamp
// cannot tell us when a pane was last checked.
func printStoredList(profile string, all, superseded, noArchived, asJSON, envelope bool) {
	res := runCore(profile, &jsonModeFlag{}, core.IDSessionList, core.SessionListIn{
		Profile: profile, AllProfiles: all, IncludeSuperseded: superseded, ExcludeArchived: noArchived,
	}, nil)
	if envelope {
		if res.Err == nil {
			res.Out = struct {
				core.SessionListOut
				Live bool `json:"live"`
			}{res.Out.(core.SessionListOut), false}
		}
		printEnvelope(res)
		if res.Err != nil {
			exitCLI(1)
		}
		return
	}
	if res.Err != nil {
		fmt.Fprintln(os.Stderr, core.AsError(res.Err).Message)
		exitCLI(1)
		return
	}
	listed := res.Out.(core.SessionListOut)
	if !asJSON {
		fmt.Printf("Profile: %s\n\n", listed.Profile)
		printSessionTable(listed.Sessions, true)
		fmt.Printf("\nTotal: %d sessions\n", len(listed.Sessions))
		return
	}
	type storedRow struct {
		core.SessionRow
		Live bool `json:"live"`
	}
	rows := make([]storedRow, 0, len(listed.Sessions))
	add := func(sessions []core.SessionRow) {
		for _, row := range sessions {
			row.Status = StatusString(session.Status(row.Status))
			row.StatusSource = "cached"
			rows = append(rows, storedRow{row, false})
		}
	}
	if all {
		for _, p := range listed.Profiles {
			add(p.Sessions)
		}
	} else {
		add(listed.Sessions)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rows); err != nil {
		fmt.Fprintln(os.Stderr, err)
		exitCLI(1)
	}
}

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Match one remote agent's existing subprocess budget across independent
// clients of the same host. Do not queue processes behind a stalled listing.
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

func beginStatusPoll(profile string, allProfiles, envelope bool) func() {
	// Unknown-profile reads must create no files. Let the command report
	// its normal error without first creating the shared cache or locks.
	if !allProfiles && session.CheckProfileExists(profile) != nil {
		return func() {}
	}

	dir, err := ensureEffectiveCacheDir()
	if err == nil {
		release, err := tryStatusPoll(dir, statusPollPressure())
		if err == nil {
			return release
		}
		if errors.Is(err, syscall.EWOULDBLOCK) {
			const msg = "status checks busy, retry later"
			if envelope {
				printEnvelope(&core.Result{ID: core.IDSessionList, Err: core.Errorf(core.CodeStorage, msg)})
			} else {
				fmt.Fprintln(os.Stderr, msg)
			}
			exitCLI(75) // EX_TEMPFAIL: remote pollers keep last-good rows and back off.
		}
	}
	// A read-only cache or unsupported locking must not disable status.
	return func() {}
}

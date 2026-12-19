package session

import (
	"fmt"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

// Issue #3617: the hook handler decides who fired a hook from what
// agent-deck itself launched for the instance: the ownership receipt (#1873),
// written at spawn, names the pane's initial process (the leader) and the
// descendants attributed to it, each by pid AND start identity. A pid alone
// names nothing (it is reused); the pair names one process for its life.

// maxLaunchReceiptBytes bounds the hook's read of a receipt (a real one is a
// few KiB even with every member).
const maxLaunchReceiptBytes = 1 << 20

// LaunchReceiptForHook reads the instance's ownership receipt for the hook
// handler, read-only: no lock, no directory creation, no symlink followed,
// a regular file of bounded size only. It returns nil and no error when
// there is none. Only a receipt in state "live" is returned: an unverified
// spawn marker or a receipt under recovery proves nothing about the pane.
func LaunchReceiptForHook(instanceID string) (*procowner.Receipt, error) {
	path, err := ownershipStore().Path(instanceID)
	if err != nil {
		return nil, err
	}
	data, err := ReadHookMarker(path, maxLaunchReceiptBytes)
	if err != nil {
		return nil, nil //nolint:nilerr // no receipt (or unreadable): no evidence
	}
	r, err := procowner.Decode(data)
	if err != nil {
		return nil, err
	}
	if r.InstanceID != instanceID {
		return nil, fmt.Errorf("receipt belongs to instance %q", r.InstanceID)
	}
	if strings.TrimSpace(r.State) != procowner.StateLive {
		return nil, nil
	}
	return r, nil
}

// ClaimLaunchReceiptForTest writes a live ownership receipt for instanceID
// whose leader is leaderPID, with members as attributed descendants, the
// way a spawn does (same prober, same store). Tests of the hook handler use
// it to stand a test process in for the pane's launched agent.
func ClaimLaunchReceiptForTest(instanceID string, leaderPID int, members ...int) error {
	store := ownershipStore()
	_, err := store.Commit(instanceID, func(existing *procowner.Receipt) (*procowner.Receipt, error) {
		var generation uint64 = 1
		if existing != nil {
			generation = existing.Generation + 1
		}
		r, err := procowner.Claim(ownershipProber, procowner.ClaimInput{
			InstanceID: instanceID, Generation: generation, PanePID: leaderPID,
			TmuxName: "test", Command: "test",
		})
		if err != nil {
			return nil, err
		}
		for _, pid := range members {
			info, err := ownershipProber.Inspect(pid)
			if err != nil {
				return nil, err
			}
			r.Members = append(r.Members, procowner.Member{
				PID: info.PID, StartID: info.StartID, PGID: info.PGID, UID: info.UID,
				Comm: info.Comm, Role: procowner.RoleDescendant,
			})
		}
		return r, nil
	})
	return err
}

// LaunchReceiptPathForTest is where the instance's ownership receipt lives.
func LaunchReceiptPathForTest(instanceID string) (string, error) {
	return ownershipStore().Path(instanceID)
}

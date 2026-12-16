package session

import (
	"fmt"
	"strings"
	"time"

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

// RefreshLaunchReceiptPaneChild is the receipt's member refresh for a pane
// whose root's direct child changed after the spawn window (issue #3617,
// round 4: a Claude restarted by hand in the pane's shell, or in the shell an
// exit-to-shell session leaves). Attribution at spawn records the leader's
// descendants for the first seconds only; this records pid as a member when,
// right now, it is a DIRECT child of the receipt's leader and the leader is
// still the process the spawn recorded (pid, start identity, uid, boot). The
// same pid + start-identity rule then applies to it as to any member. A
// process that started before the leader, runs as another user, or whose
// parent is not the leader is never added. It returns the receipt as it is
// on disk afterwards (nil when there is no live receipt or pid does not
// qualify).
//
// Round 5: the refresh runs only when the agent last proven to be the
// instance's own Claude in this receipt generation is GONE (its pid dead or
// its start identity another process's; owner_proven.go). While it lives,
// or when nothing was ever proven in this generation (a pane root that is
// itself an agent the rule cannot read), a direct child of the pane root
// never becomes a member by the refresh alone: it stays unknown, which is a
// visible deferral with its cure.
func RefreshLaunchReceiptPaneChild(instanceID string, pid int) (*procowner.Receipt, error) {
	if pid <= 1 {
		return nil, nil
	}
	store := ownershipStore()
	prober := ownershipProber
	var out *procowner.Receipt
	err := store.Update(instanceID, func(current *procowner.Receipt) error {
		if current.InstanceID != instanceID || strings.TrimSpace(current.State) != procowner.StateLive || current.Provider != prober.Name() {
			return procowner.ErrNoChange
		}
		if boot, err := prober.BootID(); err != nil || boot != current.BootID {
			return procowner.ErrNoChange
		}
		if procowner.VerifyMember(prober, current.Leader).State != procowner.StateOwned {
			return procowner.ErrNoChange
		}
		if !provenOwnerGone(instanceID, current, prober) {
			return procowner.ErrNoChange
		}
		leader, err := prober.Inspect(current.Leader.PID)
		if err != nil || leader.StartID != current.Leader.StartID || leader.UID != current.Leader.UID {
			return procowner.ErrNoChange
		}
		info, err := prober.Inspect(pid)
		if err != nil || info.PID != pid || info.PPID != leader.PID || info.UID != leader.UID || info.IsZombie() {
			return procowner.ErrNoChange
		}
		if cmp, err := procowner.CompareStart(prober, info.StartID, leader.StartID); err != nil || cmp < 0 {
			return procowner.ErrNoChange
		}
		m := procowner.Member{
			PID: info.PID, StartID: info.StartID, PGID: info.PGID, UID: info.UID,
			Comm: info.Comm, Role: procowner.RoleDescendant, SeenAt: time.Now().Unix(),
		}
		if current.HasMember(m) {
			cp := *current
			out = &cp
			return procowner.ErrNoChange
		}
		if len(current.Members) >= procowner.MaxMembers {
			return procowner.ErrNoChange
		}
		current.Members = append(current.Members, m)
		current.UpdatedAt = m.SeenAt
		cp := *current
		out = &cp
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

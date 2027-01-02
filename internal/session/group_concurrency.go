package session

import "fmt"

// Group concurrency control (v1.9.1).
//
// Motivation: on 2026-05-08, a 9-worker parallel launch into a single group
// triggered systemd-oomd to kill the entire conductor cgroup. The Factory
// Missions research established that serial-within-group is the working
// pattern; parallel agents conflict and duplicate work. v1.9.1 makes serial
// the default for newly-created groups while preserving backward compat for
// pre-existing groups (which keep their stored MaxConcurrent = 0 = unlimited).
//
// MaxConcurrent semantics:
//
//	<= 0  -> unlimited (legacy default; explicit opt-out)
//	   1  -> serial (default for groups created post-v1.9.1)
//	   N  -> cap at N simultaneous running sessions in the group

// IsAtCap reports whether the running count has reached the cap for a group.
// max <= 0 is treated as unlimited (never at cap).
func IsAtCap(running, max int) bool {
	if max <= 0 {
		return false
	}
	return running >= max
}

// CountOccupiedInGroup counts the sessions in the group that hold a slot for a
// queue drain: running ones and starting ones (claimed and still booting).
// Drains carry the cost of a row left at starting with no status detector to
// move it on: it holds a drain slot until it is sampled again.
func CountOccupiedInGroup(instances []*Instance, groupPath string) int {
	n := 0
	for _, inst := range instances {
		if inst != nil && inst.GroupPath == groupPath && (inst.Status == StatusRunning || inst.Status == StatusStarting) {
			n++
		}
	}
	return n
}

// CountLaunchSlotsHeldInGroup counts the sessions in the group that hold a
// slot against a new launch: running ones, and starting ones whose tmux
// session is alive. A CLI start stores "starting" and exits, and nothing
// moves the row to "running" until the session is sampled again, so counting
// only "running" let every quick start through a cap of 1. The liveness check
// keeps a stale row (stored starting, pane gone) from blocking a launch.
func CountLaunchSlotsHeldInGroup(instances []*Instance, groupPath string) int {
	n := 0
	for _, inst := range instances {
		if inst == nil || inst.GroupPath != groupPath {
			continue
		}
		if inst.Status == StatusRunning || (inst.Status == StatusStarting && inst.Exists()) {
			n++
		}
	}
	return n
}

// ShouldQueue reports whether a new launch into groupPath must be queued
// because the group is at its MaxConcurrent cap.
func ShouldQueue(instances []*Instance, groupPath string, maxConcurrent int) bool {
	if maxConcurrent <= 0 {
		return false // unlimited: no tmux probe
	}
	return IsAtCap(CountLaunchSlotsHeldInGroup(instances, groupPath), maxConcurrent)
}

// GroupFullOfLive reports whether live sessions fill the group's cap. Unlike
// ShouldQueue it does not trust a stored "running": after a reboot that row
// can belong to a pane that is gone. An unreadable tmux server counts as live.
func GroupFullOfLive(instances []*Instance, groupPath string, maxConcurrent int) bool {
	if maxConcurrent <= 0 {
		return false
	}
	live := 0
	for _, inst := range instances {
		if inst == nil || inst.GroupPath != groupPath || (inst.Status != StatusRunning && inst.Status != StatusStarting) {
			continue
		}
		ts := inst.GetTmuxSession()
		if ts == nil {
			continue
		}
		if exists, err := ts.ProbeExists(); exists || err != nil {
			live++
		}
	}
	return IsAtCap(live, maxConcurrent)
}

// GroupFullMessage is the refusal of a start that must not queue.
func GroupFullMessage(groupPath string, maxConcurrent int) string {
	return fmt.Sprintf("group '%s' is at its limit of %d running session(s)", groupPath, maxConcurrent)
}

// FindNextQueued returns the oldest queued instance in the given group, or
// nil if none are queued. "Oldest" is by CreatedAt (FIFO drain order).
func FindNextQueued(instances []*Instance, groupPath string) *Instance {
	var oldest *Instance
	for _, inst := range instances {
		if inst == nil || inst.IsArchived() {
			continue
		}
		if inst.GroupPath != groupPath || inst.Status != StatusQueued {
			continue
		}
		if oldest == nil || inst.CreatedAt.Before(oldest.CreatedAt) {
			oldest = inst
		}
	}
	return oldest
}

// GroupMaxConcurrent returns the effective max_concurrent cap for groupPath
// by looking it up in the group tree. Returns 0 (unlimited) when the group is
// not found, preserving legacy behavior for groups without persisted metadata.
func GroupMaxConcurrent(tree *GroupTree, groupPath string) int {
	if tree == nil || groupPath == "" {
		return 0
	}
	if g, ok := tree.Groups[groupPath]; ok && g != nil {
		return g.MaxConcurrent
	}
	return 0
}

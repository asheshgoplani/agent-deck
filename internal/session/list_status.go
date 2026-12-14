package session

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

var listStatusSessionNames = tmux.InventorySessionNames

// PrefetchListInventory lists, with one tmux client per socket, everything a
// listing pass over instances asks tmux for besides the pane captures: the
// sessions CLIStatusCandidates checks stopped and error rows against, the
// cache warm-up of RefreshInstancesForCLIStatus and the viewers of
// ViewersByTmuxSession (tmux.PrefetchInventory). Call it right before
// CLIStatusCandidates; each of those then reads its part instead of starting
// its own client.
func PrefetchListInventory(instances []*Instance) {
	var sockets []string
	var live []*tmux.Session
	stopped := map[string]bool{}
	for _, inst := range instances {
		if inst == nil {
			continue
		}
		sess := inst.GetTmuxSession()
		if sess == nil {
			continue
		}
		sockets = append(sockets, sess.SocketName)
		if inst.Status == StatusStopped || inst.Status == StatusError {
			stopped[strings.TrimSpace(sess.SocketName)] = true
		} else {
			live = append(live, sess)
		}
	}
	// The frame-key listing of the capture prime keeps running alongside
	// the inventory, as it ran alongside the warm-up before. Only the rows
	// CLIStatusCandidates always refreshes are given, so no socket is listed
	// that RefreshInstancesForCLIStatus would not list; it skips the sockets
	// listed here (tmux.PrefetchPaneFrameKeys).
	defer tmux.PrefetchPaneFrameKeys(live)()
	tmux.PrefetchInventory(sockets, func(socket string) bool { return stopped[socket] })
}

// CLIStatusCandidates avoids probing each historical session separately. A
// stopped or error row absent from a complete socket listing retains its stored
// status. Failed inventory retains stopped history but refreshes error rows,
// which may still have a live pane. A cached error row still gets the
// terminated-pane classification updateStatus would give it (exit receipt,
// #2091 hook evidence), computed without a tmux probe.
func CLIStatusCandidates(instances []*Instance) ([]*Instance, map[*Instance]bool) {
	refresh := make([]*Instance, 0, len(instances))
	cached := make(map[*Instance]bool)
	bySocket := make(map[string]map[string]struct{})
	for _, inst := range instances {
		if inst == nil {
			continue
		}
		if inst.Status != StatusStopped && inst.Status != StatusError {
			refresh = append(refresh, inst)
			continue
		}
		sess := inst.GetTmuxSession()
		if sess == nil {
			inst.classifyAbsentError(nil)
			cached[inst] = true
			continue
		}
		names, ok := bySocket[sess.SocketName]
		if !ok {
			var err error
			names, err = listStatusSessionNames(sess.SocketName)
			if err != nil {
				names = nil
			}
			bySocket[sess.SocketName] = names
		}
		if names == nil && inst.Status == StatusError {
			refresh = append(refresh, inst)
			continue
		}
		if _, exists := names[sess.Name]; !exists {
			inst.classifyAbsentError(sess)
			cached[inst] = true
			continue
		}
		refresh = append(refresh, inst)
	}
	return refresh, cached
}

// classifyAbsentError gives an error row whose tmux session is gone the same
// terminated-pane verdict updateStatus's absent branch gives it: the tracked
// command's exit receipt (#2597: substate process-exited plus exit_code) and
// the #2091 hook-evidence correction. An absent session holds no dead pane,
// so no tmux query is needed. A stopped row is left as stored.
func (i *Instance) classifyAbsentError(sess *tmux.Session) {
	if i.Status != StatusError {
		return
	}
	if sess != nil && sess.AbsenceIsForeignServer() {
		// Alive on the default server; keep the stored status (updateStatus
		// gives no verdict here either).
		return
	}
	if HookStatusTool(i.Tool) {
		ReloadHookStatus(i)
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.Status == StatusStopped {
		return
	}
	if i.neverStarted() {
		i.Status = StatusIdle
		return
	}
	exitCode, haveExitCode := launchExitEvidence(nil, i.ID, i.Tool, 0, false)
	if path := i.trackedCommandExitReceiptPath(); path != "" && !haveExitCode {
		exitCode, haveExitCode = readCommandExitReceipt(path)
	}
	status, substate := classifyTerminatedPane(exitCode, haveExitCode, i.Tool, i.terminatedPaneHookStatusLocked(nil))
	status, substate = i.classifyCustomCommandExit(status, substate, exitCode, haveExitCode)
	i.Status = status
	i.terminatedPaneSubstate = substate
	i.terminatedPaneHadExitCode = haveExitCode
	i.setTerminatedPaneExitCode(exitCode, haveExitCode)
	i.refreshAuthHoldOnDeathLocked()
}

// RefreshLiveStatus gives instances the status `list --json`, `status` and
// `session show` report: the same candidate filter, hook cold-load and status
// pass, then the substate read that can settle a status under hook lag
// (hook_lag.go). A command that decides on a status (session remove, the
// restart guard, switch) calls it first, so it never refuses, skips or ranks
// on the stored status while `list` shows another.
func RefreshLiveStatus(instances []*Instance) {
	refresh, _ := CLIStatusCandidates(instances)
	RefreshInstancesForCLIStatus(refresh)
	var pass StatusUpdatePass
	for _, inst := range refresh {
		if inst == nil {
			continue
		}
		_ = pass.UpdateStatusOnly(inst)
		_ = inst.Substate()
	}
}

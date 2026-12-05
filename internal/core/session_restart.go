package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/health"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// ifIdleSendLockWait bounds how long restart --if-idle waits for a send in
// progress before it skips.
var ifIdleSendLockWait = 10 * time.Second

// SessionRestartIn is the input of session.restart.
type SessionRestartIn struct {
	Profile   string            `json:"profile" doc:"Profile whose store holds the session"`
	Session   string            `json:"session,omitempty" doc:"Session id, id prefix, title or path; empty with all"`
	All       bool              `json:"all,omitempty" doc:"Restart every active session"`
	Force     bool              `json:"force,omitempty" doc:"Restart even if the session is healthy and fresh"`
	Env       map[string]string `json:"env,omitempty" doc:"Environment variables for the restarted process"`
	IfIdle    bool              `json:"if_idle,omitempty" doc:"Restart only if the session is still idle at an empty prompt, checked under the send lock"`
	IfStopped bool              `json:"if_stopped,omitempty" doc:"Refuse to restart a queued session or one with a live pane"`
	Fresh     bool              `json:"fresh,omitempty" doc:"Start a new conversation in a stopped session with a saved conversation"`
}

// SessionRestartOut is the output of session.restart. A single restart fills
// the top-level fields; restart --all fills All.
type SessionRestartOut struct {
	ID      string `json:"id,omitempty"`
	Title   string `json:"title,omitempty"`
	Skipped bool   `json:"skipped,omitempty" doc:"The freshness or auth guard skipped the restart"`
	Reason  string `json:"reason,omitempty" doc:"Why the restart was skipped"`
	Warning string `json:"warning,omitempty"`
	// Unarchived reports that the session was archived and this restart
	// unarchived it (durably) first.
	Unarchived bool           `json:"unarchived,omitempty" doc:"The session was archived and the restart unarchived it"`
	All        *RestartAllOut `json:"all,omitempty"`
}

// RestartAllOut summarises restart --all.
type RestartAllOut struct {
	Total       int          `json:"total"`
	Restarted   int          `json:"restarted"`
	Failed      int          `json:"failed"`
	SkippedAuth int          `json:"skipped_auth"`
	AuthDeaths  int          `json:"auth_deaths"`
	Abandoned   int          `json:"abandoned"`
	AuthTripped bool         `json:"auth_tripped"`
	TripMessage string       `json:"trip_message"`
	Sessions    []RestartRow `json:"sessions"`
}

// OK reports whether the sweep succeeded (no failures, circuit not tripped).
func (r *RestartAllOut) OK() bool { return r.Failed == 0 && !r.AuthTripped }

// RestartRow is one session of restart --all, in sweep order.
type RestartRow struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Success is nil for sessions the sweep never reached (abandoned).
	Success      *bool                       `json:"success,omitempty"`
	Error        string                      `json:"error,omitempty"`
	SpawnFailure *session.SpawnFailureRecord `json:"spawn_failure,omitempty"`
	Warning      string                      `json:"warning,omitempty"`
	Skipped      bool                        `json:"skipped,omitempty"`
	Reason       string                      `json:"reason,omitempty"`
	AuthDeath    bool                        `json:"auth_death,omitempty"`
}

func (deps Deps) sessionRestart(ctx context.Context, in SessionRestartIn) (SessionRestartOut, error) {
	if in.IfStopped && (in.All || in.IfIdle) || in.Fresh && (!in.IfStopped || len(in.Env) != 0) {
		return SessionRestartOut{}, Errorf(CodeInvalid, "%s", session.StoppedRestartFlagError)
	}
	d, err := loadSessionData(in.Profile)
	if err != nil {
		return SessionRestartOut{}, err
	}
	if in.All {
		all, err := d.restartAll(ctx, in)
		if err != nil {
			return SessionRestartOut{}, err
		}
		return SessionRestartOut{All: all}, nil
	}
	if in.Session == "" {
		return SessionRestartOut{}, Errorf(CodeMissingArg, "session identifier required (or use --all)")
	}
	inst, err := deps.resolve(in.Session, d.instances)
	if err != nil {
		return SessionRestartOut{}, err
	}
	out := SessionRestartOut{ID: inst.ID, Title: inst.Title}

	// Issue #30 freshness guard: keep a healthy, just-started scope intact.
	// It reads the status list shows, not the stored one.
	session.RefreshLiveStatus([]*session.Instance{inst})
	if in.IfStopped {
		if err := inst.CheckStoppedRestart(in.Fresh); err != nil {
			return SessionRestartOut{}, Errorf(CodeInvalid, "%v", err)
		}
	}
	if skip, reason := session.ShouldSkipRestart(inst, time.Now(), in.Force || len(in.Env) > 0); skip {
		out.Skipped = true
		out.Reason = reason
		return out, nil
	}

	// IfIdle (the idle build refresh): hold the send lock from the last idle
	// check through the restart and save, so a send or wake in between is
	// either seen by the check or delivered to the new process, never lost.
	if in.IfIdle {
		lock, err := session.AcquireSendLock(inst.ID, ifIdleSendLockWait)
		if err != nil {
			out.Skipped, out.Reason = true, "a send is in progress"
			return out, nil
		}
		defer lock.Release()
		if blocker := inst.IdleRefreshRecheck(); blocker != "" {
			out.Skipped, out.Reason = true, "not idle: "+blocker
			return out, nil
		}
		inst.SkipConductorRecoveryTurn()
		inst.SetRestartReason(session.RestartReasonIdleBuildRefresh)
	}

	// Restarting an archived session unarchives it durably first; a failed
	// restart (or spawn verification) restores the exact archive timestamp.
	var spawnErr error
	out.Unarchived, err = session.UnarchiveAround(inst, "restart", d.storage.PersistArchived, func() error {
		var restartErr error
		if in.Fresh {
			restartErr = inst.RestartFresh()
		} else {
			restartErr = inst.RestartWithEnv(in.Env)
		}
		if restartErr != nil {
			return restartErr
		}
		spawnErr = inst.VerifySpawned(SpawnVerifyWait)
		return spawnErr
	})
	if spawnErr != nil {
		return SessionRestartOut{}, d.failSpawn("restart", inst, spawnErr)
	}
	if err != nil {
		return SessionRestartOut{}, &Error{Code: CodeInvalid, Message: fmt.Sprintf("failed to restart session: %v", err), Cause: err}
	}
	inst.LastStartedAt = time.Now()
	// A warning is both part of the typed result and an envelope warning;
	// the duplication is intentional (typed field for the CLI shape, generic
	// list for any client).
	if warning := strings.TrimSpace(inst.ConsumeCodexRestartWarning() + "\n" + inst.ConductorRecoveryWarning()); warning != "" {
		out.Warning = warning
		Warn(ctx, warning)
		Emit(ctx, Event{Kind: EventRestartWarning, ID: inst.ID, Title: inst.Title, Message: warning})
	}
	if session.IsClaudeCompatible(inst.Tool) && inst.ClaudeSessionID == "" {
		inst.PostStartSync(PostStartSyncWait)
	}
	if err := d.saveOr("failed to save session state"); err != nil {
		return SessionRestartOut{}, err
	}
	AfterFunc(ctx, func() {
		session.RecordSessionEvent(in.Profile, inst.ID, health.KindRestart, nil)
	})
	return out, nil
}

// restartAll restarts every active session through session.BootSweep, which
// paces boots, skips auth-held sessions and trips on repeated auth deaths.
func (d *sessionData) restartAll(ctx context.Context, in SessionRestartIn) (*RestartAllOut, error) {
	var active []*session.Instance
	for _, inst := range d.instances {
		if inst.Exists() {
			active = append(active, inst)
		}
	}
	if len(active) == 0 {
		return nil, Errorf(CodeNoActive, "no active sessions to restart")
	}

	rows := make(map[string]*RestartRow, len(active))
	restarted := make([]string, 0, len(active))
	sweep := session.NewBootSweep().Run(active, func(inst *session.Instance) error {
		row := &RestartRow{ID: inst.ID, Title: inst.Title}
		rows[inst.ID] = row
		fail := func(msg string, err error) error {
			row.Success = boolPtr(false)
			row.Error = msg
			Emit(ctx, Event{Kind: EventRestartFailed, ID: inst.ID, Title: inst.Title, Message: msg, Err: err})
			return err
		}

		Emit(ctx, Event{Kind: EventRestartBegin, ID: inst.ID, Title: inst.Title})
		if err := inst.RestartWithEnv(in.Env); err != nil {
			return fail(fmt.Sprintf("failed to restart session '%s': %v", inst.Title, err), err)
		}
		// #2099: a restart whose pane is already gone is a failure.
		if err := inst.VerifySpawned(SpawnVerifyWait); err != nil {
			row.SpawnFailure = newSpawnFailure("restart", inst, err).Record
			return fail(spawnFailureMessage("restart", err), err)
		}
		inst.LastStartedAt = time.Now()
		restarted = append(restarted, inst.ID)

		warning := strings.TrimSpace(inst.ConsumeCodexRestartWarning() + "\n" + inst.ConductorRecoveryWarning())
		if warning != "" {
			Warn(ctx, warning)
			Emit(ctx, Event{Kind: EventRestartWarning, ID: inst.ID, Title: inst.Title, Message: warning})
		}
		if session.IsClaudeCompatible(inst.Tool) && inst.ClaudeSessionID == "" {
			inst.PostStartSync(PostStartSyncWait)
		}
		row.Success = boolPtr(true)
		row.Warning = warning
		Emit(ctx, Event{Kind: EventRestartDone, ID: inst.ID, Title: inst.Title})
		return nil
	})

	out := &RestartAllOut{
		Total:       len(active),
		Restarted:   sweep.Booted,
		Failed:      sweep.Failed,
		SkippedAuth: sweep.SkippedHeld,
		AuthDeaths:  sweep.AuthDeaths,
		Abandoned:   sweep.Abandoned,
		AuthTripped: sweep.Tripped,
		TripMessage: sweep.TripMessage,
		Sessions:    make([]RestartRow, 0, len(sweep.Attempts)),
	}
	for _, attempt := range sweep.Attempts {
		row := rows[attempt.InstanceID]
		if row == nil {
			row = &RestartRow{ID: attempt.InstanceID, Title: attempt.Title}
		}
		if attempt.Skipped {
			row.Success = boolPtr(true)
			row.Skipped = true
			row.Reason = attempt.SkipReason
		}
		if attempt.AuthDeath {
			row.AuthDeath = true
		}
		out.Sessions = append(out.Sessions, *row)
	}
	for _, attempt := range sweep.Attempts {
		if attempt.Skipped {
			Emit(ctx, Event{Kind: EventRestartSkipped, ID: attempt.InstanceID, Title: attempt.Title, Message: attempt.SkipReason})
		}
	}

	if err := d.saveOr("failed to save session state"); err != nil {
		return nil, err
	}
	AfterFunc(ctx, func() {
		for _, id := range restarted {
			session.RecordSessionEvent(in.Profile, id, health.KindRestart, nil)
		}
	})
	return out, nil
}

func boolPtr(b bool) *bool { return &b }

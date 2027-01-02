package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// SessionStartIn is the input of session.start.
type SessionStartIn struct {
	Profile string `json:"profile" doc:"Profile whose store holds the session"`
	Session string `json:"session" doc:"Session id, id prefix, title or path"`
	ExactID bool   `json:"exact_id,omitempty" doc:"Match session by exact session id only"`
	NoQueue bool   `json:"no_queue,omitempty" doc:"Fail instead of queueing when live sessions fill the group's cap"`
	Message string `json:"message,omitempty" doc:"Initial message to send once the agent is ready"`
	Yolo    bool   `json:"yolo,omitempty" doc:"Full auto-approve for Gemini, Codex or Hermes; Kimi: Ask When Needed (middle tier)"`
	YoloSet bool   `json:"yolo_set,omitempty" doc:"Whether the user explicitly set --yolo, including false; implied by yolo:true"`
	Auto    bool   `json:"auto,omitempty" doc:"Enable Never Ask mode for Kimi sessions"`
	AutoSet bool   `json:"auto_set,omitempty" doc:"Whether the user explicitly set --auto, including false; implied by auto:true"`
	NoWait  bool   `json:"no_wait,omitempty" doc:"Return once the process is spawned instead of waiting for the tool's session id"`
}

// SessionStartOut is the output of session.start.
type SessionStartOut struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Status is "started", or "queued" when the group is at its concurrency cap.
	Status          string `json:"status" doc:"started or queued"`
	Group           string `json:"group" doc:"Group path of the session"`
	MaxConcurrent   int    `json:"max_concurrent,omitempty" doc:"Group cap that queued the session"`
	Tmux            string `json:"tmux,omitempty" doc:"tmux session name"`
	ClaudeSessionID string `json:"claude_session_id,omitempty"`
	Message         string `json:"message,omitempty" doc:"Initial message that was sent"`
	Warning         string `json:"warning,omitempty" doc:"Recovery was not sent or submission is uncertain"`
	// Unarchived reports that the session was archived and this start
	// unarchived it (durably) before starting or queueing it.
	Unarchived bool `json:"unarchived,omitempty" doc:"The session was archived and the start unarchived it"`
	// Instance is the in-process handle of the started session (for a
	// surface that attaches to it). Never serialized.
	Instance *session.Instance `json:"-"`
}

// Session start statuses.
const (
	StartStatusStarted = "started"
	StartStatusQueued  = "queued"
)

// resolveStart finds the session to start. ExactID skips every other rule, so a
// title that equals a removed session's id cannot take its place.
func (deps Deps) resolveStart(in SessionStartIn, instances []*session.Instance) (*session.Instance, error) {
	if !in.ExactID {
		return deps.resolve(in.Session, instances)
	}
	for _, inst := range instances {
		if inst != nil && in.Session != "" && inst.ID == in.Session {
			return inst, nil
		}
	}
	return nil, Errorf(CodeNotFound, "session id %q not found", in.Session)
}

func (deps Deps) sessionStart(ctx context.Context, in SessionStartIn) (SessionStartOut, error) {
	d, err := loadSessionData(in.Profile)
	if err != nil {
		return SessionStartOut{}, err
	}
	inst, err := deps.resolveStart(in, d.instances)
	if err != nil {
		return SessionStartOut{}, err
	}
	if inst.Exists() {
		return SessionStartOut{}, Errorf(CodeAlreadyRunning, "session '%s' is already running", inst.Title)
	}
	if deps.ApplyYolo != nil {
		if err := deps.ApplyYolo(inst, in.Yolo); err != nil {
			return SessionStartOut{}, &Error{Code: CodeInvalid, Message: err.Error(), Cause: err}
		}
	}
	if deps.ApplyKimiPermissions != nil {
		if err := deps.ApplyKimiPermissions(inst, in.Yolo, in.Auto, in.YoloSet || in.Yolo, in.AutoSet || in.Auto); err != nil {
			return SessionStartOut{}, &Error{Code: CodeInvalid, Message: err.Error(), Cause: err}
		}
	}

	out := SessionStartOut{ID: inst.ID, Title: inst.Title, Group: inst.GroupPath, Instance: inst}

	// v1.9.1 group concurrency cap: a group at max_concurrent queues the
	// session instead of starting it; session.stop drains the queue.
	tree := session.NewGroupTreeWithGroups(d.instances, d.groups)
	max := session.GroupMaxConcurrent(tree, inst.GroupPath)
	if in.NoQueue {
		if session.GroupFullOfLive(d.instances, inst.GroupPath, max) {
			return SessionStartOut{}, Errorf(CodeInvalid, "%s", session.GroupFullMessage(inst.GroupPath, max))
		}
	} else if session.ShouldQueue(d.instances, inst.GroupPath, max) {
		// A queued session is on its way to running: it leaves the archive
		// now, or the drain that starts it later would start it hidden.
		inst.MarkQueued(in.Message)
		unarchived, err := session.UnarchiveAround(inst, "start", d.storage.PersistArchived, func() error {
			return d.saveOr("failed to save queued state")
		})
		if err != nil {
			var ce *Error
			if !errors.As(err, &ce) {
				err = &Error{Code: CodeInvalid, Message: err.Error(), Cause: err}
			}
			return SessionStartOut{}, err
		}
		out.Unarchived = unarchived
		out.Status = StartStatusQueued
		out.MaxConcurrent = max
		return out, nil
	}

	// Starting an archived session unarchives it durably first; a failed
	// start (or spawn verification) restores the exact archive timestamp.
	var spawnErr error
	out.Unarchived, err = session.UnarchiveAround(inst, "start", d.storage.PersistArchived, func() error {
		var startErr error
		if in.Message != "" {
			startErr = inst.StartWithMessage(in.Message)
		} else {
			startErr = inst.Start()
		}
		if startErr != nil {
			return startErr
		}
		// #2099: nil from Start only means tmux accepted the spawn.
		spawnErr = inst.VerifySpawned(SpawnVerifyWait)
		return spawnErr
	})
	if spawnErr != nil {
		return SessionStartOut{}, d.failSpawn("start", inst, err)
	}
	if err != nil {
		return SessionStartOut{}, &Error{Code: CodeInvalid, Message: fmt.Sprintf("failed to start session: %v", err), Cause: err}
	}
	if !in.NoWait {
		inst.PostStartSync(PostStartSyncWait)
	}
	if err := d.saveOr("failed to save session state"); err != nil {
		return SessionStartOut{}, err
	}

	out.Warning = inst.SpawnWarning()
	if out.Warning != "" {
		Warn(ctx, out.Warning)
	}
	out.Status = StartStatusStarted
	if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil {
		out.Tmux = tmuxSess.Name
	}
	out.ClaudeSessionID = inst.ClaudeSessionID
	out.Message = in.Message
	return out, nil
}

// Command channel-lab joins the disposable supervisor to the real profile
// registry and inbox. It is not installed with agent-deck.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

const profile = "channel-test"

var refused = errors.New("unverified lab request")

type request struct {
	Action  string
	Owner   string
	Child   string
	Native  string
	Text    string
	Ack     string
	Attempt string
	Stream  string
}

func main() {
	var req request
	if json.NewDecoder(io.LimitReader(os.Stdin, 5<<20)).Decode(&req) == nil {
		out, err := handle(req)
		if err == nil && json.NewEncoder(os.Stdout).Encode(out) == nil {
			return
		}
	}
	// No native output, credentials or message bodies in diagnostics.
	fmt.Fprintln(os.Stderr, "channel lab request refused")
	os.Exit(1)
}

func handle(req request) (any, error) {
	if req.Action == "agy" {
		turn, err := session.AgyCompletion(bytes.NewBufferString(req.Stream), req.Attempt, "/work")
		if err != nil {
			return nil, err
		}
		exchange, err := turn.ExportAntigravity(req.Text, 65536)
		if err != nil {
			return nil, err
		}
		return map[string]any{"exchange": exchange, "native": turn.Conversation}, nil
	}
	home := os.Getenv("HOME")
	root, err := filepath.EvalSymlinks(home)
	if err != nil || !filepath.IsAbs(home) || root != home || req.Owner == "" ||
		os.Getenv("AGENTDECK_PROFILE") != profile || os.Getenv("AGENTDECK_INSTANCE_ID") != "" ||
		os.Getenv("AGENTDECK_CHANNEL_LAB") != filepath.Join(home, "control") ||
		os.Getenv("XDG_DATA_HOME") != filepath.Join(home, "data") || os.Getenv("XDG_CONFIG_HOME") != filepath.Join(home, "config") {
		return nil, refused
	}
	if st, err := os.Stat(home); err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return nil, refused
	}
	resolved, err := session.ResolveProfileForStorageQuiet(profile)
	if err != nil || resolved != profile {
		return nil, refused
	}
	for _, dir := range []string{session.InboxDir(), session.ConsumedTurnsDir()} {
		if rel, err := filepath.Rel(home, dir); err != nil || !filepath.IsLocal(rel) {
			return nil, refused
		}
	}
	store, err := session.NewStorageWithProfile(resolved)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	rows, err := store.Load()
	if err != nil {
		return nil, err
	}
	owner := session.FindConductorInstance(rows, "demo")
	if owner == nil || owner.ID != req.Owner || owner.IsArchived() || owner.SupersededBy != "" ||
		len(session.ConductorSessionIDs(rows, "demo")) != 1 {
		return nil, refused
	}
	if req.Action == "verify" {
		return owner.ID, nil
	}
	if req.Action == "child" {
		child := session.NewInstanceWithTool("lab-child", home, "codex")
		child.ParentSessionID = owner.ID
		child.Status = session.StatusStopped
		return child.ID, store.InsertSessionAndVerify(child, nil)
	}
	if req.Action == "report" {
		for _, child := range rows {
			if child.ID != req.Child || child.ID == owner.ID || child.IsArchived() || child.NoTransitionNotify ||
				child.ReportTargetID() != owner.ID || child.ParentSessionID != owner.ID || child.Tool != "codex" ||
				child.Title != "lab-child" || req.Native == "" || strings.TrimSpace(req.Text) == "" {
				continue
			}
			// Bind this one-turn child to the verified thread before emitting
			// any report. A replay may finish a prior interrupted delivery.
			if child.CodexSessionID == "" {
				child.CodexSessionID = req.Native
				child.CodexDetectedAt = time.Now()
				if err := store.SaveWithGroups([]*session.Instance{child}, nil); err != nil {
					return nil, err
				}
			} else if child.CodexSessionID != req.Native {
				return nil, refused
			}
			ev := session.TransitionNotificationEvent{
				ChildSessionID: child.ID, ChildTitle: child.Title, Profile: resolved, TargetSessionID: owner.ID,
				TargetKind: "parent", Kind: "finished", DoneStatus: "ok", DoneSummary: req.Text,
				FromStatus: "running", ToStatus: "waiting", Timestamp: time.Now().UTC(), LastOutputHash: "turn:" + req.Native,
			}
			ev.TurnFingerprint = session.TurnFingerprint(ev)
			state, err := session.WriteInboxEventIfUnseen(owner.ID, ev)
			if err != nil || (state != session.InboxEventInserted && state != session.InboxEventAlreadyPresent) {
				return nil, refused
			}
			return ev.TurnFingerprint, nil
		}
		return nil, refused
	}
	if req.Action != "inbox" {
		return nil, refused
	}
	// Selective two-phase drain. New arrivals and unconfirmed reports remain pending.
	pending := []session.TransitionNotificationEvent{}
	_, err = session.DrainInboxForParentWhere(owner.ID, func(events []session.TransitionNotificationEvent) []session.TransitionNotificationEvent {
		var retire []session.TransitionNotificationEvent
		for _, ev := range events {
			if ev.Profile != resolved || ev.TargetSessionID != owner.ID || ev.TurnFingerprint == "" || ev.SourceRemote != "" {
				continue
			}
			if req.Ack == ev.TurnFingerprint {
				retire = append(retire, ev)
			} else {
				pending = append(pending, ev)
			}
		}
		return retire
	})
	return pending, err
}

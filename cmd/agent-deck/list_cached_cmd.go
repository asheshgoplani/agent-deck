package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// `list --cached --json` (issue #3220): the stable, documented read path for
// tools that watch many sessions. It reads the profile's state.db through a
// read-only handle and prints what is stored there: existence, archive
// state, title, the stored status and the last substate a status pass (TUI or
// notify daemon) recorded, with timestamps for their age. It starts no tmux
// process and captures no pane, so its cost does not grow with CPU load or
// with the number of live panes. Its format is versioned on its own
// (statusFeedFormat / statusFeedVersion), separate from the `list --json`
// array contract. Documented in skills/agent-deck/references/cli-reference.md.

const (
	statusFeedFormat  = "agent-deck/status-feed"
	statusFeedVersion = 1
)

const listCachedFlagUsage = "With --json: stored status and last recorded substate of every session, no tmux calls (versioned status feed)"

// statusFeed is the document `list --cached --json` prints.
type statusFeed struct {
	Format      string          `json:"format"`
	Version     int             `json:"version"`
	Profile     string          `json:"profile"`
	GeneratedAt time.Time       `json:"generated_at"`
	Sessions    []statusFeedRow `json:"sessions"`
}

// statusFeedRow is one session of the status feed. Fields are only ever
// added within a version; a removal or a change of meaning bumps Version.
type statusFeedRow struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Tool            string `json:"tool"`
	Group           string `json:"group"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	// ForkedFrom is the id of the session this one was forked from (#3639),
	// absent when it is not a fork.
	ForkedFrom string     `json:"forked_from,omitempty"`
	Archived   bool       `json:"archived"`
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
	// Status is the status last stored by the process that polls the
	// session (TUI, notify daemon or a lifecycle command).
	Status          string     `json:"status"`
	StatusChangedAt *time.Time `json:"status_changed_at,omitempty"`
	// Substate is the last substate a status pass recorded ("" = none seen).
	// SubstateObservedAt is when the pane was last classified; it can be
	// older than StatusChangedAt for hook-driven sessions. The substate_*
	// timestamps are absent when no pass ever recorded one.
	Substate           string     `json:"substate"`
	SubstateDetail     string     `json:"substate_detail,omitempty"`
	SubstateChangedAt  *time.Time `json:"substate_changed_at,omitempty"`
	SubstateObservedAt *time.Time `json:"substate_observed_at,omitempty"`
	// SubstateAgeMS is generated_at minus substate_observed_at.
	SubstateAgeMS *int64 `json:"substate_age_ms,omitempty"`
}

// listCachedOptions validates --cached against the other list flags. ok is
// false without --cached.
func listCachedOptions(fs *flag.FlagSet, cached, jsonOutput, allProfiles, syncMode, stats bool) (bool, error) {
	if !cached {
		return false, nil
	}
	syncGiven := syncMode
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "scope", "cursor", "page", "limit", "focus":
			syncGiven = true
		}
	})
	switch {
	case !jsonOutput:
		return false, fmt.Errorf("--cached needs --json")
	case allProfiles:
		return false, fmt.Errorf("--cached cannot be combined with --all (use -p per profile)")
	case syncGiven:
		return false, fmt.Errorf("--cached cannot be combined with --sync")
	case stats:
		return false, fmt.Errorf("--cached cannot be combined with --stats (it runs no status pass)")
	}
	return true, nil
}

// handleListCached prints the status feed of one profile. No tmux, no
// storage initialisation: a missing state.db is an empty feed.
func handleListCached(profile string, includeSuperseded, noArchived bool) {
	// The default profile's missing state.db is still an empty feed; an
	// unknown named profile is refused (#3579).
	requireExistingProfile(profile)
	output, err := buildStatusFeed(profile, includeSuperseded, noArchived, time.Now())
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	}
	fmt.Print(string(output))
}

func buildStatusFeed(profile string, includeSuperseded, noArchived bool, now time.Time) ([]byte, error) {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return nil, fmt.Errorf("resolving profile: %w", err)
	}
	if resolved == "" {
		resolved = session.DefaultProfile
	}
	path, err := session.GetDBPathForProfile(resolved)
	if err != nil {
		return nil, fmt.Errorf("resolving state.db of profile %q: %w", resolved, err)
	}
	var rows []statedb.SessionStatusRow
	db, err := statedb.OpenReadOnlyLive(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// No state yet: an empty profile, still a valid feed.
	case err != nil:
		return nil, fmt.Errorf("opening state.db of profile %q: %w", resolved, err)
	default:
		rows, err = db.ReadSessionStatusFeed()
		_ = db.Close()
		if err != nil {
			return nil, fmt.Errorf("reading sessions of profile %q: %w", resolved, err)
		}
	}
	now = now.UTC()
	feed := statusFeed{
		Format:      statusFeedFormat,
		Version:     statusFeedVersion,
		Profile:     resolved,
		GeneratedAt: now,
		Sessions:    make([]statusFeedRow, 0, len(rows)),
	}
	for _, r := range rows {
		archived := !r.ArchivedAt.IsZero()
		// Same default as `list`: archived cross-harness sources are hidden
		// (session.VisibleInstances) unless --include-superseded.
		if archived && r.SupersededBy != "" && !includeSuperseded {
			continue
		}
		if archived && noArchived {
			continue
		}
		row := statusFeedRow{
			ID:              r.ID,
			Title:           termtext.Clean(r.Title),
			Tool:            r.Tool,
			Group:           r.Group,
			ParentSessionID: r.ParentSessionID,
			ForkedFrom:      r.ForkedFrom,
			Archived:        archived,
			ArchivedAt:      optionalTime(r.ArchivedAt),
			Status:          StatusString(session.Status(r.Status)),
			StatusChangedAt: optionalTime(r.StatusChangedAt),
		}
		if r.SubstateObserved {
			row.Substate = r.Substate
			row.SubstateDetail = r.SubstateDetail
			row.SubstateChangedAt = optionalTime(r.SubstateChangedAt)
			row.SubstateObservedAt = optionalTime(r.SubstateObservedAt)
			age := now.Sub(r.SubstateObservedAt).Milliseconds()
			if age < 0 {
				age = 0
			}
			row.SubstateAgeMS = &age
		}
		feed.Sessions = append(feed.Sessions, row)
	}
	out, err := json.Marshal(feed)
	if err != nil {
		return nil, fmt.Errorf("encoding status feed: %w", err)
	}
	return append(out, '\n'), nil
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

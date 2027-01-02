package core

import (
	"context"
	"fmt"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/autostart"
	"github.com/asheshgoplani/agent-deck/internal/health"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/voicestate"
)

// SessionListIn is the input of session.list.
type SessionListIn struct {
	Profile           string `json:"profile" doc:"Profile to list; ignored with all_profiles"`
	AllProfiles       bool   `json:"all_profiles,omitempty" doc:"List every profile"`
	IncludeSuperseded bool   `json:"include_superseded,omitempty" doc:"Include archived source rows retained for cross-harness recovery"`
	LiveStatus        bool   `json:"live_status,omitempty" doc:"Refresh status and fill the live fields (status, substate, viewers, model); per profile with all_profiles"`
	ExcludeArchived   bool   `json:"exclude_archived,omitempty" doc:"Skip archived sessions before any status work or encoding"`
}

// SessionListOut is the output of session.list.
type SessionListOut struct {
	Profile  string       `json:"profile,omitempty" doc:"Resolved profile name (single-profile listing)"`
	Sessions []SessionRow `json:"sessions" doc:"Sessions of the single profile; empty with all_profiles"`
	// Stats feeds the opt-in --stats diagnostic on the direct CLI. Wall
	// time and process-local tmux call counts are not stable command data,
	// so they are deliberately absent from canonical envelopes.
	Stats *session.ListStats `json:"-"`
	// Profiles and ProfileCount are set for all_profiles. ProfileCount counts
	// every profile found, including ones that failed to load or are empty.
	Profiles     []ProfileSessions `json:"profiles,omitempty"`
	ProfileCount int               `json:"profile_count,omitempty"`
}

// ProfileSessions is one profile of an all-profiles listing.
type ProfileSessions struct {
	Profile  string       `json:"profile"`
	Sessions []SessionRow `json:"sessions"`
}

// SessionRow is one listed session. Status is the raw session status; the
// fields marked live are only filled with live_status.
//
// Field order and tags mirror the sessionJSON struct of buildListJSONRows in
// cmd/agent-deck/main.go: `list --json` marshals these rows directly, so a
// reorder here changes its bytes.
type SessionRow struct {
	ID                string         `json:"id"`
	ParentSessionID   string         `json:"parent_session_id,omitempty"`
	ForkedFrom        string         `json:"forked_from,omitempty" doc:"id of the session this one was forked from (resolve its title by id; it may since have been renamed or deleted); absent when not a fork"`
	ParentProjectPath string         `json:"parent_project_path,omitempty"`
	Title             string         `json:"title"`
	Path              string         `json:"path"`
	Group             string         `json:"group"`
	Tool              string         `json:"tool"`
	Account           string         `json:"account"`
	Command           string         `json:"command,omitempty"`
	ModelID           string         `json:"model_id,omitempty" doc:"live"`
	Model             string         `json:"model,omitempty" doc:"live"`
	ModelVersion      string         `json:"model_version,omitempty" doc:"live"`
	Status            string         `json:"status"`
	StatusSource      string         `json:"status_source,omitempty" doc:"cached for an absent historical row whose stored status was used; live after a status refresh; stale when the refresh could not capture the pane (batched capture timed out): status is the last observation or the default, substate last known or absent"`
	Substate          string         `json:"substate,omitempty" doc:"live"`
	ExitCode          *int           `json:"exit_code,omitempty" doc:"live"`
	SubstateDetail    string         `json:"substate_detail,omitempty" doc:"live"`
	TmuxSession       string         `json:"tmux_session,omitempty" doc:"live"`
	TmuxSocketName    string         `json:"tmux_socket_name,omitempty" doc:"tmux -L socket the session lives on; absent on the default server"`
	TmuxBinary        string         `json:"tmux_binary,omitempty" doc:"the [tmux.binaries] client for that socket; absent when none applies (run the bare tmux)"`
	Profile           string         `json:"profile"`
	CreatedAt         time.Time      `json:"created_at"`
	SSHHost           string         `json:"ssh_host,omitempty"`
	SSHRemotePath     string         `json:"ssh_remote_path,omitempty"`
	Channels          []string       `json:"channels,omitempty" doc:"live"`
	ExtraArgs         []string       `json:"extra_args,omitempty" doc:"live"`
	Color             string         `json:"color,omitempty" doc:"live"`
	Favorite          bool           `json:"favorite,omitempty" doc:"live"`
	Autostart         bool           `json:"autostart,omitempty" doc:"true when this local session is opted into once-per-boot autostart; absent otherwise"`
	Archived          bool           `json:"archived" doc:"live"`
	ArchivedAt        time.Time      `json:"archived_at,omitempty" doc:"live"`
	SupersededBy      string         `json:"superseded_by,omitempty" doc:"live"`
	Supersedes        string         `json:"supersedes,omitempty" doc:"live"`
	CodexSessionID    string         `json:"codex_session_id,omitempty"`
	ClaudeSessionID   string         `json:"claude_session_id,omitempty"`
	TranscriptPath    string         `json:"transcript_path,omitempty"`
	ResolvedCodexHome string         `json:"resolved_codex_home,omitempty"`
	LastActivityAt    string         `json:"last_activity_at,omitempty" doc:"live"`
	LastAccessedAt    string         `json:"last_accessed_at,omitempty" doc:"live; when the user last attached (Instance.LastAccessedAt); absent when never attached, or on a remote older than this field"`
	WaitingSince      string         `json:"waiting_since,omitempty" doc:"live; when a waiting session's status changed to waiting (state.db status_changes); for a session waiting since before that table existed, its last activity time; absent when not waiting or unknown"`
	Viewers           *[]tmux.Viewer `json:"viewers,omitempty" doc:"live; absent when tmux could not be asked"`

	// BackgroundWork is the in-flight background work behind substate
	// background-work (issue #2473).
	BackgroundWork *tmux.BackgroundWork `json:"background_work,omitempty" doc:"live; in-flight background work (workflow, agent, bash, monitor) behind substate background-work"`

	// IntendedSwitch marks the current account/model as switched on purpose
	// (`session set ... --intended`); omitted when none or expired.
	IntendedSwitch *session.IntendedSwitchJSON `json:"intended_switch,omitempty" doc:"intended account/model switch: the switch is intended while account and model equal it and now < expires_at; absent when none or expired"`

	// ConductorName is the stable conductor key of a conductor session, so
	// a consumer finds a renamed or decorated conductor without parsing its
	// title. Absent for any other session.
	ConductorName string `json:"conductor_name,omitempty" doc:"stable conductor name of a conductor session (survives renames); absent for other sessions"`

	// SupervisedBy is the conductor whose heartbeat counts this session
	// (session.ConductorSupervision). The conductor bridge matches on it, so
	// it and `conductor heartbeat-tick` always pick the same sessions.
	SupervisedBy string `json:"supervised_by,omitempty" doc:"name of the conductor whose heartbeat counts this session: the conductor it reports to, directly or through other sessions, else the one its top-level group is named after; absent for conductors and unsupervised sessions"`

	// VoiceTarget is true on the single row that currently holds the owner's
	// voice mic (from internal/voicestate, local current.json or mirror.json);
	// absent otherwise.
	VoiceTarget bool `json:"voice_target,omitempty" doc:"live; true on the single row that is the current voice target; absent otherwise"`
}

func sessionList(ctx context.Context, in SessionListIn) (SessionListOut, error) {
	if in.AllProfiles {
		return listAllProfiles(ctx, in)
	}
	storage, err := session.NewStorageWithProfile(in.Profile)
	if err != nil {
		return SessionListOut{}, &Error{Code: CodeStorage, Message: fmt.Sprintf("failed to initialize storage: %v", err), Cause: err}
	}
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return SessionListOut{}, &Error{Code: CodeStorage, Message: fmt.Sprintf("failed to load sessions: %v", err), Cause: err}
	}
	var voiceState *voicestate.State
	if in.LiveStatus {
		voiceState = CurrentVoiceState()
	}
	rows, stats := profileSessionRows(ctx, storage, storage.Profile(), instances, in, voiceState)
	return SessionListOut{Profile: storage.Profile(), Sessions: rows, Stats: stats}, nil
}

// profileSessionRows is the listing of one loaded profile: the visible rows
// (minus archived ones with exclude_archived), with the live status pass when
// in.LiveStatus is set. The single-profile and the all-profiles listings both
// build their rows here, so a row of `list --all --json` has the same fields
// and the same status as the row `-p <profile> list --json` prints. stats is
// nil when no status pass ran.
func profileSessionRows(ctx context.Context, storage *session.Storage, profile string, instances []*session.Instance, in SessionListIn, voiceState *voicestate.State) ([]SessionRow, *session.ListStats) {
	// Every session, also the superseded ones left out below: a parent link
	// may lead through one.
	supervision := session.NewConductorSupervision(instances)
	if !in.IncludeSuperseded {
		instances = session.VisibleInstances(instances)
	}
	rows := []SessionRow{}
	// all keeps archived rows for parent-path recovery; only listed rows get
	// a status pass (#3089).
	all := instances
	if in.ExcludeArchived {
		instances = session.FilterInstancesByArchive(instances, false)
	}
	if len(instances) == 0 {
		return rows, nil
	}
	transcripts := session.ListedTranscriptPaths(instances)
	if !in.LiveStatus {
		for _, inst := range instances {
			rows = append(rows, staticSessionRow(inst, all, profile, transcripts))
		}
		fillSupervisedBy(rows, instances, supervision)
		fillAutostart(rows, profile)
		return rows, nil
	}

	// Warm the pane-title cache and hook statuses so the listing reports the
	// status the TUI and /api/menu do (#610), and record the pass (#2331).
	started := time.Now()
	tmuxBefore := tmux.SubprocessStarts()
	skipsBefore := tmux.CaptureBatchSkips()
	session.PrefetchListInventory(instances)
	refresh, cached := session.CLIStatusCandidates(instances)
	session.RefreshInstancesForCLIStatus(refresh)
	rows = liveSessionRows(ctx, profile, instances, all, cached, transcripts, ReadStatusStamps(storage), voiceState)
	fillSupervisedBy(rows, instances, supervision)
	fillAutostart(rows, profile)
	elapsed := time.Since(started)
	tmuxCalls := tmux.SubprocessStarts() - tmuxBefore
	health.RecordStatusPass(elapsed, len(instances), tmuxCalls)
	return rows, &session.ListStats{
		StatusPassMS:    elapsed.Milliseconds(),
		TmuxCalls:       tmuxCalls,
		Sessions:        len(instances),
		CapturesSkipped: tmux.CaptureBatchSkips() - skipsBefore,
	}
}

// staticSessionRow fills the stored fields only; no tmux or pane access.
func staticSessionRow(inst *session.Instance, instances []*session.Instance, profile string, transcripts map[*session.Instance]string) SessionRow {
	socketName, binary := TmuxRoute(inst)
	return SessionRow{
		ID:                inst.ID,
		ParentSessionID:   inst.ParentSessionID,
		ForkedFrom:        inst.ForkedFrom,
		ParentProjectPath: parentProjectPath(inst, instances),
		Title:             inst.Title,
		Path:              inst.ProjectPath,
		Group:             inst.GroupPath,
		Tool:              inst.Tool,
		Account:           inst.Account,
		Command:           inst.Command,
		Favorite:          inst.Favorite,
		Archived:          inst.IsArchived(),
		ArchivedAt:        inst.ArchivedAtThreadSafe(),
		SupersededBy:      inst.SupersededByThreadSafe(),
		Supersedes:        inst.Supersedes,
		Status:            string(inst.Status),
		TmuxSocketName:    socketName,
		TmuxBinary:        binary,
		Profile:           profile,
		CreatedAt:         inst.CreatedAt,
		SSHHost:           inst.SSHHost,
		SSHRemotePath:     inst.SSHRemotePath,
		CodexSessionID:    inst.CodexSessionID,
		ClaudeSessionID:   inst.ClaudeSessionID,
		TranscriptPath:    transcripts[inst],
		ResolvedCodexHome: inst.ResolvedCodexHome(),
		IntendedSwitch:    inst.ActiveIntendedSwitchJSON(time.Now()),
		ConductorName:     inst.ListedConductorName(),
	}
}

// LiveSessionRows is liveSessionRows for a listing outside the registry
// (`list --json --sync`), so its rows have exactly the values `list --json`
// prints: the rows of instances, with the status pass for every one cached
// does not mark and the transcript paths looked up here.
func LiveSessionRows(ctx context.Context, profile string, instances, all []*session.Instance, cached map[*session.Instance]bool, stamps map[string]statedb.StatusStamp) []SessionRow {
	rows := liveSessionRows(ctx, profile, instances, all, cached, session.ListedTranscriptPaths(instances), stamps, CurrentVoiceState())
	fillSupervisedBy(rows, instances, session.NewConductorSupervision(all))
	fillAutostart(rows, profile)
	return rows
}

// fillSupervisedBy names each row's conductor; rows[i] is instances[i].
func fillSupervisedBy(rows []SessionRow, instances []*session.Instance, supervision *session.ConductorSupervision) {
	for i := range rows {
		rows[i].SupervisedBy = supervision.ListedSupervisor(instances[i])
	}
}

func fillAutostart(rows []SessionRow, profile string) {
	if len(rows) == 0 || profile == "" {
		return
	}
	profileDir, err := session.GetProfileDir(profile)
	if err != nil {
		return
	}
	enabled := autostart.EnabledIDsInProfileDir(profileDir)
	if len(enabled) == 0 {
		return
	}
	for i := range rows {
		if rows[i].SSHHost == "" && enabled[rows[i].ID] {
			rows[i].Autostart = true
		}
	}
}

// CurrentVoiceState polls the local voice daemon state file (current.json,
// else mirror.json) read-only. Any missing, corrupt, stale or inactive file
// yields nil without error.
func CurrentVoiceState() *voicestate.State {
	return voicestate.NewReader(voicestate.DefaultDir()).Poll()
}

// VoiceTargetInstance returns the single instance in instances that holds the
// voice mic for st under profile, or nil when none or more than one matches.
func VoiceTargetInstance(st *voicestate.State, profile string, instances []*session.Instance) *session.Instance {
	if st == nil {
		return nil
	}
	var match *session.Instance
	for _, inst := range instances {
		if inst == nil {
			continue
		}
		if st.MatchesTarget(inst.ID, profile, inst.SSHHost, session.DefaultProfile) {
			if match != nil {
				return nil // two rows fit: no mark
			}
			match = inst
		}
	}
	return match
}

// liveSessionRows refreshes each session's status and fills every field.
// Callers warm the status caches first. all is the full row set parent paths
// are recovered from; instances may be a subset of it.
func liveSessionRows(ctx context.Context, profile string, instances, all []*session.Instance, cached map[*session.Instance]bool, transcripts map[*session.Instance]string, stamps map[string]statedb.StatusStamp, voiceState *voicestate.State) []SessionRow {
	rows := make([]SessionRow, len(instances))
	// One config.toml check for the whole listing (session.HoldUserConfig).
	defer session.HoldUserConfig()()
	viewers := session.ViewersByTmuxSession(ctx, instances)
	voiceTarget := VoiceTargetInstance(voiceState, profile, instances)
	var pass session.StatusUpdatePass
	// The status checks are the CPU-heavy part and independent per session, so
	// they run on a pool; rows are then built in order from the settled state.
	substates := make([]string, len(instances))
	session.ForEachInstanceParallel(instances, func(i int, inst *session.Instance) {
		// Listings need live status, not native-session discovery.
		if !cached[inst] {
			_ = pass.UpdateStatusOnly(inst)
		}
		// The substate read is this pass's one pane capture and can settle
		// the status (hook lag): take it before the status.
		if !cached[inst] {
			substates[i] = string(inst.Substate())
		} else {
			substates[i] = string(inst.HistoricalSubstate())
		}
	})
	for i, inst := range instances {
		substate := substates[i]
		row := staticSessionRow(inst, all, profile, transcripts)
		row.StatusSource = listedStatusSource(inst, cached[inst])
		row.Substate = substate
		row.ExitCode = inst.ExitCode()
		row.SubstateDetail = inst.SubstateDetail()
		row.BackgroundWork = inst.BackgroundWorkJSON()
		row.Channels = inst.Channels
		row.ExtraArgs = inst.ExtraArgs
		row.Color = inst.Color
		lastActivity := inst.DisplayLastActivityTime()
		row.LastActivityAt = lastActivity.Format(time.RFC3339Nano)
		if attached := inst.GetLastAccessedAtThreadSafe(); !attached.IsZero() {
			row.LastAccessedAt = attached.Format(time.RFC3339Nano)
		}
		row.WaitingSince = ListedWaitingSince(row.Status, inst.ID, stamps, lastActivity)
		if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil {
			row.TmuxSession = tmuxSess.Name
			if v, known := viewers[tmuxSess.Name]; known {
				row.Viewers = &v
			}
		}
		if modelInfo := inst.LaunchModelInfo(); modelInfo.ModelID != "" {
			row.ModelID = modelInfo.ModelID
			row.Model = modelInfo.ModelID
			row.ModelVersion = modelInfo.Version
		}
		if voiceTarget != nil && inst == voiceTarget {
			row.VoiceTarget = true
		}
		rows[i] = row
	}
	return rows
}

// ReadStatusStamps reads the profile's status-change stamps (statedb
// status_changes). nil when there is no database or the read fails: the
// listing then leaves waiting_since out rather than guessing.
func ReadStatusStamps(storage *session.Storage) map[string]statedb.StatusStamp {
	db := storage.GetDB()
	if db == nil {
		return nil
	}
	stamps, err := db.ReadStatusChanges()
	if err != nil {
		return nil
	}
	return stamps
}

// ListedWaitingSince is a listed row's waiting_since (RFC 3339, UTC), shared
// by the registry listing and the legacy one so both emit the same bytes:
//   - not waiting, or stamps unknown (nil): "".
//   - a stamp recording the change to waiting: that time.
//   - a stamp for another status: "" (the stored status is behind the live
//     one; when it turned waiting is not known).
//   - no stamp at all: the row has been waiting since before status_changes
//     existed (every later insert or status change is stamped by a trigger),
//     so the best time known is its last activity (fallback); "" when zero.
func ListedWaitingSince(status, id string, stamps map[string]statedb.StatusStamp, fallback time.Time) string {
	if status != string(session.StatusWaiting) || stamps == nil {
		return ""
	}
	at := fallback
	if st, ok := stamps[id]; ok {
		if st.Status != string(session.StatusWaiting) {
			return ""
		}
		at = st.At
	}
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// listedStatusSource is a live row's status_source: cached for an absent row
// whose stored status was used, stale when its pane was capture-skipped
// after a batched-capture timeout (#3089), live otherwise.
func listedStatusSource(inst *session.Instance, cached bool) string {
	if cached {
		return "cached"
	}
	if sess := inst.GetTmuxSession(); sess != nil && sess.CaptureSkipped() {
		return "stale"
	}
	return "live"
}

// listAllProfiles lists every profile with the single-profile row builder
// (profileSessionRows), live status included when in.LiveStatus is set. A
// profile that fails to open or load is skipped, as the CLI always did, but
// still counted.
func listAllProfiles(ctx context.Context, in SessionListIn) (SessionListOut, error) {
	profiles, err := session.ListProfiles()
	if err != nil {
		return SessionListOut{}, &Error{Code: CodeStorage, Message: fmt.Sprintf("failed to list profiles: %v", err), Cause: err}
	}
	var voiceState *voicestate.State
	if in.LiveStatus {
		voiceState = CurrentVoiceState()
	}
	out := SessionListOut{ProfileCount: len(profiles), Profiles: []ProfileSessions{}, Sessions: []SessionRow{}}
	for _, name := range profiles {
		storage, err := session.NewStorageWithProfile(name)
		if err != nil {
			continue
		}
		instances, _, err := storage.LoadWithGroups()
		if err != nil {
			continue
		}
		rows, _ := profileSessionRows(ctx, storage, name, instances, in, nil)
		ps := ProfileSessions{Profile: name, Sessions: rows}
		out.Profiles = append(out.Profiles, ps)
	}
	if in.LiveStatus {
		applyVoiceTargetAcrossProfiles(voiceState, out.Profiles)
	}
	return out, nil
}

// applyVoiceTargetAcrossProfiles marks the single row across all listed
// profiles that matches st, leaving every row unmarked when none or more than
// one matches.
func applyVoiceTargetAcrossProfiles(st *voicestate.State, profiles []ProfileSessions) {
	if st == nil {
		return
	}
	matchP, matchR := -1, -1
	for pi := range profiles {
		p := profiles[pi].Profile
		for ri := range profiles[pi].Sessions {
			r := &profiles[pi].Sessions[ri]
			r.VoiceTarget = false
			if st.MatchesTarget(r.ID, p, r.SSHHost, session.DefaultProfile) {
				if matchP >= 0 {
					profiles[matchP].Sessions[matchR].VoiceTarget = false
					return
				}
				matchP, matchR = pi, ri
			}
		}
	}
	if matchP >= 0 {
		profiles[matchP].Sessions[matchR].VoiceTarget = true
	}
}

// parentProjectPath reports the parent path represented by the stored parent
// id, recovering it from the parent row for older rows that lack it.
func parentProjectPath(inst *session.Instance, instances []*session.Instance) string {
	if inst == nil || inst.ParentSessionID == "" {
		return ""
	}
	if inst.ParentProjectPath != "" {
		return inst.ParentProjectPath
	}
	for _, candidate := range instances {
		if candidate.ID == inst.ParentSessionID {
			return candidate.ProjectPath
		}
	}
	return ""
}

// TmuxRoute names the tmux server a session lives on, for clients that run
// tmux against it themselves (a desktop app's terminal pane reads styles and
// sizes and keeps a control-mode mirror over ssh): the -L socket name, and
// the [tmux.binaries] client for that socket. A tmux client only talks to a
// server of its own version (3.4 against 3.6a: "server exited
// unexpectedly"), so "tmux -L <socket>" alone is not enough. Both are ""
// (omitted from JSON) on the default server or a socket without its own
// binary, so older consumers see no change.
func TmuxRoute(inst *session.Instance) (socketName, binary string) {
	socketName = inst.TmuxSocketName
	if bin, ok := tmux.ConfiguredBinary(socketName); ok {
		binary = bin
	}
	return socketName, binary
}

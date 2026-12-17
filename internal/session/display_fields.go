package session

import (
	"encoding/json"
	"time"
)

// DisplayFields is one consistent copy of the session fields the TUI reads
// for drawing and for its update-loop actions. SetField (web PATCH, CLI and
// TUI edits) writes these under Instance.mu from other goroutines, and the
// status sweep writes Status under it, so a reader on the TUI's goroutines
// takes this copy instead of reading the Instance (#3639). The values are
// raw, as stored: clean them where they are drawn (termtext.CleanField).
type DisplayFields struct {
	Title       string
	Tool        string // the configured launch tool, as stored
	DisplayTool string // DisplayToolThreadSafe's rule
	Command     string
	Wrapper     string
	ProjectPath string
	Plugins     []string // shared backing array: read it, never write it
	// Channels and ExtraArgs share their backing arrays too: SetField
	// replaces the slices under mu, never edits them in place.
	Channels    []string
	ExtraArgs   []string
	Color       string
	Notes       string
	Account     string
	Pin         PinMode
	Status      Status
	TitleLocked bool

	AutoName            bool
	AutoNameDescription string

	ClaudeSessionID   string
	GeminiSessionID   string
	OpenCodeSessionID string
	CodexSessionID    string
	// AntigravitySessionID is the bound Antigravity conversation, raw.
	AntigravitySessionID string
	// AntigravityDetectedAt is when the bound conversation was detected.
	AntigravityDetectedAt time.Time
	// ToolOptionsJSON is the stored per-tool options blob. Writers replace
	// the slice under mu and never edit it in place, so the copy is safe to
	// read after the lock is dropped. GeminiModel is the Gemini override.
	ToolOptionsJSON json.RawMessage
	GeminiModel     string

	// GeminiYoloMode is the per-session Gemini YOLO override; Set is false
	// when there is none (the global config decides).
	GeminiYoloMode    bool
	GeminiYoloModeSet bool

	LastAccessedAt time.Time
	LastActivityAt time.Time
	AuthHeld       bool
}

// ClaudeOptions is Instance.GetClaudeOptions on the copy: nil when none is
// stored or the blob does not decode.
func (f DisplayFields) ClaudeOptions() *ClaudeOptions {
	if len(f.ToolOptionsJSON) == 0 {
		return nil
	}
	opts, err := UnmarshalClaudeOptions(f.ToolOptionsJSON)
	if err != nil {
		return nil
	}
	return opts
}

// CodexOptions is Instance.GetCodexOptions on the copy.
func (f DisplayFields) CodexOptions() *CodexOptions {
	if len(f.ToolOptionsJSON) == 0 {
		return nil
	}
	opts, err := UnmarshalCodexOptions(f.ToolOptionsJSON)
	if err != nil {
		return nil
	}
	return opts
}

// HermesOptions is Instance.GetHermesOptions on the copy.
func (f DisplayFields) HermesOptions() *HermesOptions {
	if len(f.ToolOptionsJSON) == 0 {
		return nil
	}
	opts, err := UnmarshalHermesOptions(f.ToolOptionsJSON)
	if err != nil {
		return nil
	}
	return opts
}

// IsMaestro is Instance.IsMaestro on the copy.
func (f DisplayFields) IsMaestro() bool {
	return f.Title == MaestroSessionTitle
}

// displayFieldsLocked copies the fields; the caller holds mu.
func (inst *Instance) displayFieldsLocked() DisplayFields {
	yolo, yoloSet := false, inst.GeminiYoloMode != nil
	if yoloSet {
		yolo = *inst.GeminiYoloMode
	}
	return DisplayFields{
		GeminiYoloMode:        yolo,
		GeminiYoloModeSet:     yoloSet,
		Title:                 inst.Title,
		Tool:                  inst.Tool,
		DisplayTool:           inst.displayToolLocked(),
		Command:               inst.Command,
		Wrapper:               inst.Wrapper,
		ProjectPath:           inst.ProjectPath,
		Plugins:               inst.Plugins,
		Channels:              inst.Channels,
		ExtraArgs:             inst.ExtraArgs,
		Color:                 inst.Color,
		Notes:                 inst.Notes,
		Account:               inst.Account,
		Pin:                   inst.Pin,
		Status:                inst.Status,
		TitleLocked:           inst.TitleLocked,
		AutoName:              inst.AutoName,
		AutoNameDescription:   inst.autoNameDescription,
		ClaudeSessionID:       inst.ClaudeSessionID,
		GeminiSessionID:       inst.GeminiSessionID,
		OpenCodeSessionID:     inst.OpenCodeSessionID,
		CodexSessionID:        inst.CodexSessionID,
		AntigravitySessionID:  inst.AntigravitySessionID,
		AntigravityDetectedAt: inst.AntigravityDetectedAt,
		ToolOptionsJSON:       inst.ToolOptionsJSON,
		GeminiModel:           inst.GeminiModel,
		LastAccessedAt:        inst.LastAccessedAt,
		LastActivityAt:        inst.lastActivityAt,
		AuthHeld:              inst.authHeld,
	}
}

// DisplayFieldsThreadSafe copies the display fields under the read lock. It
// waits for a writer, so it is for goroutines off the TUI's update loop (the
// render-snapshot refresher, background workers, tea.Cmd bodies).
func (inst *Instance) DisplayFieldsThreadSafe() DisplayFields {
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	return inst.displayFieldsLocked()
}

// TryDisplayFieldsThreadSafe is DisplayFieldsThreadSafe for the TUI's update
// loop and draw paths, which must never queue behind a writer (#1753): ok is
// false, and nothing is read, when a writer holds or waits for mu.
func (inst *Instance) TryDisplayFieldsThreadSafe() (DisplayFields, bool) {
	if !inst.mu.TryRLock() {
		return DisplayFields{}, false
	}
	defer inst.mu.RUnlock()
	return inst.displayFieldsLocked(), true
}

// DisplayLastActivityTimeWith is DisplayLastActivityTime with the stored
// activity and access times taken from f, a locked copy, so a reader on the
// TUI's update loop never waits on mu (#1753, #3639).
func (inst *Instance) DisplayLastActivityTimeWith(f DisplayFields) time.Time {
	ts, ok := inst.LastObservedActivity()
	if f.LastActivityAt.After(ts) {
		ts, ok = f.LastActivityAt, true
	}
	if ok {
		return ts
	}
	if !f.LastAccessedAt.IsZero() {
		return f.LastAccessedAt
	}
	return inst.CreatedAt
}

// SetPinThreadSafe sets Pin under the write lock.
func (inst *Instance) SetPinThreadSafe(p PinMode) {
	inst.withWriteLock(func() { inst.Pin = p })
}

// SetNotesThreadSafe sets Notes under the write lock.
func (inst *Instance) SetNotesThreadSafe(notes string) {
	inst.withWriteLock(func() { inst.Notes = notes })
}

// SetProjectPathThreadSafe sets ProjectPath under the write lock.
func (inst *Instance) SetProjectPathThreadSafe(path string) {
	inst.withWriteLock(func() { inst.ProjectPath = path })
}

// SetTitleLockedThreadSafe sets TitleLocked under the write lock.
func (inst *Instance) SetTitleLockedThreadSafe(locked bool) {
	inst.withWriteLock(func() { inst.TitleLocked = locked })
}

// SetOpenCodeSessionIDThreadSafe sets OpenCodeSessionID under the write lock.
func (inst *Instance) SetOpenCodeSessionIDThreadSafe(id string) {
	inst.withWriteLock(func() { inst.OpenCodeSessionID = id })
}

// GetProjectPathThreadSafe returns ProjectPath under the read lock, for
// goroutines off the TUI's update loop.
func (inst *Instance) GetProjectPathThreadSafe() string {
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	return inst.ProjectPath
}

// GetTmuxSocketNameThreadSafe returns TmuxSocketName under the read lock:
// SetField (FieldTmuxSocket) writes it under that lock.
func (inst *Instance) GetTmuxSocketNameThreadSafe() string {
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	return inst.TmuxSocketName
}

// GetNotesThreadSafe returns Notes under the read lock.
func (inst *Instance) GetNotesThreadSafe() string {
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	return inst.Notes
}

// CanRestartFreshFromFields is CanRestartFresh's rule for the tools it decides
// from the copied fields alone (Hermes and Kimi always discard the resume
// binding and start a new session); decided is false for the tools whose rule
// reads more of the session through its own locks (Devin, Antigravity,
// DeepSeek, generic tools).
func (f DisplayFields) CanRestartFreshFromFields() (can, decided bool) {
	switch {
	case IsClaudeCompatible(f.Tool):
		return f.ClaudeSessionID != "", true
	case f.Tool == "gemini":
		return f.GeminiSessionID != "", true
	case f.Tool == "opencode":
		return f.OpenCodeSessionID != "", true
	case f.Tool == "codex":
		return f.CodexSessionID != "", true
	case f.Tool == "hermes" || f.Tool == "kimi":
		return true, true
	}
	return false, false
}

// instanceSortKeys is the title and pin the group sorts read.
type instanceSortKeys struct {
	title string
	pin   PinMode
}

// sortKeysThreadSafe is the session's title and pin for a list sort, which
// runs on the TUI's update loop and draw path (Flatten): read under mu when
// it is free right now, else the copy the last such read left. A session
// never read yet with mu busy sorts as an unpinned, untitled row until the
// next pass.
func (inst *Instance) sortKeysThreadSafe() instanceSortKeys {
	if inst.mu.TryRLock() {
		k := instanceSortKeys{title: inst.Title, pin: inst.Pin}
		inst.mu.RUnlock()
		if cur := inst.sortKeys.Load(); cur == nil || *cur != k {
			inst.sortKeys.Store(&k)
		}
		return k
	}
	if cur := inst.sortKeys.Load(); cur != nil {
		return *cur
	}
	return instanceSortKeys{}
}

// withReadLock runs get under the instance's read lock, for SetField's reads
// of the value it is about to replace: the TUI writes some of those fields
// under mu from its own goroutine (#3639). get must only read fields.
func (inst *Instance) withReadLock(get func()) {
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	get()
}

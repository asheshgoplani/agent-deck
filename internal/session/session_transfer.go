package session

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// SessionTransferBundleVersion is the only bundle format this build writes
// or accepts. Both hosts run the same binary in normal use; an older host
// answers the transfer subcommand with an unknown-command error.
const SessionTransferBundleVersion = 1

// SessionTransferBundle is the portable session payload moved between a local
// deck and a registered remote deck. The row owns the session metadata; the
// artifacts are the conversation files needed for the destination harness to
// resume where the source left off.
type SessionTransferBundle struct {
	Version       int                       `json:"version"`
	Session       *InstanceData             `json:"session"`
	Group         *GroupData                `json:"group,omitempty"`
	WasRunning    bool                      `json:"was_running,omitempty"`
	Artifacts     []SessionTransferArtifact `json:"artifacts,omitempty"`
	Warnings      []string                  `json:"warnings,omitempty"`
	PiSessionID   string                    `json:"pi_session_id,omitempty"`
	PiSessionPath string                    `json:"pi_session_path,omitempty"`
}

// SessionTransferArtifact is one conversation file. Kind names the owner's
// storage layout, Path is relative to that layout's root, and Gzip holds the
// file bytes compressed so large JSONL transcripts stay manageable.
type SessionTransferArtifact struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
	Mode uint32 `json:"mode,omitempty"`
	Gzip []byte `json:"gzip"`
}

// SessionTransferInfo is the preflight answer for a move: whether the source
// has a live process and whether it is in the middle of a turn or a shell
// command that moving would cancel.
type SessionTransferInfo struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Tool     string `json:"tool"`
	Status   string `json:"status"`
	Running  bool   `json:"running"`
	Busy     bool   `json:"busy"`
	Activity string `json:"activity,omitempty"` // "turn" or "shell"
}

// SessionTransferOptions controls a cross-host move.
type SessionTransferOptions struct {
	// CancelBusy is the caller's confirmation that an active turn or shell
	// command may be interrupted so the session can move. Without it a busy
	// source returns TransferBusyError and nothing is stopped.
	CancelBusy bool
}

// TransferExportOptions controls the remote export subcommand.
type TransferExportOptions struct {
	Stop       bool
	CancelBusy bool
}

// SessionTransferResult reports a completed move. From and To are "local" or
// "remote:<name>".
type SessionTransferResult struct {
	Success   bool     `json:"success"`
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	From      string   `json:"from,omitempty"`
	To        string   `json:"to,omitempty"`
	Started   bool     `json:"started"`
	Artifacts int      `json:"artifacts"`
	Warnings  []string `json:"warnings,omitempty"`
}

// ErrTransferBusy is the sentinel wrapped by TransferBusyError.
var ErrTransferBusy = errors.New("session has an active turn or shell command")

// TransferBusyError carries the source activity so a caller can show a
// specific confirmation before cancelling it.
type TransferBusyError struct {
	Info SessionTransferInfo
}

func (e *TransferBusyError) Error() string {
	if e == nil {
		return ErrTransferBusy.Error()
	}
	if e.Info.Activity == "shell" {
		return fmt.Sprintf("session %q is running a shell command", e.Info.Title)
	}
	return fmt.Sprintf("session %q is mid-turn", e.Info.Title)
}

func (e *TransferBusyError) Unwrap() error { return ErrTransferBusy }

var transferInterruptSettle = 150 * time.Millisecond

// newSessionTransferRunner builds the SSH runner for a cross-host move. Tests
// swap it for a fake runner so the orchestration runs without SSH.
var newSessionTransferRunner = func(name string, rc RemoteConfig) *SSHRunner {
	return NewSSHRunner(name, rc)
}

// ProbeTransferInfo refreshes the instance status and reports the source's
// live-process and busy state for a cross-host move.
func ProbeTransferInfo(inst *Instance) SessionTransferInfo {
	info := SessionTransferInfo{}
	if inst == nil {
		return info
	}
	RefreshInstancesForCLIStatus([]*Instance{inst})
	_ = inst.UpdateStatus()
	info.ID = inst.ID
	info.Title = inst.GetTitleThreadSafe()
	info.Tool = inst.GetToolThreadSafe()
	status := inst.GetStatusThreadSafe()
	info.Status = string(status)
	if status != StatusStopped && status != StatusError {
		if ts := inst.GetTmuxSession(); ts != nil && ts.Exists() && !ts.AllPanesDead() {
			info.Running = true
		}
	}
	if !info.Running {
		return info
	}
	if strings.EqualFold(info.Tool, "shell") {
		if shellCommandRunningForTransfer(inst) {
			info.Busy = true
			info.Activity = "shell"
		}
		return info
	}
	hookStatus, fresh := inst.GetHookStatus()
	if inst.GetStatusThreadSafe() == StatusRunning || inst.GetStatusThreadSafe() == StatusStarting ||
		(fresh && (hookStatus == "running" || hookStatus == "starting")) {
		info.Busy = true
		info.Activity = "turn"
	}
	return info
}

func shellCommandRunningForTransfer(inst *Instance) bool {
	ts := inst.GetTmuxSession()
	if ts == nil {
		return false
	}
	name := ts.TmuxName()
	paneInfo, ok := tmux.GetCachedPaneInfo(name)
	if !ok {
		tmux.RefreshPaneInfoCache()
		paneInfo, ok = tmux.GetCachedPaneInfo(name)
	}
	if ok && !paneInfo.Dead && strings.TrimSpace(paneInfo.CurrentCommand) != "" {
		if !isShellBinary(strings.TrimSpace(paneInfo.CurrentCommand)) {
			return true
		}
	}
	return inst.GetStatusThreadSafe() == StatusRunning
}

// ProbeLocalSessionTransfer loads one local session and probes it for a move.
func ProbeLocalSessionTransfer(profile, sessionID string) (SessionTransferInfo, error) {
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		return SessionTransferInfo{}, fmt.Errorf("open session storage: %w", err)
	}
	defer storage.Close()
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return SessionTransferInfo{}, fmt.Errorf("load sessions: %w", err)
	}
	inst := findTransferInstance(instances, sessionID)
	if inst == nil {
		return SessionTransferInfo{}, fmt.Errorf("session %q not found", sessionID)
	}
	return ProbeTransferInfo(inst), nil
}

func findTransferInstance(instances []*Instance, sessionID string) *Instance {
	for _, inst := range instances {
		if inst != nil && inst.ID == sessionID {
			return inst
		}
	}
	return nil
}

// StopSessionForTransfer stops a running source after the caller accepted
// cancelling an active turn or shell command. It interrupts the pane first
// when busy so the harness can flush its transcript, then kills the tmux
// session and records the stopped status.
func StopSessionForTransfer(storage *Storage, inst *Instance, info SessionTransferInfo) error {
	if inst == nil || !info.Running {
		return nil
	}
	if info.Busy {
		if ts := inst.GetTmuxSession(); ts != nil {
			key := "Escape"
			if info.Activity == "shell" {
				key = "C-c"
			}
			_ = ts.SendNamedKeyToPrimaryWindow(key)
		}
		if transferInterruptSettle > 0 {
			time.Sleep(transferInterruptSettle)
		}
	}
	inst.SyncSessionIDsFromTmux()
	pre := BeforeStopKill(storage, inst.ID)
	if err := inst.KillAndWait(); err != nil {
		return fmt.Errorf("stopping source session %q: %w", inst.Title, err)
	}
	WriteStoppedAfterKill(storage, inst, pre)
	inst.SetStatusThreadSafe(StatusStopped)
	return nil
}

// BuildSessionTransferBundle snapshots one session row and its conversation
// files into a portable bundle. The caller has already stopped the source (or
// decided it was not running); wasRunning records whether the destination
// should start the moved session.
func BuildSessionTransferBundle(storage *Storage, inst *Instance, instances []*Instance, groups []*GroupData, wasRunning bool) (*SessionTransferBundle, error) {
	if inst == nil {
		return nil, fmt.Errorf("no session to export")
	}
	row, err := instanceToRow(inst)
	if err != nil {
		return nil, fmt.Errorf("read session row: %w", err)
	}
	data := instanceDataFromRow(row)
	data.TmuxSession = ""
	data.TmuxSocketName = ""
	data.SSHHost = ""
	data.SSHRemotePath = ""
	data.SandboxContainer = ""
	data.Status = StatusStopped
	data.LastStartedAt = time.Time{}

	var sourceGroup *GroupData
	for _, g := range groups {
		if g != nil && g.Path == inst.GroupPath {
			cp := *g
			sourceGroup = &cp
			break
		}
	}

	artifacts, warnings, err := collectSessionTransferArtifacts(inst, instances)
	if err != nil {
		return nil, err
	}
	bundle := &SessionTransferBundle{
		Version:       SessionTransferBundleVersion,
		Session:       data,
		Group:         sourceGroup,
		WasRunning:    wasRunning,
		Artifacts:     artifacts,
		Warnings:      warnings,
		PiSessionID:   inst.PiSessionID,
		PiSessionPath: inst.PiSessionPath,
	}
	if inst.Tool == "pi" && bundle.PiSessionID == "" {
		if artifact, piErr := resolveExactPiSessionArtifact(inst); piErr == nil {
			bundle.PiSessionID = artifact.SessionID
		}
	}
	return bundle, nil
}

// ImportSessionTransferBundle installs a bundle into the local storage. The
// destination row is written before the source is touched; if starting the
// moved session fails the inserted row is rolled back.
func ImportSessionTransferBundle(storage *Storage, bundle *SessionTransferBundle) (*SessionTransferResult, error) {
	if storage == nil {
		return nil, fmt.Errorf("import session transfer: storage is unavailable")
	}
	if err := validateSessionTransferBundle(bundle); err != nil {
		return nil, err
	}
	data := *bundle.Session
	// The destination is a fresh session on this host: its tmux process and
	// socket belong here, and an SSH wrapper from the source would otherwise
	// make the moved session run through SSH a second time.
	data.TmuxSession = ""
	data.TmuxSocketName = ""
	data.SSHHost = ""
	data.SSHRemotePath = ""
	data.SandboxContainer = ""
	data.Status = StatusStopped
	data.LastStartedAt = time.Time{}

	if existing, err := storage.GetDB().LoadInstanceByID(data.ID); err != nil {
		return nil, fmt.Errorf("check destination session %q: %w", data.ID, err)
	} else if existing != nil {
		return nil, fmt.Errorf("destination already has a session with id %q", data.ID)
	}
	if _, err := os.Stat(data.ProjectPath); err != nil {
		return nil, fmt.Errorf("project path %q does not exist on this host: %w", data.ProjectPath, err)
	}
	storageData := &StorageData{Instances: []*InstanceData{&data}}
	converted, _, err := storage.convertToInstances(storageData)
	if err != nil {
		return nil, fmt.Errorf("build session %q: %w", data.Title, err)
	}
	if len(converted) != 1 || converted[0] == nil {
		return nil, fmt.Errorf("build session %q: no instance produced", data.Title)
	}
	inst := converted[0]
	inst.Status = StatusStopped
	inst.TmuxSocketName = GetTmuxSettings().GetSocketName()
	inst.recreateTmuxSession()
	if bundle.PiSessionID != "" {
		inst.PiSessionID = bundle.PiSessionID
	}
	if bundle.PiSessionPath != "" {
		inst.PiSessionPath = bundle.PiSessionPath
	}

	warnings := append([]string(nil), bundle.Warnings...)
	written, piPath, err := writeSessionTransferArtifacts(inst, bundle.Artifacts)
	if err != nil {
		return nil, fmt.Errorf("install conversation files: %w", err)
	}
	if piPath != "" {
		inst.PiSessionPath = piPath
	}

	existingInstances, existingGroups, err := storage.LoadWithGroups()
	if err != nil {
		return nil, fmt.Errorf("load destination sessions: %w", err)
	}
	all := make([]*Instance, 0, len(existingInstances)+1)
	for _, existing := range existingInstances {
		if existing != nil && existing.ID != inst.ID {
			all = append(all, existing)
		}
	}
	all = append(all, inst)
	tree := NewGroupTreeWithGroups(all, existingGroups)
	applyTransferGroupMetadata(tree, existingGroups, inst.GroupPath, bundle.Group)

	if err := storage.InsertSessionAndVerify(inst, tree); err != nil {
		return nil, fmt.Errorf("insert moved session %q: %w", inst.Title, err)
	}
	started := false
	if bundle.WasRunning && !inst.IsArchived() {
		if err := inst.Start(); err != nil {
			_ = inst.Kill()
			_ = storage.DeleteInstance(inst.ID)
			CleanupRemovedSession(storage.Profile(), inst.ID)
			return nil, fmt.Errorf("start moved session %q: %w", inst.Title, err)
		}
		started = true
		if err := storage.InsertSessionAndVerify(inst, tree); err != nil {
			warnings = append(warnings, fmt.Sprintf("session started, but saving its final state failed: %v", err))
		}
	}
	return &SessionTransferResult{
		Success:   true,
		ID:        inst.ID,
		Title:     inst.Title,
		Started:   started,
		Artifacts: written,
		Warnings:  warnings,
	}, nil
}

func applyTransferGroupMetadata(tree *GroupTree, existing []*GroupData, groupPath string, source *GroupData) {
	if tree == nil || source == nil || groupPath == "" {
		return
	}
	for _, g := range existing {
		if g != nil && g.Path == groupPath {
			return
		}
	}
	group, ok := tree.Groups[groupPath]
	if !ok || group == nil {
		return
	}
	if source.Name != "" {
		group.Name = source.Name
	}
	if source.DefaultPath != "" {
		group.DefaultPath = source.DefaultPath
	}
	if source.MaxConcurrent > 0 {
		group.MaxConcurrent = source.MaxConcurrent
	}
	group.Expanded = source.Expanded
}

// MoveLocalSessionToRemote stops a local session, exports it, imports it on
// the configured remote, and removes the local row only after the remote
// confirms the import.
func MoveLocalSessionToRemote(ctx context.Context, profile, remoteName, sessionID string, opts SessionTransferOptions) (*SessionTransferResult, error) {
	config, err := LoadUserConfig()
	if err != nil {
		return nil, fmt.Errorf("load configuration: %w", err)
	}
	if config == nil || config.Remotes == nil {
		return nil, fmt.Errorf("remote %q is not configured", remoteName)
	}
	rc, ok := config.Remotes[remoteName]
	if !ok {
		return nil, fmt.Errorf("remote %q is not configured", remoteName)
	}
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		return nil, fmt.Errorf("open session storage: %w", err)
	}
	defer storage.Close()
	instances, groups, err := storage.LoadWithGroups()
	if err != nil {
		return nil, fmt.Errorf("load sessions: %w", err)
	}
	inst := findTransferInstance(instances, sessionID)
	if inst == nil {
		return nil, fmt.Errorf("session %q not found", sessionID)
	}
	if inst.IsSSH() {
		return nil, fmt.Errorf("cannot move SSH-wrapper session %q to remote %q; add it on that remote instead", inst.Title, remoteName)
	}
	info := ProbeTransferInfo(inst)
	if info.Running && info.Busy && !opts.CancelBusy {
		return nil, &TransferBusyError{Info: info}
	}
	if info.Running {
		if err := StopSessionForTransfer(storage, inst, info); err != nil {
			return nil, err
		}
	}
	bundle, err := BuildSessionTransferBundle(storage, inst, instances, groups, info.Running)
	if err != nil {
		return nil, err
	}
	runner := newSessionTransferRunner(remoteName, rc)
	remoteResult, err := runner.ImportSessionTransfer(ctx, bundle)
	if err != nil {
		state := "left intact"
		if info.Running {
			state = "left stopped"
		}
		return nil, fmt.Errorf("moving %q to remote %q failed (local session %s): %w", inst.Title, remoteName, state, err)
	}
	remaining := make([]*Instance, 0, len(instances))
	for _, other := range instances {
		if other != nil && other.ID != inst.ID {
			remaining = append(remaining, other)
		}
	}
	groupTree := NewGroupTreeWithGroups(remaining, groups)
	result := &SessionTransferResult{
		Success:   true,
		ID:        remoteResult.ID,
		Title:     remoteResult.Title,
		From:      "local",
		To:        "remote:" + remoteName,
		Started:   remoteResult.Started,
		Artifacts: remoteResult.Artifacts,
		Warnings:  append([]string(nil), remoteResult.Warnings...),
	}
	if err := storage.RemoveSessionAndVerify(inst.ID, remaining, groupTree); err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("moved to remote %q, but removing the local row failed: %v", remoteName, err))
		return result, nil
	}
	CleanupRemovedSession(storage.Profile(), inst.ID)
	return result, nil
}

// MoveRemoteSessionToLocal stops a session on the remote, exports it, imports
// it locally, and removes the remote row only after the local import succeeds.
func MoveRemoteSessionToLocal(ctx context.Context, profile, remoteName, sessionID string, opts SessionTransferOptions) (*SessionTransferResult, error) {
	config, err := LoadUserConfig()
	if err != nil {
		return nil, fmt.Errorf("load configuration: %w", err)
	}
	if config == nil || config.Remotes == nil {
		return nil, fmt.Errorf("remote %q is not configured", remoteName)
	}
	rc, ok := config.Remotes[remoteName]
	if !ok {
		return nil, fmt.Errorf("remote %q is not configured", remoteName)
	}
	runner := newSessionTransferRunner(remoteName, rc)
	info, err := runner.TransferInfo(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("inspect remote session %q on %q: %w", sessionID, remoteName, err)
	}
	if info.Running && info.Busy && !opts.CancelBusy {
		return nil, &TransferBusyError{Info: *info}
	}
	bundle, err := runner.ExportSessionTransfer(ctx, sessionID, TransferExportOptions{
		// Always ask export to stop if needed: the session could start between
		// the probe above and this call, and export re-probes on the remote.
		Stop:       true,
		CancelBusy: opts.CancelBusy,
	})
	if err != nil {
		var busy *TransferBusyError
		if errors.As(err, &busy) {
			return nil, busy
		}
		return nil, fmt.Errorf("export session %q from remote %q: %w", info.Title, remoteName, err)
	}
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		return nil, fmt.Errorf("open session storage: %w", err)
	}
	defer storage.Close()
	title := info.Title
	if bundle.Session != nil && bundle.Session.Title != "" {
		title = bundle.Session.Title
	}
	result, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		state := "left intact"
		if bundle.WasRunning {
			state = "left stopped"
		}
		return nil, fmt.Errorf("moving %q from remote %q failed (source on %s %s): %w", title, remoteName, remoteName, state, err)
	}
	result.From = "remote:" + remoteName
	result.To = "local"
	if err := runner.DeleteSession(ctx, sessionID); err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("moved to local, but removing the source row on %s failed: %v", remoteName, err))
	}
	return result, nil
}

// --- conversation artifacts ---

func collectSessionTransferArtifacts(inst *Instance, peers []*Instance) ([]SessionTransferArtifact, []string, error) {
	if inst == nil {
		return nil, nil, nil
	}
	var artifacts []SessionTransferArtifact
	var warnings []string

	addFile := func(kind, relPath, path string) error {
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return fmt.Errorf("inspect %s: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular transfer artifact %s", path)
		}
		gz, err := gzipTransferFile(path)
		if err != nil {
			return err
		}
		artifacts = append(artifacts, SessionTransferArtifact{
			Kind: kind,
			Path: filepath.ToSlash(relPath),
			Mode: uint32(info.Mode().Perm()),
			Gzip: gz,
		})
		return nil
	}
	addDir := func(kind, relBase, dir string) error {
		info, err := os.Lstat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("refusing non-directory transfer artifact %s", dir)
		}
		return filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			return addFile(kind, filepath.Join(relBase, rel), path)
		})
	}

	handled := false
	if IsClaudeCompatible(inst.Tool) && inst.ClaudeSessionID != "" {
		handled = true
		path := transferClaudeTranscriptPath(inst)
		if path != "" {
			base := filepath.Base(path)
			if err := addFile("claude", base, path); err != nil {
				return nil, nil, err
			}
			companion := filepath.Join(filepath.Dir(path), inst.ClaudeSessionID)
			if err := addDir("claude", inst.ClaudeSessionID, companion); err != nil {
				return nil, nil, fmt.Errorf("collect Claude subagent transcripts: %w", err)
			}
		}
	}
	if IsCodexCompatible(inst.Tool) && inst.CodexSessionID != "" {
		handled = true
		home := ExpandPath(CodexHomeDirForInstance(inst))
		seen := map[string]bool{}
		var paths []string
		if matches, globErr := exactCodexRolloutMatches(inst.CodexSessionID, home); globErr == nil {
			paths = append(paths, matches...)
		}
		if live := CodexLiveRolloutPath(inst, peers); live != "" {
			paths = append(paths, live)
		}
		for _, path := range paths {
			if seen[path] {
				continue
			}
			seen[path] = true
			rel, relErr := filepath.Rel(home, path)
			if relErr != nil || strings.HasPrefix(rel, "..") {
				continue
			}
			if err := addFile("codex", rel, path); err != nil {
				return nil, nil, err
			}
		}
	}
	if inst.Tool == "gemini" && inst.GeminiSessionID != "" {
		handled = true
		path := transferGeminiTranscriptPath(inst)
		if path != "" {
			if err := addFile("gemini", filepath.Base(path), path); err != nil {
				return nil, nil, err
			}
		}
	}
	if inst.Tool == "pi" {
		handled = true
		if artifact, err := resolveExactPiSessionArtifact(inst); err == nil && artifact.Path != "" {
			if err := addFile("pi", filepath.Base(artifact.Path), artifact.Path); err != nil {
				return nil, nil, err
			}
		}
	}
	if inst.Tool == "opencode" && inst.OpenCodeSessionID != "" {
		handled = true
		home, _ := os.UserHomeDir()
		storageDir := openCodeStorageDir(home)
		if storageDir != "" {
			sessionPath := findOpenCodeTransferSession(storageDir, inst.OpenCodeSessionID)
			if sessionPath != "" {
				rel, _ := filepath.Rel(storageDir, sessionPath)
				if err := addFile("opencode", rel, sessionPath); err != nil {
					return nil, nil, err
				}
			}
			messageDir := filepath.Join(storageDir, "message", inst.OpenCodeSessionID)
			entries, _ := os.ReadDir(messageDir)
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
					continue
				}
				msgPath := filepath.Join(messageDir, entry.Name())
				rel, _ := filepath.Rel(storageDir, msgPath)
				if err := addFile("opencode", rel, msgPath); err != nil {
					return nil, nil, err
				}
				msgID := strings.TrimSuffix(entry.Name(), ".json")
				partDir := filepath.Join(storageDir, "part", msgID)
				if err := addDir("opencode", filepath.Join("part", msgID), partDir); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	if !handled && inst.Tool != "" && inst.Tool != "shell" {
		if native := nativeConversationID(inst); native != "" {
			warnings = append(warnings, fmt.Sprintf("conversation history for %s is not transferred; the session moves without it", inst.Tool))
		}
	}
	return artifacts, warnings, nil
}

func nativeConversationID(inst *Instance) string {
	if inst == nil {
		return ""
	}
	for _, id := range []string{
		inst.ClaudeSessionID, inst.CodexSessionID, inst.GeminiSessionID,
		inst.OpenCodeSessionID, inst.PiSessionID, inst.CopilotSessionID,
		inst.GenericSessionID, inst.HermesSessionID, inst.KimiSessionID,
		inst.DevinSessionID, inst.AntigravitySessionID,
	} {
		if id != "" {
			return id
		}
	}
	return ""
}

func transferClaudeTranscriptPath(inst *Instance) string {
	if inst == nil || inst.ClaudeSessionID == "" {
		return ""
	}
	if path := ListedTranscriptPath(inst); path != "" {
		return path
	}
	path := ClaudeTranscriptPathForInstance(inst)
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return path
	}
	return ""
}

func transferGeminiTranscriptPath(inst *Instance) string {
	if inst == nil || inst.GeminiSessionID == "" || len(inst.GeminiSessionID) < 8 {
		return ""
	}
	sessionsDir := GetGeminiSessionsDir(inst.ProjectPath)
	if sessionsDir != "" {
		pattern := filepath.Join(sessionsDir, "session-*-"+inst.GeminiSessionID[:8]+".json")
		if files, _ := filepath.Glob(pattern); len(files) > 0 {
			return files[0]
		}
	}
	return findGeminiSessionInAllProjects(inst.GeminiSessionID)
}

func findOpenCodeTransferSession(storageDir, sessionID string) string {
	sessionRoot := filepath.Join(storageDir, "session")
	target := sessionID + ".json"
	var found string
	_ = filepath.WalkDir(sessionRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if d.Name() == target {
			found = path
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func gzipTransferFile(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- path comes from the session's own transcript resolver
	if err != nil {
		return nil, fmt.Errorf("open transfer artifact: %w", err)
	}
	defer f.Close()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(zw, f); err != nil {
		_ = zw.Close()
		return nil, fmt.Errorf("read transfer artifact: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

const maxTransferArtifactBytes = 512 << 20

func writeSessionTransferArtifacts(inst *Instance, artifacts []SessionTransferArtifact) (int, string, error) {
	home, _ := os.UserHomeDir()
	var piPath string
	written := 0
	for _, artifact := range artifacts {
		root, err := transferArtifactRoot(inst, artifact.Kind, home)
		if err != nil {
			return written, piPath, err
		}
		rel, err := cleanTransferRelPath(artifact.Path)
		if err != nil {
			return written, piPath, fmt.Errorf("invalid %s artifact path %q: %w", artifact.Kind, artifact.Path, err)
		}
		target := filepath.Join(root, rel)
		if err := transferPathInsideRoot(root, target); err != nil {
			return written, piPath, err
		}
		data, err := gunzipTransferArtifact(artifact.Gzip, maxTransferArtifactBytes)
		if err != nil {
			return written, piPath, fmt.Errorf("read %s artifact %q: %w", artifact.Kind, artifact.Path, err)
		}
		if err := writeTransferArtifactFile(root, target, data, os.FileMode(artifact.Mode)); err != nil {
			return written, piPath, fmt.Errorf("install %s artifact %q: %w", artifact.Kind, artifact.Path, err)
		}
		written++
		if artifact.Kind == "pi" {
			piPath = target
		}
	}
	return written, piPath, nil
}

func transferArtifactRoot(inst *Instance, kind, home string) (string, error) {
	switch kind {
	case "claude":
		configDir := GetClaudeConfigDirForInstance(inst)
		projectKey := ConvertToClaudeDirName(inst.EffectiveWorkingDir())
		if projectKey == "" {
			projectKey = "-"
		}
		return filepath.Join(configDir, "projects", projectKey), nil
	case "codex":
		homeDir := ExpandPath(CodexHomeDirForInstance(inst))
		if homeDir == "" {
			return "", fmt.Errorf("resolve Codex home for transfer")
		}
		return homeDir, nil
	case "gemini":
		dir := GetGeminiSessionsDir(inst.ProjectPath)
		if dir == "" {
			return "", fmt.Errorf("resolve Gemini sessions dir for transfer")
		}
		return dir, nil
	case "pi":
		dir := filepath.Join(home, ".pi", "agent-deck", inst.ID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("create Pi session dir: %w", err)
		}
		return dir, nil
	case "opencode":
		dir := openCodeStorageDir(home)
		if dir == "" {
			return "", fmt.Errorf("resolve OpenCode storage dir for transfer")
		}
		return dir, nil
	default:
		return "", fmt.Errorf("unsupported session transfer artifact kind %q", kind)
	}
}

func cleanTransferRelPath(rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("empty or invalid path")
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", fmt.Errorf("path must be relative")
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes its transfer root")
	}
	return clean, nil
}

func transferPathInsideRoot(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("transfer artifact path escapes %s", root)
	}
	return ensureNoSymlinkPath(filepath.Dir(target))
}

func gunzipTransferArtifact(gz []byte, limit int64) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	data, err := io.ReadAll(io.LimitReader(zr, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("artifact exceeds %d bytes", limit)
	}
	return data, nil
}

func writeTransferArtifactFile(root, target string, data []byte, mode os.FileMode) error {
	if err := ensureNoSymlinkPath(filepath.Dir(target)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("destination %s is not a regular file", target)
		}
		backup := fmt.Sprintf("%s.bak-%d", target, time.Now().UnixNano())
		if err := os.Rename(target, backup); err != nil {
			return fmt.Errorf("back up existing destination: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if mode == 0 {
		mode = 0o600
	}
	mode = (mode & 0o700) | 0o600
	tmp, err := os.CreateTemp(filepath.Dir(target), ".transfer-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func containsTransferControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return true
		}
	}
	return false
}

func validateSessionTransferBundle(bundle *SessionTransferBundle) error {
	if bundle == nil {
		return fmt.Errorf("empty session transfer bundle")
	}
	if bundle.Version != SessionTransferBundleVersion {
		return fmt.Errorf("unsupported session transfer bundle version %d", bundle.Version)
	}
	if bundle.Session == nil {
		return fmt.Errorf("session transfer bundle has no session")
	}
	s := bundle.Session
	if !ValidRemoteSessionID(s.ID) {
		return fmt.Errorf("invalid session id %q in transfer bundle", s.ID)
	}
	s.Title = termtext.CleanField(s.Title)
	s.GroupPath = termtext.CleanField(s.GroupPath)
	s.Tool = termtext.CleanField(s.Tool)
	s.Account = termtext.CleanField(s.Account)
	s.Command = termtext.CleanField(s.Command)
	s.Wrapper = termtext.CleanField(s.Wrapper)
	s.Color = termtext.CleanField(s.Color)
	s.Notes = termtext.CleanField(s.Notes)
	if strings.TrimSpace(s.Title) == "" {
		return fmt.Errorf("session %q has an empty title", s.ID)
	}
	if strings.TrimSpace(s.Tool) == "" {
		return fmt.Errorf("session %q has no tool", s.ID)
	}
	if containsTransferControl(s.ProjectPath) || !filepath.IsAbs(s.ProjectPath) {
		return fmt.Errorf("session %q has an invalid project path", s.ID)
	}
	for _, id := range []struct {
		what, value string
	}{
		{"parent session id", s.ParentSessionID},
		{"Claude session id", s.ClaudeSessionID},
		{"Codex session id", s.CodexSessionID},
	} {
		if id.value != "" && !ValidRemoteSessionID(id.value) {
			return fmt.Errorf("invalid %s %q in transfer bundle", id.what, id.value)
		}
	}
	for _, id := range []string{
		s.GeminiSessionID, s.OpenCodeSessionID,
		s.GenericSessionID, s.HermesSessionID, s.KimiSessionID, s.DevinSessionID,
		s.AntigravitySessionID, bundle.PiSessionID,
	} {
		if containsTransferControl(id) {
			return fmt.Errorf("session %q has an invalid tool session id", s.ID)
		}
	}
	for _, artifact := range bundle.Artifacts {
		switch artifact.Kind {
		case "claude", "codex", "gemini", "pi", "opencode":
		default:
			return fmt.Errorf("unsupported transfer artifact kind %q", artifact.Kind)
		}
		if _, err := cleanTransferRelPath(artifact.Path); err != nil {
			return fmt.Errorf("invalid transfer artifact path %q: %w", artifact.Path, err)
		}
	}
	return nil
}

// --- SSHRunner transport ---

const sessionTransferTimeout = 5 * time.Minute

type remoteTransferFailure struct {
	Success  bool   `json:"success"`
	Error    string `json:"error"`
	Code     string `json:"code"`
	ID       string `json:"id"`
	Title    string `json:"title"`
	Tool     string `json:"tool"`
	Status   string `json:"status"`
	Running  bool   `json:"running"`
	Busy     bool   `json:"busy"`
	Activity string `json:"activity"`
}

func (r *SSHRunner) transferCommandError(output []byte, err error) error {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var failure remoteTransferFailure
		if json.Unmarshal(trimmed, &failure) == nil && !failure.Success {
			if failure.Code == "SESSION_BUSY" {
				return &TransferBusyError{Info: SessionTransferInfo{
					ID: failure.ID, Title: termtext.CleanField(failure.Title), Tool: failure.Tool,
					Status: failure.Status, Running: failure.Running, Busy: failure.Busy, Activity: failure.Activity,
				}}
			}
			message := termtext.CleanLines(failure.Error)
			if message != "" {
				err = errors.New(message)
			}
		}
	}
	if err == nil {
		return nil
	}
	var busy *TransferBusyError
	if errors.As(err, &busy) {
		return busy
	}
	text := err.Error()
	if strings.Contains(text, "unknown session command: transfer") {
		return fmt.Errorf("remote %s does not support moving sessions; update it with 'agent-deck remote update %s'", r.name, r.name)
	}
	return err
}

func decodeTransferJSON(output []byte, out interface{}) error {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return fmt.Errorf("empty answer from remote")
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return fmt.Errorf("invalid JSON answer: %w", err)
	}
	return nil
}

// TransferInfo asks the remote deck about one of its sessions before a move.
func (r *SSHRunner) TransferInfo(ctx context.Context, ref string) (*SessionTransferInfo, error) {
	output, err := r.Run(ctx, "session", "transfer-info", ref, "--json")
	if err != nil {
		return nil, r.transferCommandError(output, err)
	}
	var info SessionTransferInfo
	if err := decodeTransferJSON(output, &info); err != nil {
		return nil, r.transferCommandError(output, fmt.Errorf("remote transfer-info: %w", err))
	}
	if info.ID != "" {
		if err := checkRemoteID("session id", info.ID); err != nil {
			return nil, fmt.Errorf("remote transfer-info: %w", err)
		}
	}
	info.Title = termtext.CleanField(info.Title)
	return &info, nil
}

// ExportSessionTransfer runs the remote's session transfer-export and decodes
// the bundle. It uses a one-shot SSH exec because the bundle can exceed the
// persistent channel's frame limit.
func (r *SSHRunner) ExportSessionTransfer(ctx context.Context, ref string, opts TransferExportOptions) (*SessionTransferBundle, error) {
	args := []string{"session", "transfer-export", ref, "--json"}
	if opts.Stop {
		args = append(args, "--stop")
	}
	if opts.CancelBusy {
		args = append(args, "--cancel-busy")
	}
	output, err := r.runWithStdinFor(ctx, sessionTransferTimeout, nil, args...)
	if err != nil {
		return nil, r.transferCommandError(output, err)
	}
	var bundle SessionTransferBundle
	if err := decodeTransferJSON(output, &bundle); err != nil {
		return nil, r.transferCommandError(output, fmt.Errorf("remote transfer-export: %w", err))
	}
	if err := validateSessionTransferBundle(&bundle); err != nil {
		return nil, fmt.Errorf("remote transfer-export: %w", err)
	}
	return &bundle, nil
}

// ImportSessionTransfer sends a bundle to the remote's session
// transfer-import over stdin.
func (r *SSHRunner) ImportSessionTransfer(ctx context.Context, bundle *SessionTransferBundle) (*SessionTransferResult, error) {
	payload, err := json.Marshal(bundle)
	if err != nil {
		return nil, fmt.Errorf("encode session transfer bundle: %w", err)
	}
	output, err := r.runWithStdinFor(ctx, sessionTransferTimeout, payload, "session", "transfer-import", "--json")
	if err != nil {
		return nil, r.transferCommandError(output, err)
	}
	var result SessionTransferResult
	if err := decodeTransferJSON(output, &result); err != nil {
		return nil, r.transferCommandError(output, fmt.Errorf("remote transfer-import: %w", err))
	}
	if !result.Success {
		return nil, fmt.Errorf("remote transfer-import did not confirm the imported session")
	}
	if err := checkRemoteID("session id", result.ID); err != nil {
		return nil, fmt.Errorf("remote transfer-import: %w", err)
	}
	result.Title = termtext.CleanField(result.Title)
	return &result, nil
}

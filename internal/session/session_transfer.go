package session

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// SessionTransferBundleVersion is the only bundle format this build writes
// or accepts. Both hosts run the same binary in normal use; an older host
// answers the transfer subcommand with an unknown-command error.
const SessionTransferBundleVersion = 1

// MaxSessionTransferBundleBytes bounds the encoded JSON bundle a remote may
// send back to this machine. The compressed artifacts inside it are separately
// bounded by the decompressed limits below.
const MaxSessionTransferBundleBytes int64 = 1 << 30

const (
	defaultMaxTransferArtifactBytes      int64 = 512 << 20
	defaultMaxTransferTotalArtifactBytes int64 = 512 << 20
	defaultMaxTransferArtifactCount            = 5000
)

// These are variables rather than constants so tests can shrink the limits
// instead of allocating hundreds of megabytes. Production code never mutates
// them.
var (
	maxTransferBundleBytes        = MaxSessionTransferBundleBytes
	maxTransferArtifactBytes      = defaultMaxTransferArtifactBytes
	maxTransferTotalArtifactBytes = defaultMaxTransferTotalArtifactBytes
	maxTransferArtifactCount      = defaultMaxTransferArtifactCount
)

type transferArtifactLimitsSnapshot struct {
	MaxArtifacts          int
	MaxArtifactBytes      int64
	MaxTotalArtifactBytes int64
}

func currentTransferArtifactLimits() transferArtifactLimitsSnapshot {
	return transferArtifactLimitsSnapshot{
		MaxArtifacts:          maxTransferArtifactCount,
		MaxArtifactBytes:      maxTransferArtifactBytes,
		MaxTotalArtifactBytes: maxTransferTotalArtifactBytes,
	}
}

// SessionTransferBundle is the portable session payload moved between a local
// deck and a registered remote deck. The row carries only inert metadata; the
// importer rebuilds the executable session fields from its own local tool
// configuration instead of trusting Command, Wrapper or routing fields from
// the bundle.
type SessionTransferBundle struct {
	Version          int                       `json:"version"`
	TransferID       string                    `json:"transfer_id"`
	Session          *InstanceData             `json:"session"`
	Group            *GroupData                `json:"group,omitempty"`
	WasRunning       bool                      `json:"was_running,omitempty"`
	SourceGeneration uint64                    `json:"source_generation,omitempty"`
	Artifacts        []SessionTransferArtifact `json:"artifacts,omitempty"`
	Warnings         []string                  `json:"warnings,omitempty"`
	PiSessionID      string                    `json:"pi_session_id,omitempty"`
}

// SessionTransferArtifact is one conversation file. Kind names the owner's
// storage layout, Path is relative to that layout's root, and Gzip holds the
// file bytes compressed so large JSONL transcripts stay manageable.
type SessionTransferArtifact struct {
	Kind    string    `json:"kind"`
	Path    string    `json:"path"`
	Mode    uint32    `json:"mode,omitempty"`
	ModTime time.Time `json:"mod_time,omitzero"` // Oh My Pi selects its most recent chat by mtime.
	Gzip    []byte    `json:"gzip"`
}

// SessionTransferPreflight is the metadata a destination validates before the
// source is stopped: the destination checks its local tool allow-list, project
// path, transfer-id collision and artifact limits without mutating anything.
// Native OpenCode exports count as one artifact; their size is checked when
// the stopped source produces the export.
type SessionTransferPreflight struct {
	TransferID       string `json:"transfer_id"`
	SessionID        string `json:"session_id"`
	Title            string `json:"title"`
	ProjectPath      string `json:"project_path"`
	GroupPath        string `json:"group_path,omitempty"`
	Tool             string `json:"tool"`
	ArtifactCount    int    `json:"artifact_count,omitempty"`
	ArtifactBytes    int64  `json:"artifact_bytes,omitempty"`
	ArtifactMaxBytes int64  `json:"artifact_max_bytes,omitempty"`
	OpenCodeExport   bool   `json:"opencode_export,omitempty"`
}

// SessionTransferPreflightResult reports whether the destination can accept
// the move and the limits the source must respect.
type SessionTransferPreflightResult struct {
	Ready                 bool  `json:"ready"`
	AlreadyImported       bool  `json:"already_imported,omitempty"`
	MaxArtifacts          int   `json:"max_artifacts"`
	MaxArtifactBytes      int64 `json:"max_artifact_bytes"`
	MaxTotalArtifactBytes int64 `json:"max_total_artifact_bytes"`
	OpenCodeExport        bool  `json:"opencode_export,omitempty"`
}

// SessionTransferStatusResult answers an import-status query by transfer id
// and destination session id. It is used after an ambiguous import response.
type SessionTransferStatusResult struct {
	Found       bool   `json:"found"`
	ID          string `json:"id,omitempty"`
	Title       string `json:"title,omitempty"`
	TransferID  string `json:"transfer_id,omitempty"`
	Fingerprint string `json:"transfer_fingerprint,omitempty"`
	Artifacts   int    `json:"artifacts"`
}

// SessionTransferInfo is the preflight answer for a move: whether the source
// has a live process and whether it is in the middle of a turn or a shell
// command that moving would cancel.
type SessionTransferInfo struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	Tool             string `json:"tool"`
	Status           string `json:"status"`
	ProjectPath      string `json:"project_path,omitempty"`
	GroupPath        string `json:"group_path,omitempty"`
	Running          bool   `json:"running"`
	Busy             bool   `json:"busy"`
	Activity         string `json:"activity,omitempty"` // "turn" or "shell"
	ArtifactCount    int    `json:"artifact_count,omitempty"`
	ArtifactBytes    int64  `json:"artifact_bytes,omitempty"`
	ArtifactMaxBytes int64  `json:"artifact_max_bytes,omitempty"`
	OpenCodeExport   bool   `json:"opencode_export,omitempty"`
}

// SessionTransferOptions controls a cross-host move.
type SessionTransferOptions struct {
	// CancelBusy is the caller's confirmation that an active turn or shell
	// command may be interrupted so the session can move. Without it a busy
	// source returns TransferBusyError and nothing is stopped.
	CancelBusy bool
	// TransferID reuses the id of an earlier move whose result was unresolved,
	// allowing preflight/import to reconcile the destination row. Empty
	// generates a fresh id.
	TransferID string
}

// TransferExportOptions controls the remote export subcommand.
type TransferExportOptions struct {
	TransferID string
	ExpectedID string
	Stop       bool
	CancelBusy bool
	// Destination-approved limits (zero means use the source's own limits).
	MaxArtifacts          int
	MaxArtifactBytes      int64
	MaxTotalArtifactBytes int64
}

// SessionTransferResult reports a completed move. From and To are "local" or
// "remote:<name>". Started is always false: the destination session is never
// started automatically.
type SessionTransferResult struct {
	Success         bool     `json:"success"`
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	TransferID      string   `json:"transfer_id,omitempty"`
	Fingerprint     string   `json:"transfer_fingerprint,omitempty"`
	AlreadyImported bool     `json:"already_imported,omitempty"`
	From            string   `json:"from,omitempty"`
	To              string   `json:"to,omitempty"`
	Started         bool     `json:"started"`
	WasRunning      bool     `json:"was_running,omitempty"`
	Artifacts       int      `json:"artifacts"`
	SourceRemoved   bool     `json:"source_removed,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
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

// NewSessionTransferID returns a fresh idempotency key for one move attempt.
func NewSessionTransferID() string {
	return fmt.Sprintf("transfer-%d-%s", time.Now().UnixNano(), randomString(16))
}

// ReadTransferIDFromToolData extracts the transfer-id extras key from a row's
// tool_data blob. Returns "" when absent or malformed.
func ReadTransferIDFromToolData(td json.RawMessage) string {
	return readTransferReceipt(td).ID
}

type transferReceipt struct {
	ID          string `json:"transfer_id"`
	Fingerprint string `json:"transfer_fingerprint"`
}

func readTransferReceipt(td json.RawMessage) transferReceipt {
	var receipt transferReceipt
	if json.Unmarshal(td, &receipt) != nil {
		return transferReceipt{}
	}
	receipt.ID = strings.TrimSpace(receipt.ID)
	return receipt
}

// transferFingerprint identifies the exported source generation, metadata and
// conversation files. WasRunning and Warnings describe the attempt and can
// differ after the first attempt stops the source. Hash the compressed
// payloads separately to avoid copying large artifacts into another encoding.
func transferFingerprint(bundle *SessionTransferBundle) (string, error) {
	metadata := *bundle
	metadata.Artifacts = nil
	metadata.WasRunning = false
	metadata.Warnings = nil
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if err := encoder.Encode(metadata); err != nil {
		return "", fmt.Errorf("fingerprint session transfer: %w", err)
	}
	for _, artifact := range bundle.Artifacts {
		content := sha256.Sum256(artifact.Gzip)
		artifact.Gzip = nil
		if err := encoder.Encode(artifact); err != nil {
			return "", fmt.Errorf("fingerprint transfer artifact: %w", err)
		}
		_, _ = hash.Write(content[:])
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func checkTransferFingerprint(transferID, expected, recorded string) error {
	if recorded == "" {
		return fmt.Errorf("destination has no source snapshot for transfer %q", transferID)
	}
	if recorded != expected {
		return fmt.Errorf("source no longer matches the original bundle for transfer %q", transferID)
	}
	return nil
}

func validateTransferID(id string) error {
	if !validTransferSessionID(id) || len(id) < 9 {
		return fmt.Errorf("invalid transfer id %q", id)
	}
	return nil
}

// Transfer IDs are used as path components or positional arguments.
func validTransferSessionID(id string) bool {
	return ValidRemoteSessionID(id) && openCodeSessionIDPattern.MatchString(id)
}

func validateTransferTitle(raw string) error {
	title := strings.TrimSpace(termtext.CleanField(raw))
	if title == "" {
		return fmt.Errorf("empty title")
	}
	if _, reserved := legacyConductorNameFold(TitleWithoutDecoration(title)); reserved {
		return fmt.Errorf("conductor titles cannot be transferred")
	}
	return nil
}

// ValidateSessionTransferID checks a caller-supplied transfer id.
func ValidateSessionTransferID(id string) error { return validateTransferID(id) }

// ProbeTransferInfo reports the source's live-process and busy state for a
// cross-host move without writing status or activity back to the database.
// Artifact discovery or live-activity sampling failures are returned so a
// caller never treats an inconclusive probe as consent to stop the source.
func ProbeTransferInfo(inst *Instance, peers []*Instance) (SessionTransferInfo, error) {
	info := SessionTransferInfo{}
	if inst == nil {
		return info, fmt.Errorf("no session to inspect")
	}
	info.ID = inst.ID
	info.Title = inst.GetTitleThreadSafe()
	info.Tool = inst.GetToolThreadSafe()
	info.ProjectPath = inst.ProjectPath
	info.GroupPath = inst.GroupPath
	info.Status = string(inst.GetStatusThreadSafe())
	info.OpenCodeExport = usesOpenCodeTransferExport(inst)

	ts := inst.GetTmuxSession()
	running, err := transferSourceRunning(inst)
	if err != nil {
		return info, err
	}
	info.Running = running
	candidates, _, err := collectSessionTransferArtifactCandidates(inst, peers)
	if err != nil {
		return info, fmt.Errorf("inspect conversation files: %w", err)
	}
	info.ArtifactCount, info.ArtifactBytes = transferCandidateStats(candidates)
	info.ArtifactMaxBytes = transferCandidateMaxSize(candidates)
	if info.OpenCodeExport {
		data, err := openCodeTransferExport(inst, min(maxTransferArtifactBytes, maxTransferTotalArtifactBytes))
		if err != nil {
			return info, err
		}
		info.ArtifactCount = 1
		info.ArtifactBytes = int64(len(data))
		info.ArtifactMaxBytes = info.ArtifactBytes
	}
	if !info.Running {
		return info, nil
	}
	if strings.EqualFold(info.Tool, "shell") {
		busy, err := shellCommandRunningForTransfer(inst)
		if err != nil {
			return info, fmt.Errorf("inspect shell panes: %w", err)
		}
		if busy {
			info.Busy = true
			info.Activity = "shell"
		}
		return info, nil
	}
	hookStatus, fresh := transferHookStatus(inst)
	status := inst.GetStatusThreadSafe()
	if status == StatusRunning || status == StatusStarting ||
		(fresh && (hookStatus == "running" || hookStatus == "starting")) {
		info.Busy = true
		info.Activity = "turn"
		return info, nil
	}
	// Stored status and hook evidence may both be stale (a hook-less Codex
	// session can be mid-turn while saved as waiting). Take a read-only live
	// sample of the pane; errors are inconclusive and must not allow a stop.
	busy, err := ts.SampleBusyForTransfer()
	if err != nil {
		return info, fmt.Errorf("sample live session activity: %w", err)
	}
	if busy {
		info.Busy = true
		info.Activity = "turn"
	}
	return info, nil
}

// A cache miss or an unavailable tmux server is not proof of absence.
func transferSourceRunning(inst *Instance) (bool, error) {
	ts := inst.GetTmuxSession()
	if ts == nil {
		return false, nil
	}
	exists, err := ts.ProbeExists()
	if err != nil {
		return false, fmt.Errorf("inspect transfer source: %w", err)
	}
	return exists && !ts.AllPanesDead(), nil
}

// transferHookStatus reads the on-disk hook status without applying it to the
// instance (UpdateHookStatus persists activity evidence).
func transferHookStatus(inst *Instance) (status string, fresh bool) {
	if inst == nil {
		return "", false
	}
	hs := readHookStatusFile(inst.ID)
	if hs == nil {
		return "", false
	}
	fresh = !hs.UpdatedAt.IsZero() &&
		time.Since(hs.UpdatedAt) < hookFastPathFreshnessForTool(inst.Tool, hs.Status)
	return hs.Status, fresh
}

func shellCommandRunningForTransfer(inst *Instance) (bool, error) {
	ts := inst.GetTmuxSession()
	if ts == nil {
		return inst.GetStatusThreadSafe() == StatusRunning, nil
	}
	commands, err := ts.LivePaneCommands()
	if err != nil {
		return false, err
	}
	if len(commands) == 0 {
		return false, nil
	}
	for _, command := range commands {
		command = strings.TrimSpace(command)
		if command == "" {
			return false, fmt.Errorf("tmux returned a live pane without a foreground command")
		}
		if !isShellBinary(command) {
			return true, nil
		}
	}
	return false, nil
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
	return ProbeTransferInfo(inst, instances)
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
// session and verifies the stopped status was persisted.
func StopSessionForTransfer(storage *Storage, inst *Instance, info SessionTransferInfo) error {
	if inst == nil || !info.Running {
		return nil
	}
	if info.Busy {
		if ts := inst.GetTmuxSession(); ts != nil {
			// Never type into a dialog or an unrecognized pane. A refused
			// interrupt falls through to the user-confirmed session stop.
			if err := GatedPane(ts, inst.Tool).SendCtrlC(); err == nil && transferInterruptSettle > 0 {
				time.Sleep(transferInterruptSettle)
			}
		}
	}
	inst.SyncSessionIDsFromTmux()
	pre := BeforeStopKill(storage, inst.ID)
	if err := inst.KillAndWait(); err != nil {
		return fmt.Errorf("stopping source session %q: %w", inst.Title, err)
	}
	WriteStoppedAfterKill(storage, inst, pre)
	inst.SetStatusThreadSafe(StatusStopped)
	if storage != nil && storage.GetDB() != nil {
		row, err := storage.GetDB().LoadInstanceByID(inst.ID)
		if err != nil {
			return fmt.Errorf("stopping source session %q: verify stopped status: %w", inst.Title, err)
		}
		if row == nil {
			return fmt.Errorf("stopping source session %q: session row disappeared", inst.Title)
		}
		if Status(row.Status) != StatusStopped {
			return fmt.Errorf("stopping source session %q: status was not persisted as stopped (still %q)", inst.Title, row.Status)
		}
	}
	return nil
}

// BuildSessionTransferBundle snapshots one session row and its conversation
// files into a portable bundle. The caller has already stopped the source (or
// decided it was not running); wasRunning records whether the destination
// should tell the user the moved session can be started.
func BuildSessionTransferBundle(storage *Storage, inst *Instance, instances []*Instance, groups []*GroupData, wasRunning bool, transferID string) (*SessionTransferBundle, error) {
	if inst == nil {
		return nil, fmt.Errorf("no session to export")
	}
	if err := validateTransferID(transferID); err != nil {
		return nil, err
	}
	row, err := instanceToRow(inst)
	if err != nil {
		return nil, fmt.Errorf("read session row: %w", err)
	}
	data, err := exportTransferSessionData(instanceDataFromRow(row))
	if err != nil {
		return nil, err
	}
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
			sourceGroup = &GroupData{
				Name:     termtext.CleanField(g.Name),
				Path:     termtext.CleanField(g.Path),
				Expanded: g.Expanded,
			}
			break
		}
	}

	artifacts, warnings, err := collectSessionTransferArtifacts(inst, instances)
	if err != nil {
		return nil, err
	}
	bundle := &SessionTransferBundle{
		Version:          SessionTransferBundleVersion,
		TransferID:       transferID,
		Session:          data,
		Group:            sourceGroup,
		WasRunning:       wasRunning,
		SourceGeneration: spawnGenerationSnapshot(inst.ID),
		Artifacts:        artifacts,
		Warnings:         warnings,
		PiSessionID:      inst.PiSessionID,
	}
	if inst.Tool == "pi" && bundle.PiSessionID == "" {
		artifact, err := resolveExactPiSessionArtifact(inst)
		if err != nil {
			return nil, err
		}
		bundle.PiSessionID = artifact.SessionID
	}
	if err := validateSessionTransferBundle(bundle); err != nil {
		return nil, fmt.Errorf("build transfer bundle: %w", err)
	}
	return bundle, nil
}

func validateTransferProjectPath(path string) error {
	if strings.TrimSpace(path) == "" || containsTransferControl(path) || !filepath.IsAbs(path) || fixMalformedTildePath(path) != path {
		return fmt.Errorf("invalid project path")
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return fmt.Errorf("invalid project path")
		}
	}
	// The loader expands environment variables and tilde-shaped fragments.
	// Reject a path that would be rewritten on reload so preflight, import
	// and the stored working directory all see the same path.
	if ExpandPath(fixMalformedTildePath(path)) != path {
		return fmt.Errorf("invalid project path")
	}
	return nil
}

func localTransferTool(tool string) (string, error) {
	canonical := CanonicalToolName(strings.TrimSpace(tool))
	if canonical == "" || !currentRegistry().IsBuiltin(canonical) {
		return "", fmt.Errorf("session tool %q is not supported for cross-host moves", tool)
	}
	return canonical, nil
}

func transferArtifactKindForTool(tool string) string {
	switch tool {
	case "claude":
		return "claude"
	case "codex":
		return "codex"
	case "gemini":
		return "gemini"
	case "pi":
		return "pi"
	case "omp":
		return "omp"
	case "opencode":
		return "opencode"
	default:
		return ""
	}
}

func requireTransferHistory(tool string, count int) error {
	tool = CanonicalToolName(tool)
	if tool == "shell" {
		return nil
	}
	if transferArtifactKindForTool(tool) == "" {
		return fmt.Errorf("cannot move %q: conversation history transfer is not supported", tool)
	}
	if count == 0 {
		return fmt.Errorf("cannot move %s: conversation history was not found", tool)
	}
	return nil
}

func transferPinMode(pin PinMode) PinMode {
	switch pin {
	case PinTop, PinBottom:
		return pin
	default:
		return PinNone
	}
}

func exportTransferSessionData(s *InstanceData) (*InstanceData, error) {
	if s == nil {
		return nil, fmt.Errorf("session transfer bundle has no session")
	}
	canonical, err := localTransferTool(s.Tool)
	if err != nil {
		return nil, err
	}
	out := &InstanceData{
		ID:             s.ID,
		Title:          termtext.CleanField(s.Title),
		ProjectPath:    s.ProjectPath,
		GroupPath:      termtext.CleanField(s.GroupPath),
		Order:          s.Order,
		CreatedAt:      s.CreatedAt,
		LastAccessedAt: s.LastAccessedAt,
		Notes:          termtext.CleanText(s.Notes),
		Color:          termtext.CleanField(s.Color),
		Pin:            transferPinMode(s.Pin),
		Favorite:       s.Favorite,
		TitleLocked:    s.TitleLocked,
		Tool:           canonical,
		Status:         StatusStopped,
	}
	switch canonical {
	case "claude":
		out.ClaudeSessionID = s.ClaudeSessionID
		out.ClaudeDetectedAt = s.ClaudeDetectedAt
		out.ClaudeSessionIDUnverified = s.ClaudeSessionIDUnverified
	case "codex":
		out.CodexSessionID = s.CodexSessionID
		out.CodexDetectedAt = s.CodexDetectedAt
	case "gemini":
		out.GeminiSessionID = s.GeminiSessionID
		out.GeminiDetectedAt = s.GeminiDetectedAt
	case "opencode":
		out.OpenCodeSessionID = s.OpenCodeSessionID
		out.OpenCodeDetectedAt = s.OpenCodeDetectedAt
	}
	return out, nil
}

func importTransferSessionData(s *InstanceData) (*InstanceData, error) {
	if s == nil {
		return nil, fmt.Errorf("session transfer bundle has no session")
	}
	canonical, err := localTransferTool(s.Tool)
	if err != nil {
		return nil, err
	}
	command := ""
	if canonical != "shell" {
		command = GetToolCommand(canonical)
	}
	out := &InstanceData{
		ID:             s.ID,
		Title:          termtext.CleanField(s.Title),
		ProjectPath:    s.ProjectPath,
		GroupPath:      termtext.CleanField(s.GroupPath),
		Order:          s.Order,
		CreatedAt:      s.CreatedAt,
		LastAccessedAt: s.LastAccessedAt,
		Notes:          termtext.CleanText(s.Notes),
		Color:          termtext.CleanField(s.Color),
		Pin:            transferPinMode(s.Pin),
		Favorite:       s.Favorite,
		TitleLocked:    s.TitleLocked,
		Command:        command,
		Wrapper:        "",
		Tool:           canonical,
		Status:         StatusStopped,
	}
	return out, nil
}

func claimedTransferConversationID(bundle *SessionTransferBundle) string {
	if bundle == nil || bundle.Session == nil {
		return ""
	}
	canonical, err := localTransferTool(bundle.Session.Tool)
	if err != nil {
		return ""
	}
	switch canonical {
	case "claude":
		return bundle.Session.ClaudeSessionID
	case "codex":
		return bundle.Session.CodexSessionID
	case "gemini":
		return bundle.Session.GeminiSessionID
	case "opencode":
		return bundle.Session.OpenCodeSessionID
	case "pi":
		return bundle.PiSessionID
	}
	return ""
}

// hasOwnMainTransferArtifact reports whether the bundle itself carries the
// main transcript for its claimed native conversation id. Only such a
// transcript can establish local ownership on import.
func hasOwnMainTransferArtifact(bundle *SessionTransferBundle, tool, id string) bool {
	if bundle == nil || id == "" {
		return false
	}
	for _, artifact := range bundle.Artifacts {
		rel, err := cleanTransferRelPath(artifact.Path)
		if err != nil {
			continue
		}
		switch tool {
		case "claude":
			if artifact.Kind == "claude" && rel == id+".jsonl" {
				return true
			}
		case "codex":
			if artifact.Kind == "codex" && strings.HasPrefix(rel, "sessions/") && strings.HasSuffix(rel, "-"+id+".jsonl") {
				return true
			}
		case "gemini":
			if artifact.Kind == "gemini" {
				return true
			}
		case "pi":
			if artifact.Kind == "pi" {
				return true
			}
		case "opencode":
			if artifact.Kind == openCodeExportArtifact && rel == id+".json" {
				return true
			}
			if artifact.Kind == "opencode" && strings.HasPrefix(rel, "session/") {
				return true
			}
		}
	}
	return false
}

func transferNativeConversationConflict(inst *Instance, existing []*Instance, tool, id string) string {
	if id == "" {
		return ""
	}
	for _, row := range existing {
		if row == nil {
			continue
		}
		var other string
		switch tool {
		case "claude":
			if claudeSessionIDsMatch(row.ClaudeSessionID, id) {
				return fmt.Sprintf("destination session %q already uses this Claude conversation", row.Title)
			}
			continue
		case "codex":
			other = row.CodexSessionID
		case "gemini":
			other = row.GeminiSessionID
		case "opencode":
			other = row.OpenCodeSessionID
		case "pi":
			other = row.PiSessionID
		}
		if other != "" && other == id {
			return fmt.Sprintf("destination session %q already uses this conversation", row.Title)
		}
	}
	home, _ := os.UserHomeDir()
	switch tool {
	case "claude":
		if findSessionFileInAllProjects(inst, id) != "" {
			return "destination already has this Claude transcript"
		}
		configDir := GetClaudeConfigDirForInstance(inst)
		if configDir == "" {
			configDir = filepath.Join(home, ".claude")
		}
		key := ConvertToClaudeDirName(inst.EffectiveWorkingDir())
		if key == "" {
			key = "-"
		}
		if _, err := os.Lstat(filepath.Join(configDir, "projects", key, id+".jsonl")); err == nil {
			return "destination already has this Claude transcript"
		}
	case "codex":
		homeDir := ExpandPath(CodexHomeDirForInstance(inst))
		if homeDir != "" {
			matches, err := exactCodexRolloutMatches(id, homeDir)
			if err != nil {
				return fmt.Sprintf("checking Codex rollouts: %v", err)
			}
			if len(matches) > 0 {
				return "destination already has this Codex rollout"
			}
		}
	case "gemini":
		if active, legacy, err := geminiTransferChatDirs(inst.ProjectPath); err == nil {
			for _, dir := range []string{active, legacy} {
				if dir == "" {
					continue
				}
				files, _ := os.ReadDir(dir)
				for _, entry := range files {
					if !entry.IsDir() && geminiTransferFilename(entry.Name(), id) {
						return "destination already has this Gemini chat"
					}
				}
			}
		}
		if findGeminiSessionInAllProjects(id) != "" {
			return "destination already has this Gemini chat"
		}
	case "opencode":
		if storageDir := openCodeStorageDir(home); storageDir != "" {
			path, err := findOpenCodeTransferSession(storageDir, id)
			if err != nil {
				return fmt.Sprintf("checking OpenCode history: %v", err)
			}
			if path != "" {
				return "destination already has this OpenCode session"
			}
		}
	}
	return ""
}

func bindImportedConversationID(inst *Instance, bundle *SessionTransferBundle, tool, id string) {
	if inst == nil || bundle == nil || bundle.Session == nil {
		return
	}
	switch tool {
	case "claude":
		inst.ClaudeSessionID = bundle.Session.ClaudeSessionID
		inst.ClaudeDetectedAt = bundle.Session.ClaudeDetectedAt
		inst.claudeSessionIDsFromDiskScan = nil
	case "codex":
		inst.CodexSessionID = bundle.Session.CodexSessionID
		inst.CodexDetectedAt = bundle.Session.CodexDetectedAt
	case "gemini":
		inst.GeminiSessionID = bundle.Session.GeminiSessionID
		inst.GeminiDetectedAt = bundle.Session.GeminiDetectedAt
	case "opencode":
		inst.OpenCodeSessionID = bundle.Session.OpenCodeSessionID
		inst.OpenCodeDetectedAt = bundle.Session.OpenCodeDetectedAt
	case "pi":
		inst.PiSessionID = id
	}
}

// PreflightSessionTransferImport validates whether this host can accept the
// described move without installing files or modifying the registry.
func PreflightSessionTransferImport(storage *Storage, preflight *SessionTransferPreflight) (*SessionTransferPreflightResult, error) {
	if storage == nil || storage.GetDB() == nil {
		return nil, fmt.Errorf("import session transfer: storage is unavailable")
	}
	if preflight == nil {
		return nil, fmt.Errorf("empty session transfer preflight")
	}
	if err := validateTransferID(preflight.TransferID); err != nil {
		return nil, err
	}
	if !validTransferSessionID(preflight.SessionID) {
		return nil, fmt.Errorf("invalid session id %q in transfer preflight", preflight.SessionID)
	}
	if err := validateTransferTitle(preflight.Title); err != nil {
		return nil, fmt.Errorf("session %q: %w", preflight.SessionID, err)
	}
	if err := validateTransferProjectPath(preflight.ProjectPath); err != nil {
		return nil, fmt.Errorf("session %q has an invalid project path", preflight.SessionID)
	}
	if containsTransferControl(preflight.GroupPath) {
		return nil, fmt.Errorf("session %q has an invalid group path", preflight.SessionID)
	}
	tool, err := localTransferTool(preflight.Tool)
	if err != nil {
		return nil, err
	}
	if err := validateTransferDestinationProject(preflight.ProjectPath); err != nil {
		return nil, err
	}
	if err := requireTransferHistory(tool, preflight.ArtifactCount); err != nil {
		return nil, err
	}

	row, err := storage.GetDB().LoadInstanceByID(preflight.SessionID)
	if err != nil {
		return nil, fmt.Errorf("check destination session %q: %w", preflight.SessionID, err)
	}
	limits := currentTransferArtifactLimits()
	result := &SessionTransferPreflightResult{
		Ready:                 true,
		MaxArtifacts:          limits.MaxArtifacts,
		MaxArtifactBytes:      limits.MaxArtifactBytes,
		MaxTotalArtifactBytes: limits.MaxTotalArtifactBytes,
	}
	if row != nil {
		existingTransferID := ReadTransferIDFromToolData(row.ToolData)
		if existingTransferID != "" && existingTransferID == preflight.TransferID {
			result.AlreadyImported = true
			result.OpenCodeExport = preflight.OpenCodeExport
			return result, nil
		}
		return nil, fmt.Errorf("destination already has a session with id %q", preflight.SessionID)
	}
	if preflight.ArtifactCount < 0 || preflight.ArtifactCount > limits.MaxArtifacts {
		return nil, fmt.Errorf("transfer has %d conversation files; destination limit is %d", preflight.ArtifactCount, limits.MaxArtifacts)
	}
	if preflight.ArtifactBytes < 0 || preflight.ArtifactBytes > limits.MaxTotalArtifactBytes {
		return nil, fmt.Errorf("transfer conversation files total %d bytes; destination limit is %d", preflight.ArtifactBytes, limits.MaxTotalArtifactBytes)
	}
	if preflight.ArtifactMaxBytes < 0 || preflight.ArtifactMaxBytes > limits.MaxArtifactBytes {
		return nil, fmt.Errorf("transfer contains a %d-byte conversation file; destination limit is %d", preflight.ArtifactMaxBytes, limits.MaxArtifactBytes)
	}
	if preflight.OpenCodeExport {
		if _, err := trustedOpenCodeTransferProject(preflight.ProjectPath); err != nil {
			return nil, err
		}
		if tool != "opencode" || !supportsOpenCodeTransfer(&Instance{Tool: tool, Command: GetToolCommand(tool)}) {
			return nil, fmt.Errorf("the destination needs OpenCode 2 to import this chat")
		}
		result.OpenCodeExport = true
	}
	return result, nil
}

// PreflightLocalSessionTransfer opens this host's profile storage and runs the
// move destination preflight.
func PreflightLocalSessionTransfer(profile string, preflight *SessionTransferPreflight) (*SessionTransferPreflightResult, error) {
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		return nil, fmt.Errorf("open destination session storage: %w", err)
	}
	defer storage.Close()
	return PreflightSessionTransferImport(storage, preflight)
}

func checkTransferPreflightStats(preflight *SessionTransferPreflight, limits *SessionTransferPreflightResult) error {
	if limits == nil {
		return fmt.Errorf("destination returned no preflight limits")
	}
	if preflight.OpenCodeExport && !limits.OpenCodeExport {
		return fmt.Errorf("destination Agent Deck does not support native OpenCode chat imports")
	}
	if preflight.ArtifactCount > limits.MaxArtifacts {
		return fmt.Errorf("transfer has %d conversation files; destination limit is %d", preflight.ArtifactCount, limits.MaxArtifacts)
	}
	if preflight.ArtifactBytes > limits.MaxTotalArtifactBytes {
		return fmt.Errorf("transfer conversation files total %d bytes; destination limit is %d", preflight.ArtifactBytes, limits.MaxTotalArtifactBytes)
	}
	if preflight.ArtifactMaxBytes > limits.MaxArtifactBytes {
		return fmt.Errorf("transfer contains a %d-byte conversation file; destination limit is %d", preflight.ArtifactMaxBytes, limits.MaxArtifactBytes)
	}
	return nil
}

// TransferArtifactLimits returns the source/destination local artifact limits.
func TransferArtifactLimits() SessionTransferPreflightResult {
	limits := currentTransferArtifactLimits()
	return SessionTransferPreflightResult{
		Ready:                 true,
		MaxArtifacts:          limits.MaxArtifacts,
		MaxArtifactBytes:      limits.MaxArtifactBytes,
		MaxTotalArtifactBytes: limits.MaxTotalArtifactBytes,
	}
}

// CheckTransferSourceLimits checks a freshly probed source against the local
// source limits and, when non-nil, the destination-approved limits before a
// source is stopped. A later growth is still checked during export/import.
func CheckTransferSourceLimits(info SessionTransferInfo, approved *SessionTransferPreflightResult) error {
	if err := requireTransferHistory(info.Tool, info.ArtifactCount); err != nil {
		return err
	}
	limits := currentTransferArtifactLimits()
	if info.ArtifactCount > limits.MaxArtifacts {
		return fmt.Errorf("transfer has %d conversation files; source limit is %d", info.ArtifactCount, limits.MaxArtifacts)
	}
	if info.ArtifactBytes > limits.MaxTotalArtifactBytes {
		return fmt.Errorf("transfer conversation files total %d bytes; source limit is %d", info.ArtifactBytes, limits.MaxTotalArtifactBytes)
	}
	if info.ArtifactMaxBytes > limits.MaxArtifactBytes {
		return fmt.Errorf("transfer contains a %d-byte conversation file; source limit is %d", info.ArtifactMaxBytes, limits.MaxArtifactBytes)
	}
	if approved != nil {
		p := &SessionTransferPreflight{
			ArtifactCount:    info.ArtifactCount,
			ArtifactBytes:    info.ArtifactBytes,
			ArtifactMaxBytes: info.ArtifactMaxBytes,
		}
		if err := checkTransferPreflightStats(p, approved); err != nil {
			return err
		}
	}
	return nil
}

// SessionTransferStatus looks up whether a specific transfer id produced the
// destination row. It is used after an ambiguous import response.
func SessionTransferStatus(storage *Storage, transferID, sessionID string) (*SessionTransferStatusResult, error) {
	if storage == nil || storage.GetDB() == nil {
		return nil, fmt.Errorf("import session transfer: storage is unavailable")
	}
	if err := validateTransferID(transferID); err != nil {
		return nil, err
	}
	if !validTransferSessionID(sessionID) {
		return nil, fmt.Errorf("invalid session id %q", sessionID)
	}
	row, err := storage.GetDB().LoadInstanceByID(sessionID)
	if err != nil {
		return nil, fmt.Errorf("load destination session %q: %w", sessionID, err)
	}
	if row == nil {
		return &SessionTransferStatusResult{Found: false}, nil
	}
	receipt := readTransferReceipt(row.ToolData)
	if receipt.ID == "" {
		return &SessionTransferStatusResult{Found: false}, nil
	}
	if receipt.ID != transferID {
		return nil, fmt.Errorf("destination session %q belongs to transfer %q, not %q", sessionID, receipt.ID, transferID)
	}
	count, err := verifyTransferManifest(storage, row.ID, row.ToolData)
	if err != nil {
		return nil, err
	}
	return &SessionTransferStatusResult{
		Found:       true,
		ID:          row.ID,
		Title:       termtext.CleanField(row.Title),
		TransferID:  receipt.ID,
		Fingerprint: receipt.Fingerprint,
		Artifacts:   count,
	}, nil
}

// ImportSessionTransferBundle installs a bundle into the local storage. It
// treats every bundle field as untrusted data: the session is rebuilt from
// this host's tool allow-list, conversation files are confined to locally
// computed roots and existing files are never overwritten, and the destination
// is never started automatically.
func ImportSessionTransferBundle(storage *Storage, bundle *SessionTransferBundle) (*SessionTransferResult, error) {
	if storage == nil || storage.GetDB() == nil {
		return nil, fmt.Errorf("import session transfer: storage is unavailable")
	}
	if err := validateSessionTransferBundle(bundle); err != nil {
		return nil, err
	}
	data, err := importTransferSessionData(bundle.Session)
	if err != nil {
		return nil, err
	}
	fingerprint, err := transferFingerprint(bundle)
	if err != nil {
		return nil, err
	}
	receipt := transferReceipt{ID: bundle.TransferID, Fingerprint: fingerprint}
	// Keep the row collision check, chat installation and row publication
	// together for concurrent imports into the resolved destination profile.
	lock, err := AcquireConfigFileLockTimeout(filepath.Join(filepath.Dir(storage.dbPath), "transfer-import"), 30*time.Second)
	if err != nil {
		return nil, fmt.Errorf("locking destination profile for transfer: %w", err)
	}
	defer lock.Release()
	if existing, err := storage.GetDB().LoadInstanceByID(data.ID); err != nil {
		return nil, fmt.Errorf("check destination session %q: %w", data.ID, err)
	} else if existing != nil {
		if recorded := readTransferReceipt(existing.ToolData); recorded.ID == receipt.ID {
			if err := checkTransferFingerprint(receipt.ID, receipt.Fingerprint, recorded.Fingerprint); err != nil {
				return nil, err
			}
			count, err := verifyTransferManifest(storage, existing.ID, existing.ToolData)
			if err != nil {
				return nil, err
			}
			if count != len(bundle.Artifacts) {
				return nil, fmt.Errorf("destination history count differs from transfer %q", receipt.ID)
			}
			warnings := sanitizeTransferWarnings(bundle.Warnings)
			warnings = append(warnings, transferNotStartedWarning(bundle.WasRunning)...)
			return &SessionTransferResult{
				Success:         true,
				ID:              existing.ID,
				Title:           termtext.CleanField(existing.Title),
				TransferID:      bundle.TransferID,
				Fingerprint:     fingerprint,
				AlreadyImported: true,
				Artifacts:       count,
				WasRunning:      bundle.WasRunning,
				Warnings:        warnings,
			}, nil
		}
		return nil, fmt.Errorf("destination already has a session with id %q", data.ID)
	}
	if err := validateTransferDestinationProject(data.ProjectPath); err != nil {
		return nil, err
	}

	storageData := &StorageData{Instances: []*InstanceData{data}}
	converted, _, err := storage.convertToInstances(storageData)
	if err != nil {
		return nil, fmt.Errorf("build session %q: %w", data.Title, err)
	}
	if len(converted) != 1 || converted[0] == nil {
		return nil, fmt.Errorf("build session %q: no instance produced", data.Title)
	}
	inst := converted[0]
	inst.TransferID = bundle.TransferID
	inst.TransferFingerprint = fingerprint
	inst.Status = StatusStopped
	inst.TmuxSocketName = GetTmuxSettings().GetSocketName()
	inst.recreateTmuxSession()

	warnings := sanitizeTransferWarnings(bundle.Warnings)
	claimedID := claimedTransferConversationID(bundle)
	existingInstances, existingGroups, err := storage.LoadWithGroups()
	if err != nil {
		return nil, fmt.Errorf("load destination sessions: %w", err)
	}
	if claimedID != "" {
		if conflict := transferNativeConversationConflict(inst, existingInstances, data.Tool, claimedID); conflict != "" {
			return nil, fmt.Errorf("refusing to overwrite existing local %s conversation %q: %s", data.Tool, claimedID, conflict)
		}
		// Bind the native id before installing so tool installers can validate
		// the transcript and native importers (OpenCode 2) receive their id.
		bindImportedConversationID(inst, bundle, data.Tool, claimedID)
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

	written, piPath, installer, err := installTransferArtifacts(inst, bundle.Artifacts)
	if err != nil {
		return nil, err
	}
	if piPath != "" {
		inst.PiSessionPath = piPath
	}
	inst.transferManifest, err = json.Marshal(transferManifest{
		Tool: inst.Tool, ProjectPath: inst.ProjectPath, ConversationID: claimedID, Files: installer.manifest,
	})
	if err != nil {
		return nil, errors.Join(err, installer.rollback())
	}
	// An insert error can be a failed post-commit read. Only undo the
	// installation when we can prove the row did not commit.
	insertErr := storage.InsertSessionAndVerify(inst, tree)
	row, loadErr := storage.GetDB().LoadInstanceByID(inst.ID)
	if loadErr != nil {
		return nil, fmt.Errorf("verify moved session %q: commit state unresolved; history retained: %w", inst.Title, errors.Join(insertErr, loadErr))
	}
	if row == nil || readTransferReceipt(row.ToolData) != receipt {
		if insertErr == nil {
			insertErr = fmt.Errorf("destination row does not have the expected receipt")
		}
		return nil, fmt.Errorf("insert moved session %q: %w", inst.Title, errors.Join(insertErr, installer.rollback()))
	}
	count, err := verifyTransferManifest(storage, row.ID, row.ToolData)
	if err != nil {
		return nil, fmt.Errorf("verify committed session %q: %w", inst.Title, err)
	}
	if count != written {
		return nil, fmt.Errorf("committed history count differs from transfer %q", receipt.ID)
	}
	warnings = append(warnings, transferNotStartedWarning(bundle.WasRunning)...)
	return &SessionTransferResult{
		Success:     true,
		ID:          inst.ID,
		Title:       inst.Title,
		TransferID:  bundle.TransferID,
		Fingerprint: fingerprint,
		Started:     false,
		WasRunning:  bundle.WasRunning,
		Artifacts:   written,
		Warnings:    warnings,
	}, nil
}
func transferNotStartedWarning(wasRunning bool) []string {
	if !wasRunning {
		return nil
	}
	return []string{"source session was running; the moved session was not started automatically — review it and start it manually"}
}

func sanitizeTransferWarnings(warnings []string) []string {
	if len(warnings) == 0 {
		return nil
	}
	limit := len(warnings)
	if limit > 20 {
		limit = 20
	}
	out := make([]string, 0, limit)
	for _, warning := range warnings[:limit] {
		cleaned := termtext.CleanField(warning)
		if cleaned != "" {
			cleaned = runewidth.Truncate(cleaned, 500, "…")
			out = append(out, cleaned)
		}
	}
	return out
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
	if name := termtext.CleanField(source.Name); name != "" {
		group.Name = name
	}
	group.Expanded = source.Expanded
}

// SessionTransferCleanupResult reports whether a move's remote source row was
// removed after the import committed. Removed is false when the source changed
// (restarted) after export and was intentionally retained.
type SessionTransferCleanupResult struct {
	Success     bool   `json:"success"`
	Removed     bool   `json:"removed"`
	AlreadyGone bool   `json:"already_gone,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// LockSessionForTransfer holds the per-instance spawn lock while a transfer
// export/cleanup reads or changes the source row.
func LockSessionForTransfer(instanceID string) (func(), error) {
	return acquireInstanceSpawnLock(instanceID)
}

const transferExportKey = "transfer_export"

type transferExportRecord struct {
	ID          string `json:"id"`
	Generation  uint64 `json:"generation"`
	WasRunning  bool   `json:"was_running,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Status      Status `json:"status"`
}

// RecordSessionTransferExport binds cleanup to an export for a move. The
// caller holds the spawn lock through the record write and the bundle export.
func RecordSessionTransferExport(storage *Storage, bundle *SessionTransferBundle, sourceStatus Status) error {
	fingerprint, err := transferFingerprint(bundle)
	if err != nil {
		return err
	}
	record := transferExportRecord{
		ID: bundle.TransferID, Generation: bundle.SourceGeneration, WasRunning: bundle.WasRunning,
		Fingerprint: fingerprint, Status: sourceStatus,
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := storage.GetDB().WriteToolDataExtra(bundle.Session.ID, transferExportKey, raw); err != nil {
		return fmt.Errorf("record source transfer %q: %w", bundle.TransferID, err)
	}
	return nil
}

// CleanupTransferredSource requires the destination-confirmed fingerprint
// to match both the recorded export and the current stopped source. It takes
// the spawn lock and records a moved marker to fence queued starts.
func CleanupTransferredSource(storage *Storage, sessionID, transferID string, sourceGeneration uint64, fingerprint string) (*SessionTransferCleanupResult, error) {
	if storage == nil || storage.GetDB() == nil {
		return nil, fmt.Errorf("cleanup session transfer: storage is unavailable")
	}
	if !validTransferSessionID(sessionID) {
		return nil, fmt.Errorf("invalid session id %q in transfer cleanup", sessionID)
	}
	if err := validateTransferID(transferID); err != nil {
		return nil, err
	}
	release, err := acquireInstanceSpawnLock(sessionID)
	if err != nil {
		return nil, fmt.Errorf("locking transferred source %q: %w", sessionID, err)
	}
	defer release()

	row, err := storage.GetDB().LoadInstanceByID(sessionID)
	if err != nil {
		return nil, fmt.Errorf("load transferred source %q: %w", sessionID, err)
	}
	if row == nil {
		return &SessionTransferCleanupResult{Success: true, Removed: true, AlreadyGone: true}, nil
	}
	var extras map[string]json.RawMessage
	var exported transferExportRecord
	if json.Unmarshal(row.ToolData, &extras) != nil ||
		json.Unmarshal(extras[transferExportKey], &exported) != nil ||
		exported.ID != transferID || exported.Generation != sourceGeneration || fingerprint == "" || exported.Fingerprint != fingerprint {
		return &SessionTransferCleanupResult{Success: true, Reason: "source has no matching transfer export; not removed"}, nil
	}
	return removeTransferSourceLocked(storage, sessionID, exported)
}

// Both directions re-read the source under the spawn lock. A transcript
// flush or metadata edit need not bump the spawn generation.
func removeTransferSourceLocked(storage *Storage, sessionID string, exported transferExportRecord) (*SessionTransferCleanupResult, error) {
	if got := spawnGenerationSnapshot(sessionID); got != exported.Generation {
		return &SessionTransferCleanupResult{Success: true, Reason: "source session changed after export; not removed"}, nil
	}
	instances, groups, err := storage.LoadWithGroups()
	if err != nil {
		return nil, fmt.Errorf("load sessions for transfer cleanup: %w", err)
	}
	inst := findTransferInstance(instances, sessionID)
	if inst == nil {
		return &SessionTransferCleanupResult{Success: true, Removed: true, AlreadyGone: true}, nil
	}
	running, err := transferSourceRunning(inst)
	if err != nil {
		return nil, err
	}
	if running {
		return &SessionTransferCleanupResult{Success: true, Reason: "source session is running; not removed"}, nil
	}
	if inst.Status != exported.Status || (exported.WasRunning && inst.Status != StatusStopped) {
		return &SessionTransferCleanupResult{Success: true, Reason: "source status changed after export; not removed"}, nil
	}
	current, err := BuildSessionTransferBundle(storage, inst, instances, groups, false, exported.ID)
	if err != nil {
		return nil, fmt.Errorf("recheck source before removal: %w", err)
	}
	fingerprint, err := transferFingerprint(current)
	if err != nil {
		return nil, err
	}
	if fingerprint != exported.Fingerprint {
		return &SessionTransferCleanupResult{Success: true, Reason: "source snapshot changed after export; not removed"}, nil
	}
	remaining := make([]*Instance, 0, len(instances))
	for _, other := range instances {
		if other != nil && other.ID != sessionID {
			remaining = append(remaining, other)
		}
	}
	groupTree := NewGroupTreeWithGroups(remaining, groups)
	if err := storage.RemoveSessionAndVerify(sessionID, remaining, groupTree); err != nil {
		return nil, fmt.Errorf("remove transferred source %q: %w", sessionID, err)
	}
	CleanupRemovedSession(storage.Profile(), sessionID)
	recordInstanceMove(sessionID)
	return &SessionTransferCleanupResult{Success: true, Removed: true}, nil
}

// transferSourceSnapshot is the source state probed before preflight; the
// move requires the same row and tmux session after taking the spawn lock.
type transferSourceSnapshot struct {
	info        SessionTransferInfo
	tmuxSession string
	tmuxSocket  string
}

func snapshotTransferSource(inst *Instance, info SessionTransferInfo) transferSourceSnapshot {
	snap := transferSourceSnapshot{info: info}
	if ts := inst.GetTmuxSession(); ts != nil {
		snap.tmuxSession = ts.TmuxName()
		snap.tmuxSocket = ts.SocketName
	} else {
		snap.tmuxSocket = inst.TmuxSocketName
	}
	return snap
}

func (s transferSourceSnapshot) same(other transferSourceSnapshot) bool {
	return s.info == other.info && s.tmuxSession == other.tmuxSession && s.tmuxSocket == other.tmuxSocket
}

// MoveLocalSessionToRemote preflights the remote destination, then stops a
// local session, exports it, imports it on the configured remote, and removes
// the local row only after the remote confirms the import.
func MoveLocalSessionToRemote(ctx context.Context, profile, remoteName, sessionID string, opts SessionTransferOptions) (_ *SessionTransferResult, moveErr error) {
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
	transferID, err := sessionTransferIDForMove(opts.TransferID)
	if err != nil {
		return nil, err
	}
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		return nil, fmt.Errorf("open session storage: %w", err)
	}
	defer storage.Close()
	instances, _, err := storage.LoadWithGroups()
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
	info, err := ProbeTransferInfo(inst, instances)
	if err != nil {
		return nil, fmt.Errorf("probe local source %q: %w", inst.Title, err)
	}
	if info.Running && info.Busy && !opts.CancelBusy {
		return nil, &TransferBusyError{Info: info}
	}
	firstSource := snapshotTransferSource(inst, info)
	preflight := &SessionTransferPreflight{
		TransferID:       transferID,
		SessionID:        inst.ID,
		Title:            inst.Title,
		ProjectPath:      inst.ProjectPath,
		GroupPath:        inst.GroupPath,
		Tool:             inst.Tool,
		ArtifactCount:    info.ArtifactCount,
		ArtifactBytes:    info.ArtifactBytes,
		ArtifactMaxBytes: info.ArtifactMaxBytes,
		OpenCodeExport:   info.OpenCodeExport,
	}
	runner := newSessionTransferRunner(remoteName, rc)
	preflightResult, err := runner.TransferPreflight(ctx, preflight)
	if err != nil {
		return nil, fmt.Errorf("remote %q cannot receive %q: %w", remoteName, inst.Title, err)
	}
	if preflightResult == nil || !preflightResult.Ready {
		return nil, fmt.Errorf("remote %q did not confirm it can receive %q", remoteName, inst.Title)
	}
	if err := checkTransferPreflightStats(preflight, preflightResult); err != nil {
		return nil, err
	}

	release, err := acquireInstanceSpawnLock(inst.ID)
	if err != nil {
		return nil, fmt.Errorf("locking source session %q: %w", inst.Title, err)
	}
	defer release()
	preGen := spawnGenerationSnapshot(inst.ID)

	// Reload the source after taking the spawn lock: another process may have
	// started or replaced its tmux session during the preflight round trip.
	instances, groups, err := storage.LoadWithGroups()
	if err != nil {
		return nil, fmt.Errorf("reload source session %q: %w", inst.Title, err)
	}
	inst = findTransferInstance(instances, sessionID)
	if inst == nil {
		return nil, fmt.Errorf("source session %q disappeared while preparing the move", sessionID)
	}
	if inst.IsSSH() {
		return nil, fmt.Errorf("cannot move SSH-wrapper session %q to remote %q; add it on that remote instead", inst.Title, remoteName)
	}
	info, err = ProbeTransferInfo(inst, instances)
	if err != nil {
		return nil, fmt.Errorf("probe local source %q: %w", inst.Title, err)
	}
	if !firstSource.same(snapshotTransferSource(inst, info)) {
		return nil, fmt.Errorf("source session %q changed while preparing the move; retry", inst.Title)
	}
	if info.Running && info.Busy && !opts.CancelBusy {
		return nil, &TransferBusyError{Info: info}
	}
	if err := CheckTransferSourceLimits(info, preflightResult); err != nil {
		return nil, err
	}
	sourceWasRunning := info.Running
	restoreOnFailure := sourceWasRunning
	if sourceWasRunning && preflightResult.AlreadyImported {
		return nil, fmt.Errorf("transfer %q already imported and its local source is running; local source retained", transferID)
	}
	if info.Running {
		defer func() {
			if moveErr != nil && restoreOnFailure {
				moveErr = restoreFailedTransferLocked(storage, inst, preGen, moveErr)
			}
		}()
		if err := StopSessionForTransfer(storage, inst, info); err != nil {
			return nil, err
		}
	}
	bundle, err := BuildSessionTransferBundle(storage, inst, instances, groups, sourceWasRunning, transferID)
	if err != nil {
		return nil, err
	}
	if err := CheckTransferSnapshot(info, bundle); err != nil {
		return nil, err
	}
	fingerprint, err := transferFingerprint(bundle)
	if err != nil {
		return nil, err
	}
	remoteResult, importErr := runner.ImportSessionTransfer(ctx, bundle)
	if importErr != nil {
		status, statusErr := runner.TransferStatus(ctx, transferID, inst.ID)
		if statusErr != nil || status == nil || (status.Found && (status.ID != inst.ID || status.TransferID != transferID)) {
			// The destination may have committed. A restart would change the
			// source generation and prevent reconciliation with this transfer.
			restoreOnFailure = false
			if statusErr == nil {
				statusErr = errors.New("remote reported a mismatched destination session")
			}
			return nil, fmt.Errorf("moving %q to remote %q has an unknown result (local source retained and stopped; retry with --transfer-id %s): import failed: %w; cannot verify destination: %v", inst.Title, remoteName, transferID, importErr, statusErr)
		}
		if !status.Found {
			return nil, fmt.Errorf("moving %q to remote %q failed (local source retained): %w", inst.Title, remoteName, importErr)
		}
		remoteResult = &SessionTransferResult{
			Success:         true,
			ID:              status.ID,
			Title:           status.Title,
			TransferID:      transferID,
			Fingerprint:     status.Fingerprint,
			AlreadyImported: true,
			Started:         false,
			WasRunning:      bundle.WasRunning,
			Artifacts:       status.Artifacts,
			Warnings:        sanitizeTransferWarnings(bundle.Warnings),
		}
		remoteResult.Warnings = append(remoteResult.Warnings, transferNotStartedWarning(bundle.WasRunning)...)
	}
	if err := verifyTransferReceipt(bundle, fingerprint, remoteResult); err != nil {
		return nil, fmt.Errorf("cannot verify move to remote %q; local source retained: %w", remoteName, err)
	}
	result := &SessionTransferResult{
		Success:         true,
		ID:              remoteResult.ID,
		Title:           remoteResult.Title,
		TransferID:      transferID,
		Fingerprint:     fingerprint,
		AlreadyImported: remoteResult.AlreadyImported,
		From:            "local",
		To:              "remote:" + remoteName,
		Started:         false,
		WasRunning:      remoteResult.WasRunning || info.Running,
		Artifacts:       remoteResult.Artifacts,
		Warnings:        sanitizeTransferWarnings(remoteResult.Warnings),
	}
	cleanup, err := removeTransferSourceLocked(storage, inst.ID, transferExportRecord{
		ID: transferID, Generation: preGen, WasRunning: sourceWasRunning, Fingerprint: fingerprint, Status: inst.Status,
	})
	if err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("moved to remote %q, but removing the local row failed: %v", remoteName, err))
		return result, nil
	}
	result.SourceRemoved = cleanup.Removed
	if !cleanup.Removed {
		result.Warnings = append(result.Warnings, fmt.Sprintf("moved to remote %q, but local %s", remoteName, cleanup.Reason))
	}
	return result, nil
}

// MoveRemoteSessionToLocal preflights the local destination and the remote
// source, stops and exports the remote session, imports it locally, and removes
// the remote source row non-force only after the local import succeeds.
func MoveRemoteSessionToLocal(ctx context.Context, profile, remoteName, sessionID string, opts SessionTransferOptions) (_ *SessionTransferResult, moveErr error) {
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
	transferID, err := sessionTransferIDForMove(opts.TransferID)
	if err != nil {
		return nil, err
	}
	runner := newSessionTransferRunner(remoteName, rc)
	info, err := runner.TransferInfo(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("inspect remote session %q on %q: %w", sessionID, remoteName, err)
	}
	if info == nil || info.ID == "" {
		return nil, fmt.Errorf("remote %q returned no session information for %q", remoteName, sessionID)
	}
	if info.ID != sessionID {
		return nil, fmt.Errorf("remote %q answered for session %q, expected %q; nothing was moved", remoteName, info.ID, sessionID)
	}
	if info.Running && info.Busy && !opts.CancelBusy {
		return nil, &TransferBusyError{Info: *info}
	}
	preflight := &SessionTransferPreflight{
		TransferID:       transferID,
		SessionID:        info.ID,
		Title:            info.Title,
		ProjectPath:      info.ProjectPath,
		GroupPath:        info.GroupPath,
		Tool:             info.Tool,
		ArtifactCount:    info.ArtifactCount,
		ArtifactBytes:    info.ArtifactBytes,
		ArtifactMaxBytes: info.ArtifactMaxBytes,
		OpenCodeExport:   info.OpenCodeExport,
	}
	preflightResult, err := PreflightLocalSessionTransfer(profile, preflight)
	if err != nil {
		return nil, fmt.Errorf("this host cannot receive %q from remote %q: %w", info.Title, remoteName, err)
	}
	if err := checkTransferPreflightStats(preflight, preflightResult); err != nil {
		return nil, fmt.Errorf("this host cannot receive %q from remote %q: %w", info.Title, remoteName, err)
	}
	restore := info.Running && !preflightResult.AlreadyImported
	defer func() {
		if moveErr != nil && restore && !errors.Is(moveErr, ErrTransferBusy) {
			moveErr = runner.restoreFailedTransfer(ctx, sessionID, transferID, moveErr)
		}
	}()
	bundle, err := runner.ExportSessionTransfer(ctx, sessionID, TransferExportOptions{
		TransferID: transferID,
		ExpectedID: sessionID,
		// Export re-probes on the remote. If the destination already imported
		// the transfer, do not stop a source that has since restarted.
		Stop:                  !preflightResult.AlreadyImported,
		CancelBusy:            opts.CancelBusy,
		MaxArtifacts:          preflightResult.MaxArtifacts,
		MaxArtifactBytes:      preflightResult.MaxArtifactBytes,
		MaxTotalArtifactBytes: preflightResult.MaxTotalArtifactBytes,
	})
	if err != nil {
		var busy *TransferBusyError
		if errors.As(err, &busy) {
			return nil, busy
		}
		return nil, fmt.Errorf("export session %q from remote %q: %w", info.Title, remoteName, err)
	}
	if bundle == nil || bundle.Session == nil {
		return nil, fmt.Errorf("remote %q returned an empty transfer bundle", remoteName)
	}
	if bundle.Session.ID != sessionID {
		return nil, fmt.Errorf("remote %q returned a bundle for session %q, expected %q; nothing imported or removed", remoteName, bundle.Session.ID, sessionID)
	}
	if bundle.TransferID != transferID {
		return nil, fmt.Errorf("remote %q returned a bundle for transfer %q, expected %q; nothing imported or removed", remoteName, bundle.TransferID, transferID)
	}
	restore = bundle.WasRunning && !preflightResult.AlreadyImported
	if err := CheckTransferSnapshot(*info, bundle); err != nil {
		return nil, err
	}
	fingerprint, err := transferFingerprint(bundle)
	if err != nil {
		return nil, err
	}
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		return nil, fmt.Errorf("open session storage: %w", err)
	}
	defer storage.Close()
	title := info.Title
	if bundle.Session.Title != "" {
		title = termtext.CleanField(bundle.Session.Title)
	}
	result, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		return nil, fmt.Errorf("moving %q from remote %q failed (source retained; transfer id %s): %w", title, remoteName, transferID, err)
	}
	if err := verifyTransferReceipt(bundle, fingerprint, result); err != nil {
		return nil, fmt.Errorf("cannot verify local import; remote source retained: %w", err)
	}
	result.From = "remote:" + remoteName
	result.To = "local"
	cleanup, cleanupErr := runner.CleanupTransferredSource(ctx, sessionID, transferID, bundle.SourceGeneration, fingerprint)
	switch {
	case cleanupErr != nil:
		result.Warnings = append(result.Warnings, fmt.Sprintf("moved to local, but cleaning up the source row on %s failed: %v", remoteName, cleanupErr))
	case cleanup == nil || !cleanup.Removed:
		reason := "source was retained"
		if cleanup != nil {
			if cleaned := termtext.CleanField(cleanup.Reason); cleaned != "" {
				reason = runewidth.Truncate(cleaned, 500, "…")
			}
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("moved to local, but the source row on %s was not removed: %s", remoteName, reason))
	default:
		result.SourceRemoved = true
	}
	return result, nil
}

func sessionTransferIDForMove(requested string) (string, error) {
	if strings.TrimSpace(requested) == "" {
		return NewSessionTransferID(), nil
	}
	if err := validateTransferID(requested); err != nil {
		return "", err
	}
	return requested, nil
}

// --- conversation artifacts ---

type transferArtifactCandidate struct {
	kind    string
	rel     string
	path    string
	size    int64
	modTime time.Time
}

func transferCandidateStats(candidates []transferArtifactCandidate) (int, int64) {
	var total int64
	for _, c := range candidates {
		total += c.size
	}
	return len(candidates), total
}

func transferCandidateMaxSize(candidates []transferArtifactCandidate) int64 {
	var maxSize int64
	for _, c := range candidates {
		if c.size > maxSize {
			maxSize = c.size
		}
	}
	return maxSize
}

func collectSessionTransferArtifactCandidates(inst *Instance, peers []*Instance) ([]transferArtifactCandidate, []string, error) {
	if inst == nil {
		return nil, nil, nil
	}
	if usesOpenCodeTransferExport(inst) {
		return nil, nil, nil
	}
	var candidates []transferArtifactCandidate
	addFile := func(kind, relPath, path string) error {
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular transfer artifact %s", path)
		}
		var modTime time.Time
		if kind == "omp" {
			if err := inspectOMPTransferTranscript(path); err != nil {
				return fmt.Errorf("inspect %s: %w", path, err)
			}
			modTime = info.ModTime().UTC()
		}
		candidates = append(candidates, transferArtifactCandidate{
			kind:    kind,
			rel:     filepath.ToSlash(relPath),
			path:    path,
			size:    info.Size(),
			modTime: modTime,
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
				if kind == "opencode" && path != dir {
					return fs.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
				return fmt.Errorf("refusing non-regular transfer artifact %s", path)
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			if kind == "claude" && !isClaudeTransferSidecar(filepath.ToSlash(rel)) {
				return nil
			}
			if kind == "opencode" && !legacyOpenCodeJSONName(rel, "prt_") {
				return nil
			}
			return addFile(kind, filepath.Join(relBase, rel), path)
		})
	}

	if IsClaudeCompatible(inst.Tool) && inst.ClaudeSessionID != "" {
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
		home := ExpandPath(CodexHomeDirForInstance(inst))
		seen := map[string]bool{}
		var paths []string
		matches, err := exactCodexRolloutMatches(inst.CodexSessionID, home)
		if err != nil {
			return nil, nil, err
		}
		paths = append(paths, matches...)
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
				return nil, nil, fmt.Errorf("Codex rollout outside the session home")
			}
			if err := addFile("codex", rel, path); err != nil {
				return nil, nil, err
			}
		}
	}
	if inst.Tool == "gemini" && inst.GeminiSessionID != "" {
		path, err := transferGeminiTranscriptPath(inst)
		if err != nil {
			return nil, nil, err
		}
		if path != "" {
			if err := addFile("gemini", filepath.Base(path), path); err != nil {
				return nil, nil, err
			}
		}
	}
	if inst.Tool == "pi" {
		artifact, err := resolveExactPiSessionArtifact(inst)
		if err != nil {
			return nil, nil, fmt.Errorf("discover Pi conversation history: %w", err)
		}
		if err := addFile("pi", filepath.Base(artifact.Path), artifact.Path); err != nil {
			return nil, nil, err
		}
	}
	if inst.Tool == "omp" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, nil, err
		}
		dir, err := transferArtifactRoot(inst, "omp", home)
		if err != nil {
			return nil, nil, err
		}
		if err := ensureNoSymlinkPath(dir); err != nil {
			return nil, nil, err
		}
		files, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			return nil, nil, err
		}
		for _, file := range files {
			if strings.HasSuffix(file.Name(), ".jsonl") {
				if err := addFile("omp", file.Name(), filepath.Join(dir, file.Name())); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	if inst.Tool == "opencode" && inst.OpenCodeSessionID != "" {
		home, _ := os.UserHomeDir()
		storageDir := openCodeStorageDir(home)
		if storageDir != "" {
			sessionPath, err := findOpenCodeTransferSession(storageDir, inst.OpenCodeSessionID)
			if err != nil {
				return nil, nil, err
			}
			if sessionPath == "" {
				return nil, nil, fmt.Errorf("OpenCode session history was not found")
			}
			rel, _ := filepath.Rel(storageDir, sessionPath)
			if err := addFile("opencode", rel, sessionPath); err != nil {
				return nil, nil, err
			}
			messageDir := filepath.Join(storageDir, "message", inst.OpenCodeSessionID)
			if err := ensureNoSymlinkPath(messageDir); err != nil {
				return nil, nil, err
			}
			entries, err := os.ReadDir(messageDir)
			if err != nil {
				return nil, nil, fmt.Errorf("discover OpenCode messages: %w", err)
			}
			for _, entry := range entries {
				if entry.IsDir() || !legacyOpenCodeJSONName(entry.Name(), "msg_") {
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

	if nativeConversationID(inst) != "" || inst.Tool == "omp" {
		if err := requireTransferHistory(inst.Tool, len(candidates)); err != nil {
			return nil, nil, err
		}
	}
	return candidates, nil, nil
}

func collectSessionTransferArtifacts(inst *Instance, peers []*Instance) ([]SessionTransferArtifact, []string, error) {
	if usesOpenCodeTransferExport(inst) {
		limit := min(maxTransferArtifactBytes, maxTransferTotalArtifactBytes)
		data, err := openCodeTransferExport(inst, limit)
		if err != nil {
			return nil, nil, err
		}
		gz, _, err := gzipTransferReader(bytes.NewReader(data), limit)
		if err != nil {
			return nil, nil, err
		}
		return []SessionTransferArtifact{{
			Kind: openCodeExportArtifact,
			Path: inst.OpenCodeSessionID + ".json",
			Gzip: gz,
		}}, nil, nil
	}
	candidates, warnings, err := collectSessionTransferArtifactCandidates(inst, peers)
	if err != nil {
		return nil, nil, err
	}
	if err := checkTransferArtifactStats(len(candidates), 0); err != nil {
		return nil, nil, err
	}
	var artifacts []SessionTransferArtifact
	var total int64
	for _, candidate := range candidates {
		if total > maxTransferTotalArtifactBytes {
			return nil, nil, fmt.Errorf("transfer conversation files exceed %d bytes", maxTransferTotalArtifactBytes)
		}
		remaining := maxTransferTotalArtifactBytes - total
		limit := maxTransferArtifactBytes
		if remaining < limit {
			limit = remaining
		}
		if candidate.size > limit {
			return nil, nil, fmt.Errorf("transfer artifact %s exceeds %d bytes", candidate.path, limit)
		}
		gz, n, err := gzipTransferFile(candidate.path, limit)
		if err != nil {
			return nil, nil, err
		}
		total += n
		artifacts = append(artifacts, SessionTransferArtifact{
			Kind:    candidate.kind,
			Path:    candidate.rel,
			ModTime: candidate.modTime,
			Gzip:    gz,
		})
	}
	return artifacts, warnings, nil
}

func checkTransferArtifactStats(count int, total int64) error {
	if count > maxTransferArtifactCount {
		return fmt.Errorf("transfer has %d conversation files; limit is %d", count, maxTransferArtifactCount)
	}
	if total > maxTransferTotalArtifactBytes {
		return fmt.Errorf("transfer conversation files exceed %d bytes", maxTransferTotalArtifactBytes)
	}
	return nil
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

func findOpenCodeTransferSession(storageDir, sessionID string) (string, error) {
	sessionRoot := filepath.Join(storageDir, "session")
	projects, err := os.ReadDir(sessionRoot)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	var found string
	for _, dir := range projects {
		if dir.IsDir() && validLegacyOpenCodeProjectID(dir.Name()) {
			path := filepath.Join(sessionRoot, dir.Name(), sessionID+".json")
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return "", err
			}
			if found != "" {
				return "", fmt.Errorf("ambiguous OpenCode session %q", sessionID)
			}
			found = path
		}
	}
	return found, nil
}

func gzipTransferFile(path string, limit int64) ([]byte, int64, error) {
	f, err := os.Open(path) // #nosec G304 -- path comes from the session's own transcript resolver
	if err != nil {
		return nil, 0, fmt.Errorf("open transfer artifact: %w", err)
	}
	defer f.Close()
	return gzipTransferReader(f, limit)
}

func gzipTransferReader(r io.Reader, limit int64) ([]byte, int64, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, 0, err
	}
	written, err := io.Copy(zw, io.LimitReader(r, limit+1))
	if err != nil {
		_ = zw.Close()
		return nil, 0, fmt.Errorf("read transfer artifact: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, 0, err
	}
	if written > limit {
		return nil, 0, fmt.Errorf("transfer artifact exceeds %d bytes", limit)
	}
	return buf.Bytes(), written, nil
}

type transferArtifactInstaller struct {
	installed   []string
	createdDirs []string
	manifest    []transferFileProof
	undoChat    func() error
}

func (w *transferArtifactInstaller) rollback() error {
	if w.undoChat != nil {
		return w.undoChat()
	}
	var firstErr error
	for i := len(w.installed) - 1; i >= 0; i-- {
		if err := os.Remove(w.installed[i]); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	for i := len(w.createdDirs) - 1; i >= 0; i-- {
		if err := os.Remove(w.createdDirs[i]); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func installTransferArtifacts(inst *Instance, artifacts []SessionTransferArtifact) (int, string, *transferArtifactInstaller, error) {
	installer := &transferArtifactInstaller{}
	if err := checkTransferArtifactStats(len(artifacts), 0); err != nil {
		return 0, "", installer, fmt.Errorf("install conversation files: %w", err)
	}
	if len(artifacts) == 1 && artifacts[0].Kind == openCodeExportArtifact {
		data, err := gunzipTransferArtifact(artifacts[0].Gzip, min(maxTransferArtifactBytes, maxTransferTotalArtifactBytes))
		if err != nil {
			return 0, "", installer, fmt.Errorf("read OpenCode chat export: %w", err)
		}
		if err := installer.importOpenCodeTransfer(inst, data); err != nil {
			return 0, "", installer, errors.Join(err, installer.rollback())
		}
		return 1, "", installer, nil
	}
	home, _ := os.UserHomeDir()
	var piPath string
	written := 0
	var total int64
	for _, artifact := range artifacts {
		root, err := transferArtifactRoot(inst, artifact.Kind, home)
		if err != nil {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("install conversation files: %w", err)
		}
		rel, err := cleanTransferRelPath(artifact.Path)
		if err != nil {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("invalid %s artifact path %q: %w", artifact.Kind, artifact.Path, err)
		}
		target := filepath.Join(root, rel)
		if err := transferPathInsideRoot(root, target); err != nil {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("install conversation files: %w", err)
		}
		if info, statErr := os.Lstat(target); statErr == nil {
			_ = installer.rollback()
			if info.Mode()&os.ModeSymlink != 0 {
				return written, piPath, installer, fmt.Errorf("install %s artifact %q: destination is a symlink", artifact.Kind, artifact.Path)
			}
			return written, piPath, installer, fmt.Errorf("install %s artifact %q: refusing to overwrite existing file", artifact.Kind, artifact.Path)
		} else if !os.IsNotExist(statErr) {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("install %s artifact %q: %w", artifact.Kind, artifact.Path, statErr)
		}
		remaining := maxTransferTotalArtifactBytes - total
		limit := maxTransferArtifactBytes
		if remaining < limit {
			limit = remaining
		}
		if remaining < 0 {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("install conversation files: transfer exceeds %d bytes", maxTransferTotalArtifactBytes)
		}
		data, err := gunzipTransferArtifact(artifact.Gzip, limit)
		if err != nil {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("read %s artifact %q: %w", artifact.Kind, artifact.Path, err)
		}
		if artifact.Kind == "gemini" && !matchesGeminiTransferChat(bytes.NewReader(data), inst.GeminiSessionID) {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("Gemini chat %q does not match the bound session", artifact.Path)
		}
		var modTime time.Time
		if artifact.Kind == "omp" {
			if err := validateOMPTransferTranscript(bytes.NewReader(data)); err != nil {
				_ = installer.rollback()
				return written, piPath, installer, fmt.Errorf("read %s artifact %q: %w", artifact.Kind, artifact.Path, err)
			}
			modTime = artifact.ModTime
		}
		total += int64(len(data))
		if err := ensureNoSymlinkPath(filepath.Dir(target)); err != nil {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("install %s artifact %q: %w", artifact.Kind, artifact.Path, err)
		}
		if err := createTransferArtifactDirs(filepath.Dir(target), installer); err != nil {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("install %s artifact %q: %w", artifact.Kind, artifact.Path, err)
		}
		if err := writeTransferArtifactNoReplace(target, data, modTime); err != nil {
			_ = installer.rollback()
			return written, piPath, installer, fmt.Errorf("install %s artifact %q: %w", artifact.Kind, artifact.Path, err)
		}
		installer.installed = append(installer.installed, target)
		proof := transferFileProof{Kind: artifact.Kind, Path: artifact.Path, Digest: transferDigest(data)}
		if err := proof.verify(inst, home); err != nil {
			return written, piPath, installer, errors.Join(err, installer.rollback())
		}
		installer.manifest = append(installer.manifest, proof)
		written++
		if artifact.Kind == "pi" {
			piPath = target
		}
	}
	return written, piPath, installer, nil
}

func createTransferArtifactDirs(dir string, installer *transferArtifactInstaller) error {
	var missing []string
	cur := dir
	for {
		_, err := os.Lstat(cur)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return err
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o700); err != nil {
			if os.IsExist(err) {
				info, statErr := os.Lstat(missing[i])
				if statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("path component is not a directory: %s", missing[i])
				}
				continue
			}
			return err
		}
		installer.createdDirs = append(installer.createdDirs, missing[i])
	}
	return nil
}

func writeTransferArtifactNoReplace(target string, data []byte, modTime time.Time) error {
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
	if err := tmp.Chmod(0o600); err != nil {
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
	if !modTime.IsZero() {
		if err := os.Chtimes(tmpName, modTime, modTime); err != nil {
			return err
		}
	}
	if err := os.Link(tmpName, target); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("refusing to overwrite existing file")
		}
		return err
	}
	if err := os.Remove(tmpName); err != nil {
		_ = os.Remove(target)
		return err
	}
	cleanup = false
	return nil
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
		dir, _, err := geminiTransferChatDirs(inst.ProjectPath)
		return dir, err
	case "pi":
		dir := filepath.Join(home, ".pi", "agent-deck", inst.ID)
		return dir, nil
	case "omp":
		return filepath.Join(home, ".omp", "agent-deck", inst.ID), nil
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
	if rel == "" || containsTransferControl(rel) || strings.ContainsRune(rel, '\\') {
		return "", fmt.Errorf("empty or invalid path")
	}
	if strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("path must be relative")
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("path escapes its transfer root")
		}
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
	if err := validateTransferID(bundle.TransferID); err != nil {
		return err
	}
	if bundle.Session == nil {
		return fmt.Errorf("session transfer bundle has no session")
	}
	if err := checkTransferArtifactStats(len(bundle.Artifacts), 0); err != nil {
		return err
	}
	s := bundle.Session
	if !validTransferSessionID(s.ID) {
		return fmt.Errorf("invalid session id %q in transfer bundle", s.ID)
	}
	if err := validateTransferTitle(s.Title); err != nil {
		return fmt.Errorf("session %q: %w", s.ID, err)
	}
	canonical, err := localTransferTool(s.Tool)
	if err != nil {
		return err
	}
	if err := validateTransferProjectPath(s.ProjectPath); err != nil {
		return fmt.Errorf("session %q has an invalid project path", s.ID)
	}
	if containsTransferControl(s.GroupPath) {
		return fmt.Errorf("session %q has an invalid group path", s.ID)
	}
	switch canonical {
	case "claude":
		if s.ClaudeSessionID != "" && !codexSessionIDPattern.MatchString(s.ClaudeSessionID) {
			return fmt.Errorf("invalid Claude session id %q in transfer bundle", s.ClaudeSessionID)
		}
	case "codex":
		if s.CodexSessionID != "" && !codexSessionIDPattern.MatchString(s.CodexSessionID) {
			return fmt.Errorf("invalid Codex session id %q in transfer bundle", s.CodexSessionID)
		}
	case "gemini":
		if s.GeminiSessionID != "" && !codexSessionIDPattern.MatchString(s.GeminiSessionID) {
			return fmt.Errorf("invalid Gemini session id %q in transfer bundle", s.GeminiSessionID)
		}
	case "opencode":
		if s.OpenCodeSessionID != "" && (!validTransferSessionID(s.OpenCodeSessionID) || !strings.HasPrefix(s.OpenCodeSessionID, "ses_") || len(s.OpenCodeSessionID) == len("ses_")) {
			return fmt.Errorf("invalid OpenCode session id %q in transfer bundle", s.OpenCodeSessionID)
		}
	case "pi":
		if bundle.PiSessionID != "" && !validTransferSessionID(bundle.PiSessionID) {
			return fmt.Errorf("invalid Pi session id %q in transfer bundle", bundle.PiSessionID)
		}
	}
	expectedKind := transferArtifactKindForTool(canonical)
	messageIDs := map[string]bool{}
	for _, artifact := range bundle.Artifacts {
		if artifact.Kind != "opencode" {
			continue
		}
		if rel, err := cleanTransferRelPath(artifact.Path); err == nil {
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) == 3 && parts[0] == "message" && parts[1] == s.OpenCodeSessionID && strings.HasSuffix(parts[2], ".json") {
				messageIDs[strings.TrimSuffix(parts[2], ".json")] = true
			}
		}
	}
	for _, artifact := range bundle.Artifacts {
		switch artifact.Kind {
		case "claude", "codex", "gemini", "pi", "omp", "opencode", openCodeExportArtifact:
		default:
			return fmt.Errorf("unsupported transfer artifact kind %q", artifact.Kind)
		}
		rel, err := cleanTransferRelPath(artifact.Path)
		if err != nil {
			return fmt.Errorf("invalid transfer artifact path %q: %w", artifact.Path, err)
		}
		if canonical == "opencode" && artifact.Kind == openCodeExportArtifact {
			if len(bundle.Artifacts) != 1 {
				return fmt.Errorf("an OpenCode chat export must be the only artifact")
			}
		} else if expectedKind == "" || artifact.Kind != expectedKind {
			return fmt.Errorf("transfer artifact kind %q is not valid for tool %q", artifact.Kind, canonical)
		}
		if err := validateTransferArtifactPath(artifact.Kind, filepath.ToSlash(rel), s, bundle.PiSessionID, messageIDs); err != nil {
			return fmt.Errorf("invalid %s transfer artifact path %q: %w", artifact.Kind, artifact.Path, err)
		}
	}
	if err := requireTransferHistory(canonical, len(bundle.Artifacts)); err != nil {
		return err
	}
	if canonical == "pi" && len(bundle.Artifacts) != 1 {
		return fmt.Errorf("Pi requires exactly one conversation transcript")
	}
	if canonical != "shell" && canonical != "omp" && !hasOwnMainTransferArtifact(bundle, canonical, claimedTransferConversationID(bundle)) {
		return fmt.Errorf("missing main %s conversation history", canonical)
	}
	return nil
}

func isClaudeTransferSidecar(rel string) bool {
	dir, name, ok := strings.Cut(rel, "/")
	if !ok || !validTransferSessionID(name) {
		return false
	}
	switch dir {
	case "subagents":
		return strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".meta.json")
	case "tool-results":
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		return strings.HasPrefix(stem, "toolu_") && len(stem) > len("toolu_") &&
			(strings.HasSuffix(name, ".txt") || strings.HasSuffix(name, ".json"))
	default:
		return false
	}
}

func validateTransferArtifactPath(kind, rel string, s *InstanceData, piID string, messageIDs map[string]bool) error {
	parts := strings.Split(rel, "/")
	switch kind {
	case "claude":
		if s.ClaudeSessionID == "" {
			return fmt.Errorf("Claude transcript has no bound session id")
		}
		if rel == s.ClaudeSessionID+".jsonl" || (parts[0] == s.ClaudeSessionID && isClaudeTransferSidecar(strings.Join(parts[1:], "/"))) {
			return nil
		}
		return fmt.Errorf("path is outside the bound Claude conversation")
	case "codex":
		if s.CodexSessionID == "" {
			return fmt.Errorf("Codex rollout has no bound session id")
		}
		if !strings.HasPrefix(rel, "sessions/") || !strings.HasSuffix(parts[len(parts)-1], "-"+s.CodexSessionID+".jsonl") {
			return fmt.Errorf("path is outside the bound Codex rollout")
		}
		return nil
	case "gemini":
		if len(parts) != 1 || !geminiTransferFilename(parts[0], s.GeminiSessionID) {
			return fmt.Errorf("path is outside the bound Gemini chat")
		}
		return nil
	case "pi":
		if piID == "" {
			return fmt.Errorf("Pi transcript has no bound session id")
		}
		fallthrough
	case "omp":
		if len(parts) != 1 || !strings.HasSuffix(parts[0], ".jsonl") {
			return fmt.Errorf("path is outside the session transcript directory")
		}
		return nil
	case openCodeExportArtifact:
		if s.OpenCodeSessionID == "" || rel != s.OpenCodeSessionID+".json" {
			return fmt.Errorf("OpenCode chat export does not match the bound session")
		}
		return nil
	case "opencode":
		if s.OpenCodeSessionID == "" {
			return fmt.Errorf("OpenCode transcript has no bound session id")
		}
		switch parts[0] {
		case "session":
			if len(parts) != 3 || !validLegacyOpenCodeProjectID(parts[1]) || parts[2] != s.OpenCodeSessionID+".json" {
				return fmt.Errorf("path is outside the bound OpenCode session")
			}
		case "message":
			if len(parts) != 3 || parts[1] != s.OpenCodeSessionID || !legacyOpenCodeJSONName(parts[2], "msg_") {
				return fmt.Errorf("path is outside the bound OpenCode messages")
			}
		case "part":
			if len(parts) != 3 || !messageIDs[parts[1]] || !legacyOpenCodeJSONName(parts[2], "prt_") {
				return fmt.Errorf("path is outside the bound OpenCode parts")
			}
		default:
			return fmt.Errorf("path is outside the OpenCode storage layout")
		}
		return nil
	default:
		return fmt.Errorf("unsupported artifact kind %q", kind)
	}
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

const transferControlOutputLimit int64 = 1 << 20

// TransferInfo asks the remote deck about one of its sessions before a move.
func (r *SSHRunner) TransferInfo(ctx context.Context, ref string) (*SessionTransferInfo, error) {
	output, err := r.runBoundedNoStdin(ctx, r.commandTimeout, transferControlOutputLimit, "session", "transfer-info", ref, "--json")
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
	info.ProjectPath = termtext.CleanField(info.ProjectPath)
	info.GroupPath = termtext.CleanField(info.GroupPath)
	info.Tool = termtext.CleanField(info.Tool)
	return &info, nil
}

// TransferPreflight asks the remote deck to validate a move's metadata before
// the source is stopped.
func (r *SSHRunner) TransferPreflight(ctx context.Context, preflight *SessionTransferPreflight) (*SessionTransferPreflightResult, error) {
	payload, err := json.Marshal(preflight)
	if err != nil {
		return nil, fmt.Errorf("encode session transfer preflight: %w", err)
	}
	output, err := r.runWithStdinForLimit(ctx, 30*time.Second, payload, 1<<20, "session", "transfer-preflight", "--json")
	if err != nil {
		return nil, r.transferCommandError(output, err)
	}
	var result SessionTransferPreflightResult
	if err := decodeTransferJSON(output, &result); err != nil {
		return nil, r.transferCommandError(output, fmt.Errorf("remote transfer-preflight: %w", err))
	}
	return &result, nil
}

// TransferStatus queries the remote deck for a transfer id's committed row.
func (r *SSHRunner) TransferStatus(ctx context.Context, transferID, sessionID string) (*SessionTransferStatusResult, error) {
	output, err := r.runBoundedNoStdin(ctx, r.commandTimeout, transferControlOutputLimit, "session", "transfer-status", transferID, sessionID, "--json")
	if err != nil {
		return nil, r.transferCommandError(output, err)
	}
	// Only an explicit false proves absence. Missing/null is not a verdict.
	var reply struct {
		SessionTransferStatusResult
		Found *bool `json:"found"`
	}
	reply.Artifacts = -1 // distinguish an omitted count from a verified empty shell
	if err := decodeTransferJSON(output, &reply); err != nil {
		return nil, r.transferCommandError(output, fmt.Errorf("remote transfer-status: %w", err))
	}
	if reply.Found == nil {
		return nil, fmt.Errorf("remote transfer-status omitted the import outcome")
	}
	result := reply.SessionTransferStatusResult
	result.Found = *reply.Found
	if result.Found {
		if err := checkRemoteID("session id", result.ID); err != nil {
			return nil, fmt.Errorf("remote transfer-status: %w", err)
		}
		if err := validateTransferID(result.TransferID); err != nil {
			return nil, fmt.Errorf("remote transfer-status: %w", err)
		}
		result.Title = termtext.CleanField(result.Title)
	}
	return &result, nil
}

// CleanupTransferredSource asks the remote to remove the exported source row
// only if it is still the same stopped source generation.
func (r *SSHRunner) CleanupTransferredSource(ctx context.Context, sessionID, transferID string, generation uint64, fingerprint string) (*SessionTransferCleanupResult, error) {
	output, err := r.runBoundedNoStdin(ctx, sessionTransferTimeout, transferControlOutputLimit,
		"session", "transfer-cleanup", sessionID, transferID, strconv.FormatUint(generation, 10), "--fingerprint", fingerprint, "--json")
	if err != nil {
		return nil, r.transferCommandError(output, err)
	}
	var result SessionTransferCleanupResult
	if err := decodeTransferJSON(output, &result); err != nil {
		return nil, r.transferCommandError(output, fmt.Errorf("remote transfer-cleanup: %w", err))
	}
	if !result.Success {
		return nil, fmt.Errorf("remote transfer-cleanup did not complete")
	}
	return &result, nil
}

// ExportSessionTransfer runs the remote's session transfer-export and decodes
// the bundle. It uses a one-shot SSH exec because the bundle can exceed the
// persistent channel's frame limit, and caps the answer size locally.
func (r *SSHRunner) ExportSessionTransfer(ctx context.Context, ref string, opts TransferExportOptions) (*SessionTransferBundle, error) {
	args := []string{"session", "transfer-export", ref, "--json"}
	if opts.ExpectedID != "" {
		args = append(args, "--expected-id", opts.ExpectedID)
	}
	if opts.TransferID != "" {
		args = append(args, "--transfer-id", opts.TransferID)
	}
	if opts.Stop {
		args = append(args, "--stop")
	}
	if opts.CancelBusy {
		args = append(args, "--cancel-busy")
	}
	if opts.MaxArtifacts > 0 {
		args = append(args, "--max-artifacts", strconv.Itoa(opts.MaxArtifacts))
	}
	if opts.MaxArtifactBytes > 0 {
		args = append(args, "--max-artifact-bytes", strconv.FormatInt(opts.MaxArtifactBytes, 10))
	}
	if opts.MaxTotalArtifactBytes > 0 {
		args = append(args, "--max-total-artifact-bytes", strconv.FormatInt(opts.MaxTotalArtifactBytes, 10))
	}
	output, err := r.runWithStdinForLimit(ctx, sessionTransferTimeout, nil, maxTransferBundleBytes, args...)
	if err != nil {
		return nil, r.transferCommandError(output, err)
	}
	if int64(len(output)) > maxTransferBundleBytes {
		return nil, fmt.Errorf("remote transfer-export answer exceeds %d bytes", maxTransferBundleBytes)
	}
	var bundle SessionTransferBundle
	if err := decodeTransferJSON(output, &bundle); err != nil {
		return nil, r.transferCommandError(output, fmt.Errorf("remote transfer-export: %w", err))
	}
	if err := validateSessionTransferBundle(&bundle); err != nil {
		return nil, fmt.Errorf("remote transfer-export: %w", err)
	}
	if opts.ExpectedID != "" && bundle.Session != nil && bundle.Session.ID != opts.ExpectedID {
		return nil, fmt.Errorf("remote transfer-export returned session %q, expected %q", bundle.Session.ID, opts.ExpectedID)
	}
	if opts.TransferID != "" && bundle.TransferID != opts.TransferID {
		return nil, fmt.Errorf("remote transfer-export returned transfer %q, expected %q", bundle.TransferID, opts.TransferID)
	}
	return &bundle, nil
}

// ImportSessionTransfer sends a bundle to the remote's session
// transfer-import over stdin.
func (r *SSHRunner) ImportSessionTransfer(ctx context.Context, bundle *SessionTransferBundle) (*SessionTransferResult, error) {
	if bundle == nil || bundle.Session == nil {
		return nil, fmt.Errorf("encode session transfer bundle: empty bundle")
	}
	payload, err := json.Marshal(bundle)
	if err != nil {
		return nil, fmt.Errorf("encode session transfer bundle: %w", err)
	}
	output, err := r.runWithStdinForLimit(ctx, sessionTransferTimeout, payload, 1<<20, "session", "transfer-import", "--json")
	if err != nil {
		return nil, r.transferCommandError(output, err)
	}
	result := SessionTransferResult{Artifacts: -1}
	if err := decodeTransferJSON(output, &result); err != nil {
		return nil, r.transferCommandError(output, fmt.Errorf("remote transfer-import: %w", err))
	}
	if !result.Success {
		return nil, fmt.Errorf("remote transfer-import did not confirm the imported session")
	}
	if err := checkRemoteID("session id", result.ID); err != nil {
		return nil, fmt.Errorf("remote transfer-import: %w", err)
	}
	if result.ID != bundle.Session.ID {
		return nil, fmt.Errorf("remote transfer-import acknowledged session %q, expected %q", result.ID, bundle.Session.ID)
	}
	if result.TransferID != bundle.TransferID {
		return nil, fmt.Errorf("remote transfer-import acknowledged transfer %q, expected %q", result.TransferID, bundle.TransferID)
	}
	result.Title = termtext.CleanField(result.Title)
	return &result, nil
}

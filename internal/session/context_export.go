package session

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
)

// ContextExportOptions bounds a read-only context export. SessionID may be
// supplied for Pi or checked against Antigravity's bound conversation.
// An empty Pi ID is resolved from the instance-scoped session header.
// A zero MaxBytes uses DefaultHandoffMaxChars (a byte budget, despite the
// historical field name).
type ContextExportOptions struct {
	SessionID string
	MaxBytes  int
	// CurrentPrompt is the user's next request accompanying a handoff. It is
	// reserved from the history budget and is never shortened.
	CurrentPrompt string
	// IncludeToolOutput opts into including command/tool output tails. It is
	// false by default because output can contain secrets.
	IncludeToolOutput bool
}

// ContextSourceIdentity is the identity that an eventual switch journal must
// retain. It is deliberately independent of the artifact path: paths can move,
// but the tool/session/account identity must not silently change.
type ContextSourceIdentity struct {
	InstanceID  string `json:"instance_id,omitempty"`
	Tool        string `json:"tool"`
	SessionID   string `json:"session_id"`
	Account     string `json:"account,omitempty"`
	ProjectPath string `json:"project_path,omitempty"`
	WorkingDir  string `json:"working_dir,omitempty"`
	Title       string `json:"title,omitempty"`
	GroupPath   string `json:"group_path,omitempty"`
}

// ContextArtifact describes the exact source bytes and the payload handed to a
// target harness. SourceSHA256 is always over the complete source artifact;
// PayloadSHA256 is over Payload and therefore makes truncation observable.
type ContextArtifact struct {
	Path          string `json:"path"`
	Format        string `json:"format"`
	SourceBytes   int64  `json:"source_bytes"`
	SourceSHA256  string `json:"source_sha256"`
	PayloadBytes  int    `json:"payload_bytes"`
	PayloadSHA256 string `json:"payload_sha256"`
	Truncated     bool   `json:"truncated"`
}

// ContextManifest is the common, serializable contract for read-only
// context exports. A native export retains the source artifact format;
// callers performing a cross-harness handoff must label it transferred rather
// than presenting it as native resume.
type ContextManifest struct {
	Version        int                     `json:"version"`
	Source         ContextSourceIdentity   `json:"source"`
	TargetTool     string                  `json:"target_tool,omitempty"`
	Artifact       ContextArtifact         `json:"artifact"`
	Continuity     string                  `json:"continuity"` // native or transferred
	Handoff        *PortableHandoffSummary `json:"handoff,omitempty"`
	LossDisclosure []string                `json:"loss_disclosure,omitempty"`
}

// ContextExport contains no destination and performs no writes. Payload is a
// bounded copy of the identified source artifact; the source remains untouched.
type ContextExport struct {
	Manifest ContextManifest `json:"manifest"`
	Payload  []byte          `json:"-"`
	// portable marks an already-projected payload produced by the dedicated
	// cross-harness adapter. It is intentionally private so native callers
	// cannot relabel a raw export without projection/preflight.
	portable bool
}

// ExportPortableContext is the cross-harness-only export adapter. Unlike the
// native ExportContext contract, it projects readable conversation turns before
// applying its budget and refuses an empty projection. It must be used before
// target creation or lifecycle work, never to replace native exports.
func ExportPortableContext(inst *Instance, opts ContextExportOptions) (*ContextExport, error) {
	return exportContext(inst, opts, true)
}

func exportContext(inst *Instance, opts ContextExportOptions, portable bool) (*ContextExport, error) {
	if inst == nil {
		return nil, fmt.Errorf("session is nil")
	}
	switch {
	case IsClaudeCompatible(inst.Tool):
		return exportClaudeContext(inst, opts.MaxBytes, portable, opts.CurrentPrompt, opts.IncludeToolOutput)
	case IsCodexCompatible(inst.Tool):
		return exportCodexContext(inst, opts.MaxBytes, portable, opts.CurrentPrompt, opts.IncludeToolOutput)
	case inst.Tool == "gemini":
		return exportGeminiContext(inst, opts.MaxBytes, opts.CurrentPrompt, opts.IncludeToolOutput)
	case CanonicalToolName(inst.Tool) == "opencode":
		return exportOpenCodeContext(inst, opts.MaxBytes, opts.CurrentPrompt, opts.IncludeToolOutput)
	case inst.Tool == "pi":
		sessionID := strings.TrimSpace(opts.SessionID)
		if sessionID == "" {
			var err error
			sessionID, err = exactPiSessionID(inst)
			if err != nil {
				return nil, err
			}
		}
		return exportPiContext(inst, sessionID, opts.MaxBytes, portable, opts.CurrentPrompt, opts.IncludeToolOutput)
	case inst.Tool == "antigravity" || inst.Tool == "agy":
		if !portable {
			return exportAntigravityContext(inst, opts.SessionID, opts.MaxBytes, false)
		}
		budget := opts.MaxBytes
		if budget <= 0 {
			budget = DefaultHandoffMaxChars
		}
		budget -= len(continuationPromptBlock(opts.CurrentPrompt))
		if budget <= 0 {
			return nil, ErrHandoffBudgetTooSmall
		}
		return exportSwitchAntigravityContext(inst, opts.SessionID, budget, true)
	default:
		return nil, fmt.Errorf("context export is unsupported for tool %q", inst.Tool)
	}
}

// ExportClaudeContext exports the transcript named by inst.ClaudeSessionID.
// Configured account directories are searched only for that exact ID; no mtime
// or newest-file fallback is permitted.
func ExportClaudeContext(inst *Instance, maxBytes int) (*ContextExport, error) {
	return exportClaudeContext(inst, maxBytes, false, "", false)
}

func exportClaudeContext(inst *Instance, maxBytes int, portable bool, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || !IsClaudeCompatible(inst.Tool) {
		return nil, fmt.Errorf("Claude context export requires a Claude session")
	}
	if err := validateExactSessionID(inst.ClaudeSessionID); err != nil {
		return nil, fmt.Errorf("invalid Claude session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	copies, err := claudeExactTranscriptCopies(inst)
	if portable {
		if live, running := runningClaudeCopies(inst, GetClaudeConfigDirForInstance(inst), inst.ClaudeSessionID, inst.EffectiveWorkingDir(), err != nil); len(running) > 0 {
			copies, err = completeClaudeHistory(running, copies)
			if err != nil {
				return nil, fmt.Errorf("%w: histories in %q and %q diverge. Reconcile them before session switch-account", errClaudeStoreMoved, live, GetClaudeConfigDirForInstance(inst))
			}
		}
	}
	if err != nil {
		return nil, err
	}
	chosen, ok := chooseNewestTranscript(copies)
	if !ok {
		return nil, fmt.Errorf("%w for %s", errNoExactContextArtifact, inst.ClaudeSessionID+".jsonl")
	}
	return exportContextArtifact(chosen.Path, ContextSourceIdentity{
		InstanceID: inst.ID, Tool: inst.Tool, SessionID: inst.ClaudeSessionID, Account: inst.Account, ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
	}, "claude-jsonl", "native", maxBytes, inst.ClaudeSessionID, portable, currentPrompt, includeToolOutput)
}

// ExportCodexContext exports the rollout named by inst.CodexSessionID. More
// than one exact-ID match is a collision and is refused rather than guessed.
func ExportCodexContext(inst *Instance, maxBytes int) (*ContextExport, error) {
	return exportCodexContext(inst, maxBytes, false, "", false)
}

func exportCodexContext(inst *Instance, maxBytes int, portable bool, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || !IsCodexCompatible(inst.Tool) {
		return nil, fmt.Errorf("Codex context export requires a Codex session")
	}
	if err := validateExactSessionID(inst.CodexSessionID); err != nil {
		return nil, fmt.Errorf("invalid Codex session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; rollout is not locally readable", inst.Title)
	}
	paths, err := exactCodexRolloutMatches(inst.CodexSessionID, inst.getCodexHomeDir())
	if err != nil {
		return nil, err
	}
	path, err := uniqueRegularArtifact(paths, "rollout for "+inst.CodexSessionID)
	if err != nil {
		return nil, err
	}
	return exportContextArtifact(path, ContextSourceIdentity{
		InstanceID: inst.ID, Tool: inst.Tool, SessionID: inst.CodexSessionID, Account: inst.Account, ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
	}, "codex-rollout-jsonl", "native", maxBytes, inst.CodexSessionID, portable, currentPrompt, includeToolOutput)
}

func exportPiContext(inst *Instance, sessionID string, maxBytes int, portable bool, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if inst == nil || inst.Tool != "pi" {
		return nil, fmt.Errorf("Pi context export requires a Pi session")
	}
	sessionID = strings.TrimSpace(sessionID)
	if err := validateExactSessionID(sessionID); err != nil {
		return nil, fmt.Errorf("invalid Pi session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	artifact, err := resolveExactPiSessionArtifact(inst)
	if err != nil {
		return nil, err
	}
	if artifact.SessionID != sessionID {
		return nil, fmt.Errorf("Pi session identity mismatch: requested %q, file contains %q", sessionID, artifact.SessionID)
	}
	path := artifact.Path
	return exportContextArtifact(path, ContextSourceIdentity{
		InstanceID: inst.ID, Tool: inst.Tool, SessionID: sessionID, Account: inst.Account, ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
	}, "pi-session-jsonl", "native", maxBytes, sessionID, portable, currentPrompt, includeToolOutput)
}

// claudeExactTranscriptCopies lists every on-disk copy of inst's exact
// conversation in its own account dir, one per project key Claude Code may
// have used for the working directory. It never searches another account.
func claudeExactTranscriptCopies(inst *Instance) ([]TranscriptCandidate, error) {
	if inst == nil {
		return nil, fmt.Errorf("Claude source instance is nil")
	}
	return claudeExactTranscriptCopiesIn(inst, inst.EffectiveWorkingDir())
}

// claudeExactTranscriptCopiesIn is claudeExactTranscriptCopies for a working
// directory other than inst's own, still in inst's own account dir and still
// keyed on inst's exact conversation id. #3326 uses it for the worktree dirs
// Claude Code's EnterWorktree moves a conversation into.
func claudeExactTranscriptCopiesIn(inst *Instance, workingDir string) ([]TranscriptCandidate, error) {
	if inst == nil {
		return nil, fmt.Errorf("Claude source instance is nil")
	}
	if err := validateExactSessionID(inst.ClaudeSessionID); err != nil {
		return nil, fmt.Errorf("invalid Claude source identity: %w", err)
	}
	dir, err := switchSourceClaudeDir(nil, inst)
	if err != nil {
		return nil, err
	}
	keys := claudeProjectKeyCandidates(workingDir)
	if len(keys) == 0 {
		return nil, fmt.Errorf("source Claude effective working directory is empty")
	}
	return claudeTranscriptCopies(dir, keys, inst.ClaudeSessionID, "source")
}

func validateExactSessionID(sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("session ID is empty")
	}
	if sessionID == "." || sessionID == ".." || strings.ContainsRune(sessionID, '/') || filepath.Base(sessionID) != sessionID || strings.ContainsRune(sessionID, '\x00') || strings.ContainsAny(sessionID, "*?[]\\") {
		return fmt.Errorf("session ID must be a single literal path component")
	}
	return nil
}

func exactCodexRolloutMatches(sessionID, home string) ([]string, error) {
	pattern := filepath.Join(ExpandPath(home), "sessions", "*", "*", "*", "rollout-*-"+sessionID+".jsonl")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("locate Codex rollout: %w", err)
	}
	return matches, nil
}

var errNoExactContextArtifact = errors.New("no exact context artifact found")

func uniqueRegularArtifact(paths []string, label string) (string, error) {
	var found []string
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", fmt.Errorf("inspect %s: %w", label, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing symlink artifact for %s: %s", label, path)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("artifact for %s is not a regular file: %s", label, path)
		}
		found = append(found, path)
	}
	if len(found) == 0 {
		return "", fmt.Errorf("%w for %s", errNoExactContextArtifact, label)
	}
	if len(found) > 1 {
		return "", fmt.Errorf("ambiguous exact context artifact for %s (%d matches)", label, len(found))
	}
	return found[0], nil
}

type piSessionArtifact struct {
	Path      string
	SessionID string
}

// resolveExactPiSessionArtifact resolves only a persisted Pi identity/path or
// one uniquely validated JSONL in this instance's private Pi directory. Pi
// v0.85+ generates timestamped filenames, so session.jsonl is legacy-only and
// must never be treated as the current filename by default.
func resolveExactPiSessionArtifact(inst *Instance) (piSessionArtifact, error) {
	if inst == nil || inst.Tool != "pi" {
		return piSessionArtifact{}, fmt.Errorf("Pi session identity requires a Pi instance")
	}
	if !validSwitchIdentity(inst.ID) {
		return piSessionArtifact{}, fmt.Errorf("Pi instance has unsafe identity %q", inst.ID)
	}
	dir, err := piInstanceSessionDir(inst.ID)
	if err != nil {
		return piSessionArtifact{}, err
	}
	persistedID, persistedPath := strings.TrimSpace(inst.PiSessionID), strings.TrimSpace(inst.PiSessionPath)
	if persistedID != "" || persistedPath != "" {
		if persistedID == "" || persistedPath == "" {
			return piSessionArtifact{}, fmt.Errorf("Pi persisted native identity/path is incomplete")
		}
		if err := validateExactSessionID(persistedID); err != nil {
			return piSessionArtifact{}, fmt.Errorf("invalid persisted Pi session identity: %w", err)
		}
		if !piPathInInstanceDir(persistedPath, dir) {
			return piSessionArtifact{}, fmt.Errorf("persisted Pi session path is outside its instance directory")
		}
		id, err := readValidatedPiSessionHeader(persistedPath, inst.EffectiveWorkingDir(), false)
		if err != nil {
			return piSessionArtifact{}, err
		}
		if id != persistedID {
			return piSessionArtifact{}, fmt.Errorf("persisted Pi session identity mismatch: expected %q, file contains %q", persistedID, id)
		}
		return piSessionArtifact{Path: persistedPath, SessionID: id}, nil
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return piSessionArtifact{}, fmt.Errorf("read Pi instance session directory: %w", err)
	}
	var candidates []piSessionArtifact
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, statErr := os.Lstat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			// Gone since ReadDir: not a candidate, and not a reason to fail.
			continue
		}
		if statErr != nil {
			return piSessionArtifact{}, fmt.Errorf("inspect Pi session artifact: %w", statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return piSessionArtifact{}, fmt.Errorf("Pi session artifact is not a regular non-symlink file: %s", path)
		}
		// A header without cwd predates Pi's timestamped session documents. Keep
		// the historical session.jsonl fixture/installation shape compatible,
		// but never apply that exception to generated filenames.
		id, headerErr := readValidatedPiSessionHeader(path, inst.EffectiveWorkingDir(), entry.Name() == "session.jsonl")
		if errors.Is(headerErr, os.ErrNotExist) {
			continue
		}
		if headerErr != nil {
			return piSessionArtifact{}, headerErr
		}
		candidates = append(candidates, piSessionArtifact{Path: path, SessionID: id})
	}
	if len(candidates) == 0 {
		return piSessionArtifact{}, fmt.Errorf("no exact Pi context artifact found for instance %q", inst.ID)
	}
	if len(candidates) > 1 {
		return piSessionArtifact{}, fmt.Errorf("ambiguous Pi context artifacts for instance %q (%d matches)", inst.ID, len(candidates))
	}
	return candidates[0], nil
}

func piInstanceSessionDir(instanceID string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("resolve Pi home: %w", err)
	}
	dir := sandboxguard.MustHome("Pi instance session dir (~/.pi/agent-deck)", filepath.Join(home, ".pi", "agent-deck", instanceID))
	if err := ensureNoSymlinkPath(dir); err != nil {
		return "", fmt.Errorf("unsafe Pi instance session directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("Pi instance session directory is not a real directory")
	}
	return dir, nil
}

func piPathInInstanceDir(path, dir string) bool {
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".jsonl" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func readValidatedPiSessionHeader(path, expectedCWD string, allowLegacyNoCWD bool) (string, error) {
	if err := ensureNoSymlinkPath(path); err != nil {
		return "", fmt.Errorf("unsafe Pi session path: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("inspect Pi session: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("Pi session is not a regular non-symlink file: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read Pi session: %w", err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	// Pi headers are small; this limit avoids treating an arbitrary giant line
	// as a valid header while retaining normal JSONL compatibility.
	scanner.Buffer(make([]byte, 1024), 64*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var header struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Cwd  string `json:"cwd"`
		}
		if err := json.Unmarshal([]byte(line), &header); err != nil || header.Type != "session" || strings.TrimSpace(header.ID) == "" {
			return "", fmt.Errorf("Pi session %s has no valid session header", path)
		}
		if err := validateExactSessionID(header.ID); err != nil {
			return "", fmt.Errorf("Pi session %s has invalid native session identity: %w", path, err)
		}
		if header.Cwd == "" {
			if !allowLegacyNoCWD {
				return "", fmt.Errorf("Pi session %s has foreign or missing working directory", path)
			}
		} else if expectedCWD == "" || filepath.Clean(header.Cwd) != filepath.Clean(expectedCWD) {
			return "", fmt.Errorf("Pi session %s has foreign or missing working directory", path)
		}
		return header.ID, nil
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read Pi session: %w", err)
	}
	return "", fmt.Errorf("Pi session %s is empty", path)
}

func exactPiSessionID(inst *Instance) (string, error) {
	artifact, err := resolveExactPiSessionArtifact(inst)
	if err != nil {
		return "", err
	}
	return artifact.SessionID, nil
}

const maxReadableContextArtifactBytes int64 = 64 << 20

// exportContextArtifact keeps the native export contract raw and exact. The
// portable path is deliberately opt-in and used only by a cross-harness launch
// plan, so metadata-only but valid native artifacts remain exportable for
// native switching and diagnostics.
func exportContextArtifact(path string, source ContextSourceIdentity, format, continuity string, maxBytes int, expectedID string, portable bool, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	if portable {
		return exportPortableArtifactWithOptions(path, source, format, continuity, maxBytes, expectedID, currentPrompt, includeToolOutput)
	}
	return exportArtifact(path, source, format, continuity, maxBytes, expectedID)
}

// exportArtifact is the native raw-artifact contract. Do not project or reject
// empty readable turns here: native account switching legitimately carries
// exact metadata-only artifacts without creating a different harness target.
func exportArtifact(path string, source ContextSourceIdentity, format, continuity string, maxBytes int, expectedID string) (*ContextExport, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read context artifact: %w", err)
	}
	if err := validateJSONLIdentity(data, expectedID); err != nil {
		return nil, fmt.Errorf("validate context artifact %s: %w", path, err)
	}
	if maxBytes <= 0 {
		maxBytes = DefaultHandoffMaxChars
	}
	payload, truncated := boundedContextPayload(data, maxBytes)
	sourceHash := sha256.Sum256(data)
	payloadHash := sha256.Sum256(payload)
	losses := []string{}
	if truncated {
		losses = append(losses, fmt.Sprintf("payload truncated to %d bytes; source remains identified by its full hash", maxBytes))
	}
	return &ContextExport{
		Manifest: ContextManifest{
			Version: 1, Source: source,
			Artifact:   ContextArtifact{Path: path, Format: format, SourceBytes: int64(len(data)), SourceSHA256: hex.EncodeToString(sourceHash[:]), PayloadBytes: len(payload), PayloadSHA256: hex.EncodeToString(payloadHash[:]), Truncated: truncated},
			Continuity: continuity, LossDisclosure: losses,
		},
		Payload: payload,
	}, nil
}

func exportPortableArtifact(path string, source ContextSourceIdentity, format, continuity string, maxBytes int, expectedID string) (*ContextExport, error) {
	return exportPortableArtifactWithOptions(path, source, format, continuity, maxBytes, expectedID, "", false)
}

func exportPortableArtifactWithOptions(path string, source ContextSourceIdentity, format, continuity string, maxBytes int, expectedID string, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	data, err := readHandoffArtifactBounded(path, maxReadableContextArtifactBytes)
	if err != nil {
		return nil, fmt.Errorf("read context artifact: %w", err)
	}
	if err := validateJSONLIdentity(data, expectedID); err != nil {
		return nil, fmt.Errorf("validate context artifact %s: %w", path, err)
	}
	items, err := extractHandoffItems(source.Tool, data)
	if err != nil {
		return nil, err
	}
	payloadText, summary, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{
		MaxBytes: maxBytes, CurrentPrompt: currentPrompt, IncludeToolOutput: includeToolOutput,
	})
	if err != nil {
		return nil, err
	}
	payload := []byte(payloadText)
	sourceHash := sha256.Sum256(data)
	payloadHash := sha256.Sum256(payload)
	return &ContextExport{
		Manifest: ContextManifest{
			Version: 1, Source: source,
			Artifact:   ContextArtifact{Path: path, Format: format, SourceBytes: int64(len(data)), SourceSHA256: hex.EncodeToString(sourceHash[:]), PayloadBytes: len(payload), PayloadSHA256: hex.EncodeToString(payloadHash[:]), Truncated: summary.Truncated},
			Continuity: continuity, Handoff: &summary, LossDisclosure: portableHandoffLossDisclosure(&summary),
		},
		Payload:  payload,
		portable: true,
	}, nil
}

// readHandoffArtifactBounded refuses symlinks and non-regular files, and
// bounds the actual read to limit+1 bytes so a provider growing a file between
// stat and read cannot exceed the allowance.
func readHandoffArtifactBounded(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing symlink artifact: %s", path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("artifact is not a regular file: %s", path)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("artifact is %d bytes, exceeding the %d-byte readable projection safety limit", info.Size(), limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("artifact exceeds the %d-byte readable projection safety limit while reading", limit)
	}
	return data, nil
}

func boundedReadableContextPayload(data []byte, maxBytes int) ([]byte, bool) {
	if len(data) <= maxBytes {
		return append([]byte(nil), data...), false
	}
	const notice = "[…earlier readable context truncated…]\n"
	if maxBytes <= len(notice) {
		return append([]byte(nil), data[len(data)-maxBytes:]...), true
	}
	keep := maxBytes - len(notice)
	start := len(data) - keep
	// Prefer a complete readable turn over a byte fragment when possible.
	if newline := bytes.IndexByte(data[start:], '\n'); newline >= 0 && start+newline+1 < len(data) {
		start += newline + 1
		if len(notice)+len(data[start:]) <= maxBytes {
			return append([]byte(notice), data[start:]...), true
		}
	}
	return append([]byte(notice), data[len(data)-keep:]...), true
}

func validateJSONLIdentity(data []byte, expectedID string) error {
	if expectedID == "" {
		return nil
	}
	lines := bytes.Split(data, []byte("\n"))
	hasFinalNewline := len(data) > 0 && data[len(data)-1] == '\n'
	for index, raw := range lines {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		var record struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionId"`
			Payload   struct {
				ID        string `json:"id"`
				SessionID string `json:"session_id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			// A writer may be interrupted while appending its final record. That
			// one unterminated line is explicitly tolerated; a malformed prefix
			// would otherwise hide later records (including a foreign identity).
			if index == len(lines)-1 && !hasFinalNewline {
				return nil
			}
			return fmt.Errorf("malformed JSONL record at line %d: %w", index+1, err)
		}
		identities := []string{record.SessionID, record.Payload.SessionID}
		// Codex response_item payload.id identifies a message, not a session.
		// Only session_meta (or the legacy untyped metadata shape) binds ID.
		if record.Type == "session_meta" || record.Type == "" {
			identities = append(identities, record.Payload.ID)
		}
		for _, got := range identities {
			if got != "" && got != expectedID {
				return fmt.Errorf("session identity mismatch: requested %q, file contains %q", expectedID, got)
			}
		}
	}
	return nil
}

func boundedContextPayload(data []byte, maxBytes int) ([]byte, bool) {
	if len(data) <= maxBytes {
		return append([]byte(nil), data...), false
	}
	start := len(data) - maxBytes
	if newline := strings.IndexByte(string(data[start:]), '\n'); newline >= 0 {
		start += newline + 1
	}
	if start >= len(data) {
		start = len(data) - maxBytes
	}
	return append([]byte(nil), data[start:]...), true
}

var errClaudeStoreMoved = errors.New("Claude account directory changed")

func runningClaudeCopies(inst *Instance, target, id, wd string, fallback bool) (string, []TranscriptCandidate) {
	if !validClaudeSessionIDForPath(id) || !inst.TranscriptIsResolvableLocally() || !nativeSwitchRunning(inst) {
		return "", nil
	}
	live := offAccountClaudeDir(inst, target)
	if live == "" && fallback {
		live = findClaudeDir(inst, "")
	}
	if !filepath.IsAbs(live) {
		return "", nil
	}
	root := claudeProjectsRoot(live)
	if root == "" {
		root = filepath.Join(live, "projects")
	}
	copies, _ := claudeTranscriptCopiesFromProjects(root, claudeProjectKeyCandidates(wd), id, "running")
	return live, copies
}

// claudeHistoryPrefix compares whole records, ignoring exactly what the
// account copy drops. Keep unknown records and unterminated lines intact.
func claudeHistoryPrefix(prefix, full string) bool {
	for _, path := range []string{prefix, full} {
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	a, err := os.Open(prefix)
	if err != nil {
		return false
	}
	defer a.Close()
	b, err := os.Open(full)
	if err != nil {
		return false
	}
	defer b.Close()
	next := func(r *bufio.Reader) ([]byte, error) {
		for {
			line, err := r.ReadBytes('\n')
			if err == io.EOF && len(line) > 0 {
				err = nil
			}
			if err != nil || !isSuppressedConversationRecord(line) {
				return line, err
			}
		}
	}
	left, right := bufio.NewReader(a), bufio.NewReader(b)
	for {
		want, err := next(left)
		if err != nil {
			return err == io.EOF
		}
		got, err := next(right)
		if err != nil || !bytes.Equal(want, got) {
			return false
		}
	}
}

func coversClaudeHistory(candidate TranscriptCandidate, copies []TranscriptCandidate) bool {
	for _, other := range copies {
		if other.SHA256 != candidate.SHA256 && !claudeHistoryPrefix(other.Path, candidate.Path) {
			return false
		}
	}
	return true
}

func completeClaudeHistory(live, configured []TranscriptCandidate) ([]TranscriptCandidate, error) {
	all := append(live, configured...)
	for _, candidate := range all {
		if coversClaudeHistory(candidate, all) {
			return []TranscriptCandidate{candidate}, nil
		}
	}
	return nil, errClaudeStoreMoved
}

// ClaudeAccountWarning checks the destination after the normal account edit.
func ClaudeAccountWarning(inst *Instance) string {
	f := inst.DisplayFieldsThreadSafe()
	target := GetClaudeConfigDirForFields(inst, f)
	wd := f.ProjectPath
	if inst.MultiRepoEnabled && inst.MultiRepoTempDir != "" {
		wd = inst.MultiRepoTempDir
	}
	live, running := runningClaudeCopies(inst, target, f.ClaudeSessionID, wd, false)
	if len(running) == 0 || sharedClaudeProjectsRoot(live, target) != "" {
		return ""
	}
	carried, _ := claudeTranscriptCopies(target, claudeProjectKeyCandidates(wd), f.ClaudeSessionID, "destination")
	for _, candidate := range carried {
		if coversClaudeHistory(candidate, running) {
			return ""
		}
	}
	return fmt.Sprintf("History may be incomplete. Stop the session. Back up both histories. Restore missing turns from %q in %q, then start the session.", live, target)
}

// MigrateClaudeAccount keeps the normal account edit, including its backup.
// Undo can replace the live file itself, so compare that backup before reporting.
func MigrateClaudeAccount(inst *Instance, src, dst string) (string, string, error) {
	var backup conversationBackup
	path, _, err := migrateConversationFromSized(inst, src, dst, &backup)
	if backup.saved != "" {
		live := offAccountClaudeDir(inst, src)
		if live != "" && (sameConfigDir(live, dst) || sharedClaudeProjectsRoot(live, dst) != "") {
			if !claudeHistoryPrefix(backup.saved, backup.destination) {
				return path, fmt.Sprintf("History may be incomplete. Stop the session. Back up both histories. The copy from %q may lack turns. Restore missing turns from %q in %q, then start the session.", src, backup.saved, dst), err
			}
		}
	}
	return path, ClaudeAccountWarning(inst), err
}

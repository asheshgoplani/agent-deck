package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// --- Gemini source ----------------------------------------------------------

func exactGeminiSessionPath(inst *Instance) (string, error) {
	if inst == nil || inst.Tool != "gemini" {
		return "", fmt.Errorf("Gemini context export requires a Gemini session")
	}
	id := strings.TrimSpace(inst.GeminiSessionID)
	if err := validateExactSessionID(id); err != nil {
		return "", fmt.Errorf("invalid Gemini session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return "", fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	geminiTmp := filepath.Join(GetGeminiConfigDir(), "tmp")
	realGeminiTmp, _ := filepath.EvalSymlinks(geminiTmp)
	short := id
	if len(short) > 8 {
		short = short[:8]
	}
	type exactMatch struct {
		path string
	}
	scan := func(pattern string) ([]exactMatch, error) {
		matches, globErr := globHandoffArtifacts(geminiTmp, pattern)
		if globErr != nil {
			return nil, globErr
		}
		sort.Strings(matches)
		var exact []exactMatch
		for _, candidate := range matches {
			info, err := os.Lstat(candidate)
			if err != nil {
				continue
			}
			if _, err := confinedHandoffPath(geminiTmp, candidate); err != nil {
				return nil, fmt.Errorf("refusing Gemini session artifact: %w", err)
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if geminiChatSessionID(realGeminiTmp, candidate) == id {
				exact = append(exact, exactMatch{path: candidate})
			}
		}
		return exact, nil
	}
	if dir := GetGeminiSessionsDir(inst.EffectiveWorkingDir()); dir != "" {
		rel, err := filepath.Rel(geminiTmp, dir)
		if err != nil {
			return "", fmt.Errorf("locate Gemini session artifact: %w", err)
		}
		local, err := scan(path.Join(filepath.ToSlash(rel), "session-*-"+short+".json"))
		if err != nil {
			return "", err
		}
		if len(local) == 1 {
			return local[0].path, nil
		}
		if len(local) > 1 {
			return "", fmt.Errorf("ambiguous exact context artifact for Gemini session %s (%d matches)", id, len(local))
		}
	}
	// A same-project filename with the right prefix may be a different
	// session; fall back to every Gemini project when no local file has the
	// full requested ID.
	global, err := scan("*/chats/session-*-" + short + ".json")
	if err != nil {
		return "", err
	}
	if len(global) == 1 {
		return global[0].path, nil
	}
	if len(global) > 1 {
		return "", fmt.Errorf("ambiguous exact context artifact for Gemini session %s (%d matches)", id, len(global))
	}
	return "", fmt.Errorf("%w for Gemini session %s", errNoExactContextArtifact, id)
}

func exportGeminiContext(inst *Instance, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	path, err := exactGeminiSessionPath(inst)
	if err != nil {
		return nil, err
	}
	data, err := readHandoffArtifactBounded(path, maxReadableContextArtifactBytes)
	if err != nil {
		return nil, fmt.Errorf("read Gemini session artifact: %w", err)
	}
	items, err := extractGeminiHandoffItems(data, inst.GeminiSessionID)
	if err != nil {
		return nil, err
	}
	payloadText, summary, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{
		MaxBytes: maxBytes, CurrentPrompt: currentPrompt, IncludeToolOutput: includeToolOutput,
	})
	if err != nil {
		return nil, err
	}
	source := ContextSourceIdentity{
		InstanceID: inst.ID, Tool: inst.Tool, SessionID: inst.GeminiSessionID, Account: inst.Account,
		ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
	}
	return newStructuredPortableExport(data, []byte(payloadText), source, path, "gemini-session-json", &summary)
}

// --- OpenCode source --------------------------------------------------------

var openCodePathIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$`)

type openCodeStorageMessage struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Time struct {
		Created int64 `json:"created"`
	} `json:"time"`
	ModelID string `json:"modelID"`
}

type openCodeStoragePart struct {
	ID     string          `json:"id"`
	Type   string          `json:"type"`
	Text   string          `json:"text"`
	Tool   string          `json:"tool"`
	CallID string          `json:"callID"`
	State  json.RawMessage `json:"state"`
}

type openCodePartState struct {
	Status string          `json:"status"`
	Input  json.RawMessage `json:"input"`
	Output json.RawMessage `json:"output"`
	Error  json.RawMessage `json:"error"`
}

func validateOpenCodePathID(kind, id string) error {
	id = strings.TrimSpace(id)
	if id == "" || id == "." || id == ".." || strings.Contains(id, "..") || !openCodePathIDRE.MatchString(id) {
		return fmt.Errorf("invalid OpenCode %s %q", kind, id)
	}
	return nil
}

// confinedHandoffPath returns target as an absolute path below root, refusing a
// symlink in any component below root. The root itself is the operator's
// configured location and may be a link.
func confinedHandoffPath(root, target string) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("artifact path escapes its storage root: %s", target)
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("resolve storage root: %w", err)
	}
	cur := rootAbs
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("invalid artifact path component: %q", part)
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing symlink artifact: %s", cur)
		}
	}
	realTarget, err := filepath.EvalSymlinks(targetAbs)
	if err != nil {
		return "", err
	}
	relReal, err := filepath.Rel(rootReal, realTarget)
	if err != nil || relReal == ".." || strings.HasPrefix(relReal, ".."+string(os.PathSeparator)) || filepath.IsAbs(relReal) {
		return "", fmt.Errorf("artifact resolves outside its storage root: %s", target)
	}
	return targetAbs, nil
}

// globHandoffArtifacts matches a slash-separated pattern below root. The root is
// taken literally, so a configured directory may contain glob characters.
func globHandoffArtifacts(root, pattern string) ([]string, error) {
	matches, err := fs.Glob(os.DirFS(root), pattern)
	if err != nil {
		return nil, err
	}
	for i, match := range matches {
		matches[i] = filepath.Join(root, filepath.FromSlash(match))
	}
	sort.Strings(matches)
	return matches, nil
}

func openCodeReadDir(root, dir string) ([]os.DirEntry, error) {
	if _, err := confinedHandoffPath(root, dir); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return entries, nil
}

func openCodeStoragePathFor(id string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	storage := openCodeStorageDir(strings.TrimSpace(home))
	if storage == "" {
		return "", fmt.Errorf("OpenCode storage path is unavailable")
	}
	return storage, nil
}

func exactOpenCodeSessionFile(inst *Instance) (string, string, error) {
	if inst == nil || CanonicalToolName(inst.Tool) != "opencode" {
		return "", "", fmt.Errorf("OpenCode context export requires an OpenCode session")
	}
	id := strings.TrimSpace(inst.OpenCodeSessionID)
	if err := validateOpenCodePathID("session ID", id); err != nil {
		return "", "", err
	}
	if !inst.TranscriptIsResolvableLocally() {
		return "", "", fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	storage, err := openCodeStoragePathFor(id)
	if err != nil {
		return "", "", err
	}
	if info, statErr := os.Lstat(storage); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("refusing symlink OpenCode storage root: %s", storage)
	}
	candidates, err := globHandoffArtifacts(storage, "session/*/"+id+".json")
	if err != nil {
		return "", "", fmt.Errorf("locate OpenCode session artifact: %w", err)
	}
	sort.Strings(candidates)
	var matches []string
	for _, candidate := range candidates {
		confined, confErr := confinedHandoffPath(storage, candidate)
		if confErr != nil {
			return "", "", confErr
		}
		info, statErr := os.Lstat(confined)
		if statErr != nil {
			return "", "", statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("refusing symlink OpenCode artifact: %s", confined)
		}
		if info.Mode().IsRegular() {
			matches = append(matches, confined)
		}
	}
	if len(matches) == 0 {
		return "", "", fmt.Errorf("%w for OpenCode session %s in legacy JSON storage", errNoExactContextArtifact, id)
	}
	if len(matches) > 1 {
		return "", "", fmt.Errorf("ambiguous exact context artifact for OpenCode session %s (%d matches)", id, len(matches))
	}
	return matches[0], storage, nil
}

func exportOpenCodeContext(inst *Instance, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	path, storage, err := exactOpenCodeSessionFile(inst)
	if err != nil {
		return nil, err
	}
	hasher := sha256.New()
	var totalBytes int64
	readSafe := func(filePath string) ([]byte, error) {
		confined, confErr := confinedHandoffPath(storage, filePath)
		if confErr != nil {
			return nil, confErr
		}
		remaining := maxReadableContextArtifactBytes - totalBytes
		data, readErr := readHandoffArtifactBounded(confined, remaining)
		if readErr != nil {
			return nil, readErr
		}
		rel, _ := filepath.Rel(storage, confined)
		_, _ = hasher.Write([]byte(filepath.ToSlash(rel) + "\x00"))
		_, _ = hasher.Write(data)
		totalBytes += int64(len(data))
		return data, nil
	}

	sessionData, err := readSafe(path)
	if err != nil {
		return nil, fmt.Errorf("read OpenCode session artifact: %w", err)
	}
	var sess struct {
		ID        string `json:"id"`
		Directory string `json:"directory"`
		Title     string `json:"title"`
	}
	if err := json.Unmarshal(sessionData, &sess); err != nil {
		return nil, fmt.Errorf("parse OpenCode session artifact: %w", err)
	}
	id := strings.TrimSpace(inst.OpenCodeSessionID)
	if sess.ID != id {
		return nil, fmt.Errorf("OpenCode session identity mismatch: requested %q, file contains %q", id, sess.ID)
	}

	messageDir := filepath.Join(storage, "message", id)
	messageEntries, err := openCodeReadDir(storage, messageDir)
	if err != nil {
		return nil, fmt.Errorf("read OpenCode message directory: %w", err)
	}
	var messageNames []string
	for _, entry := range messageEntries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			messageNames = append(messageNames, entry.Name())
		}
	}
	sort.Strings(messageNames)
	type messageWithPath struct {
		path string
		msg  openCodeStorageMessage
	}
	var messages []messageWithPath
	for _, name := range messageNames {
		stem := strings.TrimSuffix(name, ".json")
		if err := validateOpenCodePathID("message ID", stem); err != nil {
			return nil, err
		}
		filePath := filepath.Join(messageDir, name)
		data, err := readSafe(filePath)
		if err != nil {
			return nil, fmt.Errorf("read OpenCode message %s: %w", name, err)
		}
		var msg openCodeStorageMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, fmt.Errorf("parse OpenCode message %s: %w", name, err)
		}
		if msg.ID == "" {
			msg.ID = stem
		}
		if msg.ID != stem {
			return nil, fmt.Errorf("OpenCode message identity mismatch: file %q contains %q", name, msg.ID)
		}
		messages = append(messages, messageWithPath{path: filePath, msg: msg})
	}
	sort.SliceStable(messages, func(i, j int) bool {
		if messages[i].msg.Time.Created != messages[j].msg.Time.Created {
			return messages[i].msg.Time.Created < messages[j].msg.Time.Created
		}
		return messages[i].msg.ID < messages[j].msg.ID
	})

	var items []handoffItem
	for _, message := range messages {
		msg := message.msg
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		if err := validateOpenCodePathID("message ID", msg.ID); err != nil {
			return nil, err
		}
		partDir := filepath.Join(storage, "part", msg.ID)
		partEntries, err := openCodeReadDir(storage, partDir)
		if err != nil {
			return nil, fmt.Errorf("read OpenCode part directory for %s: %w", msg.ID, err)
		}
		var partNames []string
		for _, entry := range partEntries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
				partNames = append(partNames, entry.Name())
			}
		}
		sort.Strings(partNames)
		var textParts []string
		var toolItems []handoffItem
		for _, name := range partNames {
			partStem := strings.TrimSuffix(name, ".json")
			if err := validateOpenCodePathID("part ID", partStem); err != nil {
				return nil, err
			}
			data, err := readSafe(filepath.Join(partDir, name))
			if err != nil {
				return nil, fmt.Errorf("read OpenCode part %s/%s: %w", msg.ID, name, err)
			}
			var part openCodeStoragePart
			if err := json.Unmarshal(data, &part); err != nil {
				return nil, fmt.Errorf("parse OpenCode part %s/%s: %w", msg.ID, name, err)
			}
			switch strings.ToLower(strings.TrimSpace(part.Type)) {
			case "text":
				if text := strings.TrimSpace(part.Text); text != "" {
					textParts = append(textParts, text)
				}
			case "tool":
				var state openCodePartState
				_ = json.Unmarshal(part.State, &state)
				item, callID := handoffToolItemFromRaw(part.Tool, state.Input, firstNonEmptyString(part.CallID, part.ID))
				if item == nil {
					continue
				}
				if item.ID == "" {
					item.ID = part.ID
				}
				output := handoffOpenCodePartOutput(state.Output, state.Error)
				status := strings.ToLower(strings.TrimSpace(state.Status))
				if status == "completed" || status == "success" {
					status = "completed"
				}
				if status == "failed" {
					status = "error"
				}
				if status != "" {
					item.Status = status
				}
				if output != "" || status != "" {
					attachHandoffToolResult(item, output, status == "error")
				}
				if callID != "" {
					item.ID = callID
				}
				toolItems = append(toolItems, *item)
			}
		}
		if len(textParts) != 0 {
			kind := handoffUser
			if role == "assistant" {
				kind = handoffAssistant
			}
			items = append(items, handoffItem{ID: msg.ID, Kind: kind, Text: strings.Join(textParts, "\n")})
		}
		if role == "assistant" {
			items = append(items, toolItems...)
		}
	}

	payloadText, summary, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{
		MaxBytes: maxBytes, CurrentPrompt: currentPrompt, IncludeToolOutput: includeToolOutput,
	})
	if err != nil {
		return nil, err
	}
	source := ContextSourceIdentity{
		InstanceID: inst.ID, Tool: canonicalPortableSourceHarness(inst.Tool), SessionID: id, Account: inst.Account,
		ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
	}
	digest := hasher.Sum(nil)
	payload := []byte(payloadText)
	payloadHash := sha256.Sum256(payload)
	losses := portableHandoffLossDisclosure(&summary)
	return &ContextExport{
		Manifest: ContextManifest{
			Version: 1, Source: source,
			Artifact: ContextArtifact{
				Path: path, Format: "opencode-storage-json", SourceBytes: totalBytes,
				SourceSHA256: hex.EncodeToString(digest), PayloadBytes: len(payload),
				PayloadSHA256: hex.EncodeToString(payloadHash[:]), Truncated: summary.Truncated,
			},
			Continuity: "native", Handoff: &summary, LossDisclosure: losses,
		},
		Payload:  payload,
		portable: true,
	}, nil
}

func handoffOpenCodePartOutput(output, errRaw json.RawMessage) string {
	if text := handoffRawText(errRaw); text != "" {
		return text
	}
	if text := handoffRawText(output); text != "" {
		return text
	}
	var buf bytes.Buffer
	if len(output) != 0 && string(output) != "null" {
		if json.Compact(&buf, output) == nil {
			return strings.TrimSpace(buf.String())
		}
		return strings.TrimSpace(string(output))
	}
	return ""
}

func portableHandoffLossDisclosure(summary *PortableHandoffSummary) []string {
	losses := []string{"portable payload contains a prioritized, budgeted selection of readable conversation and rendered tool activity (commands, file changes, tool calls); raw native metadata, reasoning, attachments, raw tool state, and tool output are not transferred by default"}
	if summary != nil && summary.ToolOutputIncluded {
		losses = append(losses, "command/tool output was included by explicit opt-in as a redacted 2000-byte tail; common secret shapes were redacted but operators should still review output before opting in")
	}
	if summary != nil && summary.Omitted > 0 {
		losses = append(losses, fmt.Sprintf("handoff selected %d of %d items; %d omitted items remain referenced by ID in the source transcript", summary.Selected, summary.Total, summary.Omitted))
	}
	return losses
}

func newStructuredPortableExport(data, payload []byte, source ContextSourceIdentity, path, format string, summary *PortableHandoffSummary) (*ContextExport, error) {
	sourceHash := sha256.Sum256(data)
	payloadHash := sha256.Sum256(payload)
	return &ContextExport{
		Manifest: ContextManifest{
			Version: 1, Source: source,
			Artifact: ContextArtifact{
				Path: path, Format: format, SourceBytes: int64(len(data)),
				SourceSHA256: hex.EncodeToString(sourceHash[:]), PayloadBytes: len(payload),
				PayloadSHA256: hex.EncodeToString(payloadHash[:]), Truncated: summary != nil && summary.Truncated,
			},
			Continuity: "native", Handoff: summary, LossDisclosure: portableHandoffLossDisclosure(summary),
		},
		Payload:  payload,
		portable: true,
	}, nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// exportOpenCodeAnyContext reads the SQLite store used by newer OpenCode
// releases first: a migrated session leaves its legacy JSON copy behind, frozen
// at the migration. Both paths validate the exact session identity and refuse
// symlinked artifacts.
func exportOpenCodeAnyContext(inst *Instance, maxBytes int, currentPrompt string, includeToolOutput bool) (*ContextExport, error) {
	export, err := exportOpenCodeSQLiteContext(inst, maxBytes, currentPrompt, includeToolOutput)
	if err == nil || !errors.Is(err, errNoExactContextArtifact) {
		return export, err
	}
	return exportOpenCodeContext(inst, maxBytes, currentPrompt, includeToolOutput)
}

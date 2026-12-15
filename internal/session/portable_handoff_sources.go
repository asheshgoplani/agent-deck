package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	seen := make(map[string]bool)
	var candidates []string
	addGlob := func(pattern string) {
		matches, _ := filepath.Glob(pattern)
		for _, match := range matches {
			if !seen[match] {
				seen[match] = true
				candidates = append(candidates, match)
			}
		}
	}
	short := id
	if len(short) > 8 {
		short = short[:8]
	}
	if dir := GetGeminiSessionsDir(inst.EffectiveWorkingDir()); dir != "" {
		addGlob(filepath.Join(dir, "session-*-"+short+".json"))
	}
	if len(candidates) == 0 {
		addGlob(filepath.Join(GetGeminiConfigDir(), "tmp", "*", "chats", "session-*-"+short+".json"))
	}
	geminiTmp := filepath.Join(GetGeminiConfigDir(), "tmp")
	realGeminiTmp, _ := filepath.EvalSymlinks(geminiTmp)
	type exactMatch struct {
		path    string
		modTime int64
	}
	var matches []exactMatch
	for _, candidate := range candidates {
		info, err := os.Lstat(candidate)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing symlink Gemini session artifact: %s", candidate)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		headerID := geminiChatSessionID(realGeminiTmp, candidate)
		if headerID != id {
			continue
		}
		matches = append(matches, exactMatch{path: candidate, modTime: info.ModTime().UnixNano()})
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("%w for Gemini session %s", errNoExactContextArtifact, id)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].modTime != matches[j].modTime {
			return matches[i].modTime > matches[j].modTime
		}
		return matches[i].path < matches[j].path
	})
	return matches[0].path, nil
}

func exportGeminiContext(inst *Instance, maxBytes int, currentPrompt string) (*ContextExport, error) {
	path, err := exactGeminiSessionPath(inst)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect Gemini session artifact: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing unsafe Gemini session artifact: %s", path)
	}
	if info.Size() > maxReadableContextArtifactBytes {
		return nil, fmt.Errorf("Gemini session artifact is %d bytes, exceeding the %d-byte readable projection safety limit", info.Size(), maxReadableContextArtifactBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read Gemini session artifact: %w", err)
	}
	items, err := extractGeminiHandoffItems(data, inst.GeminiSessionID)
	if err != nil {
		return nil, err
	}
	payloadText, summary, readable := renderPortableHandoff(items, maxBytes, currentPrompt)
	if !readable {
		return nil, fmt.Errorf("exact context artifact has no readable user or assistant text; refusing to create a target from non-conversation or unknown records")
	}
	source := ContextSourceIdentity{
		InstanceID: inst.ID, Tool: inst.Tool, SessionID: inst.GeminiSessionID, Account: inst.Account,
		ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
	}
	export, err := newStructuredPortableExport(data, []byte(payloadText), source, path, "gemini-session-json", &summary)
	if err != nil {
		return nil, err
	}
	return export, nil
}

// --- OpenCode source --------------------------------------------------------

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

func exactOpenCodeSessionFile(inst *Instance) (string, string, error) {
	if inst == nil || CanonicalToolName(inst.Tool) != "opencode" {
		return "", "", fmt.Errorf("OpenCode context export requires an OpenCode session")
	}
	id := strings.TrimSpace(inst.OpenCodeSessionID)
	if err := validateExactSessionID(id); err != nil {
		return "", "", fmt.Errorf("invalid OpenCode session ID: %w", err)
	}
	if !inst.TranscriptIsResolvableLocally() {
		return "", "", fmt.Errorf("session %q is remote; transcript is not locally readable", inst.Title)
	}
	path := openCodeSessionFile(id)
	if path == "" {
		return "", "", fmt.Errorf("%w for OpenCode session %s", errNoExactContextArtifact, id)
	}
	storage := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	if storage == "" || storage == "." {
		return "", "", fmt.Errorf("OpenCode storage path is unavailable for %s", id)
	}
	return path, storage, nil
}

func exportOpenCodeContext(inst *Instance, maxBytes int, currentPrompt string) (*ContextExport, error) {
	path, storage, err := exactOpenCodeSessionFile(inst)
	if err != nil {
		return nil, err
	}
	hasher := sha256.New()
	var totalBytes int64
	readSafe := func(filePath string) ([]byte, error) {
		info, err := os.Lstat(filePath)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing symlink OpenCode artifact: %s", filePath)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("OpenCode artifact is not a regular file: %s", filePath)
		}
		if info.Size() > maxReadableContextArtifactBytes || totalBytes+info.Size() > maxReadableContextArtifactBytes {
			return nil, fmt.Errorf("OpenCode session tree exceeds the %d-byte readable projection safety limit", maxReadableContextArtifactBytes)
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(storage, filePath)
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
	messageEntries, _ := os.ReadDir(messageDir)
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
			msg.ID = strings.TrimSuffix(name, ".json")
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
		partDir := filepath.Join(storage, "part", msg.ID)
		partEntries, _ := os.ReadDir(partDir)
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
				if status == "" && output != "" {
					status = "completed"
				}
				if output != "" || status != "" {
					attachHandoffToolResult(item, output, status == "error")
					if item.Status == "" && status != "" {
						item.Status = status
					}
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

	payloadText, summary, readable := renderPortableHandoff(items, maxBytes, currentPrompt)
	if !readable {
		return nil, fmt.Errorf("exact context artifact has no readable user or assistant text; refusing to create a target from non-conversation or unknown records")
	}
	source := ContextSourceIdentity{
		InstanceID: inst.ID, Tool: canonicalPortableSourceHarness(inst.Tool), SessionID: id, Account: inst.Account,
		ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
	}
	digest := hasher.Sum(nil)
	payload := []byte(payloadText)
	payloadHash := sha256.Sum256(payload)
	losses := []string{"portable payload contains a prioritized, budgeted selection of readable conversation and rendered tool activity; raw native metadata, reasoning, attachments, and tool state are not transferred"}
	if summary.Omitted > 0 {
		losses = append(losses, fmt.Sprintf("handoff selected %d of %d items; %d omitted items remain referenced by ID in the source transcript", summary.Selected, summary.Total, summary.Omitted))
	}
	return &ContextExport{
		Manifest: ContextManifest{
			Version: 1, Source: source,
			Artifact: ContextArtifact{
				Path: path, Format: "opencode-storage-json", SourceBytes: totalBytes,
				SourceSHA256: hex.EncodeToString(digest), PayloadBytes: len(payload),
				PayloadSHA256: hex.EncodeToString(payloadHash[:]), Truncated: summary.Omitted > 0,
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

func newStructuredPortableExport(data, payload []byte, source ContextSourceIdentity, path, format string, summary *PortableHandoffSummary) (*ContextExport, error) {
	sourceHash := sha256.Sum256(data)
	payloadHash := sha256.Sum256(payload)
	losses := []string{"portable payload contains a prioritized, budgeted selection of readable conversation and rendered tool activity; raw native metadata, reasoning, attachments, and tool state are not transferred"}
	if summary != nil && summary.Omitted > 0 {
		losses = append(losses, fmt.Sprintf("handoff selected %d of %d items; %d omitted items remain referenced by ID in the source transcript", summary.Selected, summary.Total, summary.Omitted))
	}
	return &ContextExport{
		Manifest: ContextManifest{
			Version: 1, Source: source,
			Artifact: ContextArtifact{
				Path: path, Format: format, SourceBytes: int64(len(data)),
				SourceSHA256: hex.EncodeToString(sourceHash[:]), PayloadBytes: len(payload),
				PayloadSHA256: hex.EncodeToString(payloadHash[:]), Truncated: summary != nil && summary.Omitted > 0,
			},
			Continuity: "native", Handoff: summary, LossDisclosure: losses,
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

package session

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Gemini uses the destination's own project registry. If the workspace has
// never been opened there, Gemini migrates the old hash-based directory the
// first time it starts.
func geminiTransferChatDirs(projectPath string) (active, legacy string, err error) {
	home := geminiUserDir()
	hash := HashProjectPath(projectPath)
	if home == "" || hash == "" {
		return "", "", fmt.Errorf("resolve Gemini sessions dir for transfer")
	}
	root := filepath.Join(home, "tmp")
	legacy = filepath.Join(root, hash, "chats")
	registry := filepath.Join(home, "projects.json")
	if err := ensureNoSymlinkPath(registry); err != nil {
		return "", "", err
	}
	f, err := os.Open(registry) // #nosec G304 -- local Gemini project registry
	if os.IsNotExist(err) {
		return legacy, legacy, nil
	}
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	var data struct {
		Projects map[string]string `json:"projects"`
	}
	if err := json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(&data); err != nil {
		return "", "", fmt.Errorf("read Gemini project registry: %w", err)
	}
	slug := data.Projects[resolvedPathKey(projectPath)]
	if slug == "" {
		return legacy, legacy, nil
	}
	if strings.Trim(slug, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return "", "", fmt.Errorf("invalid Gemini project registry identifier")
	}
	return filepath.Join(root, slug, "chats"), legacy, nil
}

func geminiTransferFilename(name, id string) bool {
	if len(id) < 8 || !strings.HasPrefix(name, "session-") {
		return false
	}
	suffix := "-" + id[:8] + ".json"
	return strings.HasSuffix(name, suffix) || strings.HasSuffix(name, suffix+"l")
}

const geminiTransferIdentityBudget int64 = 1 << 20

// geminiTransferSessionID reads only the top-level sessionId field, stopping
// as soon as it is found instead of decoding the whole conversation.
func geminiTransferSessionID(r io.Reader) (string, error) {
	decoder := json.NewDecoder(r)
	tok, err := decoder.Token()
	if err != nil {
		return "", err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return "", fmt.Errorf("Gemini chat is not a JSON object")
	}
	for decoder.More() {
		keyTok, err := decoder.Token()
		if err != nil {
			return "", err
		}
		key, ok := keyTok.(string)
		if !ok {
			return "", fmt.Errorf("Gemini chat has a non-string key")
		}
		if key == "sessionId" {
			var id string
			if err := decoder.Decode(&id); err != nil {
				return "", err
			}
			return id, nil
		}
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("Gemini chat has no sessionId")
}

func matchesGeminiTransferChat(r io.Reader, id string) bool {
	// A legacy JSON file contains one conversation object; JSONL starts with
	// a metadata object followed by message records.
	got, err := geminiTransferSessionID(r)
	return err == nil && got == id
}

func transferGeminiTranscriptPath(inst *Instance) (string, error) {
	active, legacy, err := geminiTransferChatDirs(inst.ProjectPath)
	if err != nil {
		return "", err
	}
	dirs := []string{active}
	if active != legacy {
		dirs = append(dirs, legacy)
	}
	for _, dir := range dirs {
		if err := ensureNoSymlinkPath(dir); err != nil {
			return "", err
		}
		files, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		var legacyChat string
		for _, entry := range files {
			if !geminiTransferFilename(entry.Name(), inst.GeminiSessionID) {
				continue
			}
			filePath := filepath.Join(dir, entry.Name())
			if err := ensureNoSymlinkPath(filePath); err != nil {
				return "", err
			}
			if !entry.Type().IsRegular() {
				return "", fmt.Errorf("refusing non-regular transfer artifact %s", filePath)
			}
			f, err := os.Open(filePath) // #nosec G304 -- file in a local Gemini chats directory
			if err != nil {
				return "", err
			}
			info, err := f.Stat()
			if err != nil {
				_ = f.Close()
				return "", fmt.Errorf("inspect Gemini chat %q: %w", filePath, err)
			}
			if !info.Mode().IsRegular() {
				_ = f.Close()
				return "", fmt.Errorf("refusing non-regular transfer artifact %s", filePath)
			}
			budget := geminiTransferIdentityBudget
			if maxTransferArtifactBytes > 0 && maxTransferArtifactBytes < budget {
				budget = maxTransferArtifactBytes
			}
			reader := &io.LimitedReader{R: f, N: budget}
			identity, identityErr := geminiTransferSessionID(reader)
			_ = f.Close()
			if identityErr != nil {
				if info.Size() > maxTransferArtifactBytes {
					return "", fmt.Errorf("Gemini chat %q exceeds %d bytes or its identity could not be determined: %w", filePath, maxTransferArtifactBytes, identityErr)
				}
				return "", fmt.Errorf("determine Gemini chat identity for %q: %w", filePath, identityErr)
			}
			if identity != inst.GeminiSessionID {
				continue
			}
			if info.Size() > maxTransferArtifactBytes {
				return "", fmt.Errorf("Gemini chat %q exceeds %d bytes", filePath, maxTransferArtifactBytes)
			}
			if strings.HasSuffix(filePath, ".jsonl") {
				return filePath, nil
			}
			legacyChat = filePath
		}
		if legacyChat != "" {
			return legacyChat, nil
		}
	}
	return "", nil
}

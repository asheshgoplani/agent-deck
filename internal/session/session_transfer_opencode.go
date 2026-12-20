package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

const openCodeExportArtifact = "opencode-export"

func validLegacyOpenCodeProjectID(id string) bool {
	return id == "global" ||
		((len(id) == 40 || len(id) == 64) && strings.Trim(id, "0123456789abcdef") == "")
}

func legacyOpenCodeJSONName(name, prefix string) bool {
	id, ok := strings.CutSuffix(name, ".json")
	return ok && strings.HasPrefix(id, prefix) && len(id) > len(prefix) && validTransferSessionID(id)
}

func usesOpenCodeTransferExport(inst *Instance) bool {
	return inst != nil && inst.Tool == "opencode" && inst.OpenCodeSessionID != "" && supportsOpenCodeTransfer(inst)
}

func supportsOpenCodeTransfer(inst *Instance) bool {
	major, ok := probeInstalledOpenCodeMajorVersion(inst)
	return ok && major >= 2
}

func openCodeTransferTempRoot() (string, error) {
	dir, err := agentpaths.DataDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func runOpenCodeTransferCommand(inst *Instance, limit int64, args ...string) ([]byte, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("OpenCode command output limit must be positive")
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionTransferTimeout)
	defer cancel()
	root, err := openCodeTransferTempRoot()
	if err != nil {
		return nil, fmt.Errorf("locate OpenCode transfer data directory: %w", err)
	}
	dir, err := os.MkdirTemp(root, "opencode-transfer-")
	if err != nil {
		return nil, fmt.Errorf("create OpenCode transfer working directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	cmd, err := inst.openCodeCLICommand(ctx, dir, args...)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, "OPENCODE_DISABLE_PROJECT_CONFIG=1")
	stdout := &limitedBuffer{limit: limit, cancel: cancel}
	cmd.Stdout = stdout
	runErr := cmd.Run()
	if stdout.exceeded {
		return nil, fmt.Errorf("OpenCode command output exceeds %d bytes", limit)
	}
	// The launcher may include transcript data in its diagnostics. Don't send
	// child stderr to the caller, logs or the SSH transfer result.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return stdout.Bytes(), runErr
}

type openCodeChatExport struct {
	Info     map[string]json.RawMessage `json:"info"`
	Messages json.RawMessage            `json:"messages"`
}

func decodeOpenCodeChatExport(data []byte, sessionID string) (openCodeChatExport, error) {
	var chat openCodeChatExport
	var id string
	if json.Unmarshal(data, &chat) != nil ||
		json.Unmarshal(chat.Info["id"], &id) != nil ||
		len(chat.Messages) == 0 || chat.Messages[0] != '[' {
		return openCodeChatExport{}, fmt.Errorf("invalid OpenCode session export")
	}
	if id != sessionID {
		return openCodeChatExport{}, fmt.Errorf("OpenCode export does not match the bound session")
	}
	return chat, nil
}

func openCodeTransferExport(inst *Instance, limit int64) ([]byte, error) {
	id, err := normalizeToolSessionID(FieldOpenCodeSessionID, inst.OpenCodeSessionID)
	if err != nil || !strings.HasPrefix(id, "ses_") || len(id) == len("ses_") || id != inst.OpenCodeSessionID {
		return nil, fmt.Errorf("invalid OpenCode session id for transfer")
	}
	data, err := runOpenCodeTransferCommand(inst, limit, "session", "export", id)
	if err != nil {
		return nil, fmt.Errorf("export OpenCode chat %q: %w", id, err)
	}
	if _, err := decodeOpenCodeChatExport(data, id); err != nil {
		return nil, err
	}
	return data, nil
}

func trustedOpenCodeTransferProject(path string) (string, error) {
	// OpenCode's server can load config at --directory even when the CLI
	// runs from an empty directory. Only the destination's explicit trust
	// list can authorize this unattended step.
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve OpenCode transfer project: %w", err)
	}
	if real != filepath.Clean(path) {
		if err := validateTransferDestinationProject(real); err != nil {
			return "", err
		}
	}
	cfg, err := LoadUserConfig()
	if err != nil {
		return "", fmt.Errorf("read destination configuration: %w", err)
	}
	if cfg != nil {
		for _, entry := range cfg.Security.TrustedFolders {
			if root := ExpandPath(strings.TrimSpace(entry)); root != "" && folderWithin(real, resolveProbeTarget(root)) {
				return real, nil
			}
		}
	}
	return "", fmt.Errorf("OpenCode chat import requires project %q in the destination's [security] trusted_folders", path)
}

func importOpenCodeTransfer(inst *Instance, data []byte) error {
	project, err := trustedOpenCodeTransferProject(inst.ProjectPath)
	if err != nil {
		return err
	}
	id := inst.OpenCodeSessionID
	chat, err := decodeOpenCodeChatExport(data, id)
	if err != nil {
		return err
	}
	if !supportsOpenCodeTransfer(inst) {
		return fmt.Errorf("the destination needs OpenCode 2 to import this chat")
	}
	// OpenCode applies imported session permissions and requires imported
	// parents to exist. Use the destination's permissions and move the selected
	// chat independently of any parent still on the source.
	delete(chat.Info, "permissions")
	delete(chat.Info, "parentID")
	delete(chat.Info, "fork")
	root, err := openCodeTransferTempRoot()
	if err != nil {
		return fmt.Errorf("locate OpenCode transfer data directory: %w", err)
	}
	file, err := os.CreateTemp(root, "opencode-transfer-*.json")
	if err != nil {
		return fmt.Errorf("stage OpenCode chat: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }()
	encoder := json.NewEncoder(file)
	encoder.SetEscapeHTML(false)
	writeErr := encoder.Encode(chat)
	closeErr := file.Close()
	if writeErr != nil {
		return fmt.Errorf("stage OpenCode chat: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close staged OpenCode chat: %w", closeErr)
	}
	output, err := runOpenCodeTransferCommand(inst, 4096, "session", "import", file.Name(), "--directory", project)
	if err == nil && strings.TrimSpace(string(output)) == "Imported session: "+id {
		return nil
	}
	// OpenCode never overwrites an existing chat, but reports a collision on
	// stderr with exit status zero. The previous import may also have committed
	// the chat before Agent Deck recorded the row. Accept a retry only when
	// the chat already at the destination is the same one at the intended path.
	existing, exportErr := openCodeTransferExport(inst, maxTransferArtifactBytes)
	if exportErr == nil && matchesOpenCodeTransfer(existing, id, project, chat.Messages) {
		return nil
	}
	if exportErr == nil {
		return fmt.Errorf("refusing to replace existing OpenCode chat %q on the destination", id)
	}
	if err != nil {
		return fmt.Errorf("import OpenCode chat %q: %w", id, err)
	}
	return fmt.Errorf("OpenCode did not confirm import of chat %q", id)
}

func matchesOpenCodeTransfer(existing []byte, id, projectPath string, messages json.RawMessage) bool {
	chat, err := decodeOpenCodeChatExport(existing, id)
	if err != nil {
		return false
	}
	var location struct {
		Directory string `json:"directory"`
	}
	if json.Unmarshal(chat.Info["location"], &location) != nil ||
		resolvedPathKey(location.Directory) != resolvedPathKey(projectPath) {
		return false
	}
	var want, got any
	wantDecoder := json.NewDecoder(bytes.NewReader(messages))
	wantDecoder.UseNumber()
	gotDecoder := json.NewDecoder(bytes.NewReader(chat.Messages))
	gotDecoder.UseNumber()
	return wantDecoder.Decode(&want) == nil && gotDecoder.Decode(&got) == nil && reflect.DeepEqual(want, got)
}

package session

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/docker"
)

const codexTrustLevelTrusted = "trusted"

// acquireCodexConfigLock serializes mutations to a Codex config.toml.
//
// This is an alias over the shared AcquireConfigFileLock (config_file_lock.go),
// not a second implementation. It used to be a private copy of the same
// mutex-plus-flock rule; the copy is what let the MCP writers ship without any
// serialization at all, because there was no obvious shared thing to reach for.
func acquireCodexConfigLock(configPath string) (*ConfigFileLock, error) {
	return AcquireConfigFileLock(configPath)
}

// GetCodexConfigPath returns the path to Codex's user-level config.toml under codexHome.
func GetCodexConfigPath(codexHome string) string {
	return filepath.Join(codexHome, "config.toml")
}

// PreAcceptCodexTrust adds `projects[projectDir].trust_level = "trusted"` to the
// Codex config at codexConfigPath, preserving all existing top-level fields and
// project entries.
//
// Why this exists: Codex prompts "do you trust the files in this folder?" on first
// launch in a directory, blocking unattended TUI/headless session starts. The
// trust state is keyed by the literal projectDir string in ~/.codex/config.toml —
// pre-seeding the entry skips the prompt the same way accepting it in the UI would.
//
// projectDir must be the workspace root Codex will see (absolute on the host for
// normal sessions, /workspace inside sandbox containers).
func PreAcceptCodexTrust(codexConfigPath, projectDir string) error {
	if codexConfigPath == "" {
		return fmt.Errorf("codexConfigPath is empty")
	}
	projectDir = strings.TrimSpace(projectDir)
	if projectDir == "" {
		return fmt.Errorf("projectDir is empty")
	}
	if !filepath.IsAbs(projectDir) {
		abs, err := filepath.Abs(ExpandPath(projectDir))
		if err != nil {
			return fmt.Errorf("resolve absolute projectDir: %w", err)
		}
		projectDir = abs
	}

	lock, err := acquireCodexConfigLock(codexConfigPath)
	if err != nil {
		return err
	}
	defer lock.Release()

	data, err := os.ReadFile(codexConfigPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", codexConfigPath, err)
	}
	out, err := codexConfigWithTrust(data, projectDir)
	if err != nil {
		return fmt.Errorf("update %s: %w", codexConfigPath, err)
	}
	if out == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(codexConfigPath), 0o755); err != nil {
		return fmt.Errorf("mkdir parent of %s: %w", codexConfigPath, err)
	}
	if err := atomicfile.WritePrivate(codexConfigPath, out); err != nil {
		return fmt.Errorf("write %s: %w", codexConfigPath, err)
	}
	logFolderTrustGranted("codex", projectDir, "config", codexConfigPath)
	return nil
}

// codexConfigWithTrust returns the Codex config data with projectDir trusted, or
// nil when the config already has a trust level for it, trusted or not.
func codexConfigWithTrust(data []byte, projectDir string) ([]byte, error) {
	cfg := map[string]any{}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse codex config: %w", err)
	}
	projects, _ := cfg["projects"].(map[string]any)
	if projects == nil {
		projects = map[string]any{}
	}
	entry, _ := projects[projectDir].(map[string]any)
	if trust, _ := entry["trust_level"].(string); trust != "" {
		return nil, nil
	}
	if entry == nil {
		entry = map[string]any{}
	}
	entry["trust_level"] = codexTrustLevelTrusted
	projects[projectDir] = entry
	cfg["projects"] = projects

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return nil, fmt.Errorf("marshal codex config: %w", err)
	}
	return buf.Bytes(), nil
}

// ApplyMultiRepoCodexContext pre-accepts the Codex workspace-trust dialog for a
// multi-repo parent directory. Only acts when tool is Codex-compatible AND
// multiRepoEnabled is true. For sandboxed multi-repo sessions, trust for
// /workspace is seeded separately during sandbox config sync.
func ApplyMultiRepoCodexContext(tool string, multiRepoEnabled bool, parentDir string) error {
	if !IsCodexCompatible(tool) || !multiRepoEnabled {
		return nil
	}
	return PreAcceptCodexTrust(GetCodexConfigPath(getCodexHomeDir()), parentDir)
}

func (i *Instance) preAcceptCodexWorkspaceTrust() {
	if i == nil || !IsCodexCompatible(i.Tool) {
		return
	}
	if i.IsSandboxed() {
		// Sandbox trust is seeded after agent config sync in ensureSandboxContainer
		// so a host config.toml copy does not clobber the trust entry.
		return
	}
	if i.IsSSH() {
		return // Codex reads the remote host's config
	}
	projectDir := i.EffectiveWorkingDir()
	if folderTrustAllowed(i, projectDir) == "" {
		folderTrustSkipped("codex", i, projectDir)
		return
	}
	configPath := GetCodexConfigPath(i.getCodexHomeDir())
	if err := PreAcceptCodexTrust(configPath, projectDir); err != nil {
		sessionLog.Warn("codex_preaccept_trust_failed",
			slog.String("instance_id", i.ID),
			slog.String("path", projectDir),
			slog.String("config", configPath),
			slog.String("error", err.Error()))
	}
}

// PreAcceptCodexSandboxWorkspaceTrust seeds trust for the sandbox workspace in
// the host-side sandbox copy of ~/.codex/config.toml. Call after
// docker.RefreshAgentConfigs so host file sync does not overwrite the entry.
func PreAcceptCodexSandboxWorkspaceTrust(homeDir string) error {
	if homeDir == "" {
		return nil
	}
	// Containers can write to the shared folder, so its lock is not kept there.
	lockPath, err := dataPath(filepath.Join("locks", "codex-sandbox-config.toml"), "locks")
	if err != nil {
		return fmt.Errorf("locate codex sandbox lock: %w", err)
	}
	lock, err := acquireCodexConfigLock(lockPath)
	if err != nil {
		return err
	}
	defer lock.Release()

	sandboxDir := docker.SandboxDir(homeDir, ".codex")
	if err := os.MkdirAll(sandboxDir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", sandboxDir, err)
	}
	sandbox, err := os.OpenRoot(sandboxDir)
	if err != nil {
		return fmt.Errorf("open %s: %w", sandboxDir, err)
	}
	defer sandbox.Close()

	const name = "config.toml"
	configPath := filepath.Join(sandboxDir, name)
	// Only a regular file is a config. A link is replaced below, not followed.
	var data []byte
	if fi, statErr := sandbox.Lstat(name); statErr == nil && fi.Mode().IsRegular() {
		if data, err = sandbox.ReadFile(name); err != nil {
			return fmt.Errorf("read %s: %w", configPath, err)
		}
	}
	out, err := codexConfigWithTrust(data, docker.ContainerWorkDir())
	if err != nil {
		return fmt.Errorf("update %s: %w", configPath, err)
	}
	if out == nil {
		return nil
	}
	if err := replaceInRoot(sandbox, name, out); err != nil {
		return fmt.Errorf("write %s: %w", configPath, err)
	}
	logFolderTrustGranted("codex", docker.ContainerWorkDir(), "config", configPath)
	return nil
}

// replaceInRoot replaces the entry name in root with a private file holding data.
// Whatever is at name, a link included, is replaced and never written through.
func replaceInRoot(root *os.Root, name string, data []byte) error {
	tmp := "." + name + "." + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

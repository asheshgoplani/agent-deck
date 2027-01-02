package session

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
// Codex config at codexConfigPath, leaving the rest of the file as it is. It
// writes nothing when Codex already finds a trust level for projectDir, its
// project root or its main repository.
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
	out, err := codexConfigWithTrust(data, projectDir, func(cfg map[string]any) []string {
		return codexTrustParents(cfg, projectDir)
	})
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

var codexProjectsKey = regexp.MustCompile(`(?m)^\x{FEFF}?[ \t]*["']?projects["']?[ \t]*=`)

// codexInlineProjects reports whether data gives projects as an inline table,
// and not only a projects key in another table or the text of a string.
func codexInlineProjects(data []byte) bool {
	for _, loc := range codexProjectsKey.FindAllIndex(data, -1) {
		before := map[string]any{}
		if err := toml.Unmarshal(append(data[:loc[0]:loc[0]], "projects = 1"...), &before); err == nil && before["projects"] == int64(1) {
			return true
		}
	}
	return false
}

// codexConfigWithTrust returns the Codex config data with projectDir trusted, or
// nil when Codex already finds a trust level, trusted or not, for projectDir or
// one of the folders parents returns. The entry is added as text, so comments
// and layout stay; a layout the edit cannot handle is an error.
func codexConfigWithTrust(data []byte, projectDir string, parents func(cfg map[string]any) []string) ([]byte, error) {
	cfg := map[string]any{}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse codex config: %w", err)
	}
	folders := []string{projectDir}
	if parents != nil {
		folders = append(folders, parents(cfg)...)
	}
	projects, _ := cfg["projects"].(map[string]any)
	for _, folder := range folders {
		entry, _ := projects[folder].(map[string]any)
		if trust, _ := entry["trust_level"].(string); trust != "" {
			return nil, nil
		}
	}

	entry, known := projects[projectDir].(map[string]any)
	line := "trust_level = " + tomlBasicString(codexTrustLevelTrusted) + "\n"
	header := "projects." + tomlBasicString(projectDir)
	out, ok := insertAfterTableHeader(data, header, line)
	if !ok {
		out, ok = insertAfterTableHeader(data, "projects.'"+projectDir+"'", line)
	}
	if !ok {
		// TOML does not let a table header extend an inline table or dotted
		// keys, and the decoder below does not report all such cases.
		if known || codexInlineProjects(data) {
			return nil, fmt.Errorf("cannot add [%s] to this layout", header)
		}
		out = append([]byte(nil), data...)
		if len(out) > 0 {
			if out[len(out)-1] != '\n' {
				out = append(out, '\n')
			}
			out = append(out, '\n')
		}
		out = append(out, "["+header+"]\n"+line...)
	}

	// The edit must add exactly this trust level.
	if projects == nil {
		projects = map[string]any{}
		cfg["projects"] = projects
	}
	if entry == nil {
		entry = map[string]any{}
		projects[projectDir] = entry
	}
	entry["trust_level"] = codexTrustLevelTrusted
	edited := map[string]any{}
	if err := toml.Unmarshal(out, &edited); err != nil {
		return nil, fmt.Errorf("cannot add [%s] to this layout: %w", header, err)
	}
	if !reflect.DeepEqual(edited, cfg) {
		return nil, fmt.Errorf("cannot add [%s] to this layout", header)
	}
	return out, nil
}

// codexTrustParents returns the other folders whose trust level Codex applies to
// projectDir: its resolved path, the project root, and the root of the main
// repository when projectDir is in a linked worktree.
func codexTrustParents(cfg map[string]any, projectDir string) []string {
	dir := realPathOrSelf(projectDir)
	markers := []string{".git"}
	if configured, ok := cfg["project_root_markers"].([]any); ok {
		markers = nil
		for _, m := range configured {
			if marker, _ := m.(string); marker != "" {
				markers = append(markers, marker)
			}
		}
	}
	folders := []string{dir, codexProjectRoot(dir, markers)}
	if root := codexMainRepository(dir); root != "" {
		folders = append(folders, root, realPathOrSelf(root))
	}
	return folders
}

// codexProjectRoot returns the nearest folder at or above dir that holds one of
// markers, or "".
func codexProjectRoot(dir string, markers []string) string {
	for {
		for _, marker := range markers {
			path := filepath.Join(dir, marker)
			fi, err := os.Stat(path)
			if err == nil && marker == ".git" && fi.IsDir() {
				// Codex passes over a .git folder that is not a repository.
				_, err = os.Stat(filepath.Join(path, "HEAD"))
			}
			if err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// codexMainRepository returns the root of the repository dir belongs to, the
// main one when dir is in a linked worktree, or "". Like Codex it reads the
// pointer files, so the answer does not depend on git or its environment.
func codexMainRepository(dir string) string {
	root := codexProjectRoot(dir, []string{".git"})
	if root == "" {
		return ""
	}
	gitDir := codexGitDir(root)
	if gitDir == filepath.Join(root, ".git") {
		return root
	}
	if filepath.Base(filepath.Dir(gitDir)) != "worktrees" {
		return "" // a submodule, or a broken pointer
	}
	// A copied or moved worktree still points to a git dir that is not its own.
	registered, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return ""
	}
	checkout := filepath.Dir(strings.TrimSpace(string(registered)))
	if !filepath.IsAbs(checkout) {
		checkout = filepath.Join(gitDir, checkout)
	}
	if !sameExistingFile(checkout, root) {
		return ""
	}
	commonDir := filepath.Dir(filepath.Dir(gitDir))
	main := filepath.Dir(commonDir)
	// The folder above the common dir is the repository only if its .git is it.
	if !sameExistingFile(codexGitDir(main), commonDir) {
		return ""
	}
	return main
}

func sameExistingFile(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

// codexGitDir returns the git dir of the checkout at root: its .git folder, or
// the one its .git file points to. "" when there is none.
func codexGitDir(root string) string {
	path := filepath.Join(root, ".git")
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if fi.IsDir() {
		return path
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	target = strings.TrimSpace(target)
	if !ok || target == "" {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	return filepath.Clean(target)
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
	out, err := codexConfigWithTrust(data, docker.ContainerWorkDir(), nil)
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

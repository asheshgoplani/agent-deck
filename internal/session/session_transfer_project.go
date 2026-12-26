package session

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

func validateTransferDestinationProject(path string) error {
	if ExpandPath(path) != path {
		return fmt.Errorf("project path %q is rewritten by the destination", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("project path %q does not exist on this host: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("project path %q is not a directory on this host", path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home for transfer: %w", err)
	}

	// Do not let one import write artifacts into another import's project.
	// Keep this independent of recall's enabled harnesses and folder trust.
	roots := append(transcriptRoots(),
		filepath.Join(home, ".codex"), ExpandPath(os.Getenv("CODEX_HOME")),
		filepath.Join(home, ".gemini"), geminiUserDir(),
		filepath.Join(home, ".pi"), filepath.Join(home, ".omp"),
		filepath.Dir(openCodeStorageDir(home)),
	)
	cfg, err := LoadUserConfig()
	if err != nil {
		return fmt.Errorf("read destination configuration: %w", err)
	}
	if cfg != nil {
		roots = append(roots, ExpandPath(cfg.Codex.ConfigDir), ExpandPath(codexHomeFromCommand(cfg.Codex.Command)))
		for profile := range cfg.Profiles {
			roots = append(roots, ExpandPath(cfg.GetProfileCodexConfigDir(profile)))
		}
	}
	for _, resolve := range []func() (string, error){GetAgentDeckDir, agentpaths.DataDir, agentpaths.LegacyDir, agentpaths.ConfigDir} {
		if root, err := resolve(); err == nil {
			roots = append(roots, root)
		}
	}
	foldCase := runtime.GOOS == "darwin"
	for _, root := range roots {
		if folderWithinWithCase(path, root, foldCase) {
			return fmt.Errorf("project path %q is inside a destination data directory", path)
		}
	}
	// Also cover alternate Claude homes under HOME even if their account is
	// not currently configured. Check both spellings for symlink aliases.
	for _, pair := range [][2]string{{home, filepath.Clean(path)}, {resolveProbeTarget(home), resolveProbeTarget(path)}} {
		rel, err := folderRelativePath(pair[0], pair[1], foldCase)
		if err != nil {
			continue
		}
		first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		if first == ".claude" || strings.HasPrefix(first, ".claude-") {
			return fmt.Errorf("project path %q is inside a destination data directory", path)
		}
		if strings.HasPrefix(first, ".claude") {
			dir := pair[1]
			for range strings.Count(rel, string(filepath.Separator)) {
				dir = filepath.Dir(dir)
			}
			for _, entry := range []string{"settings.json", "projects", ".credentials.json"} {
				if _, err := os.Lstat(filepath.Join(dir, entry)); !os.IsNotExist(err) {
					return fmt.Errorf("project path %q is inside a destination data directory", path)
				}
			}
		}
	}
	return nil
}

package git

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"time"
)

// Moved from internal/git/git.go.
//
// IsBareRepoWorktree returns true if dir is a linked worktree whose shared
// git-common-dir is itself a bare repository — covers both the nested ".bare/"
// pattern from issue #715 and the bare-at-root layout. In either case
// there is no "main" worktree; every linked worktree is equal.
func IsBareRepoWorktree(dir string) bool {
	commonDir, err := gitCommonDirAbs(dir)
	if err != nil {
		return false
	}
	return IsBareRepo(commonDir)
}

// Moved from internal/git/scriptconsent.go.
//
// TrustScript pre-approves the script at scriptPath for repoDir+kind,
// recording its current identity. Returns the sha256.
func TrustScript(repoDir, kind, scriptPath string) (sha256Hex string, err error) {
	info, err := os.Stat(scriptPath)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", scriptPath, err)
	}
	id, err := inspectWorktreeScript(kind, repoDir, scriptPath, info.Mode())
	if err != nil {
		return "", err
	}
	if err := TrustWorktreeScript(id); err != nil {
		return "", err
	}
	return id.SHA256, nil
}

// Moved from internal/git/scriptconsent.go.
//
// hashScriptFile returns the hex-encoded SHA-256 of a script's content.
func hashScriptFile(path string) (string, error) {
	data, _, err := readScriptFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// Moved from internal/git/setup.go.
//
// RunWorktreeSetupScript executes the setup script with AGENT_DECK_REPO_ROOT
// and AGENT_DECK_WORKTREE_PATH environment variables set. Working directory
// is set to worktreePath. Output is streamed to the provided writers.
//
// Dispatch (#773):
//   - If scriptPath has the user-executable bit set, the script is invoked
//     directly so the kernel honors its shebang line (e.g. #!/usr/bin/env bash,
//     #!/usr/bin/env python3). This lets users write the setup script in any
//     language they like.
//   - Otherwise (legacy 0644 setups predating #773), fall back to `sh -e
//     <path>` so existing repos keep working without a chmod.
//
// Timeout semantics (post-#727 follow-up):
//   - timeout > 0  → bounded by context.WithTimeout
//   - timeout <= 0 → unlimited (context.Background, no deadline)
//
// The session layer resolves the legacy 60s default before calling here;
// callers that want bounded runs must pass a positive duration explicitly.
func RunWorktreeSetupScript(scriptPath string, scriptMode os.FileMode, repoDir, worktreePath string, stdout, stderr io.Writer, timeout time.Duration) error {
	return runWorktreeScript("setup", scriptPath, scriptMode, repoDir, worktreePath, stdout, stderr, timeout)
}

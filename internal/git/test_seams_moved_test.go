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

// Moved from internal/git/setup.go.
//
// CreateWorktreeWithSetup creates a worktree and runs the setup script if present.
// Setup script failure is non-fatal: the worktree is still valid.
// Output is streamed to the provided writers. A non-positive setupTimeout
// means "no deadline" — see runWorktreeScript for the full semantic.
//
// User-visible progress (#768): the start preamble, an explicit completion
// line on success, and an explicit failure line on error are written to
// stderr so callers can show the user what happened (the CLI streams them
// directly; the TUI logs the captured buffer and shows its last lines in the
// failure warning). Without these, users couldn't tell whether the script
// had run, finished, or finished cleanly before claude started.
func CreateWorktreeWithSetup(repoDir, worktreePath, branchName string, stdout, stderr io.Writer, setupTimeout time.Duration) (setupErr error, err error) {
	return CreateWorktreeWithStateAndSetup(repoDir, worktreePath, branchName, WorktreeStateOptions{}, stdout, stderr, setupTimeout)
}

// Moved from internal/git/setup.go.
//
// CreateWorktreeWithStateAndSetup is CreateWorktreeWithSetup plus optional
// materialization of the parent session's working-tree state (#1029).
// Materialization happens BEFORE worktreeinclude processing and the setup
// script so both observe the realized state, per @smorin's spec.
func CreateWorktreeWithStateAndSetup(repoDir, worktreePath, branchName string, state WorktreeStateOptions, stdout, stderr io.Writer, setupTimeout time.Duration) (setupErr error, err error) {
	return CreateWorktreeWithSetupOptions(repoDir, worktreePath, branchName, state, WorktreeCreateOptions{}, stdout, stderr, setupTimeout)
}

// Moved from internal/git/git.go.
//
// CreateWorktreeAtStartPoint creates a new branch worktree from an explicit
// start point. Returns createdBranch=true only after git successfully creates
// the branch for this call. Used by fork-with-state to anchor the new worktree
// at the parent session's HEAD instead of the invocation repo's HEAD.
func CreateWorktreeAtStartPoint(repoDir, worktreePath, branchName, startPoint string) (createdBranch bool, err error) {
	return CreateWorktreeAtStartPointWithOptions(repoDir, worktreePath, branchName, startPoint, WorktreeCreateOptions{})
}

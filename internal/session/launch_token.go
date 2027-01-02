package session

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Launch tokens bind a clean-exit hook record to the process launch that
// wrote it (issue #3603). Claude runs SessionEnd in the background, so the
// handler of a quit process can start after the next launch began; its
// timestamps then say nothing about which process quit. Each spawn of a
// Claude-compatible session gets a fresh random token, exported to it as
// AGENTDECK_LAUNCH_TOKEN and stored in hooks/<id>.launch once its pane
// exists (commitLaunchToken). The hook handler copies the variable into every
// record it writes, and a reader takes an "exited" record as the current
// launch's only when its token is the stored one.

// LaunchTokenEnv is the environment variable that carries a launch's token
// to the agent process and so to its hook handler.
const LaunchTokenEnv = "AGENTDECK_LAUNCH_TOKEN"

// HookLaunchTokenSuffix names the file next to the hook file that holds the
// instance's current launch token.
const HookLaunchTokenSuffix = ".launch"

// launchTokenLen is the hex length of a token (16 random bytes).
const launchTokenLen = 32

// ValidLaunchToken reports whether s has the shape issueLaunchToken gives a
// token. The hook handler writes nothing else into a record.
func ValidLaunchToken(s string) bool {
	if len(s) != launchTokenLen {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func launchTokenPath(instanceID string) string {
	return filepath.Join(GetHooksDir(), filepath.Base(instanceID)+HookLaunchTokenSuffix)
}

// newLaunchToken mints a token for a launch about to start.
func newLaunchToken() string {
	var raw [launchTokenLen / 2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(raw[:])
}

// storeLaunchToken makes token the instance's current one, and drops the
// exit code recorded for the previous launch (launchExitCode). When the token
// cannot be stored, the previous one is removed too: a record of the
// previous process must not match, and no record can claim a launch that has
// no stored token.
func storeLaunchToken(instanceID, token string) bool {
	if !validHookArtifactID(instanceID) {
		return false
	}
	path := launchTokenPath(instanceID)
	_ = os.Remove(launchExitCodePath(instanceID))
	if token != "" && os.MkdirAll(filepath.Dir(path), 0o700) == nil && atomicWriteFile(path, []byte(token), 0o600) == nil {
		return true
	}
	_ = os.Remove(path)
	return false
}

// issueLaunchToken mints and stores the token of a launch about to start.
func issueLaunchToken(instanceID string) string {
	token := newLaunchToken()
	if !storeLaunchToken(instanceID, token) {
		return ""
	}
	return token
}

// currentLaunchToken is the stored token of the instance's newest launch.
// False when none is stored: the launch predates tokens, or none was issued.
func currentLaunchToken(instanceID string) (string, bool) {
	if !validHookArtifactID(instanceID) {
		return "", false
	}
	data, err := readStatusFileNoFollow(launchTokenPath(instanceID))
	if err != nil {
		return "", false
	}
	token := strings.TrimSpace(string(data))
	return token, ValidLaunchToken(token)
}

// instanceIDExport and instanceIDAssignment are how the Claude command
// builders put the instance id on a launch: an export statement
// (buildBashExportPrefix) or an assignment word in front of the binary
// (agentDeckEnvAssignments, the cross-harness launch).
const (
	instanceIDExport     = "export AGENTDECK_INSTANCE_ID="
	instanceIDAssignment = "AGENTDECK_INSTANCE_ID="
)

// tracksLaunchHooks binds Claude clean exits and local Antigravity
// conversation IDs to the pane that produced the hook.
func (i *Instance) tracksLaunchHooks() bool {
	return IsClaudeCompatible(i.Tool) || (IsAntigravityCompatible(i.Tool) && !i.IsSSH() && !i.IsSandboxed())
}

// withLaunchToken hands a launch about to start a new token (issue
// #3603): the token goes next to the instance id the command builders put on
// every launch command, in the same form, so it sits inside every wrapper
// exactly as that one does. prepareCommand calls this for every spawn and
// holds the token as pending once the command is built; the spawn stores it
// (commitLaunchToken) only after tmux started or respawned the pane. A command
// without the instance id gets no token, and the previous launch's token is
// dropped all the same: its process must not pass for this one.
func (i *Instance) withLaunchToken(cmd string) (string, string) {
	if !i.tracksLaunchHooks() || !validHookArtifactID(i.ID) {
		return cmd, ""
	}
	token := newLaunchToken()
	switch {
	case token == "":
	case strings.Contains(cmd, instanceIDExport):
		// The token is hex: no quoting needed.
		return strings.Replace(cmd, instanceIDExport, "export "+LaunchTokenEnv+"="+token+"; "+instanceIDExport, 1), token
	case strings.Contains(cmd, instanceIDAssignment):
		return strings.Replace(cmd, instanceIDAssignment, LaunchTokenEnv+"="+token+" "+instanceIDAssignment, 1), token
	}
	return cmd, ""
}

// launchExitCodePath names the file that keeps the exit code a dead pane of
// the current launch was judged by (recordLaunchExitCode).
func launchExitCodePath(instanceID string) string {
	return filepath.Join(GetHooksDir(), filepath.Base(instanceID)+HookExitCodeSuffix)
}

// HookExitCodeSuffix names the file next to the hook file that keeps the
// exit code tmux reported for the current launch's dead pane.
const HookExitCodeSuffix = ".exitcode"

// recordLaunchExitCode keeps a nonzero exit code tmux reported for a dead
// pane of the launch whose token was token, so a reader in another process,
// or this one after tmux dropped the pane, still judges by it: a known
// nonzero exit code is final (issue #3603). token is the stored token read
// BEFORE the pane was sampled (sampleLaunchPaneExit): the token is stored
// only once the launch's pane exists (commitLaunchToken), so a sample of the
// previous launch's pane, taken while a restart replaces it, is filed under
// the previous launch and never passes for the new one. Only nonzero codes
// are kept: a clean exit is carried by the launch's own token-bound "exited"
// record, so a stale entry can only make a clean exit read error, never
// hide a crash. The next spawn drops it.
func recordLaunchExitCode(instanceID string, code int, token string) {
	if code == 0 || !validHookArtifactID(instanceID) {
		return
	}
	body := strconv.Itoa(code) + " " + token
	path := launchExitCodePath(instanceID)
	if data, err := readStatusFileNoFollow(path); err == nil && string(data) == body {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
		_ = atomicWriteFile(path, []byte(body), 0o600)
	}
}

// sampleLaunchPaneExit asks sample for the exit status tmux keeps for the
// launch's dead pane and keeps a nonzero code for the launch
// (recordLaunchExitCode). The current token is read before the sample, so
// the code is bound to a launch whose pane already existed when it was
// taken.
func sampleLaunchPaneExit(instanceID string, sample func() (int, bool)) (int, bool) {
	if sample == nil {
		return 0, false
	}
	token, _ := currentLaunchToken(instanceID)
	code, have := sample()
	if have {
		recordLaunchExitCode(instanceID, code, token)
	}
	return code, have
}

// SampleLaunchPaneExit is sampleLaunchPaneExit for readers outside this
// package (the web GET overlay, issue #3603): a Claude-compatible session's
// nonzero dead-pane code is kept, so it stays final after tmux drops the
// pane. Other tools are only sampled.
func SampleLaunchPaneExit(instanceID, tool string, sample func() (int, bool)) (int, bool) {
	if !IsClaudeCompatible(tool) {
		if sample == nil {
			return 0, false
		}
		return sample()
	}
	return sampleLaunchPaneExit(instanceID, sample)
}

// launchExitCode is the nonzero exit code recordLaunchExitCode kept for the
// current launch, false when none was kept, it is another launch's, or it
// was kept before the instance's newest spawn began (an older binary
// restarts without rotating the token). A kept 0 (written by an earlier
// build) is not taken: exit 0 counts only while tmux still reports it.
func launchExitCode(instanceID string) (int, bool) {
	if !validHookArtifactID(instanceID) {
		return 0, false
	}
	path := launchExitCodePath(instanceID)
	data, err := readStatusFileNoFollow(path)
	if err != nil {
		return 0, false
	}
	codeText, token, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	code, err := strconv.Atoi(codeText)
	if err != nil || code == 0 {
		return 0, false
	}
	if current, _ := currentLaunchToken(instanceID); token != current {
		return 0, false
	}
	if began, ok := spawnBeganAt(instanceID); ok {
		if info, err := os.Lstat(path); err != nil || info.ModTime().Before(began) {
			return 0, false
		}
	}
	return code, true
}

// commitLaunchToken clears any prior observed-stop marker, stores the token
// prepareCommand minted for the launch whose pane tmux just started or
// respawned (Start, RespawnPane), and drops the previous launch's kept exit
// code (storeLaunchToken). Until then the previous launch's token stays
// current: tmux still holds that launch's pane (remain-on-exit) while a
// restart replaces it, and an exit code a status pass samples from it in that
// window is the previous launch's, not the new one's (issue #3603). A spawn
// that fails before its pane is replaced keeps the token of the process still
// running. Token storage is a no-op when the last prepareCommand minted nothing
// (not a Claude-compatible tool).
func (i *Instance) commitLaunchToken() {
	i.ClearObservedStop()
	if !i.launchTokenPending {
		return
	}
	token := i.pendingLaunchToken
	i.pendingLaunchToken, i.launchTokenPending = "", false
	storeLaunchToken(i.ID, token)
}

// IssueLaunchTokenForTest stores a new current launch token for instanceID,
// as a spawn does, and returns it (tests in other packages only).
func IssueLaunchTokenForTest(instanceID string) string {
	return issueLaunchToken(instanceID)
}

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
// Claude-compatible session gets a fresh random token, stored in
// hooks/<id>.launch before the process starts and exported to it as
// AGENTDECK_LAUNCH_TOKEN. The hook handler copies the variable into every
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

// withLaunchToken hands a Claude launch about to start a new token (issue
// #3603): the token goes next to the instance id the Claude builders put on
// every launch command, in the same form, so it sits inside every wrapper
// exactly as that one does. prepareCommand calls this for every spawn and
// stores the token (storeLaunchToken) once the command is built. A command
// without the instance id gets no token, and the previous launch's token is
// dropped all the same: its process must not pass for this one. Other tools
// are left alone: their records carry no clean exit.
func (i *Instance) withLaunchToken(cmd string) (string, string) {
	if !IsClaudeCompatible(i.Tool) || !validHookArtifactID(i.ID) {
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

// recordLaunchExitCode keeps the exit code tmux reported for the current
// launch's dead pane (remain-on-exit), so a reader in another process, or
// this one after tmux dropped the pane, still judges by it: a known exit
// code is final (issue #3603). It is bound to the launch token; the next
// spawn drops it.
func recordLaunchExitCode(instanceID string, code int) {
	if !validHookArtifactID(instanceID) {
		return
	}
	token, _ := currentLaunchToken(instanceID)
	body := strconv.Itoa(code) + " " + token
	path := launchExitCodePath(instanceID)
	if data, err := readStatusFileNoFollow(path); err == nil && string(data) == body {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
		_ = atomicWriteFile(path, []byte(body), 0o600)
	}
}

// launchExitCode is the exit code recordLaunchExitCode kept for the current
// launch, false when none was kept or it is another launch's.
func launchExitCode(instanceID string) (int, bool) {
	if !validHookArtifactID(instanceID) {
		return 0, false
	}
	data, err := readStatusFileNoFollow(launchExitCodePath(instanceID))
	if err != nil {
		return 0, false
	}
	codeText, token, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	code, err := strconv.Atoi(codeText)
	if err != nil {
		return 0, false
	}
	if current, _ := currentLaunchToken(instanceID); token != current {
		return 0, false
	}
	return code, true
}

// IssueLaunchTokenForTest stores a new current launch token for instanceID,
// as a spawn does, and returns it (tests in other packages only).
func IssueLaunchTokenForTest(instanceID string) string {
	return issueLaunchToken(instanceID)
}

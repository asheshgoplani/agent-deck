package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// channelsCLIBuildOnce builds the agent-deck binary exactly once per test
// run. Per-test rebuilds add ~5s × N; the lazy-once pattern keeps the
// failing-test suite snappy while still catching real CLI regressions.
var (
	channelsCLIBinPath string
	channelsCLIBuildMu sync.Mutex
	channelsCLIBuildOK bool
)

// Helper test processes with deliberately sparse PATH reuse the parent process's
// already-built fixture through AGENTDECK_TEST_CLI_BIN.
func ensureChannelsCLIBinary() error {
	channelsCLIBuildMu.Lock()
	defer channelsCLIBuildMu.Unlock()
	if inherited := os.Getenv("AGENTDECK_TEST_CLI_BIN"); inherited != "" {
		if info, err := os.Stat(inherited); err == nil && !info.IsDir() {
			channelsCLIBinPath = inherited
			channelsCLIBuildOK = true
			return nil
		}
	}
	if channelsCLIBuildOK {
		return nil
	}
	binDir, err := os.MkdirTemp("", "agent-deck-channels-bin-*")
	if err != nil {
		return fmt.Errorf("mkdir bin tmp: %w", err)
	}
	bin := filepath.Join(binDir, "agent-deck-test")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %w\noutput: %s", err, out)
	}
	channelsCLIBinPath = bin
	channelsCLIBuildOK = true
	if err := os.Setenv("AGENTDECK_TEST_CLI_BIN", bin); err != nil {
		return err
	}
	return nil
}

func channelsCLIBinary(t *testing.T) string {
	t.Helper()
	// Every caller drives the real binary end to end (#2937): distro
	// builders such as the nix package run `go test -short` in a slow
	// sandbox. CI runs without -short, so these still run there.
	testutil.SkipShort(t, "runs the real agent-deck binary end to end")
	if err := ensureChannelsCLIBinary(); err != nil {
		t.Fatal(err)
	}
	// Read under the lock: ensureChannelsCLIBinary rewrites the path on
	// every call, and tests (or their goroutines) call this concurrently.
	channelsCLIBuildMu.Lock()
	defer channelsCLIBuildMu.Unlock()
	return channelsCLIBinPath
}

// agentDeckBinaryAs returns the package's prebuilt CLI (channelsCLIBinary)
// under t.TempDir()/name, for tests that want their own binary path. It
// hard-links the fixture (a copy when the link fails) instead of running
// `go build` again: a per-test build relinks the whole CLI, about a second
// locally and far more on a CI runner whose build cache is cold.
func agentDeckBinaryAs(t *testing.T, name string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), name)
	if err := linkOrCopyExecutable(channelsCLIBinary(t), dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

func linkOrCopyExecutable(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	// Copy with ForkLock held for reading, so no goroutine of this test
	// binary forks while dst is open for writing. A child forked in that
	// window inherits the write fd until it execs, and exec of dst then
	// fails with ETXTBSY ("text file busy") under parallel tests.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// parallelSubprocessTest runs a slow test beside the other slow ones instead
// of in the package's serial line. Only for tests that drive agent-deck as
// subprocesses against their own HOME, tmux socket dir and ports (or run
// in-process code only on their own temp dirs), and touch no process env
// (t.Setenv panics under t.Parallel) and no package globals.
// They wait on real processes (daemons, boot sweeps, ssh dials, ack
// timeouts), so overlapping them keeps cmd/agent-deck far inside go test's
// timeout without shortening any wait they assert on.
func parallelSubprocessTest(t *testing.T) {
	t.Helper()
	t.Parallel()
}

// runAgentDeck invokes the built binary with isolated HOME so each test
// owns its own ~/.agent-deck/profiles/<profile>/ tree.
func runAgentDeck(
	t *testing.T,
	home string,
	args ...string,
) (stdout, stderr string, exitCode int) {
	t.Helper()
	return runAgentDeckStdin(t, home, "", args...)
}

// runAgentDeckStdin is runAgentDeck with a stdin body (e.g. for --note-stdin).
func runAgentDeckStdin(
	t *testing.T,
	home string,
	stdin string,
	args ...string,
) (stdout, stderr string, exitCode int) {
	t.Helper()
	return runAgentDeckEnv(t, home, stdin, nil, args...)
}

// runAgentDeckEnv is runAgentDeckStdin with extra environment entries
// appended after the isolation set (e.g. AGENTDECK_INSTANCE_ID for a hook).
func runAgentDeckEnv(
	t *testing.T,
	home string,
	stdin string,
	extraEnv []string,
	args ...string,
) (stdout, stderr string, exitCode int) {
	t.Helper()

	stdout, stderr, exitCode, err := execAgentDeckEnv(channelsCLIBinary(t), home, stdin, extraEnv, args...)
	if err != nil {
		t.Fatalf("run binary: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	return stdout, stderr, exitCode
}

// execAgentDeckEnv is runAgentDeckEnv without the *testing.T: it returns a
// start failure instead of calling t.Fatalf, so a test may run it from a
// goroutine of its own. A non-zero exit is an exitCode, not an error.
func execAgentDeckEnv(bin, home, stdin string, extraEnv []string, args ...string) (stdout, stderr string, exitCode int, err error) {
	var out strings.Builder
	stderr, exitCode, err = execAgentDeckEnvTo(&out, bin, home, stdin, extraEnv, args...)
	return out.String(), stderr, exitCode, err
}

func execAgentDeckEnvTo(stdout io.Writer, bin, home, stdin string, extraEnv []string, args ...string) (stderr string, exitCode int, err error) {
	// A CLI call that never exits fails here instead of hanging until the
	// package's 10 minute alarm (#2937). WaitDelay bounds the wait on a
	// grandchild (a tmux server, a daemon) still holding the output pipes.
	ctx, cancel := context.WithTimeout(context.Background(), agentDeckExecTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = 10 * time.Second
	cmd.Env = agentDeckTestEnv(home, extraEnv)

	var errBuf strings.Builder
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = stdout
	cmd.Stderr = &errBuf

	if runErr := cmd.Run(); runErr != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("agent-deck %s did not exit within %s: %w", strings.Join(args, " "), agentDeckExecTimeout, runErr)
		} else if exitErr, ok := runErr.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			err = runErr
		}
	}
	return errBuf.String(), exitCode, err
}

// agentDeckExecTimeout bounds one execAgentDeckEnv call. No CLI call a test
// makes waits this long by design; a call that does is hung.
const agentDeckExecTimeout = 3 * time.Minute

// A fresh HOME can read the built-in profile without bootstrapping a
// database. Fixtures that inspect the subprocess store share this name.
const cliTestProfile = "default"

// agentDeckTestEnv is the environment runAgentDeckEnv gives the binary: the
// parent's environment with HOME, XDG and agent-deck variables pointed at
// home, then extraEnv.
func agentDeckTestEnv(home string, extraEnv []string) []string {
	// Strip TMUX*/AGENTDECK_*/HOME from parent so the test isolation is
	// total — same pattern used by TestLogCgroupIsolationDecision_*
	// in cgroup_isolation_wiring_test.go:60-78. TMUX_TMPDIR stays: it is
	// the isolated socket dir TestMain set (testutil.IsolateTmuxSocket), and
	// without it a session the binary starts lands on the user's real tmux
	// server under /tmp/tmux-UID/default. extraEnv may still override it.
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TMUX") && !strings.HasPrefix(kv, "TMUX_TMPDIR=") {
			continue
		}
		if strings.HasPrefix(kv, "AGENTDECK_") {
			continue
		}
		if strings.HasPrefix(kv, "HOME=") {
			continue
		}
		// Strip what trigger source inference reads (#2702): a test run
		// inside a launchd job, a systemd unit or an ssh session must not
		// attribute the binary's sends to that host unit. The ssh variables
		// also decide whether a recall-off rows read is egress
		// (rowsReadIsEgress); a test sets them itself through extraEnv.
		if strings.HasPrefix(kv, "INVOCATION_ID=") || strings.HasPrefix(kv, "XPC_SERVICE_NAME=") ||
			strings.HasPrefix(kv, "SSH_CONNECTION=") || strings.HasPrefix(kv, "SSH_CLIENT=") ||
			strings.HasPrefix(kv, "SSH_TTY=") {
			continue
		}
		// Strip CLAUDE_CONFIG_DIR so the test's isolated HOME/.claude is the
		// effective Claude config dir — otherwise session search leaks into
		// the developer's real ~/.claude/projects tree. Added for #483.
		if strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
			continue
		}
		// Strip inherited XDG_*_HOME and re-point them under the temp HOME
		// below. EffectiveConfigPath prefers $XDG_CONFIG_HOME/agent-deck/
		// config.toml over the legacy $HOME/.agent-deck/config.toml; on a dev
		// box with XDG_CONFIG_HOME set, the config-driven cases would read the
		// dev's real config (and write state.db outside the temp HOME).
		if strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			continue
		}
		if strings.HasPrefix(kv, "XDG_DATA_HOME=") {
			continue
		}
		if strings.HasPrefix(kv, "XDG_CACHE_HOME=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"HOME="+home,
		"AGENTDECK_PROFILE="+cliTestProfile,
		"TERM=dumb",
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
	)
	return append(env, extraEnv...)
}

// readSessionsJSON reads the persisted sessions for the test profile.
// The CLI writes to ~/.agent-deck/profiles/default/state.db AND
// (when present) sessions.json; we look at sessions.json which is the
// human-readable mirror. Falls back to scanning state.db via `agent-deck list`
// if needed.
func readSessionsJSON(t *testing.T, home string) string {
	t.Helper()
	// list --json prints all sessions for the active profile. This avoids
	// poking SQLite from the test.
	stdout, stderr, code := runAgentDeck(t, home, "list", "--json")
	if code != 0 {
		t.Fatalf(
			"agent-deck list --json failed (exit %d)\nstdout: %s\nstderr: %s",
			code, stdout, stderr,
		)
	}
	return stdout
}

// TestAddChannelFlag asserts that `agent-deck add --channel <plugin-id>`
// is parsed and the channel persists on the new session.
//
// Failure mode on main:
//
//	flag provided but not defined: -channel
//	(exit 2 from flag.NewFlagSet ExitOnError)
func TestAddChannelFlag(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	projectDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runAgentDeck(t, home,
		"add",
		"-t", "ch-add-test",
		"-c", "claude",
		"--channel", "plugin:telegram@user/repo",
		"--channel", "plugin:discord@user/repo",
		"--no-parent",
		"--json",
		projectDir,
	)
	if code != 0 {
		t.Fatalf(
			"agent-deck add --channel failed (exit %d) — feature missing on main\n"+
				"stdout: %s\nstderr: %s",
			code, stdout, stderr,
		)
	}

	listJSON := readSessionsJSON(t, home)

	// Expect at least one of the channels to appear in the persisted JSON.
	// We don't assume a specific JSON shape — just that the channel id is
	// present somewhere on the session record.
	if !strings.Contains(listJSON, "plugin:telegram@user/repo") {
		t.Errorf(
			"persisted sessions missing channel id; got:\n%s",
			listJSON,
		)
	}
	if !strings.Contains(listJSON, "plugin:discord@user/repo") {
		t.Errorf(
			"persisted sessions missing second channel id; got:\n%s",
			listJSON,
		)
	}
}

// TestSessionShowJSONIncludesChannels asserts that
// `agent-deck session show --json <id>` includes the `channels` field when
// the session has channels set. Without this, the `show` JSON is
// inconsistent with `list --json` (which does include the field).
//
// Failure mode on main pre-fix: `session show --json` omits the "channels"
// key entirely even when set. Data persists fine (list shows it) — only
// the show serializer is blind to it.
//
// Root cause: two separate JSON emitters. handleList threads Channels;
// handleSessionShow (session_cmd.go:645) builds its own jsonData map and
// never included the field.
//
// See gh#615.
func TestSessionShowJSONIncludesChannels(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	projectDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Step 1: create claude session with --channel.
	stdout, stderr, code := runAgentDeck(t, home,
		"add",
		"-t", "ch-show-test",
		"-c", "claude",
		"--channel", "plugin:telegram@user/repo",
		"--no-parent",
		"--json",
		projectDir,
	)
	if code != 0 {
		t.Fatalf("agent-deck add --channel failed (exit %d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	var addResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &addResp); err != nil {
		t.Fatalf("parse add response: %v\nstdout: %s", err, stdout)
	}

	// Step 2: session show --json MUST include the channels field.
	stdout, stderr, code = runAgentDeck(t, home,
		"session", "show", addResp.ID, "--json",
	)
	if code != 0 {
		t.Fatalf("agent-deck session show --json failed (exit %d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	var showResp map[string]interface{}
	if err := json.Unmarshal([]byte(stdout), &showResp); err != nil {
		t.Fatalf("parse show response: %v\nstdout: %s", err, stdout)
	}

	// The assertion — pre-fix this fails because the key is absent.
	channels, ok := showResp["channels"]
	if !ok {
		t.Fatalf(
			"session show --json must include 'channels' field when set, but key is absent.\n"+
				"list --json includes it; show --json should too (consistency).\n"+
				"See gh#615.\nResponse: %s",
			stdout,
		)
	}

	// Must be a list with our channel id.
	chList, ok := channels.([]interface{})
	if !ok {
		t.Fatalf("channels field should be a list, got %T: %v", channels, channels)
	}
	if len(chList) != 1 || chList[0] != "plugin:telegram@user/repo" {
		t.Errorf("expected channels == [plugin:telegram@user/repo], got %v", chList)
	}
}

// TestSessionSetChannels asserts that
// `agent-deck session set <id> channels <csv>` updates the field.
//
// Failure mode on main:
//
//	invalid field: channels  (exit 1)
//	from handleSessionSet's validFields check at session_cmd.go:871-879.
func TestSessionSetChannels(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	projectDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Step 1: add a session WITHOUT --channel (works on main).
	stdout, stderr, code := runAgentDeck(t, home,
		"add",
		"-t", "ch-set-test",
		"-c", "claude",
		"--no-parent",
		"--json",
		projectDir,
	)
	if code != 0 {
		t.Fatalf("agent-deck add failed (exit %d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	var addResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &addResp); err != nil {
		t.Fatalf("parse add response: %v\nstdout: %s", err, stdout)
	}
	if addResp.ID == "" {
		t.Fatalf("add returned empty id; stdout: %s", stdout)
	}

	// Step 2: try to set channels — this should succeed on the fix branch.
	stdout, stderr, code = runAgentDeck(t, home,
		"session", "set", addResp.ID, "channels",
		"plugin:telegram@user/repo,plugin:discord@user/repo",
		"--json",
	)
	if code != 0 {
		t.Fatalf(
			"agent-deck session set <id> channels failed (exit %d) — feature missing on main\n"+
				"stdout: %s\nstderr: %s",
			code, stdout, stderr,
		)
	}

	// Step 3: confirm persisted.
	listJSON := readSessionsJSON(t, home)
	if !strings.Contains(listJSON, "plugin:telegram@user/repo") {
		t.Errorf("session set channels did not persist; list output:\n%s", listJSON)
	}
}

// TestChannelsOnlyForClaude asserts the tool-restriction contract:
//
//	(positive control) setting channels on a Claude session SUCCEEDS, and
//	(negative control) setting channels on a non-Claude session FAILS with
//	a tool-specific error.
//
// Both arms are required because, on main, the field is universally
// rejected ("invalid field: channels"). A loose assertion that just
// checks "did it fail" gives a false-PASS — main's universal rejection
// would trivially satisfy a unilateral negative test. The positive
// control forces the implementation to wire channels for Claude
// specifically, then guard the other tools.
//
// Failure mode on main:
//
//	positive control fails first — agent-deck rejects "channels" as an
//	invalid field BEFORE reaching any tool check. Exit 1, error
//	"invalid field: channels".
func TestChannelsOnlyForClaude(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	claudeProj := filepath.Join(home, "claude-proj")
	shellProj := filepath.Join(home, "shell-proj")
	for _, p := range []string{claudeProj, shellProj} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// --- Positive control: claude session accepts channels. ---
	stdout, stderr, code := runAgentDeck(t, home,
		"add", "-t", "ch-claude-ok", "-c", "claude", "--no-parent", "--json", claudeProj,
	)
	if code != 0 {
		t.Fatalf("add claude failed (exit %d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	var claudeResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &claudeResp); err != nil {
		t.Fatalf("parse claude add response: %v\nstdout: %s", err, stdout)
	}

	stdout, stderr, code = runAgentDeck(t, home,
		"session", "set", claudeResp.ID, "channels",
		"plugin:telegram@user/repo", "--json",
	)
	if code != 0 {
		t.Fatalf(
			"positive control failed: setting channels on a CLAUDE session "+
				"should succeed (exit %d)\nstdout: %s\nstderr: %s",
			code, stdout, stderr,
		)
	}

	// --- Negative control: shell session rejects channels with a
	// tool-specific message. ---
	stdout, stderr, code = runAgentDeck(t, home,
		"add", "-t", "ch-shell-reject", "-c", "bash", "--no-parent", "--json", shellProj,
	)
	if code != 0 {
		t.Fatalf("add shell failed (exit %d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	var shellResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &shellResp); err != nil {
		t.Fatalf("parse shell add response: %v\nstdout: %s", err, stdout)
	}

	stdout, stderr, code = runAgentDeck(t, home,
		"session", "set", shellResp.ID, "channels",
		"plugin:telegram@user/repo", "--json",
	)
	if code == 0 {
		t.Fatalf(
			"negative control failed: channels on a non-claude session must "+
				"be rejected\nstdout: %s\nstderr: %s",
			stdout, stderr,
		)
	}

	// The error must call out the tool restriction explicitly. Reject
	// generic "invalid field" — that's the main-branch failure mode and
	// would let a half-implementation through.
	combined := strings.ToLower(stdout + stderr)
	if strings.Contains(combined, "invalid field") {
		t.Errorf(
			"shell-session error should be a tool-restriction message, "+
				"NOT a generic 'invalid field'; got:\nstdout: %s\nstderr: %s",
			stdout, stderr,
		)
	}
	mustMentionTool := strings.Contains(combined, "claude") &&
		(strings.Contains(combined, "only") ||
			strings.Contains(combined, "supported") ||
			strings.Contains(combined, "requires"))
	if !mustMentionTool {
		t.Errorf(
			"shell-session error must mention claude AND a restriction word "+
				"(only/supported/requires); got:\nstdout: %s\nstderr: %s",
			stdout, stderr,
		)
	}
}

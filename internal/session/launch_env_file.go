package session

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// LOC-4: inline env values from config ([tools.X].env, [groups.X.claude].env,
// [conductors.X.claude].env, conductor meta.json env) and one-shot
// `session restart --env` overrides used to be spliced into the pane command
// as `export KEY='value' && …`. That command is the argv of the tmux client,
// of systemd-run (and its persisted unit), and of the pane's leader bash for
// the life of the session — readable by any local user via ps / /proc and
// retained in tmux's #{pane_start_command}. The values are now written to a
// 0600 file in the user's private runtime dir and the command only carries
// `source '<file>'`.
//
// The file name is random (<id>-<kind>-<random>.sh), so the command line does
// not carry anything derived from the values. A build whose exports match an
// existing file of the same instance and kind reuses it, so a command built
// twice is byte-identical and a re-run of the same command (systemd
// Restart=, a respawn of #{pane_start_command}) still finds its file.
//
// Files are removed so a one-shot `restart --env` value or a rotated token
// does not stay on disk: an instance's superseded files of a kind, and its
// restart file once a build no longer uses restart overrides, after
// launchEnvPruneGrace (a saved command or a racing build may still source
// them); all of a session's files when it is deleted; and, in the startup
// hook-artifact sweep, files of instances that no longer exist. The command
// sources a file only if it is there and says so in the pane otherwise, so a
// missing file never kills a session start.
//
// Remote (--ssh) and sandboxed (docker) sessions keep the inline form: their
// command runs on another host / in a container where a local file does not
// exist.

const launchEnvDirName = "launch-env"

// Launch env kinds: one file slot per instance and kind. A launch can source
// several kinds at once, so pruning is per kind, never per instance.
const (
	launchEnvKindClaude    = "claude"
	launchEnvKindTool      = "tool"
	launchEnvKindConductor = "conductor"
	launchEnvKindRestart   = "restart"
	launchEnvKindCodex     = "codex" // single-line -c value, read as data
)

var launchEnvNoticeOnce sync.Once

// offloadInlineEnv returns a command fragment that applies exports (a chain of
// `export K='V'` / `source …` statements joined by " && ") without placing the
// values in argv. It falls back to returning exports unchanged when the
// session cannot see a local file or the file cannot be written.
func (i *Instance) offloadInlineEnv(kind, exports string, sh preludeShell) string {
	if exports == "" || i.IsSandboxed() || i.IsSSH() {
		return exports
	}
	path, err := writeLaunchEnvFile(i.ID, kind, exports)
	if err != nil {
		sessionLog.Warn("launch_env_file_write_failed; inline env stays in the command line",
			slog.String("instance_id", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(i.ID), "\n", ""), "\r", "")),
			slog.String("error", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(err.Error()), "\n", ""), "\r", "")))
		return exports
	}
	launchEnvNoticeOnce.Do(func() {
		sessionLog.Info("launch_env_offloaded: inline env values are now passed via a private 0600 file instead of the command line",
			slog.String("dir", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(filepath.Dir(path)), "\n", ""), "\r", "")))
	})
	return sh.launchFile(path)
}

// launchEnvSourceCommand sources path when it exists and otherwise prints a
// notice to the pane and goes on; it always succeeds, so the && chain of the
// launch command continues either way.
func launchEnvSourceCommand(word, path string) string {
	q := shellescape.Quote(path)
	return "{ if [ -f " + q + " ]; then " + word + " " + q + "; else echo 'agent-deck: launch env file missing, env from config not applied; restart the session' >&2; fi; }"
}

// launchEnvDir returns the private directory holding launch env files,
// creating it 0700 (and tightening an existing one).
func launchEnvDir() (string, error) {
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// launchEnvPruneGrace is how long a superseded launch env file is kept: a
// saved command (a systemd unit, a session recreated from its stored
// command) or a racing TUI/CLI build may still source it.
const launchEnvPruneGrace = 10 * time.Minute

// launchEnvSecretGrace is how long a launch env file that holds secret
// values may stay on disk unread. The pane reads and deletes it as the first
// step of the command, seconds after the build; one still there after this
// belongs to a command that never ran (a failed spawn, a shell that exited
// before its prelude, a command built and not started).
const launchEnvSecretGrace = 2 * time.Minute

// launchEnvKinds lists every kind, for whole-instance removal.
var launchEnvKinds = []string{launchEnvKindClaude, launchEnvKindTool, launchEnvKindConductor, launchEnvKindRestart, launchEnvKindCodex}

// writeLaunchEnvFile writes exports to <runtime>/launch-env/<id>-<kind>-<random>.sh
// with mode 0600 and returns its path. An existing file of the same instance
// and kind with the same content is reused (and its time refreshed); the
// instance's other files of that kind are removed once older than the grace.
func writeLaunchEnvFile(instanceID, kind, exports string) (string, error) {
	dir, err := launchEnvDir()
	if err != nil {
		return "", err
	}
	body := []byte(exports + "\n")
	prefix := launchEnvFileStem(instanceID) + "-" + kind + "-"
	path := findLaunchEnvFile(dir, prefix, body)
	if path != "" {
		// Refresh its time so the grace runs from this build. A concurrent
		// build may have pruned it since it was found; then write a fresh one.
		now := time.Now()
		if err := os.Chtimes(path, now, now); err != nil {
			path = ""
		}
	}
	if path == "" {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", err
		}
		path = filepath.Join(dir, prefix+hex.EncodeToString(rnd[:])+".sh")
		if err := atomicfile.WriteFileDurable(path, body, 0o600); err != nil {
			return "", err
		}
	}
	sweepSecretLaunchEnvFiles(dir, "", time.Now().Add(-launchEnvSecretGrace))
	// Files without an instance id share the stem; never prune those here,
	// the startup sweep removes them once old.
	if instanceID != "" {
		removeLaunchEnvFilesMatching(dir, prefix, filepath.Base(path), time.Now().Add(-launchEnvPruneGrace))
	}
	return path, nil
}

// findLaunchEnvFile returns the 0600 file in dir named prefix*.sh whose
// content is body, or "".
func findLaunchEnvFile(dir, prefix string, body []byte) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".sh") {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			continue
		}
		if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, body) {
			return path
		}
	}
	return ""
}

// pruneLaunchEnvKind removes the instance's launch env files of kind once
// older than the grace, used when a build no longer sources that kind (a
// restart without --env).
func pruneLaunchEnvKind(instanceID, kind string) {
	if instanceID == "" {
		return
	}
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		return
	}
	removeLaunchEnvFilesMatching(dir, launchEnvFileStem(instanceID)+"-"+kind+"-", "", time.Now().Add(-launchEnvPruneGrace))
}

// removeLaunchEnvFiles removes every launch env file of a deleted instance,
// with no grace: the session is gone.
func removeLaunchEnvFiles(instanceID string) {
	if instanceID == "" {
		return
	}
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		return
	}
	for _, kind := range launchEnvKinds {
		removeLaunchEnvFilesMatching(dir, launchEnvFileStem(instanceID)+"-"+kind+"-", "", time.Time{})
	}
}

// removeSecretLaunchEnvFiles removes an instance's launch env files that
// hold secret values, with no grace: used when its spawn failed, so no pane
// will read them.
func removeSecretLaunchEnvFiles(instanceID string) {
	if instanceID == "" {
		return
	}
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		return
	}
	sweepSecretLaunchEnvFiles(dir, launchEnvFileStem(instanceID), time.Time{})
}

// secretLaunchEnvFiles lists an instance's launch env files that hold
// secret values.
func secretLaunchEnvFiles(instanceID string) []string {
	if instanceID == "" {
		return nil
	}
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	stem := launchEnvFileStem(instanceID)
	var out []string
	for _, e := range entries {
		if got, ok := launchEnvFileStemOf(e.Name()); !ok || got != stem || e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || !launchEnvFileHoldsSecrets(path) {
			continue
		}
		out = append(out, path)
	}
	return out
}

// secretLaunchEnvReapDelay is how long after a spawn the tmux server deletes
// the instance's secret launch env files that are still there (the pane did
// not reach its prelude). A var so tests can shorten it.
var secretLaunchEnvReapDelay = launchEnvSecretGrace

// finishSecretLaunchEnvFiles runs when a spawn of the instance returns.
// After a failed spawn no pane will read the instance's secret launch env
// files, so they are removed now. After a successful one the pane reads and
// deletes them as the first step of its command; any still there (a launch
// shell or wrapper that never ran the command, or a pane still starting) get
// a timed delete after secretLaunchEnvReapDelay, on two independent paths: a
// detached reaper process (startDetachedSecretReaper), which survives both
// this process and the tmux server, and a background job of the tmux server
// (RemoveFilesAfter). When neither can be scheduled they are removed now:
// the pane then starts without the secret and says so, which is better than
// a copy left on disk. Called with the spawn lock held.
func (i *Instance) finishSecretLaunchEnvFiles(spawnErr error) {
	// The spawn lock is a file on disk. Use a Go synchronization point
	// as well so concurrent restart callers claim the path only once.
	prompt := i.spawnPromptPath.Swap(nil)
	removeFiles := func() {
		removeSecretLaunchEnvFiles(i.ID)
		if prompt != nil {
			_ = os.Remove(*prompt)
		}
	}
	if spawnErr != nil || i.tmuxSession == nil {
		removeFiles()
		return
	}
	paths := secretLaunchEnvFiles(i.ID)
	if prompt != nil {
		if _, err := os.Lstat(*prompt); !os.IsNotExist(err) {
			paths = append(paths, *prompt)
		}
	}
	if len(paths) == 0 {
		return
	}
	scheduled := false
	if err := startDetachedSecretReaper(secretLaunchEnvReapDelay, paths); err == nil {
		scheduled = true
	} else {
		logSecretReapScheduleFailed(i.ID, "reaper", err)
	}
	if err := i.tmuxSession.RemoveFilesAfter(secretLaunchEnvReapDelay, paths); err == nil {
		scheduled = true
	} else {
		logSecretReapScheduleFailed(i.ID, "tmux", err)
	}
	if !scheduled {
		removeFiles()
	}
}

func logSecretReapScheduleFailed(instanceID, via string, err error) {
	sessionLog.Warn("launch_env_secret_reap_schedule_failed",
		slog.String("instance_id", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(instanceID), "\n", ""), "\r", "")),
		slog.String("via", via),
		slog.String("error", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(err.Error()), "\n", ""), "\r", "")))
}

// sweepStaleSecretLaunchEnvFiles removes every secret launch env file left
// unread past launchEnvSecretGrace, of any instance. Run from the
// hook-artifact sweep (startup and `hooks status`) and from every launch env
// file write; the tmux server's timed delete (finishSecretLaunchEnvFiles)
// does not depend on either.
func sweepStaleSecretLaunchEnvFiles() {
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		return
	}
	sweepSecretLaunchEnvFiles(dir, "", time.Now().Add(-launchEnvSecretGrace))
}

// sweepSecretLaunchEnvFiles removes the launch env files in dir that hold
// secret values (their body starts with secretEnvFilePrefix), of the
// instance whose file-name stem is stem (any instance when stem is "") and
// whose time is before cutoff (a zero cutoff removes
// regardless of age), whether or not their instance still exists. Best
// effort.
func sweepSecretLaunchEnvFiles(dir, stem string, cutoff time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".sh") {
			continue
		}
		if stem != "" {
			if got, ok := launchEnvFileStemOf(name); !ok || got != stem {
				continue
			}
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if !cutoff.IsZero() && !info.ModTime().Before(cutoff) {
			continue
		}
		if !launchEnvFileHoldsSecrets(path) {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			sessionLog.Warn("launch_env_secret_file_remove_failed",
				slog.String("file", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(name), "\n", ""), "\r", "")),
				slog.String("error", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(err.Error()), "\n", ""), "\r", "")))
		}
	}
}

// launchEnvFileHoldsSecrets reports whether the launch env file at path
// starts with secretEnvFilePrefix or its fish form. It reads only that many bytes.
func launchEnvFileHoldsSecrets(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, len(fishSecretEnvFilePrefix))
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false
	}
	return bytes.HasPrefix(head[:n], []byte(secretEnvFilePrefix)) || string(head[:n]) == fishSecretEnvFilePrefix
}

// sweepLaunchEnvOrphans removes launch env files, older than cutoff, of
// instances not in ids (deleted while agent-deck was not running, dropped by
// a reconcile, or written without an id). Part of the hook-artifact sweep.
func sweepLaunchEnvOrphans(ids map[string]bool, cutoff time.Time) {
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	live := make(map[string]bool, len(ids))
	for id := range ids {
		if id != "" {
			live[launchEnvFileStem(id)] = true
		}
	}
	for _, e := range entries {
		stem, ok := launchEnvFileStemOf(e.Name())
		if !ok || e.IsDir() || live[stem] {
			continue
		}
		removeLaunchEnvFilesMatching(dir, e.Name(), "", cutoff)
	}
}

// launchEnvFileStemOf parses <stem>-<kind>-<random>.sh and returns stem.
func launchEnvFileStemOf(name string) (string, bool) {
	base, ok := strings.CutSuffix(name, ".sh")
	if !ok {
		return "", false
	}
	i := strings.LastIndexByte(base, '-')
	if i < 0 {
		return "", false
	}
	base = base[:i]
	for _, kind := range launchEnvKinds {
		if stem, ok := strings.CutSuffix(base, "-"+kind); ok && stem != "" {
			return stem, true
		}
	}
	return "", false
}

// removeLaunchEnvFilesMatching removes the .sh files in dir whose name
// starts with prefix, except keep, whose time is before cutoff (a zero cutoff
// removes regardless of age). Best effort: a missing dir is nothing to do.
func removeLaunchEnvFilesMatching(dir, prefix, keep string, cutoff time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if name == keep || e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".sh") {
			continue
		}
		path := filepath.Join(dir, name)
		if !cutoff.IsZero() {
			info, err := os.Lstat(path)
			if err != nil || !info.ModTime().Before(cutoff) {
				continue
			}
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			sessionLog.Warn("launch_env_file_remove_failed",
				slog.String("file", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(name), "\n", ""), "\r", "")),
				slog.String("error", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(err.Error()), "\n", ""), "\r", "")))
		}
	}
}

// launchEnvFileStem reduces an instance id to a safe file-name stem.
func launchEnvFileStem(id string) string {
	stem := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '_'
	}, id)
	if stem == "" {
		stem = "noid"
	}
	if len(stem) > 64 {
		stem = stem[:64]
	}
	return stem
}

// warnInvalidEnvKey reports an env name that was dropped because it is not a
// valid shell identifier (^[A-Za-z_][A-Za-z0-9_]*$). Such a name would be
// spliced unquoted into `export <name>=…`, so it is never emitted.
//
// A rejected name can be a mis-parsed entry or a bare token that IS the
// secret ('ghp_…', 'API_KEY sk-…'), so no part of it is logged: only why it
// was rejected and its length. Line breaks are stripped in the form CodeQL
// models (go/log-injection).
func warnInvalidEnvKey(source, key string) {
	sessionLog.Warn("invalid_env_key_skipped: env names must match ^[A-Za-z_][A-Za-z0-9_]*$",
		slog.String("source", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(source), "\n", ""), "\r", "")),
		slog.String("reason", EnvKeyRejectReason(key)),
		slog.Int("key_len", len(key)))
}

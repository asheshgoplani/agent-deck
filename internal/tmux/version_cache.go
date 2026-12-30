package tmux

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// `tmux -V` cache (#3657).
//
// Every agent-deck process asks for the tmux version at least once (the
// macOS control-mode warning in main, the hook-array and launch-env gates),
// so each short-lived command (a hook handler, `list`) started one extra
// tmux process just to read a version that changes only when tmux is
// upgraded. The answer is kept in a small file under the runtime dir, keyed
// by the binary's resolved path, file identity, size and modification time: an upgrade
// replaces the file (or the symlink's target), so it misses and probes
// again. Any miss or error falls back to running `<bin> -V`, as before.

// tmuxVersionCacheMaxEntries bounds the file: a host has one or a few tmux
// binaries; anything past this is stale entries from past upgrades.
const tmuxVersionCacheMaxEntries = 8

// tmuxVersionCacheMu serializes this process's reads and writes of the file.
// Writes are atomic (rename), so other processes only ever see a whole file.
var tmuxVersionCacheMu sync.Mutex

type tmuxVersionCacheFile struct {
	Entries map[string]string `json:"entries"`
}

// tmuxVersionCachePath is the cache file, "<data dir>/runtime/tmux-version.json".
func tmuxVersionCachePath() (string, error) {
	return agentpaths.EffectiveDataPath(filepath.Join("runtime", "tmux-version.json"), "runtime")
}

// tmuxVersionCacheKey identifies bin's current build: its resolved path,
// file identity, size and modification time. ok is false when bin cannot be resolved.
func tmuxVersionCacheKey(bin string) (string, bool) {
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", false
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		return "", false
	}
	return path + "|" + strconv.FormatUint(uint64(st.Dev), 10) + "|" + strconv.FormatUint(uint64(st.Ino), 10) + "|" + strconv.FormatInt(info.Size(), 10) + "|" + strconv.FormatInt(info.ModTime().UnixNano(), 10), true
}

func readTmuxVersionCache(path string) tmuxVersionCacheFile {
	var f tmuxVersionCacheFile
	if raw, err := os.ReadFile(path); err == nil { // #nosec G304 -- agent-deck runtime dir
		_ = json.Unmarshal(raw, &f)
	}
	if f.Entries == nil {
		f.Entries = map[string]string{}
	}
	return f
}

// cachedTmuxVersionRaw returns the raw `<bin> -V` output ("tmux 3.6a"),
// from the cache file when bin has not changed since it was recorded and
// from `<bin> -V` otherwise. Only a parseable answer is recorded.
func cachedTmuxVersionRaw(bin string) (string, error) {
	key, keyOK := tmuxVersionCacheKey(bin)
	path, pathErr := tmuxVersionCachePath()
	cacheOK := keyOK && pathErr == nil
	if cacheOK {
		tmuxVersionCacheMu.Lock()
		raw, hit := readTmuxVersionCache(path).Entries[key]
		tmuxVersionCacheMu.Unlock()
		if hit && parseTmuxVersion(raw) != "" {
			return raw, nil
		}
	}

	raw, err := probeTmuxVersionRaw(bin)
	if err != nil {
		return "", err
	}
	if current, ok := tmuxVersionCacheKey(bin); cacheOK && ok && current == key && parseTmuxVersion(raw) != "" {
		writeTmuxVersionCache(path, key, raw)
	}
	return raw, nil
}

// probeTmuxVersionRaw also serves startup checks that must not write a cache.
func probeTmuxVersionRaw(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), executableVersionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-V") //nolint:gosec // G204/G702: a tmux executable from PATH or [tmux.binaries], fixed argv, no shell
	// A killed script can leave a child holding the output pipe; stop
	// waiting for it shortly after the deadline.
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := commandCombinedOutput(cmd)
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.Join(ctx.Err(), err)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// writeTmuxVersionCache records key's answer. Best-effort: a failed write
// only means the next process probes again.
func writeTmuxVersionCache(path, key, raw string) {
	tmuxVersionCacheMu.Lock()
	defer tmuxVersionCacheMu.Unlock()
	f := readTmuxVersionCache(path)
	if len(f.Entries) >= tmuxVersionCacheMaxEntries {
		f.Entries = map[string]string{}
	}
	f.Entries[key] = raw
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmux-version-*.json")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), path) != nil {
		_ = os.Remove(tmp.Name())
	}
}

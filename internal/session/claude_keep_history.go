package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// claudeKeepHistoryDays is the cleanupPeriodDays value written when
// [claude] keep_history is on. Claude Code deletes transcripts older than this
// many days from its config dir (default 30), so 100 years means "never".
const claudeKeepHistoryDays = 36500

// GetKeepHistory reports whether agent-deck should keep Claude transcripts
// forever by raising cleanupPeriodDays in the Claude config dirs it launches
// into. Opt-in: the default is false and nothing is ever written.
func (c *ClaudeSettings) GetKeepHistory() bool {
	return c != nil && c.KeepHistory
}

// EnsureClaudeKeepsHistory is the config-gated entry point: when
// [claude] keep_history = true it raises cleanupPeriodDays in
// <configDir>/settings.json to at least 36500; otherwise it does nothing.
// Best-effort: failures are logged, never returned.
func EnsureClaudeKeepsHistory(configDir string) {
	configDir = strings.TrimSpace(configDir)
	if configDir == "" {
		return
	}
	cfg, _ := LoadUserConfig()
	if cfg == nil || !cfg.Claude.GetKeepHistory() {
		return
	}
	if _, err := ensureClaudeKeepsHistory(configDir); err != nil {
		sessionLog.Warn("claude_keep_history_skipped",
			slog.String("config_dir", configDir),
			slog.String("error", err.Error()))
	}
}

// ensureClaudeKeepsHistory sets cleanupPeriodDays to 36500 in
// <configDir>/settings.json only when it is absent or lower. It never lowers a
// larger value, keeps every other key (and key order), writes atomically with
// a trailing newline, and does not rewrite an unchanged file. A malformed
// settings.json, or a non-numeric cleanupPeriodDays, is left untouched and
// reported as an error. It touches no other file. Returns true when it wrote.
func ensureClaudeKeepsHistory(configDir string) (bool, error) {
	settingsPath := filepath.Join(configDir, "settings.json")
	root, _, err := readSettingsObject(settingsPath)
	if err != nil {
		return false, err
	}
	if raw, ok := root.get("cleanupPeriodDays"); ok {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var n json.Number
		if err := dec.Decode(&n); err != nil {
			return false, errors.New("settings.json cleanupPeriodDays is not a number; left unchanged")
		}
		cur, err := n.Float64()
		if err != nil {
			return false, errors.New("settings.json cleanupPeriodDays is not a number; left unchanged")
		}
		if cur >= claudeKeepHistoryDays {
			return false, nil
		}
	}

	// Match the existing file's mode; a new file is 0600 (the dir is created
	// 0700 only when missing, an existing dir keeps its perms).
	perm := os.FileMode(0o600)
	if info, statErr := os.Stat(settingsPath); statErr == nil {
		perm = info.Mode().Perm()
	} else if mkErr := os.MkdirAll(configDir, 0o700); mkErr != nil {
		return false, fmt.Errorf("create config dir: %w", mkErr)
	}

	root.set("cleanupPeriodDays", json.RawMessage("36500"))
	out, err := indentSettings(root)
	if err != nil {
		return false, fmt.Errorf("marshal settings: %w", err)
	}
	if err := atomicfile.WriteFile(settingsPath, out, perm); err != nil {
		return false, fmt.Errorf("write settings.json: %w", err)
	}
	sessionLog.Info("claude_keep_history_enabled",
		slog.String("config_dir", configDir),
		slog.Int("cleanup_period_days", claudeKeepHistoryDays))
	return true, nil
}

// ensureClaudeKeepsHistoryForSpawn applies EnsureClaudeKeepsHistory to the
// config dir a local claude spawn for this instance runs under.
func (i *Instance) ensureClaudeKeepsHistoryForSpawn() {
	if i == nil || !IsClaudeCompatible(i.Tool) || i.IsSSH() || i.IsSandboxed() {
		return
	}
	EnsureClaudeKeepsHistory(GetClaudeConfigDirForInstance(i))
}

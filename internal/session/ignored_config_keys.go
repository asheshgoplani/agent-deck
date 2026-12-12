package session

import (
	"log/slog"
	"strings"

	"github.com/BurntSushi/toml"
)

// ignoredConfigKeys are config.toml keys that still parse, so an existing
// config loads and SaveUserConfig keeps them, but that no longer change
// anything. Loading a config that sets one logs config_key_ignored once per
// key. "*" stands for a [groups.<name>] or [conductors.<name>] table name.
var ignoredConfigKeys = map[string]bool{
	"mcp_pool.auto_start":               true,
	"mcp_pool.shutdown_on_exit":         true,
	"mcp_pool.show_pool_status":         true,
	"mcp_pool.port_start":               true,
	"mcp_pool.port_end":                 true,
	"mcp_pool.start_on_demand":          true,
	"mcp_pool.socket_wait_timeout":      true,
	"hermes.dashboard_url":              true,
	"hermes.api_token_env":              true,
	"hermes.workspace_dir":              true,
	"groups.*.hermes.dashboard_url":     true,
	"groups.*.hermes.api_token_env":     true,
	"conductors.*.hermes.dashboard_url": true,
	"conductors.*.hermes.api_token_env": true,
	"openclaw.auto_sync":                true,
	"costs.currency":                    true,
	"watcher.alerts":                    true,
}

// ignoredConfigKeysSet returns, in file order and without duplicates, the
// ignoredConfigKeys entries that md (a config.toml decode) defines.
func ignoredConfigKeysSet(md toml.MetaData) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range md.Keys() {
		parts := append([]string(nil), k...)
		if len(parts) >= 2 && (parts[0] == "groups" || parts[0] == "conductors") {
			parts[1] = "*"
		}
		key := strings.Join(parts, ".")
		if strings.HasPrefix(key, "watcher.alerts.") {
			key = "watcher.alerts"
		}
		if ignoredConfigKeys[key] && !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}

// warnIgnoredConfigKeys logs one deprecation warning per ignored key md defines.
func warnIgnoredConfigKeys(md toml.MetaData) {
	for _, key := range ignoredConfigKeysSet(md) {
		registryLog.Warn("config_key_ignored",
			slog.String("key", key),
			slog.String("hint", "this config.toml key is deprecated and has no effect; remove it"))
	}
}

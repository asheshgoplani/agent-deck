package session

import (
	"reflect"
	"testing"

	"github.com/BurntSushi/toml"
)

// Deprecated keys still decode (existing configs keep loading) and are each
// reported once; live keys next to them are not reported.
func TestIgnoredConfigKeysSet(t *testing.T) {
	const doc = `
[mcp_pool]
enabled = true
auto_start = false
show_pool_status = false
pool_all = true

[hermes]
command = "hermes"
dashboard_url = "http://localhost:9119"
workspace_dir = "/tmp/hermes-ws"

[groups.work.hermes]
api_token_env = "TOKEN"

[groups.play.hermes]
api_token_env = "OTHER"

[openclaw]
auto_sync = true

[costs]
currency = "usd"

[watcher.alerts]
enabled = true
debounce_minutes = 5
`
	var cfg UserConfig
	md, err := toml.Decode(doc, &cfg)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !cfg.MCPPool.Enabled || !cfg.OpenClaw.AutoSync || cfg.Costs.Currency != "usd" || cfg.Hermes.WorkspaceDir == "" {
		t.Fatalf("deprecated keys must still decode: %+v", cfg.MCPPool)
	}
	want := []string{
		"mcp_pool.auto_start",
		"mcp_pool.show_pool_status",
		"hermes.dashboard_url",
		"hermes.workspace_dir",
		"groups.*.hermes.api_token_env",
		"openclaw.auto_sync",
		"costs.currency",
		"watcher.alerts",
	}
	if got := ignoredConfigKeysSet(md); !reflect.DeepEqual(got, want) {
		t.Fatalf("ignoredConfigKeysSet = %v, want %v", got, want)
	}
}

package session

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// TestLoadDecodesEachRowToolDataOnce pins the load paths to one tool_data
// decode per row. They used to decode each row's blob once in
// statedb.UnmarshalToolData and again in every Read*FromToolData helper.
func TestLoadDecodesEachRowToolDataOnce(t *testing.T) {
	s := newTestStorage(t)
	const n = 5
	var instances []*Instance
	for i := 0; i < n; i++ {
		inst := NewInstanceWithTool(fmt.Sprintf("decode-once-%d", i), t.TempDir(), "claude")
		inst.Notes = "notes"
		inst.ContextLevel = "high"
		instances = append(instances, inst)
	}
	if err := s.SaveWithGroups(instances, nil); err != nil {
		t.Fatal(err)
	}

	for _, load := range []struct {
		name string
		run  func() error
	}{
		{"LoadLite", func() error { _, _, err := s.LoadLite(); return err }},
		{"LoadWithGroups", func() error { _, _, err := s.LoadWithGroups(); return err }},
	} {
		decodes, fallbacks := rowToolDataDecodes.Load(), rowToolDataFallbacks.Load()
		if err := load.run(); err != nil {
			t.Fatalf("%s: %v", load.name, err)
		}
		if got := rowToolDataDecodes.Load() - decodes; got != n {
			t.Errorf("%s decoded tool_data %d times for %d rows, want once per row", load.name, got, n)
		}
		if got := rowToolDataFallbacks.Load() - fallbacks; got != 0 {
			t.Errorf("%s fell back to the per-key helpers for %d rows, want 0", load.name, got)
		}
	}
}

// fullToolDataBlob sets every key the load paths read, each to a value that
// reads as non-zero.
const fullToolDataBlob = `{
	"claude_session_id": "c-1", "claude_detected_at": 1790000001,
	"gemini_session_id": "g-1", "gemini_detected_at": 1790000002,
	"gemini_yolo_mode": true, "gemini_model": "gm",
	"opencode_session_id": "o-1", "opencode_detected_at": 1790000003,
	"codex_session_id": "x-1", "codex_detected_at": 1790000004,
	"latest_prompt": "lp", "notes": "n", "loaded_mcp_names": ["m"],
	"channels": ["ch"], "plugins": ["pl"], "plugin_channel_link_disabled": true,
	"auto_linked_channels": ["al"], "extra_args": ["--x"],
	"tool_options": {"a": 1}, "sandbox": {"image": "img"}, "sandbox_container": "sc",
	"ssh_host": "h", "ssh_remote_path": "/r",
	"multi_repo_enabled": true, "additional_paths": ["/p"], "multi_repo_temp_dir": "/t",
	"multi_repo_worktrees": [{"original_path": "/o", "worktree_path": "/w", "repo_root": "/rr", "branch": "b"}],
	"color": "#fff",
	"opencode_session_location": {"session_id": "o-1", "directory": "/dir"},
	"idle_timeout_secs": 60, "favorite": true, "subcommand_passthrough": true,
	"track_command_exit": true,
	"pi_socket_exported": true, "launched_tool": "pi", "launch_tmux_session": "tmux-1",
	"identity_injection_disabled": true, "conductor_name": "cn", "reports_to": " boss ",
	"forked_from": " origin ",
	"context_level": "high", "instructions_files": ["AGENTS.md"], "queued_message": "q",
	"prompt_suggestions": "off", "wait_timeout": "5m",
	"intended_switch": {"account": "acc", "model": "mod", "reason": "r", "at": "2026-01-02T03:04:05Z", "expires_at": "2026-01-03T03:04:05Z"},
	"limit_verdict_reset_at": "2026-01-02T03:04:05Z",
	"claude_session_id_unverified": true, "last_started_at": 1790000005,
	"generic_session_id": "gen-1", "generic_detected_at": 1790000006,
	"generic_session_tool": "gt", "generic_session_command": "gc", "generic_session_location": "gl",
	"last_activity_at": 1790000007,
	"hook_lag": {"hook_ts": 1, "first_idle_at": 2, "last_idle_at": 3, "last_sample_at": 4, "last_sample_at_ms": 5},
	"deepseek_task": " task ", "hermes_session_id": " h-1 ", "hermes_detected_at": 1790000008,
	"kimi_session_id": "kimi-1", "kimi_detected_at": 1790000009,
	"antigravity_session_id": " a-1 ", "antigravity_detected_at": 1790000010,
	"antigravity_fork_parent_id": " ap ", "antigravity_spawn_known_ids": ["conv-old"],
	"antigravity_binding_revision": "rev-1",
	"devin_session_id": " d-1 ", "devin_detected_at": 1790000011,
	"cross_harness_superseded_by": "sb", "cross_harness_supersedes": "ss",
	"unknown_extra": {"kept": true}
}`

// TestRowToolDataMatchesPerKeyHelpers pins the single decode to the values
// the per-key helpers read, including for blobs that are malformed, mistyped,
// or spell a key in another case (which the map-based helpers do not match).
func TestRowToolDataMatchesPerKeyHelpers(t *testing.T) {
	cases := map[string]string{
		"full":                fullToolDataBlob,
		"empty":               ``,
		"empty object":        `{}`,
		"null":                `null`,
		"array":               `[1, 2]`,
		"string":              `"x"`,
		"syntax error":        `{"favorite": true`,
		"mistyped schema key": `{"favorite": true, "claude_session_id": 7}`,
		"mistyped extra key":  `{"notes": "n", "favorite": "yes"}`,
		"mistyped extra time": `{"notes": "n", "limit_verdict_reset_at": "soon"}`,
		"mistyped switch":     `{"notes": "n", "intended_switch": {"at": 5}}`,
		"null values":         `{"kimi_session_id": null, "deepseek_task": null, "hook_lag": null, "intended_switch": null}`,
		"map key wrong type":  `{"hermes_session_id": 5, "cross_harness_supersedes": ["x"]}`,
		"other case keys":     `{"KIMI_SESSION_ID": "kimi-2", "Deepseek_Task": "t", "FAVORITE": true, "Notes": "n"}`,
		"both case keys":      `{"hermes_session_id": "a", "HERMES_SESSION_ID": "b"}`,
		"duplicate keys":      `{"hook_lag": {"hook_ts": 1}, "hook_lag": {"first_idle_at": 2}, "favorite": true, "favorite": false}`,
		"negative stamps":     `{"last_started_at": -5, "kimi_detected_at": -1, "claude_detected_at": -3}`,
		"other tmux session":  `{"pi_socket_exported": true, "launched_tool": "pi", "launch_tmux_session": "tmux-2"}`,
		"other opencode id":   `{"opencode_session_id": "o-2", "opencode_session_location": {"session_id": "o-1", "directory": "/dir"}}`,
		"empty instructions":  `{"instructions_files": [], "reports_to": "   "}`,
		"blank forked_from":   `{"forked_from": "   "}`,
		"mistyped fork link":  `{"notes": "n", "forked_from": 7}`,
	}
	for name, blob := range cases {
		t.Run(name, func(t *testing.T) {
			r := &statedb.InstanceRow{ID: "row", TmuxSession: "tmux-1"}
			if blob != "" {
				r.ToolData = json.RawMessage(blob)
			}
			var got, want InstanceData
			applyRowToolData(&got, r)
			applyRowToolDataSlow(&want, r)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("single decode differs from the per-key helpers\n got: %+v\nwant: %+v", got, want)
			}
		})
	}
}

// TestFullToolDataBlobCoversEveryField keeps fullToolDataBlob honest: every
// InstanceData field the helpers set must read as non-zero from it, so the
// equivalence test compares a real value for each.
func TestFullToolDataBlobCoversEveryField(t *testing.T) {
	r := &statedb.InstanceRow{ID: "row", TmuxSession: "tmux-1", ToolData: json.RawMessage(fullToolDataBlob)}
	var empty, full InstanceData
	applyRowToolDataSlow(&empty, &statedb.InstanceRow{ID: "row"})
	applyRowToolDataSlow(&full, r)
	if !reflect.DeepEqual(empty, InstanceData{}) {
		t.Fatalf("empty tool_data set fields: %+v", empty)
	}
	// Fields the helpers set must all be non-zero; every other field of
	// InstanceData comes from the row's columns and stays zero here.
	v := reflect.ValueOf(full)
	setByHelpers := 0
	for i := 0; i < v.NumField(); i++ {
		if !v.Field(i).IsZero() {
			setByHelpers++
		}
	}
	// The 28 schema values (the sandbox decoded) and the 41 per-key fields.
	const want = 28 + 41
	if setByHelpers != want {
		t.Errorf("full blob sets %d InstanceData fields, want %d: extend fullToolDataBlob for a new key", setByHelpers, want)
	}
}

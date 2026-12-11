package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func writeVoiceCurrentJSON(t *testing.T, dir string, pid int, on bool, phase, sessionID, title, profile, remote string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	nowMs := time.Now().UnixMilli()
	payload := map[string]any{
		"schema":      "claude-code-voice.state/v1",
		"on":          on,
		"mode":        phase,
		"phase":       phase,
		"phaseSince":  nowMs,
		"heartbeatMs": 10000,
		"updatedAt":   nowMs,
		"daemon":      map[string]any{"pid": pid},
		"target": map[string]any{
			"title":     title,
			"sessionId": sessionID,
			"profile":   profile,
			"remote":    remote,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "current.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeVoiceMirrorJSON(t *testing.T, dir, sessionID, title, profile, remote string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	nowMs := time.Now().UnixMilli()
	payload := map[string]any{
		"schema":      "claude-code-voice.mirror/v1",
		"relative":    true,
		"on":          true,
		"mode":        "listening",
		"phase":       "listening",
		"phaseSince":  nowMs,
		"heartbeatMs": 2000,
		"from":        "mac",
		"updatedAt":   nowMs,
		"target": map[string]any{
			"title":     title,
			"sessionId": sessionID,
			"profile":   profile,
			"remote":    remote,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mirror.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func marshalRowsToMaps(t *testing.T, rows []SessionRow) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal rows: %v", err)
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal rows: %v\n%s", err, raw)
	}
	return out
}

func TestSessionList_VoiceTarget(t *testing.T) {
	mkInstances := func() []*session.Instance {
		return []*session.Instance{
			{ID: "local-1", Title: "alpha", Tool: "claude"},
			{ID: "local-2", Title: "beta", Tool: "claude"},
			{ID: "remote-1", Title: "gamma", Tool: "claude", SSHHost: "Box-Sam"},
			{ID: "remote-2", Title: "delta", Tool: "claude", SSHHost: "agentbox"},
		}
	}
	cachedAll := func(insts []*session.Instance) map[*session.Instance]bool {
		m := make(map[*session.Instance]bool, len(insts))
		for _, inst := range insts {
			m[inst] = true
		}
		return m
	}

	t.Run("local_target_current_json", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeVoiceCurrentJSON(t, vdir, os.Getpid(), true, "listening", "local-1", "alpha", "", "")

		insts := mkInstances()
		rows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		for _, r := range rows {
			id := r["id"].(string)
			val, present := r["voice_target"]
			if id == "local-1" {
				if !present || val != true {
					t.Errorf("row %s: voice_target = %v (present=%v), want true", id, val, present)
				}
			} else if present {
				t.Errorf("row %s: unexpected voice_target = %v", id, val)
			}
		}
	})

	t.Run("local_target_profile_filter", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeVoiceCurrentJSON(t, vdir, os.Getpid(), true, "speaking", "local-1", "alpha", "work", "")

		insts := mkInstances()
		defaultRows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		for _, r := range defaultRows {
			if _, present := r["voice_target"]; present {
				t.Errorf("wrong profile row %s unexpectedly carries voice_target", r["id"])
			}
		}

		workRows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "work", insts, insts, cachedAll(insts), nil))
		if v, ok := workRows[0]["voice_target"]; !ok || v != true {
			t.Errorf("matching profile row local-1: voice_target = %v (present=%v), want true", v, ok)
		}
	})

	t.Run("local_target_title_only_no_match", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeVoiceCurrentJSON(t, vdir, os.Getpid(), true, "listening", "other-id", "alpha", "", "")

		insts := mkInstances()
		rows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		for _, r := range rows {
			if _, present := r["voice_target"]; present {
				t.Errorf("title-only match on row %s unexpectedly set voice_target", r["id"])
			}
		}
	})

	t.Run("local_target_mirror_json", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeVoiceMirrorJSON(t, vdir, "local-2", "beta", "default", "")

		insts := mkInstances()
		rows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		if v, ok := rows[1]["voice_target"]; !ok || v != true {
			t.Errorf("mirror local-2: voice_target = %v (present=%v), want true", v, ok)
		}
		if _, ok := rows[0]["voice_target"]; ok {
			t.Errorf("mirror local-1 unexpectedly carries voice_target")
		}
	})

	t.Run("remote_target_case_insensitive", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeVoiceCurrentJSON(t, vdir, os.Getpid(), true, "listening", "remote-1", "gamma", "", "box-sam")

		insts := mkInstances()
		// Add a local row with the same ID as the remote target to confirm remote target does not light local row.
		insts = append(insts, &session.Instance{ID: "remote-1", Title: "local-twin", Tool: "claude"})
		rows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		marked := 0
		for _, r := range rows {
			val, present := r["voice_target"]
			if r["id"] == "remote-1" && r["ssh_host"] == "Box-Sam" {
				if !present || val != true {
					t.Errorf("remote Box-Sam row: voice_target = %v (present=%v), want true", val, present)
				}
				marked++
			} else if present {
				t.Errorf("non-target row %s (ssh_host=%v) unexpectedly has voice_target=%v", r["id"], r["ssh_host"], val)
			}
		}
		if marked != 1 {
			t.Errorf("marked rows = %d, want 1", marked)
		}

		// Local target (remote == "") must never light a remote row.
		writeVoiceCurrentJSON(t, vdir, os.Getpid(), true, "listening", "remote-2", "delta", "", "")
		rows = marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		for _, r := range rows {
			if _, present := r["voice_target"]; present {
				t.Errorf("local target lit remote row %s", r["id"])
			}
		}
	})

	t.Run("duplicate_id_ambiguous_no_mark", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeVoiceCurrentJSON(t, vdir, os.Getpid(), true, "listening", "dup-1", "one", "", "")

		insts := []*session.Instance{
			{ID: "dup-1", Title: "one", Tool: "claude"},
			{ID: "dup-1", Title: "two", Tool: "claude"},
		}
		rows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		for _, r := range rows {
			if _, present := r["voice_target"]; present {
				t.Errorf("ambiguous duplicate row %v unexpectedly has voice_target", r)
			}
		}
	})

	t.Run("none_set_missing_dir_read_only", func(t *testing.T) {
		missingDir := filepath.Join(t.TempDir(), "does-not-exist")
		t.Setenv("CLAUDE_VOICE_STATE_DIR", missingDir)

		insts := mkInstances()
		rows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		for _, r := range rows {
			if _, present := r["voice_target"]; present {
				t.Errorf("missing voice dir: row %s has voice_target", r["id"])
			}
		}
		if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
			t.Errorf("missing voice dir was created (err=%v)", err)
		}
	})

	t.Run("corrupt_file_no_field_no_error", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		if err := os.WriteFile(filepath.Join(vdir, "current.json"), []byte(`{"schema":"claude-code-voice.state/v1","on":tr`), 0o600); err != nil {
			t.Fatal(err)
		}

		insts := mkInstances()
		rows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
		for _, r := range rows {
			if _, present := r["voice_target"]; present {
				t.Errorf("corrupt voice file: row %s has voice_target", r["id"])
			}
		}
	})

	t.Run("inactive_off_and_dead_pid", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			pid   int
			on    bool
			phase string
		}{
			{"on_false", os.Getpid(), false, "listening"},
			{"phase_off", os.Getpid(), true, "off"},
			{"dead_pid", 99999999, true, "listening"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				vdir := t.TempDir()
				t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
				writeVoiceCurrentJSON(t, vdir, tc.pid, tc.on, tc.phase, "local-1", "alpha", "", "")
				insts := mkInstances()
				rows := marshalRowsToMaps(t, LiveSessionRows(context.Background(), "default", insts, insts, cachedAll(insts), nil))
				for _, r := range rows {
					if _, present := r["voice_target"]; present {
						t.Errorf("%s: row %s unexpectedly has voice_target (pid=%d)", tc.name, r["id"], tc.pid)
					}
				}
			})
		}
	})
}

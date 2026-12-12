package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

func writeTestVoiceState(t *testing.T, dir string, pid int, on bool, phase, sessionID, title, profile, remote string) {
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

func TestBuildListJSON_VoiceTarget(t *testing.T) {
	insts := []*session.Instance{
		{ID: "loc-1", Title: "alpha", Tool: "claude"},
		{ID: "loc-2", Title: "beta", Tool: "claude"},
		{ID: "rem-1", Title: "gamma", Tool: "claude", SSHHost: "Box-Sam"},
		{ID: "rem-2", Title: "delta", Tool: "claude", SSHHost: "agentbox"},
	}
	cached := map[*session.Instance]bool{
		insts[0]: true,
		insts[1]: true,
		insts[2]: true,
		insts[3]: true,
	}

	decode := func(t *testing.T, raw []byte) map[string]map[string]any {
		t.Helper()
		var rows []map[string]any
		if err := json.Unmarshal(raw, &rows); err != nil {
			t.Fatalf("unmarshal: %v\n%s", err, raw)
		}
		byID := make(map[string]map[string]any, len(rows))
		for _, r := range rows {
			byID[r["id"].(string)] = r
		}
		return byID
	}

	t.Run("local_target", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeTestVoiceState(t, vdir, os.Getpid(), true, "listening", "loc-1", "alpha", "default", "")

		out, err := buildListJSON("default", insts, cached)
		if err != nil {
			t.Fatalf("buildListJSON: %v", err)
		}
		byID := decode(t, out)
		if v, ok := byID["loc-1"]["voice_target"]; !ok || v != true {
			t.Errorf("loc-1 voice_target = %v (present=%v), want true", v, ok)
		}
		for _, id := range []string{"loc-2", "rem-1", "rem-2"} {
			if v, ok := byID[id]["voice_target"]; ok {
				t.Errorf("%s unexpectedly carries voice_target=%v", id, v)
			}
		}
	})

	t.Run("remote_target_case_insensitive", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeTestVoiceState(t, vdir, os.Getpid(), true, "speaking", "rem-1", "gamma", "", "box-sam")

		out, err := buildListJSON("default", insts, cached)
		if err != nil {
			t.Fatalf("buildListJSON: %v", err)
		}
		byID := decode(t, out)
		if v, ok := byID["rem-1"]["voice_target"]; !ok || v != true {
			t.Errorf("rem-1 voice_target = %v (present=%v), want true", v, ok)
		}
		for _, id := range []string{"loc-1", "loc-2", "rem-2"} {
			if v, ok := byID[id]["voice_target"]; ok {
				t.Errorf("%s unexpectedly carries voice_target=%v", id, v)
			}
		}
	})

	t.Run("duplicate_id_no_mark", func(t *testing.T) {
		vdir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", vdir)
		writeTestVoiceState(t, vdir, os.Getpid(), true, "listening", "dup-1", "one", "", "")

		dups := []*session.Instance{
			{ID: "dup-1", Title: "one", Tool: "claude"},
			{ID: "dup-1", Title: "two", Tool: "claude"},
		}
		out, err := buildListJSON("default", dups, map[*session.Instance]bool{dups[0]: true, dups[1]: true})
		if err != nil {
			t.Fatalf("buildListJSON: %v", err)
		}
		var rows []map[string]any
		if err := json.Unmarshal(out, &rows); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		for _, r := range rows {
			if v, ok := r["voice_target"]; ok {
				t.Errorf("duplicate row %v unexpectedly carries voice_target=%v", r, v)
			}
		}
	})

	t.Run("none_set_and_corrupt_file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")
		t.Setenv("CLAUDE_VOICE_STATE_DIR", missing)
		out, err := buildListJSON("default", insts, cached)
		if err != nil {
			t.Fatalf("buildListJSON (missing): %v", err)
		}
		for id, r := range decode(t, out) {
			if v, ok := r["voice_target"]; ok {
				t.Errorf("missing dir: %s has voice_target=%v", id, v)
			}
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Errorf("missing voice dir was created (err=%v)", err)
		}

		corruptDir := t.TempDir()
		t.Setenv("CLAUDE_VOICE_STATE_DIR", corruptDir)
		if err := os.WriteFile(filepath.Join(corruptDir, "current.json"), []byte("{not valid json"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err = buildListJSON("default", insts, cached)
		if err != nil {
			t.Fatalf("buildListJSON (corrupt): %v", err)
		}
		for id, r := range decode(t, out) {
			if v, ok := r["voice_target"]; ok {
				t.Errorf("corrupt file: %s has voice_target=%v", id, v)
			}
		}
	})
}

func TestListJSON_VoiceTarget(t *testing.T) {
	parallelSubprocessTest(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	home := t.TempDir()
	tmuxDir := shortTempDir(t, "advt")
	baseEnv := []string{"TMUX_TMPDIR=" + tmuxDir}
	t.Cleanup(func() { testutil.KillTmuxServersUnder(tmuxDir) })

	run := func(extra []string, args ...string) (string, string) {
		t.Helper()
		env := append(append([]string{}, baseEnv...), extra...)
		stdout, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
		if code != 0 {
			t.Fatalf("%v: exit %d\nstdout: %s\nstderr: %s", args, code, stdout, stderr)
		}
		return stdout, stderr
	}

	// Seed local and remote SSH rows across two profiles.
	for _, s := range []struct {
		profile, title, sshHost string
	}{
		{"default", "local-alpha", ""},
		{"default", "local-beta", ""},
		{"default", "remote-sam", "Box-Sam"},
		{"default", "remote-agentbox", "agentbox"},
		{"work", "work-alpha", ""},
	} {
		if s.sshHost != "" {
			run(nil, "-p", s.profile, "add", "/srv/"+s.title, "--ssh", s.sshHost, "-t", s.title, "-c", "bash")
			continue
		}
		dir := filepath.Join(home, "proj", s.title)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		run(nil, "-p", s.profile, "add", dir, "-t", s.title, "-c", "bash")
	}

	decode := func(t *testing.T, out string) []map[string]any {
		t.Helper()
		var rows []map[string]any
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatalf("unmarshal list --json: %v\n%s", err, out)
		}
		return rows
	}

	// Collect generated session IDs by title.
	allInit, _ := run([]string{"CLAUDE_VOICE_STATE_DIR=" + filepath.Join(t.TempDir(), "empty")}, "list", "--all", "--json")
	idByTitle := map[string]string{}
	for _, r := range decode(t, allInit) {
		idByTitle[r["title"].(string)] = r["id"].(string)
	}
	for _, title := range []string{"local-alpha", "local-beta", "remote-sam", "remote-agentbox", "work-alpha"} {
		if idByTitle[title] == "" {
			t.Fatalf("missing seeded session %q in %v", title, idByTitle)
		}
	}

	modes := []struct {
		name string
		env  []string
	}{
		{"registry", nil},
		{"legacy", []string{envCoreRegistry + "=0"}},
	}

	assertOnlyMarked := func(t *testing.T, rows []map[string]any, wantTitle string) {
		t.Helper()
		found := false
		for _, r := range rows {
			title := r["title"].(string)
			val, present := r["voice_target"]
			if title == wantTitle {
				if !present || val != true {
					t.Errorf("row %q: voice_target = %v (present=%v), want true", title, val, present)
				}
				found = true
			} else if present {
				t.Errorf("row %q unexpectedly has voice_target = %v", title, val)
			}
		}
		if wantTitle != "" && !found {
			t.Errorf("expected row %q not found in output", wantTitle)
		}
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("local_target", func(t *testing.T) {
				vdir := t.TempDir()
				writeTestVoiceState(t, vdir, os.Getpid(), true, "listening", idByTitle["local-alpha"], "local-alpha", "", "")
				env := append(append([]string{}, mode.env...), "CLAUDE_VOICE_STATE_DIR="+vdir)

				out, _ := run(env, "-p", "default", "list", "--json")
				assertOnlyMarked(t, decode(t, out), "local-alpha")

				allOut, _ := run(env, "list", "--all", "--json")
				assertOnlyMarked(t, decode(t, allOut), "local-alpha")

				entries, err := os.ReadDir(vdir)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 1 || entries[0].Name() != "current.json" {
					t.Errorf("voice state dir modified; entries = %v", entries)
				}
			})

			t.Run("local_target_profile_filter", func(t *testing.T) {
				vdir := t.TempDir()
				writeTestVoiceState(t, vdir, os.Getpid(), true, "listening", idByTitle["work-alpha"], "work-alpha", "work", "")
				env := append(append([]string{}, mode.env...), "CLAUDE_VOICE_STATE_DIR="+vdir)

				defOut, _ := run(env, "-p", "default", "list", "--json")
				assertOnlyMarked(t, decode(t, defOut), "")

				workOut, _ := run(env, "-p", "work", "list", "--json")
				assertOnlyMarked(t, decode(t, workOut), "work-alpha")

				allOut, _ := run(env, "list", "--all", "--json")
				assertOnlyMarked(t, decode(t, allOut), "work-alpha")
			})

			t.Run("remote_target_case_insensitive", func(t *testing.T) {
				vdir := t.TempDir()
				writeTestVoiceState(t, vdir, os.Getpid(), true, "speaking", idByTitle["remote-sam"], "remote-sam", "", "box-sam")
				env := append(append([]string{}, mode.env...), "CLAUDE_VOICE_STATE_DIR="+vdir)

				out, _ := run(env, "-p", "default", "list", "--json")
				assertOnlyMarked(t, decode(t, out), "remote-sam")

				allOut, _ := run(env, "list", "--all", "--json")
				assertOnlyMarked(t, decode(t, allOut), "remote-sam")
			})

			t.Run("none_set", func(t *testing.T) {
				missing := filepath.Join(t.TempDir(), "no-voice-dir")
				env := append(append([]string{}, mode.env...), "CLAUDE_VOICE_STATE_DIR="+missing)

				out, stderr := run(env, "-p", "default", "list", "--json")
				if stderr != "" {
					t.Errorf("unexpected stderr: %q", stderr)
				}
				assertOnlyMarked(t, decode(t, out), "")

				allOut, stderr := run(env, "list", "--all", "--json")
				if stderr != "" {
					t.Errorf("unexpected stderr on --all: %q", stderr)
				}
				assertOnlyMarked(t, decode(t, allOut), "")

				if _, err := os.Stat(missing); !os.IsNotExist(err) {
					t.Errorf("missing voice dir was created (err=%v)", err)
				}
			})

			t.Run("corrupt_file", func(t *testing.T) {
				vdir := t.TempDir()
				corrupt := []byte(`{"schema":"claude-code-voice.state/v1","on":tr`)
				p := filepath.Join(vdir, "current.json")
				if err := os.WriteFile(p, corrupt, 0o600); err != nil {
					t.Fatal(err)
				}
				env := append(append([]string{}, mode.env...), "CLAUDE_VOICE_STATE_DIR="+vdir)

				out, stderr := run(env, "-p", "default", "list", "--json")
				if stderr != "" {
					t.Errorf("unexpected stderr: %q", stderr)
				}
				assertOnlyMarked(t, decode(t, out), "")

				allOut, stderr := run(env, "list", "--all", "--json")
				if stderr != "" {
					t.Errorf("unexpected stderr on --all: %q", stderr)
				}
				assertOnlyMarked(t, decode(t, allOut), "")

				after, err := os.ReadFile(p)
				if err != nil || string(after) != string(corrupt) {
					t.Errorf("corrupt file changed: err=%v content=%q", err, after)
				}
			})
		})
	}
}

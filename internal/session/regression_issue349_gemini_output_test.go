package session

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression for #349: `session output` returned empty (or an error) for
// Gemini CLI sessions: there was no disk-scan recovery when the stored
// GeminiSessionID was missing or stale, no graceful empty result for gemini,
// and the "✦" prompt line was not recognised when parsing pane text.
func TestRegression_Issue349_GeminiLastResponseRecovery(t *testing.T) {
	const onDiskID = "34934934-aaaa-4bbb-8ccc-349349349349"
	cases := []struct {
		name        string
		storedID    string
		writeOnDisk bool
		wantContent string
	}{
		{"issue349 no stored id, session on disk", "", true, "ANSWER-349"},
		{"issue349 stale stored id, session on disk", "deadbeef-0000-4000-8000-000000000000", true, "ANSWER-349"},
		{"issue349 nothing on disk is a graceful empty reply", "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			geminiConfigDirOverride = t.TempDir()
			t.Cleanup(func() { geminiConfigDirOverride = "" })
			project := t.TempDir()

			if tc.writeOnDisk {
				dir := GetGeminiSessionsDir(project)
				if dir == "" {
					t.Fatal("GetGeminiSessionsDir returned empty")
				}
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				body := `{"sessionId":"` + onDiskID + `","startTime":"2026-01-01T10:00:00.000Z","lastUpdated":"2026-01-01T10:05:00.000Z",` +
					`"messages":[{"id":"1","type":"user","content":"question"},{"id":"2","type":"gemini","content":"ANSWER-349"}]}`
				name := "session-2026-01-01T10-00-" + onDiskID[:8] + ".json"
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			inst := &Instance{ID: "gemini-349", Title: "gemini-349", Tool: "gemini", ProjectPath: project, GeminiSessionID: tc.storedID}
			resp, err := inst.GetLastResponseBestEffort()
			if err != nil {
				t.Fatalf("GetLastResponseBestEffort: %v (want a reply, never an error, for gemini)", err)
			}
			if resp == nil {
				t.Fatal("GetLastResponseBestEffort returned nil response")
			}
			if resp.Tool != "gemini" {
				t.Errorf("Tool = %q, want gemini", resp.Tool)
			}
			if resp.Content != tc.wantContent {
				t.Errorf("Content = %q, want %q", resp.Content, tc.wantContent)
			}
		})
	}
}

// Regression for #349: the Gemini pane parser must stop at every prompt
// marker Gemini draws, including "✦", instead of swallowing earlier output.
func TestRegression_Issue349_ParseGeminiOutputPromptMarkers(t *testing.T) {
	for _, marker := range []string{">", ">>>", "$", "❯", "➜", "gemini>", "✦"} {
		t.Run("marker "+marker, func(t *testing.T) {
			pane := "OLD REPLY\n" + marker + "\nNEW REPLY line 1\nNEW REPLY line 2\n\n"
			resp, err := parseGeminiOutput(pane)
			if err != nil {
				t.Fatalf("parseGeminiOutput: %v", err)
			}
			if want := "NEW REPLY line 1\nNEW REPLY line 2"; resp.Content != want {
				t.Fatalf("Content = %q, want %q (prompt %q must bound the reply)", resp.Content, want, marker)
			}
		})
	}
}

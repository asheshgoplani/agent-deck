package session

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression for #1671: the handoff transcript resolver built the path only
// from the Linux cwd encoding, so a transcript Claude filed under a
// differently-encoded project dir (WSL UNC form, Windows drive form) was never
// found; it now shares resolveClaudeTranscriptPath's UUID-glob fallback.
//
// The cross-harness export itself is exact-path only since then (see
// TestBuildClaudeToCodexHandoffPrompt_RejectsDifferentlyEncodedTranscript);
// the best-effort resolvers below are the ones that keep the fallback.
func TestRegression_Issue1671_TranscriptResolverUsesUUIDFallback(t *testing.T) {
	resolvers := []struct {
		name    string
		resolve func(*Instance) string
	}{
		{"ClaudeTranscriptPathForInstance", ClaudeTranscriptPathForInstance},
		{"locateHandoffTranscript", locateHandoffTranscript},
	}
	encodings := []struct {
		name        string
		projectPath string
		// projectDir is the projects/ subdirectory Claude wrote to; "" means
		// the same encoding agent-deck derives from projectPath.
		projectDir string
		sessionID  string
	}{
		{"issue1671 WSL UNC encoding", "/home/user/proj", "--wsl-localhost-Ubuntu-home-user-proj", "16710001-aaaa-4bbb-8ccc-000000000001"},
		{"issue1671 Windows drive encoding", "/mnt/d/proj", "D--proj", "16710002-aaaa-4bbb-8ccc-000000000002"},
		{"exact encoding still resolves", "/home/user/exact", "", "16710003-aaaa-4bbb-8ccc-000000000003"},
	}
	for _, r := range resolvers {
		for _, enc := range encodings {
			t.Run(r.name+"/"+enc.name, func(t *testing.T) {
				claudeDir := t.TempDir()
				t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
				ClearUserConfigCache()
				t.Cleanup(ClearUserConfigCache)

				dirName := enc.projectDir
				if dirName == "" {
					dirName = ConvertToClaudeDirName(enc.projectPath)
				}
				want := filepath.Join(claudeDir, "projects", dirName, enc.sessionID+".jsonl")
				if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
					t.Fatal(err)
				}
				line := `{"sessionId":"` + enc.sessionID + `","type":"user","message":{"role":"user","content":"hi"}}` + "\n"
				if err := os.WriteFile(want, []byte(line), 0o644); err != nil {
					t.Fatal(err)
				}

				inst := &Instance{
					ID:              "inst-1671",
					Title:           "handoff-1671",
					ProjectPath:     enc.projectPath,
					Tool:            "claude",
					ClaudeSessionID: enc.sessionID,
				}
				if got := r.resolve(inst); got != want {
					t.Fatalf("%s = %q, want the transcript on disk %q", r.name, got, want)
				}
			})
		}
	}
}

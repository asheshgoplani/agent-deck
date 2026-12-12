package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// claudeCodeProjectDirName is the test's own statement of Claude Code's
// projects/ naming: every byte that is not an ASCII letter, digit or '-'
// becomes '-'. It is the oracle, kept independent of the product helper.
func claudeCodeProjectDirName(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// Regression for #61: agent-deck encoded a project path for Claude's
// projects/ directory by replacing only '/' with '-', while Claude Code
// replaces every non-alphanumeric byte. For a project such as
// "Code cloud/!Project" the transcript directory was never found, so the
// analytics panel and `session output` stayed on "Loading" forever. Every
// instance-level transcript lookup must find a transcript Claude wrote, for
// paths with spaces, punctuation, dots and underscores.
func TestRegression_Issue61_TranscriptLookupUsesClaudeDirEncoding(t *testing.T) {
	cases := []struct {
		name string
		rel  string
	}{
		{"space_and_bang", filepath.Join("Code cloud", "!Project")},
		{"dots", "my.app.v2"},
		{"underscore", "under_score_dir"},
		{"mixed", filepath.Join("a b", "c.d_e", "f+g@h")},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)

			project := filepath.Join(home, tc.rel)
			if err := os.MkdirAll(project, 0o755); err != nil {
				t.Fatal(err)
			}
			resolved := project
			if r, err := filepath.EvalSymlinks(project); err == nil {
				resolved = r
			}
			claudeDir := filepath.Join(home, ".claude", "projects", claudeCodeProjectDirName(resolved))
			if err := os.MkdirAll(claudeDir, 0o755); err != nil {
				t.Fatal(err)
			}
			id := fmt.Sprintf("6161616%d-0000-4000-8000-000000000061", i)
			reply := "REPLY FOR " + tc.name
			body := fmt.Sprintf(`{"type":"assistant","cwd":%q,"sessionId":%q,"timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n",
				resolved, id, reply)
			want := filepath.Join(claudeDir, id+".jsonl")
			if err := os.WriteFile(want, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			// Known session id: the analytics / preview path.
			inst := NewInstance("enc-"+tc.name, project)
			inst.Tool = "claude"
			inst.ClaudeSessionID = id
			if got := inst.GetJSONLPath(); got != want {
				t.Errorf("GetJSONLPath() = %q, want %q", got, want)
			}

			// Stale session id: the disk scan of the project's directory
			// must still find the transcript Claude wrote.
			stale := NewInstance("enc-stale-"+tc.name, project)
			stale.Tool = "claude"
			stale.ClaudeSessionID = "99999999-9999-4999-8999-999999999999"
			gotID, resp := stale.findLatestClaudeTranscriptOnDisk()
			if resp == nil {
				t.Fatalf("disk scan found no transcript under %s for project %q", claudeDir, project)
			}
			if gotID != id || resp.Content != reply {
				t.Errorf("disk scan = (%s, %q), want (%s, %q)", gotID, resp.Content, id, reply)
			}
		})
	}
}

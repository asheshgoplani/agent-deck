package session

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// matchThenErrorReader returns one chunk that contains the "sessionId"
// marker and then fails, like a disk that goes bad part way through a file.
type matchThenErrorReader struct {
	chunks [][]byte
	err    error
}

func (r *matchThenErrorReader) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, r.err
	}
	n := copy(p, r.chunks[0])
	r.chunks[0] = r.chunks[0][n:]
	if len(r.chunks[0]) == 0 {
		r.chunks = r.chunks[1:]
	}
	return n, nil
}

// A copy whose first part holds the marker but whose later part cannot be
// read must count as unreadable, not as a good copy to resume from (#3326,
// Codex round-5 note on PR 3331).
func TestIssue3326_ReadErrorAfterMatchIsReported(t *testing.T) {
	errDisk := errors.New("input/output error")
	r := &matchThenErrorReader{
		chunks: [][]byte{
			[]byte(`{"type":"user","sessionId":"abc"}` + "\n"),
			[]byte(`{"type":"assistant"}` + "\n"),
		},
		err: errDisk,
	}
	has, err := readerHasConversationData(r)
	if !errors.Is(err, errDisk) {
		t.Fatalf("readerHasConversationData() err = %v, want the later read error %v (has=%v)", err, errDisk, has)
	}
	if has {
		t.Fatalf("readerHasConversationData() has = true with a read error, want false")
	}
}

// The full-file read must not change the plain answers, including a marker
// that only shows up in a later read or is split across two reads.
func TestIssue3326_ScanToEOFKeepsPlainAnswers(t *testing.T) {
	cases := []struct {
		name   string
		chunks []string
		want   bool
	}{
		{"marker", []string{`{"sessionId":"abc"}` + "\n" + `{"type":"assistant"}` + "\n"}, true},
		{"no marker", []string{`{"type":"system"}` + "\n"}, false},
		{"empty", nil, false},
		{"marker in a later read", []string{`{"type":"system"}` + "\n", `{"sessionId":"abc"}` + "\n", `{"type":"assistant"}` + "\n"}, true},
		{"marker split across reads", []string{`{"type":"user","sess`, `ionId":"abc"}` + "\n"}, true},
		{"no marker across reads", []string{`{"type":"user","sess`, `ion":"abc"}` + "\n"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &matchThenErrorReader{err: io.EOF}
			for _, ch := range c.chunks {
				r.chunks = append(r.chunks, []byte(ch))
			}
			has, err := readerHasConversationData(r)
			if err != nil || has != c.want {
				t.Fatalf("readerHasConversationData(%q) = %v, %v; want %v, nil", c.chunks, has, err, c.want)
			}
		})
	}
}

// sessionHasConversationData still returns at the first match (round-1
// review). That is safe only because a read error after the match gives the
// same answer: true, the "safe fallback to --resume". This pins that answer
// with a line past the scanner's 1 MiB limit after the marker line.
func TestIssue3326_SessionHasConversationDataLaterReadErrorStaysResume(t *testing.T) {
	tmpDir := t.TempDir()
	projectsDir := filepath.Join(tmpDir, "projects", "-test-project")
	if err := os.MkdirAll(projectsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", tmpDir)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	inst := NewInstance("later-read-error", "/test/project")
	inst.Tool = "claude"

	sessionID := "later-read-error"
	content := `{"type":"user","sessionId":"later-read-error"}` + "\n" +
		strings.Repeat("x", 2<<20) + "\n"
	if err := os.WriteFile(filepath.Join(projectsDir, sessionID+".jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if !sessionHasConversationData(inst, sessionID) {
		t.Fatal("sessionHasConversationData = false for a marker followed by an unreadable line; want true (resume)")
	}
}

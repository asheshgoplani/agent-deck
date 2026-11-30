package session

import (
	"errors"
	"io"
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

// The full-file read must not change the plain answers.
func TestIssue3326_ScanToEOFKeepsPlainAnswers(t *testing.T) {
	cases := []struct {
		name string
		data string
		want bool
	}{
		{"marker", `{"sessionId":"abc"}` + "\n" + `{"type":"assistant"}` + "\n", true},
		{"no marker", `{"type":"system"}` + "\n", false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &matchThenErrorReader{chunks: [][]byte{[]byte(c.data)}, err: io.EOF}
			has, err := readerHasConversationData(r)
			if err != nil || has != c.want {
				t.Fatalf("readerHasConversationData(%q) = %v, %v; want %v, nil", c.data, has, err, c.want)
			}
		})
	}
}

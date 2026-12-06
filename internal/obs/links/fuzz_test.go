package links

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// storedURLRe is the only shape a stored link URL may have: rebuilt from
// lowercase owner, repo and number (and a review id), nothing copied.
var storedURLRe = regexp.MustCompile(
	`^https://github\.com/[a-z0-9][a-z0-9-]{0,38}/[a-z0-9._-]{1,100}/(pull|issues)/[1-9][0-9]{0,9}(#pullrequestreview-[1-9][0-9]*)?$`)

var knownKinds = map[ErrorKind]bool{ErrAPI: true, ErrRateLimit: true, ErrAuth: true, ErrTool: true}

// checkResult asserts a pass found only well-formed metadata: every link
// is a canonical rebuilt URL consistent with its parts, every error an
// enum kind with a positive count.
func checkResult(t *testing.T, res *result) {
	t.Helper()
	for key, l := range res.links {
		if key != l.URL || !storedURLRe.MatchString(l.URL) {
			t.Fatalf("stored link %q (key %q) is not a canonical GitHub URL", l.URL, key)
		}
		if l.Number <= 0 || l.Owner != strings.ToLower(l.Owner) || l.Repo != strings.ToLower(l.Repo) {
			t.Fatalf("link parts %+v not normalised", l.parsedLink)
		}
		if !strings.HasPrefix(l.URL, "https://github.com/"+l.Owner+"/"+l.Repo+"/") ||
			!strings.Contains(l.URL, "/"+strconv.FormatInt(l.Number, 10)) {
			t.Fatalf("link URL %q does not match its parts %+v", l.URL, l.parsedLink)
		}
	}
	for kind, a := range res.errors {
		if !knownKinds[kind] || a.count <= 0 {
			t.Fatalf("error %q count %d", kind, a.count)
		}
	}
}

// seedLines adds every fixture line plus hostile edge cases.
func seedLines(f *testing.F) {
	for _, name := range []string{"claude.jsonl", "codex.jsonl", "pi.jsonl"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			f.Fatal(err)
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
		for sc.Scan() {
			f.Add(append([]byte(nil), sc.Bytes()...))
		}
	}
	for _, s := range []string{
		"", "{", `"`, `\`, "https://", "github.com/", "://github.com/",
		`https://github.com/a/b/pull/1\`,
		`https://evil.example/?u=https://github.com/a/b/pull/1`,
		`https://user@github.com/a/b/pull/1`,
		`https://github.com:443/a/b/pull/1`,
		`https://github.com.evil/a/b/pull/1`,
		`HTTPS://WWW.GITHUB.COM/A/B/PULL/1#pullrequestreview-99999999999999999999`,
		`{"timestamp":"` + "\xff" + `","x":"https://github.com/a/b/issues/0"}`,
		`{"type":"system","subtype":"api_error","error":{"status":429}}`,
		`{"isApiErrorMessage":true,"apiErrorStatus":401}`,
		`{"type":"event_msg","payload":{"type":"error","message":"403 PROMPT-SECRET-7f3a"}}`,
		`{"type":"message","message":{"role":"toolResult","isError":true}}`,
	} {
		f.Add([]byte(s))
	}
}

// FuzzHandleLine feeds one arbitrary JSONL record to every line handler:
// no panic, and only canonical metadata comes out.
func FuzzHandleLine(f *testing.F) {
	seedLines(f)
	f.Fuzz(func(t *testing.T, line []byte) {
		for _, h := range []lineHandler{claudeErrors, codexErrors, piErrors} {
			res := newResult()
			handleLine(line, h, res)
			checkResult(t, res)
		}
	})
}

// FuzzScanJSONL runs the byte-offset scanner over arbitrary file contents:
// it never panics, never returns an offset past the data or before where
// it started, and stops at a line boundary.
func FuzzScanJSONL(f *testing.F) {
	seedLines(f)
	f.Add([]byte("a\nb\n\n{\"x\":1}\ntorn"))
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "t.jsonl")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		res := newResult()
		end, err := scanJSONL(context.Background(), file, 0, claudeErrors, res)
		if err != nil {
			t.Fatalf("scanJSONL: %v", err)
		}
		if end < 0 || end > int64(len(data)) || (end > 0 && data[end-1] != '\n') {
			t.Fatalf("end offset %d of %d bytes is not a line boundary", end, len(data))
		}
		if bytes.Contains(data[end:], []byte("\n")) {
			t.Fatalf("complete line left after offset %d", end)
		}
		checkResult(t, res)
	})
}

// FuzzScanDocument runs the Gemini document reader over arbitrary bytes:
// no panic, and an error never quotes the document.
func FuzzScanDocument(f *testing.F) {
	data, err := os.ReadFile(filepath.Join("testdata", "gemini.json"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(data)
	for _, s := range []string{"", "{", "[]", `{"messages":[`, `{"messages":[]}x`, `{"messages":[{"type":"error","content":"PROMPT-SECRET-7f3a"}]}`, `{"a":{"b":[1,2,{"c":"d"}]},"messages":[]}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, doc []byte) {
		path := filepath.Join(t.TempDir(), "session-1.json")
		if err := os.WriteFile(path, doc, 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		res := newResult()
		if err := scanDocument(context.Background(), file, res); err != nil {
			if bytes.Contains(doc, []byte(fixtureSecret)) && strings.Contains(err.Error(), fixtureSecret) {
				t.Fatalf("error quotes the document: %v", err)
			}
			return
		}
		checkResult(t, res)
	})
}

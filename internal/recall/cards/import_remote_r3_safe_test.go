package cards

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/recall/store"
)

// Review claude-r3 (regression test from the reviewer PoC): mutate an exported stream line by line.
func remoteR3Stream(t *testing.T, mut func(m map[string]any)) string {
	t.Helper()
	src, _ := indexed(t)
	var stream bytes.Buffer
	if _, err := Export(&stream, src, time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimRight(stream.String(), "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		mut(m)
		b, _ := json.Marshal(m)
		out = append(out, string(b))
	}
	return strings.Join(out, "\n") + "\n"
}

func remoteR3Open(t *testing.T) *store.Store {
	dst, err := store.Open(filepath.Join(t.TempDir(), "recall.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dst.Close)
	return dst
}

func TestImportRemote_HostUIDBidiRefused(t *testing.T) {
	s := remoteR3Stream(t, func(m map[string]any) {
		if m["kind"] == KindHeader {
			m["host_uid"] = "abc‮def"
		}
	})
	_, err := Import(strings.NewReader(s), remoteR3Open(t), "lab", time.Now())
	if !errors.Is(err, ErrUnsafeHostUID) {
		t.Fatalf("want ErrUnsafeHostUID, got %v", err)
	}
}

func TestImportRemote_NativeIDWithESCSkippedNotRewritten(t *testing.T) {
	s := remoteR3Stream(t, func(m map[string]any) {
		if id, ok := m["native_id"].(string); ok {
			m["native_id"] = id + "\x1b[2J"
		}
	})
	dst := remoteR3Open(t)
	res, err := Import(strings.NewReader(s), dst, "lab", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("res=%+v", res)
	if res.Sessions != 0 || res.Cards != 0 || res.Artifacts != 0 {
		t.Fatalf("rows with a control in native_id were imported: %+v", res)
	}
	var n int
	if err := dst.R.QueryRow(`SELECT COUNT(*) FROM session WHERE native_id LIKE '%' || char(27) || '%' OR native_id LIKE '%[2J%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("native ids stored raw or rewritten: %d", n)
	}
}

func TestImportRemote_DisplayTextCleanedEverywhere(t *testing.T) {
	const evil = "x\x1b]52;c;cHduZWQ=\a\u009b2J‮\x1b]8;;http://e\a link\x1b]8;;\ay"
	s := remoteR3Stream(t, func(m map[string]any) {
		switch m["kind"] {
		case KindSession:
			for _, k := range []string{"repo", "branch", "title", "title_src", "model"} {
				m[k] = evil
			}
		case KindCard:
			for _, k := range []string{"title", "hints", "tags", "summary", "preview"} {
				m[k] = evil + "\nline2"
			}
		case KindArtifact:
			m["body"] = evil
		}
	})
	dst := remoteR3Open(t)
	res, err := Import(strings.NewReader(s), dst, "lab", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.Sessions == 0 || res.Cards == 0 {
		t.Fatalf("nothing imported: %+v", res)
	}
	rows, err := dst.R.Query(`SELECT repo||branch||title||title_src||model FROM session WHERE digest_only=1
		UNION ALL SELECT title||hints||tags||summary||preview FROM card
		UNION ALL SELECT body FROM artifact`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(v, "\x1b\a\u009b‮") || strings.Contains(v, "]52") || strings.Contains(v, "http://e") {
			t.Fatalf("stored text keeps control or junk: %q", v)
		}
	}
}

package cards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/recall/query"
	"github.com/asheshgoplani/agent-deck/internal/recall/store"
)

// Review claude-r2 F2: `recall pull <remote>` imports the remote's card
// stream, and recall pull, search, show and list print what it stored (the
// host_uid as "card from <uid>", titles, summaries). The stream comes from
// another machine: a host_uid with controls is refused, display text is
// cleaned before it is stored, lines whose keys carry controls are skipped.
func hostileStream(t *testing.T, hostUID func(string) string, title func(string) string) string {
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
		switch m["kind"] {
		case KindHeader:
			m["host_uid"] = hostUID(m["host_uid"].(string))
		case KindSession, KindCard:
			if s, ok := m["title"].(string); ok {
				m["title"] = title(s)
			} else {
				m["title"] = title("")
			}
		}
		b, _ := json.Marshal(m)
		out = append(out, string(b))
	}
	return strings.Join(out, "\n") + "\n"
}

const hostileSeq = "\x1b]52;c;cHduZWQ=\a\x1b[2J"

func TestImport_RemoteStreamWithControls(t *testing.T) {
	open := func() *store.Store {
		dst, err := store.Open(filepath.Join(t.TempDir(), "recall.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(dst.Close)
		return dst
	}

	evilHost := hostileStream(t, func(string) string { return "host" + hostileSeq }, func(s string) string { return s })
	if _, err := Import(strings.NewReader(evilHost), open(), "lab", time.Now()); !errors.Is(err, ErrUnsafeHostUID) {
		t.Fatalf("a host_uid with controls: err = %v, want ErrUnsafeHostUID", err)
	}

	evilTitles := hostileStream(t, func(string) string { return "remote-host-1" }, func(string) string { return "title" + hostileSeq })
	dst := open()
	res, err := Import(strings.NewReader(evilTitles), dst, "lab", time.Now())
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Sessions == 0 {
		t.Fatalf("nothing imported: %+v", res)
	}
	rows, err := query.New(dst, "").Sessions(context.Background(), query.Filters{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no stored sessions")
	}
	for _, r := range rows {
		if strings.ContainsAny(r.Title, "\x1b\a") || strings.Contains(r.Title, "]52") || r.Title != "title" {
			t.Fatalf("stored title = %q, want %q", r.Title, "title")
		}
	}
}

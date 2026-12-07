package session

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// orderedSyncRemote is a remote whose legacy `list --json` order is a fixed
// listing, as state.db gives it: by sort order, ties in the order the rows
// were stored, not by id. Every row has the same created_at, so nothing but
// the remote's own listing order can put the ties in place.
type orderedSyncRemote struct {
	mu      sync.Mutex
	journal string
	listing []orderedSyncEntry
	old     bool
}

type orderedSyncEntry struct {
	id    string
	order int
}

// rows is the listing as a sync remote sends it: each row with its order and
// its rank, the place among the listed rows of the same order. The rank goes
// through JSON, as it does on the wire.
func (f *orderedSyncRemote) rows(t *testing.T) []RemoteSyncRow {
	rank := map[int]int{}
	out := make([]RemoteSyncRow, 0, len(f.listing))
	for _, e := range f.listing {
		raw := fmt.Sprintf(`{"id":%q,"title":"title %s","path":"/p/%s","group":"g%d","tool":"shell","status":"stopped","created_at":"2026-01-01T00:00:00Z","order":%d,"rank":%d}`,
			e.id, e.id, e.id, e.order, e.order, rank[e.order])
		rank[e.order]++
		var row RemoteSyncRow
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Errorf("row %s: %v", e.id, err)
		}
		out = append(out, row)
	}
	return out
}

func (f *orderedSyncRemote) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, len(f.listing))
	for i, e := range f.listing {
		ids[i] = e.id
	}
	return ids
}

func (f *orderedSyncRemote) fn(t *testing.T) func(context.Context, ...string) ([]byte, []byte, error) {
	return func(_ context.Context, args ...string) ([]byte, []byte, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		rows := f.rows(t)
		if !slices.Contains(args, RemoteSyncFlag) {
			out, err := json.Marshal(remoteSyncInfos(rows))
			return out, nil, err
		}
		if f.old {
			return nil, nil, errors.New(oldRemoteSyncRejection)
		}
		fs := flag.NewFlagSet("list", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.Bool("json", false, "")
		fs.Bool("sync", false, "")
		fs.Bool("stats", false, "")
		scope := fs.String("scope", "all", "")
		cursor := fs.String("cursor", "", "")
		page := fs.String("page", "", "")
		limit := fs.Int("limit", 0, "")
		if err := fs.Parse(args[1:]); err != nil {
			return nil, nil, fmt.Errorf("ssh command failed: exit status 2: %w", err)
		}
		env, err := RemoteSyncAnswer(f.journal, rows, RemoteSyncRequest{Scope: *scope, Cursor: *cursor, Page: *page, Limit: *limit})
		if err != nil {
			return nil, nil, err
		}
		env.Counts = RemoteSyncCounts{Active: len(rows)}
		out, err := json.Marshal(env)
		return append(out, '\n'), nil, err
	}
}

// QA-2: a sync remote's rows must come back in the order its legacy
// `list --json` lists them, after a full sync, after a delta that removes
// and adds rows, and from the saved state of a later process. 64 rows over
// three sort orders, ids not in listing order, all created in the same
// second.
func TestRemoteSync_KeepsLegacyListingOrder(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := &orderedSyncRemote{journal: filepath.Join(t.TempDir(), RemoteSyncJournalName)}
	for o := 0; o < 3; o++ {
		for i := 0; i < 64; i++ {
			if i%3 == o {
				f.listing = append(f.listing, orderedSyncEntry{id: fmt.Sprintf("s%02d", (i*37)%64), order: o})
			}
		}
	}
	runner := func(name string) *SSHRunner {
		return &SSHRunner{name: name, Host: "user@" + name, Profile: "default", AgentDeckPath: "agent-deck", lastStderr: &lastStderrBox{}, fetchSessionsFn: f.fn(t)}
	}

	// The legacy listing, through the client's own legacy path.
	f.old = true
	legacy := mustSync(t, runner("legacy-box"), RemoteSyncScopeAll)
	f.old = false
	if !legacy.Wire.Legacy || !slices.Equal(syncIDs(legacy.Sessions), f.ids()) {
		t.Fatalf("legacy listing: wire=%+v ids=%v, want %v", legacy.Wire, syncIDs(legacy.Sessions), f.ids())
	}

	r := runner("sync-box")
	res := mustSync(t, r, RemoteSyncScopeAll)
	if res.Wire.Legacy || !res.Wire.Full {
		t.Fatalf("first sync: wire %+v, want a full sync reply", res.Wire)
	}
	if got := syncIDs(res.Sessions); !slices.Equal(got, f.ids()) {
		t.Fatalf("full sync order differs from the legacy list\n got: %s\nwant: %s", strings.Join(got, " "), strings.Join(f.ids(), " "))
	}

	// Delta: drop a row in the middle of order 1, add one at the end of it.
	f.mu.Lock()
	for i, e := range f.listing {
		if e.order == 1 && i > 30 {
			f.listing = slices.Delete(f.listing, i, i+1)
			break
		}
	}
	last1 := slices.IndexFunc(f.listing, func(e orderedSyncEntry) bool { return e.order == 2 })
	f.listing = slices.Insert(f.listing, last1, orderedSyncEntry{id: "s00new", order: 1})
	f.mu.Unlock()
	res = mustSync(t, r, RemoteSyncScopeAll)
	if res.Wire.Full {
		t.Fatalf("second sync: wire %+v, want a delta", res.Wire)
	}
	if got := syncIDs(res.Sessions); !slices.Equal(got, f.ids()) {
		t.Fatalf("delta sync order differs from the legacy list\n got: %s\nwant: %s", strings.Join(got, " "), strings.Join(f.ids(), " "))
	}

	// A later process paints from the saved state in the same order.
	resetRemoteSyncMemory()
	cached, ok := runner("sync-box").CachedSyncSessions(RemoteSyncScopeAll)
	if !ok {
		t.Fatal("no saved state for sync-box")
	}
	if got := syncIDs(cached.Sessions); !slices.Equal(got, f.ids()) {
		t.Fatalf("saved state order differs from the legacy list\n got: %s\nwant: %s", strings.Join(got, " "), strings.Join(f.ids(), " "))
	}
}

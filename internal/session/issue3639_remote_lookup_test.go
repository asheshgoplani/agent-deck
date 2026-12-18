package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// #3639 rework 9: the fork-origin lookup asks for superseded rows too, with
// no cursor, and never touches the sync slot.
func TestIssue3639_LookupSessionsIncludesSuperseded(t *testing.T) {
	var calls [][]string
	r := &SSHRunner{lastStderr: &lastStderrBox{}, fetchSessionsFn: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		calls = append(calls, append([]string(nil), args...))
		return []byte(`{"sync":1,"scope":"all","sessions":[` +
			`{"id":"origin-a","title":"base","status":"stopped","archived":true,"superseded_by":"origin-b","order":0},` +
			`{"id":"origin-b","title":"x\u001b]52;c;cGF5\u0007","status":"stopped","archived":true,"superseded_by":"bad id;rm","supersedes":"origin-a","order":0}` +
			`],"removed":[]}` + "\n"), nil, nil
	}}
	rows, err := r.LookupSessions(context.Background(), []string{"origin-a", "origin-b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %v, want one request", calls)
	}
	args := calls[0]
	for _, want := range []string{"--sync", "--focus", "origin-a,origin-b", RemoteIncludeSupersededFlag} {
		if !slices.Contains(args, want) {
			t.Fatalf("args %v lack %q", args, want)
		}
	}
	if slices.Contains(args, "--cursor") {
		t.Fatalf("lookup sent a cursor: %v", args)
	}
	if len(rows) != 2 || string(rows[0].SupersededBy) != "origin-b" {
		t.Fatalf("rows = %+v, want origin-a superseded by origin-b", rows)
	}
	if rows[1].SupersededBy != "" {
		t.Fatalf("malformed superseded_by kept: %q", rows[1].SupersededBy)
	}
	if strings.Contains(rows[1].Title, "\x1b") {
		t.Fatalf("title not cleaned: %q", rows[1].Title)
	}
}

// A remote without --sync answers from `list --json --include-superseded`.
func TestIssue3639_LookupSessionsLegacyRemote(t *testing.T) {
	var calls [][]string
	r := &SSHRunner{lastStderr: &lastStderrBox{}, fetchSessionsFn: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if slices.Contains(args, RemoteSyncFlag) {
			return nil, nil, errors.New("flag provided but not defined: -sync")
		}
		return []byte(`[{"id":"origin-a","title":"base","status":"stopped","archived":true,"superseded_by":"origin-b"}]`), nil, nil
	}}
	rows, err := r.LookupSessions(context.Background(), []string{"origin-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || !slices.Equal(calls[1], []string{"list", "--json", RemoteIncludeSupersededFlag}) {
		t.Fatalf("calls = %v", calls)
	}
	if len(rows) != 1 || string(rows[0].SupersededBy) != "origin-b" {
		t.Fatalf("rows = %+v", rows)
	}
}

// A rejected --include-superseded is an error: the caller records nothing.
func TestIssue3639_LookupSessionsRejectedFlagIsError(t *testing.T) {
	r := &SSHRunner{lastStderr: &lastStderrBox{}, fetchSessionsFn: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		return nil, nil, errors.New("flag provided but not defined: -include-superseded")
	}}
	if _, err := r.LookupSessions(context.Background(), []string{"origin-a"}); err == nil {
		t.Fatal("want an error")
	}
}

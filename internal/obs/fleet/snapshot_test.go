package fleet_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

var testNow = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// Strings that must never leave the box in a default snapshot. Each is put
// into a free-form or path field of the fixture report.
const (
	secretTitle   = "TITLE-PRIVATE-4b1e"
	secretDesc    = "PROMPT-TEXT-please-refactor-9d2c"
	secretGroup   = "GROUP-PRIVATE-77aa"
	secretBranch  = "BRANCH-PRIVATE-31f0"
	secretUser    = "secretuser"
	secretKey     = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	secretSigKey  = "SHA256:SIGNAL-KEY-FINGERPRINT-c0ffee"
	secretLinkURL = "https://github.com/acme/api/pull/12?token=URL-SECRET-1"
)

func ptrTime(t time.Time) *time.Time { return &t }

// fixtureReport is a stats.Report carrying private strings in every field
// the snapshot must drop or reduce.
func fixtureReport() *stats.Report {
	today := &stats.TokenWindow{Input: 100, Output: 50, CacheRead: 10, CacheWrite: 5, Events: 3, CostMicrodollars: 1500}
	week := &stats.TokenWindow{Input: 1000, Output: 500, CacheRead: 100, CacheWrite: 50, Events: 30, CostMicrodollars: 15000}
	five := 42.5
	return &stats.Report{
		Schema:      stats.SchemaV1,
		Box:         "boxa",
		Profile:     "default",
		GeneratedAt: testNow,
		Sessions: []stats.Session{
			{
				ID: "s-1", Title: secretTitle + " " + secretKey, Tool: "claude", Group: secretGroup, Account: "acme",
				ProjectPath: "/home/" + secretUser + "/src/work/api", Status: "running",
				StatusSince: ptrTime(testNow.Add(-5 * time.Minute)), Substate: "permission",
				Description: secretDesc, WorkingOn: secretDesc + " on " + secretBranch, Branch: secretBranch,
				LastActivity: ptrTime(testNow.Add(-time.Minute)),
				Usage:        stats.Usage{Known: true, Today: today, Last7: week},
				Billing:      stats.BillingEstimate,
				Limit:        &stats.Limit{FiveHourPct: &five},
				Links:        []stats.Link{{Kind: "pr", Owner: "acme", Repo: "api", Number: 12, URL: secretLinkURL, FirstSeen: testNow}},
				Errors:       []stats.ErrorCount{{Kind: "rate_limit", Count: 2, FirstAt: testNow.Add(-time.Hour), LastAt: testNow}},
			},
			{
				ID: "s-2", Title: "plain", Tool: "antigravity", ProjectPath: "/srv/" + secretUser + "/deep/tree/lab",
				Status: "idle", Usage: stats.Usage{}, Billing: stats.BillingUnknown,
			},
		},
		Totals: stats.Totals{Sessions: 2, WithUsage: 1, WithoutUsage: 1, Usage: stats.Usage{Known: true, Today: today, Last7: week}},
		Status: stats.StatusBreakdown{Counts: []stats.StatusCount{{Status: "running", Sessions: 1}, {Status: "idle", Sessions: 1}}},
		Security: &stats.Security{
			LastRunAt: ptrTime(testNow.Add(-2 * time.Minute)),
			Counts:    stats.SecurityCounts{High: 1, Warn: 2, Info: 3},
			Unsafe: []stats.SecuritySignal{{Kind: "ssh_key", Key: secretSigKey, Severity: "high", Change: "new",
				FirstSeen: testNow.Add(-time.Hour), LastSeen: testNow}},
			Signals: []stats.SecuritySignal{{Kind: "ssh_key", Key: secretSigKey, Severity: "high"}},
		},
	}
}

// Golden privacy test: every leaf field of the snapshot has a known
// privacy class, and the list matches the reviewed golden file, so adding
// a field without a class (or without review) fails here.
func TestSnapshotPrivacyClasses(t *testing.T) {
	valid := map[string]bool{
		fleet.ClassMetadata: true, fleet.ClassNumber: true, fleet.ClassTime: true,
		fleet.ClassPathClass: true, fleet.ClassOwnerRedacted: true, fleet.ClassContainer: true,
	}
	fields := fleet.PrivacyFields()
	require.NotEmpty(t, fields)
	var lines []string
	for _, f := range fields {
		require.Truef(t, valid[f.Class], "field %s has no valid privacy class (%q)", f.Path, f.Class)
		lines = append(lines, f.Path+" "+f.Class)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "privacy_classes.golden"))
	require.NoError(t, err)
	require.Equal(t, strings.TrimSpace(string(want)), strings.Join(lines, "\n"),
		"snapshot fields changed: classify the new field and update testdata/privacy_classes.golden after review")
}

// No map or interface type may appear anywhere in the snapshot: an
// allow-list needs fixed fields.
func TestSnapshotHasNoFreeFormTypes(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(rt reflect.Type, path string) {
		for rt.Kind() == reflect.Pointer || rt.Kind() == reflect.Slice {
			rt = rt.Elem()
		}
		require.NotEqualf(t, reflect.Map, rt.Kind(), "%s is a map", path)
		require.NotEqualf(t, reflect.Interface, rt.Kind(), "%s is an interface", path)
		if rt.Kind() != reflect.Struct || rt == reflect.TypeOf(time.Time{}) || seen[rt] {
			return
		}
		seen[rt] = true
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			require.Truef(t, f.IsExported(), "%s.%s is unexported", path, f.Name)
			require.NotEmptyf(t, f.Tag.Get("privacy"), "%s.%s has no privacy tag", path, f.Name)
			walk(f.Type, path+"."+f.Name)
		}
	}
	walk(reflect.TypeOf(fleet.Snapshot{}), "Snapshot")
}

// The default snapshot carries none of the free text, no full path, no
// user name, no URL and no signal key; numbers and kinds survive.
func TestSnapshotDefaultDropsPrivateText(t *testing.T) {
	snap := fleet.FromReport(fixtureReport(), fleet.Options{Home: "/home/" + secretUser})
	data, err := json.Marshal(snap)
	require.NoError(t, err)
	out := string(data)
	for _, s := range []string{secretTitle, secretDesc, secretGroup, secretBranch, secretUser, secretKey, secretSigKey, "URL-SECRET", "https://", "/home/", "/srv/"} {
		require.NotContains(t, out, s)
	}
	require.Equal(t, fleet.SnapshotSchemaV1, snap.Schema)
	require.Equal(t, "boxa", snap.Box)
	require.Equal(t, "default", snap.Profile)
	require.True(t, snap.TakenAt.Equal(testNow))
	require.False(t, snap.TitlesIncluded)
	require.Len(t, snap.Sessions, 2)
	s := snap.Sessions[0]
	require.Equal(t, "s-1", s.ID)
	require.Equal(t, "claude", s.Tool)
	require.Equal(t, "running", s.Status)
	require.Equal(t, "acme", s.Account)
	require.Equal(t, "~/…/work/api", s.Project)
	require.Empty(t, s.Title)
	require.Empty(t, s.Group)
	require.Empty(t, s.Branch)
	require.NotNil(t, s.Usage.Today)
	require.Equal(t, int64(100), s.Usage.Today.Input)
	require.Equal(t, int64(15000), s.Usage.Last7.CostMicrodollars)
	require.Equal(t, []fleet.Link{{Kind: "pr", Repo: "acme/api", Number: 12}}, s.Links)
	require.Len(t, s.Errors, 1)
	require.Equal(t, "rate_limit", s.Errors[0].Kind)
	require.Equal(t, int64(2), s.Errors[0].Count)
	require.NotNil(t, s.Limit)
	require.InDelta(t, 42.5, *s.Limit.FiveHourPct, 0.001)

	// Unknown usage stays unknown, never zero.
	require.False(t, snap.Sessions[1].Usage.Known)
	require.Nil(t, snap.Sessions[1].Usage.Today)
	require.Equal(t, "/…/tree/lab", snap.Sessions[1].Project)

	require.Equal(t, 2, snap.Totals.Sessions)
	require.Equal(t, int64(1000), snap.Totals.Usage.Last7.Input)
	require.Len(t, snap.Totals.ByStatus, 2)
	require.NotNil(t, snap.Security)
	require.Equal(t, 1, snap.Security.High)
	require.Len(t, snap.Security.Unsafe, 1)
	require.Equal(t, "ssh_key", snap.Security.Unsafe[0].Kind)
	require.Equal(t, "high", snap.Security.Unsafe[0].Severity)
}

// With snapshot_titles on, titles, groups and branches are carried but
// scrubbed: a key-shaped string in a title is redacted.
func TestSnapshotTitlesOptInScrubbed(t *testing.T) {
	snap := fleet.FromReport(fixtureReport(), fleet.Options{Home: "/home/" + secretUser, Titles: true})
	require.True(t, snap.TitlesIncluded)
	s := snap.Sessions[0]
	require.Contains(t, s.Title, secretTitle)
	require.NotContains(t, s.Title, secretKey)
	require.Equal(t, secretGroup, s.Group)
	require.Equal(t, secretBranch, s.Branch)
	data, err := json.Marshal(snap)
	require.NoError(t, err)
	require.NotContains(t, string(data), secretKey)
	require.NotContains(t, string(data), secretUser)
}

// "working on" is built from the session description, which an auto-namer
// may have taken from the first prompt. The scrubber keeps ordinary prose,
// so it never goes into a snapshot, not even with snapshot_titles on.
func TestSnapshotNeverCarriesWorkingOnOrDescription(t *testing.T) {
	for _, titles := range []bool{false, true} {
		snap := fleet.FromReport(fixtureReport(), fleet.Options{Home: "/home/" + secretUser, Titles: titles})
		data, err := json.Marshal(snap)
		require.NoError(t, err)
		require.NotContainsf(t, string(data), secretDesc, "titles=%v", titles)
		require.NotContainsf(t, string(data), `"working_on"`, "titles=%v", titles)
	}
}

func TestProjectClass(t *testing.T) {
	home := "/home/u"
	for _, tc := range []struct{ path, want string }{
		{"", ""},
		{"/home/u", "~"},
		{"/home/u/", "~"},
		{"/home/u/api", "~/api"},
		{"/home/u/src/api", "~/src/api"},
		{"/home/u/a/b/src/api", "~/…/src/api"},
		{"/home/user2/src/api", "/home/…/src/api"},
		// Another account's home never shows its user name.
		{"/home/user2", "/home/…"},
		{"/home/user2/api", "/home/…/api"},
		{"/home/user2/a/b/c", "/home/…/…/b/c"},
		{"/Users/bob", "/Users/…"},
		{"/Users/bob/api", "/Users/…/api"},
		{"/home", "/home"},
		{"/srv/x/y/z", "/…/y/z"},
		{"/srv", "/srv"},
		{"/", "/"},
		{"relative/path/x", "…/path/x"},
		{"/home/u/../../etc/passwd", "/etc/passwd"},
	} {
		require.Equalf(t, tc.want, fleet.ProjectClass(home, tc.path), "path %q", tc.path)
	}
	// No home known: never "~", only the last two segments.
	require.Equal(t, "/home/…/src/api", fleet.ProjectClass("", "/home/u/src/api"))
	require.Equal(t, "/home/…", fleet.ProjectClass("", "/home/u"))
}

// The snapshot file is written atomically with mode 0600 and reads back
// equal; an existing 0644 file ends up 0600.
func TestWriteSnapshotPrivateAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "obs", "snapshot.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("{}"), 0o644))
	require.NoError(t, os.Chmod(path, 0o644))

	snap := fleet.FromReport(fixtureReport(), fleet.Options{Home: "/home/" + secretUser})
	require.NoError(t, fleet.WriteSnapshot(path, snap))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1, "temp file left behind")

	back, err := fleet.ReadSnapshot(path)
	require.NoError(t, err)
	require.Equal(t, snap.Box, back.Box)
	require.Equal(t, len(snap.Sessions), len(back.Sessions))
	require.True(t, back.TakenAt.Equal(snap.TakenAt))
}

func TestParseSnapshotValidates(t *testing.T) {
	for name, body := range map[string]string{
		"not json":     "{",
		"wrong schema": `{"schema":"agent-deck.stats/v1","box":"a","taken_at":"2026-12-06T12:00:00Z"}`,
		"no box":       `{"schema":"agent-deck.snapshot/v1","taken_at":"2026-12-06T12:00:00Z"}`,
		"bad box":      `{"schema":"agent-deck.snapshot/v1","box":"../../etc","taken_at":"2026-12-06T12:00:00Z"}`,
		"no time":      `{"schema":"agent-deck.snapshot/v1","box":"a"}`,
		"array":        `[]`,
	} {
		_, err := fleet.ParseSnapshot([]byte(body))
		require.Errorf(t, err, "%s accepted", name)
	}
	snap, err := fleet.ParseSnapshot([]byte(`{"schema":"agent-deck.snapshot/v1","box":"a-1.b_c","profile":"default","taken_at":"2026-12-06T12:00:00Z","future_field":1}`))
	require.NoError(t, err, "unknown fields are ignored within v1")
	require.Equal(t, "a-1.b_c", snap.Box)
}

// BoxName turns any host name into one ParseSnapshot accepts, so the local
// snapshot of a box with a long or odd host name still reads back.
func TestBoxNameAlwaysParses(t *testing.T) {
	long := strings.Repeat("a", 80) + ".example.com"
	for _, tc := range []struct{ host, want string }{
		{"boxa", "boxa"},
		{"box-a.tail1234.ts.net", "box-a.tail1234.ts.net"},
		{"", "local"},
		{"  ", "local"},
		{"my box", "my-box"},
		{"-lead", "lead"},
		{"häst", "h-st"},
		{"___", "local"},
		{long, strings.Repeat("a", 64)},
	} {
		got := fleet.BoxName(tc.host)
		require.Equalf(t, tc.want, got, "host %q", tc.host)
		_, err := fleet.ParseSnapshot([]byte(`{"schema":"agent-deck.snapshot/v1","box":"` + got + `","taken_at":"2026-12-06T12:00:00Z"}`))
		require.NoErrorf(t, err, "host %q -> %q", tc.host, got)
	}
}

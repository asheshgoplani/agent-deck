package fleet_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/security"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

const promptProse = "please refactor the billing module and keep the tests"

// Secret-shaped values that match the id character set: the allow-list
// refuses them too (anything the trace scrubber would redact).
var (
	secretGH  = "ghp_" + strings.Repeat("A1b2C3d4E5", 3) + "f6G7h8"
	secretAnt = "sk-ant-api03-" + strings.Repeat("Zy9Xw8Vu7T", 4)
	secretAWS = "AKIA" + "ABCDEFGHIJKLMNOP"
)

// validSnapshotJSON is a small snapshot every field of which passes the
// allow-list; the hostile cases below change one field each.
func validSnapshotMap() map[string]any {
	return map[string]any{
		"schema":   fleet.SnapshotSchemaV1,
		"box":      "boxz",
		"profile":  "default",
		"taken_at": "2026-12-06T12:00:00Z",
		"collect":  map[string]any{"duration_ms": 12, "problems": []string{"security"}},
		"sessions": []any{map[string]any{
			"id": "s-1", "tool": "claude", "status": "running", "account": "acme", "billing": "estimate",
			"project": "~/src/api", "status_since": "2026-12-06T11:00:00Z",
			"usage":  map[string]any{"known": true, "today": map[string]any{"input": 1, "unpriced_tokens": 2}},
			"limit":  map[string]any{"five_hour_pct": 12.5},
			"links":  []any{map[string]any{"kind": "pr", "repo": "acme/api", "number": 12}},
			"errors": []any{map[string]any{"kind": "rate_limit", "count": 1, "last_at": "2026-12-06T11:00:00Z"}},
		}},
		"totals": map[string]any{"sessions": 1, "by_status": []any{map[string]any{"status": "running", "sessions": 1}}},
		"security": map[string]any{"high": 1, "unsafe": []any{
			map[string]any{"kind": "listen_port", "severity": "high", "change": "new",
				"first_seen": "2026-12-06T11:00:00Z", "last_seen": "2026-12-06T11:00:00Z"},
		}},
	}
}

func session0(m map[string]any) map[string]any { return m["sessions"].([]any)[0].(map[string]any) }

func reasonOf(t *testing.T, err error) string {
	t.Helper()
	var rej *fleet.RejectError
	require.Truef(t, errors.As(err, &rej), "error %v is not a RejectError", err)
	require.Containsf(t, fleet.RejectReasons(), rej.Reason, "reason %q not in the fixed set", rej.Reason)
	return rej.Reason
}

// Every string of a snapshot is held to a strict allow-list when it is
// read: one bad field rejects the whole file with a fixed reason, and the
// error never echoes what the file held.
func TestParseSnapshotRejectsHostileFields(t *testing.T) {
	data, err := json.Marshal(validSnapshotMap())
	require.NoError(t, err)
	_, err = fleet.ParseSnapshot(data)
	require.NoError(t, err, "the base snapshot must be valid")

	bidi := "s\u202e1"
	cases := map[string]func(m map[string]any){
		"profile prose":      func(m map[string]any) { m["profile"] = promptProse },
		"id with space":      func(m map[string]any) { session0(m)["id"] = "s 1" },
		"id with bidi":       func(m map[string]any) { session0(m)["id"] = bidi },
		"id too long":        func(m map[string]any) { session0(m)["id"] = strings.Repeat("a", 129) },
		"tool control":       func(m map[string]any) { session0(m)["tool"] = "claude\x1b[31m" },
		"status not enum":    func(m map[string]any) { session0(m)["status"] = "hacked" },
		"billing not enum":   func(m map[string]any) { session0(m)["billing"] = promptProse },
		"account prose":      func(m map[string]any) { session0(m)["account"] = promptProse },
		"project absolute":   func(m map[string]any) { session0(m)["project"] = "/etc/passwd" },
		"project three segs": func(m map[string]any) { session0(m)["project"] = "~/a/b/c" },
		"project dotdot":     func(m map[string]any) { session0(m)["project"] = "~/../x" },
		"link kind":          func(m map[string]any) { session0(m)["links"].([]any)[0].(map[string]any)["kind"] = "commit" },
		"link repo prose":    func(m map[string]any) { session0(m)["links"].([]any)[0].(map[string]any)["repo"] = promptProse },
		"link number neg":    func(m map[string]any) { session0(m)["links"].([]any)[0].(map[string]any)["number"] = -1 },
		"error kind prose":   func(m map[string]any) { session0(m)["errors"].([]any)[0].(map[string]any)["kind"] = promptProse },
		"error count neg":    func(m map[string]any) { session0(m)["errors"].([]any)[0].(map[string]any)["count"] = -5 },
		"tokens negative":    func(m map[string]any) { session0(m)["usage"].(map[string]any)["today"].(map[string]any)["input"] = -1 },
		"limit negative":     func(m map[string]any) { session0(m)["limit"].(map[string]any)["five_hour_pct"] = -3.5 },
		"time is prose":      func(m map[string]any) { session0(m)["status_since"] = promptProse },
		"taken_at prose":     func(m map[string]any) { m["taken_at"] = promptProse },
		"totals negative":    func(m map[string]any) { m["totals"].(map[string]any)["sessions"] = -100 },
		"by_status not enum": func(m map[string]any) {
			m["totals"].(map[string]any)["by_status"].([]any)[0].(map[string]any)["status"] = promptProse
		},
		"severity not enum": func(m map[string]any) {
			m["security"].(map[string]any)["unsafe"].([]any)[0].(map[string]any)["severity"] = "critical"
		},
		"signal kind prose": func(m map[string]any) {
			m["security"].(map[string]any)["unsafe"].([]any)[0].(map[string]any)["kind"] = promptProse
		},
		"change not enum": func(m map[string]any) {
			m["security"].(map[string]any)["unsafe"].([]any)[0].(map[string]any)["change"] = promptProse
		},
		"security count neg": func(m map[string]any) { m["security"].(map[string]any)["high"] = -1 },
		"collect problem":    func(m map[string]any) { m["collect"].(map[string]any)["problems"] = []string{promptProse} },
		"collect duration":   func(m map[string]any) { m["collect"].(map[string]any)["duration_ms"] = -1 },
		"box path":           func(m map[string]any) { m["box"] = "../../etc" },
		"schema":             func(m map[string]any) { m["schema"] = "agent-deck.stats/v1" },
		"wrong type for id":  func(m map[string]any) { session0(m)["id"] = map[string]any{"x": promptProse} },
		"tool not a harness": func(m map[string]any) { session0(m)["tool"] = "notatool" },
		"tool secret":        func(m map[string]any) { session0(m)["tool"] = secretGH },
		"profile secret":     func(m map[string]any) { m["profile"] = secretAnt },
		"account secret":     func(m map[string]any) { session0(m)["account"] = secretAWS },
		"id secret":          func(m map[string]any) { session0(m)["id"] = secretGH },
		"repo secret": func(m map[string]any) {
			session0(m)["links"].([]any)[0].(map[string]any)["repo"] = "acme/" + secretGH
		},
		"project secret seg": func(m map[string]any) { session0(m)["project"] = "~/src/" + secretGH },
		"tokens float string": func(m map[string]any) {
			session0(m)["usage"].(map[string]any)["today"].(map[string]any)["input"] = promptProse
		},
	}
	for name, mutate := range cases {
		m := validSnapshotMap()
		mutate(m)
		data, err := json.Marshal(m)
		require.NoError(t, err)
		snap, err := fleet.ParseSnapshot(data)
		require.Errorf(t, err, "%s: accepted", name)
		require.Nilf(t, snap, "%s: a rejected snapshot must not be returned", name)
		reasonOf(t, err)
		for _, leak := range []string{"refactor", "hacked", "critical", "commit", "\x1b", "\u202e", "passwd", secretGH, secretAnt, secretAWS, "notatool"} {
			require.NotContainsf(t, err.Error(), leak, "%s: error echoes file content", name)
		}
	}
	for name, raw := range map[string]string{"not json": "{", "array": "[]", "null": "null", "empty": ""} {
		_, err := fleet.ParseSnapshot([]byte(raw))
		require.Errorf(t, err, "%s accepted", name)
		reasonOf(t, err)
	}
}

// The local snapshot is held to the same allow-list when it is written: a
// value outside it fails the write and nothing is written.
func TestWriteSnapshotValidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "obs", "snapshot.json")
	snap := fleet.FromReport(fixtureReport(), fleet.Options{Home: "/home/" + secretUser})
	snap.Sessions[0].Tool = promptProse
	err := fleet.WriteSnapshot(path, snap)
	require.Error(t, err)
	require.Equal(t, fleet.ReasonInvalidField, reasonOf(t, err))
	require.NotContains(t, err.Error(), "refactor")
	_, statErr := os.Lstat(path)
	require.True(t, os.IsNotExist(statErr), "an invalid snapshot was written")
}

// FromReport maps enum values it does not know to "unknown" rather than
// copying them, so a stored oddity never makes a snapshot of free text.
func TestFromReportNormalizesEnums(t *testing.T) {
	r := fixtureReport()
	r.Sessions[0].Status = promptProse
	r.Status.Counts[0].Status = promptProse
	r.Sessions[0].Billing = promptProse
	snap := fleet.FromReport(r, fleet.Options{})
	data, err := json.Marshal(snap)
	require.NoError(t, err)
	require.NotContains(t, string(data), "refactor")
	require.Equal(t, "unknown", snap.Sessions[0].Status)
	require.NoError(t, fleet.Validate(snap))
}

// Titles, "working on", descriptions, group names, branch names and
// substates are never fields of the snapshot, and there is no opt-in.
func TestSnapshotHasNoFreeTextFields(t *testing.T) {
	forbidden := map[string]bool{"title": true, "group": true, "branch": true, "titles_included": true,
		"working_on": true, "description": true, "substate": true}
	for _, f := range fleet.PrivacyFields() {
		leaf := f.Path[strings.LastIndex(f.Path, ".")+1:]
		require.Falsef(t, forbidden[leaf], "snapshot field %s carries free text", f.Path)
		require.NotEqualf(t, "owner_redacted", f.Class, "field %s is owner_redacted", f.Path)
	}
	_, ok := reflect.TypeOf(fleet.Options{}).FieldByName("Titles")
	require.False(t, ok, "fleet.Options still has a Titles opt-in")
	snap := fleet.FromReport(fixtureReport(), fleet.Options{Home: "/home/" + secretUser})
	data, err := json.Marshal(snap)
	require.NoError(t, err)
	for _, s := range []string{secretTitle, secretDesc, secretGroup, secretBranch, `"substate"`, `"title"`} {
		require.NotContains(t, string(data), s)
	}
}

// Tokens carry the unpriced token count of the stats record.
func TestSnapshotCarriesUnpricedTokens(t *testing.T) {
	r := fixtureReport()
	r.Sessions[0].Usage.Last7.UnpricedTokens = 77
	snap := fleet.FromReport(r, fleet.Options{})
	require.Equal(t, int64(77), snap.Sessions[0].Usage.Last7.UnpricedTokens)
}

// The project path class is "~/<last two segments>" under the box's own
// home and "(outside-home)" for anything else; segment characters outside
// the allow-list become "_". Every class it returns passes Validate.
func TestProjectClassHomeOrOutside(t *testing.T) {
	home := "/home/u"
	for _, tc := range []struct{ path, want string }{
		{"", ""},
		{"/home/u", "~"},
		{"/home/u/", "~"},
		{"/home/u/api", "~/api"},
		{"/home/u/src/api", "~/src/api"},
		{"/home/u/a/b/src/api", "~/src/api"},
		{"/home/u/My Project/x", "~/My_Project/x"},
		{"/home/u/src/\x1b[31m\u202e", "~/src/__31m_"},
		{"/home/u/src/ghp_" + strings.Repeat("A1b2C3", 6), "~/src/_redacted_"},
		{"/home/u/projectsandmoreprojects/longnamesthatarenotsecrets", "~/projectsandmoreprojects/longnamesthatarenotsecrets"},
		{"/home/user2/src/api", "(outside-home)"},
		{"/home/uu/src", "(outside-home)"},
		{"/home/user2", "(outside-home)"},
		{"/srv/x/y/z", "(outside-home)"},
		{"/", "(outside-home)"},
		{"relative/path/x", "(outside-home)"},
		{"/home/u/../../etc/passwd", "(outside-home)"},
		{"/home/u/../user2/x", "(outside-home)"},
	} {
		got := fleet.ProjectClass(home, tc.path)
		require.Equalf(t, tc.want, got, "path %q", tc.path)
		s := &fleet.Snapshot{Schema: fleet.SnapshotSchemaV1, Box: "boxa", Profile: "default", TakenAt: testNow,
			Sessions: []fleet.SnapshotSession{{ID: "s", Tool: "claude", Status: "idle", Billing: "unknown", Project: got}}}
		require.NoErrorf(t, fleet.Validate(s), "class %q of %q does not validate", got, tc.path)
	}
	for _, h := range []string{"", "/", "relative"} {
		require.Equalf(t, "(outside-home)", fleet.ProjectClass(h, "/home/u/src/api"), "home %q", h)
	}
}

// WriteSnapshot makes the obs dir 0700 (tightening an existing one) and
// refuses a symlinked obs dir.
func TestWriteSnapshotObsDir(t *testing.T) {
	snap := fleet.FromReport(fixtureReport(), fleet.Options{Home: "/home/" + secretUser})

	dir := filepath.Join(t.TempDir(), "obs")
	require.NoError(t, os.Mkdir(dir, 0o755))
	require.NoError(t, os.Chmod(dir, 0o755))
	require.NoError(t, fleet.WriteSnapshot(filepath.Join(dir, "snapshot.json"), snap))
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "existing obs dir not tightened")

	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "obs")
	require.NoError(t, os.Symlink(target, link))
	err = fleet.WriteSnapshot(filepath.Join(link, "snapshot.json"), snap)
	require.Error(t, err)
	require.Equal(t, fleet.ReasonSymlink, reasonOf(t, err))
	entries, err := os.ReadDir(target)
	require.NoError(t, err)
	require.Empty(t, entries, "wrote through a symlinked obs dir")
}

// LoadDir refuses a symlinked directory, and rejects symlinked files and
// files others can read or write, each with a fixed reason. A file name
// that is not a plain box name is not echoed.
func TestLoadDirRefusesLinksAndWidePerms(t *testing.T) {
	dir := t.TempDir()
	writeSnap(t, dir, "boxok.json", boxSnapshot("boxok", testNow, 1, false))
	writeSnap(t, dir, "wide.json", boxSnapshot("boxw", testNow, 1, false))
	require.NoError(t, os.Chmod(filepath.Join(dir, "wide.json"), 0o644))
	writeSnap(t, dir, "gw.json", boxSnapshot("boxg", testNow, 1, false))
	require.NoError(t, os.Chmod(filepath.Join(dir, "gw.json"), 0o620))
	outside := t.TempDir()
	writeSnap(t, outside, "x.json", boxSnapshot("boxx", testNow, 1, false))
	require.NoError(t, os.Symlink(filepath.Join(outside, "x.json"), filepath.Join(dir, "link.json")))
	hostile := validSnapshotMap()
	hostile["profile"] = promptProse
	data, err := json.Marshal(hostile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hostile.json"), data, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, promptProse+".json"), []byte("{"), 0o600))

	snaps, problems, err := fleet.LoadDir(dir)
	require.NoError(t, err)
	require.Len(t, snaps, 1)
	require.Equal(t, "boxok", snaps[0].Box)
	got := map[string]string{}
	for _, p := range problems {
		require.Contains(t, fleet.RejectReasons(), p.Reason)
		got[p.File] = p.Reason
	}
	require.Equal(t, map[string]string{
		"wide.json":      fleet.ReasonBadPermissions,
		"gw.json":        fleet.ReasonBadPermissions,
		"link.json":      fleet.ReasonSymlink,
		"hostile.json":   fleet.ReasonInvalidField,
		"(invalid-name)": fleet.ReasonNotJSON,
	}, got)

	v := fleet.Merge(nil, snaps, problems, testNow, fleet.DefaultStaleAfter)
	require.Equal(t, 1, v.Totals.Boxes, "rejected files must not count")
	require.Equal(t, 1, v.Totals.Sessions)
	for _, f := range []stats.Format{stats.FormatJSON, stats.FormatText, stats.FormatMarkdown} {
		var buf bytes.Buffer
		require.NoError(t, fleet.Render(&buf, v, f))
		require.NotContains(t, buf.String(), "refactor")
	}

	link := filepath.Join(t.TempDir(), "fleet")
	require.NoError(t, os.Symlink(dir, link))
	_, _, err = fleet.LoadDir(link)
	require.Error(t, err, "a symlinked fleet dir was read")
	require.Equal(t, fleet.ReasonSymlink, reasonOf(t, err))
}

// When this box's own record cannot be built, the fleet view shows the
// local box as an error with a fixed reason; no cached snapshot stands in.
func TestFleetLocalErrorBox(t *testing.T) {
	other := boxSnapshot("boxb", testNow, 2, false)
	v := fleet.Merge(nil, []*fleet.Snapshot{other}, nil, testNow, fleet.DefaultStaleAfter)
	v.AddLocalError("boxa", "default", fleet.ReasonLocalBuildFailed)
	var local *fleet.Box
	for i := range v.Boxes {
		if v.Boxes[i].Local {
			local = &v.Boxes[i]
		}
	}
	require.NotNil(t, local)
	require.Equal(t, fleet.ReasonLocalBuildFailed, local.Error)
	require.Equal(t, 0, local.Sessions)
	require.Equal(t, 2, v.Totals.Sessions)
	var buf bytes.Buffer
	require.NoError(t, fleet.Render(&buf, v, stats.FormatText))
	require.Contains(t, buf.String(), "error: "+fleet.ReasonLocalBuildFailed)
}

// FromReport keeps no secret-shaped id: the tool becomes its harness name
// (custom for anything not built in), and an account slot, profile or link
// repo the allow-list would refuse becomes "unknown", so the snapshot is
// still written and still valid.
func TestFromReportMapsToolsAndSecretShapedIDs(t *testing.T) {
	r := fixtureReport()
	r.Profile = secretAnt
	r.Sessions[0].Tool = secretGH
	r.Sessions[0].Account = secretAWS
	r.Sessions[1].Tool = "Claude "
	r.Sessions[0].Links = []stats.Link{{Kind: "pr", Owner: "acme", Repo: secretGH, Number: 3}}
	snap := fleet.FromReport(r, fleet.Options{})
	require.NoError(t, fleet.Validate(snap))
	require.Equal(t, "custom", snap.Sessions[0].Tool)
	require.Equal(t, "claude", snap.Sessions[1].Tool)
	require.Equal(t, "unknown", snap.Sessions[0].Account)
	require.Equal(t, "unknown", snap.Profile)
	require.Equal(t, "unknown", snap.Sessions[0].Links[0].Repo)
	data, err := json.Marshal(snap)
	require.NoError(t, err)
	for _, sec := range []string{secretGH, secretAnt, secretAWS} {
		require.NotContains(t, string(data), sec)
	}
}

// This box's live record always stands for this box: a fleet copy under the
// same box name and profile never replaces it, even when dated later (clock
// skew or a hand-made file), and when the live record failed, such a copy
// is left out instead of shown next to the error row.
func TestLocalRecordOwnsItsBox(t *testing.T) {
	local := boxSnapshot("boxa", testNow, 1, false)
	future := boxSnapshot("boxa", testNow.Add(4*time.Minute), 9, false)
	v := fleet.Merge(local, []*fleet.Snapshot{future}, nil, testNow, fleet.DefaultStaleAfter)
	require.Len(t, v.Boxes, 1)
	require.True(t, v.Boxes[0].Local)
	require.Equal(t, 1, v.Boxes[0].Sessions)
	require.Equal(t, 1, v.Totals.Sessions)

	other := boxSnapshot("boxb", testNow, 2, false)
	others := fleet.ExceptBox([]*fleet.Snapshot{future, other}, "boxa", "default")
	v = fleet.Merge(nil, others, nil, testNow, fleet.DefaultStaleAfter)
	v.AddLocalError("boxa", "default", fleet.ReasonLocalBuildFailed)
	require.Len(t, v.Boxes, 2)
	require.Equal(t, 2, v.Totals.Sessions, "a copy of the failed local box was counted")
}

// Session counts from hostile files cannot wrap the fleet total negative:
// it saturates like the token sums.
func TestFleetSessionTotalsSaturate(t *testing.T) {
	a := boxSnapshot("boxa", testNow, 0, false)
	b := boxSnapshot("boxb", testNow, 0, false)
	a.Totals.Sessions = math.MaxInt64 - 1
	b.Totals.Sessions = math.MaxInt64 - 1
	a.Totals.WithUsage, b.Totals.WithUsage = math.MaxInt64, math.MaxInt64
	v := fleet.Merge(nil, []*fleet.Snapshot{a, b}, nil, testNow, fleet.DefaultStaleAfter)
	require.Equal(t, math.MaxInt64, v.Totals.Sessions)
	require.Equal(t, math.MaxInt64, v.Totals.WithUsage)
}

// A box whose collect never probed security shows n/a in the high column,
// not "-" (which means probed and clean).
func TestFleetUnprobedBoxShowsNA(t *testing.T) {
	probed := boxSnapshot("boxa", testNow, 1, false)
	at := testNow.Add(-time.Minute)
	probed.Security = &fleet.SnapshotSecurity{LastRunAt: &at}
	unprobed := boxSnapshot("boxb", testNow, 1, false)
	unprobed.Security = nil
	v := fleet.Merge(nil, []*fleet.Snapshot{probed, unprobed}, nil, testNow, fleet.DefaultStaleAfter)
	var buf bytes.Buffer
	require.NoError(t, fleet.Render(&buf, v, stats.FormatText))
	var aLine, bLine string
	for _, l := range strings.Split(buf.String(), "\n") {
		switch {
		case strings.HasPrefix(strings.TrimSpace(l), "boxa"):
			aLine = l
		case strings.HasPrefix(strings.TrimSpace(l), "boxb"):
			bLine = l
		}
	}
	require.True(t, strings.HasSuffix(strings.TrimSpace(aLine), "-"), aLine)
	require.True(t, strings.HasSuffix(strings.TrimSpace(bLine), "n/a"), bLine)
}

// Every path class ProjectClass makes passes Validate, including names
// whose character mapping turns them secret-shaped (spaces or "+" become
// "_"), so one odd folder never blocks the whole snapshot.
func TestProjectClassAlwaysValid(t *testing.T) {
	home := "/home/u"
	for _, p := range []string{
		"/home/u/work/my very long project directory name here",
		"/home/u/src/ghp+abcdefghijklmnop",
		"/home/u/a b/" + strings.Repeat("x y", 30),
		"/home/u/src/" + secretGH,
	} {
		requireClassValid(t, home, p)
	}
}

func requireClassValid(t *testing.T, home, p string) {
	t.Helper()
	snap := &fleet.Snapshot{Schema: fleet.SnapshotSchemaV1, Box: "boxa", Profile: "default", TakenAt: testNow,
		Sessions: []fleet.SnapshotSession{{ID: "s-1", Tool: "claude", Status: "idle", Billing: "estimate",
			Project: fleet.ProjectClass(home, p)}}}
	require.NoErrorf(t, fleet.Validate(snap), "path %q -> class %q", p, snap.Sessions[0].Project)
}

func FuzzProjectClassValid(f *testing.F) {
	for _, s := range []string{"work/my very long project directory name here", "src/ghp+abcdefghijklmnop", "a/b", "x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, rel string) {
		requireClassValid(t, "/home/u", "/home/u/"+rel)
	})
}

// The profile is required: an empty one is refused on read, and
// FromReport writes "unknown" for it.
func TestEmptyProfile(t *testing.T) {
	m := validSnapshotMap()
	m["profile"] = ""
	data, err := json.Marshal(m)
	require.NoError(t, err)
	_, err = fleet.ParseSnapshot(data)
	require.Error(t, err)
	r := fixtureReport()
	r.Profile = ""
	require.Equal(t, "unknown", fleet.FromReport(r, fleet.Options{}).Profile)
}

// Every security signal kind the probes can report is in the snapshot's
// kind set, so a real signal is never written as "unknown".
func TestSignalKindsCoverSecurityKinds(t *testing.T) {
	for _, k := range []security.Kind{security.KindLogin, security.KindLoginFailures, security.KindAuthorizedKey,
		security.KindListenPort, security.KindSecretFileMode, security.KindAuthorizedKeysLink,
		security.KindAuthorizedKeysOversize, security.KindSecretFileLink, security.KindSecretDirOversize} {
		r := fixtureReport()
		r.Security = &stats.Security{Unsafe: []stats.SecuritySignal{{Kind: string(k), Severity: "high", Change: "new"}}}
		snap := fleet.FromReport(r, fleet.Options{})
		require.Equal(t, string(k), snap.Security.Unsafe[0].Kind)
		require.NoError(t, fleet.Validate(snap))
	}
}

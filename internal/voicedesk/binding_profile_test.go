package voicedesk

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A pending question is bound to each target's profile too: a stored
// question whose target, choice or bulk target moved to another profile is
// no longer valid (review R14 / Codex).
func TestPendingBindingCoversTargetProfiles(t *testing.T) {
	base := Pending{Token: "00000000000000000000000000000001", Profile: "work", Kind: "yes", Action: actionStop,
		Target:  &Ref{ID: "a1", Host: "", Profile: "work"},
		Choices: []Ref{{ID: "c1", Profile: "work"}},
		Targets: []Ref{{ID: "t1", Profile: "work"}, {ID: "t2", Profile: "work"}}}
	base.Seal()
	if !base.Valid("work") {
		t.Fatal("setup: not valid")
	}
	for name, mut := range map[string]func(p *Pending){
		"target profile": func(p *Pending) { t := *p.Target; t.Profile = "other"; p.Target = &t },
		"choice profile": func(p *Pending) { p.Choices = []Ref{{ID: "c1", Profile: "other"}} },
		"bulk profile":   func(p *Pending) { p.Targets = []Ref{{ID: "t1", Profile: "other"}, {ID: "t2", Profile: "work"}} },
	} {
		p := base
		mut(&p)
		if p.Valid("work") {
			t.Errorf("%s changed, the question is still valid", name)
		}
	}
}

func TestPendingBindingSeparatesSections(t *testing.T) {
	const tok = "00000000000000000000000000000002"
	cases := []struct {
		name string
		orig Pending
		alt  Pending
	}{
		{
			name: "target moved to choices",
			orig: Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionSend, Target: &Ref{ID: "s1", Host: "h", Profile: "work"}},
			alt:  Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionSend, Choices: []Ref{{ID: "s1", Host: "h", Profile: "work"}}},
		},
		{
			name: "choice id prefixed with t matches targets",
			orig: Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionStop, Choices: []Ref{{ID: "ts1", Host: "h", Profile: "work"}}},
			alt:  Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionStop, Targets: []Ref{{ID: "s1", Host: "h", Profile: "work"}}},
		},
		{
			name: "target id prefixed with t matches targets",
			orig: Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionStop, Target: &Ref{ID: "ts1", Host: "h", Profile: "work"}},
			alt:  Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionStop, Targets: []Ref{{ID: "s1", Host: "h", Profile: "work"}}},
		},
		{
			name: "embedded nul delimiter shift across ref fields",
			orig: Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionSend, Target: &Ref{ID: "a\x00b", Host: "c", Profile: "work"}},
			alt:  Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionSend, Target: &Ref{ID: "a", Host: "b\x00c", Profile: "work"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := tc.orig
			orig.Seal()
			if !orig.Valid("work") {
				t.Fatal("setup: orig not valid")
			}
			alt := tc.alt
			alt.Hash = orig.Hash
			if alt.Valid("work") {
				t.Fatalf("binding collision: %s kept hash %s valid", tc.name, orig.Hash)
			}
		})
	}
}

func TestFileStoreMarkRestartedSkipsAllWhitespace(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_700_000_000, 0).UTC()
	fs := FileStore{Dir: dir, Now: func() time.Time { return now }}
	fs.MarkRestarted([]Session{
		{ID: "good-1", Host: "box"},
		{ID: "bad\tid", Host: "box"},
		{ID: "bad\rid", Host: "box"},
		{ID: "good-2", Host: "box\t2"},
	}, now)

	raw, err := os.ReadFile(filepath.Join(dir, restartsFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "bad") || strings.Contains(string(raw), "good-2") {
		t.Fatalf("whitespace-corrupted entries were written to %s:\n%s", restartsFile, raw)
	}
	got := fs.RestartedSince(now.Add(-time.Minute))
	if !got[restartKey("box", "good-1")] || len(got) != 1 {
		t.Fatalf("RestartedSince = %v, want only box/good-1", got)
	}
}

func TestFileStorePutCleansTempOnRenameError(t *testing.T) {
	dir := t.TempDir()
	const tok = "00000000000000000000000000000003"
	// Pre-create a non-empty directory at the destination so os.Rename fails.
	destDir := filepath.Join(dir, tok+".json")
	if err := os.MkdirAll(filepath.Join(destDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	fs := FileStore{Dir: dir}
	p := Pending{Token: tok, Profile: "work", Kind: "yes", Action: actionSend}
	p.Seal()
	if err := fs.Put(p); err == nil {
		t.Fatal("expected Put to fail when target path is a non-empty directory")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".pending-") {
			t.Fatalf("leaked temp file after failed rename: %s", e.Name())
		}
	}
}

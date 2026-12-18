package session

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3639 review: a title is identity and routing data (the CLI's
// exact-title match, the rename conflict check, the tmux session name), so
// the PR must not rewrite it on the way in. Storage keeps main's ingress
// rule (termtext.Clean: control bytes go, printable fragments stay) and the
// TUI cleans whole sequences only where it draws (CleanField).
const issue3639SeqTitle = "evil\x1b]52;c;cGF5\x07\x1b[2Jend"

// issue3639MainTitle is what main stores for issue3639SeqTitle.
const issue3639MainTitle = "evil]52;c;cGF5[2Jend"

func TestIssue3639_StoredTitleKeepsMainIngress(t *testing.T) {
	if got := termtext.Clean(issue3639SeqTitle); got != issue3639MainTitle {
		t.Fatalf("termtext.Clean = %q, want %q (fixture drifted from main)", got, issue3639MainTitle)
	}
	d := instanceDataFromRow(&statedb.InstanceRow{ID: "t-3639", Title: issue3639SeqTitle})
	if d.Title != issue3639MainTitle {
		t.Errorf("instanceDataFromRow title = %q, want %q", d.Title, issue3639MainTitle)
	}

	// Both load paths, through a real state.db row.
	s := newTestStorage(t)
	inst := &Instance{ID: "t-3639", Title: issue3639SeqTitle, ProjectPath: "/tmp/test",
		GroupPath: "g", Tool: "shell", Status: StatusIdle, CreatedAt: time.Now()}
	if err := s.SaveWithGroups([]*Instance{inst}, nil); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}
	loaded, _, err := s.LoadWithGroups()
	if err != nil || len(loaded) != 1 {
		t.Fatalf("LoadWithGroups: n=%d err=%v", len(loaded), err)
	}
	if loaded[0].Title != issue3639MainTitle {
		t.Errorf("LoadWithGroups title = %q, want %q", loaded[0].Title, issue3639MainTitle)
	}
	lite, _, err := s.LoadLite()
	if err != nil || len(lite) != 1 {
		t.Fatalf("LoadLite: n=%d err=%v", len(lite), err)
	}
	if lite[0].Title != issue3639MainTitle {
		t.Errorf("LoadLite title = %q, want %q", lite[0].Title, issue3639MainTitle)
	}
	// A sanitized save round trip: the loaded title saves and reloads unchanged.
	if err := s.SaveWithGroups(loaded, nil); err != nil {
		t.Fatalf("SaveWithGroups (round trip): %v", err)
	}
	again, _, err := s.LoadWithGroups()
	if err != nil || len(again) != 1 || again[0].Title != issue3639MainTitle {
		t.Errorf("round trip title = %v err=%v, want %q", again, err, issue3639MainTitle)
	}
}

func TestIssue3639_TitleSettersKeepMainIngress(t *testing.T) {
	inst := &Instance{Title: "old"}
	inst.SetTitleThreadSafe(issue3639SeqTitle)
	if inst.Title != issue3639MainTitle {
		t.Errorf("SetTitleThreadSafe title = %q, want %q", inst.Title, issue3639MainTitle)
	}

	// The tmux name is built from the stored title, so it must be main's.
	stripSuffix := func(name string) string { return name[:strings.LastIndex(name, "_")] }
	wantTmux := stripSuffix(tmux.NewSession(issue3639MainTitle, "/p").Name)
	for name, got := range map[string]*Instance{
		"NewInstanceWithTool": NewInstanceWithTool(issue3639SeqTitle, t.TempDir(), "shell"),
		"NewInstance":         NewInstance(issue3639SeqTitle, t.TempDir()),
	} {
		if got.Title != issue3639MainTitle {
			t.Errorf("%s title = %q, want %q", name, got.Title, issue3639MainTitle)
		}
		tm := got.GetTmuxSession()
		if tm == nil {
			t.Errorf("%s has no tmux session", name)
		} else if stripSuffix(tm.Name) != wantTmux {
			t.Errorf("%s tmux name = %q, want %q + suffix", name, tm.Name, wantTmux)
		}
	}

	// The conflict check compares main's stored form: the hostile title
	// collides with the fragment title it is stored as, not with "evilend".
	other := &Instance{ID: "o", Title: issue3639MainTitle, ProjectPath: "/p", GroupPath: "g"}
	self := &Instance{ID: "s", Title: "x", ProjectPath: "/p", GroupPath: "g"}
	if err := CheckTitleConflict([]*Instance{other, self}, self, issue3639SeqTitle); err == nil {
		t.Errorf("CheckTitleConflict(%q) = nil, want a conflict with %q", issue3639SeqTitle, issue3639MainTitle)
	}
	plain := &Instance{ID: "o2", Title: "evilend", ProjectPath: "/p", GroupPath: "g"}
	if err := CheckTitleConflict([]*Instance{plain, self}, self, issue3639SeqTitle); err != nil {
		t.Errorf("CheckTitleConflict(%q) against %q = %v, want nil (different stored titles)", issue3639SeqTitle, "evilend", err)
	}
}

// Claude title sync decides on main's stored form too: a hostile Claude
// name becomes the fragment title, and an instance already holding that
// title is a no-op rather than a rewrite.
func TestIssue3639_ClaudeTitleSyncKeepsMainIngress(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	seedClaudeSession(t, home, "sid-3639", issue3639SeqTitle)

	inst := &Instance{ID: "c1", Title: "before", Tool: "claude"}
	if name, ok := inst.ResolveTitleFromClaude("sid-3639"); !ok || name != issue3639MainTitle {
		t.Errorf("ResolveTitleFromClaude = (%q,%v), want (%q,true)", name, ok, issue3639MainTitle)
	}
	same := &Instance{ID: "c2", Title: issue3639MainTitle, Tool: "claude"}
	if name, ok := same.ResolveTitleFromClaude("sid-3639"); ok {
		t.Errorf("ResolveTitleFromClaude on stored title = (%q,true), want no-op", name)
	}
}

// The TUI saves a shallow slice of the live session pointers while the
// cross-harness switch worker sets the lineage on the same pointers. The
// encoder must read SupersededBy under the archive lock. Run with -race.
func TestIssue3639_EncodeSupersededByRaceFree(t *testing.T) {
	inst := &Instance{ID: "race-3639", Title: "t", ProjectPath: "/tmp/test",
		GroupPath: "g", Tool: "shell", Status: StatusIdle, CreatedAt: time.Now()}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			inst.SetSupersededByThreadSafe("succ")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if _, err := instanceToRow(inst); err != nil {
				t.Errorf("instanceToRow: %v", err)
				return
			}
		}
	}()
	wg.Wait()
	row, err := instanceToRow(inst)
	if err != nil {
		t.Fatalf("instanceToRow: %v", err)
	}
	if got := ReadCrossHarnessSupersededByFromToolData(row.ToolData); got != "succ" {
		t.Fatalf("encoded superseded_by = %q, want %q", got, "succ")
	}
}

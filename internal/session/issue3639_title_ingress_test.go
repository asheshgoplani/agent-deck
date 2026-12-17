package session

import (
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Issue #3639 review: a fork's origin line prints the origin's title, so a
// title must lose whole escape sequences where it enters the process, not
// just their control bytes. Clean alone leaves "]52;c;cGF5" and "[2J"
// printable in the origin line and the session's own preview.
const issue3639SeqTitle = "evil\x1b]52;c;cGF5\x07\x1b[2Jend"

func TestIssue3639_StoredTitleDecodesWithoutSequenceFragments(t *testing.T) {
	d := instanceDataFromRow(&statedb.InstanceRow{ID: "t-3639", Title: issue3639SeqTitle})
	if d.Title != "evilend" {
		t.Errorf("instanceDataFromRow title = %q, want %q", d.Title, "evilend")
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
	if loaded[0].Title != "evilend" {
		t.Errorf("LoadWithGroups title = %q, want %q", loaded[0].Title, "evilend")
	}
	lite, _, err := s.LoadLite()
	if err != nil || len(lite) != 1 {
		t.Fatalf("LoadLite: n=%d err=%v", len(lite), err)
	}
	if lite[0].Title != "evilend" {
		t.Errorf("LoadLite title = %q, want %q", lite[0].Title, "evilend")
	}
}

func TestIssue3639_TitleSettersStripWholeSequences(t *testing.T) {
	inst := &Instance{Title: "old"}
	inst.SetTitleThreadSafe(issue3639SeqTitle)
	if inst.Title != "evilend" {
		t.Errorf("SetTitleThreadSafe title = %q, want %q", inst.Title, "evilend")
	}
	if got := NewInstanceWithTool(issue3639SeqTitle, t.TempDir(), "shell").Title; got != "evilend" {
		t.Errorf("NewInstanceWithTool title = %q, want %q", got, "evilend")
	}
	if got := NewInstance(issue3639SeqTitle, t.TempDir()).Title; got != "evilend" {
		t.Errorf("NewInstance title = %q, want %q", got, "evilend")
	}
	// The conflict check compares the stored (cleaned) form, so it must clean
	// the same way: the hostile title collides with the "evilend" it becomes.
	other := &Instance{ID: "o", Title: "evilend", ProjectPath: "/p", GroupPath: "g"}
	self := &Instance{ID: "s", Title: "x", ProjectPath: "/p", GroupPath: "g"}
	if err := CheckTitleConflict([]*Instance{other, self}, self, issue3639SeqTitle); err == nil {
		t.Errorf("CheckTitleConflict(%q) = nil, want a conflict with %q", issue3639SeqTitle, "evilend")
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

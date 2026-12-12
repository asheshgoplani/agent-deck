package session

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// ImportableTmuxSessions backs the read-only `agent-deck discover`. A tmux
// session carrying only an instance id makes it look the id up in every
// other profile's state.db; that lookup must not create -wal/-shm files in
// another profile's store (review of discover, round 1).
func TestImportableTmuxSessionsLeavesOtherProfilesUntouched(t *testing.T) {
	testutil.RequireTmux(t)
	isolateUserHomeForShellRestart(t)
	t.Setenv("AGENTDECK_PROFILE", "personal")

	legacy := profileImportTmuxSession(t, "ro-legacy", "", "ro-legacy-work-id")
	unmanaged := profileImportTmuxSession(t, "ro-unmanaged", "", "")

	owner, err := NewStorageWithProfile("work")
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.GetDB().SaveInstances([]*statedb.InstanceRow{{
		ID: "ro-legacy-work-id", Title: "legacy", TmuxSession: legacy.Name,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	path, err := GetDBPathForProfile("work")
	if err != nil {
		t.Fatal(err)
	}
	// A closed profile: its WAL database without sidecars.
	for _, side := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + side); err == nil {
			if err := os.Rename(path+side, filepath.Join(t.TempDir(), filepath.Base(path)+side)); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := importableDirFingerprint(t, filepath.Dir(path))

	got, err := ImportableTmuxSessions("personal")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, s := range got {
		names[s.Name] = true
	}
	if names[legacy.Name] {
		t.Errorf("another profile's session %q was offered", legacy.Name)
	}
	if !names[unmanaged.Name] {
		t.Errorf("unmanaged session %q was not offered", unmanaged.Name)
	}
	if after := importableDirFingerprint(t, filepath.Dir(path)); after != before {
		t.Errorf("listing importable sessions changed the work profile's store:\nbefore: %s\nafter:  %s", before, after)
	}
}

func importableDirFingerprint(t *testing.T, dir string) string {
	t.Helper()
	var out string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		out += fmt.Sprintf("%s:%d:%d;", filepath.Base(p), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

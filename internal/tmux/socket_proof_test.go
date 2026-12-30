package tmux

import (
	"path/filepath"
	"testing"
)

func TestSocketBoundaryProof(t *testing.T) {
	env := []string{"TMUX_TMPDIR=/tmp"}
	for _, name := range []string{"..", ".", "../other", "team/../other", "/absolute", "team//dev"} {
		if verifiedSpawnSocketPath(name, env, 7, []string{"-L", name, "new-session"}) != "" || !SocketOwnerUnknown(name) {
			t.Errorf("ambiguous selector %q", name)
		}
	}
	for _, name := range []string{"team", "team/dev"} {
		if verifiedSpawnSocketPath(name, env, 7, []string{"-L", name, "-N", "new-session", "-s", "-Signored"}) != "/tmp/tmux-7/"+name {
			t.Errorf("lost selector %q", name)
		}
	}
	for _, name := range []string{"other", "alias/../team"} {
		if verifiedSpawnSocketPath("team", env, 7, []string{"-L", name, "new-session"}) != "" {
			t.Errorf("mismatch permitted for %q", name)
		}
	}
	for _, path := range []string{"", "relative", "/", filepath.Join(t.TempDir(), "child") + "/../missing"} {
		if socketFileMissing(path) || socketFile(path) != nil || !SocketOwnerUnknownAt(path) {
			t.Errorf("ambiguous evidence %q", path)
		}
	}
}

func TestSocketBoundaryFirstDiagnostic(t *testing.T) {
	dir := t.TempDir()
	first := "no server running on " + dir + "/child/../busy"
	target := filepath.Join(dir, "missing")
	if classifyGuardedNewSessionFailure("error connecting to "+dir+"/child/../missing (No such file or directory)", target) != guardedNewSessionTryAgain {
		t.Error("ambiguous missing path permitted retry")
	}
	for _, tail := range []string{"", "\nerror connecting to " + target + " (No such file or directory)"} {
		if classifyGuardedNewSessionFailure(first+tail, target) != guardedNewSessionTryAgain {
			t.Error("ambiguous first diagnostic did not stop retry")
		}
	}
}

package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeAccountSlotsByDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	real := filepath.Join(home, "real-team")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(home, "teamdir")); err != nil {
		t.Fatal(err)
	}
	cfg := &UserConfig{Profiles: map[string]ProfileSettings{
		"team":  {Claude: ProfileClaudeSettings{ConfigDir: "~/teamdir/"}},
		"alpha": {Claude: ProfileClaudeSettings{ConfigDir: "~/teamdir"}},
		"work":  {Claude: ProfileClaudeSettings{ConfigDir: "~/.claude-work"}},
		"none":  {},
	}}
	got := ClaudeAccountSlotsByDir(cfg)
	want := map[string]string{
		filepath.Join(home, "teamdir"):      "alpha", // shared dir: first name in sort order
		real:                                "alpha",
		filepath.Join(home, ".claude-work"): "work",
	}
	if len(got) != len(want) {
		t.Fatalf("ClaudeAccountSlotsByDir = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("ClaudeAccountSlotsByDir = %v, want %v", got, want)
		}
	}
	if len(ClaudeAccountSlotsByDir(nil)) != 0 {
		t.Fatal("nil config must give no slots")
	}
}

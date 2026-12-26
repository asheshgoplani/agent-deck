package autostart

import (
	"os"
	"path/filepath"
	"testing"
)

// systemctl writes the wants link with the real path. When the unit file is
// deleted by hand, that link must still count as ours under a symlinked home.
func TestLeftoverWantsLinkUnderSymlinkedHome(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real")
	alias := filepath.Join(base, "alias")
	if err := os.Mkdir(realHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, alias); err != nil {
		t.Fatal(err)
	}
	cfg := ServiceConfig{GOOS: "linux", Home: alias, SystemdUserDir: filepath.Join(alias, ".config", "systemd", "user")}
	link := cfg.SystemdWantsLinkPath()
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(alias, cfg.UnitPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realHome, rel), link); err != nil {
		t.Fatal(err)
	}
	if err := cfg.checkPaths(); err != nil {
		t.Fatalf("our own leftover link was refused: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realHome, "another.service"), link); err != nil {
		t.Fatal(err)
	}
	if err := cfg.checkPaths(); err == nil {
		t.Fatal("a foreign link was accepted")
	}
}

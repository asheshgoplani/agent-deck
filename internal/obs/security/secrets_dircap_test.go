package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Codex r10 (minor): secret-file directories were listed whole, so a huge
// directory meant unbounded memory and work per run. Each listing stops at
// 4096 entries; a directory past that is a warn secret_dir_oversize signal
// under its displayed path, and the probe is not complete.
func TestSecretDirListingIsCapped(t *testing.T) {
	home := t.TempDir()
	ssh := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(ssh, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4097; i++ {
		if err := os.WriteFile(filepath.Join(ssh, fmt.Sprintf("f%05d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sigs, err := SecretFiles(Env{Home: home})
	if !errors.Is(err, errSecretFilesIncomplete) {
		t.Fatalf("a directory past the cap must leave the probe incomplete, got %v", err)
	}
	var found int
	for _, s := range sigs {
		if s.Kind == Kind("secret_dir_oversize") {
			found++
			if s.Severity != SeverityWarn || s.Key != "~/.ssh" || s.Meta.Path != "~/.ssh" || s.Meta.Note == "" {
				t.Errorf("oversize signal: %+v", s)
			}
		}
	}
	if found != 1 {
		t.Fatalf("want one secret_dir_oversize signal, got %+v", sigs)
	}
	// At the cap exactly, the listing is complete and silent.
	if err := os.Rename(filepath.Join(ssh, "f04096"), filepath.Join(home, "moved")); err != nil {
		t.Fatal(err)
	}
	if sigs, err := SecretFiles(Env{Home: home}); err != nil || len(sigs) != 0 {
		t.Fatalf("4096 entries are within the cap: %+v, %v", sigs, err)
	}
}

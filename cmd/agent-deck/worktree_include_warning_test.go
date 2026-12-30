package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/git"
)

func TestCreateWorktreeWarnsOnExternalInclude(t *testing.T) {
	repo := creationRepo(t)
	for _, file := range []string{".gitignore", ".worktreeinclude"} {
		if err := os.WriteFile(filepath.Join(repo, file), []byte("local.cfg\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	creationGit(t, repo, "add", ".gitignore", ".worktreeinclude")
	creationGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "include local settings")
	target := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(target, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(repo, "local.cfg")); err != nil {
		t.Skip(err)
	}
	dst := filepath.Join(t.TempDir(), "checkout")
	var warnings bytes.Buffer
	setupErr, err := git.CreateWorktreeWithSetupOptions(repo, dst, "include-test", git.WorktreeStateOptions{}, git.WorktreeCreateOptions{}, io.Discard, &warnings, 0)
	if err != nil || setupErr != nil {
		t.Fatalf("create: %v, setup: %v", err, setupErr)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "local.cfg")); err != nil || string(b) != "sample" {
		t.Fatalf("include: %q, %v", b, err)
	}
	if !strings.Contains(warnings.String(), `worktreeinclude: warning: "local.cfg" resolves outside the repository`) {
		t.Fatalf("missing outside warning: %q", warnings.String())
	}
}

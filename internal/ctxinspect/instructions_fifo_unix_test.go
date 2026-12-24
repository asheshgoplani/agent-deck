//go:build unix

package ctxinspect

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestDiscoverInstructionFilesSkipsFIFO(t *testing.T) {
	project := t.TempDir()
	fifo := filepath.Join(project, "CLAUDE.md")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	writeFile(t, filepath.Join(project, "CLAUDE.local.md"), "local rules")

	type result struct {
		files []InstructionFile
		err   error
	}
	done := make(chan result, 1)
	go func() {
		files, err := DiscoverInstructionFiles(InstructionWalkOptions{
			Spec:        instructionSpecs["claude"],
			ProjectPath: project,
			ReadContent: true,
		})
		done <- result{files: files, err: err}
	}()

	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("discover: %v", res.err)
		}
		if len(res.files) != 1 || res.files[0].Name != "CLAUDE.local.md" || res.files[0].Content != "local rules" {
			t.Fatalf("files = %+v, want only CLAUDE.local.md", res.files)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("DiscoverInstructionFiles hung on FIFO CLAUDE.md")
	}
}

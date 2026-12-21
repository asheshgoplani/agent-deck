package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// #3579 review 3: the store-layout WARNING ends its line, as on main. The
// sanitizer drops line breaks, so the next stderr message was glued to it.
func TestIssue3579StoreWarningEndsItsLine(t *testing.T) {
	home, _, _ := strayXDGFixture(t)
	_, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE=nosuch"}, "list")
	if code == 0 {
		t.Fatalf("list under an unknown profile exited 0:\n%s", stderr)
	}
	warned := false
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.Contains(line, "WARNING: stray") {
			continue
		}
		warned = true
		if !strings.HasPrefix(line, "WARNING: ") || strings.Contains(line, "unknown profile") {
			t.Errorf("WARNING shares its line with other output: %q", line)
		}
	}
	if !warned {
		t.Fatalf("no store-layout WARNING on stderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, `unknown profile "nosuch"`) {
		t.Fatalf("unknown-profile error missing:\n%s", stderr)
	}
}

// #3579 review 3: a relative HOME works as on main. The store URI was
// file://<relative>, so SQLite read the first element of HOME as the URI
// authority and every store open failed.
func TestIssue3579RelativeHomeWorks(t *testing.T) {
	cwd := t.TempDir()
	const home = "relhome"
	run := func(args ...string) (string, int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), agentDeckExecTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, channelsCLIBinary(t), args...)
		cmd.Dir = cwd
		cmd.Env = agentDeckTestEnv(home, nil)
		out, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if err != nil && !errors.As(err, &exitErr) {
			t.Fatalf("run %v: %v", args, err)
		}
		return string(out), cmd.ProcessState.ExitCode()
	}
	for _, args := range [][]string{
		{"group", "create", "relgroup"},
		{"group", "list"},
		{"list"},
	} {
		if out, code := run(args...); code != 0 || strings.Contains(out, "invalid uri authority") {
			t.Fatalf("%v with HOME=%s: exit %d\n%s", args, home, code, out)
		}
	}
	if out, _ := run("group", "list"); !strings.Contains(out, "relgroup") {
		t.Errorf("group written under the relative HOME is not read back:\n%s", out)
	}
	found := false
	_ = filepath.WalkDir(filepath.Join(cwd, home), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "state.db" {
			found = true
		}
		return nil
	})
	if !found {
		t.Errorf("no state.db under the relative HOME %s", filepath.Join(cwd, home))
	}
}

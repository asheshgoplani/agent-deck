package cards

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Rework 2 regression tests ported from the r2-fable probe
// (TestR2UnreadableEnvironIsSkipped, flipped) and the r2-claude note on
// private PID namespaces. They use only the probe, so they also run on the
// rework 1 head and show it failing open.

// fakeProc builds a /proc fixture. Each pid maps to its environ; a nil
// environ means no environ file (the process exited mid-scan).
func fakeProc(t *testing.T, procs map[string][]byte) uidProbe {
	t.Helper()
	dir := t.TempDir()
	proc := filepath.Join(dir, "proc")
	for pid, env := range procs {
		if err := os.MkdirAll(filepath.Join(proc, pid), 0o700); err != nil {
			t.Fatal(err)
		}
		if env != nil {
			if err := os.WriteFile(filepath.Join(proc, pid, "environ"), env, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return uidProbe{uid: os.Getuid(), self: 1, procRoot: proc, tmuxDir: filepath.Join(dir, "tmux"), getenv: func(string) string { return "" }, goos: "linux"}
}

// A same-uid process whose environ cannot be read (for example because it
// runs with another gid) may be an agent: the desk counts as shared.
func TestRework2UnreadableEnvironCountsAsShared(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads mode 0000 files")
	}
	p := fakeProc(t, map[string][]byte{"1": []byte("HOME=/x\x00"), "9": []byte("TMUX_PANE=%1\x00"), "10": []byte("HOME=/x\x00")})
	if err := os.Chmod(filepath.Join(p.procRoot, "9", "environ"), 0); err != nil {
		t.Fatal(err)
	}
	shared, why := p.detect()
	if !shared || !strings.Contains(why, "9") {
		t.Fatalf("unreadable same-uid environ must count as shared, got %v %q", shared, why)
	}
}

// With no process but this one in /proc (a private PID namespace), the scan
// cannot see the agents: the desk counts as shared.
func TestRework2NoOtherProcessIsUnknown(t *testing.T) {
	p := fakeProc(t, map[string][]byte{"1": []byte("HOME=/x\x00")})
	if shared, why := p.detect(); !shared {
		t.Fatalf("empty /proc must count as shared, got %v %q", shared, why)
	}
}

// A same-uid tmux server counts as shared even when its socket lives in a
// private /tmp the service cannot see.
func TestRework2TmuxServerProcessCountsAsShared(t *testing.T) {
	p := fakeProc(t, map[string][]byte{"1": []byte("HOME=/x\x00"), "7": []byte("HOME=/x\x00")})
	if err := os.WriteFile(filepath.Join(p.procRoot, "7", "comm"), []byte("tmux: server\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if shared, why := p.detect(); !shared || !strings.Contains(why, "tmux") {
		t.Fatalf("same-uid tmux server must count as shared, got %v %q", shared, why)
	}
}

// A process that exits during the scan is skipped; a clean same-uid process
// does not make the desk shared on its own.
func TestRework2GoneProcessSkipped(t *testing.T) {
	p := fakeProc(t, map[string][]byte{"1": []byte("HOME=/x\x00"), "8": nil, "10": []byte("HOME=/x\x00")})
	if shared, why := p.detect(); shared {
		t.Fatalf("exited process must be skipped, got shared %q", why)
	}
}

// The opt-out key must be spelled exactly; TOML's case-insensitive fallback
// must not turn it on.
func TestRework2OptOutKeyIsCaseSensitive(t *testing.T) {
	for _, top := range []string{
		"I_UNDERSTAND_AGENTS_CAN_READ_SECRETS_ON_THIS_DESK = true\n",
		"I_understand_agents_can_read_secrets_on_this_desk = true\n",
	} {
		_, err := loadTopForTest(t, top)
		if err == nil {
			t.Fatalf("mis-cased opt-out key accepted: %q", top)
		}
	}
	if _, err := loadTopForTest(t, OptOutKey+" = true\n"); err != nil {
		t.Fatalf("exact opt-out key refused: %v", err)
	}
}

// loadTopForTest returns Load's error for top-level keys before the sessions.
func loadTopForTest(t *testing.T, top string) (*Desk, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cards.toml")
	cfg := top + fmt.Sprintf("[sessions]\nalice=\"%x\"\n", sha256.Sum256([]byte("alice-token")))
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path, testKey(t))
}

// In the host PID namespace an empty scan is an answer, not a blind spot:
// a separate account with hidepid sees only its own processes.
func TestRework2EmptyScanInHostNamespace(t *testing.T) {
	p := fakeProc(t, map[string][]byte{"1": []byte("HOME=/x\x00")})
	if err := os.MkdirAll(filepath.Join(p.procRoot, "self", "ns"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("pid:[4026531836]", filepath.Join(p.procRoot, "self", "ns", "pid")); err != nil {
		t.Fatal(err)
	}
	if shared, why := p.detect(); shared {
		t.Fatalf("host namespace with no other process: shared %q", why)
	}
	if err := os.Remove(filepath.Join(p.procRoot, "self", "ns", "pid")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("pid:[4026532999]", filepath.Join(p.procRoot, "self", "ns", "pid")); err != nil {
		t.Fatal(err)
	}
	if shared, _ := p.detect(); !shared {
		t.Fatal("private PID namespace with no other process must count as shared")
	}
}

// A process that is not dumpable has a root-owned /proc/<pid>; its status
// file still names its uid, and its unreadable environ counts as shared.
func TestRework2NonDumpableSameUIDProcess(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads mode 0000 files")
	}
	p := fakeProc(t, map[string][]byte{"1": []byte("HOME=/x\x00"), "5": []byte("TMUX_PANE=%1\x00"), "6": []byte("HOME=/x\x00")})
	p.uid = os.Getuid() + 1 // the fixture's owner stands in for root
	if err := os.WriteFile(filepath.Join(p.procRoot, "5", "status"), fmt.Appendf(nil, "Name:\tclaude\nUid:\t%d\t%d\t%d\t%d\n", p.uid, p.uid, p.uid, p.uid), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(p.procRoot, "5", "environ"), 0); err != nil {
		t.Fatal(err)
	}
	if shared, why := p.detect(); !shared || !strings.Contains(why, "5") {
		t.Fatalf("non-dumpable same-uid process missed: %v %q", shared, why)
	}
}

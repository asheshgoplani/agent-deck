package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
)

// envExecutor runs the real agent-deck binary inside an isolated test env, the
// way assistant.BinaryExecutor runs it in production.
type envExecutor struct {
	bin, profile string
	env          []string
}

func (x envExecutor) Run(ctx context.Context, _ string, args []string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, x.bin, append([]string{"-p", x.profile}, args...)...)
	cmd.Env = x.env
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return out, &assistant.ExecError{ExitCode: exitErr.ExitCode(), Stderr: stderr.String(), Stdout: string(out)}
	}
	if err != nil {
		return out, err
	}
	return out, nil
}

// withPathPrefix returns env with dir put first on PATH.
func withPathPrefix(env []string, dir string) []string {
	out := make([]string, 0, len(env)+1)
	path := "/usr/bin:/bin"
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v
			continue
		}
		out = append(out, kv)
	}
	return append(out, "PATH="+dir+string(os.PathListSeparator)+path)
}

// A launch_session message is the agent's first prompt, never one of the
// agent's own options: through the assistant tool path, the real binary and a
// real tmux pane, a message that looks like a codex flag must reach codex
// after a "--".
func TestAssistantLaunchSessionMessageIsNeverACodexOption(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("requires tmux")
	}
	e := newIssue2530Env(t)
	t.Cleanup(e.killDetached)
	bin := filepath.Join(e.root, "fakebin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	argvLog := filepath.Join(e.root, "codex-argv.log")
	fakeCodex := "#!/bin/sh\nfor a in \"$@\"; do printf 'ARG[%s]\\n' \"$a\"; done > " + argvLog + ".tmp\nmv " + argvLog + ".tmp " + argvLog + "\nexec sleep 60\n"
	writeFile(t, filepath.Join(bin, "codex"), fakeCodex, 0o700)
	env := withPathPrefix(e.env, bin)

	svc := assistant.NewServiceWithLimits(assistant.NewStore(t.TempDir()), envExecutor{bin: e.bin, profile: issue2530Profile, env: env}, "test", assistant.DefaultLimits)
	tok, _, err := svc.Store.Create("bot", "mcp", []assistant.Scope{assistant.ScopeLaunch}, "")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := svc.Authenticate(tok)
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(e.root, "proj")
	const msg = "--dangerously-bypass-approvals-and-sandbox"
	args, _ := json.Marshal(map[string]string{"path": proj, "title": "cx", "tool": "codex", "message": msg})
	res := svc.Call(context.Background(), rec, assistant.ToolLaunchSession, args, assistant.TransportAPI)
	if res.Err != nil {
		t.Fatalf("launch_session: %+v", res.Err)
	}

	var data []byte
	deadline := time.Now().Add(30 * time.Second)
	for {
		if data, err = os.ReadFile(argvLog); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fake codex never ran (no %s)", argvLog)
		}
		time.Sleep(100 * time.Millisecond)
	}
	argv := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(argv) < 2 || argv[len(argv)-1] != "ARG["+msg+"]" || argv[len(argv)-2] != "ARG[--]" {
		t.Fatalf("message must reach codex as the prompt after \"--\"; codex argv:\n%s", data)
	}
}

// add --ssh refuses a destination ssh would read as an option, and stores
// nothing.
func TestAddRefusesOptionShapedSSHHost(t *testing.T) {
	e := newIssue2530Env(t)
	proj := filepath.Join(e.root, "proj")
	for _, host := range []string{"-oProxyCommand=true", "user@host -oX=y"} {
		cmd := exec.Command(e.bin, "-p", issue2530Profile, "add", "--ssh", host, "-t", "rs", "-c", "bash", proj)
		cmd.Env = e.env
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("add --ssh %q succeeded; want a refusal:\n%s", host, out)
		}
		if !strings.Contains(string(out), "ssh host") {
			t.Errorf("add --ssh %q: refusal does not name the ssh host:\n%s", host, out)
		}
	}
	if list := e.cli("list", "--json"); strings.Contains(list, `"rs"`) {
		t.Fatalf("a refused add still stored a session:\n%s", list)
	}
}

// `remote add` stores the host every later ssh/mosh attach uses; a host the
// shared ssh host validator refuses is never saved. (The argument reorder in
// front of the flag parser already keeps a leading-'-' operand from landing
// in the host slot, so these are the forms that can reach it.)
func TestRemoteAddRefusesInvalidHost(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	for _, host := range []string{"me@box extra", "bo\tx", "me@box\n-oX=y"} {
		home := t.TempDir()
		stdout, stderr, code := runAgentDeck(t, home, "remote", "add", "lab", host)
		if code == 0 {
			t.Fatalf("remote add host %q: exit 0, want refusal\n%s\n%s", host, stdout, stderr)
		}
		if !strings.Contains(stdout+stderr, "invalid ssh host") {
			t.Fatalf("remote add host %q: want the host validation error, got\n%s\n%s", host, stdout, stderr)
		}
		_ = filepath.WalkDir(home, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr == nil && !entry.IsDir() && strings.HasSuffix(path, "config.toml") {
				if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), "lab") {
					t.Fatalf("refused remote add saved config: %s", b)
				}
			}
			return nil
		})
	}
}

// `worktree finish --into` names a branch that becomes a bare positional to
// `git checkout` in the main repo; an option-shaped value is refused before
// any git command runs.
func TestWorktreeFinishRefusesOptionShapedInto(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	first, _, wt, repo := sharedWorktreeSessions(t, home)
	tracked := filepath.Join(repo, "tracked.txt")
	if err := os.WriteFile(tracked, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repo, "add", "tracked.txt"}, {"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "add"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(tracked, []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runAgentDeck(t, home, "worktree", "finish", first, "--into=-f", "--force", "--json")
	if code == 0 {
		t.Fatalf("worktree finish --into=-f: exit 0, want refusal\n%s\n%s", stdout, stderr)
	}
	if !strings.Contains(stdout+stderr, "invalid target branch") {
		t.Fatalf("want the target branch validation error, got\n%s\n%s", stdout, stderr)
	}
	if b, _ := os.ReadFile(tracked); string(b) != "uncommitted\n" {
		t.Fatalf("main checkout's uncommitted change lost: %q", b)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("refused finish removed the worktree: %v", err)
	}
}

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
	"github.com/asheshgoplani/agent-deck/internal/session"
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

// setStoredWorktree points session id at a worktree with the given stored
// branch, the way a fork -w reuse or an old row records it.
func setStoredWorktree(t *testing.T, home, id, wt, repo, branch string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	storage, err := session.NewStorageWithProfile("")
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer storage.Close()
	instances, groups, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, inst := range instances {
		if inst.ID == id {
			inst.Status = session.StatusStopped
			inst.WorktreePath = wt
			inst.WorktreeRepoRoot = repo
			inst.WorktreeBranch = branch
		}
	}
	if err := storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, groups)); err != nil {
		t.Fatalf("save: %v", err)
	}
}

// worktree finish refuses an option-shaped stored source branch before any
// git command: it would otherwise reach `git merge` and `git branch -D` bare.
func TestWorktreeFinishRefusesOptionShapedSourceBranch(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	for _, mode := range [][]string{{"--into=main"}, {"--no-merge"}} {
		home := t.TempDir()
		repo := filepath.Join(home, "repo")
		wt := filepath.Join(home, "wt-src")
		for _, args := range [][]string{
			{"init", "-q", "-b", "main", repo},
			{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
			{"-C", repo, "checkout", "-q", "-b", "side"},
			{"-C", repo, "worktree", "add", "-q", "-b", "feat-src", wt},
		} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		id := addTestSession(t, home, filepath.Join(home, "p1"), "wt-src")
		setStoredWorktree(t, home, id, wt, repo, "--no-ff")

		args := append([]string{"worktree", "finish", id, "--force", "--json"}, mode...)
		stdout, stderr, code := runAgentDeck(t, home, args...)
		if code == 0 {
			t.Fatalf("worktree finish %v with source \"--no-ff\": exit 0, want refusal\n%s\n%s", mode, stdout, stderr)
		}
		if !strings.Contains(stdout+stderr, "invalid source branch") {
			t.Fatalf("finish %v: want the source branch validation error, got\n%s\n%s", mode, stdout, stderr)
		}
		out, err := exec.Command("git", "-C", repo, "rev-parse", "--abbrev-ref", "HEAD").Output()
		if err != nil || strings.TrimSpace(string(out)) != "side" {
			t.Fatalf("finish %v switched the main checkout to %q (%v)", mode, out, err)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Fatalf("refused finish %v removed the worktree: %v", mode, err)
		}
	}
}

// session fork -w refuses an option-shaped branch even when it exists and is
// already checked out (a clone of a repo whose HEAD is such a branch), so it
// is never stored as the fork's worktree branch.
func TestSessionForkRefusesOptionShapedWorktreeBranch(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	// No branch prefix, so the branch reaches the checks exactly as given (a
	// repo's own .agent-deck/config.toml can set this too).
	configDir := filepath.Join(home, ".agent-deck")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte("[worktree]\nbranch_prefix = \"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const evil = "--upload-pack=./evil.sh"
	repo := filepath.Join(home, "repo")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", repo, "update-ref", "refs/heads/" + evil, "HEAD"},
		{"-C", repo, "symbolic-ref", "HEAD", "refs/heads/" + evil},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	source := session.NewInstanceWithGroupAndTool("worker", repo, "src", "claude")
	source.ClaudeSessionID = "00000000-0000-4000-8000-000000000093"
	source.ClaudeDetectedAt = time.Now()
	instances := []*session.Instance{source}
	storage, err := session.NewStorageWithProfile("ch_support_test")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	if err := storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.Close()

	// A no-op tmux keeps an unfixed fork, which goes on to start, off any
	// real tmux server.
	binDir := t.TempDir()
	fakeTmux := "#!/bin/sh\ncase \" $* \" in\n  *' has-session '*) exit 1 ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	stdout, stderr, code := runAgentDeck(t, home, "session", "fork", "worker", "-t", "evilfork", "-w="+evil)
	if code == 0 {
		t.Fatalf("fork -w %q: exit 0, want refusal\n%s\n%s", evil, stdout, stderr)
	}
	if !strings.Contains(stdout+stderr, "invalid branch name") {
		t.Fatalf("fork -w %q: want the branch validation error, got\n%s\n%s", evil, stdout, stderr)
	}
	stdout, stderr, code = runAgentDeck(t, home, "list", "--json")
	if code != 0 || strings.Contains(stdout, "evilfork") || strings.Contains(stdout, "upload-pack") {
		t.Fatalf("refused fork registered a session (exit=%d)\n%s\n%s", code, stdout, stderr)
	}
}

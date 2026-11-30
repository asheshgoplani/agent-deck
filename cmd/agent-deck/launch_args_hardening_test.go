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

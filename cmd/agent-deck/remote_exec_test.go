package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Exercise the actual CLI boundary over an authenticated SSH connection.
// The server runs each remote command under a separate HOME.
func TestRemoteCommandParity(t *testing.T) {
	testutil.RequireTmux(t)
	parallelSubprocessTest(t)
	bin := channelsCLIBinary(t)
	controller, remote, shim := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(controller, ".config", "agent-deck", "config.toml"), fmt.Sprintf("[remotes.lab]\nhost = 'test-host'\nagent_deck_path = '%s'\n", bin), 0600)
	startParitySSH(t, remote, shim)
	run := func(home, stdin string, args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = home
		for _, kv := range os.Environ() {
			key := strings.SplitN(kv, "=", 2)[0]
			if key == "HOME" || key == "PATH" || strings.HasPrefix(key, "XDG_") || strings.HasPrefix(key, "AGENTDECK_") || strings.HasPrefix(key, "TMUX") {
				continue
			}
			cmd.Env = append(cmd.Env, kv)
		}
		cmd.Env = append(cmd.Env, "HOME="+home, "PATH="+shim+":"+os.Getenv("PATH"), "PARITY_REMOTE_HOME="+remote)
		cmd.Stdin = strings.NewReader(stdin)
		var out, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &stderr
		code := 0
		if err := cmd.Run(); err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				code = e.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		return out.String(), stderr.String(), code
	}
	socket := fmt.Sprintf("parity-%d", time.Now().UnixNano())
	write(filepath.Join(remote, ".config", "agent-deck", "config.toml"), "[tmux]\nsocket_name = '"+socket+"'\n[profiles.person_a.claude]\nconfig_dir = '"+filepath.Join(remote, "claude-a")+"'\n[mcps.parity]\ncommand = 'true'\n", 0600)

	title := "parity 'quoted' $value"
	if out, stderr, code := run(controller, "", "remote", "lab", "add", remote, "-t", title, "--json"); code != 0 {
		t.Fatalf("remote add: %d %s %s", code, out, stderr)
	}
	// Both sequential reads must be outside the startup grace period. The
	// fixture has no tmux session, so crossing that boundary would change its
	// status independently of whether the command was local or sent over SSH.
	aged := 0
	if err := filepath.WalkDir(remote, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "state.db" {
			return nil
		}
		db, err := statedb.Open(path)
		if err != nil {
			return err
		}
		defer db.Close()
		rows, err := db.LoadInstances()
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Title == title {
				row.CreatedAt = time.Unix(1, 0)
				if err := db.SaveInstance(row); err != nil {
					return err
				}
				aged++
			}
		}
		return nil
	}); err != nil || aged != 1 {
		t.Fatalf("age the single parity fixture: count=%d err=%v", aged, err)
	}
	for _, args := range [][]string{
		{"list", "--json"}, {"status", "--json"}, {"session", "show", title, "--json"},
		{"session", "output", "missing", "--json"}, {"session", "start", "missing", "--json"},
		{"session", "stop", "missing", "--json"}, {"session", "restart", "missing", "--json"},
		{"session", "archive", "missing", "--json"}, {"session", "unarchive", "missing", "--json"},
		{"session", "fork", "missing", "--json"},
		{"session", "send-keys", "missing", "--named-key", "Escape", "--json"},
		{"session", "command", "missing", "/model opus", "--json"},
		{"session", "command", title, "/model opus", "--json"},
		{"worktree", "info", "missing", "--json"}, {"mcp", "list", "--json"}, {"mcp", "attach", "missing", "none", "--json"},
		{"skill", "list", "--json"}, {"skill", "attach", "missing", "none"},
		{"skill", "detach", "missing", "none"}, {"skill", "attached", "missing", "--json"},
		{"group", "list", "--json"}, {"group", "reorder", "missing", "--up", "--json"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			local, localErr, localCode := run(remote, "", args...)
			forwarded, remoteErr, remoteCode := run(controller, "", append([]string{"remote", "lab"}, args...)...)
			var l, r any
			if args[len(args)-1] == "--json" {
				if err := json.Unmarshal([]byte(local), &l); err != nil {
					t.Fatalf("local JSON required: %v: %q", err, local)
				}
				if err := json.Unmarshal([]byte(forwarded), &r); err != nil {
					t.Fatalf("remote JSON required: %v: %q", err, forwarded)
				}
				if !reflect.DeepEqual(l, r) {
					t.Errorf("JSON differs:\nlocal %s\nremote %s", local, forwarded)
				}
			} else if local != forwarded {
				t.Errorf("stdout differs: %q != %q", local, forwarded)
			}
			if localCode != remoteCode || localErr != remoteErr {
				t.Errorf("exit/stderr differs: local %d %q remote %d %q", localCode, localErr, remoteCode, remoteErr)
			}
		})
	}
	// The remote add persisted on the server only, never on the controller.
	if out, _, _ := run(controller, "", "list", "--json"); strings.Contains(out, title) {
		t.Fatalf("remote add wrote controller registry: %s", out)
	}
	for _, args := range [][]string{{"version"}, {"session", "remove", title}, {"remote", "remove", "lab"}, {"--help"}, {"group", "delete", "work"}} {
		sentinel := filepath.Join(remote, "unsupported-ssh-called")
		write(filepath.Join(shim, "sentinel"), "#!/bin/sh\nprintf called > '"+sentinel+"'\n", 0700)
		write(filepath.Join(controller, ".config", "agent-deck", "config.toml"), fmt.Sprintf("[remotes.lab]\nhost = 'test-host'\nagent_deck_path = '%s'\n", filepath.Join(shim, "sentinel")), 0600)
		out, stderr, code := run(controller, "", append([]string{"remote", "lab"}, args...)...)
		if code == 0 || !strings.Contains(out+stderr, "unsupported remote command") {
			t.Errorf("unsupported %v: %d %q %q", args, code, out, stderr)
		}
		if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
			t.Fatalf("unsupported command contacted remote: %v", err)
		}
	}
	write(filepath.Join(controller, ".config", "agent-deck", "config.toml"), fmt.Sprintf("[remotes.lab]\nhost = 'test-host'\nagent_deck_path = '%s'\n", bin), 0600)
	mustRun := func(args ...string) string {
		t.Helper()
		out, stderr, code := run(controller, "", append([]string{"remote", "lab"}, args...)...)
		if code != 0 {
			t.Fatalf("remote %v: %d %s %s", args, code, out, stderr)
		}
		return out
	}
	// Successful lifecycle operations act only on the server's isolated tmux socket.
	t.Cleanup(func() { run(remote, "", "session", "stop", title) })
	for _, command := range []string{"start", "restart", "stop"} {
		args := []string{"session", command, title, "--json"}
		if command == "restart" {
			args = append(args, "--force")
		}
		mustRun(args...)
		show, _, _ := run(remote, "", "session", "show", title, "--json")
		var state map[string]any
		if err := json.Unmarshal([]byte(show), &state); err != nil {
			t.Fatal(err)
		}
		tmuxName, _ := state["tmux_session"].(string)
		probeCmd := exec.Command("tmux", "-L", socket, "has-session", "-t", tmuxName)
		probeCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + remote}
		probe := probeCmd.Run()
		if (probe == nil) != (command != "stop") {
			t.Fatalf("remote %s tmux state mismatch: %v, show %s", command, probe, show)
		}
	}
	launched := "remote launch"
	t.Cleanup(func() { run(remote, "", "session", "stop", launched) })
	mustRun("launch", remote, "--title", launched, "--cmd", "shell", "--no-wait", "--account", "person_a", "--json")
	mustRun("session", "stop", launched, "--json")
	for _, argv := range [][]string{{"init", "-b", "main"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.invalid"}, {"commit", "--allow-empty", "-m", "fixture"}} {
		cmd := exec.Command("git", append([]string{"-C", remote}, argv...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git fixture: %v %s", err, out)
		}
	}
	mustRun("add", remote, "--title", "worktree parity", "--worktree", "parity-branch", "--new-branch", "--location", "subdirectory", "--account", "person_a", "--json")
	if out, err := exec.Command("git", "-C", remote, "show-ref", "--verify", "refs/heads/feature/parity-branch").CombinedOutput(); err != nil {
		t.Fatalf("remote branch side effect: %v %s", err, out)
	}
	for _, argv := range [][]string{{"worktree", "list", "--json"}, {"worktree", "info", "worktree parity", "--json"}, {"worktree", "cleanup", "--json"}} {
		local, _, localCode := run(remote, "", argv...)
		forwarded := mustRun(argv...)
		if localCode != 0 || local != forwarded {
			t.Errorf("worktree parity %v: local %d %s remote %s", argv, localCode, local, forwarded)
		}
	}
	// MCP and skill attachment update files in the remote project, without a live AI process.
	project := filepath.Join(remote, "skill-project")
	write(filepath.Join(project, "README.md"), "fixture\n", 0600)
	mustRun("add", project, "--title", "attachments", "--cmd", "claude", "--json")
	mustRun("mcp", "attach", "attachments", "parity", "--json")
	if data, err := os.ReadFile(filepath.Join(project, ".mcp.json")); err != nil || !strings.Contains(string(data), "parity") {
		t.Fatalf("remote MCP side effect: %v %s", err, data)
	}
	write(filepath.Join(remote, ".config", "agent-deck", "skills", "pool", "parity", "SKILL.md"), "---\nname: parity\ndescription: Test fixture\n---\nTest skill.\n", 0600)
	mustRun("skill", "attach", "attachments", "parity", "--json")
	if _, err := os.Stat(filepath.Join(project, ".claude", "skills", "parity", "SKILL.md")); err != nil {
		t.Fatalf("remote skill side effect: %v", err)
	}

	// Read persisted slots independently of CLI output, which historically omitted account.
	assertAccount := func(title string) {
		t.Helper()
		found := false
		err := filepath.WalkDir(remote, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || d.Name() != "state.db" {
				return nil
			}
			db, err := statedb.Open(path)
			if err != nil {
				return err
			}
			defer db.Close()
			rows, err := db.LoadInstances()
			if err != nil {
				return err
			}
			for _, row := range rows {
				if row.Title == title {
					found = true
					if row.Account != "person_a" {
						t.Errorf("persisted account for %s: %q", title, row.Account)
					}
				}
			}
			return nil
		})
		if err != nil || !found {
			t.Fatalf("persisted account for %s: found=%v err=%v", title, found, err)
		}
	}
	assertAccount(launched)
	assertAccount("worktree parity")
	// Launch creates the worktree and starts an actual child with the selected
	// Claude directory. The probe replaces only the external paid tool.
	childEnv := filepath.Join(remote, "child-env")
	write(filepath.Join(shim, "claude"), "#!/bin/sh\nif [ \"$1\" = '--version' ]; then echo 2.0.0; exit 0; fi\nprintf '%s' \"$CLAUDE_CONFIG_DIR\" > '"+childEnv+"'\nexec sleep 600\n", 0700)
	launchWT := "launch worktree"
	t.Cleanup(func() { run(remote, "", "session", "stop", launchWT) })
	mustRun("launch", remote, "--title", launchWT, "--cmd", "claude", "--worktree", "launch-branch", "--new-branch", "--location", "subdirectory", "--account", "person_a", "--no-wait", "--json")
	assertAccount(launchWT)
	if out, err := exec.Command("git", "-C", remote, "show-ref", "--verify", "refs/heads/feature/launch-branch").CombinedOutput(); err != nil {
		t.Fatalf("launch branch: %v %s", err, out)
	}
	waitFor := func(label string, ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if ready() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal(label + " timeout")
	}
	waitFor("account child environment", func() bool {
		data, _ := os.ReadFile(childEnv)
		return string(data) == filepath.Join(remote, "claude-a")
	})

	// Actual remote send, file transport and output, through CLI and live tmux.
	receiver := filepath.Join(remote, "receiver.py")
	write(receiver, `import os, tty, hashlib
	tty.setraw(0)
	print("READY", flush=True)
	os.write(1, b"\r$ ")
	buf = b""
	while True:
	    data = os.read(0, 8192)
	    if not data: break
	    for byte in data:
	        if byte in (10, 13):
	            cleaned = buf.replace(b"\x1b[200~", b"").replace(b"\x1b[201~", b"")
	            print("\r\nRX:" + hashlib.sha256(cleaned).hexdigest() + ":" + str(len(cleaned)), flush=True)
	            os.write(1, b"\r$ ")
	            buf = b""
	        else:
	            buf += bytes([byte])
	            if byte >= 32: os.write(1, bytes([byte]))
	`, 0700)
	// Remove Go indentation from embedded Python fixture.
	data, _ := os.ReadFile(receiver)
	write(receiver, strings.ReplaceAll(string(data), "\n\t", "\n"), 0700)
	mustRun("add", remote, "--title", "receiver", "--cmd", "shell", "--wrapper", "python3 -u "+receiver, "--json")
	t.Cleanup(func() { run(remote, "", "session", "stop", "receiver") })
	mustRun("session", "start", "receiver", "--json")
	waitFor("receiver ready", func() bool {
		out, _, _ := run(remote, "", "session", "output", "receiver", "--json")
		return strings.Contains(out, "READY")
	})
	for n, file := range []bool{false, true} {
		payload := strings.Repeat(fmt.Sprintf("%dabc", n), 1024)
		args := []string{"send", "receiver", payload, "--no-wait", "--json"}
		if file {
			path := filepath.Join(controller, "actual-message")
			write(path, payload, 0600)
			args = []string{"send", "receiver", "--message-file", path, "--no-wait", "--json"}
		}
		result := mustRun(args...)
		var sent any
		if err := json.Unmarshal([]byte(result), &sent); err != nil {
			t.Fatalf("send JSON: %v %q", err, result)
		}
		receipt := fmt.Sprintf("RX:%x:%d", sha256.Sum256([]byte(payload)), len(payload))
		waitFor("actual send receipt", func() bool {
			out, _, _ := run(remote, "", "session", "output", "receiver", "--json")
			return strings.Contains(out, receipt)
		})
		local, _, code := run(remote, "", "session", "output", "receiver", "--json")
		forwarded := mustRun("output", "receiver", "--json")
		var l, r any
		if code != 0 || json.Unmarshal([]byte(local), &l) != nil || json.Unmarshal([]byte(forwarded), &r) != nil {
			t.Fatalf("output JSON required: %q %q", local, forwarded)
		}
		if !reflect.DeepEqual(l, r) {
			t.Fatalf("successful output differs: %s %s", local, forwarded)
		}
	}
	// Interrupt (the app's Stop button and Esc): a named key sent through the
	// passthrough reaches the pane of the session on the remote.
	mustRun("session", "send-keys", "receiver", "--named-key", "Escape", "--json")
	mustRun("session", "send-keys", "receiver", "--enter", "--json")
	escReceipt := fmt.Sprintf("RX:%x:1", sha256.Sum256([]byte{0x1b}))
	waitFor("Escape reaches the remote session", func() bool {
		out, _, _ := run(remote, "", "session", "output", "receiver", "--json")
		return strings.Contains(out, escReceipt)
	})
	// Destructive cleanup is restricted to a disposable merged orphan created
	// by this fixture. Confirm via streamed stdin and inspect Git + filesystem.
	if out, err := exec.Command("git", "-C", remote, "update-ref", "refs/remotes/origin/main", "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("published fixture ref: %v %s", err, out)
	}
	orphan := filepath.Join(remote, "disposable-orphan")
	if out, err := exec.Command("git", "-C", remote, "worktree", "add", "-b", "disposable-orphan", orphan).CombinedOutput(); err != nil {
		t.Fatalf("orphan fixture: %v %s", err, out)
	}
	out, stderr, code := run(controller, "yes\n", "remote", "lab", "worktree", "cleanup", "--force")
	if code != 0 {
		t.Fatalf("cleanup: %d %s %s", code, out, stderr)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan remains after cleanup: %v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", remote, "worktree", "list", "--porcelain").CombinedOutput(); err != nil || strings.Contains(string(out), orphan) {
		t.Fatalf("orphan registered after cleanup: %v %s", err, out)
	}

	// A server stub isolates transport semantics from send readiness and tool APIs.
	catalogJSON, err := json.Marshal(session.RemoteCreationCatalog{Version: 1, Commands: map[string][]session.RemoteCreationField{"add": creationCommandFields("add"), "launch": creationCommandFields("launch")}})
	if err != nil {
		t.Fatal(err)
	}
	serverScript := "#!/bin/sh\nif [ \"$1\" = add ] && [ \"$2\" = --capabilities ]; then\ncat <<'CREATION_CATALOG'\n" + string(catalogJSON) + "\nCREATION_CATALOG\nexit 0\nfi\nprintf '%s\\n' \"$@\"\ncat\nprintf 'remote diagnostic' >&2\nexit 43\n"
	write(filepath.Join(shim, "server"), serverScript, 0700)
	write(filepath.Join(controller, ".config", "agent-deck", "config.toml"), fmt.Sprintf("[remotes.lab]\nhost = 'test-host'\nagent_deck_path = '%s'\n", filepath.Join(shim, "server")), 0600)
	payload := strings.Repeat("line ' $value\n", 350)
	messageFile := filepath.Join(t.TempDir(), "message.txt")
	write(messageFile, payload, 0600)
	for _, source := range []string{messageFile, "-"} {
		for _, flag := range [][]string{{"--message-file", source}, {"--message-file=" + source}, {"-message-file", source}, {"-message-file=" + source}} {
			args := append([]string{"remote", "lab", "send", title}, flag...)
			out, stderr, code := run(controller, payload, args...)
			if code != 43 || stderr != "remote diagnostic" || !strings.HasSuffix(out, payload) || !strings.Contains(out, "--message-file\n-\n") {
				t.Errorf("message forwarding: code %d stderr %q output %q", code, stderr, out)
			}
		}
	}
	for _, args := range [][]string{
		{"launch", "--message", "--message-file=/must-not-read"},
		{"launch", "--title", "--message-file=/must-not-read"},
		{"launch", "--extra-arg", "--message-file=/must-not-read"},
		{"add", "--title", "--message-file=/must-not-read"},
		{"session", "send", title, "--message-file=", "literal"},
		{"session", "send", "--", title, "--message-file=/must-not-read"},
	} {
		out, stderr, code := run(controller, "", append([]string{"remote", "lab"}, args...)...)
		if code != 43 || stderr != "remote diagnostic" || out != strings.Join(args, "\n")+"\n" {
			t.Errorf("literal argv %v: %d %q %q", args, code, out, stderr)
		}
	}
	// An unregistered creation field must now stop at catalog validation,
	// even when an old transport-only stub would have accepted arbitrary argv.
	out, stderr, code = run(controller, "", "remote", "lab", "launch", "--allow-repo-scripts")
	if code != 2 || out != "" || !strings.Contains(stderr, "unsupported remote creation field --allow-repo-scripts") {
		t.Fatalf("unregistered creation field reached mutation: %d %q %q", code, out, stderr)
	}
	out, stderr, code = run(controller, "", "remote", "lab", "send", title, "--message-file", "/missing-superseded", "--message-file", messageFile)
	if code != 43 || stderr != "remote diagnostic" || !strings.HasSuffix(out, payload) {
		t.Errorf("last file wins: %d %q %q", code, out, stderr)
	}
	// A colliding configured name must never be interpreted as a local mutation.
	collisionConfig := fmt.Sprintf("[remotes.remove]\nhost = 'test-host'\nagent_deck_path = '%s'\n[remotes.list]\nhost = 'test-host'\n", filepath.Join(shim, "server"))
	configPath := filepath.Join(controller, ".config", "agent-deck", "config.toml")
	write(configPath, collisionConfig, 0600)
	if out, stderr, code := run(controller, "", "remote", "remove", "list"); code != 2 || !strings.Contains(out+stderr, "Ambiguous") {
		t.Errorf("collision: %d %q %q", code, out, stderr)
	}
	if data, err := os.ReadFile(configPath); err != nil || string(data) != collisionConfig {
		t.Fatalf("ambiguous execution mutated local config: %v", err)
	}
	if out, stderr, code := run(controller, "", "remote", "exec", "remove", "list"); code != 43 || out != "list\n" || stderr != "remote diagnostic" {
		t.Errorf("explicit exec: %d %q %q", code, out, stderr)
	}

}

// The passthrough allow-list must admit the session archive/unarchive verbs
// the TUI forwards, and keep refusing anything it does not name.
func TestRemoteCommandArgsSessionArchiveVerbs(t *testing.T) {
	for _, args := range [][]string{{"session", "archive", "id"}, {"session", "unarchive", "id", "--json"}} {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
		}
	}
	if _, err := remoteCommandArgs([]string{"session", "remove", "id"}); err == nil {
		t.Fatal("session remove must stay unsupported")
	}
}

// `session send-keys` types one key into the session's pane on the server.
// The app's Stop button and Esc send `--named-key Escape` this way, so the
// passthrough forwards the one-shot forms; the stdin stream stays local.
func TestRemoteCommandArgsSessionSendKeys(t *testing.T) {
	for _, args := range [][]string{
		{"session", "send-keys", "id", "--named-key", "Escape", "--json"},
		{"session", "send-keys", "--named-key=C-c", "my session"},
		{"session", "send-keys", "id", "--text", "-y", "--primary"},
		{"session", "send-keys", "id", "--enter", "-q"},
		{"session", "send-keys", "--help"},
	} {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Errorf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"session", "send-keys", "id", "--stream"}, "--stream is not forwarded"},
		{[]string{"session", "send-keys", "id", "--profile", "x"}, "unsupported option"},
		{[]string{"session", "send-keys", "id", "--named-key"}, "needs a value"},
		{[]string{"session", "send-keys", "id", "--text="}, "needs a value"},
		{[]string{"session", "send-keys", "id", "--enter=true"}, "takes no value"},
		{[]string{"session", "send-keys", "--enter"}, "expects 1 session"},
		{[]string{"session", "send-keys", "a", "b", "--enter"}, "expects 1 session"},
		{[]string{"send-keys", "id", "--enter"}, "unsupported remote command"},
	} {
		if _, err := remoteCommandArgs(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("remoteCommandArgs(%v) error = %v, want one containing %q", tc.args, err, tc.want)
		}
	}
}

// `session context` reads context-inspection data the server holds (transcripts,
// instruction files, MCP catalogue); the passthrough must forward it like the
// other read-only session verbs.
func TestRemoteCommandArgsSessionContext(t *testing.T) {
	for _, args := range [][]string{{"session", "context", "id"}, {"session", "context", "id", "--json"}} {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
		}
	}
}

// `session viewers` reads the server's own tmux clients (who is attached to
// a session there); the passthrough forwards it like the other read-only
// session verbs, and `show --json` / `list --json` carry the same field.
func TestRemoteCommandArgsSessionViewers(t *testing.T) {
	for _, args := range [][]string{{"session", "viewers", "id"}, {"session", "viewers", "id", "--json"}} {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
		}
	}
	if _, err := remoteCommandArgs([]string{"viewers", "id"}); err == nil {
		t.Fatal("bare viewers is not a command; only the session form is forwarded")
	}
}

// `session set` (title, title lock, parent, tool session id) is a plain
// registry update the server owns, so the passthrough forwards it verbatim.
func TestRemoteCommandArgsSessionSet(t *testing.T) {
	args := []string{"session", "set", "task", "title", "task 2"}
	got, err := remoteCommandArgs(args)
	if err != nil || !reflect.DeepEqual(got, args) {
		t.Fatalf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
	}
}

// The switch family runs ON the remote host: the passthrough forwards the
// session selector, the explicit target and the documented option set only.
// A path-shaped or unknown option never reaches the remote, so the switch
// engine there can never be pointed at a controller config dir or transcript.
func TestRemoteCommandArgsSessionSwitchVerbs(t *testing.T) {
	accept := [][]string{
		{"session", "switch-preview", "task"},
		{"session", "switch-preview", "task", "--to-account", "work", "--json"},
		{"session", "switch-preview", "task", "--to-harness=codex", "--max-chars", "4000"},
		{"session", "switch", "task", "--to-harness", "claude", "--to-account", "work", "--json"},
		{"session", "switch", "task", "--to-harness", "codex", "--confirm-context-loss", "--no-start", "--max-bytes", "8000"},
		{"session", "switch-account", "task", "work"},
		{"session", "switch-account", "task", "work", "--no-restart", "--json", "-q"},
		{"session", "switch", "--help"},
		{"session", "switch-preview", "-h"},
		{"session", "switch-preview", "my remote session", "--json"},
		{"session", "switch", "4b3dee00-1789328952", "--to-account", "ashesh.personal_2"},
	}
	for _, args := range accept {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
		}
	}
	reject := [][]string{
		{"session", "switch"},
		{"session", "switch-preview"},
		{"session", "switch-account", "task"},
		{"session", "switch-account", "task", "work", "extra"},
		{"session", "switch", "task", "--config-dir", "/tmp/x"},
		{"session", "switch", "task", "--to-harness"},
		{"session", "switch", "task", "--to-account", "--json"},
		{"session", "switch", "task", "--to-account=a=b"},
		{"session", "switch", "task", "--max-bytes", "lots"},
		{"session", "switch-preview", "task", "extra-positional"},
		{"session", "switch", "task", "--to-harness", "../claude"},
		{"session", "switch", "task", "--to-account", "wo rk"},
		{"session", "switch-account", "task", "/etc/passwd"},
		{"session", "switch", "task", "--"},
		// Selector shapes: paths, shell metacharacters, traversal and flag
		// lookalikes never reach the remote (its own selector resolves ids
		// and titles; nothing path-shaped is a session name).
		{"session", "switch", "/etc/passwd", "--to-account", "work"},
		{"session", "switch-preview", "../task"},
		{"session", "switch-preview", "task;id"},
		{"session", "switch-preview", "$(id)"},
		{"session", "switch-preview", "task\n"},
		{"session", "switch-account", "-task", "work"},
		{"session", "switch-account", "task", "../../.claude"},
		{"session", "switch-account", "task", "$HOME"},
	}
	for _, args := range reject {
		if _, err := remoteCommandArgs(args); err == nil {
			t.Fatalf("remoteCommandArgs(%v) must be refused", args)
		}
	}
}

// The skill lifecycle runs on the remote host: `skill attach` was already
// forwarded, but `skill detach` and `skill attached` were refused as
// "unsupported remote command" (rc.5 parity walk, g14), leaving no way to undo
// an attach over `remote <name>`. `session remove` stays refused: it is
// tracked as its own issue.
func TestRemoteCommandArgsSkillLifecycle(t *testing.T) {
	for _, args := range [][]string{
		{"skill", "attach", "id", "session-share", "--source", "pool"},
		{"skill", "detach", "id", "session-share", "--source", "pool"},
		{"skill", "detach", "id", "session-share", "--restart", "--json"},
		{"skill", "attached", "id"},
		{"skill", "attached", "id", "--json"},
	} {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
		}
	}
	for _, args := range [][]string{{"skill", "source", "add", "x"}, {"skill"}, {"session", "remove", "id"}} {
		if _, err := remoteCommandArgs(args); err == nil {
			t.Fatalf("remoteCommandArgs(%v) must stay unsupported", args)
		}
	}
}

// `session ownership inspect` is the read-only ownership receipt (#3108); only
// that subcommand, with an id and --json, may travel to a remote.
func TestRemoteCommandArgsSessionOwnershipInspect(t *testing.T) {
	for _, args := range [][]string{
		{"session", "ownership", "inspect", "abc"},
		{"session", "ownership", "inspect", "abc", "--json"},
		{"session", "ownership", "inspect", "--json", "abc"},
	} {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
		}
	}
	for _, args := range [][]string{
		{"session", "ownership"},
		{"session", "ownership", "reconcile", "abc", "--yes"},
		{"session", "ownership", "abandon", "abc"},
		{"session", "ownership", "status", "abc"},
		{"session", "ownership", "inspect", "abc", "--yes"},
		{"session", "ownership", "inspect"},
	} {
		if got, err := remoteCommandArgs(args); err == nil {
			t.Fatalf("remoteCommandArgs(%v) = %v; must stay unsupported", args, got)
		}
	}
}

// `--` ends the options of `session send-keys` as it does locally, so a
// session titled "-worker" can be targeted remotely. Exactly one session is
// still required after the separator.
func TestRemoteCommandArgsSessionSendKeysDoubleDash(t *testing.T) {
	for _, args := range [][]string{
		{"session", "send-keys", "--named-key", "Escape", "--", "-worker"},
		{"session", "send-keys", "--enter", "--", "--json"},
		{"session", "send-keys", "--", "id"},
	} {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Errorf("remoteCommandArgs(%v) = %v, %v; want the args unchanged", args, got, err)
		}
	}
	for _, args := range [][]string{
		{"session", "send-keys", "--named-key", "Escape", "--"},
		{"session", "send-keys", "--named-key", "Escape", "--", "-worker", "extra"},
		{"session", "send-keys", "id", "--enter", "--", "-worker"},
	} {
		if _, err := remoteCommandArgs(args); err == nil || !strings.Contains(err.Error(), "expects 1 session") {
			t.Errorf("remoteCommandArgs(%v) error = %v, want one containing %q", args, err, "expects 1 session")
		}
	}
}

// `session command` forwards only session-only /model switches with a closed
// option set (--json, --timeout, --wait-idle in both dash spellings).
func TestRemoteCommandArgsSessionCommand(t *testing.T) {
	accept := [][]string{
		{"session", "command", "abc", "/model opus"},
		{"session", "command", "abc", "/model opus", "--json"},
		{"session", "command", "abc", "/model sonnet", "-json"},
		{"session", "command", "--json", "abc", "/model haiku"},
		{"session", "command", "abc", "/model fable", "--timeout", "30s", "--wait-idle", "10s"},
		{"session", "command", "abc", "/model default", "-timeout", "1m", "-wait-idle", "5s"},
		{"session", "command", "abc", "/model claude-opus-5-5[1m]", "--timeout=45s", "--wait-idle=0s", "--json"},
		{"session", "command", "abc", "/model opus[1m]", "-timeout=30s", "-wait-idle=15s", "-json"},
		{"session", "command", "abc", "/model opus", "--timeout=1ms", "--wait-idle=0"},
		{"session", "command", "abc", "/model opus", "--timeout=30m", "--wait-idle=30m"},
		{"session", "command", "abc", "/model opus", "-timeout=30m", "-wait-idle=30m"},
		{"session", "command", "abc", "/model kimi-k2", "--json"},
		{"session", "command", "abc", "/model deepseek-chat", "--json"},
		{"session", "command", "abc", "/model qwen3-coder", "--json"},
		{"session", "command", "abc", "/model us.anthropic.claude-opus-4-6-v1:0", "--json"},
		{"session", "command", "abc", "/model anthropic/claude-opus-4-6", "--json"},
		{"session", "command", "abc", "/model claude-opus-4-6@20250514", "--json"},
		{"session", "command", "abc", "/model arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-6-v1:0", "--json"},
		{"session", "command", "my remote session", "/model Haiku 5.5", "--json"},
		{"session", "command", "--help"},
		{"session", "command", "-h"},
	}
	for _, args := range accept {
		got, err := remoteCommandArgs(args)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Errorf("remoteCommandArgs(%v) = %v, %v; want args unchanged", args, got, err)
		}
	}

	reject := []struct {
		args []string
		want string
	}{
		// Non-/model commands stay refused with a clear sentence.
		{[]string{"session", "command", "abc", "/login"}, "refused"},
		{[]string{"session", "command", "abc", "/logout"}, "refused"},
		{[]string{"session", "command", "abc", "/logout now"}, "refused"},
		{[]string{"session", "command", "abc", "/compact"}, "forwards /model only"},
		{[]string{"session", "command", "abc", "/clear"}, "forwards /model only"},
		{[]string{"session", "command", "abc", "/exit"}, "forwards /model only"},
		{[]string{"session", "command", "abc", "/catchup"}, "forwards /model only"},
		{[]string{"session", "command", "abc", "/model"}, "pass a model id"},
		{[]string{"session", "command", "abc", "opus"}, "not a slash command"},
		{[]string{"session", "command", "abc", ""}, "not a slash command"},
		// Closed option set: --background, -p/--profile, second-hop flags, etc.
		{[]string{"session", "command", "abc", "/model opus", "--background"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "-background"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "-p", "other"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "--profile", "other"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "--host", "other"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "--remote", "other"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "--result-file", "/tmp/x"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "--dry-run"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "-q"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "---json"}, "unsupported option"},
		{[]string{"session", "command", "abc", "/model opus", "--json=true"}, "takes no value"},
		{[]string{"session", "command", "abc", "/model opus", "--timeout"}, "needs a value"},
		{[]string{"session", "command", "abc", "/model opus", "--timeout", "--json"}, "needs a value"},
		{[]string{"session", "command", "abc", "/model opus", "--timeout=0"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "--timeout=0s"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "--timeout=-5s"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "--timeout=30m1s"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "--timeout=100000h"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "-timeout=100000h"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "--timeout=bogus"}, "invalid duration"},
		{[]string{"session", "command", "abc", "/model opus", "--wait-idle"}, "needs a value"},
		{[]string{"session", "command", "abc", "/model opus", "--wait-idle=-1s"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "--wait-idle=30m1s"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "--wait-idle=100000h"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "-wait-idle=100000h"}, "30m"},
		{[]string{"session", "command", "abc", "/model opus", "--wait-idle=nope"}, "invalid duration"},
		// Second hop via `remote <host> remote <host2> ...` stays refused.
		{[]string{"remote", "other", "session", "command", "abc", "/model opus"}, "unsupported remote command"},
		// Session reference validation: no missing ref, no current, no leading '-', no controls/format chars, no '--'.
		{[]string{"session", "command", "/model opus"}, "expects 2 arguments"},
		{[]string{"session", "command", "abc", "/model opus", "extra"}, "expects 2 arguments"},
		{[]string{"session", "command", "current", "/model opus"}, `not "current"`},
		{[]string{"session", "command", "-worker", "/model opus"}, "unsupported option"},
		{[]string{"session", "command", "-", "/model opus"}, "unsupported option"},
		{[]string{"session", "command", "--", "-worker", "/model opus"}, "unsupported option"},
		{[]string{"session", "command", "   ", "/model opus"}, "empty"},
		{[]string{"session", "command", "abc\ndef", "/model opus"}, "control"},
		{[]string{"session", "command", "abc\x1b[31m", "/model opus"}, "control"},
		{[]string{"session", "command", "abc\u202edef", "/model opus"}, "format"},
		{[]string{"session", "command", "abc\u200bdef", "/model opus"}, "format"},
		// Model text injection/control-character guards (including leading/trailing controls before TrimSpace).
		{[]string{"session", "command", "abc", "\n/model opus\n"}, "control"},
		{[]string{"session", "command", "abc", "\t/model opus\t"}, "control"},
		{[]string{"session", "command", "abc", "/model opus\r\n"}, "control"},
		{[]string{"session", "command", "abc", "\r/model opus"}, "control"},
		{[]string{"session", "command", "abc", "/model opus\u202e"}, "control"},
		{[]string{"session", "command", "abc", "/model opus\u2028"}, "control"},
		{[]string{"session", "command", "abc", "/model opus\nid"}, "control"},
		{[]string{"session", "command", "abc", "/model opus\x1b[A"}, "control"},
		{[]string{"session", "command", "abc", "/model opus(x)"}, "not a valid model"},
		{[]string{"session", "command", "abc", "/model opus fable"}, "not a valid model"},
		{[]string{"session", "command", "abc", "/model default junk"}, "not a valid model"},
		{[]string{"session", "command", "abc", "/model default[1m]"}, "not a valid model"},
		{[]string{"session", "command", "abc", "/model opus; id"}, "disallowed character"},
		{[]string{"session", "command", "abc", "/model $(id)"}, "disallowed character"},
		{[]string{"session", "command", "abc", "/model opus && id"}, "disallowed character"},
		{[]string{"session", "command", "abc", "/model opus | cat"}, "disallowed character"},
		{[]string{"session", "command", "abc", "/model 'opus'"}, "disallowed character"},
		{[]string{"session", "command", "abc", "/model -flag"}, "must not start with '-'"},
		// Bare top-level `command` is never forwarded.
		{[]string{"command", "abc", "/model opus"}, "unsupported remote command"},
	}
	for _, tc := range reject {
		if got, err := remoteCommandArgs(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("remoteCommandArgs(%v) = (%v, %v), want error containing %q", tc.args, got, err, tc.want)
		}
	}
}

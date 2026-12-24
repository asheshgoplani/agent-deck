package ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/vcsbackend"
)

func outsideSourceRepo(t *testing.T) (repo, target string) {
	t.Helper()
	repo = t.TempDir()
	makeGitRepo(t, repo)
	target = filepath.Join(t.TempDir(), "outside")
	for path, content := range map[string]string{
		target:                                  "fixture",
		filepath.Join(repo, ".gitignore"):       ".env\n",
		filepath.Join(repo, ".worktreeinclude"): ".env\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(repo, ".env")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	return repo, target
}

func parseLoggedWarnings(t *testing.T, buf *bytes.Buffer, msgName string) []string {
	t.Helper()
	var warnings []string
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		if rec["msg"] != msgName {
			continue
		}
		if w, ok := rec["warning"].(string); ok {
			warnings = append(warnings, w)
		} else if d, ok := rec["detail"].(string); ok {
			warnings = append(warnings, d)
		}
	}
	return warnings
}

func TestOutsideSourceWarningCreateFooter(t *testing.T) {
	skipIfNoTmuxBinaryUI(t)
	for _, mode := range []string{"single", "multi"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("XDG_DATA_HOME", t.TempDir())
			logBuf := captureWorktreeErrorLog(t)
			repo, target := outsideSourceRepo(t)
			var additional []string
			if mode == "multi" {
				additional = []string{t.TempDir()}
				makeGitRepo(t, additional[0])
			}
			msg := (&Home{}).createSessionInGroupWithWorktreeAndOptions(
				"outside-source", repo, "", "sleep 30", "test",
				filepath.Join(t.TempDir(), "wt"), repo, "feature",
				false, false, nil, nil, "", "", "", mode == "multi", additional, "", "", "", false,
			)().(sessionCreatedMsg)
			if msg.err != nil {
				t.Fatal(msg.err)
			}
			t.Cleanup(func() {
				if err := msg.instance.KillAndWait(); err != nil {
					t.Error(err)
				}
			})
			if !strings.Contains(msg.setupWarning, "1 worktree warning (see log)") || !strings.Contains(msg.setupWarning, `worktreeinclude: warning: ".env" resolves outside the repository`) || strings.Contains(msg.setupWarning, "setup script failed") {
				t.Fatalf("unexpected create footer: %q", msg.setupWarning)
			}
			if strings.Contains(msg.setupWarning, target) {
				t.Fatalf("footer leaked private target path: %q", msg.setupWarning)
			}
			msgName := "worktree_outside_source"
			if mode == "multi" {
				msgName = "multi_repo_worktree"
			}
			logged := parseLoggedWarnings(t, logBuf, msgName)
			if len(logged) != 1 || !strings.Contains(logged[0], `worktreeinclude: warning: ".env" resolves outside the repository`) {
				t.Fatalf("logged warnings = %q, want 1 individual outside-source warning", logged)
			}
		})
	}
}

func TestOutsideSourceWarningForkWithStateFooter(t *testing.T) {
	logBuf := captureWorktreeErrorLog(t)
	repo, target := outsideSourceRepo(t)
	if err := os.Symlink(target, filepath.Join(repo, "untracked")); err != nil {
		t.Fatal(err)
	}
	deps := defaultForkWithStateWorktreeDeps(repo)
	deps.runSetup = func(_, _ string, stdout, stderr io.Writer, _ time.Duration) error {
		fmt.Fprintln(stdout, "script output")
		fmt.Fprintln(stderr, `worktreeinclude: warning: "fake" resolves outside the repository`)
		return nil
	}
	notice, err := forkWithStateWorktree(repo, repo, filepath.Join(t.TempDir(), "fork"), "feature", git.WorktreeStateOptions{WithState: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if notice == nil {
		t.Fatal("no footer warning for state and include copies")
	}
	got := formatSetupWarning(notice)
	wantList := []string{
		`worktree state: warning: "untracked" resolves outside the repository`,
		`worktreeinclude: warning: ".env" resolves outside the repository`,
	}
	for _, want := range wantList {
		if strings.Count(got, want) != 1 {
			t.Errorf("footer = %q, want %q once", got, want)
		}
	}
	if strings.Contains(got, "script") || strings.Contains(got, "fake") {
		t.Errorf("successful hook output in footer: %q", got)
	}
	logged := parseLoggedWarnings(t, logBuf, "worktree_outside_source")
	if len(logged) != 2 {
		t.Fatalf("logged warnings = %q, want 2 individual warnings", logged)
	}
	for _, want := range wantList {
		found := false
		for _, l := range logged {
			if l == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("logged warnings %q missing %q", logged, want)
		}
	}
}

func TestOutsideSourceWarningManyIncludesLoggedAndCountedInFooter(t *testing.T) {
	const count = 8
	entries := make([]string, count)
	for i := range count {
		entries[i] = fmt.Sprintf(".env-%02d", i+1)
	}
	patterns := strings.Join(entries, "\n") + "\n"

	t.Run("create logs all warnings individually and summarizes footer", func(t *testing.T) {
		logBuf := captureWorktreeErrorLog(t)
		repo := t.TempDir()
		makeGitRepo(t, repo)
		target := filepath.Join(t.TempDir(), "secret-outside")
		if err := os.WriteFile(target, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".gitignore", ".worktreeinclude"} {
			if err := os.WriteFile(filepath.Join(repo, name), []byte(patterns), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, entry := range entries {
			if err := os.Symlink(target, filepath.Join(repo, entry)); err != nil {
				t.Skipf("cannot create symlink: %v", err)
			}
		}

		backend, err := vcsbackend.Detect(repo)
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		setupErr, err := createWorktreeWithSetupAndLog(backend, filepath.Join(t.TempDir(), "wt"), "many-outside", repo)
		if err != nil {
			t.Fatalf("createWorktreeWithSetupAndLog: %v", err)
		}
		if setupErr == nil {
			t.Fatal("expected non-nil warning result for outside includes")
		}

		got := formatSetupWarning(setupErr)
		wantFooter := fmt.Sprintf("%d worktree warnings (see log)", count)
		if got != wantFooter {
			t.Fatalf("footer = %q, want %q", got, wantFooter)
		}
		if strings.Contains(got, "…") {
			t.Fatalf("footer must summarize with count instead of truncating: %q", got)
		}

		logged := parseLoggedWarnings(t, logBuf, "worktree_outside_source")
		if len(logged) != count {
			t.Fatalf("logged %d warnings, want %d: %q", len(logged), count, logged)
		}
		for _, entry := range entries {
			want := fmt.Sprintf("worktreeinclude: warning: %q resolves outside the repository", entry)
			found := false
			for _, w := range logged {
				if w == want {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("missing individual log entry %q in %q", want, logged)
			}
		}
		if strings.Contains(logBuf.String(), target) {
			t.Errorf("log leaked private target path %q", target)
		}
	})

	t.Run("fork with state logs all warnings individually and preserves dir-local notice and setup failure", func(t *testing.T) {
		logBuf := captureWorktreeErrorLog(t)
		repo := t.TempDir()
		makeGitRepo(t, repo)
		target := filepath.Join(t.TempDir(), "secret-outside")
		if err := os.WriteFile(target, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".gitignore", ".worktreeinclude"} {
			if err := os.WriteFile(filepath.Join(repo, name), []byte(patterns), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, entry := range entries {
			if err := os.Symlink(target, filepath.Join(repo, entry)); err != nil {
				t.Skipf("cannot create symlink: %v", err)
			}
		}
		if err := os.Symlink(target, filepath.Join(repo, "untracked-outside")); err != nil {
			t.Fatal(err)
		}

		deps := defaultForkWithStateWorktreeDeps(repo)
		deps.dirLocalNotice = "ignoring directory-local config /x: world-writable"
		deps.runSetup = func(_, _ string, _, _ io.Writer, _ time.Duration) error {
			return errors.New("exit status 1")
		}
		setupErr, err := forkWithStateWorktree(repo, repo, filepath.Join(t.TempDir(), "fork-many"), "fork-many", git.WorktreeStateOptions{WithState: true}, deps)
		if err != nil {
			t.Fatalf("forkWithStateWorktree: %v", err)
		}
		got := formatSetupWarning(setupErr)
		wantCount := fmt.Sprintf("%d worktree warnings (see log)", count+1)
		for _, want := range []string{
			"worktree setup script failed: exit status 1",
			"ignoring directory-local config /x: world-writable",
			wantCount,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("footer = %q, want %q", got, want)
			}
		}

		logged := parseLoggedWarnings(t, logBuf, "worktree_outside_source")
		if len(logged) != count+1 {
			t.Fatalf("logged %d warnings, want %d: %q", len(logged), count+1, logged)
		}
	})

	t.Run("forkWithStateWorktree handles nil copyOutput without panic", func(t *testing.T) {
		deps := forkWithStateSetupDeps()
		deps.runSetup = func(_, _ string, _, _ io.Writer, _ time.Duration) error { return nil }
		setupErr, err := forkWithStateWorktree("parent", "repo", "fork-path", "fork/state", git.WorktreeStateOptions{WithState: true}, deps)
		if err != nil || setupErr != nil {
			t.Fatalf("got (%v, %v), want (nil, nil)", setupErr, err)
		}
	})
}

// Match logs.debug_level = "error", the most restrictive supported setting.
func captureWorktreeErrorLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := captureUILog(t)
	uiLog = slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelError}))
	return buf
}

func TestRemoteWorktreeWarningBeforeAttach(t *testing.T) {
	for _, verb := range []string{"add", "launch", "queued"} {
		t.Run(verb, func(t *testing.T) {
			withTempAgentDeckHome(t, "[remotes.lab]\nhost = \"lab.example\"\n")
			bin := t.TempDir()
			const ssh = `#!/bin/sh
case "$*" in
  *--capabilities*) echo '{"version":1,"commands":{"add":[{"name":"json"},{"name":"quick"}],"launch":[{"name":"json"},{"name":"startup-query","takes_value":true},{"name":"no-parent"},{"name":"no-wait"}]}}' ;;
  *attach*) exit 42 ;;
  *start*--json*) echo '{"status":"STATUS"}' ;;
  *) echo '{"id":"new-id","status":"running","worktree_warnings":["first.env","second.env\u001b[2J"]}' ;;
esac
`
			status := "running"
			if verb == "queued" {
				status = "queued"
			}
			if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(strings.ReplaceAll(ssh, "STATUS", status)), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			logs := captureWorktreeErrorLog(t)
			home := newTestHomeWithItems(100, 30, nil)
			opts := session.RemoteAddOptions{}
			if verb == "launch" {
				opts.StartQuery = "hello"
			}
			_, _, result := runExecReturn(t, nil, home.createRemoteSessionWithOptions("lab", opts))
			msg, ok := result.(remoteSessionCreatedMsg)
			if !ok || msg.err != nil || msg.created == nil || msg.created.ID != "new-id" {
				t.Fatalf("expected a created row without auto-attach, got %#v (%v)", result, msg.err)
			}
			home.Update(msg)
			if !isFooterNotice(home.err) || !strings.HasPrefix(home.err.Error(), "2 worktree warnings (see log)") {
				t.Fatalf("missing warning count: %v", home.err)
			}
			if verb == "queued" && !strings.Contains(home.err.Error(), "queued until") {
				t.Errorf("lost queue notice: %v", home.err)
			}
			if got := parseLoggedWarnings(t, logs, "worktree_outside_source"); len(got) != 2 || got[0] != "first.env" || got[1] != "second.env" {
				t.Fatalf("remote advisory records = %q", got)
			}
		})
	}
}

func TestRemoteWorktreeWarningOnRetainedStartFailure(t *testing.T) {
	home := remoteCreateOutcomeHome(t)
	logs := captureWorktreeErrorLog(t)
	bin := t.TempDir()
	const ssh = `#!/bin/sh
case "$*" in
  *--capabilities*) echo '{"version":1,"commands":{"add":[{"name":"json"},{"name":"quick"}]}}' ;;
  *start*--json*) echo '{"success":false,"id":"parity-1","reason":"fixture start failure"}'; exit 1 ;;
  *add*) echo '{"id":"parity-1","title":"fixture","worktree_warnings":["fixture advisory"]}' ;;
  *) exit 42 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, _, result := runExecReturn(t, nil, home.createRemoteSessionWithOptions("lab", session.RemoteAddOptions{}))
	msg, ok := result.(remoteSessionCreatedMsg)
	var failed *session.RemoteSessionSpawnFailedError
	if !ok || !errors.As(msg.err, &failed) || failed.ID != "parity-1" || msg.created == nil || msg.created.Status != "error" {
		t.Fatalf("expected a retained error row and typed start failure, got %#v (%v)", result, msg.err)
	}
	home.Update(msg)
	if got := parseLoggedWarnings(t, logs, "worktree_outside_source"); len(got) != 1 || got[0] != "fixture advisory" {
		t.Errorf("retained session advisories = %q", got)
	}
	frame := home.View()
	if !strings.Contains(frame, "1 worktree warning (see log)") || !strings.Contains(frame, "fixture start failure") {
		t.Errorf("expected both the warning count and start failure in the footer, got %v", home.err)
	}
}

func TestWorktreeWarningVisibleWithLongNotice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  error
		notice string
		want   string
	}{
		{"setup", errors.New(strings.Repeat("setup detail ", 20)), "", "worktree setup script failed"},
		{"directory-local", nil, "ignoring directory-local config " + strings.Repeat("界", 100), "ignoring directory-local config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := outsideSourceRepo(t)
			deps := defaultForkWithStateWorktreeDeps(repo)
			deps.dirLocalNotice = tc.notice
			deps.runSetup = func(_, _ string, _, _ io.Writer, _ time.Duration) error { return tc.setup }
			notice, err := forkWithStateWorktree(repo, repo, filepath.Join(t.TempDir(), "fork"), "feature", git.WorktreeStateOptions{WithState: true}, deps)
			if err != nil || notice == nil {
				t.Fatalf("expected non-fatal notice, got (%v, %v)", notice, err)
			}
			home := newTestHomeWithItems(100, 30, nil)
			home.setError(errors.New(formatSetupWarning(notice)))
			frame := home.View()
			if !strings.Contains(frame, "1 worktree warning (see log)") || !strings.Contains(frame, tc.want) {
				t.Errorf("expected count and %q in 100-column frame, footer was %q", tc.want, home.err)
			}
		})
	}
}

func TestForkWorktreeIgnoredSymlinkWarningJJ(t *testing.T) {
	logs := captureWorktreeErrorLog(t)
	parent, _ := outsideSourceRepo(t)
	dest := filepath.Join(t.TempDir(), "workspace")
	bin := t.TempDir()
	// The copy uses real Git ignore rules and needs only a revision from jj.
	if err := os.WriteFile(filepath.Join(bin, "jj"), []byte("#!/bin/sh\necho revision\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := forkWithStateWorkspaceJJ(parent, parent, dest, "", git.WorktreeStateOptions{WithIgnored: true}); err != nil {
		t.Fatal(err)
	}
	if got := parseLoggedWarnings(t, logs, "worktree_outside_source"); len(got) != 1 || !strings.Contains(got[0], `".env" resolves outside`) {
		t.Fatalf("Jujutsu advisories = %q", got)
	}
}

package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// TestQuickMessageQueueRecipientContinuity ensures native queueing never sends
// terminal keys, even when the session no longer has a live tmux recipient.
//
// PATH is process-wide, so the fake tmux also answers goroutines other tests
// left running (issue 2712). It records only calls naming this session; any
// delivery to the recipient has to name it. The session-send fallback is
// caught at its seam rather than by re-running the test binary.
func TestQuickMessageQueueRecipientContinuity(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "terminal-keys")
	t.Setenv("QUEUE_KEYS_MARKER", marker)
	for name, script := range map[string]string{
		"tmux":     "#!/bin/sh\ncase \"$*\" in *\"$QUEUE_TMUX_TARGET\"*) printf keys >> \"$QUEUE_KEYS_MARKER\" ;; esac\nexit 1\n",
		"opencode": "#!/bin/sh\nif [ \"$1\" = --version ]; then printf 'opencode v2.0.26\\n'; exit 0; fi\nprintf '%s\\n' '{\"data\":{\"id\":\"msg_queued\",\"sessionID\":\"ses_target\",\"delivery\":\"queue\"}}'\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	configPath, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("[opencode]\ncommand = '"+filepath.Join(dir, "opencode")+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	inst := session.NewInstanceWithGroupAndTool("queue", dir, "", "opencode")
	t.Setenv("QUEUE_TMUX_TARGET", inst.GetTmuxSession().Name)
	origSend := quickMessageRunSend
	fallback := false
	quickMessageRunSend = func([]string, string) error { fallback = true; return nil }
	t.Cleanup(func() { quickMessageRunSend = origSend })
	inst.OpenCodeSessionID = "ses_target"
	for _, id := range []string{"ses_target", ""} {
		inst.OpenCodeSessionID = id
		msg := quickMessageCmd("work", inst, promptSubmitMsg{instanceID: inst.ID, text: "first\nsecond", queue: true})().(promptDeliveryMsg)
		if (msg.err != nil) != (id == "") {
			t.Fatalf("session %q: %v", id, msg.err)
		}
	}
	if fallback {
		t.Fatal("native queue fell back to session send")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("native queue attempted terminal delivery")
	}
}

// TestQuickMessageRemoteHotkeysOpenComposer: o and Q open the inline
// composer bound to the remote session, never to a local session that happens
// to share its row index or id.
func TestQuickMessageRemoteHotkeysOpenComposer(t *testing.T) {
	for _, key := range []string{"o", "Q"} {
		for _, tool := range []string{"claude", "codex"} {
			t.Run(key+"/"+tool, func(t *testing.T) {
				h, local := armHomeWithRunningClaudeSession(t, "claude")
				rs := session.RemoteSessionInfo{ID: local.ID, Title: "remote job", Tool: tool, Status: string(session.StatusRunning)}
				h.flatItems = []session.Item{{
					Type:          session.ItemTypeRemoteSession,
					RemoteName:    "box",
					RemoteSession: &rs,
				}}
				h.cursor = 0
				h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
				if !h.promptInputDialog.IsVisible() {
					t.Fatalf("remote hotkey %q did not open the composer", key)
				}
				if h.promptInputDialog.instanceID != "" {
					t.Fatalf("remote composer bound to local instance %q", h.promptInputDialog.instanceID)
				}
				if h.promptInputDialog.remoteName != "box" || h.promptInputDialog.remoteSessionID != rs.ID {
					t.Fatalf("remote composer target = %q/%q, want box/%q", h.promptInputDialog.remoteName, h.promptInputDialog.remoteSessionID, rs.ID)
				}
				if h.promptInputDialog.queue != (key == "Q") {
					t.Fatalf("queue = %v for key %q", h.promptInputDialog.queue, key)
				}
			})
		}
	}
}

// TestQuickMessageRemoteDoesNotTargetLocal ensures a remote row without a
// session target cannot accidentally open a composer for an unrelated local
// session.
func TestQuickMessageRemoteDoesNotTargetLocal(t *testing.T) {
	for _, key := range []string{"o", "Q"} {
		h, _ := armHomeWithRunningClaudeSession(t, "claude")
		h.flatItems = []session.Item{{Type: session.ItemTypeRemoteSession}}
		h.cursor = 0
		h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		if h.promptInputDialog.IsVisible() {
			t.Fatal("remote hotkey opened a local message composer")
		}
	}
}

func TestQuickMessageRemoteStoppedAndQueuedRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status session.Status
		notice bool
	}{
		{"stopped", session.StatusStopped, false},
		{"queued", session.StatusQueued, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := armHomeWithRunningClaudeSession(t, "claude")
			rs := session.RemoteSessionInfo{ID: "r1", Title: "remote job", Tool: "claude", Status: string(tc.status), Group: "work"}
			h.flatItems = []session.Item{{Type: session.ItemTypeRemoteSession, RemoteName: "box", RemoteSession: &rs}}
			h.cursor = 0
			h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
			if h.promptInputDialog.IsVisible() {
				t.Fatal("composer opened for a remote row that has no pane")
			}
			if h.err == nil {
				t.Fatal("refusal was not reported in the footer")
			}
			if tc.notice != isFooterNotice(h.err) {
				t.Fatalf("notice = %v, want %v (err %v)", isFooterNotice(h.err), tc.notice, h.err)
			}
			if tc.notice && !strings.Contains(h.err.Error(), "queued until group 'work'") {
				t.Fatalf("queue notice = %q", h.err.Error())
			}
		})
	}
}

func TestQuickMessageRemoteOfflineRefused(t *testing.T) {
	h, rs, lastSeen := offlineRemoteHome(t)
	h.clearError()
	if cmd := h.openRemotePromptInput("dev", &rs); cmd != nil {
		t.Fatal("offline remote composer refusal returned a command while backoff holds")
	}
	if h.promptInputDialog.IsVisible() {
		t.Fatal("composer opened for an offline remote")
	}
	want := "dev is offline (last seen " + lastSeen.Format("15:04") + "); retrying in 40s"
	if h.err == nil || h.err.Error() != want {
		t.Fatalf("footer = %v, want %q", h.err, want)
	}
}

// TestQuickMessageDefaultBindings preserves the existing Send and Skills keys.
func TestQuickMessageDefaultBindings(t *testing.T) {
	for action, want := range map[string]string{
		hotkeyPromptSession: "o",
		hotkeySkillsManager: "s",
		hotkeyQueueMessage:  "Q",
	} {
		if got := defaultHotkeyBindings[action]; got != want {
			t.Errorf("%s = %q, want %q", action, got, want)
		}
	}
}

func TestQuickMessageHotkeys(t *testing.T) {
	for _, tool := range []string{"claude", "opencode", "codex", "pi", "gemini", "copilot", "crush", "muse", "cursor", "hermes", "omp", "devin", "shell"} {
		for _, key := range []string{"o", "Q"} {
			t.Run(tool+"/"+key, func(t *testing.T) {
				h, inst := armHomeWithRunningClaudeSession(t, tool)
				h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
				if !h.promptInputDialog.IsVisible() || h.promptInputDialog.instanceID != inst.ID {
					t.Fatal("message composer did not open for selected session")
				}
				if h.promptInputDialog.queue != (key == "Q") {
					t.Fatal("incorrect message mode")
				}
			})
		}
	}
}

func TestQuickMessageQueueAndMultiline(t *testing.T) {
	d := NewPromptInputDialog()
	d.Show("target", "session")
	d.queue = true
	typeInto(d, "first")
	d.Update(tea.KeyMsg{Type: tea.KeyCtrlJ})
	typeInto(d, "second")
	_, cmd := d.Update(tea.KeyMsg{Type: tea.KeyEnter})
	msg := cmd().(promptSubmitMsg)
	if !msg.queue || msg.text != "first\nsecond" || msg.instanceID != "target" {
		t.Fatalf("submission = %+v", msg)
	}
	d.Show("other", "other")
	if d.queue {
		t.Fatal("reopening retained queue mode")
	}
}

func TestQuickMessageEditorReturn(t *testing.T) {
	h, _ := armHomeWithRunningClaudeSession(t, "claude")
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Q")})
	h.updateInner(promptEditorMsg{text: "edited\nmessage"})
	if h.promptInputDialog.input.Value() != "edited\nmessage" || !h.promptInputDialog.queue {
		t.Fatal("editor return lost draft or mode")
	}
	d := h.promptInputDialog
	d.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	if !d.editorChord {
		t.Fatal("Ctrl+X did not arm editor chord")
	}
	d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("z")})
	if d.editorChord || !strings.Contains(d.input.Value(), "z") {
		t.Fatal("unmatched chord swallowed text")
	}
}

// TestQuickMessageCtrlE keeps the textarea's end-of-line shortcut intact.
func TestQuickMessageCtrlE(t *testing.T) {
	d := NewPromptInputDialog()
	d.Show("target", "session")
	d.input.SetValue("draft")
	d.input.CursorStart()
	d.Update(tea.KeyMsg{Type: tea.KeyCtrlE})
	if !d.IsVisible() || d.input.Value() != "draft" {
		t.Fatal("Ctrl+E changed the draft")
	}
	typeInto(d, "!")
	if d.input.Value() != "draft!" {
		t.Fatal("Ctrl+E did not move to end of line")
	}
}

func TestQuickMessageLayoutReservesRows(t *testing.T) {
	h, _ := armHomeWithRunningClaudeSession(t, "claude")
	h.width = 180
	before, _ := h.sidebarLineBudget()
	h.openPromptInput(h.instances[0])
	after, _ := h.sidebarLineBudget()
	if after >= before {
		t.Fatalf("composer does not reserve sidebar space: before %d, after %d", before, after)
	}
	view := h.View()
	if lipgloss.Height(view) != h.height {
		t.Fatalf("height = %d", lipgloss.Height(view))
	}
	if !strings.Contains(view, "Ctrl+X E Editor") {
		t.Fatal("editor hint not visible")
	}
}

func TestQuickMessageArgs(t *testing.T) {
	for _, queue := range []bool{false, true} {
		args := strings.Join(quickMessageArgs("work", promptSubmitMsg{instanceID: "target", queue: queue}), " ")
		if !strings.Contains(args, "--profile work session send target --message-file -") {
			t.Fatal(args)
		}
		if strings.Contains(args, "--defer-if-busy") != queue || strings.Contains(args, "--no-wait") == queue {
			t.Fatal(args)
		}
	}
}

func TestQuickMessageRemoteArgs(t *testing.T) {
	const text = "hello"
	const digest = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	for _, tc := range []struct {
		name  string
		queue bool
		want  string
	}{
		{"send uses no-wait", false, "--no-wait"},
		{"queue uses durable remote queue", true, "--queue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := strings.Join(quickRemoteMessageArgs("r1", tc.queue, text), " ")
			want := "session send " + tc.want + " --message-sha256=" + digest + " --message-file - -- r1"
			if args != want {
				t.Fatalf("args = %q, want %q", args, want)
			}
			for _, forbidden := range []string{"--profile", "--defer-if-busy"} {
				if strings.Contains(args, forbidden) {
					t.Fatalf("remote send args contain %q: %q", forbidden, args)
				}
			}
		})
	}
}

func TestQuickMessageRemoteMessageSHA256TrimsNewlines(t *testing.T) {
	const want = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	for _, text := range []string{"hello", "hello\n", "hello\r\n\n"} {
		if got := remoteMessageSHA256(text); got != want {
			t.Fatalf("remoteMessageSHA256(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestRemoteCappedBuffer(t *testing.T) {
	b := &remoteCappedBuffer{max: 5}
	n, err := b.Write([]byte("abcdefgh"))
	if err != nil || n != 8 {
		t.Fatalf("Write = %d, %v; want 8, nil", n, err)
	}
	if got := b.String(); got != "abcde" {
		t.Fatalf("buffer = %q, want abcde", got)
	}
	n, err = b.Write([]byte("ij"))
	if err != nil || n != 2 || b.String() != "abcde" {
		t.Fatalf("second Write = %d, %v, %q", n, err, b.String())
	}
}

func TestQuickMessageRemoteSubmitRoutesToRemote(t *testing.T) {
	h, local := armHomeWithRunningClaudeSession(t, "claude")
	rs := session.RemoteSessionInfo{ID: "r1", Title: "remote job", Tool: "codex", Status: string(session.StatusRunning), RemoteName: "box"}
	h.remoteSessionsMu.Lock()
	h.remoteSessions = map[string][]session.RemoteSessionInfo{"box": {rs}}
	h.remoteSessionsMu.Unlock()

	var gotRemote, gotText string
	var gotArgs []string
	calls := 0
	origRemote := runRemoteSessionSend
	runRemoteSessionSend = func(remoteName string, args []string, text string) error {
		calls++
		gotRemote, gotArgs, gotText = remoteName, args, text
		return nil
	}
	t.Cleanup(func() { runRemoteSessionSend = origRemote })
	origLocal := quickMessageRunSend
	quickMessageRunSend = func([]string, string) error {
		t.Fatal("a remote prompt reached the local session send")
		return nil
	}
	t.Cleanup(func() { quickMessageRunSend = origLocal })

	_, cmd := h.updateInner(promptSubmitMsg{remoteName: "box", remoteSessionID: rs.ID, text: "follow up"})
	if cmd == nil {
		t.Fatal("remote prompt returned no delivery command")
	}
	out, ok := cmd().(promptDeliveryMsg)
	if !ok || out.err != nil {
		t.Fatalf("delivery msg = %#v", cmd())
	}
	if calls != 1 || gotRemote != "box" || gotText != "follow up" {
		t.Fatalf("remote send calls = %d, remote = %q, text = %q", calls, gotRemote, gotText)
	}
	if got := strings.Join(gotArgs, " "); got != "session send --no-wait --message-sha256=9b90887d1e2510b2cd18a645d0199bb0223bdd82d106bbe1f61373d444fb00b2 --message-file - -- r1" {
		t.Fatalf("remote send args = %q", got)
	}
	if local.Tool != "claude" {
		t.Fatal("test setup")
	}
}

func TestQuickMessageRemoteSubmitMissingAndStopped(t *testing.T) {
	h, _ := armHomeWithRunningClaudeSession(t, "claude")
	h.err = nil
	if _, cmd := h.updateInner(promptSubmitMsg{remoteName: "box", remoteSessionID: "missing", text: "hi"}); cmd != nil {
		t.Fatal("prompt for a missing remote session returned a command")
	}
	if h.err == nil || !strings.Contains(h.err.Error(), "no longer exists") {
		t.Fatalf("missing remote session error = %v", h.err)
	}

	rs := session.RemoteSessionInfo{ID: "r1", Title: "remote job", Tool: "claude", Status: string(session.StatusStopped)}
	h.remoteSessionsMu.Lock()
	h.remoteSessions = map[string][]session.RemoteSessionInfo{"box": {rs}}
	h.remoteSessionsMu.Unlock()
	h.err = nil
	if _, cmd := h.updateInner(promptSubmitMsg{remoteName: "box", remoteSessionID: rs.ID, text: "hi"}); cmd != nil {
		t.Fatal("prompt for a stopped remote session returned a command")
	}
	if h.err == nil || !strings.Contains(h.err.Error(), "not running") {
		t.Fatalf("stopped remote session error = %v", h.err)
	}
}

func TestQuickMessageRemoteQueueDecidedOnRemote(t *testing.T) {
	rs := &session.RemoteSessionInfo{ID: "r1", Title: "remote job", Tool: "remote-claude", Status: string(session.StatusRunning)}
	orig := runRemoteSessionSend
	t.Cleanup(func() { runRemoteSessionSend = orig })
	var gotArgs []string
	runRemoteSessionSend = func(_ string, args []string, _ string) error {
		gotArgs = args
		return nil
	}
	out := quickRemoteMessageCmd("box", rs, promptSubmitMsg{remoteName: "box", remoteSessionID: rs.ID, text: "hello", queue: true})().(promptDeliveryMsg)
	if out.err != nil {
		t.Fatalf("err = %v", out.err)
	}
	joined := strings.Join(gotArgs, " ")
	if !strings.Contains(joined, "session send --queue ") || strings.Contains(joined, "--defer-if-busy") || strings.Contains(joined, "--no-wait") {
		t.Fatalf("remote queue args = %q", joined)
	}
}

func TestQuickMessageRemoteInvalidIDFailsClosed(t *testing.T) {
	rs := &session.RemoteSessionInfo{ID: "bad id", Tool: "claude", Status: string(session.StatusRunning)}
	called := false
	orig := runRemoteSessionSend
	runRemoteSessionSend = func(string, []string, string) error {
		called = true
		return nil
	}
	t.Cleanup(func() { runRemoteSessionSend = orig })

	out := quickRemoteMessageCmd("box", rs, promptSubmitMsg{remoteName: "box", remoteSessionID: "bad id", text: "hi"})().(promptDeliveryMsg)
	if out.err == nil || !strings.Contains(out.err.Error(), "invalid remote session id") {
		t.Fatalf("err = %v", out.err)
	}
	if called {
		t.Fatal("an invalid remote session id reached the remote send")
	}
}

func TestQuickMessageRemoteErrorDetail(t *testing.T) {
	got := remoteSendErrorDetail("\x1b[31mError: session not running\x1b[0m\nsecond line\n", "")
	if got != "Error: session not running" {
		t.Fatalf("detail = %q", got)
	}
	if got := remoteSendErrorDetail("", "stdout fallback"); got != "stdout fallback" {
		t.Fatalf("stdout detail = %q", got)
	}
	if got := remoteSendErrorDetail("  \n\x1b[31m\x1b[0m", ""); got != "" {
		t.Fatalf("empty detail = %q", got)
	}
}

// TestQuickMessageSendDoesNotInterruptBusyClaude pins that `o` on a busy Claude
// session queues into its composer, as on main (#1410, #2652): no Escape (or any
// other key) is sent from the UI, and delivery goes through session send, which
// holds the per-session send lock and the draft guard.
func TestQuickMessageSendDoesNotInterruptBusyClaude(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "tmux-calls")
	t.Setenv("QUICK_MSG_TMUX_MARKER", marker)
	// A fake tmux that records every call and shows an empty Claude composer,
	// so a draft guard would pass and an Escape would be observable.
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$QUICK_MSG_TMUX_MARKER\"\nif [ \"$1\" = capture-pane ]; then printf '\\342\\235\\257 \\n'; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var gotArgs []string
	var gotText string
	calls := 0
	orig := quickMessageRunSend
	quickMessageRunSend = func(args []string, text string) error {
		calls++
		gotArgs, gotText = args, text
		return nil
	}
	t.Cleanup(func() { quickMessageRunSend = orig })

	_, inst := armHomeWithRunningClaudeSession(t, "claude")
	inst.SetStatusThreadSafe(session.StatusRunning)
	out := quickMessageCmd("work", inst, promptSubmitMsg{instanceID: inst.ID, text: "follow up"})().(promptDeliveryMsg)
	if out.err != nil {
		t.Fatalf("send failed: %v", out.err)
	}
	if calls != 1 || gotText != "follow up" {
		t.Fatalf("session send calls = %d, text = %q", calls, gotText)
	}
	if args := strings.Join(gotArgs, " "); !strings.Contains(args, "session send "+inst.ID+" --message-file - --no-wait") {
		t.Fatalf("send args = %q", args)
	}
	if data, err := os.ReadFile(marker); err == nil && strings.Contains(string(data), "Escape") {
		t.Fatalf("busy Claude send interrupted the turn; tmux calls:\n%s", data)
	}
}

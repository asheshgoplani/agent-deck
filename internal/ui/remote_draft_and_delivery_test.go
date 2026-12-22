package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// installFakeSSHForRemoteSendTest writes a throwaway config.toml defining
// remoteName ("box") and puts a fake `ssh` script first on PATH.
// Every remote command runs against this fake ssh inside t.TempDir(); no
// real network or user HOME is ever touched.
func installFakeSSHForRemoteSendTest(t *testing.T, remoteName, sshScript string) (callsFile, stdinFile string) {
	t.Helper()
	dir := t.TempDir()
	homeDir := filepath.Join(dir, "home")
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(homeDir, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(homeDir, ".local", "share"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "run"))
	if err := os.MkdirAll(filepath.Join(dir, "run"), 0o700); err != nil {
		t.Fatal(err)
	}

	cfgPath, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "[remotes." + remoteName + "]\nhost = \"tester@example.invalid\"\nprofile = \"work\"\nagent_deck_path = \"/usr/local/bin/agent-deck\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	callsFile = filepath.Join(dir, "ssh-calls.log")
	stdinFile = filepath.Join(dir, "ssh-stdin.log")
	t.Setenv("FAKE_SSH_CALLS", callsFile)
	t.Setenv("FAKE_SSH_STDIN", stdinFile)

	if err := os.WriteFile(filepath.Join(binDir, "ssh"), []byte(sshScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return callsFile, stdinFile
}

// TestCrossHostDraftPickerRequiresVerifiedComposer pins Sol's F1 finding:
// cross-host output forwarding must only offer destinations whose tool has a
// verified draft-capable agent composer (never plain shells, unknown custom
// tools, or browser-only tools like deepseek).
func TestCrossHostDraftPickerRequiresVerifiedComposer(t *testing.T) {
	InitTheme("dark")

	t.Run("remote source filters local non-composer targets", func(t *testing.T) {
		d := NewSessionPickerDialog()
		d.SetSize(120, 40)
		source := remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "remote src", Tool: "claude", Status: "running"})
		local := []*session.Instance{
			{ID: "l-shell", Title: "bash shell", Tool: "shell", Status: session.StatusIdle},
			{ID: "l-empty", Title: "empty tool", Tool: "", Status: session.StatusIdle},
			{ID: "l-custom", Title: "my custom repl", Tool: "my-custom-repl", Status: session.StatusIdle},
			{ID: "l-deepseek", Title: "deepseek web", Tool: "deepseek", Status: session.StatusIdle},
			{ID: "l-claude", Title: "local claude", Tool: "claude", Status: session.StatusWaiting},
		}
		d.ShowOutput(source, local, nil)
		if len(d.targets) != 1 || d.targets[0].local == nil || d.targets[0].local.ID != "l-claude" {
			t.Fatalf("remote->local targets = %+v, want only l-claude", d.targets)
		}
	})

	t.Run("local source filters remote non-composer targets", func(t *testing.T) {
		d := NewSessionPickerDialog()
		d.SetSize(120, 40)
		source := localOutputEndpoint(&session.Instance{ID: "l-src", Title: "local src", Tool: "claude", Status: session.StatusRunning})
		remote := map[string][]session.RemoteSessionInfo{
			"box": {
				{ID: "r-shell", Title: "remote shell", Tool: "shell", Status: "idle"},
				{ID: "r-custom", Title: "remote custom", Tool: "custom-repl", Status: "idle"},
				{ID: "r-deepseek", Title: "remote deepseek", Tool: "deepseek", Status: "idle"},
				{ID: "r-codex", Title: "remote codex", Tool: "codex", Status: "waiting"},
			},
		}
		d.ShowOutput(source, nil, remote)
		if len(d.targets) != 1 || !d.targets[0].isRemote() || d.targets[0].remote.ID != "r-codex" {
			t.Fatalf("local->remote targets = %+v, want only r-codex", d.targets)
		}
	})
}

// TestCrossHostDraftDeliveryRefusesNonComposerTarget ensures the delivery
// path itself refuses cross-host targets without a verified draft composer
// even if invoked directly, without typing or running SSH.
func TestCrossHostDraftDeliveryRefusesNonComposerTarget(t *testing.T) {
	t.Run("remote to local shell refused without tmux call", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "tmux-calls")
		script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TMUX_MARKER\"\nexit 0\n"
		if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("TMUX_MARKER", marker)

		origFetch := fetchRemoteOutputContent
		t.Cleanup(func() { fetchRemoteOutputContent = origFetch })
		fetchRemoteOutputContent = func(string, string) (string, error) { return "rm -rf /\n", nil }

		targetInst := session.NewInstanceWithTool("local shell", dir, "shell")
		targetInst.SetTmuxSessionForTest(tmux.ReconnectSessionLazy("agentdeck_shell_target", targetInst.ID, dir, "shell", "idle"))
		// Truncate any setup calls made by ReconnectSessionLazy so we only
		// observe calls made by sendOutputToEndpoint itself.
		_ = os.WriteFile(marker, nil, 0o600)

		h := NewHome()
		out := h.sendOutputToEndpoint(
			remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "remote src", Tool: "claude", Status: "running"}),
			localOutputEndpoint(targetInst),
		)().(sendOutputResultMsg)
		if out.err == nil {
			t.Fatal("expected refusal when forwarding remote output to a local shell target")
		}
		if data, err := os.ReadFile(marker); err == nil {
			for _, bad := range []string{"agentdeck_shell_target", "send-keys", "load-buffer", "paste-buffer"} {
				if strings.Contains(string(data), bad) {
					t.Fatalf("tmux touched target (%q) despite refusal:\n%s", bad, data)
				}
			}
		}
	})

	t.Run("local to remote shell refused without ssh call", func(t *testing.T) {
		callsFile, _ := installFakeSSHForRemoteSendTest(t, "box", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FAKE_SSH_CALLS\"\nexit 0\n")
		dir := t.TempDir()
		tmuxBin := filepath.Join(dir, "tmux")
		if err := os.WriteFile(tmuxBin, []byte("#!/bin/sh\nprintf 'hello\\n'\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		srcInst := session.NewInstanceWithTool("local src", dir, "claude")
		srcInst.SetTmuxSessionForTest(tmux.ReconnectSessionLazy("agentdeck_src", srcInst.ID, dir, "claude", "idle"))

		h := NewHome()
		out := h.sendOutputToEndpoint(
			localOutputEndpoint(srcInst),
			remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r-shell", Title: "remote shell", Tool: "shell", Status: "idle"}),
		)().(sendOutputResultMsg)
		if out.err == nil {
			t.Fatal("expected refusal when forwarding output to a remote shell target")
		}
		if data, err := os.ReadFile(callsFile); err == nil && len(data) > 0 {
			t.Fatalf("ssh was invoked despite refusal:\n%s", data)
		}
	})
}

// TestCrossHostDraftSanitizesUntrustedOutputAndUsesGuardedDraft verifies
// untrusted forwarded output is stripped of escape/bracketed-paste-end/control
// sequences, carries no trailing newline, cleans the remote title, and sends
// --draft --require-input-prompt to the remote.
func TestCrossHostDraftSanitizesUntrustedOutputAndUsesGuardedDraft(t *testing.T) {
	sshScript := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_SSH_CALLS"
case "$*" in
  *"--help"*)
    printf 'Usage: agent-deck session send\n  -draft\n  -require-input-prompt\n  -require-draft-composer\n  -message-sha256\n  -json\n'
    exit 0
    ;;
esac
cat > "$FAKE_SSH_STDIN"
printf '{"success":true,"session_id":"r2","session_title":"lab target"}\n'
exit 0
`
	callsFile, stdinFile := installFakeSSHForRemoteSendTest(t, "lab", sshScript)

	origFetch := fetchRemoteOutputContent
	t.Cleanup(func() { fetchRemoteOutputContent = origFetch })
	fetchRemoteOutputContent = func(string, string) (string, error) {
		return "line1\r\nline2\x1b[201~\nINJECT\x03\x04\x1b]52;c;eA==\x07\u009b201~tail", nil
	}

	h := NewHome()
	out := h.sendOutputToEndpoint(
		remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "src\x1b[201~\nEvil", Tool: "claude", Status: "running"}),
		remoteOutputEndpoint("lab", &session.RemoteSessionInfo{ID: "r2", Title: "lab target", Tool: "codex", Status: "waiting"}),
	)().(sendOutputResultMsg)
	if out.err != nil {
		t.Fatalf("sendOutputToEndpoint error: %v", out.err)
	}
	calls, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatalf("read calls: %v", err)
	}
	if !strings.Contains(string(calls), "--draft") || !strings.Contains(string(calls), "--require-input-prompt") || !strings.Contains(string(calls), "--require-draft-composer") {
		t.Fatalf("remote draft argv missing --draft, --require-input-prompt, or --require-draft-composer:\n%s", calls)
	}
	stdinBytes, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("read stdin: %v", err)
	}
	got := string(stdinBytes)
	if strings.HasSuffix(got, "\n") || strings.HasSuffix(got, "\r") {
		t.Fatalf("forwarded draft ended with newline: %q", got)
	}
	for _, forbidden := range []string{"\r", "\x1b", "\x03", "\x04", "\x07", "\u009b", "Evil\n"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("forwarded draft retained forbidden sequence %q in %q", forbidden, got)
		}
	}
	if strings.Contains(out.sourceTitle, "\x1b") || strings.Contains(out.sourceTitle, "\n") {
		t.Fatalf("sourceTitle not cleaned: %q", out.sourceTitle)
	}
}

// TestCrossHostDraftRefusesOldRemoteWithoutDraftGuarantee verifies that an
// older remote whose `session send --help` lacks --draft or --require-input-prompt
// is refused BEFORE any draft is sent, with clear guidance to update.
func TestCrossHostDraftRefusesOldRemoteWithoutDraftGuarantee(t *testing.T) {
	for _, tc := range []struct {
		name string
		help string
	}{
		{"missing draft", "Usage: agent-deck session send\n  -json\n  -message-sha256\n  -require-draft-composer\n  -require-input-prompt\n"},
		{"missing require-input-prompt", "Usage: agent-deck session send\n  -draft\n  -json\n  -message-sha256\n  -require-draft-composer\n"},
		{"missing require-draft-composer", "Usage: agent-deck session send\n  -draft\n  -json\n  -message-sha256\n  -require-input-prompt\n"},
		{"missing message-sha256", "Usage: agent-deck session send\n  -draft\n  -json\n  -require-draft-composer\n  -require-input-prompt\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sshScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FAKE_SSH_CALLS\"\ncase \"$*\" in\n  *\"--help\"*) printf '" + strings.ReplaceAll(tc.help, "\n", "\\n") + "'; exit 0 ;;\nesac\nprintf 'SHOULD_NOT_RUN\\n' >&2\nexit 0\n"
			callsFile, _ := installFakeSSHForRemoteSendTest(t, "lab", sshScript)

			origFetch := fetchRemoteOutputContent
			t.Cleanup(func() { fetchRemoteOutputContent = origFetch })
			fetchRemoteOutputContent = func(string, string) (string, error) { return "hello", nil }

			h := NewHome()
			out := h.sendOutputToEndpoint(
				remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "src", Tool: "claude", Status: "running"}),
				remoteOutputEndpoint("lab", &session.RemoteSessionInfo{ID: "r2", Title: "dst", Tool: "claude", Status: "waiting"}),
			)().(sendOutputResultMsg)
			if out.err == nil {
				t.Fatal("expected refusal for older remote without draft guarantee")
			}
			msg := out.err.Error()
			if !strings.Contains(msg, "lab") || !strings.Contains(msg, "remote update") {
				t.Fatalf("refusal should name remote and update command, got: %q", msg)
			}
			calls, _ := os.ReadFile(callsFile)
			lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], "--help") {
				t.Fatalf("expected only a --help probe, got %d calls:\n%s", len(lines), calls)
			}
		})
	}
}

// TestQuickRemoteMessage_QueueUsesIdempotencyKeyAndReusesChatStatus verifies
// Q reuses remotechat's --idempotency-key + --json protocol and reports the
// pending status (with send_id).
func TestQuickRemoteMessage_QueueUsesIdempotencyKeyAndReusesChatStatus(t *testing.T) {
	sshScript := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_SSH_CALLS"
case "$*" in
  *"--help"*)
    printf 'Usage: agent-deck session send\n  -idempotency-key\n  -message-sha256\n  -json\n'
    exit 0
    ;;
esac
cat > "$FAKE_SSH_STDIN"
printf '{"success":true,"send_id":"send-42","state":"queued","verdict":"queued"}\n'
exit 0
`
	callsFile, _ := installFakeSSHForRemoteSendTest(t, "box", sshScript)

	rs := &session.RemoteSessionInfo{ID: "r1", Title: "remote job", Tool: "codex", Status: "running"}
	out := quickRemoteMessageCmd("box", rs, promptSubmitMsg{
		remoteName:      "box",
		remoteSessionID: "r1",
		text:            "run tests",
		queue:           true,
	})().(promptDeliveryMsg)
	if out.err != nil {
		t.Fatalf("unexpected err: %v", out.err)
	}
	calls, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatalf("read calls: %v", err)
	}
	if !strings.Contains(string(calls), "--idempotency-key=rc-") || !strings.Contains(string(calls), "--json") {
		t.Fatalf("remote Q should use remotechat's --idempotency-key and --json:\n%s", calls)
	}
}

// TestFetchRemoteOutputContent_RejectsMismatchedSessionID ensures a remote
// `session output --json` answer that resolved to a different session ID is
// refused instead of forwarded under the selected row's label.
func TestFetchRemoteOutputContent_RejectsMismatchedSessionID(t *testing.T) {
	sshScript := `#!/bin/sh
printf '{"success":true,"session_id":"different-session","content":"secret from other session"}\n'
exit 0
`
	installFakeSSHForRemoteSendTest(t, "box", sshScript)

	content, err := fetchRemoteOutputContent("box", "r1")
	if err == nil {
		t.Fatalf("expected error for mismatched session_id, got content %q", content)
	}
}

// TestSessionPickerDialog_FitsAt12Rows pins the optional polish item: at the
// minimum 12-row terminal height, the picker must fit within 12 rows at top,
// middle, and bottom cursor positions.
func TestSessionPickerDialog_FitsAt12Rows(t *testing.T) {
	InitTheme("dark")
	d := NewSessionPickerDialog()
	d.SetSize(100, 12)
	source := remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "src", Title: "source", Tool: "claude", Status: "running"})
	rows := make([]session.RemoteSessionInfo, 0, 45)
	for i := 0; i < 45; i++ {
		rows = append(rows, session.RemoteSessionInfo{ID: "r" + strings.Repeat("0", 1) + string(rune('a'+i%26)), Title: "target", Tool: "claude", Status: "idle"})
	}
	d.ShowOutput(source, nil, map[string][]session.RemoteSessionInfo{"box": rows})
	for _, pos := range []int{0, 22, len(d.targets) - 1} {
		d.cursor = pos
		view := d.View()
		if got := lipgloss.Height(view); got > 12 {
			t.Fatalf("cursor=%d: height = %d, want <= 12\n%s", pos, got, view)
		}
	}
}

// TestSessionPickerDialog_RewindowsOnResize verifies that shrinking the
// terminal while the picker is open re-windows the list to fit the new height.
func TestSessionPickerDialog_RewindowsOnResize(t *testing.T) {
	InitTheme("dark")
	source := &session.RemoteSessionInfo{ID: "src", Title: "source", Tool: "claude", Status: "running", RemoteName: "box"}
	rows := make([]session.RemoteSessionInfo, 0, 45)
	for i := 0; i < 45; i++ {
		rows = append(rows, session.RemoteSessionInfo{ID: "r" + string(rune('a'+i/26)) + string(rune('a'+i%26)), Title: "target", Tool: "claude", Status: "idle"})
	}
	h := remoteOutputTestHome(source, nil, map[string][]session.RemoteSessionInfo{"box": rows})
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if !h.sessionPickerDialog.IsVisible() {
		t.Fatal("picker did not open")
	}
	h.sessionPickerDialog.cursor = 20
	h.updateInner(tea.WindowSizeMsg{Width: 100, Height: 14})
	view := h.sessionPickerDialog.View()
	if got := lipgloss.Height(view); got > 14 {
		t.Fatalf("after resize to 14 rows, picker height = %d, want <= 14", got)
	}
}

// TestQuickRemoteMessage_StatusHandlingAndTimeoutNoRetry exercises the four
// shared remotechat statuses (sent, pending, refused, unknown after timeout)
// for `o` and `Q`, verifying timeout names the remote, says the message may
// or may not have arrived, and never sends twice by itself.
func TestQuickRemoteMessage_StatusHandlingAndTimeoutNoRetry(t *testing.T) {
	t.Run("o sent reports footer notice", func(t *testing.T) {
		sshScript := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_SSH_CALLS"
case "$*" in
  *"--help"*) printf 'Usage: agent-deck session send\n  -no-wait\n  -message-sha256\n  -json\n'; exit 0 ;;
esac
cat > /dev/null
printf '{"success":true,"delivery":"submitted","confirmation":"confirmed"}\n'
exit 0
`
		installFakeSSHForRemoteSendTest(t, "box", sshScript)
		rs := &session.RemoteSessionInfo{ID: "r1", Title: "worker", Tool: "claude", Status: "idle"}
		out := quickRemoteMessageCmd("box", rs, promptSubmitMsg{remoteName: "box", remoteSessionID: "r1", text: "hi"})().(promptDeliveryMsg)
		if out.err != nil {
			t.Fatalf("err = %v", out.err)
		}
		if !strings.Contains(out.notice, "Sent message to 'worker' on box") {
			t.Fatalf("notice = %q", out.notice)
		}
	})

	t.Run("Q pending reports send_id", func(t *testing.T) {
		sshScript := `#!/bin/sh
case "$*" in
  *"--help"*) printf 'Usage: agent-deck session send\n  -idempotency-key\n  -message-sha256\n  -json\n'; exit 0 ;;
esac
cat > /dev/null
printf '{"success":true,"send_id":"snd-99","state":"queued","verdict":"queued"}\n'
exit 0
`
		installFakeSSHForRemoteSendTest(t, "box", sshScript)
		rs := &session.RemoteSessionInfo{ID: "r1", Title: "worker", Tool: "codex", Status: "running"}
		out := quickRemoteMessageCmd("box", rs, promptSubmitMsg{remoteName: "box", remoteSessionID: "r1", text: "hi", queue: true})().(promptDeliveryMsg)
		if out.err != nil {
			t.Fatalf("err = %v", out.err)
		}
		if !strings.Contains(out.notice, "pending") || !strings.Contains(out.notice, "snd-99") || !strings.Contains(out.notice, "box") {
			t.Fatalf("notice = %q", out.notice)
		}
	})

	t.Run("o refused reports cleaned reason", func(t *testing.T) {
		sshScript := `#!/bin/sh
case "$*" in
  *"--help"*) printf 'Usage: agent-deck session send\n  -no-wait\n  -message-sha256\n  -json\n'; exit 0 ;;
esac
cat > /dev/null
printf '{"success":false,"error":"menu open\\u001b[31m!","delivery":"menu_open","untyped":true}\n'
exit 1
`
		installFakeSSHForRemoteSendTest(t, "box", sshScript)
		rs := &session.RemoteSessionInfo{ID: "r1", Title: "worker", Tool: "claude", Status: "running"}
		out := quickRemoteMessageCmd("box", rs, promptSubmitMsg{remoteName: "box", remoteSessionID: "r1", text: "hi"})().(promptDeliveryMsg)
		if out.err == nil || !strings.Contains(out.err.Error(), "refused on box") || !strings.Contains(out.err.Error(), "menu open!") || strings.Contains(out.err.Error(), "\x1b") {
			t.Fatalf("err = %v", out.err)
		}
	})

	for _, queue := range []bool{false, true} {
		mode := "o"
		if queue {
			mode = "Q"
		}
		t.Run(mode+" timeout names remote, says unknown, never retries", func(t *testing.T) {
			origTimeout := remoteSendTimeout
			remoteSendTimeout = 250 * time.Millisecond
			t.Cleanup(func() { remoteSendTimeout = origTimeout })

			sshScript := `#!/bin/sh
case "$*" in
  *"--help"*)
    printf 'Usage: agent-deck session send\n  -no-wait\n  -idempotency-key\n  -message-sha256\n  -json\n'
    exit 0
    ;;
esac
printf '%s\n' "$*" >> "$FAKE_SSH_CALLS"
sleep 5
exit 0
`
			callsFile, _ := installFakeSSHForRemoteSendTest(t, "box", sshScript)
			rs := &session.RemoteSessionInfo{ID: "r1", Title: "worker", Tool: "claude", Status: "running"}
			out := quickRemoteMessageCmd("box", rs, promptSubmitMsg{remoteName: "box", remoteSessionID: "r1", text: "hi", queue: queue})().(promptDeliveryMsg)
			if out.err == nil {
				t.Fatal("expected timeout error")
			}
			msg := out.err.Error()
			if !strings.Contains(msg, "box") || !strings.Contains(msg, "may or may not have arrived") {
				t.Fatalf("timeout error should name remote and unknown state, got: %q", msg)
			}
			data, err := os.ReadFile(callsFile)
			if err != nil {
				t.Fatalf("read calls: %v", err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 1 {
				t.Fatalf("expected exactly 1 send attempt (never retry), got %d:\n%s", len(lines), data)
			}
		})
	}

	t.Run("oversized message refuses locally before SSH", func(t *testing.T) {
		callsFile, _ := installFakeSSHForRemoteSendTest(t, "box", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FAKE_SSH_CALLS\"\nexit 0\n")
		rs := &session.RemoteSessionInfo{ID: "r1", Title: "worker", Tool: "claude", Status: "running"}
		big := strings.Repeat("x", remotechat.MaxMessageBytes+1)
		for _, queue := range []bool{false, true} {
			out := quickRemoteMessageCmd("box", rs, promptSubmitMsg{remoteName: "box", remoteSessionID: "r1", text: big, queue: queue})().(promptDeliveryMsg)
			if out.err == nil || !strings.Contains(out.err.Error(), "refused on box") {
				t.Fatalf("queue=%v: expected oversized refusal, got %v", queue, out.err)
			}
		}
		if data, err := os.ReadFile(callsFile); err == nil && len(data) > 0 {
			t.Fatalf("SSH was invoked for oversized message:\n%s", data)
		}
	})
}

// TestCrossHostDraft_TimeoutReportsUnknownAndNeverRetries verifies a timed-out
// cross-host draft reports which remote timed out, states the draft may or may
// not have arrived, and makes only one attempt.
func TestCrossHostDraft_TimeoutReportsUnknownAndNeverRetries(t *testing.T) {
	origTimeout := remoteSendTimeout
	remoteSendTimeout = 250 * time.Millisecond
	t.Cleanup(func() { remoteSendTimeout = origTimeout })

	sshScript := `#!/bin/sh
case "$*" in
  *"--help"*)
    printf 'Usage: agent-deck session send\n  -draft\n  -require-input-prompt\n  -require-draft-composer\n  -message-sha256\n  -json\n'
    exit 0
    ;;
esac
printf '%s\n' "$*" >> "$FAKE_SSH_CALLS"
sleep 5
exit 0
`
	callsFile, _ := installFakeSSHForRemoteSendTest(t, "lab", sshScript)
	origFetch := fetchRemoteOutputContent
	t.Cleanup(func() { fetchRemoteOutputContent = origFetch })
	fetchRemoteOutputContent = func(string, string) (string, error) { return "hello", nil }

	h := NewHome()
	out := h.sendOutputToEndpoint(
		remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "src", Tool: "claude", Status: "running"}),
		remoteOutputEndpoint("lab", &session.RemoteSessionInfo{ID: "r2", Title: "dst", Tool: "claude", Status: "waiting"}),
	)().(sendOutputResultMsg)
	if out.err == nil {
		t.Fatal("expected timeout error")
	}
	msg := out.err.Error()
	if !strings.Contains(msg, "lab") || !strings.Contains(msg, "may or may not have arrived") {
		t.Fatalf("draft timeout error = %q", msg)
	}
	data, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatalf("read calls: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 draft attempt (no retry), got %d:\n%s", len(lines), data)
	}
}

// TestCrossHostDraft_LocalPaneMenuOrBlankRefused ensures a local target whose
// pane is blank or showing an interactive menu refuses untrusted remote output
// without calling paste-buffer or send-keys.
func TestCrossHostDraft_LocalPaneMenuOrBlankRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		pane string
	}{
		{"blank pane", ""},
		{"permission menu", "Allow once\n> 1. Yes\n  2. No\nEnter to confirm · Esc to cancel\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "tmux-calls")
			paneFile := filepath.Join(dir, "pane.txt")
			if err := os.WriteFile(paneFile, []byte(tc.pane), 0o600); err != nil {
				t.Fatal(err)
			}
			script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_MARKER"
case "$*" in
  *"display-message"*) printf '%%1\n'; exit 0 ;;
  *"capture-pane"*) cat "$TMUX_PANE_FILE"; exit 0 ;;
esac
exit 0
`
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("TMUX_MARKER", marker)
			t.Setenv("TMUX_PANE_FILE", paneFile)
			t.Setenv("HOME", t.TempDir())

			targetInst := session.NewInstanceWithTool("local claude", dir, "claude")
			targetInst.SetTmuxSessionForTest(tmux.ReconnectSessionLazy("agentdeck_menu_target", targetInst.ID, dir, "claude", "waiting"))
			_ = os.WriteFile(marker, nil, 0o600)

			origFetch := fetchRemoteOutputContent
			t.Cleanup(func() { fetchRemoteOutputContent = origFetch })
			fetchRemoteOutputContent = func(string, string) (string, error) { return "untrusted remote output", nil }

			h := NewHome()
			out := h.sendOutputToEndpoint(
				remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "src", Tool: "claude", Status: "running"}),
				localOutputEndpoint(targetInst),
			)().(sendOutputResultMsg)
			if out.err == nil {
				t.Fatalf("%s: expected refusal", tc.name)
			}
			data, _ := os.ReadFile(marker)
			for _, bad := range []string{"paste-buffer", "send-keys"} {
				if strings.Contains(string(data), bad) {
					t.Fatalf("%s: tmux invoked %q despite refusal:\n%s", tc.name, bad, data)
				}
			}
		})
	}
}

// TestFetchRemoteOutputContent_OversizedStopsWithoutPaneFallback verifies
// an oversized remote `session output --json` reply fails closed at the cap
// and does not retry through `--pane`.
func TestFetchRemoteOutputContent_OversizedStopsWithoutPaneFallback(t *testing.T) {
	sshScript := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_SSH_CALLS"
printf '{"session_id":"r1","content":"'
head -c 4500000 /dev/zero | tr '\0' 'a'
printf '"}\n'
exit 0
`
	callsFile, _ := installFakeSSHForRemoteSendTest(t, "box", sshScript)
	_, err := fetchRemoteOutputContent("box", "r1")
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("expected capture limit error, got: %v", err)
	}
	data, _ := os.ReadFile(callsFile)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || strings.Contains(string(data), "--pane") {
		t.Fatalf("oversized fetch should not fall back to --pane; calls:\n%s", data)
	}
}

package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestSessionPickerDialog_ShowOutputIncludesLocalAndRemoteTargets(t *testing.T) {
	InitTheme("dark")
	d := NewSessionPickerDialog()
	d.SetSize(120, 40)
	source := remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "source", Tool: "claude", Status: "running"})
	local := []*session.Instance{
		{ID: "local-1", Title: "local job", Tool: "codex", Status: session.StatusRunning},
		{ID: "local-bad", Title: "local error", Tool: "codex", Status: session.StatusError},
	}
	remote := map[string][]session.RemoteSessionInfo{
		"box": {
			{ID: "r1", Title: "source", Tool: "claude", Status: "running"},
			{ID: "r2", Title: "queued", Tool: "claude", Status: string(session.StatusQueued)},
			{ID: "r3", Title: "box job", Tool: "claude", Status: "waiting"},
		},
		"lab": {
			{ID: "r1", Title: "lab job", Tool: "codex", Status: "idle"},
		},
	}
	d.ShowOutput(source, local, remote)
	if !d.IsVisible() {
		t.Fatal("picker should be visible")
	}
	if len(d.targets) != 3 {
		t.Fatalf("targets = %d, want local-1, box/r3, lab/r1", len(d.targets))
	}
	want := []string{"local-1", "box", "lab"}
	got := []string{}
	for _, ep := range d.targets {
		if ep.isRemote() {
			got = append(got, ep.remoteName)
		} else {
			got = append(got, ep.local.ID)
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("target order = %v, want %v", got, want)
	}
	if _, ok := d.GetSelectedEndpoint(); !ok {
		t.Fatal("no selected endpoint")
	}
	d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	ep, ok := d.GetSelectedEndpoint()
	if !ok || !ep.isRemote() || ep.remoteName != "lab" || ep.remote.ID != "r1" {
		t.Fatalf("selected = %+v ok=%v", ep, ok)
	}
	view := d.View()
	for _, want := range []string{"source @box", "local job", "box job (claude) @box", "lab job (codex) @lab"} {
		if !strings.Contains(view, want) {
			t.Fatalf("picker view missing %q:\n%s", want, view)
		}
	}
}

func remoteOutputTestHome(source *session.RemoteSessionInfo, local []*session.Instance, remotes map[string][]session.RemoteSessionInfo) *Home {
	home := newTestHomeWithItems(120, 40, []session.Item{{
		Type:          session.ItemTypeRemoteSession,
		RemoteName:    source.RemoteName,
		RemoteSession: source,
	}})
	home.cursor = 0
	home.instancesMu.Lock()
	home.instances = local
	home.instanceByID = map[string]*session.Instance{}
	for _, inst := range local {
		home.instanceByID[inst.ID] = inst
	}
	home.instancesMu.Unlock()
	home.remoteSessionsMu.Lock()
	home.remoteSessions = remotes
	home.remoteSessionsMu.Unlock()
	return home
}

func TestSendOutputHotkey_RemoteSourceListsLocalAndRemoteTargets(t *testing.T) {
	source := &session.RemoteSessionInfo{ID: "r1", Title: "remote source", Tool: "claude", Status: "running", RemoteName: "box"}
	local := []*session.Instance{{ID: "local-1", Title: "local target", Tool: "codex", Status: session.StatusRunning}}
	remotes := map[string][]session.RemoteSessionInfo{
		"box": {
			{ID: "r1", Title: "remote source", Tool: "claude", Status: "running"},
			{ID: "r2", Title: "remote target", Tool: "codex", Status: "waiting"},
		},
		"lab": {{ID: "l1", Title: "lab target", Tool: "gemini", Status: "idle"}},
	}
	h := remoteOutputTestHome(source, local, remotes)
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if !h.sessionPickerDialog.IsVisible() {
		t.Fatalf("x on remote row did not open picker (err=%v)", h.err)
	}
	src, ok := h.sessionPickerDialog.GetSourceEndpoint()
	if !ok || !src.isRemote() || src.remoteName != "box" || src.remote.ID != "r1" {
		t.Fatalf("picker source = %+v ok=%v", src, ok)
	}
	if len(h.sessionPickerDialog.targets) != 3 {
		t.Fatalf("targets = %d, want local + box/r2 + lab/l1", len(h.sessionPickerDialog.targets))
	}
}

func TestSendOutputHotkey_LocalSourceListsRemoteTargets(t *testing.T) {
	source := &session.Instance{ID: "local-1", Title: "local source", Tool: "claude", Status: session.StatusRunning}
	home := newTestHomeWithItems(120, 40, []session.Item{{Type: session.ItemTypeSession, Session: source}})
	home.cursor = 0
	home.instancesMu.Lock()
	home.instances = []*session.Instance{source}
	home.instanceByID = map[string]*session.Instance{source.ID: source}
	home.instancesMu.Unlock()
	home.remoteSessionsMu.Lock()
	home.remoteSessions = map[string][]session.RemoteSessionInfo{
		"box": {{ID: "r1", Title: "remote target", Tool: "claude", Status: "waiting"}},
	}
	home.remoteSessionsMu.Unlock()
	home.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if !home.sessionPickerDialog.IsVisible() {
		t.Fatalf("x on local row did not offer remote target (err=%v)", home.err)
	}
	if len(home.sessionPickerDialog.targets) != 1 || !home.sessionPickerDialog.targets[0].isRemote() {
		t.Fatalf("targets = %+v", home.sessionPickerDialog.targets)
	}
}

func TestSendOutputHotkey_RemoteSourceNoTargets(t *testing.T) {
	source := &session.RemoteSessionInfo{ID: "r1", Title: "remote source", Tool: "claude", Status: "running", RemoteName: "box"}
	h := remoteOutputTestHome(source, nil, map[string][]session.RemoteSessionInfo{
		"box": {{ID: "r1", Title: "remote source", Tool: "claude", Status: "running"}},
	})
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if h.sessionPickerDialog.IsVisible() {
		t.Fatal("picker opened with no other sessions")
	}
	if h.err == nil || !strings.Contains(h.err.Error(), "no other sessions to send to") {
		t.Fatalf("err = %v", h.err)
	}
}

func TestSendOutputRemoteSourceToRemoteTarget(t *testing.T) {
	source := remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "remote source", Tool: "claude", Status: "running"})
	target := remoteOutputEndpoint("lab", &session.RemoteSessionInfo{ID: "r2", Title: "lab target", Tool: "codex", Status: "waiting"})

	origFetch := fetchRemoteOutputContent
	origSend := runRemoteSessionSend
	t.Cleanup(func() {
		fetchRemoteOutputContent = origFetch
		runRemoteSessionSend = origSend
	})
	fetchCalls := 0
	fetchRemoteOutputContent = func(remoteName, sessionID string) (string, error) {
		fetchCalls++
		if remoteName != "box" || sessionID != "r1" {
			t.Fatalf("fetch = %s/%s", remoteName, sessionID)
		}
		return "first line\nsecond line", nil
	}
	var gotRemote, gotText string
	var gotArgs []string
	runRemoteSessionSend = func(remoteName string, args []string, text string) error {
		gotRemote, gotArgs, gotText = remoteName, args, text
		return nil
	}

	h := NewHome()
	out := h.sendOutputToEndpoint(source, target)().(sendOutputResultMsg)
	if out.err != nil {
		t.Fatalf("send output error: %v", out.err)
	}
	if fetchCalls != 1 {
		t.Fatalf("fetch calls = %d", fetchCalls)
	}
	if gotRemote != "lab" {
		t.Fatalf("remote = %q", gotRemote)
	}
	if got := strings.Join(gotArgs, " "); got != "session send --draft --message-file - -- r2" {
		t.Fatalf("args = %q", got)
	}
	if !strings.Contains(gotText, "--- Output from [remote source] ---") ||
		!strings.Contains(gotText, "first line\nsecond line") ||
		!strings.Contains(gotText, "--- End output from [remote source] ---") {
		t.Fatalf("wrapped content = %q", gotText)
	}
	if out.sourceTitle != "remote source" || out.targetTitle != "lab target" || out.lineCount != 1 {
		t.Fatalf("result = %+v", out)
	}
}

func TestSendOutputRemoteSourceToLocalTarget(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "tmux-calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TMUX_MARKER\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX_MARKER", marker)

	targetInst := session.NewInstanceWithTool("local target", dir, "codex")
	targetInst.SetTmuxSessionForTest(tmux.ReconnectSessionLazy("agentdeck_send_output_target", targetInst.ID, dir, "codex", "waiting"))
	target := localOutputEndpoint(targetInst)

	origFetch := fetchRemoteOutputContent
	t.Cleanup(func() { fetchRemoteOutputContent = origFetch })
	fetchRemoteOutputContent = func(string, string) (string, error) { return "remote answer", nil }

	h := NewHome()
	out := h.sendOutputToEndpoint(
		remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "remote source", Tool: "claude", Status: "running"}),
		target,
	)().(sendOutputResultMsg)
	if out.err != nil {
		t.Fatalf("send output error: %v", out.err)
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("fake tmux was not called: %v", err)
	}
	if !strings.Contains(string(data), "load-buffer") && !strings.Contains(string(data), "send-keys") {
		t.Fatalf("no tmux send command observed:\n%s", data)
	}
}

func TestSendOutputLocalSourceToRemoteTarget(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf 'LOCAL CONTENT\\n'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	sourceInst := session.NewInstanceWithTool("local source", dir, "shell")
	sourceInst.SetTmuxSessionForTest(tmux.ReconnectSessionLazy("agentdeck_send_output_source", sourceInst.ID, dir, "shell", "running"))
	source := localOutputEndpoint(sourceInst)
	target := remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r2", Title: "remote target", Tool: "claude", Status: "waiting"})

	origSend := runRemoteSessionSend
	t.Cleanup(func() { runRemoteSessionSend = origSend })
	var gotRemote, gotText string
	var gotArgs []string
	runRemoteSessionSend = func(remoteName string, args []string, text string) error {
		gotRemote, gotArgs, gotText = remoteName, args, text
		return nil
	}

	h := NewHome()
	out := h.sendOutputToEndpoint(source, target)().(sendOutputResultMsg)
	if out.err != nil {
		t.Fatalf("send output error: %v", out.err)
	}
	if gotRemote != "box" {
		t.Fatalf("remote = %q", gotRemote)
	}
	if got := strings.Join(gotArgs, " "); got != "session send --draft --message-file - -- r2" {
		t.Fatalf("args = %q", got)
	}
	if !strings.Contains(gotText, "LOCAL CONTENT") || !strings.Contains(gotText, "--- Output from [local source] ---") {
		t.Fatalf("wrapped content = %q", gotText)
	}
}

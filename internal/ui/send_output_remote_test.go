package ui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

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
			{ID: "r4", Title: "archived job", Tool: "claude", Status: "running", Archived: true},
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
	if strings.Contains(view, "archived job") {
		t.Fatalf("picker offered an archived remote session:\n%s", view)
	}
}

func TestSessionPickerDialog_ShowOutputWindowsTargets(t *testing.T) {
	InitTheme("dark")
	d := NewSessionPickerDialog()
	d.SetSize(100, 24)
	source := remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "src", Title: "source", Tool: "claude", Status: "running"})
	rows := make([]session.RemoteSessionInfo, 0, 45)
	for i := 0; i < 45; i++ {
		rows = append(rows, session.RemoteSessionInfo{ID: fmt.Sprintf("r%02d", i), Title: fmt.Sprintf("target-%02d", i), Tool: "claude", Status: "idle"})
	}
	d.ShowOutput(source, nil, map[string][]session.RemoteSessionInfo{"box": rows})
	checkView := func(label string) string {
		t.Helper()
		view := d.View()
		if got := lipgloss.Height(view); got > 24 {
			t.Fatalf("%s: dialog height = %d, want <= 24", label, got)
		}
		for _, keep := range []string{`Source: "source @box"`, "Enter send | Esc cancel | j/k navigate"} {
			if !strings.Contains(view, keep) {
				t.Fatalf("%s: view missing %q:\n%s", label, keep, view)
			}
		}
		return view
	}
	view := checkView("top")
	if !strings.Contains(view, "> ") || !strings.Contains(view, "target-00") || !strings.Contains(view, "↓") {
		t.Fatalf("top window should show target-00 and a below marker:\n%s", view)
	}
	d.cursor = 30
	view = checkView("middle")
	if !strings.Contains(view, "target-30") || !strings.Contains(view, "↑") || !strings.Contains(view, "↓") {
		t.Fatalf("middle window should show target-30 with both markers:\n%s", view)
	}
	d.cursor = len(d.targets) - 1
	view = checkView("bottom")
	if !strings.Contains(view, "target-44") || !strings.Contains(view, "↑") || strings.Contains(view, "↓") {
		t.Fatalf("bottom window should show target-44 without a below marker:\n%s", view)
	}
}

func TestBoundedRemoteError(t *testing.T) {
	err := errors.New("first remote line " + strings.Repeat("x", 500) + "\nsecond line")
	got := boundedRemoteError("fetching output", "box", err).Error()
	if strings.Contains(got, "\n") {
		t.Fatalf("bounded error kept multiple lines: %q", got)
	}
	if !strings.HasPrefix(got, "fetching output from box: first remote line") {
		t.Fatalf("bounded error = %q", got)
	}
	if !strings.Contains(got, "…") || len([]rune(got)) > 300 {
		t.Fatalf("bounded error was not truncated: %q", got)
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
	origDraft := sendRemoteDraft
	t.Cleanup(func() {
		fetchRemoteOutputContent = origFetch
		sendRemoteDraft = origDraft
	})
	fetchCalls := 0
	fetchRemoteOutputContent = func(remoteName, sessionID string) (string, error) {
		fetchCalls++
		if remoteName != "box" || sessionID != "r1" {
			t.Fatalf("fetch = %s/%s", remoteName, sessionID)
		}
		return "first line\nsecond line", nil
	}
	var gotRemote, gotID, gotTitle, gotText string
	sendRemoteDraft = func(remoteName, sessionID, targetTitle, text string) error {
		gotRemote, gotID, gotTitle, gotText = remoteName, sessionID, targetTitle, text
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
	if gotRemote != "lab" || gotID != "r2" || gotTitle != "lab target" {
		t.Fatalf("draft target = %q/%q/%q", gotRemote, gotID, gotTitle)
	}
	if !strings.Contains(gotText, "--- Output from [remote source] ---") ||
		!strings.Contains(gotText, "first line\nsecond line") ||
		!strings.Contains(gotText, "--- End output from [remote source] ---") ||
		strings.HasSuffix(gotText, "\n") {
		t.Fatalf("wrapped content = %q", gotText)
	}
	if out.sourceTitle != "remote source" || out.targetTitle != "lab target" || out.lineCount != 1 {
		t.Fatalf("result = %+v", out)
	}
}

func TestSendOutputRemoteSourceToLocalTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix tmux test")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	dir := t.TempDir()
	baseBin := buildFakeDraftAgent(t)
	codexBin := filepath.Join(dir, "codex")
	if err := os.Symlink(baseBin, codexBin); err != nil {
		t.Fatal(err)
	}
	frameFile := filepath.Join(dir, "frame.txt")
	if err := os.WriteFile(frameFile, []byte("› \n  gpt-5 · /work · Context 100% left\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	capFile := filepath.Join(dir, "capture.bin")
	socket := fmt.Sprintf("send-out-local-%d", os.Getpid())
	sessName := "agentdeck_send_output_target"
	if out, err := exec.Command("tmux", "-L", socket, "-f", "/dev/null",
		"new-session", "-d", "-s", sessName, "-x", "120", "-y", "30",
		"-e", "FAKE_AGENT_FRAME="+frameFile,
		"-e", "FAKE_AGENT_CAPTURE="+capFile,
		codexBin).CombinedOutput(); err != nil {
		t.Fatalf("start tmux: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		capOut, err := exec.Command("tmux", "-L", socket, "capture-pane", "-p", "-t", sessName).Output()
		if err == nil && strings.Contains(string(capOut), "gpt-5") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)

	t.Setenv("HOME", t.TempDir())
	targetInst := session.NewInstanceWithTool("local target", dir, "codex")
	targetInst.SetTmuxSessionForTest(&tmux.Session{Name: sessName, SocketName: socket})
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

	var data []byte
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, _ = os.ReadFile(capFile)
		if strings.Contains(string(data), "remote answer") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	got := string(data)
	if !strings.Contains(got, "\x1b[200~") || !strings.Contains(got, "\x1b[201~") {
		t.Fatalf("expected bracketed-paste framing, got: %q", got)
	}
	if !strings.Contains(got, "remote answer") {
		t.Fatalf("missing remote answer in captured draft: %q", got)
	}
	if strings.HasSuffix(got, "\r") || strings.HasSuffix(got, "\n") {
		t.Fatalf("draft delivery pressed Enter: %q", got)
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

	origDraft := sendRemoteDraft
	t.Cleanup(func() { sendRemoteDraft = origDraft })
	var gotRemote, gotID, gotText string
	sendRemoteDraft = func(remoteName, sessionID, _ string, text string) error {
		gotRemote, gotID, gotText = remoteName, sessionID, text
		return nil
	}

	h := NewHome()
	out := h.sendOutputToEndpoint(source, target)().(sendOutputResultMsg)
	if out.err != nil {
		t.Fatalf("send output error: %v", out.err)
	}
	if gotRemote != "box" || gotID != "r2" {
		t.Fatalf("remote = %q/%q", gotRemote, gotID)
	}
	if !strings.Contains(gotText, "LOCAL CONTENT") || !strings.Contains(gotText, "--- Output from [local source] ---") || strings.HasSuffix(gotText, "\n") {
		t.Fatalf("wrapped content = %q", gotText)
	}
}

func TestRemoteOutputFooterDistinguishesHeaderAndSession(t *testing.T) {
	InitTheme("dark")
	for _, width := range []int{80, 120, 200} {
		h := newTestHomeWithItems(width, 24, []session.Item{
			{Type: session.ItemTypeRemoteGroup, RemoteName: "lab"},
			{Type: session.ItemTypeRemoteSession, RemoteName: "lab", RemoteSession: &session.RemoteSessionInfo{ID: "r1", Status: "running"}},
		})
		t.Cleanup(h.cancel)
		header := stripAnsi(h.renderHelpBar())
		if !strings.Contains(header, "Toggle") || !strings.Contains(header, "Retry") {
			t.Errorf("%d: remote header should offer Toggle and Retry: %s", width, header)
		}
		for _, action := range []string{"Attach", "Restart", "Msg", "Queue", "Send"} {
			if strings.Contains(header, action) {
				t.Errorf("%d: remote header offers session action %s: %s", width, action, header)
				break
			}
		}
		h.cursor = 1
		row := stripAnsi(h.renderHelpBar())
		if !strings.Contains(row, "Msg") || (width == 200 && !strings.Contains(row, "Send")) {
			t.Errorf("%d: missing remote session shortcuts: %s", width, row)
		}
	}
}

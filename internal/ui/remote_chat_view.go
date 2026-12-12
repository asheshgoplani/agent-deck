package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// RemoteChatView is Chat mode for a remote session (#3404 stage 4): the
// remote conversation from the local cache merged with this machine's
// outbox, a status line from the sync engine, and a composer. The view
// itself never calls the remote: typing only edits the textarea, the draft
// is saved to the local store (debounced, and on close), and Enter writes a
// local intent and kicks the engine, which owns every remote call.
//
// Home owns the engine and the store (home_remote_chat.go); the view only
// holds them while it is open.
type RemoteChatView struct {
	visible bool
	width   int
	height  int

	remoteName string
	sessionID  string
	title      string // remote-derived; cleaned before it is drawn
	store      *remotechat.Store
	engine     *remotechat.Engine

	// unsupported, when set, replaces the composer with an explanation and
	// "press Enter to open Terminal" (an unsupported harness, a remote
	// that could not be resolved). An engine reporting an old remote
	// (Status.Unsupported) does the same.
	unsupported string

	input     textarea.Model
	listMode  bool   // Tab: keys act on the selected message, not the composer
	editingID string // the local-unsent intent the composer is editing
	keptDraft string // the composer text put aside while editing
	// restoreDraft is the draft put aside by an edit that lost the race
	// with the engine: it comes back once the corrected text is sent.
	restoreDraft string

	messages []remotechat.Message
	// blocks caches each message's drawn lines (head first, without the
	// selection pointer) at blockWidth; reload and a width change clear it.
	blocks     [][]string
	blockWidth int
	status     remotechat.Status
	loadErr    string
	notice     string
	sel        int // index into messages; only messages with an intent are selected

	draftDirty bool
	lastEdit   time.Time

	// closed is set when a key closed the view; Home takes it once to
	// release the engine (TakeClosed).
	closed bool
	// openTerminal is set when Enter on the explanation asked for Terminal.
	openTerminal bool

	tickGen  int
	closeKey string
	now      func() time.Time
}

// remoteChatRefresh paces the check for engine changes while the view is
// open. The check is a channel poll; the store is re-read only after the
// engine said something changed.
const remoteChatRefresh = 250 * time.Millisecond

// remoteChatDraftDelay is how long typing must pause before the draft is
// written to the local store.
const remoteChatDraftDelay = time.Second

// remoteChatRenders counts messages drawn from scratch (tests).
var remoteChatRenders int

// remoteChatMaxBodyLines bounds the lines one message shows.
const remoteChatMaxBodyLines = 12

// remoteChatTickMsg asks the open view to look for engine changes.
type remoteChatTickMsg struct{ gen int }

// NewRemoteChatView builds a hidden view.
func NewRemoteChatView() *RemoteChatView {
	ta := newTextarea()
	ta.Placeholder = "Message the remote session…"
	ta.CharLimit = 0
	ta.ShowLineNumbers = false
	ta.Prompt = ""
	ta.SetWidth(60)
	ta.SetHeight(3)
	return &RemoteChatView{input: ta, now: time.Now}
}

// Show opens the view on a chat. store and engine are nil when the chat
// cannot run (unsupported says why); the view then only explains and
// offers Terminal.
func (v *RemoteChatView) Show(remoteName, sessionID, title string, store *remotechat.Store, engine *remotechat.Engine, unsupported string) tea.Cmd {
	if v == nil {
		return nil
	}
	v.visible, v.closed, v.openTerminal = true, false, false
	v.remoteName, v.sessionID, v.title = remoteName, sessionID, title
	v.store, v.engine, v.unsupported = store, engine, unsupported
	// One view serves every chat: nothing of the previous chat's edit
	// state may carry over.
	v.listMode, v.editingID, v.keptDraft, v.restoreDraft = false, "", "", ""
	v.messages, v.status, v.loadErr, v.notice = nil, remotechat.Status{}, "", ""
	v.draftDirty = false
	v.input.SetValue("")
	if store != nil {
		if d, err := store.Draft(); err == nil {
			v.input.SetValue(d)
		} else {
			v.notice = "Could not read the draft: " + err.Error()
		}
	}
	v.reload()
	v.sel = len(v.messages) - 1
	v.input.Focus()
	v.tickGen++
	return v.tick()
}

func (v *RemoteChatView) tick() tea.Cmd {
	gen := v.tickGen
	return tea.Tick(remoteChatRefresh, func(time.Time) tea.Msg { return remoteChatTickMsg{gen: gen} })
}

// IsVisible reports whether the view is open. Nil-safe.
func (v *RemoteChatView) IsVisible() bool { return v != nil && v.visible }

// SetSize updates the layout and the composer width.
func (v *RemoteChatView) SetSize(width, height int) {
	if v == nil {
		return
	}
	v.width, v.height = width, height
	v.input.SetWidth(max(v.innerWidth(), 10))
}

// SetCloseKey sets the key that opened the view; outside the composer it
// closes it too.
func (v *RemoteChatView) SetCloseKey(key string) {
	if v != nil {
		v.closeKey = key
	}
}

// Key is the chat the view shows (zero when it shows only an explanation).
func (v *RemoteChatView) Key() remotechat.Key {
	if v == nil || v.store == nil {
		return remotechat.Key{}
	}
	return v.store.Key()
}

// TakeClosed reports, once, that a key closed the view, and whether the
// user asked for Terminal instead.
func (v *RemoteChatView) TakeClosed() (closed, openTerminal bool) {
	if v == nil || !v.closed {
		return false, false
	}
	closed, openTerminal = v.closed, v.openTerminal
	v.closed, v.openTerminal = false, false
	return closed, openTerminal
}

// Hide closes the view, saving the composer as the draft, and marks it
// closed so Home releases the engine (TakeClosed).
func (v *RemoteChatView) Hide() {
	if v == nil || !v.visible {
		return
	}
	v.saveDraft()
	// The draft file now holds this chat's text; the next chat starts clean.
	v.editingID, v.keptDraft, v.restoreDraft = "", "", ""
	v.visible = false
	v.closed = true
	v.input.Blur()
	v.tickGen++ // stop the tick chain
	v.store, v.engine = nil, nil
}

// saveDraft writes the composer to the local store when it changed. While
// editing an intent the composer holds that intent's text, so the draft
// put aside is what is saved.
func (v *RemoteChatView) saveDraft() {
	if v.store == nil || !v.draftDirty {
		return
	}
	if err := v.store.SaveDraft(v.draftText()); err != nil {
		uiLog.Warn("remote_chat_draft_save_failed", slog.String("error", err.Error()))
		v.notice = "Draft not saved: " + err.Error()
		return
	}
	v.draftDirty = false
}

// draftText is what the draft file holds: the composer, or the draft put
// aside while editing; a correction waiting to be sent goes first, then
// the draft that comes back after it.
func (v *RemoteChatView) draftText() string {
	if v.editingID != "" {
		if v.restoreDraft != "" {
			return strings.TrimRight(v.keptDraft, "\n") + "\n\n" + v.restoreDraft
		}
		return v.keptDraft
	}
	if v.restoreDraft != "" {
		return strings.TrimRight(v.input.Value(), "\n") + "\n\n" + v.restoreDraft
	}
	return v.input.Value()
}

// HandleTick re-reads the chat when the engine signalled a change, saves
// a draft that has rested, and schedules the next tick while open.
func (v *RemoteChatView) HandleTick(msg remoteChatTickMsg) tea.Cmd {
	if v == nil || !v.visible || msg.gen != v.tickGen {
		return nil
	}
	if v.engine != nil {
		select {
		case <-v.engine.Changed():
			v.reload()
		default:
			// The status (last sync, offline) can change without a
			// coalesced signal still pending; it is a mutex read.
			v.status = v.engine.Status()
		}
	}
	if v.draftDirty && v.now().Sub(v.lastEdit) >= remoteChatDraftDelay {
		v.saveDraft()
	}
	return v.tick()
}

// reload reads the cache and the outbox (local files only) and merges them.
func (v *RemoteChatView) reload() {
	if v.engine != nil {
		v.status = v.engine.Status()
	}
	if v.store == nil {
		v.messages = nil
		return
	}
	keep := ""
	if m := v.selected(); m != nil && m.Intent != nil {
		keep = m.Intent.ID
	}
	atEnd := v.sel >= len(v.messages)-1
	rows, _, updated, err := v.store.Cache()
	if err != nil {
		v.loadErr = err.Error()
		return
	}
	intents, err := v.store.List()
	if err != nil {
		v.loadErr = err.Error()
		return
	}
	v.loadErr = ""
	v.messages = remotechat.Merge(rows, intents, updated)
	v.blocks = make([][]string, len(v.messages))
	switch {
	case keep != "":
		for i := range v.messages {
			if in := v.messages[i].Intent; in != nil && in.ID == keep {
				v.sel = i
			}
		}
	case atEnd:
		v.sel = len(v.messages) - 1
	}
	if v.sel >= len(v.messages) {
		v.sel = len(v.messages) - 1
	}
}

func (v *RemoteChatView) selected() *remotechat.Message {
	if v == nil || v.sel < 0 || v.sel >= len(v.messages) {
		return nil
	}
	return &v.messages[v.sel]
}

// showsExplanation reports whether the composer is replaced by the
// "open Terminal" explanation.
func (v *RemoteChatView) showsExplanation() bool {
	return v.unsupported != ""
}

// oldRemote reports an engine that found the remote too old for Chat. The
// composer and the list stay: what is written waits in the outbox, where
// it can still be edited or cancelled, and goes once the remote is
// updated. Enter on an empty composer opens Terminal.
func (v *RemoteChatView) oldRemote() bool {
	return v.unsupported == "" && v.status.Unsupported
}

// Update handles a key while the view is open.
func (v *RemoteChatView) Update(msg tea.Msg) (*RemoteChatView, tea.Cmd) {
	if v == nil || !v.visible {
		return v, nil
	}
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return v, nil
	}
	k := key.String()
	if v.showsExplanation() {
		switch k {
		case "enter":
			v.Hide()
			v.openTerminal = true
		case "esc", "q":
			v.Hide()
		default:
			if v.closeKey != "" && k == v.closeKey {
				v.Hide()
			}
		}
		return v, nil
	}
	if v.listMode {
		return v, v.updateList(k)
	}
	return v, v.updateComposer(key)
}

// updateComposer is a key in the composer: Enter sends (or saves an
// edit), Ctrl+J a newline, Tab the message list, Esc closes (or ends an
// edit). Every other key only edits the textarea.
func (v *RemoteChatView) updateComposer(key tea.KeyMsg) tea.Cmd {
	if v.closeKey != "" && key.String() == v.closeKey && (key.Type != tea.KeyRunes || key.Alt) {
		// Before the textarea, which binds some alt keys itself; a
		// printable close key is text here.
		v.Hide()
		return nil
	}
	switch key.String() {
	case "esc":
		if v.editingID != "" {
			v.endEdit()
			v.notice = "Edit cancelled"
			return nil
		}
		v.Hide()
		return nil
	case "tab":
		v.listMode = true
		v.input.Blur()
		v.selectLastIntent()
		return nil
	case "ctrl+j", "shift+enter", "alt+enter":
		v.input.InsertString("\n")
		v.markEdited()
		return nil
	case "enter":
		if v.oldRemote() && v.editingID == "" && strings.TrimSpace(v.input.Value()) == "" {
			v.Hide()
			v.openTerminal = true
			return nil
		}
		v.submit()
		return nil
	}
	before := v.input.Value()
	var cmd tea.Cmd
	v.input, cmd = v.input.Update(key)
	if v.input.Value() != before {
		v.markEdited()
	}
	return cmd
}

func (v *RemoteChatView) markEdited() {
	v.draftDirty = true
	v.lastEdit = v.now()
}

// submit turns the composer into a local intent (or saves an edit) and
// kicks the engine. The write is local: the engine sends it.
func (v *RemoteChatView) submit() {
	text := v.input.Value()
	if strings.TrimSpace(text) == "" || v.store == nil {
		return
	}
	if v.editingID != "" {
		if _, err := v.store.Edit(v.editingID, text); err != nil {
			if in, gerr := v.store.Get(v.editingID); gerr == nil && in.State == remotechat.StateClaimed && in.Claims <= 1 {
				// Being tried right now (an old remote's probe gives it
				// back at once): keep the edit open; Enter again saves it
				// once the message is back to unsent.
				v.notice = "Being sent right now; Enter again saves the edit if it comes back, Esc cancels"
				return
			}
			if in, gerr := v.store.Get(v.editingID); gerr == nil && in.State != remotechat.StateLocalUnsent {
				// The engine took the original first: keep the corrected
				// text in the composer as a new message; the draft put
				// aside comes back once it is sent.
				// A draft put aside by an earlier lost race is kept too.
				v.editingID, v.restoreDraft, v.keptDraft = "", joinDrafts(v.keptDraft, v.restoreDraft), ""
				v.markEdited()
				v.notice = "Already being sent; Enter sends your correction as a new message"
				v.reload()
				return
			}
			v.notice = "Not edited: " + chatActionErr(err)
			return
		}
		v.endEdit()
		v.notice = "Message edited"
	} else {
		if _, err := v.store.Add(text); err != nil {
			v.notice = "Not queued: " + err.Error()
			return
		}
		v.input.SetValue(v.restoreDraft)
		v.restoreDraft = ""
		v.draftDirty = true
		v.saveDraft()
		v.notice = ""
		v.sel = len(v.messages) // follow the new message
	}
	if v.engine != nil {
		v.engine.Kick()
	}
	v.reload()
}

// endEdit puts the draft back in the composer.
func (v *RemoteChatView) endEdit() {
	v.editingID = ""
	v.input.SetValue(v.keptDraft)
	v.keptDraft = ""
}

// updateList is a key on the message list: j/k move between your
// messages, e edits and x cancels a message not sent yet, r retries a held
// one, d dismisses a finished or held one, Tab or i returns to the composer.
func (v *RemoteChatView) updateList(k string) tea.Cmd {
	switch k {
	case "esc", "q":
		v.Hide()
		return nil
	case "tab", "i":
		v.listMode = false
		return v.input.Focus()
	case "j", "down":
		v.selectNearestIntent(+1)
	case "k", "up":
		v.selectNearestIntent(-1)
	case "e":
		if v.editingID != "" {
			v.notice = "Finish the open edit first: Enter saves, Esc cancels"
			return nil
		}
		in := v.selectedIntent()
		if in == nil || in.State != remotechat.StateLocalUnsent {
			v.notice = "Only a message not sent yet can be edited"
			return nil
		}
		v.keptDraft = v.input.Value()
		v.editingID = in.ID
		v.input.SetValue(in.Text)
		v.listMode = false
		v.notice = "Editing; Enter saves, Esc cancels"
		return v.input.Focus()
	case "x":
		in := v.selectedIntent()
		if in == nil {
			return nil
		}
		if err := v.store.Cancel(in.ID); err != nil {
			// A claimed or sent message may be on the remote already; its
			// queue entry is cancelled with `session queue cancel` there.
			v.notice = "Not cancelled: " + chatActionErr(err)
			return nil
		}
		if in.ID == v.editingID {
			v.endEdit()
		}
		v.notice = "Message cancelled"
		v.reload()
	case "r":
		in := v.selectedIntent()
		if in == nil || in.Held == "" {
			v.notice = "Only a held message can be retried"
			return nil
		}
		if _, err := v.store.Retry(in.ID); err != nil {
			v.notice = "Not retried: " + chatActionErr(err)
			return nil
		}
		if v.engine != nil {
			v.engine.Kick()
		}
		v.notice = "Retrying"
		v.reload()
	case "d":
		in := v.selectedIntent()
		if in == nil {
			return nil
		}
		if !in.Final() && in.Held == "" {
			// A held message can be dismissed too: the user gives up on it.
			v.notice = "Only a finished or held message can be dismissed"
			return nil
		}
		if err := v.store.Dismiss(in.ID); err != nil {
			v.notice = "Not dismissed: " + chatActionErr(err)
			return nil
		}
		if in.ID == v.editingID {
			v.endEdit()
		}
		v.notice = "Dismissed"
		v.reload()
	default:
		if v.closeKey != "" && k == v.closeKey {
			v.Hide()
		}
	}
	return nil
}

func chatActionErr(err error) string {
	if errors.Is(err, remotechat.ErrNotEditable) {
		return "it was already handed to the remote"
	}
	return err.Error()
}

func (v *RemoteChatView) selectedIntent() *remotechat.Intent {
	if m := v.selected(); m != nil && m.Intent != nil {
		return m.Intent
	}
	return nil
}

// selectNearestIntent moves the selection to the next message (dir +1) or
// the previous one (-1) that has an intent; with none in that direction
// the selection stays.
func (v *RemoteChatView) selectNearestIntent(dir int) {
	for i := v.sel + dir; i >= 0 && i < len(v.messages); i += dir {
		if v.messages[i].Intent != nil {
			v.sel = i
			return
		}
	}
}

// selectLastIntent selects the newest message that has an intent (the
// list starts there when Tab leaves the composer).
func (v *RemoteChatView) selectLastIntent() {
	for i := len(v.messages) - 1; i >= 0; i-- {
		if v.messages[i].Intent != nil {
			v.sel = i
			return
		}
	}
}

// intentMarker is the state an intent shows in the chat.
func intentMarker(in *remotechat.Intent) string {
	if in == nil {
		return ""
	}
	if in.Held != "" {
		return "held"
	}
	switch in.State {
	case remotechat.StateLocalUnsent:
		return "pending"
	case remotechat.StateClaimed:
		return "claimed"
	case remotechat.StateUncertain:
		return "uncertain"
	}
	switch in.RemoteState {
	case "landed":
		return "landed"
	case "failed", "cancelled", remotechat.StateExpired:
		return "failed"
	case "uncertain":
		return "uncertain"
	}
	if in.Settled {
		return "uncertain"
	}
	return "sent"
}

// chatRow is the part of a cached row the view draws.
type chatRow struct {
	Kind      string `json:"kind"`
	TS        string `json:"ts"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Summary   string `json:"summary"`
	Truncated bool   `json:"truncated"`
}

// messageText returns who wrote a message, its text and its time, all
// still unclean: the caller cleans them.
func messageText(m remotechat.Message) (who, text, ts string) {
	if m.Row != nil {
		var r chatRow
		if json.Unmarshal(m.Row, &r) == nil {
			who = "agent"
			if r.Kind == "user" {
				who = "you"
			}
			text = r.Body
			if text == "" {
				text = r.Summary
			}
			if text == "" {
				text = r.Title
			}
			if r.Truncated {
				text = "(too large to show here; open Terminal)"
			}
			return who, text, r.TS
		}
	}
	if m.Intent != nil {
		return "you", m.Intent.Text, m.Intent.CreatedAt
	}
	return "agent", "", ""
}

func (v *RemoteChatView) innerWidth() int {
	return v.boxWidth() - 4
}

func (v *RemoteChatView) boxWidth() int {
	w := v.width - 4
	if w > 120 {
		w = 120
	}
	if w < 40 {
		w = 40
	}
	return w
}

// remoteChatChrome is the box's lines around the messages: border (2),
// padding (2), title, status and gap (3), the gap, label and composer
// below (2 + composer height), notice and help (2).
const remoteChatChrome = 11

func (v *RemoteChatView) visibleLines() int {
	n := v.height - remoteChatChrome - v.input.Height()
	if n < 3 {
		n = 3
	}
	return n
}

// block returns message i's lines (head first, without the selection
// pointer), each cleaned and cut to width, drawing it only when it is not
// cached at this width.
func (v *RemoteChatView) block(i, width int) []string {
	if width != v.blockWidth || len(v.blocks) != len(v.messages) {
		v.blocks, v.blockWidth = make([][]string, len(v.messages)), width
	}
	if v.blocks[i] != nil {
		return v.blocks[i]
	}
	remoteChatRenders++
	dim := lipgloss.NewStyle().Foreground(ColorTextDim)
	you := lipgloss.NewStyle().Bold(true).Foreground(ColorAccent)
	agent := lipgloss.NewStyle().Bold(true).Foreground(ColorGreen)
	held := lipgloss.NewStyle().Foreground(ColorYellow)
	bad := lipgloss.NewStyle().Foreground(ColorRed)
	m := v.messages[i]
	who, text, ts := messageText(m)
	head := you.Render(who)
	if who != "you" {
		head = agent.Render(who)
	}
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		head += dim.Render(" " + t.Local().Format("15:04"))
	}
	if marker := intentMarker(m.Intent); marker != "" {
		style := dim
		switch marker {
		case "held", "uncertain":
			style = held
		case "failed":
			style = bad
		}
		head += " " + style.Render("["+marker+"]")
	}
	lines := []string{truncateDisplay(head, width-2, "…")}
	if m.Intent != nil && m.Intent.Held != "" {
		lines = append(lines, held.Render(truncateDisplay("    held: "+termtext.CleanField(m.Intent.Held), width, "…")))
	} else if m.Intent != nil && (m.Intent.RemoteState == "failed" || m.Intent.RemoteState == "cancelled" || m.Intent.RemoteState == remotechat.StateExpired) && m.Intent.Reason != "" {
		lines = append(lines, bad.Render(truncateDisplay("    "+termtext.CleanField(m.Intent.Reason), width, "…")))
	}
	lines = append(lines, bodyLines(text, width-4)...)
	v.blocks[i] = lines
	return lines
}

// visibleMessageLines draws the messages that fill rows lines, ending with
// the anchor message (the newest, or the selected one in list mode); only
// those messages are drawn. above and below count the messages left out.
func (v *RemoteChatView) visibleMessageLines(width, rows int) (lines []string, above, below int) {
	anchor := len(v.messages) - 1
	if v.listMode && v.sel >= 0 && v.sel < len(v.messages) {
		anchor = v.sel
	}
	below = len(v.messages) - 1 - anchor
	first := anchor
	var blocks [][]string
	n := 0
	for i := anchor; i >= 0 && n < rows; i-- {
		b := v.block(i, width)
		pointer := "  "
		if v.listMode && i == v.sel {
			pointer = "> "
		}
		withPointer := append([]string{pointer + b[0]}, b[1:]...)
		blocks = append(blocks, withPointer)
		n += len(withPointer)
		first = i
	}
	for j := len(blocks) - 1; j >= 0; j-- {
		lines = append(lines, blocks[j]...)
	}
	if len(lines) > rows {
		if first == anchor {
			// One message taller than the screen: show its start.
			lines = lines[:rows]
		} else {
			// Cut the oldest drawn message from the top.
			lines = lines[len(lines)-rows:]
		}
	}
	return lines, first, below
}

// bodyLines cleans a message body (no terminal controls survive),
// wraps it to width and keeps at most remoteChatMaxBodyLines lines.
func bodyLines(text string, width int) []string {
	width = max(width, 8)
	clean := strings.TrimRight(termtext.CleanText(text), "\n")
	if strings.TrimSpace(clean) == "" {
		return []string{"    " + lipgloss.NewStyle().Foreground(ColorTextDim).Render("(empty)")}
	}
	// Zero-width runes have no display width, so the width cuts below do
	// not bound them: bound the runes first (a rune cut, never a byte cut).
	if limit := width * remoteChatMaxBodyLines * 2; utf8.RuneCountInString(clean) > limit {
		clean = string([]rune(clean)[:limit]) + "…"
	}
	var out []string
	more := false
	for _, src := range strings.Split(clean, "\n") {
		if len(out) >= remoteChatMaxBodyLines {
			more = true
			break
		}
		// Bound the line before wrapping, so one huge line costs little.
		src = truncateDisplay(strings.ReplaceAll(src, "\t", "    "), width*remoteChatMaxBodyLines, "…")
		for _, l := range strings.Split(ansi.Wrap(src, width, ""), "\n") {
			if len(out) >= remoteChatMaxBodyLines {
				more = true
				break
			}
			out = append(out, "    "+truncateDisplay(l, width, "…"))
		}
	}
	if more {
		out = append(out, "    "+lipgloss.NewStyle().Foreground(ColorTextDim).Render("…"))
	}
	return out
}

// statusLine is the engine's status in one line.
func (v *RemoteChatView) statusLine() string {
	st := v.status
	var parts []string
	switch {
	case v.engine == nil:
		parts = append(parts, "not syncing")
	case st.Offline:
		parts = append(parts, "Offline")
	case st.Following:
		parts = append(parts, "Following")
	}
	if st.Paused {
		parts = append(parts, "paused while attached in Terminal")
	}
	if st.Pending > 0 {
		parts = append(parts, fmt.Sprintf("%d pending", st.Pending))
	}
	if st.Held > 0 {
		parts = append(parts, fmt.Sprintf("%d held", st.Held))
	}
	if st.Uncertain > 0 {
		parts = append(parts, fmt.Sprintf("%d uncertain", st.Uncertain))
	}
	if !st.LastSync.IsZero() {
		parts = append(parts, "synced "+formatChatAge(v.now().Sub(st.LastSync)))
	} else if v.engine != nil {
		parts = append(parts, "not synced yet")
	}
	return strings.Join(parts, " · ")
}

func formatChatAge(d time.Duration) string {
	switch {
	case d < 5*time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
}

// View draws the chat as a centred box.
func (v *RemoteChatView) View() string {
	if v == nil || !v.visible {
		return ""
	}
	width := v.boxWidth()
	inner := v.innerWidth()
	dim := lipgloss.NewStyle().Foreground(ColorTextDim)
	red := lipgloss.NewStyle().Foreground(ColorRed)
	var b strings.Builder

	title := termtext.CleanField(v.title)
	if title == "" {
		title = termtext.CleanField(v.sessionID)
	}
	head := lipgloss.NewStyle().Bold(true).Foreground(ColorAccent).Render("Chat") +
		dim.Render(" · "+title+" on "+termtext.CleanField(v.remoteName))
	b.WriteString(truncateDisplay(head, inner, "…"))
	b.WriteByte('\n')
	b.WriteString(dim.Render(truncateDisplay(v.statusLine(), inner, "…")))
	b.WriteByte('\n')
	if st := v.status.Err; st != "" {
		b.WriteString(red.Render(truncateDisplay(termtext.CleanField(st), inner, "…")))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')

	// The lines around the messages that come and go: the scroll hints,
	// the error line, the old-remote banner.
	rows := v.visibleLines() - 2
	if v.status.Err != "" {
		rows--
	}
	if v.oldRemote() {
		rows -= 2
	}
	rows = max(rows, 1)
	switch {
	case v.loadErr != "":
		b.WriteString(red.Render(truncateDisplay("Unable to read the chat: "+termtext.CleanField(v.loadErr), inner, "…")))
		b.WriteByte('\n')
	case len(v.messages) == 0 && !v.showsExplanation():
		b.WriteString(dim.Render("No messages yet."))
		b.WriteByte('\n')
	case len(v.messages) > 0:
		lines, above, below := v.visibleMessageLines(inner, rows)
		if above > 0 {
			b.WriteString(dim.Render(fmt.Sprintf("  ↑ %d earlier messages", above)))
			b.WriteByte('\n')
		}
		for _, l := range lines {
			b.WriteString(l)
			b.WriteByte('\n')
		}
		if below > 0 {
			b.WriteString(dim.Render(fmt.Sprintf("  ↓ %d later messages", below)))
			b.WriteByte('\n')
		}
	}
	b.WriteByte('\n')

	var help string
	if v.showsExplanation() {
		b.WriteString(lipgloss.NewStyle().Foreground(ColorYellow).Render(truncateDisplay(v.explanation(), inner, "…")))
		b.WriteByte('\n')
		b.WriteString(lipgloss.NewStyle().Bold(true).Render("Press Enter to open Terminal"))
		b.WriteByte('\n')
		help = "enter open Terminal  esc close"
	} else {
		if v.oldRemote() {
			b.WriteString(lipgloss.NewStyle().Foreground(ColorYellow).Render(truncateDisplay(v.explanation(), inner, "…")))
			b.WriteByte('\n')
			b.WriteString(lipgloss.NewStyle().Bold(true).Render(truncateDisplay("Press Enter to open Terminal (on an empty message); what you write may wait here until then", inner, "…")))
			b.WriteByte('\n')
		}
		label := "Message"
		if v.editingID != "" {
			label = "Edit message"
		}
		b.WriteString(dim.Render(label))
		b.WriteByte('\n')
		b.WriteString(v.input.View())
		b.WriteByte('\n')
		help = "enter send  ctrl+j newline  tab your messages  esc close"
		if v.listMode {
			help = "j/k move  e edit  x cancel  r retry held  d dismiss  tab compose  esc close"
		} else if v.editingID != "" {
			help = "enter save  esc cancel edit"
		}
	}
	if v.notice != "" {
		b.WriteString(truncateDisplay(termtext.CleanField(v.notice), inner, "…"))
		b.WriteByte('\n')
	}
	b.WriteString(dim.Render(truncateDisplay(help, inner, "…")))

	box := lipgloss.NewStyle().
		Width(width).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ColorBorder).
		Padding(1, 2).
		Render(b.String())
	return lipgloss.Place(v.width, v.height, lipgloss.Center, lipgloss.Center, box)
}

// explanation says why Chat cannot show this session.
func (v *RemoteChatView) explanation() string {
	if v.unsupported != "" {
		return termtext.CleanField(v.unsupported)
	}
	return "The agent-deck on " + termtext.CleanField(v.remoteName) +
		" is too old for part of Chat mode (update it with `agent-deck remote update " + termtext.CleanField(v.remoteName) + "`)."
}

// pendingDraft is the composer text to keep at shutdown ("" and false when
// nothing changed).
func (v *RemoteChatView) pendingDraft() (*remotechat.Store, string, bool) {
	if v == nil || !v.visible || v.store == nil || !v.draftDirty {
		return nil, "", false
	}
	return v.store, v.draftText(), true
}

// restylePlaceholders re-applies the palette's placeholder colour after a
// live theme switch.
func (v *RemoteChatView) restylePlaceholders() {
	if v == nil {
		return
	}
	restyleTextarea(&v.input)
}

// joinDrafts joins two drafts put aside, skipping an empty one.
func joinDrafts(a, b string) string {
	a, b = strings.TrimRight(a, "\n"), strings.TrimRight(b, "\n")
	switch {
	case strings.TrimSpace(a) == "":
		return b
	case strings.TrimSpace(b) == "":
		return a
	}
	return a + "\n\n" + b
}

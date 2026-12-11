// Package ui provides the Bubble Tea TUI for agent-deck.
// keyboard_compat.go implements compatibility helpers for the Kitty keyboard
// protocol (CSI u encoding) used by Wayland compositors and modern terminals
// such as Ghostty, Foot, and Alacritty.
//
// Background: Bubble Tea v1.3.10 does not parse Kitty keyboard protocol
// sequences. On Wayland, terminals send keys using CSI u encoding by default,
// which causes uppercase shortcuts and uppercase text input to be silently
// dropped. This file provides:
//
//  1. DisableKittyKeyboard / RestoreKittyKeyboard — escape sequences that ask
//     the terminal to fall back to legacy key reporting before the TUI starts.
//
//  2. ParseCSIu — a CSI u sequence parser, available as a public API for
//     future use or for terminals that ignore the protocol-disable request.
//
//  3. NewCSIuReader — a reader that translates CSI u sequences to legacy bytes
//     on the fly, as a belt-and-suspenders fallback.
package ui

import (
	"bytes"
	"io"
	"os"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termreply"
	tea "github.com/charmbracelet/bubbletea"
)

// shiftEnterMarker is the Unicode Private-Use-Area rune used to relay
// Shift+Enter from the CSI u / xterm-modifyOtherKeys parser through
// Bubble Tea v1.3.10 (which has no native Shift+Enter representation) and
// out to home.go's keybinding switch. It is emitted in UTF-8 form by the
// csiuReader; Bubble Tea decodes the UTF-8 to a KeyRunes message; and
// Home.normalizeMainKey rewrites it back to the canonical "shift+enter"
// string the dispatch switch matches on. See issue #1093.
// U+E5E5 sits in the Basic Multilingual Plane Private Use Area
// (U+E000..U+F8FF), which Unicode reserves for application-private use
// and no standard keyboard or input method can produce.
const shiftEnterMarker rune = 0xE5E5

// isShiftEnterKey reports whether msg is Shift+Enter relayed as
// shiftEnterMarker. Multi-line text fields use it to insert a line break;
// handed to a textarea as is, the marker is typed in as a literal U+E5E5.
func isShiftEnterKey(msg tea.KeyMsg) bool {
	return msg.Type == tea.KeyRunes && len(msg.Runes) == 1 && msg.Runes[0] == shiftEnterMarker
}

// dashboardHeldInputWindow is how long, from its introducer, the dashboard
// input holds an unterminated escape string before releasing it as typed
// input (#2974), as the attach stdin pump does (#2931). A terminal writes a
// reply in one piece; one still open after this was typed: with
// Option-as-Meta, Alt+Shift+- is ESC _. A reply that terminates within the
// window is still dropped.
const dashboardHeldInputWindow = 100 * time.Millisecond

// DisableKittyKeyboard writes the escape sequence that pops the Kitty keyboard
// protocol stack, restoring the previous keyboard mode. If nothing was on the
// stack, this is a safe no-op. After this call, Kitty-protocol-aware terminals
// stop sending CSI u sequences and revert to legacy key reporting. Terminals
// that do not support the protocol ignore the sequence.
func DisableKittyKeyboard(w io.Writer) {
	_, _ = io.WriteString(w, "\x1b[<u")
}

// execReturnKeyboardOut is the terminal restoreKeyboardAfterExec writes to:
// the TUI's own output. Tests swap it for a buffer.
var execReturnKeyboardOut io.Writer = os.Stdout

// restoreKeyboardAfterExec pops the Kitty keyboard protocol stack (and, with
// extended keys off, resets modifyOtherKeys), restoring legacy key reporting
// on the terminal the TUI just took back.
//
// This is the cleanup half of the attach/detach symmetry: when the dashboard
// hands control to tmux via tea.Exec, tmux's extended-keys setting activates
// Kitty/modifyOtherKeys on the outer terminal. Those settings persist after
// the user detaches, so the outer terminal keeps sending CSI u sequences that
// Bubble Tea v1.3.10 cannot parse, silently dropping shifted keys (capitals)
// on the dashboard (#382).
//
// It has exactly one caller, execHoldingInput, which every tea.Exec of the
// TUI goes through (TestTUIExecsAllHoldTheInput), and runs there in the exec
// callback, after Bubble Tea restores the terminal and before the TUI reads
// input again. No message handler has to remember it: a handler that took an
// early return (the storage-reload path of statusUpdateMsg did) used to leave
// Shift hotkeys dead.
func restoreKeyboardAfterExec() {
	restoreLegacyKeyboard(execReturnKeyboardOut, session.GetTmuxSettings().ExtendedKeysOff())
}

// restoreLegacyKeyboard pops Kitty mode and, when extendedKeysOff, also resets
// xterm modifyOtherKeys so a tmux (e.g. a remote one) that enabled it during
// the attach cannot leave it on. With extended keys on (default) the output is
// exactly the Kitty pop, byte-identical to before.
func restoreLegacyKeyboard(w io.Writer, extendedKeysOff bool) {
	DisableKittyKeyboard(w)
	if extendedKeysOff {
		DisableModifyOtherKeys(w)
	}
}

// EnableKittyKeyboard writes the escape sequence that pushes Kitty keyboard
// mode 1 (disambiguate) onto the protocol stack. This re-enables extended key
// reporting so that sequences like Shift+Enter are sent as CSI u codes.
// Call this before attaching to a session that needs Kitty keyboard support
// (e.g. Claude Code). Pair with DisableKittyKeyboard to pop the stack on
// return.
func EnableKittyKeyboard(w io.Writer) {
	_, _ = io.WriteString(w, "\x1b[>1u")
}

// EnableModifyOtherKeys writes the xterm escape sequence that requests
// modifyOtherKeys mode 1: terminals supporting the protocol (iTerm2, xterm,
// Konsole, …) start sending modified keys — including the previously
// indistinguishable Shift+Enter — as CSI 27;<modifier>;<codepoint>~
// sequences rather than the legacy unmodified byte. Unmodified keys still
// arrive as their normal bytes, so plain Enter is unaffected.
//
// This is the upstream half of the #1093 fix: without it, a fresh agent-deck
// launch in iTerm2 sees plain '\r' for both Enter and Shift+Enter and cannot
// distinguish them. With it, Shift+Enter arrives as \x1b[27;2;13~ and our
// csiuReader relays it through to home.go as "shift+enter".
//
// Pair with DisableModifyOtherKeys on TUI exit so the user's shell prompt
// returns to default key-reporting behavior.
func EnableModifyOtherKeys(w io.Writer) {
	_, _ = io.WriteString(w, "\x1b[>4;1m")
}

// DisableModifyOtherKeys writes the xterm escape sequence that returns the
// terminal to default key reporting (modifyOtherKeys mode 0). Call on TUI
// exit so the user's shell behaves normally again.
func DisableModifyOtherKeys(w io.Writer) {
	_, _ = io.WriteString(w, "\x1b[>4;0m")
}

// RestoreKittyKeyboard writes the escape sequence that pops the keyboard mode
// stack, restoring the terminal to its previous keyboard mode. Call this when
// the TUI exits so that the terminal returns to normal operation.
func RestoreKittyKeyboard(w io.Writer) {
	_, _ = io.WriteString(w, "\x1b[<u")
}

// ParseCSIu parses a Kitty keyboard protocol (CSI u) escape sequence and
// returns the equivalent tea.KeyMsg. Returns nil if the data is not a valid
// CSI u sequence.
//
// The CSI u format is:  ESC '[' <codepoint> [';' <modifier>] 'u'
//
// Modifier encoding (1 + bitmask):
//
//	1 = no modifier
//	2 = shift      (1 + 1)
//	3 = alt        (1 + 2)
//	4 = shift+alt  (1 + 1 + 2)
//	5 = ctrl       (1 + 4)
//	6 = shift+ctrl (1 + 1 + 4)
func ParseCSIu(data []byte) *tea.KeyMsg {
	// Minimum sequence: ESC [ <digit> u  (4 bytes)
	if len(data) < 4 {
		return nil
	}
	if data[0] != 0x1b || data[1] != '[' {
		return nil
	}
	// Must end with 'u'
	if data[len(data)-1] != 'u' {
		return nil
	}

	// Parse the interior: <codepoint> or <codepoint>;<modifier>
	interior := data[2 : len(data)-1]
	semicolon := bytes.IndexByte(interior, ';')

	var codepoint int
	modifier := 1 // default: no modifier

	if semicolon < 0 {
		// No modifier section
		codepoint = parseDecimalBytes(interior)
		if codepoint < 0 {
			return nil
		}
	} else {
		codepoint = parseDecimalBytes(interior[:semicolon])
		if codepoint < 0 {
			return nil
		}
		modifier = parseDecimalBytes(interior[semicolon+1:])
		if modifier < 1 {
			return nil
		}
	}

	// Decode modifier bitmask (modifier = 1 + bitmask)
	bitmask := modifier - 1
	shiftHeld := (bitmask & 0x01) != 0
	altHeld := (bitmask & 0x02) != 0
	ctrlHeld := (bitmask & 0x04) != 0

	// Map well-known control codepoints to tea key types.
	switch codepoint {
	case 13: // CR = Enter
		if shiftHeld {
			// Bubble Tea v1.3.10 has no Shift+Enter representation, so we
			// relay it via a Private-Use-Area rune. home.go's
			// normalizeMainKey rewrites this back to "shift+enter". See
			// issue #1093.
			msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{shiftEnterMarker}, Alt: altHeld}
			return &msg
		}
		msg := tea.KeyMsg{Type: tea.KeyEnter, Alt: altHeld}
		return &msg
	case 9: // HT = Tab
		if shiftHeld {
			msg := tea.KeyMsg{Type: tea.KeyShiftTab, Alt: altHeld}
			return &msg
		}
		msg := tea.KeyMsg{Type: tea.KeyTab, Alt: altHeld}
		return &msg
	case 27: // ESC
		msg := tea.KeyMsg{Type: tea.KeyEsc, Alt: altHeld}
		return &msg
	case 127: // DEL = Backspace
		msg := tea.KeyMsg{Type: tea.KeyBackspace, Alt: altHeld}
		return &msg
	case 32: // Space
		msg := tea.KeyMsg{Type: tea.KeySpace, Alt: altHeld}
		return &msg
	}

	// Ctrl-modified regular keys: Ctrl+a = 0x01, Ctrl+b = 0x02, …
	if ctrlHeld && codepoint >= 97 && codepoint <= 122 {
		// 'a'=97 -> ctrl sequence 1, 'b'=98 -> 2, …
		ctrlRune := rune(codepoint - 96)
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{ctrlRune}, Alt: altHeld}
		return &msg
	}

	// Regular rune: apply shift to lowercase letters.
	r := rune(codepoint) // #nosec G115 -- codepoint parsed from CSI/xterm sequence, validated >= 0 above
	if shiftHeld && r >= 'a' && r <= 'z' {
		r = r - 'a' + 'A'
	}

	msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: altHeld}
	return &msg
}

// ParseModifyOtherKeys parses an xterm modifyOtherKeys escape sequence and
// returns the equivalent tea.KeyMsg. Returns nil if the data is not a valid
// modifyOtherKeys sequence.
//
// The modifyOtherKeys format is:  ESC '[' '27' ';' <modifier> ';' <codepoint> '~'
//
// tmux with extended-keys sends this format. The modifier encoding is the same
// as CSI u (1 + bitmask).
func ParseModifyOtherKeys(data []byte) *tea.KeyMsg {
	// Minimum: ESC [ 2 7 ; <mod> ; <code> ~  (9 bytes)
	if len(data) < 9 {
		return nil
	}
	if data[0] != 0x1b || data[1] != '[' {
		return nil
	}
	if data[len(data)-1] != '~' {
		return nil
	}

	// Interior between '[' and '~': must be "27;<modifier>;<codepoint>"
	interior := data[2 : len(data)-1]

	// Split on semicolons: expect exactly ["27", modifier, codepoint]
	parts := bytes.Split(interior, []byte{';'})
	if len(parts) != 3 {
		return nil
	}
	prefix := parseDecimalBytes(parts[0])
	if prefix != 27 {
		return nil
	}
	modifier := parseDecimalBytes(parts[1])
	if modifier < 1 {
		return nil
	}
	codepoint := parseDecimalBytes(parts[2])
	if codepoint < 0 {
		return nil
	}

	// Reuse the same modifier logic as ParseCSIu
	bitmask := modifier - 1
	shiftHeld := (bitmask & 0x01) != 0
	altHeld := (bitmask & 0x02) != 0
	ctrlHeld := (bitmask & 0x04) != 0

	switch codepoint {
	case 13:
		if shiftHeld {
			// See ParseCSIu / shiftEnterMarker comment. Issue #1093.
			msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{shiftEnterMarker}, Alt: altHeld}
			return &msg
		}
		msg := tea.KeyMsg{Type: tea.KeyEnter, Alt: altHeld}
		return &msg
	case 9:
		if shiftHeld {
			msg := tea.KeyMsg{Type: tea.KeyShiftTab, Alt: altHeld}
			return &msg
		}
		msg := tea.KeyMsg{Type: tea.KeyTab, Alt: altHeld}
		return &msg
	case 27:
		msg := tea.KeyMsg{Type: tea.KeyEsc, Alt: altHeld}
		return &msg
	case 127:
		msg := tea.KeyMsg{Type: tea.KeyBackspace, Alt: altHeld}
		return &msg
	case 32:
		msg := tea.KeyMsg{Type: tea.KeySpace, Alt: altHeld}
		return &msg
	}

	if ctrlHeld && codepoint >= 97 && codepoint <= 122 {
		ctrlRune := rune(codepoint - 96)
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{ctrlRune}, Alt: altHeld}
		return &msg
	}

	r := rune(codepoint) // #nosec G115 -- codepoint parsed from CSI/xterm sequence, validated >= 0 above
	if shiftHeld && r >= 'a' && r <= 'z' {
		r = r - 'a' + 'A'
	}

	msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: altHeld}
	return &msg
}

// parseDecimalBytes parses a decimal integer from a byte slice.
// Returns -1 if the slice is empty or contains non-digit characters.
func parseDecimalBytes(b []byte) int {
	if len(b) == 0 {
		return -1
	}
	n := 0
	for _, c := range b {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// csiuReader is an io.Reader that intercepts Kitty keyboard protocol (CSI u)
// sequences in the byte stream and translates them into legacy byte sequences
// that Bubble Tea can parse. All other bytes pass through unchanged.
type csiuReader struct {
	src         io.Reader
	outBuf      []byte // pending translated bytes to emit
	inBuf       []byte // buffered input bytes not yet processed
	err         error  // pending source error to return after draining buffers
	replyFilter termreply.Filter
	replyWindow uint64
	// heldSince is when replyFilter started holding an unterminated escape
	// string (KeysOnIdle); zero when it holds none. heldGen is the filter's
	// HoldGeneration for that hold, so a new hold gets its own window.
	heldSince time.Time
	heldGen   uint64
	// pollFn checks whether more bytes follow a lone ESC within a timeout.
	pollFn func(time.Duration) bool
	// yieldEmpty makes Read return (0, nil) when a chunk produced nothing
	// (a swallowed terminal reply, an incomplete sequence) instead of reading
	// the source again: the TUI's input polls before each read and must never
	// sit in a blocking stdin read when the terminal is released (#2692).
	yieldEmpty bool
}

// csiuFileReader wraps a *os.File and overrides Read with CSI u translation.
// It preserves the *os.File interface (including Fd()) so that Bubble Tea can
// still call terminal.MakeRaw on stdin to enter raw mode.
//
// This is required because tea.WithInput(plainIoReader) loses the *os.File
// type assertion, which Bubble Tea needs to set the terminal to raw mode.
// Without raw mode, arrow keys and other escape sequences appear as visible
// text instead of being interpreted.
type csiuFileReader struct {
	*os.File
	inner *csiuReader
}

// Read implements io.Reader using the CSI u translation layer.
func (r *csiuFileReader) Read(p []byte) (int, error) {
	return r.inner.Read(p)
}

// NewCSIuReader returns a reader that wraps r and translates any CSI u
// sequences to their legacy equivalents. This is a belt-and-suspenders
// fallback for terminals that do not honor DisableKittyKeyboard.
//
// If r is a *os.File, the returned reader also implements the *os.File
// interface (preserving Fd() for terminal raw-mode setup by Bubble Tea).
// If r is any other io.Reader, a plain io.Reader is returned.
func NewCSIuReader(r io.Reader) io.Reader {
	inner := newCSIuReader(r)
	if f, ok := r.(*os.File); ok {
		return &csiuFileReader{File: f, inner: inner}
	}
	return inner
}

func newCSIuReader(r io.Reader) *csiuReader {
	inner := &csiuReader{
		src:   r,
		inBuf: make([]byte, 0, 256),
	}
	// consume releases a held escape string once dashboardHeldInputWindow
	// has passed; Read and SessionInputRouter call it when input is idle.
	inner.replyFilter.KeysOnIdle = true
	if f, ok := r.(*os.File); ok {
		fd := int(f.Fd())
		inner.pollFn = func(timeout time.Duration) bool {
			return pollFdReady(fd, timeout)
		}
	}
	return inner
}

// Read implements io.Reader. It reads from the underlying source, translates
// CSI u sequences, and returns the result.
func (c *csiuReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	// Drain any previously translated bytes first.
	if len(c.outBuf) > 0 {
		n := copy(p, c.outBuf[:inputTokenPrefix(c.outBuf, len(p))])
		c.outBuf = c.outBuf[n:]
		return n, nil
	}

	for {
		if c.err != nil {
			return 0, c.err
		}

		// A held escape string whose window has passed is released without
		// reading the source, which may have nothing more to give (#2974).
		if c.heldDue() {
			if processed := c.consume(nil, false); len(processed) > 0 {
				copied := copy(p, processed[:inputTokenPrefix(processed, len(p))])
				c.outBuf = append(c.outBuf, processed[copied:]...)
				return copied, nil
			}
			// Dropped (begun armed). A yielding reader was called only
			// because the hold was due: the source may have nothing, so
			// do not block on it (#2692).
			if c.yieldEmpty {
				return 0, nil
			}
			continue
		}

		// Read new bytes from the source into the internal buffer.
		tmp := make([]byte, len(p))
		n, err := c.src.Read(tmp)
		processed := c.consume(tmp[:n], err == io.EOF)
		if len(processed) > 0 {
			// Bytes held from an earlier chunk can make processed longer than
			// p. Bubble Tea decodes each Read on its own, so cutting a mouse
			// report here turns its tail into keys: '<' of ESC[<65;166;31M
			// shrinks the preview (#2826). Return whole tokens only.
			copied := copy(p, processed[:inputTokenPrefix(processed, len(p))])
			if copied < len(processed) {
				c.outBuf = append(c.outBuf, processed[copied:]...)
			}
			if err != nil {
				c.err = err
			}
			return copied, nil
		}

		if err != nil {
			c.err = err
			return 0, err
		}

		// Flush lone ESC after 50ms poll timeout (ncurses ESCDELAY convention).
		if len(c.inBuf) == 1 && c.inBuf[0] == 0x1b && c.pollFn != nil {
			if !c.pollFn(50 * time.Millisecond) {
				p[0] = c.inBuf[0]
				c.inBuf = c.inBuf[:0]
				return 1, nil
			}
			// More bytes incoming — loop to bundle them with the ESC.
			continue
		}
		// A held escape string: wait for the rest of its window, then the
		// loop releases it unless a terminator arrived. A yielding reader
		// returns instead; tuiInput asks heldDue before polling again.
		if wait, holding := c.heldWait(); holding && !c.yieldEmpty && c.pollFn != nil {
			if !c.pollFn(wait) {
				c.releaseHeld() // idle for the rest of the window
				if processed := c.translate(false); len(processed) > 0 {
					copied := copy(p, processed[:inputTokenPrefix(processed, len(p))])
					c.outBuf = append(c.outBuf, processed[copied:]...)
					return copied, nil
				}
			}
			continue
		}
		if c.yieldEmpty {
			return 0, nil
		}
	}
}

// inputTokenPrefix returns the longest prefix of b, at most limit bytes, that
// ends on an input token boundary: a whole CSI or SS3 sequence, ESC plus the
// key it modifies, or a whole UTF-8 rune. If the first token alone is longer
// than limit, it returns limit, as cutting is then unavoidable.
func inputTokenPrefix(b []byte, limit int) int {
	if len(b) <= limit {
		return len(b)
	}
	end := 0
	for end < len(b) {
		next := end + inputTokenLen(b[end:])
		if next > limit {
			break
		}
		end = next
	}
	if end == 0 {
		return limit
	}
	return end
}

// inputTokenLen is the length of the input token at the start of b.
func inputTokenLen(b []byte) int {
	if len(b) > 2 && b[0] == 0x1b && b[1] == 0x1b && (b[2] == '[' || b[2] == 'O') {
		return 1 + escapeTokenLen(b[1:]) // alt + an escape sequence
	}
	return escapeTokenLen(b)
}

func escapeTokenLen(b []byte) int {
	if b[0] != 0x1b {
		_, w := utf8.DecodeRune(b)
		return w
	}
	if len(b) == 1 {
		return 1
	}
	switch b[1] {
	case '[':
		j := 2
		for j < len(b) && (b[j] < 0x40 || b[j] > 0x7E) {
			j++
		}
		return min(j+1, len(b))
	case 'O':
		return min(3, len(b))
	}
	_, w := utf8.DecodeRune(b[1:])
	return 1 + w // alt + a key (alt+esc for ESC ESC)
}

// consume applies dashboard-only terminal-reply filtering and extended-key
// translation to bytes that have already been read. SessionInputRouter uses
// this seam so it can choose between compatibility translation and exact PTY
// forwarding only after observing the current input mode.
func (c *csiuReader) consume(chunk []byte, final bool) []byte {
	armed, window := termreply.State()
	if armed {
		if window != c.replyWindow {
			c.replyFilter.ResetReplyBudget()
			c.replyWindow = window
		}
	}
	// Bytes read after the hold window are not part of the held string:
	// end it first, so an armed (dropped) string cannot take them along.
	if c.heldDue() {
		c.releaseHeld()
	}
	if len(chunk) > 0 {
		// Always run the reply filter. Escape-string families (DCS/OSC/
		// APC/PM/SOS) are never keyboard input and can arrive outside
		// any explicit quarantine window (e.g. iTerm2 XTVERSION reply on
		// focus/resize — #731). `armed` stays tied to termreply.State()
		// so generic CSI pass-through works for keyboard input.
		chunk = c.replyFilter.Consume(chunk, armed, false)
		c.inBuf = append(c.inBuf, chunk...)
	}
	if final {
		c.inBuf = append(c.inBuf, c.replyFilter.Consume(nil, armed, true)...)
	}
	// An escape string still open once dashboardHeldInputWindow has passed
	// since its introducer was typed (#2974): release it, with the keys held
	// behind it, as input. FlushIdle drops it instead if it began armed.
	if !c.replyFilter.Holding() {
		c.heldSince = time.Time{}
	} else if gen := c.replyFilter.HoldGeneration(); c.heldSince.IsZero() || gen != c.heldGen {
		c.heldSince, c.heldGen = time.Now(), gen // a new hold: its own window
	}
	if c.heldDue() {
		c.releaseHeld()
	}
	return c.translate(final)
}

// releaseHeld ends the held escape string: into inBuf as input, or dropped
// if it began armed.
func (c *csiuReader) releaseHeld() {
	c.inBuf = append(c.inBuf, c.replyFilter.FlushIdle()...)
	c.heldSince = time.Time{}
}

// heldWait reports whether an escape string is held and how much of its
// hold window is left.
func (c *csiuReader) heldWait() (time.Duration, bool) {
	if !c.replyFilter.Holding() || c.heldSince.IsZero() {
		return 0, false
	}
	return max(time.Until(c.heldSince.Add(dashboardHeldInputWindow)), 0), true
}

// heldDue reports whether a held escape string's window has passed, so that
// consume releases it.
func (c *csiuReader) heldDue() bool {
	wait, holding := c.heldWait()
	return holding && wait <= 0
}

// translate scans c.inBuf for CSI u / modifyOtherKeys sequences and replaces
// complete matches with their legacy byte representation. Incomplete ESC[
// sequences are left buffered for the next Read call.
func (c *csiuReader) translate(final bool) []byte {
	if len(c.inBuf) == 0 {
		return nil
	}

	out := make([]byte, 0, len(c.inBuf))
	i := 0
	for i < len(c.inBuf) {
		// Look for ESC '[' to start a potential CSI sequence.
		if c.inBuf[i] != 0x1b {
			out = append(out, c.inBuf[i])
			i++
			continue
		}

		// Lone ESC at buffer end: if mid-stream, buffer it for the next Read so
		// SS3 (ESC OH / ESC OF) can be detected when the next byte arrives. On
		// final flush we pass it through to avoid hanging a standalone escape.
		if i+1 >= len(c.inBuf) {
			if !final {
				break
			}
			out = append(out, c.inBuf[i])
			i++
			continue
		}

		// SS3 (ESC O) handling: rewrite ESC OH / ESC OF to ESC [H / ESC [F
		// so Bubble Tea's escSeq table recognizes Home/End. Terminals that
		// emit application-mode (DECKPAM) SS3 sequences for Home/End include
		// iTerm2's default macOS profile over direct SSH. Other SS3 sequences
		// (arrows ESC OA-D, function keys ESC OP-S) are already in Bubble
		// Tea's escSeq table and must pass through unchanged.
		if c.inBuf[i+1] == 'O' {
			if i+2 >= len(c.inBuf) {
				if !final {
					break // buffer ESC O, wait for third byte
				}
				// final: pass through ESC O as-is.
				out = append(out, c.inBuf[i:i+2]...)
				i += 2
				continue
			}
			switch c.inBuf[i+2] {
			case 'H':
				out = append(out, 0x1b, '[', 'H')
				i += 3
				continue
			case 'F':
				out = append(out, 0x1b, '[', 'F')
				i += 3
				continue
			}
			// Other ESC O* sequence — Bubble Tea handles natively.
			out = append(out, c.inBuf[i:i+3]...)
			i += 3
			continue
		}

		if c.inBuf[i+1] != '[' {
			out = append(out, c.inBuf[i])
			i++
			continue
		}

		// We have ESC '['. Scan forward for the CSI final byte.
		// CSI final bytes are in the range 0x40-0x7E (@ through ~).
		// Only 'u' and '~' get special handling; everything else passes through.
		j := i + 2
		for j < len(c.inBuf) && (c.inBuf[j] < 0x40 || c.inBuf[j] > 0x7E) {
			j++
		}

		if j >= len(c.inBuf) {
			if final {
				out = append(out, c.inBuf[i:]...)
				i = len(c.inBuf)
			}
			break
		}

		seq := c.inBuf[i : j+1]
		if c.inBuf[j] != 'u' {
			// Check for modifyOtherKeys format: ESC[27;modifier;codepoint~
			if c.inBuf[j] == '~' {
				if msg := ParseModifyOtherKeys(seq); msg != nil {
					if msg.Alt {
						out = append(out, 0x1b)
					}
					switch msg.Type {
					case tea.KeyEnter:
						out = append(out, '\r')
					case tea.KeyTab:
						out = append(out, '\t')
					case tea.KeyShiftTab:
						out = append(out, []byte("\x1b[Z")...)
					case tea.KeyEsc:
						out = append(out, 0x1b)
					case tea.KeyBackspace:
						out = append(out, 127)
					case tea.KeySpace:
						out = append(out, ' ')
					case tea.KeyRunes:
						for _, r := range msg.Runes {
							out = append(out, []byte(string(r))...)
						}
					default:
						out = append(out, seq...)
					}
					i = j + 1
					continue
				}
			}
			// Not a CSI u or modifyOtherKeys sequence — pass through as-is
			out = append(out, seq...)
			i = j + 1
			continue
		}

		// Potential CSI u sequence: c.inBuf[i..j] inclusive
		msg := ParseCSIu(seq)
		if msg == nil {
			// Not a valid CSI u, pass through
			out = append(out, seq...)
			i = j + 1
			continue
		}

		// Translate to legacy bytes
		if msg.Alt {
			out = append(out, 0x1b)
		}
		switch msg.Type {
		case tea.KeyEnter:
			out = append(out, '\r')
		case tea.KeyTab:
			out = append(out, '\t')
		case tea.KeyShiftTab:
			out = append(out, []byte("\x1b[Z")...)
		case tea.KeyEsc:
			out = append(out, 0x1b)
		case tea.KeyBackspace:
			out = append(out, 127)
		case tea.KeySpace:
			out = append(out, ' ')
		case tea.KeyRunes:
			for _, r := range msg.Runes {
				out = append(out, []byte(string(r))...)
			}
		default:
			// Unknown mapped type, pass original sequence through
			out = append(out, seq...)
		}

		i = j + 1
	}

	c.inBuf = append(c.inBuf[:0], c.inBuf[i:]...)
	return out
}

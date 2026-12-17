package termtext

import (
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file holds the escape-sequence filter shared by every function that
// prints text a remote (or any other party) chose: CleanField for one decoded
// field, CleanText for a block of plain text, CleanKeepSGR for a coloured
// pane preview and Writer for a stream.
//
// Unlike Clean, which drops only the control characters, the filter drops an
// escape sequence WHOLE: "\x1b[2J" goes, not just its ESC, so its body does
// not stay on screen as "[2J" junk. It knows:
//
//   - CSI: ESC [ (or the C1 CSI, U+009B or a raw 0x9b byte), parameter and
//     intermediate bytes 0x20-0x3f, a final byte 0x40-0x7e;
//   - control strings: OSC, DCS, SOS, PM, APC (ESC ] P X ^ _, or their C1
//     forms), ended by BEL, ST (ESC \ or U+009C), or a newline; an
//     unterminated one does not swallow the lines after it. OSC 8 hyperlinks
//     are such strings: opener and closer both go, the link text between
//     them is ordinary text and stays;
//   - nF escapes (intermediates 0x20-0x2f then a final 0x30-0x7e) and
//     two-character escapes (ESC 0x30-0x7e).
//
// An ESC followed by anything else loses only the ESC. CAN and SUB abort a
// sequence, as terminals do. A sequence cut by the end of the input is
// dropped.
//
// Outside sequences the filter keeps printable text, newline and tab, turns
// CR into a newline (CRLF is one newline), so a remote's "\r" progress
// redraws stay readable line by line but can never move the cursor back over
// text printed before them, and drops every other control character (C0,
// DEL, C1), the bidi formatting characters and the invisible separators.
// Invalid UTF-8 bytes become U+FFFD, except raw 8-bit C1 bytes (0x80-0x9f),
// which are controls to a terminal that honours 8-bit controls: those are
// read as the control they name (0x9b starts a CSI) and dropped.

type filterState uint8

const (
	stGround    filterState = iota
	stEsc                   // after ESC
	stCSI                   // inside a CSI
	stString                // inside a control string (OSC, DCS, SOS, PM, APC)
	stStringEsc             // ESC inside a control string: ST if "\" follows
	stNF                    // inside an nF escape
)

// maxSGR bounds the CSI bytes buffered while deciding whether a CSI is an
// SGR to keep. A longer one is dropped (no real SGR is that long).
const maxSGR = 64

type filter struct {
	keepSGR bool
	// frame is CleanFrame's mode: CR is dropped instead of becoming a
	// newline (a frame's rows are fixed), and a kept SGR may be longer.
	frame bool
	state filterState
	// seq is the CSI so far (ESC [ params) when keepSGR; nil once it can
	// no longer be a kept SGR.
	seq      []byte
	seqIsSGR bool
	// utf is a UTF-8 sequence cut by the end of a write.
	utf []byte
	// cr is a CR not yet emitted: a newline, or nothing if LF follows.
	cr  bool
	out []byte
}

// feed filters p, appending to f.out.
func (f *filter) feed(p []byte) {
	for i := 0; i < len(p); i++ {
		f.byte(p[i])
	}
}

// finish ends the input: a pending CR is a newline, a cut UTF-8 sequence is
// U+FFFD per byte (shown, not silently lost), a cut escape sequence is
// dropped.
func (f *filter) finish() {
	if f.state == stString {
		f.utf = nil
	}
	if len(f.utf) > 0 {
		for range f.utf {
			f.out = append(f.out, "�"...)
		}
		f.utf = nil
	}
	f.flushCR()
	f.state = stGround
	f.seq = nil
}

func (f *filter) flushCR() {
	if f.cr {
		f.cr = false
		f.out = append(f.out, '\n')
	}
}

func (f *filter) byte(c byte) {
	switch f.state {
	case stGround:
		f.ground(c)
	case stEsc:
		switch {
		case c == '[':
			f.state = stCSI
			f.startSeq(true)
			if f.seq != nil {
				f.seq = append(f.seq, 0x1b, '[')
			}
		case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_':
			f.state = stString
		case c >= 0x20 && c <= 0x2f:
			f.state = stNF
		case c >= 0x30 && c <= 0x7e:
			f.state = stGround
		case c == 0x18 || c == 0x1a:
			f.state = stGround
		default:
			// Not an escape: only the ESC goes.
			f.state = stGround
			f.ground(c)
		}
	case stCSI:
		switch {
		case c >= 0x20 && c <= 0x3f:
			if f.seq != nil {
				if len(f.seq) >= f.sgrLimit() || !(c >= '0' && c <= '9' || c == ';' || c == ':') {
					f.seq = nil
				} else {
					f.seq = append(f.seq, c)
				}
			}
		case c >= 0x40 && c <= 0x7e:
			if f.keepSGR && f.seq != nil && f.seqIsSGR && c == 'm' {
				f.flushCR()
				f.out = append(f.out, f.seq...)
				f.out = append(f.out, 'm')
			}
			f.state = stGround
			f.seq = nil
		case c == 0x18 || c == 0x1a:
			f.state = stGround
			f.seq = nil
		default:
			// A CSI broken by a control or a non-ASCII byte: drop what came
			// so far, read c as text.
			f.state = stGround
			f.seq = nil
			f.ground(c)
		}
	case stString:
		f.inString(c)
	case stStringEsc:
		if c == '\\' {
			f.state = stGround
			return
		}
		// ESC ends the string and starts a new escape.
		f.state = stEsc
		f.byte(c)
	case stNF:
		switch {
		case c >= 0x20 && c <= 0x2f:
		case c >= 0x30 && c <= 0x7e:
			f.state = stGround
		case c == 0x18 || c == 0x1a:
			f.state = stGround
		default:
			f.state = stGround
			f.ground(c)
		}
	}
}

func (f *filter) startSeq(sgrPossible bool) {
	f.seq = nil
	f.seqIsSGR = false
	if f.keepSGR && sgrPossible {
		f.seq = make([]byte, 0, 16)
		f.seqIsSGR = true
	}
}

// inString handles one byte inside an OSC/DCS/SOS/PM/APC control string.
// UTF-8 runes are decoded so continuation bytes equal to 0x9c do not terminate
// the string early, while both UTF-8 U+009C and raw 8-bit 0x9c still act as ST.
func (f *filter) inString(c byte) {
	if len(f.utf) == 0 && c < utf8.RuneSelf {
		switch c {
		case 0x07, 0x18, 0x1a:
			f.state = stGround
		case 0x1b:
			f.state = stStringEsc
		case '\n':
			f.state = stGround
			f.ground(c)
		}
		return
	}
	f.utf = append(f.utf, c)
	if !utf8.FullRune(f.utf) {
		return
	}
	r, size := utf8.DecodeRune(f.utf)
	if r == utf8.RuneError && size == 1 {
		bad := f.utf[0]
		rest := append([]byte(nil), f.utf[1:]...)
		f.utf = f.utf[:0]
		if bad == 0x9c {
			f.state = stGround
		}
		for _, b := range rest {
			f.byte(b)
		}
		return
	}
	f.utf = f.utf[:0]
	if r == 0x9c {
		f.state = stGround
	}
}

// ground handles one byte outside any escape sequence.
func (f *filter) ground(c byte) {
	if len(f.utf) == 0 && c < utf8.RuneSelf {
		f.ascii(c)
		return
	}
	f.utf = append(f.utf, c)
	if !utf8.FullRune(f.utf) {
		return
	}
	r, size := utf8.DecodeRune(f.utf)
	if r == utf8.RuneError && size == 1 {
		bad := f.utf[0]
		rest := append([]byte(nil), f.utf[1:]...)
		f.utf = f.utf[:0]
		f.invalid(bad)
		for _, b := range rest {
			f.byte(b)
		}
		return
	}
	f.utf = f.utf[:0]
	f.rune(r, f.utfBytes(r))
}

func (f *filter) utfBytes(r rune) []byte {
	var b [utf8.UTFMax]byte
	n := utf8.EncodeRune(b[:], r)
	return b[:n]
}

func (f *filter) ascii(c byte) {
	switch {
	case c == '\r':
		if f.frame {
			return
		}
		f.flushCR()
		f.cr = true
	case c == '\n':
		f.cr = false
		f.out = append(f.out, '\n')
	case c == '\t':
		f.flushCR()
		f.out = append(f.out, '\t')
	case c == 0x1b:
		f.state = stEsc
	case c < 0x20 || c == 0x7f:
		// other C0 controls and DEL: dropped
	default:
		f.flushCR()
		f.out = append(f.out, c)
	}
}

// c1 starts the sequence a C1 control introduces (CSI, a control string) or
// drops it.
func (f *filter) c1(r rune) {
	switch r {
	case 0x9b:
		f.state = stCSI
		f.startSeq(false)
	case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
		f.state = stString
	}
}

// invalid handles a byte that is not valid UTF-8.
func (f *filter) invalid(b byte) {
	if b >= 0x80 && b <= 0x9f {
		f.c1(rune(b))
		return
	}
	f.flushCR()
	f.out = append(f.out, "�"...)
}

func (f *filter) rune(r rune, enc []byte) {
	switch {
	case r >= 0x80 && r <= 0x9f:
		f.c1(r)
	case unicode.IsControl(r) || isBidiControl(r) || isInvisibleSeparator(r):
	default:
		f.flushCR()
		f.out = append(f.out, enc...)
	}
}

// maxFrameSGR bounds a kept SGR in a frame. The deck's own styles can stack
// several attributes and two 24-bit colours into one sequence, so it is
// looser than maxSGR; a longer one is still dropped.
const maxFrameSGR = 256

func (f *filter) sgrLimit() int {
	if f.frame {
		return maxFrameSGR
	}
	return maxSGR
}

func run(s string, keepSGR bool) string {
	f := filter{keepSGR: keepSGR, out: make([]byte, 0, len(s))}
	f.feed([]byte(s))
	f.finish()
	return string(f.out)
}

// CleanText makes a block of plain text safe to print: escape sequences go
// whole, newlines and tabs stay, CR becomes a newline, other controls and the
// bidi and invisible characters go. Use it for remote stderr or stdout shown
// in an error, and any other multi-line text someone else chose.
func CleanText(s string) string { return run(s, false) }

// CleanLines is CleanText with leading and trailing blank space trimmed, for
// text wrapped into an error message.
func CleanLines(s string) string { return strings.TrimSpace(CleanText(s)) }

// CleanKeepSGR is CleanText that keeps SGR sequences (ESC [ digits ; : m:
// colours and text attributes), for captured pane content shown as a
// coloured preview. Every other sequence goes whole, OSC 8 hyperlinks
// included (their link text stays).
func CleanKeepSGR(s string) string {
	if isPlainLine(s) {
		return s // nothing to filter: no allocation
	}
	return run(s, true)
}

// CleanField makes one decoded field (a title, a status, a version, an error
// string) safe to print on one line: escape sequences go whole, then Clean
// drops what is left of the controls, line breaks included.
func CleanField(s string) string {
	if isPlainLine(s) {
		return s
	}
	return Clean(run(s, false))
}

// CleanFrame is the last step before a whole rendered TUI frame reaches the
// terminal: it keeps printable text, newlines, tabs and SGR sequences
// (colours and attributes, ESC [ digits ; : m) and drops every other escape
// sequence whole (OSC 52 clipboard writes, OSC 8 links, cursor moves, DCS,
// their C1 forms) along with CR, BEL, a bare ESC and every other control,
// bidi and invisible character, exactly as CleanKeepSGR does except that CR
// goes (a frame's row count is fixed). Escapes the renderer needs beyond SGR
// must be added after it.
//
// It reads the frame once. A frame with nothing to drop, the normal case, is
// returned as is without allocating; otherwise the filter takes over at the
// first byte that needs it, and the clean prefix is copied, not re-read.
func CleanFrame(s string) string {
	i := frameDirtyAt(s)
	if i < 0 {
		return s
	}
	f := filter{keepSGR: true, frame: true, out: make([]byte, 0, len(s))}
	f.out = append(f.out, s[:i]...)
	for ; i < len(s); i++ {
		f.byte(s[i])
	}
	f.finish()
	return string(f.out)
}

// frameDirtyAt returns the index of the first byte CleanFrame would change,
// or -1. The index is always the start of a character or of an escape
// sequence, where the filter is in its ground state, so the filter can start
// there.
func frameDirtyAt(s string) int {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 0x20 && c < 0x7f, c == '\n', c == '\t':
		case c == 0x1b:
			// Only a complete SGR the filter would keep is clean.
			j := i + 2
			if j > len(s) || s[i+1] != '[' {
				return i
			}
			for j < len(s) && j-i < maxFrameSGR && (s[j] >= '0' && s[j] <= '9' || s[j] == ';' || s[j] == ':') {
				j++
			}
			if j >= len(s) || s[j] != 'm' || j-i > maxFrameSGR {
				return i
			}
			i = j
		case c < 0x80:
			return i // C0 control, DEL
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				return i
			}
			if unicode.IsControl(r) || isBidiControl(r) || isInvisibleSeparator(r) {
				return i
			}
			i += size - 1
		}
	}
	return -1
}

// isPlainLine reports text with nothing to filter: printable ASCII only.
func isPlainLine(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

// Writer is the filter as a stream: what it writes to the underlying writer
// is what CleanText would make of everything written to it, whatever the
// write boundaries. Close flushes what is held (a cut UTF-8 sequence, a
// trailing CR); it does not close the underlying writer.
type Writer struct {
	w io.Writer
	f filter
}

// NewWriter returns a Writer that filters into w.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// Write filters p. It reports len(p) on success: every input byte was
// consumed, though not all reach w.
func (w *Writer) Write(p []byte) (int, error) {
	w.f.out = w.f.out[:0]
	w.f.feed(p)
	if len(w.f.out) > 0 {
		if _, err := w.w.Write(w.f.out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Close writes out what the filter still holds.
func (w *Writer) Close() error {
	w.f.out = w.f.out[:0]
	w.f.finish()
	if len(w.f.out) > 0 {
		_, err := w.w.Write(w.f.out)
		return err
	}
	return nil
}

// Safe reports whether s needs no cleaning to print on one line. Use it to
// refuse a remote value that names something (a group path, an account slot)
// rather than rewrite it into a different name.
func Safe(s string) bool { return CleanField(s) == s }

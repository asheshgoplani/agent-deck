package send

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Codex's MAX_USER_INPUT_TEXT_CHARS, in
// codex-rs/protocol/src/user_input.rs, limits a whole input rather than a
// single line. Count Unicode code points in the normalized text that will
// reach the composer, including any sender envelope.
const codexMaxInputChars = 1 << 20

// ErrCodexInputTooLong identifies a refusal that cannot succeed on retry
// with the same body.
var ErrCodexInputTooLong = errors.New("Codex input is too long")

func codexInputRefusal(message string) error {
	chars := utf8.RuneCountInString(tmux.MessageText(message))
	if chars > codexMaxInputChars {
		return fmt.Errorf("%w: %d characters, maximum %d; shorten the message or send a file reference",
			ErrCodexInputTooLong, chars, codexMaxInputChars)
	}
	return nil
}

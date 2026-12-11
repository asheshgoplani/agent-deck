package tmux

import (
	"strings"
	"testing"
)

// TestKeySenderWriteCmd_RefusesLineBreak covers the second barrier: a line
// that still holds CR or LF after quoting is never written.
func TestKeySenderWriteCmd_RefusesLineBreak(t *testing.T) {
	k := &localKeySender{target: "t"}
	for _, verb := range []string{"send-keys\nrun-shell x", "send-keys\r"} {
		if err := k.writeCmd(verb, "a"); err == nil || !strings.Contains(err.Error(), "line break") {
			t.Errorf("writeCmd(%q): err = %v, want a line-break refusal", verb, err)
		}
	}
}

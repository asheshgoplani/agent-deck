package remotechat

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// Stage 4 round-3 review follow-ups (#3404).

// Zero-width runes have no display width: the status error is bounded in
// runes too, so a remote's error answer cannot make every frame huge.
func TestEngineStatusErrBoundsZeroWidth(t *testing.T) {
	f := newFakeRemote()
	f.tlErr = fmt.Errorf("remote: a%s: %w", strings.Repeat("́", 1<<20), errRemoteAnswer)
	_, e := startTest(t, f)
	waitFor(t, "error", func() bool { return e.Status().Err != "" })
	if n := utf8.RuneCountInString(e.Status().Err); n > 4*maxStatusErr {
		t.Fatalf("status error holds %d runes", n)
	}
}

// An old remote is told by Status.Unsupported (the Chat view's banner);
// it is not also an error line.
func TestEngineOldRemoteIsNoStatusErr(t *testing.T) {
	f := newFakeRemote()
	f.tlErr = ErrUnsupported
	_, e := startTest(t, f)
	waitFor(t, "unsupported status", func() bool { return e.Status().Unsupported })
	if st := e.Status(); st.Err != "" {
		t.Fatalf("Err = %q beside the unsupported status", st.Err)
	}
}

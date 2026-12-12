package remotechat

import (
	"errors"
	"testing"
)

// The status line says when the remote is too old for Chat mode, so the
// view can explain and offer Terminal (#3404 stage 4); it clears once a
// read works again.
func TestEngineStatusReportsUnsupported(t *testing.T) {
	f := newFakeRemote()
	f.tlErr = ErrUnsupported
	_, e := startTest(t, f)
	waitFor(t, "unsupported status", func() bool { return e.Status().Unsupported })
	if st := e.Status(); st.Offline {
		t.Fatalf("an old remote is not offline: %+v", st)
	}
	f.mu.Lock()
	f.tlErr = nil
	f.mu.Unlock()
	waitFor(t, "unsupported cleared", func() bool { return !e.Status().Unsupported })

	f2 := newFakeRemote()
	f2.tlErr = errors.New("ssh: connection reset")
	_, e2 := startTest(t, f2)
	waitFor(t, "offline status", func() bool { return e2.Status().Offline })
	if e2.Status().Unsupported {
		t.Fatal("a link failure must not read as an old remote")
	}
}

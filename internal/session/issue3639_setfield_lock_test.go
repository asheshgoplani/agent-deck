package session

import "testing"

// SetField writes the fields that readers holding Instance.mu read (Tool and
// Command via displayToolLocked, the title, path and others) under the write
// lock, as SetTitleThreadSafe does. A web or CLI edit runs on another
// goroutine than the TUI's lock-holding readers. Clean under -race (#3639).
func TestIssue3639_SetFieldWritesUnderInstanceLock(t *testing.T) {
	inst := NewInstanceWithTool("lock probe", t.TempDir(), "claude")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 200 {
			tool, cmd := "opencode2", "opencode2"
			if i%2 == 1 {
				tool, cmd = "codex", "codex --x"
			}
			for _, fv := range [][2]string{
				{FieldTool, tool},
				{FieldCommand, cmd},
				{FieldNotes, cmd},
				{FieldWrapper, cmd},
			} {
				if _, _, err := SetField(inst, fv[0], fv[1], nil); err != nil {
					t.Errorf("SetField(%s): %v", fv[0], err)
					return
				}
			}
		}
	}()
	for {
		select {
		case <-done:
			return
		default:
		}
		_, _, _, _ = inst.TryLabelsThreadSafe()
		_ = inst.DisplayToolThreadSafe()
	}
}

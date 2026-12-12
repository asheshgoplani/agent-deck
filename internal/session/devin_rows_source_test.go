package session

import (
	"errors"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/recall/query"
)

// TestLiveRowsSource_Devin: a local Devin instance reads its conversation
// from Devin's store under the session id it recorded, and only that id.
func TestLiveRowsSource_Devin(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	tests := []struct {
		name    string
		inst    *Instance
		wantErr bool
	}{
		{name: "recorded id", inst: &Instance{ID: "deck-1", Title: "d", Tool: "devin", ProjectPath: "/tmp/p", DevinSessionID: "sess-1"}},
		// No discovery fallback: the newest same-directory session could be
		// another instance's conversation.
		{name: "no id recorded", inst: &Instance{ID: "deck-1", Title: "d", Tool: "devin", ProjectPath: "/tmp/p"}, wantErr: true},
		{name: "remote", inst: &Instance{ID: "deck-1", Title: "d", Tool: "devin", ProjectPath: "/tmp/p", DevinSessionID: "sess-1", SSHHost: "box"}, wantErr: true},
		{name: "sandboxed", inst: &Instance{ID: "deck-1", Title: "d", Tool: "devin", ProjectPath: "/tmp/p", DevinSessionID: "sess-1", Sandbox: &SandboxConfig{Enabled: true}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, sess, err := LiveRowsSource(tt.inst, nil)
			if tt.wantErr {
				if !errors.Is(err, ErrNoNativeTranscript) {
					t.Fatalf("err = %v, want ErrNoNativeTranscript", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if src.Harness != query.DevinHarness || src.Path != dbPath || src.NativeID != "sess-1" {
				t.Errorf("source = %+v", src)
			}
			if sess.ID != "deck-1" || sess.Harness != query.DevinHarness || sess.NativeID != "sess-1" || sess.Path != dbPath || sess.Cwd != "/tmp/p" {
				t.Errorf("session = %+v", sess)
			}
		})
	}
}

// TestDevinTranscriptSourceReadsBindingOnce: the recorded id is read once,
// under devinMu, and that value is both checked and returned. A rebind
// racing the read cannot return an id the check never saw (or trip -race).
func TestDevinTranscriptSourceReadsBindingOnce(t *testing.T) {
	withDevinFixtureDB(t)
	inst := &Instance{ID: "deck-1", Title: "d", Tool: "devin", ProjectPath: "/tmp/p", DevinSessionID: "sess-1"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2000; i++ {
			inst.devinMu.Lock()
			if i%2 == 0 {
				inst.DevinSessionID = " sess-2 "
			} else {
				inst.DevinSessionID = "sess-1"
			}
			inst.devinMu.Unlock()
		}
	}()
	for i := 0; i < 2000; i++ {
		_, sid, err := devinTranscriptSource(inst)
		if err != nil || (sid != "sess-1" && sid != "sess-2") {
			t.Fatalf("devinTranscriptSource = %q, %v", sid, err)
		}
	}
	<-done
}

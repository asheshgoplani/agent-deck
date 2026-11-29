package triggers

import "testing"

// A remote row's target.session_id is a key: one outside the session-ID
// charset is refused (row dropped), never kept or rewritten. An empty one
// means the target did not resolve on the remote and is kept.
func TestView_CleanRemoteRefusesMalformedTargetSessionID(t *testing.T) {
	for _, tc := range []struct {
		id   string
		keep bool
	}{
		{"sess-1", true},
		{"abc.def:2", true},
		{"a_b-C.9:z", true},
		{"", true},
		{"bad id", false},
		{"abc;rm", false},
		{"abc$(x)", false},
		{"a/b", false},
		{"abc⁠", false},
		{string(make([]byte, 129)), false},
	} {
		v := View{ID: "cron:job", Target: Target{SessionID: tc.id}}
		if got := v.CleanRemote(); got != tc.keep {
			t.Errorf("CleanRemote(session_id %q) = %v, want %v", tc.id, got, tc.keep)
		}
		if tc.keep && v.Target.SessionID != tc.id {
			t.Errorf("session_id %q rewritten to %q", tc.id, v.Target.SessionID)
		}
	}
	long := make([]byte, 128)
	for i := range long {
		long[i] = 'a'
	}
	if v := (View{ID: "cron:job", Target: Target{SessionID: string(long)}}); !v.CleanRemote() {
		t.Errorf("128-char session_id refused, want kept")
	}
	if v := (View{ID: "cron:job", Target: Target{SessionID: string(long) + "a"}}); v.CleanRemote() {
		t.Errorf("129-char session_id kept, want refused")
	}
}

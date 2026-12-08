package tmux

import (
	"context"
	"errors"
	"testing"
)

func publishOnlyOtherSocketForTest(t *testing.T, keepOthers bool) {
	t.Helper()
	mergeAndPublishSocketPaneCaches(map[string]SocketPaneRefreshResult{
		"sock-other": {Sessions: map[string]int64{"sess_other": 1}},
	}, keepOthers, false)
}

func TestDefaultSocketListing_RetainedEntryIsNoProof(t *testing.T) {
	t.Cleanup(invalidateSessionAndPaneCaches)
	invalidateSessionAndPaneCaches()

	mergeAndPublishSocketPaneCaches(map[string]SocketPaneRefreshResult{
		DefaultSocketName(): {Sessions: map[string]int64{"sess_default": 1}},
	}, true, false)
	if _, fresh := defaultSocketListingFromCache("sess_missing"); !fresh {
		t.Fatal("a refresh that listed the default socket must prove absence")
	}

	publishOnlyOtherSocketForTest(t, true)

	if exists, _ := sessionExistsFromCache("sess_default"); !exists {
		t.Fatal("the retained default-socket entry must still be merged into the cache")
	}
	if _, fresh := defaultSocketListingFromCache("sess_missing"); fresh {
		t.Fatal("a refresh of another socket republished a retained default-socket listing as fresh proof")
	}
}

var defaultSocketProofCases = []struct {
	name         string
	listedSocket func() string
	proof        bool
}{
	{"another socket only", func() string { return "sock-other" }, false},
	{"default socket listed without the session", DefaultSocketName, true},
}

func publishListingForTest(t *testing.T, socket string) {
	t.Helper()
	mergeAndPublishSocketPaneCaches(map[string]SocketPaneRefreshResult{
		socket: {Sessions: map[string]int64{"sess_listed": 1}},
	}, false, false)
}

func TestAbsentFromCache_NeedsDefaultSocketListing(t *testing.T) {
	for _, tc := range defaultSocketProofCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(invalidateSessionAndPaneCaches)
			invalidateSessionAndPaneCaches()
			publishListingForTest(t, tc.listedSocket())

			s := &Session{Name: "agentdeck_unlisted", SocketName: DefaultSocketName()}
			if got := s.AbsentFromCache(); got != tc.proof {
				t.Fatalf("AbsentFromCache() = %v, want %v", got, tc.proof)
			}
		})
	}
}

func TestPrimePaneCaptures_SkipNeedsDefaultSocketListing(t *testing.T) {
	for _, tc := range defaultSocketProofCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(invalidateSessionAndPaneCaches)
			invalidateSessionAndPaneCaches()
			publishListingForTest(t, tc.listedSocket())

			calls := 0
			withCaptureBatchRun(t, fakeCaptureBatch(t, nil, &calls))
			sessions := batchSessions(2, DefaultSocketName())
			want := len(sessions)
			if tc.proof {
				want = 0
			}
			if got := PrimePaneCaptures(sessions); got != want {
				t.Fatalf("primed %d of %d unlisted default-socket sessions, want %d", got, len(sessions), want)
			}
		})
	}
}

// A tick whose default-socket pipe fails keeps that socket's last listing, which proves no absence.
func TestRefreshSessionAndPaneCaches_FailedDefaultPipeIsNoProof(t *testing.T) {
	oldPM := GetPipeManager()
	t.Cleanup(func() {
		SetPipeManager(oldPM)
		invalidateSessionAndPaneCaches()
	})
	invalidateSessionAndPaneCaches()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pm := NewPipeManager(ctx, nil)
	defaultFails := false
	pipeDefault := newFakeControlPipe("sess_default", DefaultSocketName(), func(string) commandResponse {
		if defaultFails {
			return commandResponse{err: errors.New("default pipe timeout")}
		}
		return commandResponse{output: "sess_default|1700000100|claude|0|0|0|default\n"}
	})
	pipeOther := newFakeControlPipe("sess_other", "sock-other", func(string) commandResponse {
		return commandResponse{output: "sess_other|1700000200|claude|0|0|0|other\n"}
	})
	pm.mu.Lock()
	pm.pipes["sess_default"] = pipeDefault
	pm.pipes["sess_other"] = pipeOther
	pm.mu.Unlock()
	SetPipeManager(pm)

	RefreshSessionAndPaneCaches()
	if _, fresh := defaultSocketListingFromCache("sess_missing"); !fresh {
		t.Fatal("a tick that listed the default socket must prove absence")
	}

	defaultFails = true
	RefreshSessionAndPaneCaches()

	if exists, _ := sessionExistsFromCache("sess_default"); !exists {
		t.Fatal("the failed default socket's still-fresh entry must stay merged")
	}
	if _, fresh := defaultSocketListingFromCache("sess_missing"); fresh {
		t.Fatal("a tick whose default-socket pipe failed published its retained listing as fresh proof")
	}
}

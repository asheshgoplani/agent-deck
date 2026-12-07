package tmux

import (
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

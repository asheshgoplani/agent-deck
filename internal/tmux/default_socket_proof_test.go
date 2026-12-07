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

func TestAbsentFromCache_NeedsDefaultSocketListing(t *testing.T) {
	t.Cleanup(invalidateSessionAndPaneCaches)
	invalidateSessionAndPaneCaches()
	publishOnlyOtherSocketForTest(t, false)

	s := &Session{Name: "agentdeck_unlisted", SocketName: DefaultSocketName()}
	if s.AbsentFromCache() {
		t.Fatal("AbsentFromCache() = true from a cache filled by another socket only")
	}
}

func TestPrimePaneCaptures_SkipNeedsDefaultSocketListing(t *testing.T) {
	t.Cleanup(invalidateSessionAndPaneCaches)
	invalidateSessionAndPaneCaches()
	publishOnlyOtherSocketForTest(t, false)

	calls := 0
	withCaptureBatchRun(t, fakeCaptureBatch(t, nil, &calls))
	sessions := batchSessions(2, DefaultSocketName())
	if got := PrimePaneCaptures(sessions); got != len(sessions) {
		t.Fatalf("primed %d of %d default-socket sessions a cache filled by another socket never listed", got, len(sessions))
	}
}

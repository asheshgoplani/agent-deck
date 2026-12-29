package web

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

type fakeRevisionStorage struct {
	revision int64
	profile  string
}

func (f *fakeRevisionStorage) LoadWithGroups() ([]*session.Instance, []*session.GroupData, error) {
	return nil, nil, nil
}
func (f *fakeRevisionStorage) GetUpdatedAt() (time.Time, error) {
	return time.Unix(0, f.revision), nil
}
func (f *fakeRevisionStorage) Close() error    { return nil }
func (f *fakeRevisionStorage) Profile() string { return f.profile }

func TestLiveStateFingerprint_TracksRevisionAndHookState(t *testing.T) {
	baseHook := &session.HookStatus{
		Status:     "waiting",
		SessionID:  "claude-1",
		Event:      "Stop",
		UpdatedAt:  time.Unix(1700000000, 0),
		ReceivedAt: time.Unix(1700000000, 123),
	}
	base := map[string]*session.HookStatus{"sess-1": baseHook}
	baseFP := liveStateFingerprint(1, base)
	if baseFP == "" {
		t.Fatal("empty fingerprint")
	}
	if got := liveStateFingerprint(1, map[string]*session.HookStatus{"sess-1": baseHook}); got != baseFP {
		t.Fatalf("same state changed fingerprint: %q != %q", got, baseFP)
	}
	if got := liveStateFingerprint(2, base); got == baseFP {
		t.Fatal("storage revision change did not change fingerprint")
	}
	changedStatus := &session.HookStatus{}
	*changedStatus = *baseHook
	changedStatus.Status = "running"
	if got := liveStateFingerprint(1, map[string]*session.HookStatus{"sess-1": changedStatus}); got == baseFP {
		t.Fatal("hook status change did not change fingerprint")
	}
	changedUpdated := *baseHook
	changedUpdated.UpdatedAt = baseHook.UpdatedAt.Add(time.Second)
	if got := liveStateFingerprint(1, map[string]*session.HookStatus{"sess-1": &changedUpdated}); got == baseFP {
		t.Fatal("hook updated_at change did not change fingerprint")
	}
	added := map[string]*session.HookStatus{"sess-1": baseHook, "sess-2": changedStatus}
	if got := liveStateFingerprint(1, added); got == baseFP {
		t.Fatal("added hook record did not change fingerprint")
	}
}

func TestSessionDataServiceLiveStateFingerprint(t *testing.T) {
	store := &fakeRevisionStorage{revision: 10, profile: "p"}
	hooks := map[string]*session.HookStatus{
		"sess-1": {
			Status:     "waiting",
			SessionID:  "claude-1",
			Event:      "Stop",
			UpdatedAt:  time.Unix(1700000000, 0),
			ReceivedAt: time.Unix(1700000000, 0),
		},
	}
	svc := NewSessionDataService("p")
	svc.openStorage = func(profile string) (storageLoader, error) {
		return store, nil
	}
	svc.loadHookStatuses = func() map[string]*session.HookStatus { return hooks }

	first, err := svc.LiveStateFingerprint()
	if err != nil || first == "" {
		t.Fatalf("first fingerprint = %q, %v", first, err)
	}
	second, err := svc.LiveStateFingerprint()
	if err != nil || second != first {
		t.Fatalf("same state fingerprint = %q, %v; want %q", second, err, first)
	}

	// A hook file/status change (the common waiting -> running transition)
	// changes the fingerprint without any persisted revision change.
	hooks["sess-1"] = &session.HookStatus{
		Status:     "running",
		SessionID:  "claude-1",
		Event:      "UserPromptSubmit",
		UpdatedAt:  time.Unix(1700000010, 0),
		ReceivedAt: time.Unix(1700000010, 0),
	}
	changed, err := svc.LiveStateFingerprint()
	if err != nil || changed == first {
		t.Fatalf("hook change fingerprint = %q, %v; want different from %q", changed, err, first)
	}

	// An external persisted mutation changes the storage revision and the
	// fingerprint even with unchanged hooks.
	store.revision = 11
	changedRevision, err := svc.LiveStateFingerprint()
	if err != nil || changedRevision == changed {
		t.Fatalf("revision change fingerprint = %q, %v; want different from %q", changedRevision, err, changed)
	}
}

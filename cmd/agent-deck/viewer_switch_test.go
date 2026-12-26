package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// fakeViewerDriver is a viewerDriver over fake tmux clients: viewers are
// keyed by "socket|session" ("socket|" for a server-wide listing) and every
// mutating call is recorded in order.
type fakeViewerDriver struct {
	viewers map[string][]tmux.Viewer
	listErr error
	lists   []string
	calls   []string
	// onDetach runs inside detachClient, to observe state at that moment.
	onDetach func()
}

func (f *fakeViewerDriver) viewersOf(socket, sessionName string) ([]tmux.Viewer, error) {
	key := socket + "|" + sessionName
	f.lists = append(f.lists, key)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.viewers[key], nil
}

func (f *fakeViewerDriver) switchClient(socket, client, target string) error {
	f.calls = append(f.calls, fmt.Sprintf("switch %s %s %s", socket, client, target))
	return nil
}

func (f *fakeViewerDriver) detachClient(socket, client string) error {
	if f.onDetach != nil {
		f.onDetach()
	}
	f.calls = append(f.calls, fmt.Sprintf("detach %s %s", socket, client))
	return nil
}

func (f *fakeViewerDriver) replaceClient(socket, client string, argv []string) error {
	f.calls = append(f.calls, fmt.Sprintf("replace %s %s %s", socket, client, strings.Join(argv, " ")))
	return nil
}

func (f *fakeViewerDriver) ack(sessionID string) {
	f.calls = append(f.calls, "ack "+sessionID)
}

const viewerTestUser = "alice"

func fakeViewer(tty, user string, activity int64, pid int) tmux.Viewer {
	return tmux.Viewer{Name: tty, TTY: tty, Width: 80, Height: 24, Activity: time.Unix(activity, 0), User: user, PID: pid}
}

func baseViewerRequest() viewerSwitchRequest {
	return viewerSwitchRequest{
		ViewerSocket:  "agent-deck",
		ViewerSession: "agentdeck_S",
		TargetID:      "x-1",
		TargetSocket:  "agent-deck",
		TargetSession: "agentdeck_X",
		User:          viewerTestUser,
		AttachArgv:    []string{"/bin/agent-deck", "-p", "default", "session", "attach", "x-1"},
	}
}

func TestViewerSwitch_SameSocketDecisions(t *testing.T) {
	// Three clients on one server, each on another session: only S's viewer
	// may move.
	threeSessions := map[string][]tmux.Viewer{
		"agent-deck|agentdeck_S": {fakeViewer("/dev/pts/2", viewerTestUser, 100, 12)},
		"agent-deck|agentdeck_A": {fakeViewer("/dev/pts/1", viewerTestUser, 300, 11)},
		"agent-deck|agentdeck_B": {fakeViewer("/dev/pts/3", viewerTestUser, 200, 13)},
	}
	tests := []struct {
		name       string
		viewers    map[string][]tmux.Viewer
		stopped    bool
		wantStatus string
		wantVia    string
		wantClient string
		wantCalls  []string
		wantLists  int
	}{
		{
			name:       "three clients, only the viewer of S moves",
			viewers:    threeSessions,
			wantStatus: viewerStatusSwitched, wantVia: viewerViaTerminal, wantClient: "/dev/pts/2",
			wantCalls: []string{"switch agent-deck /dev/pts/2 agentdeck_X", "ack x-1"},
			wantLists: 1,
		},
		{
			name:       "nobody views S",
			viewers:    map[string][]tmux.Viewer{"agent-deck|agentdeck_A": {fakeViewer("/dev/pts/1", viewerTestUser, 300, 11)}},
			wantStatus: viewerStatusNoViewer, wantVia: switchViaNone,
			wantLists: 1,
		},
		{
			name: "two viewers of S, the most recent moves",
			viewers: map[string][]tmux.Viewer{"agent-deck|agentdeck_S": {
				fakeViewer("/dev/pts/4", viewerTestUser, 100, 14),
				fakeViewer("/dev/pts/5", viewerTestUser, 500, 15),
				fakeViewer("/dev/pts/6", viewerTestUser, 200, 16),
			}},
			wantStatus: viewerStatusSwitched, wantVia: viewerViaTerminal, wantClient: "/dev/pts/5",
			wantCalls: []string{"switch agent-deck /dev/pts/5 agentdeck_X", "ack x-1"},
			wantLists: 1,
		},
		{
			name: "other and unknown users are never picked, even when newer",
			viewers: map[string][]tmux.Viewer{"agent-deck|agentdeck_S": {
				fakeViewer("/dev/pts/7", "bob", 900, 17),
				fakeViewer("/dev/pts/8", "", 800, 18),
				fakeViewer("/dev/pts/9", viewerTestUser, 100, 19),
			}},
			wantStatus: viewerStatusSwitched, wantVia: viewerViaTerminal, wantClient: "/dev/pts/9",
			wantCalls: []string{"switch agent-deck /dev/pts/9 agentdeck_X", "ack x-1"},
			wantLists: 1,
		},
		{
			name: "only other and unknown users view S",
			viewers: map[string][]tmux.Viewer{"agent-deck|agentdeck_S": {
				fakeViewer("/dev/pts/7", "bob", 900, 17),
				fakeViewer("/dev/pts/8", "", 800, 18),
			}},
			wantStatus: viewerStatusNoViewer, wantVia: switchViaNone,
			wantLists: 1,
		},
		{
			name:       "S stopped: no_viewer without listing",
			viewers:    threeSessions,
			stopped:    true,
			wantStatus: viewerStatusNoViewer, wantVia: switchViaNone,
			wantLists: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			drv := &fakeViewerDriver{viewers: tc.viewers}
			req := baseViewerRequest()
			req.ViewerStopped = tc.stopped
			got, err := switchViewer(req, drv)
			if err != nil {
				t.Fatalf("switchViewer: %v", err)
			}
			want := viewerSwitchOutcome{Status: tc.wantStatus, Via: tc.wantVia, Client: tc.wantClient}
			if got != want {
				t.Fatalf("outcome = %+v, want %+v", got, want)
			}
			if !reflect.DeepEqual(drv.calls, tc.wantCalls) {
				t.Fatalf("calls = %q, want %q", drv.calls, tc.wantCalls)
			}
			if len(drv.lists) != tc.wantLists {
				t.Fatalf("listings = %q, want %d", drv.lists, tc.wantLists)
			}
			if tc.wantLists == 1 && drv.lists[0] != "agent-deck|agentdeck_S" {
				t.Fatalf("listed %q, want the viewers of S only", drv.lists[0])
			}
		})
	}
}

func TestViewerSwitch_ListErrorMovesNothing(t *testing.T) {
	drv := &fakeViewerDriver{listErr: errors.New("tmux timed out")}
	if _, err := switchViewer(baseViewerRequest(), drv); err == nil {
		t.Fatal("a failed listing must be an error")
	}
	if len(drv.calls) != 0 {
		t.Fatalf("calls = %q, want none", drv.calls)
	}
}

func TestViewerSwitch_TUISameSocket(t *testing.T) {
	drv := &fakeViewerDriver{viewers: map[string][]tmux.Viewer{
		"agent-deck|agentdeck_S": {fakeViewer("/dev/pts/2", viewerTestUser, 100, 4242)},
	}}
	req := baseViewerRequest()
	req.TUI, req.HasTUI = session.TUIAttach{Socket: "agent-deck", ClientPID: 4242}, true
	wrote := 0
	req.WriteAttachRequest = func() error { wrote++; return nil }

	got, err := switchViewer(req, drv)
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if got.Status != viewerStatusSwitched || got.Via != viewerViaTUI || got.Client != "/dev/pts/2" {
		t.Fatalf("outcome = %+v, want switched via tui on /dev/pts/2", got)
	}
	want := []string{"switch agent-deck /dev/pts/2 agentdeck_X", "ack x-1"}
	if !reflect.DeepEqual(drv.calls, want) {
		t.Fatalf("calls = %q, want %q", drv.calls, want)
	}
	if wrote != 0 {
		t.Fatalf("same-socket switch wrote %d attach requests, want 0", wrote)
	}
}

func TestViewerSwitch_TUICrossSocket_RequestBeforeDetach(t *testing.T) {
	db := newTempStateDB(t)
	now := time.Now().UnixNano()
	drv := &fakeViewerDriver{viewers: map[string][]tmux.Viewer{
		"|agentdeck_S": {
			fakeViewer("/dev/pts/2", viewerTestUser, 100, 4242), // the TUI's client
			fakeViewer("/dev/pts/3", viewerTestUser, 50, 77),    // another terminal on S
		},
	}}
	var rowAtDetach string
	drv.onDetach = func() { rowAtDetach, _ = session.ReadFocusRequest(db) }

	req := baseViewerRequest()
	req.ViewerSocket = "" // S on the default server, X on agent-deck
	req.TUI, req.HasTUI = session.TUIAttach{Socket: "", ClientPID: 4242}, true
	req.WriteAttachRequest = func() error { return session.WriteFocusRequestAttach(db, req.TargetID, now, true) }

	got, err := switchViewer(req, drv)
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if got.Status != viewerStatusSwitched || got.Via != viewerViaTUI || got.Client != "/dev/pts/2" {
		t.Fatalf("outcome = %+v, want switched via tui on /dev/pts/2", got)
	}
	if want := []string{"detach  /dev/pts/2"}; !reflect.DeepEqual(drv.calls, want) {
		t.Fatalf("calls = %q, want only the TUI client detached: %q", drv.calls, want)
	}
	id, attach, fresh := session.DecodeFocusRequestAttach(rowAtDetach, now, session.FocusRequestTTL)
	if id != "x-1" || !attach || !fresh {
		t.Fatalf("focus request at detach time = %q (id=%q attach=%v fresh=%v), want x-1 attach written before detach", rowAtDetach, id, attach, fresh)
	}
}

func TestViewerSwitch_PlainTerminalCrossSocket_Replaces(t *testing.T) {
	drv := &fakeViewerDriver{viewers: map[string][]tmux.Viewer{
		"|agentdeck_S": {fakeViewer("/dev/pts/2", viewerTestUser, 100, 99)},
	}}
	req := baseViewerRequest()
	req.ViewerSocket = ""
	// A TUI recorded on another pid: this client is a plain terminal.
	req.TUI, req.HasTUI = session.TUIAttach{Socket: "", ClientPID: 4242}, true
	wrote := 0
	req.WriteAttachRequest = func() error { wrote++; return nil }

	got, err := switchViewer(req, drv)
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if got.Status != viewerStatusSwitched || got.Via != viewerViaTerminal || got.Client != "/dev/pts/2" {
		t.Fatalf("outcome = %+v, want switched via terminal on /dev/pts/2", got)
	}
	want := []string{"replace  /dev/pts/2 " + strings.Join(req.AttachArgv, " ")}
	if !reflect.DeepEqual(drv.calls, want) {
		t.Fatalf("calls = %q, want %q", drv.calls, want)
	}
	if wrote != 0 {
		t.Fatalf("plain terminal wrote %d attach requests, want 0", wrote)
	}
}

func TestViewerSwitch_NoTargetSession(t *testing.T) {
	drv := &fakeViewerDriver{}
	req := baseViewerRequest()
	req.TargetSession = ""
	if _, err := switchViewer(req, drv); err == nil {
		t.Fatal("want an error for a target without a tmux session")
	}
	if len(drv.lists)+len(drv.calls) != 0 {
		t.Fatalf("lists=%q calls=%q, want none", drv.lists, drv.calls)
	}
}

// runSwitchViewerForTest runs runSwitch with a fake env.viewer and returns
// the exit code, stdout, stderr, the viewer calls and the app deliveries.
func runSwitchViewerForTest(viewer func(viewerOf, targetID string) (switchViewerResult, error), args ...string) (code int, stdout, stderr string, deps *fakeSwitchDeps) {
	deps = &fakeSwitchDeps{focused: true, canAttach: true}
	tick := time.Unix(1700000000, 0)
	env := switchEnv{
		load:     func() ([]switchTarget, error) { return switchFixture(), nil },
		delivery: func(jsonOut, noAttach bool) switchDelivery { return deps.delivery() },
		viewer:   viewer,
		now:      func() time.Time { tick = tick.Add(7 * time.Millisecond); return tick },
	}
	var out, errOut bytes.Buffer
	code = runSwitch(args, &out, &errOut, env)
	return code, out.String(), errOut.String(), deps
}

func TestRunSwitch_ViewerModes(t *testing.T) {
	sRef := switchViewerRef{ID: "d00d0000-1700000004", Title: "conductor-agent-deck"}
	tests := []struct {
		name         string
		args         []string
		outcome      viewerSwitchOutcome
		err          error
		wantCode     int
		wantViewerOf string
		wantJSON     map[string]any
	}{
		{
			name:     "--viewer switched",
			args:     []string{"api-server", "--viewer", "--json"},
			outcome:  viewerSwitchOutcome{Status: viewerStatusSwitched, Via: viewerViaTerminal, Client: "/dev/pts/2"},
			wantCode: 0,
			wantJSON: map[string]any{"status": "switched", "via": "terminal", "client": "/dev/pts/2"},
		},
		{
			name:         "--viewer-of switched via tui",
			args:         []string{"--viewer-of", "conductor", "api-server", "--json"},
			outcome:      viewerSwitchOutcome{Status: viewerStatusSwitched, Via: viewerViaTUI, Client: "/dev/pts/3"},
			wantCode:     0,
			wantViewerOf: "conductor",
			wantJSON:     map[string]any{"status": "switched", "via": "tui", "client": "/dev/pts/3"},
		},
		{
			name:         "--viewer-of no viewer exits 4",
			args:         []string{"api-server", "--viewer-of", "conductor", "--json"},
			outcome:      viewerSwitchOutcome{Status: viewerStatusNoViewer, Via: switchViaNone},
			wantCode:     switchExitNoViewer,
			wantViewerOf: "conductor",
			wantJSON:     map[string]any{"status": "no_viewer", "via": "none"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotViewerOf, gotTarget string
			calls := 0
			viewer := func(viewerOf, targetID string) (switchViewerResult, error) {
				calls++
				gotViewerOf, gotTarget = viewerOf, targetID
				return switchViewerResult{ViewerOf: sRef, Outcome: tc.outcome}, tc.err
			}
			code, stdout, stderr, deps := runSwitchViewerForTest(viewer, tc.args...)
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d\nstdout=%s\nstderr=%s", code, tc.wantCode, stdout, stderr)
			}
			if calls != 1 || gotViewerOf != tc.wantViewerOf || gotTarget != "a1b2c3d4-1700000001" {
				t.Fatalf("viewer calls=%d viewerOf=%q target=%q", calls, gotViewerOf, gotTarget)
			}
			if len(deps.calls) != 0 {
				t.Fatalf("app delivery used in viewer mode: %q", deps.calls)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("stdout is not one JSON object: %v\n%s", err, stdout)
			}
			for k, v := range tc.wantJSON {
				if got[k] != v {
					t.Errorf("%s = %v, want %v", k, got[k], v)
				}
			}
			if _, ok := tc.wantJSON["client"]; !ok {
				if _, has := got["client"]; has {
					t.Errorf("client present for %s: %v", tc.name, got["client"])
				}
			}
			vo, _ := got["viewer_of"].(map[string]any)
			if vo["id"] != sRef.ID || vo["title"] != sRef.Title {
				t.Errorf("viewer_of = %v, want %+v", got["viewer_of"], sRef)
			}
		})
	}
}

func TestRunSwitch_ViewerText(t *testing.T) {
	ref := switchViewerRef{ID: "s-1", Title: "conductor-agent-deck"}
	code, stdout, _, _ := runSwitchViewerForTest(func(string, string) (switchViewerResult, error) {
		return switchViewerResult{ViewerOf: ref, Outcome: viewerSwitchOutcome{Status: viewerStatusSwitched, Via: viewerViaTerminal, Client: "/dev/pts/2"}}, nil
	}, "api-server", "--viewer")
	if code != 0 || !strings.Contains(stdout, "api-server") || !strings.Contains(stdout, "/dev/pts/2") {
		t.Fatalf("exit=%d stdout=%q", code, stdout)
	}
	code, _, stderr, _ := runSwitchViewerForTest(func(string, string) (switchViewerResult, error) {
		return switchViewerResult{ViewerOf: ref, Outcome: viewerSwitchOutcome{Status: viewerStatusNoViewer, Via: switchViaNone}}, nil
	}, "api-server", "--viewer")
	if code != switchExitNoViewer || !strings.Contains(stderr, "conductor-agent-deck") {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
}

func TestRunSwitch_ViewerErrors(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode int
	}{
		{"viewer-of not found exits 2", fmt.Errorf("%w: no session named nope", errSwitchViewerOfNotFound), switchExitNotFound},
		{"other error exits 1", errors.New("listing failed"), 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, _, stderr, deps := runSwitchViewerForTest(func(string, string) (switchViewerResult, error) {
				return switchViewerResult{}, tc.err
			}, "api-server", "--viewer-of", "nope", "--json")
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (stderr=%q)", code, tc.wantCode, stderr)
			}
			if !strings.Contains(stderr, tc.err.Error()) {
				t.Fatalf("stderr = %q, want the error", stderr)
			}
			if len(deps.calls) != 0 {
				t.Fatalf("app delivery used after a viewer error: %q", deps.calls)
			}
		})
	}
}

func TestRunSwitch_ViewerQueryNotFoundSkipsViewer(t *testing.T) {
	calls := 0
	code, _, _, _ := runSwitchViewerForTest(func(string, string) (switchViewerResult, error) {
		calls++
		return switchViewerResult{}, nil
	}, "no-such-session-zzz", "--viewer", "--json")
	if code != switchExitNotFound || calls != 0 {
		t.Fatalf("exit=%d viewer calls=%d, want %d and 0", code, calls, switchExitNotFound)
	}
}

// The target is not running in these tests (private tmux socket, nothing
// started), so routeFocusViewer takes its focus_request fallback.
func TestRouteFocusViewer_NotRunningFallback(t *testing.T) {
	tests := []struct {
		name       string
		withScope  bool
		tui        *session.TUIAttach
		wantDetach []int
	}{
		{"no scope, TUI on another socket: that pid detached", false, &session.TUIAttach{Socket: "", ClientPID: 4242}, []int{4242}},
		{"no scope, TUI on the target's socket: nothing detached", false, &session.TUIAttach{Socket: "agent-deck", ClientPID: 4242}, nil},
		{"no scope, no TUI record: nothing detached", false, nil, nil},
		{"scope given: nothing detached", true, &session.TUIAttach{Socket: "", ClientPID: 4242}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := newTempStateDB(t)
			if tc.tui != nil {
				if err := session.WriteTUIAttach(db, *tc.tui); err != nil {
					t.Fatal(err)
				}
			}
			target := instOnSocket("t1", "agent-deck")
			var scope *session.Instance
			if tc.withScope {
				scope = instOnSocket("s1", "")
			}
			now := time.Now().UnixNano()
			det := &fakePIDDetacher{read: func() string { v, _ := session.ReadFocusRequest(db); return v }}
			drv := &fakeViewerDriver{}

			out, err := routeFocusViewer(db, "_test", scope, target, now, drv, det)
			if err != nil {
				t.Fatalf("routeFocusViewer: %v", err)
			}
			if out.Status != viewerStatusNoViewer || out.Via != switchViaNone {
				t.Fatalf("outcome = %+v, want no_viewer/none", out)
			}
			raw, _ := session.ReadFocusRequest(db)
			if id, attach, _ := session.DecodeFocusRequestAttach(raw, now, session.FocusRequestTTL); id != target.ID || !attach {
				t.Fatalf("focus request = %q, want attach for %s", raw, target.ID)
			}
			if len(drv.lists)+len(drv.calls) != 0 {
				t.Fatalf("driver used for a target that is not running: lists=%q calls=%q", drv.lists, drv.calls)
			}
			if len(tc.wantDetach) == 0 {
				if det.calls != 0 {
					t.Fatalf("detached %d times, want 0", det.calls)
				}
				return
			}
			if det.calls != 1 || det.pid != tc.wantDetach[0] || det.socket != tc.tui.Socket {
				t.Fatalf("detach calls=%d socket=%q pid=%d, want 1 on %q pid %d", det.calls, det.socket, det.pid, tc.tui.Socket, tc.wantDetach[0])
			}
			if id, attach, _ := session.DecodeFocusRequestAttach(det.sawRow, now, session.FocusRequestTTL); id != target.ID || !attach {
				t.Fatalf("row at detach time = %q, want it written before the detach", det.sawRow)
			}
		})
	}
}

// A tmux timeout while moving the viewer (a wedged client) must not fail the
// click: the focus_request is still written, as the old sweep did. Any other
// switch error still surfaces and writes nothing.
func TestRouteFocusViewer_TimeoutFallsBackToFocusRequest(t *testing.T) {
	old := buildViewerRequest
	t.Cleanup(func() { buildViewerRequest = old })
	buildViewerRequest = func(_ *statedb.StateDB, _ string, _, target *session.Instance, _ int64) (viewerSwitchRequest, error) {
		r := baseViewerRequest()
		r.TargetID = target.ID
		return r, nil
	}
	tests := []struct {
		name      string
		listErr   error
		wantErr   bool
		wantFocus bool
	}{
		{"timeout listing viewers", fmt.Errorf("list-clients: %w", tmux.ErrTimeout), false, true},
		{"other error surfaces", errors.New("boom"), true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := newTempStateDB(t)
			target := instOnSocket("t1", "agent-deck")
			now := time.Now().UnixNano()
			drv := &fakeViewerDriver{listErr: tc.listErr}
			out, err := routeFocusViewer(db, "_test", instOnSocket("s1", "agent-deck"), target, now, drv, nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			raw, _ := session.ReadFocusRequest(db)
			id, attach, _ := session.DecodeFocusRequestAttach(raw, now, session.FocusRequestTTL)
			if got := id == target.ID && attach; got != tc.wantFocus {
				t.Fatalf("focus request written = %v (%q), want %v", got, raw, tc.wantFocus)
			}
			if tc.wantFocus && out.Status != viewerStatusNoViewer {
				t.Fatalf("outcome = %+v, want no_viewer", out)
			}
		})
	}
}

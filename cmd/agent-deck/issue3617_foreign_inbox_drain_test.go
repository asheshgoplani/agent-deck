package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/comms"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617: a headless `claude -p` run inside a parent's pane inherits
// AGENTDECK_INSTANCE_ID. Its UserPromptSubmit and Stop hooks must not drain
// the parent's inbox or ledger: the records belong to the parent's own
// Claude. The child is simulated by hook payloads only (never a real
// `claude -p`): same instance id, a different session_id.

const (
	p3617Instance = "inst-parent-3617"
	p3617Own      = "aaaaaaaa-3617-4000-8000-000000000001" // the parent's own Claude
	p3617Cleared  = "aaaaaaaa-3617-4000-8000-000000000002" // the parent after /clear
	p3617Child    = "cccccccc-3617-4000-8000-0000000000c1" // the `claude -p` child
)

func setup3617(t *testing.T) (claudeDir string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	claudeDir = filepath.Join(home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	notABackgroundWorker(t)
	t.Setenv("AGENTDECK_INSTANCE_ID", p3617Instance)
	t.Setenv("AGENTDECK_NO_CHILDREN_CONTEXT", "1")
	t.Setenv(session.StopHookSyncMarkerEnv, "")
	return claudeDir
}

func hook3617(t *testing.T, event, sessionID string, extra string) string {
	t.Helper()
	payload := `{"hook_event_name":"` + event + `","session_id":"` + sessionID + `","cwd":"/tmp"` + extra + `}`
	return captureStdout(t, func() { runHookHandlerWith(t, payload) })
}

func prompt3617(t *testing.T, sessionID string) string {
	return hook3617(t, "UserPromptSubmit", sessionID, `,"prompt":"hello"`)
}

func stop3617(t *testing.T, sessionID string) string {
	return hook3617(t, "Stop", sessionID, `,"stop_hook_active":false`)
}

func queue3617(t *testing.T, text string, urgent bool) {
	t.Helper()
	ev := session.TransitionNotificationEvent{
		ChildSessionID: "child-worker-3617", ChildTitle: "worker", Profile: session.GetEffectiveProfile(""),
		FromStatus: "running", ToStatus: "waiting", Timestamp: time.Now(),
		LastOutputHash: "h-" + text, Text: text,
	}
	if urgent {
		ev.Tier = session.TurnTierUrgent
	}
	if err := session.WriteInboxEvent(p3617Instance, ev); err != nil {
		t.Fatal(err)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("test setup: the record is not pending")
	}
}

// bindStored3617 saves the parent as a Claude instance bound to sessionID, as
// the daemon leaves it once it has bound the pane's conversation. The
// returned func rebinds it, as the daemon's /clear rebind does.
func bindStored3617(t *testing.T, sessionID string) (rebind func(string)) {
	t.Helper()
	storage, err := session.NewStorageWithProfile(session.GetEffectiveProfile(""))
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	inst := &session.Instance{
		ID: p3617Instance, Title: "parent-3617", Tool: "claude",
		ProjectPath: t.TempDir(), Command: "claude", ClaudeSessionID: sessionID,
	}
	if err := storage.Save([]*session.Instance{inst}); err != nil {
		t.Fatalf("seed save: %v", err)
	}
	return func(id string) {
		t.Helper()
		inst.ClaudeSessionID = id
		if err := storage.Save([]*session.Instance{inst}); err != nil {
			t.Fatalf("rebind save: %v", err)
		}
	}
}

// The child's prompt hook, with a different session_id, leaves the parent's
// inbox alone; the parent's next own prompt gets the record.
func TestIssue3617_ChildPromptDoesNotDrainParentInbox(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "result-for-parent-prompt", false)

	out := prompt3617(t, p3617Child)
	if strings.Contains(out, "result-for-parent-prompt") {
		t.Fatalf("the child's UserPromptSubmit hook received the parent's record:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the child's UserPromptSubmit hook consumed the parent's inbox")
	}

	out = prompt3617(t, p3617Own)
	if !strings.Contains(out, "result-for-parent-prompt") {
		t.Fatalf("the parent's own prompt must still drain its inbox, got:\n%s", out)
	}
	if session.InboxHasPending(p3617Instance) {
		t.Fatal("the parent's own prompt left the record pending")
	}
}

// The child's Stop hook does not block with (and consume) the parent's
// urgent records; the parent's own Stop does.
func TestIssue3617_ChildStopDoesNotDrainParentInbox(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "urgent-for-parent-stop", true)

	out := stop3617(t, p3617Child)
	if strings.Contains(out, "urgent-for-parent-stop") || strings.Contains(out, `"block"`) {
		t.Fatalf("the child's Stop hook blocked with the parent's record:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the child's Stop hook consumed the parent's inbox")
	}

	out = stop3617(t, p3617Own)
	if !strings.Contains(out, "urgent-for-parent-stop") {
		t.Fatalf("the parent's own Stop must still drain its urgent record, got:\n%s", out)
	}
}

// Without a stored binding the parent's own first hook claims the inbox (the
// instance is unbound: behaviour unchanged, it drains), and a later child
// with another session id is refused.
func TestIssue3617_UnboundParentFirstHookDrainsThenChildRefused(t *testing.T) {
	setup3617(t)
	queue3617(t, "first-record", false)
	if out := prompt3617(t, p3617Own); !strings.Contains(out, "first-record") {
		t.Fatalf("an unbound instance's first hook must drain as before, got:\n%s", out)
	}

	queue3617(t, "second-record", false)
	if out := prompt3617(t, p3617Child); strings.Contains(out, "second-record") {
		t.Fatalf("a child hook drained after the parent's own hook had run:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the child consumed the parent's inbox")
	}
}

// An unbound instance whose very first hook comes from a headless `claude -p`
// (its Claude session record names entrypoint "sdk-cli") is refused too.
// headless3617 writes the Claude session record a `claude -p` leaves for the
// process that runs the hook: kind interactive, entrypoint sdk-cli.
func headless3617(t *testing.T, claudeDir string) {
	t.Helper()
	sessions := filepath.Join(claudeDir, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := `{"pid":` + strconv.Itoa(os.Getppid()) + `,"sessionId":"` + p3617Child + `","kind":"interactive","entrypoint":"sdk-cli"}`
	if err := os.WriteFile(filepath.Join(sessions, strconv.Itoa(os.Getppid())+".json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestIssue3617_HeadlessClaudeRefusedEvenWhenUnbound(t *testing.T) {
	headless3617(t, setup3617(t))
	queue3617(t, "record-for-unbound", false)
	if out := prompt3617(t, p3617Child); strings.Contains(out, "record-for-unbound") {
		t.Fatalf("a headless claude -p drained an unbound parent's inbox:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the headless child consumed the parent's inbox")
	}
}

// /clear in the parent: SessionStart(source "clear") hands the inbox to the
// new id, so the next prompt drains.
func TestIssue3617_ClearInParentDrainsOnNextTurn(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	_ = prompt3617(t, p3617Own) // the parent's turn before /clear

	_ = hook3617(t, "SessionStart", p3617Cleared, `,"source":"clear"`)
	queue3617(t, "after-clear", false)
	if out := prompt3617(t, p3617Cleared); !strings.Contains(out, "after-clear") {
		t.Fatalf("the parent's first prompt after /clear must drain, got:\n%s", out)
	}
}

// /clear where the async SessionStart lands after the first prompt: that one
// prompt misses its drain, nothing is consumed, and the same turn's Stop
// drains the record once the claim lands. At most one missed drain.
func TestIssue3617_ClearRaceMissesAtMostOneDrain(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	_ = prompt3617(t, p3617Own)
	queue3617(t, "urgent-across-clear", true)

	if out := prompt3617(t, p3617Cleared); strings.Contains(out, "urgent-across-clear") {
		t.Logf("first prompt after /clear drained already (claim not needed): %s", out)
	} else if !session.InboxHasPending(p3617Instance) {
		t.Fatal("a refused drain must not consume the record")
	}
	_ = hook3617(t, "SessionStart", p3617Cleared, `,"source":"clear"`)
	if session.InboxHasPending(p3617Instance) {
		if out := stop3617(t, p3617Cleared); !strings.Contains(out, "urgent-across-clear") {
			t.Fatalf("the Stop after the /clear claim must drain, got:\n%s", out)
		}
	}
	if session.InboxHasPending(p3617Instance) {
		t.Fatal("the record is still pending after the turn that followed /clear")
	}
}

// /clear without any SessionStart claim (e.g. a hook install without it):
// the daemon's rebind of the stored id hands the inbox over on the next hook.
func TestIssue3617_ClearRecoveredByStoredRebind(t *testing.T) {
	setup3617(t)
	rebind := bindStored3617(t, p3617Own)
	_ = prompt3617(t, p3617Own)
	queue3617(t, "after-rebind", false)

	_ = prompt3617(t, p3617Cleared) // before the daemon rebinds: may be refused
	rebind(p3617Cleared)            // the daemon's /clear rebind
	if session.InboxHasPending(p3617Instance) {
		if out := prompt3617(t, p3617Cleared); !strings.Contains(out, "after-rebind") {
			t.Fatalf("the prompt after the rebind must drain, got:\n%s", out)
		}
	}
	if session.InboxHasPending(p3617Instance) {
		t.Fatal("the record is still pending after the rebind")
	}
}

// A headless `claude -p` cannot steal the inbox with a SessionStart of its own.
func TestIssue3617_ChildSessionStartDoesNotClaim(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	_ = hook3617(t, "SessionStart", p3617Child, `,"source":"startup"`)
	queue3617(t, "not-for-child", false)
	if out := prompt3617(t, p3617Child); strings.Contains(out, "not-for-child") {
		t.Fatalf("the child's SessionStart(startup) made it the owner:\n%s", out)
	}
}

// The Comms Ledger paths (LedgerPromptContext, LedgerStopDecision) of an
// enrolled Claude parent: a child's prompt hook neither prints nor accepts
// the parent's ledger record.
// enrolLedger3617 enrols the parent in the Comms Ledger with one urgent
// record of kind pending (a turn rides the prompt path; only a ledger-only
// kind such as an error makes the ledger's Stop block), the way the daemon leaves an enrolled Claude parent.
func enrolLedger3617(t *testing.T, kind string) *comms.Reader {
	t.Helper()
	t.Cleanup(session.SetCommsLedgerForTest(true))
	l, err := comms.Open(session.GetEffectiveProfile(""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	r := l.Reader()
	if _, err := r.Enroll(p3617Instance, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Commit(comms.Record{Kind: kind, From: "child-1", To: []string{p3617Instance},
		Tier: comms.TierUrgent, Text: "ledger-for-parent", TRecord: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	dir, err := agentpaths.EffectiveDataPath(filepath.Join("runtime", "comms", "consumers"), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker, _ := json.Marshal(map[string]any{"profile": session.GetEffectiveProfile(""), "dir": r.Dir, "tool": "claude", "at": time.Now().UnixMilli()})
	if err := os.WriteFile(filepath.Join(dir, p3617Instance+".json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := session.LoadCommsEnrollment(p3617Instance); !ok {
		t.Fatal("test setup: the marker is not readable")
	}

	return r
}

func TestIssue3617_ChildPromptDoesNotTakeLedgerRecord(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	r := enrolLedger3617(t, comms.KindTurn)

	if out := prompt3617(t, p3617Child); strings.Contains(out, "ledger-for-parent") {
		t.Fatalf("the child's prompt hook received the parent's ledger record:\n%s", out)
	}
	if out := stop3617(t, p3617Child); strings.Contains(out, "ledger-for-parent") {
		t.Fatalf("the child's Stop hook blocked with the parent's ledger record:\n%s", out)
	}
	st, _, _ := comms.ReadConsumer(r.Dir, p3617Instance)
	if len(st.Inflight) != 0 {
		t.Fatalf("the child's hooks put the parent's ledger record in flight: %+v", st.Inflight)
	}

	if out := prompt3617(t, p3617Own); !strings.Contains(out, "ledger-for-parent") {
		t.Fatalf("the parent's own prompt must still receive its ledger record, got:\n%s", out)
	}
}

// The ledger's Stop path alone (LedgerStopDecision): a child's Stop hook does
// not block with the parent's urgent ledger record; the parent's own does.
func TestIssue3617_ChildStopDoesNotTakeLedgerRecord(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	r := enrolLedger3617(t, comms.KindError)

	if out := stop3617(t, p3617Child); strings.Contains(out, "ledger-for-parent") {
		t.Fatalf("the child's Stop hook blocked with the parent's ledger record:\n%s", out)
	}
	st, _, _ := comms.ReadConsumer(r.Dir, p3617Instance)
	if len(st.Inflight) != 0 {
		t.Fatalf("the child's Stop hook put the parent's ledger record in flight: %+v", st.Inflight)
	}
	if out := stop3617(t, p3617Own); !strings.Contains(out, "ledger-for-parent") {
		t.Fatalf("the parent's own Stop must still block with its urgent ledger record, got:\n%s", out)
	}
}

// A headless `claude -p` cannot claim the inbox with a forged /clear: the
// SessionStart(source "clear") of a process whose Claude record names
// entrypoint sdk-cli moves nothing.
func TestIssue3617_HeadlessClearDoesNotClaim(t *testing.T) {
	claudeDir := setup3617(t)
	bindStored3617(t, p3617Own)
	_ = prompt3617(t, p3617Own)
	headless3617(t, claudeDir)
	_ = hook3617(t, "SessionStart", p3617Child, `,"source":"clear"`)
	queue3617(t, "not-for-headless-clear", false)
	if out := prompt3617(t, p3617Child); strings.Contains(out, "not-for-headless-clear") {
		t.Fatalf("a headless claude -p took the inbox with SessionStart(clear):\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the headless child consumed the parent's inbox")
	}
}

// The hook's session_id is untrusted stdin. One with control bytes is never
// an owner: on an unbound instance it neither drains nor claims, and the
// pane's own Claude, with a well-formed id, still drains afterwards.
func TestIssue3617_MalformedSessionIDNeitherDrainsNorClaims(t *testing.T) {
	setup3617(t)
	queue3617(t, "not-for-malformed", false)
	if out := prompt3617(t, `bad\nid\u0007`); strings.Contains(out, "not-for-malformed") {
		t.Fatalf("a malformed session_id drained the inbox:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("a malformed session_id consumed the inbox")
	}
	if out := prompt3617(t, p3617Own); !strings.Contains(out, "not-for-malformed") {
		t.Fatalf("the malformed id claimed the inbox; the pane's own Claude got:\n%s", out)
	}
}

// The turn origin (standing orders, heartbeats) belongs to the parent's turn:
// a child's prompt, Stop or SessionStart neither sets nor clears it.
func TestIssue3617_ChildHooksLeaveParentTurnOrigin(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	_ = hook3617(t, "UserPromptSubmit", p3617Own, `,"prompt":"[HEARTBEAT] [ops] Status: 1 waiting."`)
	if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
		t.Fatalf("test setup: the parent's heartbeat turn origin = %q", got)
	}
	_ = hook3617(t, "SessionStart", p3617Child, `,"source":"startup"`)
	_ = prompt3617(t, p3617Child)
	_ = stop3617(t, p3617Child)
	if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
		t.Fatalf("a child's hooks changed the parent's turn origin to %q", got)
	}
	_ = stop3617(t, p3617Own)
	if got := session.LoadTurnOrigin(p3617Instance); got != "" {
		t.Fatalf("the parent's own Stop must still clear its turn origin, got %q", got)
	}
}

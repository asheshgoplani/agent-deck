package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/comms"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617: a headless `claude -p` run inside a parent's pane inherits
// AGENTDECK_INSTANCE_ID. Its UserPromptSubmit and Stop hooks must not drain
// the parent's inbox or ledger: the records belong to the parent's own
// Claude. The child is simulated by hook payloads and Claude session records
// only (never a real `claude -p`): same instance id, a different session_id,
// and for the process-tree cases a fake pane process tree.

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

// /clear (or /resume) with no process evidence: nothing proves the new id
// the instance's own until the daemon rebinds the stored id. The records
// wait (nothing is consumed) and the first hook after the rebind drains.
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

// headless3617 writes the Claude session record a `claude -p` leaves for the
// process that runs the hook: kind interactive, entrypoint sdk-cli.
func headless3617(t *testing.T, claudeDir string) {
	t.Helper()
	sessions := filepath.Join(claudeDir, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := `{"pid":` + strconv.Itoa(os.Getppid()) + `,"sessionId":"` + p3617Child + `","kind":"interactive","entrypoint":"sdk-cli","procStart":"` + procStart3617(t, os.Getppid()) + `"}`
	if err := os.WriteFile(filepath.Join(sessions, strconv.Itoa(os.Getppid())+".json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------------------
// Review rework: one ownership decision per hook (hook_claude_process.go).
// ---------------------------------------------------------------------------

func status3617Written(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(getHooksDir(), p3617Instance+".json"))
	return err == nil
}

func permission3617(t *testing.T, sessionID string) string {
	return hook3617(t, "PermissionRequest", sessionID, `,"tool_name":"Bash","tool_input":{"command":"git push origin main"}`)
}

const heartbeat3617 = `,"prompt":"[HEARTBEAT] [ops] Status: 1 waiting."`

// A hook proven to come from a headless `claude -p` is dropped whole, like a
// background worker's (#2683): no drain, no status for the pane, no comms
// spool line (review: codex 1 "status", codex 5 "spool").
func TestIssue3617_HeadlessClaudeDroppedWhole(t *testing.T) {
	headless3617(t, setup3617(t))
	t.Cleanup(session.SetCommsLedgerForTest(true))
	queue3617(t, "record-for-unbound", false)
	if out := prompt3617(t, p3617Child); strings.Contains(out, "record-for-unbound") {
		t.Fatalf("a headless claude -p drained an unbound parent's inbox:\n%s", out)
	}
	_ = hook3617(t, "Stop", p3617Child, `,"stop_hook_active":false,"last_assistant_message":"child text"`)
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the headless child consumed the parent's inbox")
	}
	if status3617Written(t) {
		t.Fatal("the headless child's hooks published the pane's status")
	}
	if entries, _ := session.ReadCommsSpool(p3617Instance); len(entries) != 0 {
		t.Fatalf("the headless child's hooks spooled %d comms lines into the pane's ledger: %+v", len(entries), entries)
	}
}

// The headless check runs before any id match: a `claude -p --resume <id>`
// carrying the parent's OWN session id is still dropped (review: claude 2,
// codex 1 "a matching claimed ID skips headless detection").
func TestIssue3617_HeadlessWithParentsOwnIDDropped(t *testing.T) {
	claudeDir := setup3617(t)
	bindStored3617(t, p3617Own)
	headless3617(t, claudeDir)
	queue3617(t, "not-for-headless-resume", true)
	if out := prompt3617(t, p3617Own); strings.Contains(out, "not-for-headless-resume") {
		t.Fatalf("a headless claude -p resuming the parent's id drained its inbox:\n%s", out)
	}
	if out := stop3617(t, p3617Own); strings.Contains(out, "not-for-headless-resume") {
		t.Fatalf("a headless claude -p resuming the parent's id blocked its Stop with the record:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the headless child consumed the parent's inbox")
	}
}

// A hook without a session id carries no identity: it never consumes
// (review: codex 1 "an empty ID is allowed", claude 4).
func TestIssue3617_EmptySessionIDDoesNotDrain(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "not-for-anonymous", true)
	out := captureStdout(t, func() {
		runHookHandlerWith(t, `{"hook_event_name":"UserPromptSubmit","cwd":"/tmp","prompt":"hi"}`)
	})
	if strings.Contains(out, "not-for-anonymous") {
		t.Fatalf("a hook without a session_id drained the inbox:\n%s", out)
	}
	out = captureStdout(t, func() {
		runHookHandlerWith(t, `{"hook_event_name":"Stop","cwd":"/tmp","stop_hook_active":false}`)
	})
	if strings.Contains(out, "not-for-anonymous") {
		t.Fatalf("a Stop without a session_id drained the inbox:\n%s", out)
	}
	if out := prompt3617(t, p3617Own); !strings.Contains(out, "not-for-anonymous") {
		t.Fatalf("the parent's own prompt must still drain, got:\n%s", out)
	}
}

// With no process evidence and no stored binding there is nothing that
// proves a hook the instance's own: the first plausible id does not claim
// the inbox. The records wait, and the first hook carrying the stored id
// drains them (review: codex 1 "an unbound instance accepts the first
// plausible ID").
func TestIssue3617_UnboundWithoutEvidenceDoesNotDrain(t *testing.T) {
	setup3617(t)
	queue3617(t, "wait-for-binding", false)
	if out := prompt3617(t, p3617Child); strings.Contains(out, "wait-for-binding") {
		t.Fatalf("an unproven first hook drained an unbound instance:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("an unproven hook consumed the inbox")
	}
	bindStored3617(t, p3617Own)
	if out := prompt3617(t, p3617Own); !strings.Contains(out, "wait-for-binding") {
		t.Fatalf("the bound conversation's first prompt must drain, got:\n%s", out)
	}
}

// The hook's session_id is untrusted stdin. One with control bytes never
// drains, and the instance's own Claude still does afterwards.
func TestIssue3617_MalformedSessionIDDoesNotDrain(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "not-for-malformed", false)
	if out := prompt3617(t, `bad\nid\u0007`); strings.Contains(out, "not-for-malformed") {
		t.Fatalf("a malformed session_id drained the inbox:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("a malformed session_id consumed the inbox")
	}
	if out := prompt3617(t, p3617Own); !strings.Contains(out, "not-for-malformed") {
		t.Fatalf("the instance's own Claude must still drain, got:\n%s", out)
	}
}

// Review: codex 4 (mandatory). The parent's Claude changed its id (/resume,
// /clear, a client update) and nothing proves the new id yet (no process
// evidence, the daemon has not rebound). A heartbeat turn started under the
// new id must still be unattended: its permission prompt is denied, never
// sent down the DSP allow path. Its records stay queued (not lost) until
// the rebind.
func TestIssue3617_UnprovenIDChangeKeepsUnattendedDenial(t *testing.T) {
	setup3617(t)
	rebind := bindStored3617(t, p3617Own)
	t.Setenv("AGENTDECK_DSP_MODE", "1")
	queue3617(t, "after-handoff", false)
	_ = hook3617(t, "UserPromptSubmit", p3617Cleared, heartbeat3617)
	if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
		t.Fatalf("the heartbeat turn under the new id lost its turn origin: %q", got)
	}
	out := permission3617(t, p3617Cleared)
	if !strings.Contains(out, `"behavior":"deny"`) || strings.Contains(out, `"permissionDecision":"allow"`) {
		t.Fatalf("an unattended turn under a not-yet-proven id must be denied, hook printed %q", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the unproven hook consumed the inbox")
	}
	// The turn's own Stop (same id) ends the turn: the marker it set clears.
	_ = stop3617(t, p3617Cleared)
	if got := session.LoadTurnOrigin(p3617Instance); got != "" {
		t.Fatalf("the Stop of the turn that set the origin must clear it, got %q", got)
	}
	rebind(p3617Cleared)
	if out := prompt3617(t, p3617Cleared); !strings.Contains(out, "after-handoff") {
		t.Fatalf("after the rebind the records must be delivered, got:\n%s", out)
	}
}

// Review: codex 4. SessionStart is asynchronous: it can run after the first
// prompt of the session it starts. It must not clear the turn origin that
// prompt recorded.
func TestIssue3617_LateSessionStartKeepsUnattendedDenial(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	_ = hook3617(t, "UserPromptSubmit", p3617Own, heartbeat3617)
	_ = hook3617(t, "SessionStart", p3617Own, `,"source":"startup"`) // late, async
	out := permission3617(t, p3617Own)
	if !strings.Contains(out, `"behavior":"deny"`) {
		t.Fatalf("a late SessionStart cleared the heartbeat turn's origin; the permission prompt was not denied: %q", out)
	}
}

// The SessionStart of a NEW conversation of the instance's own Claude still
// clears an origin an older conversation left (a crashed turn before a
// restart).
func TestIssue3617_NewSessionStartClearsStaleOrigin(t *testing.T) {
	setup3617(t)
	rebind := bindStored3617(t, p3617Own)
	_ = hook3617(t, "UserPromptSubmit", p3617Own, heartbeat3617)
	rebind(p3617Cleared) // restarted with a new id, saved before Claude starts
	_ = hook3617(t, "SessionStart", p3617Cleared, `,"source":"startup"`)
	if got := session.LoadTurnOrigin(p3617Instance); got != "" {
		t.Fatalf("a new conversation's SessionStart must clear an older conversation's origin, got %q", got)
	}
}

// Review: codex 2 (mandatory). Hook marker files are written from untrusted
// hook input into the hooks directory. A symlink planted at any of their
// paths (or at a fixed temp name) is replaced, never written through.
func TestIssue3617_HookMarkersNeverFollowSymlinks(t *testing.T) {
	claudeDir := setup3617(t)
	bindStored3617(t, p3617Own)
	hooks := getHooksDir()
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	victims := t.TempDir()
	names := []string{".drainsid.tmp", ".drainsid", ".foreign-drain-refused", ".foreign-claude-hook", ".bg-worker-dropped"}
	for _, n := range names {
		victim := filepath.Join(victims, "victim"+n)
		if err := os.WriteFile(victim, []byte("victim"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(hooks, p3617Instance+n)); err != nil {
			t.Fatal(err)
		}
	}
	_ = prompt3617(t, p3617Own)   // the instance's own Claude
	_ = prompt3617(t, p3617Child) // an unproven other id
	headless3617(t, claudeDir)
	_ = prompt3617(t, p3617Child) // a headless child, dropped
	if err := os.Remove(filepath.Join(claudeDir, "sessions", strconv.Itoa(os.Getppid())+".json")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_JOB_DIR", t.TempDir())
	_ = prompt3617(t, p3617Child) // a background worker, dropped
	for _, n := range names {
		data, err := os.ReadFile(filepath.Join(victims, "victim"+n))
		if err != nil || string(data) != "victim" {
			t.Errorf("a hook wrote through the symlink at <hooks>/<instance>%s: victim now %q (err %v)", n, data, err)
		}
	}
	for _, n := range []string{".foreign-claude-hook", ".bg-worker-dropped"} {
		info, err := os.Lstat(filepath.Join(hooks, p3617Instance+n))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Errorf("<instance>%s: want a regular 0600 file replacing the link, got %v (err %v)", n, info, err)
		}
	}
}

// Review: codex 2. A marker that already exists with a wider mode is left
// 0600 by the next write.
func TestIssue3617_HookMarkerModeEnforced(t *testing.T) {
	setup3617(t)
	hooks := getHooksDir()
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(hooks, p3617Instance+".bg-worker-dropped")
	if err := os.WriteFile(marker, []byte("some-other-worker"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(marker, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_JOB_DIR", t.TempDir())
	_ = prompt3617(t, p3617Child)
	info, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("an existing hook marker kept mode %v after the hook rewrote it, want 0600", info.Mode().Perm())
	}
}

// Review: codex "parsing". A Claude session record that is a FIFO must not
// block the hook (it runs synchronously in front of every prompt).
func TestIssue3617_FifoSessionRecordDoesNotBlock(t *testing.T) {
	claudeDir := setup3617(t)
	bindStored3617(t, p3617Own)
	sessions := filepath.Join(claudeDir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(sessions, strconv.Itoa(os.Getppid())+".json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runHookHandlerWith(t, `{"hook_event_name":"PostToolUse","session_id":"`+p3617Own+`","cwd":"/tmp"}`)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		// Unblock every blocked reader so the goroutine can finish, then fail.
		for unblocked := false; !unblocked; {
			if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = w.Close()
			}
			select {
			case <-done:
				unblocked = true
			case <-time.After(20 * time.Millisecond):
			}
		}
		t.Fatal("the hook blocked opening a FIFO in place of a Claude session record")
	}
}

// Review: codex "parsing". Each record field decodes on its own: an
// entrypoint of an unexpected type must not hide kind "bg" (#2683).
func TestIssue3617_RecordFieldsDecodeIndependently(t *testing.T) {
	claudeDir := setup3617(t)
	sessions := filepath.Join(claudeDir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := `{"pid":` + strconv.Itoa(os.Getppid()) + `,"kind":"bg","entrypoint":5}`
	if err := os.WriteFile(filepath.Join(sessions, strconv.Itoa(os.Getppid())+".json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	runHookHandlerWith(t, `{"hook_event_name":"PostToolUse","session_id":"`+p3617Child+`","cwd":"/tmp"}`)
	if status3617Written(t) {
		t.Fatal("a kind=bg worker whose record has a non-string entrypoint was credited to the pane")
	}
}

// Review: claude 5. Gemini installs SessionStart under the same handler. Its
// SessionStart of a new session still gets the fleet snapshot (it is state,
// not a consumed record).
func TestIssue3617_GeminiNewSessionStartKeepsFleetSnapshot(t *testing.T) {
	setup3617(t)
	t.Setenv("AGENTDECK_NO_CHILDREN_CONTEXT", "")
	storage, err := session.NewStorageWithProfile(session.GetEffectiveProfile(""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	parent := &session.Instance{ID: p3617Instance, Title: "gemini-parent", Tool: "gemini", ProjectPath: t.TempDir(), Command: "gemini"}
	child := &session.Instance{ID: "inst-child-3617", Title: "kid-3617", Tool: "claude", ProjectPath: t.TempDir(), Command: "claude", ParentSessionID: p3617Instance}
	if err := storage.Save([]*session.Instance{parent, child}); err != nil {
		t.Fatal(err)
	}
	_ = hook3617(t, "SessionStart", "gemini-session-1", `,"source":"startup"`)
	out := hook3617(t, "SessionStart", "gemini-session-2", `,"source":"startup"`)
	if !strings.Contains(out, "[agent-deck fleet]") {
		t.Fatalf("a Gemini SessionStart under a new session id lost its fleet snapshot:\n%s", out)
	}
}

// ---------------------------------------------------------------------------
// Process-tree cases: the real hook-handler binary runs under a fake pane
// (a copy of /bin/sh named "tmux" standing in for the tmux server, copies
// of /bin/sh named "claude" standing in for Claude processes, each with a
// Claude session record tied to it by pid and procStart).
// ---------------------------------------------------------------------------

type paneProc3617 struct{ entrypoint, sessionID string }

// paneProc is one process of a fake pane chain.
type paneProc struct {
	// comm is the process name: "claude" (default), "sh", "codex", ...
	comm                  string
	entrypoint, sessionID string
	// recDir is the Claude config dir under home holding its record
	// (default ".claude"); noRecord writes none.
	recDir   string
	noRecord bool
	// staleRecord writes a record left by an earlier process that held the
	// same pid: its procStart is not the live process's.
	staleRecord bool
}

// procStart3617 is pid's procStart, derived the way Claude derives the one it
// writes in its record: /proc/<pid>/stat starttime where /proc exists, else
// `ps -o lstart=` under LC_ALL=C TZ=UTC.
func procStart3617(t *testing.T, pid int) string {
	t.Helper()
	if data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		s := string(data)
		if fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:]); len(fields) > 19 {
			return fields[19]
		}
		t.Fatalf("malformed /proc/%d/stat", pid)
	}
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("procStart of %d: %v", pid, err)
	}
	return strings.TrimSpace(string(out))
}

// setupPane3617 points this process at the same state the binary sees
// (agentDeckTestEnv), so the binding and the inbox written here are its own.
func setupPane3617(t *testing.T) (home string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the fake pane process tree needs /proc")
	}
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_JOB_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("AGENTDECK_INSTANCE_ID", p3617Instance)
	return home
}

// hookInPane3617 runs one hook-handler call fired by the last process of
// chain; chain[0] is the pane's top process, right under the fake tmux.
// Every process is a Claude with a live record.
func hookInPane3617(t *testing.T, home string, chain []paneProc3617, payload string) string {
	t.Helper()
	procs := make([]paneProc, len(chain))
	for i, p := range chain {
		procs[i] = paneProc{entrypoint: p.entrypoint, sessionID: p.sessionID}
	}
	return hookInPaneChain(t, home, procs, "", payload)
}

// hookInPaneChain runs one hook-handler call fired by the last process of
// chain, under a fake tmux server (a copy of /bin/sh named "tmux", named by
// $TMUX as the pane's server). Each chain process is a copy of /bin/sh named
// after its comm. hookConfigDir (under home) is the hook's
// CLAUDE_CONFIG_DIR, as inherited from its firing Claude ("" = unset).
func hookInPaneChain(t *testing.T, home string, chain []paneProc, hookConfigDir, payload string) string {
	t.Helper()
	bin := channelsCLIBinary(t)
	dir := t.TempDir()
	sh, err := os.ReadFile("/bin/sh")
	if err != nil {
		t.Skipf("no /bin/sh: %v", err)
	}
	named := func(comm string) string {
		if comm == "sh" {
			return "/bin/sh"
		}
		path := filepath.Join(dir, comm)
		if _, err := os.Stat(path); err != nil {
			if err := os.WriteFile(path, sh, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	tmux := named("tmux")
	if err := os.WriteFile(filepath.Join(dir, "payload"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i := range chain {
		if chain[i].comm == "" {
			chain[i].comm = "claude"
		}
	}
	write("tmux.sh", "export TMUX=/tmp/fake-tmux-3617,$$,0\n"+q(named(chain[0].comm))+" "+q(filepath.Join(dir, "level0.sh"))+"\ntrue\n")
	for i := range chain {
		pidFile := q(filepath.Join(dir, "pid"+strconv.Itoa(i)))
		if i < len(chain)-1 {
			write("level"+strconv.Itoa(i)+".sh", "echo $$ > "+pidFile+"\n"+q(named(chain[i+1].comm))+" "+q(filepath.Join(dir, "level"+strconv.Itoa(i+1)+".sh"))+"\ntrue\n")
			continue
		}
		exp := "unset CLAUDE_CONFIG_DIR\n"
		if hookConfigDir != "" {
			exp = "export CLAUDE_CONFIG_DIR=" + q(filepath.Join(home, hookConfigDir)) + "\n"
		}
		write("level"+strconv.Itoa(i)+".sh", "echo $$ > "+pidFile+"\n"+exp+
			"while [ ! -e "+q(filepath.Join(dir, "go"))+" ]; do sleep 0.01; done\n"+
			q(bin)+" hook-handler < "+q(filepath.Join(dir, "payload"))+" > "+q(filepath.Join(dir, "out"))+" 2> "+q(filepath.Join(dir, "err"))+"\n"+
			"echo $? > "+q(filepath.Join(dir, "rc"))+"\n")
	}
	cmd := exec.Command(tmux, filepath.Join(dir, "tmux.sh"))
	cmd.Env = agentDeckTestEnv(home, []string{
		"AGENTDECK_INSTANCE_ID=" + p3617Instance,
		"AGENTDECK_NO_CHILDREN_CONTEXT=1",
		"AGENTDECK_DSP_MODE=1",
		"CLAUDE_JOB_DIR=",
	})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for i, p := range chain {
		var pid string
		for {
			data, _ := os.ReadFile(filepath.Join(dir, "pid"+strconv.Itoa(i)))
			if pid = strings.TrimSpace(string(data)); pid != "" {
				break
			}
			if time.Now().After(deadline) {
				_ = cmd.Process.Kill()
				t.Fatalf("fake pane process %d never started", i)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if p.noRecord {
			continue
		}
		recDir := p.recDir
		if recDir == "" {
			recDir = ".claude"
		}
		sessions := filepath.Join(home, recDir, "sessions")
		if err := os.MkdirAll(sessions, 0o700); err != nil {
			t.Fatal(err)
		}
		n, _ := strconv.Atoi(pid)
		start := procStart3617(t, n)
		if p.staleRecord {
			start = "1" // the crashed process that held this pid before
		}
		rec := `{"pid":` + pid + `,"sessionId":"` + p.sessionID + `","kind":"interactive","entrypoint":"` + p.entrypoint + `","procStart":"` + start + `"}`
		if err := os.WriteFile(filepath.Join(sessions, pid+".json"), []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(filepath.Join(sessions, pid+".json")) })
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("fake pane: %v", err)
	}
	rc, _ := os.ReadFile(filepath.Join(dir, "rc"))
	stderr, _ := os.ReadFile(filepath.Join(dir, "err"))
	if strings.TrimSpace(string(rc)) != "0" {
		t.Fatalf("hook-handler exit %q: %s", rc, stderr)
	}
	out, _ := os.ReadFile(filepath.Join(dir, "out"))
	return string(out)
}

func paneHook3617(event, sessionID, extra string) string {
	return `{"hook_event_name":"` + event + `","session_id":"` + sessionID + `","cwd":"/tmp"` + extra + `}`
}

// Review: claude 1, codex 3. The pane's own interactive Claude changed its
// id in place (/resume to another conversation, /clear with no SessionStart
// claim, a client update, a restart before the new id is saved) and the
// daemon has not rebound: its very first prompt drains, without waiting for
// the rebind. Process evidence proves it the pane's own Claude.
func TestIssue3617_PaneClaudeNewIDDrainsAtOnce(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "after-resume", true)
	out := hookInPane3617(t, home, []paneProc3617{{"cli", p3617Cleared}},
		paneHook3617("UserPromptSubmit", p3617Cleared, `,"prompt":"hello"`))
	if !strings.Contains(out, "after-resume") {
		t.Fatalf("the pane's own Claude under a new id must drain on its first prompt, got:\n%s", out)
	}
	if session.InboxHasPending(p3617Instance) {
		t.Fatal("the record is still pending after the pane's own prompt")
	}
}

// The same pane Claude is not proven the owner while the stored conversation
// still runs in ANOTHER live Claude process (a second Claude in the same tmux
// session that inherited the instance env): the records wait.
func TestIssue3617_BoundConversationAliveElsewhereDefers(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	sessions := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	alive := strconv.Itoa(os.Getpid()) // a live process standing in for the bound Claude
	rec := `{"pid":` + alive + `,"sessionId":"` + p3617Own + `","kind":"interactive","entrypoint":"cli","procStart":"` + procStart3617(t, os.Getpid()) + `"}`
	if err := os.WriteFile(filepath.Join(sessions, alive+".json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	queue3617(t, "stays-with-bound", true)
	out := hookInPane3617(t, home, []paneProc3617{{"cli", p3617Child}},
		paneHook3617("UserPromptSubmit", p3617Child, `,"prompt":"hello"`))
	if strings.Contains(out, "stays-with-bound") {
		t.Fatalf("a second Claude drained while the bound conversation is alive:\n%s", out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the second Claude consumed the inbox")
	}
}

// Review: codex 1 ("positive evidence"). An interactive Claude started inside
// the pane's Claude (nested) is another Claude: its hooks are dropped whole,
// even when it carries the parent's own id, and write no status for the pane.
func TestIssue3617_NestedClaudeDroppedWhole(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "not-for-nested", true)
	for _, sid := range []string{p3617Child, p3617Own} {
		out := hookInPane3617(t, home, []paneProc3617{{"cli", p3617Own}, {"cli", sid}},
			paneHook3617("UserPromptSubmit", sid, `,"prompt":"hello"`))
		if strings.Contains(out, "not-for-nested") {
			t.Fatalf("a nested Claude (session %s) drained the pane's inbox:\n%s", sid, out)
		}
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("a nested Claude consumed the pane's inbox")
	}
	if status3617Written(t) {
		t.Fatal("a nested Claude's hooks published the pane's status")
	}
	out := hookInPane3617(t, home, []paneProc3617{{"cli", p3617Own}},
		paneHook3617("UserPromptSubmit", p3617Own, `,"prompt":"hello"`))
	if !strings.Contains(out, "not-for-nested") {
		t.Fatalf("the pane's own Claude must still drain, got:\n%s", out)
	}
}

// Review: codex 2. The turn-origin file is read without following a
// symlink: a link planted at its path cannot turn an attended turn into an
// "order" turn whose permission prompts are denied.
func TestIssue3617_SymlinkedTurnOriginIsNotRead(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	hooks := getHooksDir()
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("order:planted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(hooks, p3617Instance+".turn-origin")); err != nil {
		t.Fatal(err)
	}
	if got := session.LoadTurnOrigin(p3617Instance); got != "" {
		t.Fatalf("a symlinked turn-origin file was read as %q", got)
	}
	if out := permission3617(t, p3617Own); strings.Contains(out, `"deny"`) {
		t.Fatalf("a symlinked turn-origin file denied an attended permission prompt: %q", out)
	}
}

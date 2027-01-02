package sendqueue

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/events"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Send is one message to queue for a target session.
type Send struct {
	SessionID    string
	SessionTitle string
	Tool         string
	// ClaudeSessionID is the target's Claude conversation at queue time
	// (#2397); empty for other tools.
	ClaudeSessionID string
	// Running reports whether the target's pane exists. A send to a target
	// that is not running fails at once.
	Running            bool
	Message            string
	Images             []string
	RequireInputPrompt bool
	KickoffRun         string // optional, fixed pane generation for a launch kickoff
	// Sender is who queued the send: the calling session's id, or "cli".
	Sender string
	// CodexTagged records that the enqueuing CLI verified the sender pane and added the envelope.
	CodexTagged bool
	// Deadline ends the wait for a busy target; zero means no deadline.
	Deadline time.Time
	// Ledger also records the send in the Comms Ledger.
	Ledger bool
	// Key makes the send idempotent (EnqueueOnce): while a record queued
	// under the same key is kept, the send is not queued again.
	Key string
	// WaitWhileStopped makes the worker wait for a target that is not
	// running, until Deadline if one is set, instead of failing the send.
	WaitWhileStopped bool
	// IgnoreBudget delivers even when an enforced cost budget is spent
	// (`session send --queue --ignore-budget`, a person's message).
	IgnoreBudget bool
}

// Enqueue writes s to dir as a new record: queued, or failed at once when
// the target is not running (unless s.WaitWhileStopped). It records the send
// in the Comms Ledger when asked and publishes the record's state on the
// profile's event bus. It types nothing and starts no worker (SpawnWorker
// does).
func Enqueue(profile, dir string, s Send, now time.Time) (*Record, error) {
	rec, err := newRecord(dir, s, now)
	if err != nil {
		return nil, err
	}
	if err := Save(dir, rec); err != nil {
		return nil, err
	}
	announce(profile, rec, s.Ledger)
	return rec, nil
}

// EnqueueOnce is Enqueue for a send with a Key. When a record queued under
// that key is still kept (RetainFinished after it ends), it returns that
// record with created false and writes nothing.
func EnqueueOnce(profile, dir string, s Send, now time.Time) (_ *Record, created bool, err error) {
	if s.Key == "" {
		return nil, false, errors.New("sendqueue: EnqueueOnce needs a key")
	}
	unlock, err := lockFile(filepath.Join(dir, ".keys.lock"))
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	keyPath := KeyPath(dir, s.Key)
	b, err := os.ReadFile(keyPath)
	switch {
	case err == nil:
		rec, err := Load(dir, strings.TrimSpace(string(b)))
		if err == nil && rec.Key == s.Key {
			return rec, false, nil
		}
		if err != nil && !errors.Is(err, ErrUnknown) {
			// The record may still be there: replacing its key now could
			// queue the send twice.
			return nil, false, fmt.Errorf("sendqueue: read the record queued under key %q: %w", s.Key, err)
		}
		// No record (a crash between the key and the record) or one queued
		// under another key: the key is stale.
	case !os.IsNotExist(err):
		return nil, false, err
	}
	rec, err := newRecord(dir, s, now)
	if err != nil {
		return nil, false, err
	}
	// The key is written first: a crash before the record is saved leaves
	// a key naming no record, which the next call replaces, never a record
	// without its key, which a second call would queue again.
	if err := writeFileAtomic(keyPath, []byte(rec.SendID)); err != nil {
		return nil, false, err
	}
	if err := Save(dir, rec); err != nil {
		return nil, false, err
	}
	announce(profile, rec, s.Ledger)
	return rec, true, nil
}

// LookupKey returns the record queued under key while it is kept, or nil
// when there is none. It writes nothing; EnqueueOnce stays the only way to
// claim a key, so two callers racing past a nil here still queue once.
func LookupKey(dir, key string) (*Record, error) {
	b, err := os.ReadFile(KeyPath(dir, key))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec, err := Load(dir, strings.TrimSpace(string(b)))
	if errors.Is(err, ErrUnknown) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sendqueue: read the record queued under key %q: %w", key, err)
	}
	if rec.Key != key {
		return nil, nil
	}
	return rec, nil
}

// KeyPath is the file naming the record queued under key.
func KeyPath(dir, key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(dir, "keys", hex.EncodeToString(sum[:16]))
}

func newRecord(dir string, s Send, now time.Time) (*Record, error) {
	id, err := NextID(dir, now)
	if err != nil {
		return nil, err
	}
	rec := &Record{
		SendID: id, State: StateQueued, Verdict: "queued", TargetStatus: "unknown",
		SessionID: s.SessionID, SessionTitle: s.SessionTitle, Tool: s.Tool, Message: s.Message, Images: s.Images,
		RequireInputPrompt: s.RequireInputPrompt,
		KickoffRun:         s.KickoffRun,
		CreatedAt:          now.UTC().Format(time.RFC3339Nano), UpdatedAt: now.UTC().Format(time.RFC3339Nano),
		Sender:          s.Sender,
		CodexTagged:     s.CodexTagged,
		ClaudeSessionID: s.ClaudeSessionID,
		Key:             s.Key, WaitWhileStopped: s.WaitWhileStopped,
		IgnoreBudget: s.IgnoreBudget,
	}
	if !s.Deadline.IsZero() {
		rec.Deadline = s.Deadline.UTC().Format(time.RFC3339Nano)
	}
	if !s.Running && !s.WaitWhileStopped {
		rec.State, rec.Reason, rec.Verdict = StateFailed, "target not running", "unknown"
	}
	return rec, nil
}

// announce spools a new record to the Comms Ledger (when ledger is set) and
// publishes its state.
func announce(profile string, rec *Record, ledger bool) {
	// Comms Ledger (P3): reuse the queue's durable sender identity.
	if ledger {
		session.SpoolCommsSend(rec.Sender, rec.SessionID, rec.Message, "queue", rec.SendID)
	}
	PublishState(profile, rec)
}

// lockFile takes an exclusive flock on path, creating it.
func lockFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// writeFileAtomic writes b to path through a unique temporary file and a rename.
func writeFileAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// PublishState mirrors a queued send's state on the bus so a client
// following `events follow --kind session.send` never polls send-status.
// sender (additive) lets the sender pick out its own sends.
func PublishState(profile string, r *Record) {
	events.PublishProfile(profile, "session.send", r.SessionID, map[string]string{"send_id": r.SendID, "state": r.State, "verdict": r.Verdict, "reason": r.Reason, "sender": r.Sender})
}

// validWorkerTarget is the hook handler's instance-id guard: a session id
// that matches it cannot be read as a flag or a path.
var validWorkerTarget = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// WorkerHereEnv set to 1 tells SpawnWorker to start the worker from this
// process even when it cannot see its tmux server: the way out for a process
// that stays up there, such as a container that uses the host's tmux or a
// process that outlived its tmux server. The notify daemon sets it for itself,
// so the workers it starts, and the ones they start, are never refused.
const WorkerHereEnv = "AGENTDECK_SEND_WORKER_HERE"

// ErrWorkerConfined: this process runs in a tmux pane but cannot see the tmux
// server, so it is in another PID namespace. That is what a sandbox that ends
// with the command it wraps looks like, and a worker started there would be
// killed with it, at any point of a send. The record stays queued for a
// worker started outside: the notify daemon starts one, as does any `session
// send-status` run there. A container looks the same and stays up; nothing
// tells the two apart from inside, so WorkerHereEnv says so.
var ErrWorkerConfined = errors.New("this process cannot see its tmux server, as in a sandbox, where a delivery worker would end with the sandbox; the notify daemon, or `agent-deck session send-status` outside the sandbox, starts the worker (if this process stays up, as in a container, set " + WorkerHereEnv + "=1 to start it here)")

// confinedFromTmuxServer reports whether the tmux server this process's pane
// belongs to ($TMUX names its pid) is missing from this process table, unless
// WorkerHereEnv says to start workers here all the same.
func confinedFromTmuxServer() bool {
	if runtime.GOOS != "linux" || os.Getenv(WorkerHereEnv) == "1" {
		return false
	}
	parts := strings.Split(os.Getenv("TMUX"), ",")
	if len(parts) < 2 {
		return false
	}
	pid, err := strconv.Atoi(parts[1])
	if err != nil || pid <= 1 {
		return false
	}
	_, err = os.Stat(fmt.Sprintf("/proc/%d", pid))
	return errors.Is(err, fs.ErrNotExist)
}

// SpawnWorker starts a detached worker (`agent-deck session send-worker`)
// for the target. A second worker for the same target exits at once on the
// target lock. sessionID comes from storage or an on-disk queue record, so it
// is checked against the same instance-id guard the hook handler uses before
// it reaches argv.
func SpawnWorker(profile, sessionID string) error {
	if !validWorkerTarget.MatchString(sessionID) || strings.Contains(sessionID, "..") {
		return fmt.Errorf("invalid session id %q", sessionID)
	}
	if confinedFromTmuxServer() {
		return ErrWorkerConfined
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"session", "send-worker", "--target", sessionID}
	if profile != "" {
		args = append([]string{"-p", profile}, args...)
	}
	// #nosec G702 -- exe is this binary (os.Executable), argv is passed as
	// separate arguments with no shell, and sessionID was checked against
	// validWorkerTarget above. gosec's taint analysis does not treat that check
	// as a sanitizer and reaches this call through unrelated flows (#2411).
	cmd := exec.Command(exe, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Reap the worker when it exits. Release alone leaves a long-lived caller
	// (the daemon draining a group queue, the watcher host) with a zombie per
	// worker; a short-lived CLI exits first and init reaps it instead. Nobody
	// joins this goroutine: it ends with the worker, which outlives no caller
	// on purpose (it is detached with Setsid).
	go func() { _ = cmd.Wait() }()
	return nil
}

// KickWorkers starts a worker for every target in dir (or only sessionID)
// that still has an unfinished queued send, e.g. after a reboot killed the
// old workers. A live worker keeps its target lock, so the extra one exits
// at once.
func KickWorkers(profile, dir, sessionID string) {
	for _, target := range PendingTargets(dir) {
		if sessionID == "" || target == sessionID {
			_ = SpawnWorker(profile, target)
		}
	}
}

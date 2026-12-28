package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Batched pane capture for one-shot status passes (`list --json`, the
// remote agent's change probe, `group list`, ...).
//
// A status pass used to start one `tmux capture-pane` process per live
// session: GetStatus and Substate both read CapturePane, whose 500ms cache
// only deduplicates within one session. On a host with many live sessions
// that is N fork+exec+server round trips per listing, and remote clients run
// that listing every few seconds — under memory pressure the forks are what
// make a listing slow enough for polls to pile up.
//
// PrimePaneCaptures captures every given pane with ONE tmux client per socket
// by chaining the commands tmux already accepts as a sequence:
//
//	capture-pane -t A -p -e ; display-message -p MARK-0 ; capture-pane -t B -p -e ; display-message -p MARK-1 ...
//
// Each capture's bytes are exactly what a lone `capture-pane -t X -p -e`
// prints, delimited by a per-call random marker line, and are stored as the
// session's CapturePane cache for capturePrimeTTL. A session whose frame the
// batch could not deliver because its pane vanished is left unprimed and
// captured on its own as before.
//
// A batch that TIMES OUT is different (#3089): the tmux server or the host is
// too loaded to answer one client, so answering each pane with its own client
// only multiplies the load (a 58-pane listing went from 5 tmux calls and
// 0.45 s to 164 calls and 7 s). The panes the batch did not reach are marked
// capture-skipped (for captureSkipTTL) instead, and the rest of that socket's
// chunks are not attempted. While skipped, CapturePane answers with the
// session's last frame if it has one and ErrCaptureTimeout otherwise, which
// every status reader already treats as "keep the previous status and
// substate". CaptureBatchSkips counts those panes for `list --json --stats`
// and `list --json` marks their rows status_source "stale".

const (
	// captureBatchMax bounds the argv of one batched client.
	captureBatchMax = 64
	// captureBatchWorkers bounds how many batched clients one socket runs at
	// once (primeSocketChunks).
	captureBatchWorkers = 4
	// capturePrimeTTL is how long a primed frame serves CapturePane. It
	// covers one status pass on a loaded host; the next pass re-primes.
	capturePrimeTTL = 3 * time.Second
	// captureBatchRetries bounds how often a batch is resumed after a pane
	// vanished mid-sequence (tmux aborts the rest of a sequence when one
	// command fails).
	captureBatchRetries = 2
	// captureSkipTTL is how long a pane a timed-out batch did not reach stays
	// capture-skipped. It covers the rest of a long status pass on a loaded
	// host (the capturePrimeTTL window can end before the last row is read);
	// a later successful prime or any input to the pane ends it sooner.
	captureSkipTTL = 10 * time.Second
)

// captureBatchSkipped counts panes marked capture-skipped after a batch
// timeout (CaptureBatchSkips).
var captureBatchSkipped atomic.Int64

// CaptureBatchSkips is the running count of panes a timed-out batched capture
// left uncaptured and marked capture-skipped instead of capturing each one on
// its own (#3089). A status pass reports its delta as captures_skipped.
func CaptureBatchSkips() int64 { return captureBatchSkipped.Load() }

// captureBatchRun runs one batched tmux client and returns its stdout. A
// package var so tests can count and shape batches without a tmux server.
var captureBatchRun = func(ctx context.Context, socketName string, args []string) ([]byte, error) {
	return commandOutput(tmuxExecContext(ctx, socketName, args...))
}

// PrimePaneCaptures fills the CapturePane cache of every session in sessions
// with one tmux invocation per socket (chunked at captureBatchMax). It returns
// how many sessions were primed. Fewer than two capturable sessions is not
// worth a batch and primes nothing.
func PrimePaneCaptures(sessions []*Session) int {
	pm := GetPipeManager()
	bySocket := make(map[string][]*Session)
	var order []string
	seen := make(map[*Session]bool, len(sessions))
	for _, s := range sessions {
		if s == nil || s.TmuxName() == "" || seen[s] {
			continue
		}
		seen[s] = true
		// A control-mode pipe captures without a subprocess already.
		if pm != nil && pm.IsConnected(s.TmuxName()) {
			continue
		}
		socket := strings.TrimSpace(s.SocketName)
		// A session the fresh default-socket inventory says is gone would
		// abort the sequence; leave it to its own (absent) handling.
		if socket == DefaultSocketName() {
			if exists, fresh := defaultSocketListingFromCache(s.TmuxName()); fresh && !exists {
				continue
			}
		}
		if _, ok := bySocket[socket]; !ok {
			order = append(order, socket)
		}
		bySocket[socket] = append(bySocket[socket], s)
	}
	total := 0
	for _, s := range bySocket {
		total += len(s)
	}
	if total < 2 {
		return 0
	}
	primed := 0
	for _, socket := range order {
		// A socket proven serverless has no pane to capture: every batch
		// would fail on its first capture, and each retry costs one more
		// client (no_server_proof.go).
		if socketUnreachableRecently(socket) {
			forgetPaneFrames(socket)
			continue
		}
		group := bySocket[socket]
		// Panes tmux proves unchanged since their stored frame need no
		// capture (capture_frame_cache.go).
		store := openPaneFrameStore(socket)
		if store != nil {
			now := time.Now()
			rest := make([]*Session, 0, len(group))
			for _, s := range group {
				if frame, ok := store.reuse(s.TmuxName(), now); ok {
					s.primeCapture(frame, now)
					primed++
					paneFramesReused.Add(1)
					continue
				}
				rest = append(rest, s)
			}
			group = rest
		}
		primed += primeSocketChunks(socket, group, store)
		store.save()
	}
	return primed
}

// primeSocketChunks captures one socket's sessions in chunks of at most
// captureBatchMax. A 500-pane fleet is 8 chunks; run one after another their
// tmux round trips (about 11 ms each) were the longest stretch of a
// `list --json` status pass. The first chunk runs alone, as a probe: a socket
// that cannot answer it in time gets no further client (#3089), exactly as
// before. When the probe answers, the remaining chunks run with up to
// captureBatchWorkers clients in flight; the tmux server still answers one at
// a time, but fork, exec and reading the frames overlap.
//
// A timeout among those marks every chunk not yet started capture-skipped and
// stops starting new ones; at most captureBatchWorkers-1 chunks already in
// flight keep their own timeouts.
func primeSocketChunks(socket string, group []*Session, store *paneFrameStore) int {
	if len(group) == 0 {
		return 0
	}
	var chunks [][]*Session
	for len(group) > 0 {
		n := min(len(group), captureBatchMax)
		chunks = append(chunks, group[:n])
		group = group[n:]
	}
	primed, timedOut := primeCaptureChunk(socket, chunks[0], store)
	chunks = chunks[1:]
	if timedOut {
		for _, c := range chunks {
			markCaptureSkipped(c, time.Now())
		}
		return primed
	}
	var (
		next     atomic.Int64
		total    atomic.Int64
		stopping atomic.Bool
		wg       sync.WaitGroup
	)
	for w := 0; w < min(len(chunks), captureBatchWorkers); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(chunks) {
					return
				}
				if stopping.Load() {
					markCaptureSkipped(chunks[i], time.Now())
					continue
				}
				got, to := primeCaptureChunk(socket, chunks[i], store)
				total.Add(int64(got))
				if to {
					stopping.Store(true)
				}
			}
		}()
	}
	wg.Wait()
	return primed + int(total.Load())
}

// primeCaptureChunk captures one chunk of sessions on one socket. When a
// pane disappears mid-sequence tmux stops there; the frames before it are
// kept, the failing pane is skipped and the rest is resumed, at most
// captureBatchRetries times. On a timeout the panes the batch did not reach are
// marked capture-skipped and timedOut is true.
func primeCaptureChunk(socket string, chunk []*Session, store *paneFrameStore) (primed int, timedOut bool) {
	for attempt := 0; len(chunk) > 0 && attempt <= captureBatchRetries; attempt++ {
		marker := captureBatchMarker()
		args := make([]string, 0, len(chunk)*9)
		for i, s := range chunk {
			if i > 0 {
				args = append(args, ";")
			}
			// The marker line also names the pane the capture resolved to
			// (paneFrameKeyFormat), read in the same atomic sequence.
			args = append(args, "capture-pane", "-t", s.TmuxName(), "-p", "-e", ";",
				"display-message", "-p", "-t", s.TmuxName(), marker+strconv.Itoa(i)+tmuxFieldSep+paneFrameKeyFormat)
		}
		timeout := min(tmuxPollTimeout+time.Duration(len(chunk))*50*time.Millisecond, 10*time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		started := time.Now()
		probe := beginServerProbe(socket)
		out, err := captureBatchRun(ctx, socket, args)
		timedOut = ctx.Err() == context.DeadlineExceeded
		cancel()
		frames, keys := splitCaptureBatchKeyed(string(out), marker, len(chunk))
		probe.recordServerPIDFromFrameKeys(keys) // server_pid_record.go
		now := time.Now()
		for i, frame := range frames {
			chunk[i].primeCapture(frame, now)
			store.record(chunk[i].TmuxName(), keys[i], frame, started)
		}
		primed += len(frames)
		if timedOut {
			markCaptureSkipped(chunk[min(len(frames), len(chunk)):], now)
			return primed, true
		}
		if err == nil || len(frames) >= len(chunk) {
			return primed, false
		}
		// frames[len(frames)] is the pane that failed: skip it and resume.
		chunk = chunk[len(frames)+1:]
	}
	return primed, false
}

// markCaptureSkipped marks sessions whose batched capture timed out so their
// CapturePane does not start a tmux client of its own for captureSkipTTL.
func markCaptureSkipped(sessions []*Session, now time.Time) {
	for _, s := range sessions {
		s.cacheMu.Lock()
		s.captureSkipUntil = now.Add(captureSkipTTL)
		s.cacheMu.Unlock()
	}
	captureBatchSkipped.Add(int64(len(sessions)))
}

// splitCaptureBatch returns the frames of a batched capture in order, up to
// the first one whose closing marker is missing (that capture failed or the
// output was cut short).
func splitCaptureBatch(out, marker string, n int) []string {
	frames, _ := splitCaptureBatchKeyed(out, marker, n)
	return frames
}

// splitCaptureBatchKeyed is splitCaptureBatch that also returns, per frame,
// what its marker line printed after the marker and tmuxFieldSep (the pane
// key, paneFrameKeyFormat), or "" when the line has nothing after the marker.
func splitCaptureBatchKeyed(out, marker string, n int) (frames, keys []string) {
	frames = make([]string, 0, n)
	keys = make([]string, 0, n)
	pos := 0
	for i := 0; i < n; i++ {
		tag := marker + strconv.Itoa(i)
		idx, end := -1, -1
		for search := pos; search <= len(out); {
			j := strings.Index(out[search:], tag)
			if j < 0 {
				break
			}
			j += search
			k := j + len(tag)
			if (j == pos || out[j-1] == '\n') && k < len(out) && (out[k] == '\n' || out[k] == tmuxFieldSep[0]) {
				if nl := strings.IndexByte(out[k:], '\n'); nl >= 0 {
					idx, end = j, k+nl
					break
				}
			}
			search = j + 1
		}
		if idx < 0 {
			break
		}
		frames = append(frames, out[pos:idx])
		key := ""
		if rest := out[idx+len(tag) : end]; strings.HasPrefix(rest, tmuxFieldSep) {
			key = rest[len(tmuxFieldSep):]
		}
		keys = append(keys, key)
		pos = end + 1
	}
	return frames, keys
}

// captureBatchMarker is a per-call random delimiter no pane content will
// contain by accident.
func captureBatchMarker() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "agentdeck-capture-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-"
	}
	return "agentdeck-capture-" + hex.EncodeToString(b[:]) + "-"
}

// primeCapture stores a batched frame as this session's CapturePane cache.
func (s *Session) primeCapture(content string, now time.Time) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.cacheContent = content
	s.cacheTime = now
	s.cachePrimedUntil = now.Add(capturePrimeTTL)
	s.captureSkipUntil = time.Time{}
}

// captureCacheFreshLocked reports whether the CapturePane cache may answer
// now: within the 500ms window, or within a batched frame's prime window.
// Caller holds cacheMu.
func (s *Session) captureCacheFreshLocked(now time.Time) bool {
	if s.cacheContent == "" {
		return false
	}
	return now.Sub(s.cacheTime) < 500*time.Millisecond || now.Before(s.cachePrimedUntil)
}

// captureSkippedLocked reports whether a timed-out batch marked this session
// capture-skipped (see markCaptureSkipped) and, if so, what CapturePane
// answers instead of capturing: the last frame when there is one, otherwise
// ErrCaptureTimeout. Caller holds cacheMu.
func (s *Session) captureSkippedLocked(now time.Time) (content string, skipped bool, err error) {
	if !now.Before(s.captureSkipUntil) {
		return "", false, nil
	}
	if s.cacheContent != "" {
		return s.cacheContent, true, nil
	}
	return "", true, ErrCaptureTimeout
}

// CaptureSkipped reports whether this session's pane is capture-skipped: a
// timed-out batched capture did not reach it, so its status and substate are
// not from a frame read in this pass (`list --json` reports
// status_source "stale").
func (s *Session) CaptureSkipped() bool {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	return time.Now().Before(s.captureSkipUntil)
}

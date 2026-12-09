package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeFramePane is one pane of the fake tmux server the frame cache tests
// run against: what capture-pane prints for it and its paneFrameKeyFormat.
type fakeFramePane struct {
	frame string
	key   string
}

// fakeFrameServer emulates the batched capture sequence and the active pane
// listing of a tmux server whose panes are panes (by session name).
type fakeFrameServer struct {
	mu       sync.Mutex
	panes    map[string]*fakeFramePane
	batches  int
	listings int
	captured map[string]int
}

func newFakeFrameServer(names []string, activity int64) *fakeFrameServer {
	f := &fakeFrameServer{panes: map[string]*fakeFramePane{}, captured: map[string]int{}}
	for i, n := range names {
		f.panes[n] = &fakeFramePane{
			frame: fmt.Sprintf("\x1b[1mframe of %s\x1b[0m\n$ \n", n),
			key:   fmt.Sprintf("4242|1700000000|%%%d|%d|120x40|0|%d", i, 5000+i, activity),
		}
	}
	return f
}

func (f *fakeFrameServer) set(name string, fn func(p *fakeFramePane)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.panes[name])
}

func (f *fakeFrameServer) batch(_ context.Context, _ string, args []string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batches++
	var out strings.Builder
	var cmd []string
	for _, a := range append(args, ";") {
		if a != ";" {
			cmd = append(cmd, a)
			continue
		}
		target := cmd[2]
		if cmd[0] == "display-message" {
			target = cmd[3]
		}
		p := f.panes[target]
		if p == nil {
			return []byte(out.String()), fmt.Errorf("can't find pane: %s", target)
		}
		switch cmd[0] {
		case "capture-pane":
			f.captured[target]++
			out.WriteString(p.frame)
		case "display-message":
			format := cmd[len(cmd)-1]
			if !strings.HasSuffix(format, tmuxFieldSep+paneFrameKeyFormat) {
				return nil, fmt.Errorf("marker format %q does not print the pane key", format)
			}
			fmt.Fprintf(&out, "%s%s\n", strings.TrimSuffix(format, paneFrameKeyFormat), p.key)
		}
		cmd = nil
	}
	return []byte(out.String()), nil
}

func (f *fakeFrameServer) list(_ context.Context, _ string, args []string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listings++
	var out strings.Builder
	for name, p := range f.panes {
		fmt.Fprintf(&out, "11|%s|%s\n", p.key, name)
		// An inactive pane of the same session must not be taken for it.
		fmt.Fprintf(&out, "10|4242|1700000000|%%99|99|80x24|0|1|%s\n", name)
	}
	return []byte(out.String()), nil
}

func (f *fakeFrameServer) counts() (batches, listings int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.batches, f.listings
}

// withFakeFrameServer routes the batched capture and the pane listing to f
// and keeps frames in a private temp directory.
func withFakeFrameServer(t *testing.T, f *fakeFrameServer, dir string) {
	t.Helper()
	withCaptureBatchRun(t, f.batch)
	prevList, prevDir := paneListRun, paneFrameCacheDir
	paneListRun = f.list
	paneFrameCacheDir = func() string { return dir }
	t.Cleanup(func() { paneListRun, paneFrameCacheDir = prevList, prevDir })
}

func frameNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("agentdeck_frame_%d", i)
	}
	return out
}

// sessionsFor is a fresh set of Session values, as a new CLI process has.
func sessionsFor(names []string, socket string) []*Session {
	out := make([]*Session, len(names))
	for i, n := range names {
		out[i] = &Session{Name: n, SocketName: socket}
	}
	return out
}

// primeWithPrefetch is a status pass as RefreshInstancesForCLIStatus runs it:
// the pane listing is prefetched, then the batched capture primes.
func primeWithPrefetch(sessions []*Session) int {
	wait := PrefetchPaneFrameKeys(sessions)
	defer wait()
	return PrimePaneCaptures(sessions)
}

func privateTempDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pane-frames")
	return dir
}

// TestPrimePaneCapturesReusesUnchangedFrames: a second status pass (a new
// process) over panes tmux shows unchanged since they were captured starts
// no batched capture client and serves byte-identical frames.
func TestPrimePaneCapturesReusesUnchangedFrames(t *testing.T) {
	names := frameNames(70) // two chunks
	srv := newFakeFrameServer(names, time.Now().Add(-time.Hour).Unix())
	withFakeFrameServer(t, srv, privateTempDir(t))

	first := sessionsFor(names, "frames-a")
	if got := primeWithPrefetch(first); got != len(names) {
		t.Fatalf("first pass primed %d of %d", got, len(names))
	}
	batches1, _ := srv.counts()
	if batches1 == 0 {
		t.Fatal("first pass ran no batched capture")
	}

	reusedBefore := PaneFramesReused()
	second := sessionsFor(names, "frames-a")
	if got := primeWithPrefetch(second); got != len(names) {
		t.Fatalf("second pass primed %d of %d", got, len(names))
	}
	if batches2, _ := srv.counts(); batches2 != batches1 {
		t.Fatalf("second pass over unchanged panes ran %d batched capture clients, want 0", batches2-batches1)
	}
	if got := PaneFramesReused() - reusedBefore; got != int64(len(names)) {
		t.Fatalf("reused %d frames, want %d", got, len(names))
	}
	for _, s := range second {
		got, err := s.CapturePane()
		if err != nil {
			t.Fatalf("%s: CapturePane: %v", s.Name, err)
		}
		if want := srv.panes[s.Name].frame; got != want {
			t.Fatalf("%s: reused frame %q, want %q", s.Name, got, want)
		}
	}
}

// TestPrimePaneCapturesRecapturesChangedPanes: any change in a pane's key
// (output, resize, new process, dead pane, new server) or output in the
// second the frame was captured makes that pane, and only it, capture again.
func TestPrimePaneCapturesRecapturesChangedPanes(t *testing.T) {
	old := time.Now().Add(-time.Hour).Unix()
	changes := map[string]func(p *fakeFramePane){
		"output": func(p *fakeFramePane) {
			p.frame = "new output\n"
			p.key = strings.Replace(p.key, fmt.Sprint(old), fmt.Sprint(old+5), 1)
		},
		"resize":  func(p *fakeFramePane) { p.key = strings.Replace(p.key, "120x40", "100x30", 1) },
		"process": func(p *fakeFramePane) { p.key = strings.Replace(p.key, "|500", "|900", 1) },
		"dead":    func(p *fakeFramePane) { p.key = strings.Replace(p.key, "|0|", "|1|", 1) },
		"server":  func(p *fakeFramePane) { p.key = strings.Replace(p.key, "4242|", "4343|", 1) },
	}
	for what, change := range changes {
		t.Run(what, func(t *testing.T) {
			names := frameNames(5)
			srv := newFakeFrameServer(names, old)
			withFakeFrameServer(t, srv, privateTempDir(t))
			primeWithPrefetch(sessionsFor(names, "frames-b"))
			srv.set(names[2], change)

			second := sessionsFor(names, "frames-b")
			primeWithPrefetch(second)
			for _, n := range names {
				want := 1
				if n == names[2] {
					want = 2
				}
				if got := srv.captured[n]; got != want {
					t.Fatalf("%s captured %d times, want %d", n, got, want)
				}
			}
			if got, _ := second[2].CapturePane(); got != srv.panes[names[2]].frame {
				t.Fatalf("changed pane served %q, want its new frame", got)
			}
		})
	}

	t.Run("activity in the capture second", func(t *testing.T) {
		names := frameNames(3)
		srv := newFakeFrameServer(names, time.Now().Unix()+1) // not before the capture second
		withFakeFrameServer(t, srv, privateTempDir(t))
		primeWithPrefetch(sessionsFor(names, "frames-c"))
		primeWithPrefetch(sessionsFor(names, "frames-c"))
		for _, n := range names {
			if got := srv.captured[n]; got != 2 {
				t.Fatalf("%s captured %d times, want 2 (output may have followed the capture)", n, got)
			}
		}
	})
}

// TestPrimePaneCapturesStoresFramesOnlyPrivately: without a runtime directory,
// or with one others can read, nothing is listed, stored or reused.
func TestPrimePaneCapturesStoresFramesOnlyPrivately(t *testing.T) {
	names := frameNames(4)
	old := time.Now().Add(-time.Hour).Unix()

	t.Run("no runtime dir", func(t *testing.T) {
		srv := newFakeFrameServer(names, old)
		withFakeFrameServer(t, srv, "")
		primeWithPrefetch(sessionsFor(names, "frames-d"))
		primeWithPrefetch(sessionsFor(names, "frames-d"))
		if batches, listings := srv.counts(); batches != 2 || listings != 0 {
			t.Fatalf("batches=%d listings=%d, want 2 and 0", batches, listings)
		}
	})

	t.Run("shared dir", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "shared")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		srv := newFakeFrameServer(names, old)
		withFakeFrameServer(t, srv, dir)
		primeWithPrefetch(sessionsFor(names, "frames-e"))
		primeWithPrefetch(sessionsFor(names, "frames-e"))
		if batches, _ := srv.counts(); batches != 2 {
			t.Fatalf("batches=%d, want 2 (a group-readable dir must not hold frames)", batches)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("frames written to a shared dir: %v", entries)
		}
	})

	t.Run("file mode", func(t *testing.T) {
		dir := privateTempDir(t)
		srv := newFakeFrameServer(names, old)
		withFakeFrameServer(t, srv, dir)
		primeWithPrefetch(sessionsFor(names, "frames-f"))
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("frame files = %v, %v; want one", entries, err)
		}
		fi, err := os.Stat(filepath.Join(dir, entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("frame file mode %v, want 0600", fi.Mode().Perm())
		}
		di, _ := os.Stat(dir)
		if di.Mode().Perm() != 0o700 {
			t.Fatalf("frame dir mode %v, want 0700", di.Mode().Perm())
		}
	})
}

// TestPrefetchPaneFrameKeysFeedsPrime: the listing started ahead of the prime
// is the one the prime uses; it is not listed twice.
func TestPrefetchPaneFrameKeysFeedsPrime(t *testing.T) {
	names := frameNames(6)
	srv := newFakeFrameServer(names, time.Now().Add(-time.Hour).Unix())
	withFakeFrameServer(t, srv, privateTempDir(t))
	primeWithPrefetch(sessionsFor(names, "frames-g"))
	_, listings1 := srv.counts()

	second := sessionsFor(names, "frames-g")
	wait := PrefetchPaneFrameKeys(second)
	PrimePaneCaptures(second)
	wait()
	batches, listings := srv.counts()
	if listings-listings1 != 1 {
		t.Fatalf("second pass listed panes %d times, want 1", listings-listings1)
	}
	if batches != 1 {
		t.Fatalf("batches=%d, want only the first pass's", batches)
	}

	// A single session is never batched, so nothing is prefetched for it.
	PrefetchPaneFrameKeys(second[:1])()
	if _, l := srv.counts(); l != listings {
		t.Fatal("prefetched a listing for a pass that does not batch")
	}
}

func TestSplitCaptureBatchKeyed(t *testing.T) {
	m := "agentdeck-capture-x-"
	out := "a\n" + m + "0|k0\n" + m + "1\nb\n" + m + "10|k10\n"
	frames, keys := splitCaptureBatchKeyed(out, m, 2)
	if len(frames) != 2 || frames[0] != "a\n" || frames[1] != "" || keys[0] != "k0" || keys[1] != "" {
		t.Fatalf("frames=%q keys=%q", frames, keys)
	}
	// marker 1 must not match marker 10's line.
	frames, _ = splitCaptureBatchKeyed("x\n"+m+"10|k\n", m, 2)
	if len(frames) != 0 {
		t.Fatalf("marker 1 matched marker 10: %q", frames)
	}
}

// TestPrimePaneCapturesWithoutPrefetchStartsNoListing: a prime whose listing
// was not prefetched (or failed) captures as before and starts no tmux client
// of its own: on a server too slow to answer, the probe batch stays the only
// client (#3089).
func TestPrimePaneCapturesWithoutPrefetchStartsNoListing(t *testing.T) {
	names := frameNames(4)
	srv := newFakeFrameServer(names, time.Now().Add(-time.Hour).Unix())
	withFakeFrameServer(t, srv, privateTempDir(t))
	primeWithPrefetch(sessionsFor(names, "frames-h"))
	_, listings := srv.counts()

	PrimePaneCaptures(sessionsFor(names, "frames-h"))
	batches, listings2 := srv.counts()
	if listings2 != listings {
		t.Fatalf("a prime without a prefetched listing listed panes %d times, want 0", listings2-listings)
	}
	if batches != 2 {
		t.Fatalf("batches=%d, want 2 (no reuse without a listing)", batches)
	}

	// A failed prefetch is the same: no second listing, plain capture.
	prev := paneListRun
	paneListRun = func(context.Context, string, []string) ([]byte, error) {
		srv.mu.Lock()
		srv.listings++
		srv.mu.Unlock()
		return nil, context.DeadlineExceeded
	}
	t.Cleanup(func() { paneListRun = prev })
	primeWithPrefetch(sessionsFor(names, "frames-h"))
	if batches, listings3 := srv.counts(); listings3 != listings2+1 || batches != 3 {
		t.Fatalf("after a failed prefetch: listings +%d batches=%d, want +1 and 3", listings3-listings2, batches)
	}
}

// TestPaneFrameStoreDropsGoneSessions: the frame of a session that no longer
// exists is removed even by a pass that captured nothing.
func TestPaneFrameStoreDropsGoneSessions(t *testing.T) {
	names := frameNames(3)
	dir := privateTempDir(t)
	srv := newFakeFrameServer(names, time.Now().Add(-time.Hour).Unix())
	withFakeFrameServer(t, srv, dir)
	primeWithPrefetch(sessionsFor(names, "frames-i"))
	srv.mu.Lock()
	delete(srv.panes, names[2])
	srv.mu.Unlock()
	primeWithPrefetch(sessionsFor(names[:2], "frames-i"))
	if batches, _ := srv.counts(); batches != 1 {
		t.Fatalf("batches=%d, want 1 (the remaining panes are reusable)", batches)
	}
	entries, _ := os.ReadDir(dir)
	data, err := readPrivateFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "frame of "+names[2]) {
		t.Fatal("the frame of a session that is gone is still stored")
	}
}

func TestSweepPaneFrameTemps(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, ".frames-old")
	fresh := filepath.Join(dir, ".frames-new")
	keep := filepath.Join(dir, "abc.frames")
	for _, p := range []string{old, fresh, keep} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * paneFrameTempMaxAge)
	_ = os.Chtimes(old, past, past)
	_ = os.Chtimes(keep, past, past)
	sweepPaneFrameTemps(dir, time.Now())
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old temp file not swept")
	}
	for _, p := range []string{fresh, keep} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s removed: %v", p, err)
		}
	}
}

// TestPaneFrameKeyRealTmux: on a real tmux server the key the capture
// sequence prints equals the key the listing prints, so an unchanged pane is
// reused, and pane output changes the key, so the pane is captured again.
func TestPaneFrameKeyRealTmux(t *testing.T) {
	skipIfNoTmuxBinary(t)
	socket := fmt.Sprintf("frames-real-%d", os.Getpid())
	names := []string{"agentdeck_frames_real_a", "agentdeck_frames_real_b"}
	for _, n := range names {
		if out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", n, "-x", "80", "-y", "24", "sh").CombinedOutput(); err != nil {
			t.Fatalf("new-session: %v %s", err, out)
		}
		n := n
		t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-session", "-t", n).Run() })
	}
	prevDir := paneFrameCacheDir
	dir := privateTempDir(t)
	paneFrameCacheDir = func() string { return dir }
	t.Cleanup(func() { paneFrameCacheDir = prevDir })
	var batches int
	var mu sync.Mutex
	prevRun := captureBatchRun
	captureBatchRun = func(ctx context.Context, sock string, args []string) ([]byte, error) {
		mu.Lock()
		batches++
		mu.Unlock()
		return prevRun(ctx, sock, args)
	}
	t.Cleanup(func() { captureBatchRun = prevRun })

	// Window activity has one-second resolution: wait until every pane's
	// last output is in a second before the current one, so the capture
	// that follows starts in a later second.
	settle := func() {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			quiet := true
			for _, n := range names {
				out, err := exec.Command("tmux", "-L", socket, "display-message", "-p", "-t", n, "#{window_activity}").Output()
				if err != nil {
					t.Fatal(err)
				}
				var act int64
				fmt.Sscan(strings.TrimSpace(string(out)), &act)
				if act >= time.Now().Unix() {
					quiet = false
				}
			}
			if quiet {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("panes kept printing for 10s")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	time.Sleep(300 * time.Millisecond) // let sh print its prompt
	settle()
	first := sessionsFor(names, socket)
	if got := primeWithPrefetch(first); got != 2 {
		t.Fatalf("first pass primed %d, want 2", got)
	}
	time.Sleep(1100 * time.Millisecond) // the second pass must start after the capture second
	second := sessionsFor(names, socket)
	primeWithPrefetch(second)
	if batches != 1 {
		t.Fatalf("unchanged panes: %d batched clients, want 1 (the listing key must equal the capture key)", batches)
	}
	for i, s := range second {
		live, err := exec.Command("tmux", "-L", socket, "capture-pane", "-t", names[i], "-p", "-e").Output()
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := s.CapturePane(); got != string(live) {
			t.Fatalf("%s: reused frame differs from a live capture", names[i])
		}
	}

	if err := exec.Command("tmux", "-L", socket, "send-keys", "-t", names[0], "echo changed", "Enter").Run(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	third := sessionsFor(names, socket)
	primeWithPrefetch(third)
	if batches != 2 {
		t.Fatalf("after output: %d batched clients, want 2", batches)
	}
	if got, _ := third[0].CapturePane(); !strings.Contains(got, "changed") {
		t.Fatalf("changed pane served a stale frame: %q", got)
	}
}

// TestPaneFrameDirUnder: frames are kept below a runtime dir only this user
// can enter, whatever mode the shared agent-deck directory below it has
// (identity injection creates it with the umask mode, 0775 under umask 002).
func TestPaneFrameDirUnder(t *testing.T) {
	rt := t.TempDir()
	if err := os.Chmod(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(rt, "agent-deck")
	if err := os.Mkdir(parent, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o775); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(parent, "pane-frames")
	if got := paneFrameDirUnder(rt); got != want {
		t.Fatalf("umask-mode agent-deck dir: got %q, want %q", got, want)
	}
	if !privateDir(want) {
		t.Fatal("frame dir below a private runtime dir rejected")
	}

	if got := paneFrameDirUnder("relative/run"); got != "" {
		t.Fatalf("relative runtime dir accepted: %q", got)
	}
	open := t.TempDir()
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := paneFrameDirUnder(open); got != "" {
		t.Fatalf("runtime dir others can enter accepted: %q", got)
	}
	linked := t.TempDir()
	if err := os.Chmod(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(linked, "agent-deck")); err != nil {
		t.Fatal(err)
	}
	if got := paneFrameDirUnder(linked); got != "" {
		t.Fatalf("symlinked agent-deck dir accepted: %q", got)
	}
}

// TestForgetPaneFrames: the frames of a socket whose server is gone are
// removed, others stay.
func TestForgetPaneFrames(t *testing.T) {
	names := frameNames(3)
	dir := privateTempDir(t)
	srv := newFakeFrameServer(names, time.Now().Add(-time.Hour).Unix())
	withFakeFrameServer(t, srv, dir)
	primeWithPrefetch(sessionsFor(names, "frames-j"))
	primeWithPrefetch(sessionsFor(names, "frames-k"))
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("frame files = %d, want 2", len(entries))
	}
	forgetPaneFrames("frames-j")
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("frame files after forgetting one socket = %d, want 1", len(entries))
	}
}

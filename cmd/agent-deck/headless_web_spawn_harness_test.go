package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Headless web spawn harness (issue #3419 follow-up).
//
// Runs the real `agent-deck web --no-tui` binary against a real tmux server
// holding N quiet Claude-like sessions, keeps one browser-like client on the
// menu event stream, and counts the processes the web server starts:
//
//   - by name, through PATH shims that log each exec before handing over to
//     the real binary (tmux subcommands are logged too);
//   - in total, from the PID allocator of the test's PID namespace (a fresh
//     process before and after the window), which also sees execs by
//     absolute path. It includes Go runtime threads and tmux's own forks, so
//     it is an upper bound.
//
// It is opt-in and takes about two minutes:
//
//	deck-test -count=1 -run TestHeadlessWebSpawnHarness ./cmd/agent-deck -args -headless-spawn-harness
//
// Flags (after -args): -headless-spawn-sessions (default 55),
// -headless-spawn-window (default 60s), -headless-spawn-max (spawns/s the
// shim count must stay under; 0 = report only).
var (
	headlessSpawnHarness  = flag.Bool("headless-spawn-harness", false, "run the headless web spawn harness")
	headlessSpawnSessions = flag.Int("headless-spawn-sessions", 55, "sessions for the headless web spawn harness")
	headlessSpawnWindow   = flag.Duration("headless-spawn-window", 60*time.Second, "measurement window for the headless web spawn harness")
	headlessSpawnArgv     = flag.Bool("headless-spawn-argv", false, "log full argv per exec instead of the subcommand")
	headlessSpawnMax      = flag.Float64("headless-spawn-max", 0, "fail when the headless web server starts more processes per second than this (0 = report only)")
)

// spawnMarkerRE matches the random per-call delimiters of batched tmux
// clients (agentdeck-poll-<hex>-, agentdeck-capture-<hex>-).
var spawnMarkerRE = regexp.MustCompile(`(agentdeck-(?:poll|capture)-)[0-9a-z]+-`)

// fakeClaudeScript draws a Claude-like idle screen (title, prompt) and then
// waits on its terminal without starting children, so the pane's foreground
// command stays "claude" and its activity stays still.
const fakeClaudeScript = `#!/bin/sh
printf '\033]2;\342\234\263 Claude Code\033\\'
printf '\342\234\273 Welcome to Claude Code\n\n'
printf '\342\224\200\342\224\200\342\224\200\342\224\200\n\342\235\257 \n\342\224\200\342\224\200\342\224\200\342\224\200\n  ? for shortcuts\n'
while IFS= read -r _; do :; done
`

// spawnShimScript logs "<name> <first non-flag arg>" and execs the real
// binary from the original PATH.
const spawnShimScript = `#!/bin/sh
n=${0##*/}
sub=""
for a in "$@"; do
	case "$a" in
	-*) ;;
	*) sub="$a"; break ;;
	esac
done
if [ "$n" = tmux ]; then
	# skip "-L name" / "-S path" so the subcommand is logged
	prev=""
	sub=""
	for a in "$@"; do
		case "$prev" in -L|-S|-f) prev=""; continue ;; esac
		case "$a" in
		-L|-S|-f) prev="$a" ;;
		-*) ;;
		*) sub="$a"; break ;;
		esac
	done
fi
if [ -n "$SPAWN_HARNESS_ARGV" ]; then
	printf '%s %s\n' "$n" "$*" >> "$SPAWN_HARNESS_LOG"
else
	printf '%s %s\n' "$n" "$sub" >> "$SPAWN_HARNESS_LOG"
fi
PATH="$SPAWN_HARNESS_REAL_PATH" exec "$n" "$@"
`

func TestHeadlessWebSpawnHarness(t *testing.T) {
	if !*headlessSpawnHarness {
		t.Skip("opt-in: pass -args -headless-spawn-harness")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	bin := channelsCLIBinary(t)
	n := *headlessSpawnSessions

	root := t.TempDir()
	home := filepath.Join(root, "home")
	tmuxTmp := filepath.Join(root, "tmux")
	fakeBin := filepath.Join(root, "fakebin")
	shimDir := filepath.Join(root, "shims")
	projects := filepath.Join(root, "projects")
	spawnLog := filepath.Join(root, "spawns.log")
	for _, d := range []string{home, tmuxTmp, fakeBin, shimDir, projects, filepath.Join(home, ".agent-deck")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(fakeClaudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	const socket = "spawnharness"
	cfg := "[tmux]\nsocket_name = \"" + socket + "\"\n"
	if err := os.WriteFile(filepath.Join(home, ".agent-deck", "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	realPath := fakeBin + string(os.PathListSeparator) + os.Getenv("PATH")
	writeSpawnShims(t, shimDir, realPath)

	baseEnv := []string{
		"HOME=" + home,
		"TMUX_TMPDIR=" + tmuxTmp,
		"AGENTDECK_SKIP_UPDATE_CHECK=1",
		"AGENTDECK_SUPPRESS_TMUX_WARNING=1",
		"AGENTDECK_PROFILE=",
		"TERM=xterm-256color",
		"LANG=C.UTF-8",
	}
	cliEnv := append(append([]string{}, baseEnv...), "PATH="+realPath)
	run := func(args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = cliEnv
		cmd.Dir = projects
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("agent-deck %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	t.Cleanup(func() {
		k := exec.Command("tmux", "-L", socket, "kill-server")
		k.Env = cliEnv
		_ = k.Run()
	})

	for i := 0; i < n; i++ {
		dir := filepath.Join(projects, fmt.Sprintf("p%02d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		run("-p", "harness", "launch", dir, "-t", fmt.Sprintf("s%02d", i), "-g", "harness", "-c", "claude")
	}

	var listed []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(run("-p", "harness", "list", "--json"), &listed); err != nil {
		t.Fatalf("list --json: %v", err)
	}
	if len(listed) != n {
		t.Fatalf("listed %d sessions, want %d", len(listed), n)
	}
	// Quiet Claude sessions: the Stop hook fired a while ago.
	hooksDir := filepath.Join(home, ".agent-deck", "hooks")
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hookAt := time.Now().Add(-30 * time.Second).Unix()
	for i, s := range listed {
		status := "waiting"
		if i%2 == 1 {
			status = "idle"
		}
		body := fmt.Sprintf(`{"status":%q,"session_id":"claude-%d","event":"Stop","ts":%d}`, status, i, hookAt)
		if err := os.WriteFile(filepath.Join(hooksDir, s.ID+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	port := freeLocalPort(t)
	webEnv := append(append([]string{}, baseEnv...),
		"PATH="+shimDir,
		"SPAWN_HARNESS_LOG="+spawnLog,
		"SPAWN_HARNESS_REAL_PATH="+realPath,
	)
	if *headlessSpawnArgv {
		webEnv = append(webEnv, "SPAWN_HARNESS_ARGV=1")
	}
	webCtx, stopWeb := context.WithCancel(context.Background())
	web := exec.CommandContext(webCtx, bin, "-p", "harness", "web", "--no-tui", "--listen", "127.0.0.1:"+port)
	web.Env = webEnv
	web.Dir = projects
	webOut := filepath.Join(root, "web.out")
	outFile, err := os.Create(webOut)
	if err != nil {
		t.Fatal(err)
	}
	web.Stdout, web.Stderr = outFile, outFile
	if err := web.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopWeb()
		_ = web.Wait()
		_ = outFile.Close()
	})

	base := "http://127.0.0.1:" + port
	waitHTTP(t, base+"/healthz", webOut)

	// One browser tab: the menu event stream stays open for the whole run.
	streamCtx, stopStream := context.WithCancel(context.Background())
	defer stopStream()
	events := make(chan int, 1)
	go func() {
		req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, base+"/events/menu", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			events <- -1
			return
		}
		defer resp.Body.Close()
		count := 0
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "event: menu") {
				count++
			}
		}
		events <- count
	}()

	time.Sleep(20 * time.Second) // warm up: first passes, quiet memo, pipes
	startLines := countLines(t, spawnLog)
	startPID := probePID(t)
	start := time.Now()
	time.Sleep(*headlessSpawnWindow)
	endPID := probePID(t)
	elapsed := time.Since(start).Seconds()
	lines := readLinesFrom(t, spawnLog, startLines)
	stopStream()
	if got := <-events; got < 1 {
		t.Fatalf("menu stream delivered %d menu events; web output:\n%s", got, tail(webOut))
	}

	byName := map[string]int{}
	for _, l := range lines {
		// Batch delimiters are random per call; fold them.
		byName[spawnMarkerRE.ReplaceAllString(l, "${1}X-")]++
	}
	keys := make([]string, 0, len(byName))
	for k := range byName {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return byName[keys[i]] > byName[keys[j]] })
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "  %5d  %s\n", byName[k], k)
	}
	rate := float64(len(lines)) / elapsed
	pidRate := float64(endPID-startPID-1) / elapsed
	t.Logf("headless web, %d quiet sessions, %.0fs window: %d execs (%.2f/s); PID allocations %.2f/s (upper bound: threads and tmux forks included)\n%s",
		n, elapsed, len(lines), rate, pidRate, b.String())
	if max := *headlessSpawnMax; max > 0 && rate > max {
		t.Fatalf("headless web started %.2f processes/s at %d sessions, want <= %.2f", rate, n, max)
	}
}

func writeSpawnShims(t *testing.T, shimDir, realPath string) {
	t.Helper()
	shim := filepath.Join(shimDir, ".spawn-shim")
	if err := os.WriteFile(shim, []byte(spawnShimScript), 0o755); err != nil {
		t.Fatal(err)
	}
	skip := map[string]bool{"sh": true, "dash": true, "bash": true, "env": true}
	for _, dir := range filepath.SplitList(realPath) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if skip[name] || strings.HasPrefix(name, ".") {
				continue
			}
			dst := filepath.Join(shimDir, name)
			if _, err := os.Lstat(dst); err == nil {
				continue
			}
			_ = os.Symlink(shim, dst)
		}
	}
}

func freeLocalPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

func waitHTTP(t *testing.T, url, logPath string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("web server did not answer %s; output:\n%s", url, tail(logPath))
}

// probePID starts a short process and returns its PID: the PID namespace's
// allocator position.
func probePID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Wait()
	return pid
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return strings.Count(string(raw), "\n")
}

func readLinesFrom(t *testing.T, path string, from int) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if from >= len(all) {
		return nil
	}
	return all[from:]
}

func tail(path string) string {
	raw, _ := os.ReadFile(path)
	s := string(raw)
	if len(s) > 4000 {
		s = s[len(s)-4000:]
	}
	return s
}

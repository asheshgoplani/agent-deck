package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Idle spawn harness (issue #3657).
//
// Counts the processes one agent-deck process type starts while a fleet of
// quiet sessions sits idle, then while one session changes status, through
// the PATH shims of the headless web harness (writeSpawnShims). Process
// types:
//
//   - notify-daemon: `agent-deck notify-daemon`;
//   - tui: the TUI on a pseudo-terminal;
//   - web: `agent-deck web --no-tui` with no browser attached;
//   - cli: short-lived commands (`list`, `hook-handler`), counted per run.
//
// It is opt-in and takes about three minutes per process type:
//
//	deck-test -count=1 -run TestIdleSpawnHarness ./cmd/agent-deck -args -idle-spawn-harness -idle-spawn-proc=tui
//
// Flags (after -args): -idle-spawn-proc (notify-daemon, tui, web, cli; default
// all), -idle-spawn-sessions (default 20), -idle-spawn-window (default 90s),
// -idle-spawn-warmup (default 75s), -idle-spawn-argv (log full argv).
var (
	idleSpawnHarness  = flag.Bool("idle-spawn-harness", false, "run the idle spawn harness")
	idleSpawnProc     = flag.String("idle-spawn-proc", "notify-daemon,tui,web,cli", "process types for the idle spawn harness")
	idleSpawnSessions = flag.Int("idle-spawn-sessions", 20, "sessions for the idle spawn harness")
	idleSpawnWindow   = flag.Duration("idle-spawn-window", 90*time.Second, "idle measurement window for the idle spawn harness")
	idleSpawnWarmup   = flag.Duration("idle-spawn-warmup", 75*time.Second, "warm-up before the idle window (the TUI sets sessions up lazily, one every few seconds)")
	idleSpawnArgv     = flag.Bool("idle-spawn-argv", false, "log full argv per exec instead of the subcommand")
)

func TestIdleSpawnHarness(t *testing.T) {
	if !*idleSpawnHarness {
		t.Skip("opt-in: pass -args -idle-spawn-harness")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	for _, proc := range strings.Split(*idleSpawnProc, ",") {
		proc = strings.TrimSpace(proc)
		t.Run(proc, func(t *testing.T) { runIdleSpawnHarness(t, proc) })
	}
}

type idleSpawnFleet struct {
	root, home, projects, spawnLog, socket string
	cliEnv, shimEnv                        []string
	bin                                    string
	ids                                    []string
}

func (f *idleSpawnFleet) writeHook(t *testing.T, id, status, event string, at time.Time) {
	t.Helper()
	body := fmt.Sprintf(`{"status":%q,"session_id":"claude-%s","event":%q,"ts":%d}`, status, id, event, at.Unix())
	if err := os.WriteFile(filepath.Join(f.home, ".agent-deck", "hooks", id+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newIdleSpawnFleet(t *testing.T, n int) *idleSpawnFleet {
	t.Helper()
	root := t.TempDir()
	f := &idleSpawnFleet{
		root:     root,
		home:     filepath.Join(root, "home"),
		projects: filepath.Join(root, "projects"),
		spawnLog: filepath.Join(root, "spawns.log"),
		socket:   fmt.Sprintf("idlespawn%d", time.Now().UnixNano()%100000),
		bin:      channelsCLIBinary(t),
	}
	tmuxTmp := filepath.Join(root, "tmux")
	fakeBin := filepath.Join(root, "fakebin")
	shimDir := filepath.Join(root, "shims")
	for _, d := range []string{f.home, tmuxTmp, fakeBin, shimDir, f.projects, filepath.Join(f.home, ".agent-deck", "hooks")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(fakeClaudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "[telemetry]\ndisabled = true\n[updates]\ncheck_enabled = false\n[tmux]\nsocket_name = \"" + f.socket + "\"\n"
	if err := os.WriteFile(filepath.Join(f.home, ".agent-deck", "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	realPath := fakeBin + string(os.PathListSeparator) + os.Getenv("PATH")
	writeSpawnShims(t, shimDir, realPath)
	baseEnv := []string{
		"HOME=" + f.home,
		"TMUX_TMPDIR=" + tmuxTmp,
		"AGENTDECK_SKIP_UPDATE_CHECK=1",
		"AGENTDECK_SUPPRESS_TMUX_WARNING=1",
		"AGENTDECK_PROFILE=",
		"TERM=xterm-256color",
		"LANG=C.UTF-8",
	}
	f.cliEnv = append(append([]string{}, baseEnv...), "PATH="+realPath)
	f.shimEnv = append(append([]string{}, baseEnv...),
		"PATH="+shimDir,
		"SPAWN_HARNESS_LOG="+f.spawnLog,
		"SPAWN_HARNESS_REAL_PATH="+realPath,
	)
	if *idleSpawnArgv {
		f.shimEnv = append(f.shimEnv, "SPAWN_HARNESS_ARGV=1")
	}
	t.Cleanup(func() {
		k := exec.Command("tmux", "-L", f.socket, "kill-server")
		k.Env = f.cliEnv
		_ = k.Run()
	})
	for i := 0; i < n; i++ {
		dir := filepath.Join(f.projects, fmt.Sprintf("p%02d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		f.run(t, "-p", "harness", "launch", dir, "-t", fmt.Sprintf("s%02d", i), "-g", "harness", "-c", "claude")
	}
	var listed []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(f.run(t, "-p", "harness", "list", "--json"), &listed); err != nil {
		t.Fatalf("list --json: %v", err)
	}
	if len(listed) != n {
		t.Fatalf("listed %d sessions, want %d", len(listed), n)
	}
	at := time.Now().Add(-30 * time.Second)
	for i, s := range listed {
		f.ids = append(f.ids, s.ID)
		status := "waiting"
		if i%2 == 1 {
			status = "idle"
		}
		f.writeHook(t, s.ID, status, "Stop", at)
	}
	return f
}

func (f *idleSpawnFleet) run(t *testing.T, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.bin, args...)
	cmd.Env = f.cliEnv
	cmd.Dir = f.projects
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agent-deck %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// start runs args under the shims and returns a stop func.
func (f *idleSpawnFleet) start(t *testing.T, tty bool, args ...string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, f.bin, args...)
	cmd.Env = f.shimEnv
	cmd.Dir = f.projects
	out, err := os.CreateTemp(f.root, "proc-*.out")
	if err != nil {
		t.Fatal(err)
	}
	if tty {
		terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 140, Rows: 45})
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = io.Copy(io.Discard, terminal) }()
		t.Cleanup(func() { _ = terminal.Close() })
	} else {
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		stop()
		_ = cmd.Wait()
		_ = out.Close()
	})
}

// window counts the shim lines logged while during runs.
func (f *idleSpawnFleet) window(t *testing.T, during func()) (lines []string, secs float64) {
	t.Helper()
	from := countLines(t, f.spawnLog)
	start := time.Now()
	during()
	return readLinesFrom(t, f.spawnLog, from), time.Since(start).Seconds()
}

func summarizeSpawns(lines []string) string {
	byName := map[string]int{}
	for _, l := range lines {
		byName[spawnMarkerRE.ReplaceAllString(l, "${1}X-")]++
	}
	keys := make([]string, 0, len(byName))
	for k := range byName {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if byName[keys[i]] != byName[keys[j]] {
			return byName[keys[i]] > byName[keys[j]]
		}
		return keys[i] < keys[j]
	})
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "  %5d  %s\n", byName[k], k)
	}
	return b.String()
}

func runIdleSpawnHarness(t *testing.T, proc string) {
	n := *idleSpawnSessions
	f := newIdleSpawnFleet(t, n)

	if proc == "cli" {
		const runs = 5
		hookIn := fmt.Sprintf(`{"hook_event_name":"Stop","session_id":"claude-x","cwd":%q}`, f.projects)
		for _, c := range []struct {
			name  string
			args  []string
			stdin string
		}{
			{"list", []string{"-p", "harness", "list"}, ""},
			{"hook-handler", []string{"hook-handler"}, hookIn},
		} {
			lines, _ := f.window(t, func() {
				for i := 0; i < runs; i++ {
					cmd := exec.Command(f.bin, c.args...)
					cmd.Env = append(append([]string{}, f.shimEnv...), "AGENTDECK_INSTANCE_ID="+f.ids[0])
					cmd.Dir = f.projects
					cmd.Stdin = strings.NewReader(c.stdin)
					_, _ = cmd.CombinedOutput()
				}
			})
			t.Logf("cli %s: %d runs, %d execs (%.1f per run)\n%s", c.name, runs, len(lines), float64(len(lines))/runs, summarizeSpawns(lines))
		}
		return
	}

	switch proc {
	case "notify-daemon":
		f.start(t, false, "-p", "harness", "notify-daemon")
	case "tui":
		f.start(t, true, "-p", "harness")
	case "web":
		f.start(t, false, "-p", "harness", "web", "--no-tui", "--listen", "127.0.0.1:"+freeLocalPort(t))
	default:
		t.Fatalf("unknown process type %q", proc)
	}
	time.Sleep(*idleSpawnWarmup) // first passes, pipes, bindings, lazy session setup

	idle, idleSecs := f.window(t, func() { time.Sleep(*idleSpawnWindow) })
	t.Logf("%s idle, %d quiet sessions, %.0fs: %d execs (%.2f/s)\n%s", proc, n, idleSecs, len(idle), float64(len(idle))/idleSecs, summarizeSpawns(idle))

	// A status change: one session runs a turn for 6 s and stops.
	id := f.ids[0]
	change, changeSecs := f.window(t, func() {
		f.writeHook(t, id, "running", "UserPromptSubmit", time.Now())
		time.Sleep(6 * time.Second)
		f.writeHook(t, id, "waiting", "Stop", time.Now())
		time.Sleep(14 * time.Second)
	})
	t.Logf("%s status change, %.0fs: %d execs (%.2f/s)\n%s", proc, changeSecs, len(change), float64(len(change))/changeSecs, summarizeSpawns(change))
}

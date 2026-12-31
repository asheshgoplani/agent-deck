package main

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

func TestCapturePanePreservesLeadingSpaces(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "bin", "tmux")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '    ╭box╮\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s := &suite{root: root, project: root, ctx: context.Background(), env: []string{"PATH=/usr/bin:/bin"}}
	got, err := s.capturePane("fixture")
	if err != nil {
		t.Fatal(err)
	}
	if got != "    ╭box╮" {
		t.Fatalf("capture = %q, want first-line indentation", got)
	}
}

func TestScrubRemotePollKeepsDividerFixed(t *testing.T) {
	a := "  ▾ remotes/lab (0) · unreachable: host down · poll 7ms    │ PREVIEW"
	b := "  ▾ remotes/lab (0) · unreachable: host down · poll 12ms   │ PREVIEW"
	if scrubFrame(a) != scrubFrame(b) {
		t.Fatalf("remote rows drift after scrub:\n%s\n%s", scrubFrame(a), scrubFrame(b))
	}
}

var regenerateGoldens = flag.Bool("visualcheck.regenerate", false, "regenerate visual check goldens")

func TestScrubFrameRedactsVolatileText(t *testing.T) {
	cases := []struct {
		name, in, wantContains string
	}{
		{"uuid", "session a1b2c3d4-e5f6-4789-a012-b3c4d5e6f789 attached", "<uuid>"},
		{"version", "Agent Deck v1.16.10", "<version>"},
		{"clock-time", "updated at 14:32:09", "<time>"},
		{"relative-age", "3m ago", "<age> ago"},
		{"shell-tmux-label", "[agentdeck_shell-live_b4a97a39]", "[agentdeck_shell-live_<id>]"},
		{"socket-pid", "tmux -L vc-12345", "vc-<pid>"},
		{"vs16-emoji-padding", "│ 👁️  no viewers", "│ 👁️ no viewers"},
		{"shell-prompt", "host:shell-live user$ ", "<shell-prompt>$"},
		{"shell-prompt-root", "3f2a:shell-live root# ", "<shell-prompt>$"},
		{"sh-root-prompt", "# \n\n", "$ \n\n"},
		{"sh-root-prompt-preview", "     ├─ ● claude-running     │ #", "     ├─ ● claude-running     │ $"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := scrubFrame(c.in)
			if !strings.Contains(got, c.wantContains) {
				t.Fatalf("scrubFrame(%q) = %q, want it to contain %q", c.in, got, c.wantContains)
			}
		})
	}
}

func TestScrubFrameIsIdempotent(t *testing.T) {
	in := "v1.2.3 session f47ac10b-58cc-4372-a567-0e02b2c3d479 at 09:15:00, 5m ago, socket vc-999"
	once := scrubFrame(in)
	twice := scrubFrame(once)
	if once != twice {
		t.Fatalf("scrubFrame is not idempotent:\nonce:  %q\ntwice: %q", once, twice)
	}
}

func TestListBodyLinesExcludesHeaderAndFooterBadges(t *testing.T) {
	// A minimal frame shaped like the real TUI's: a footer hotkey legend
	// paints its key badges with the exact same accent background as a
	// selected row (see cursorHighlightBG), and the header's filter tabs
	// do the same. Both must be excluded or cursor detection false-matches
	// on them (this pinned a real bug found during rehearsal).
	const badgeBG = "\x1b[48;2;121;162;247m"
	frame := strings.Join([]string{
		" Agent Deck",
		"  All " + badgeBG + " \x1b[49m filter",
		"SESSIONS                     ",
		"──────────────────────────── ",
		"  ▾ alpha (7)                ",
		"   ├─ ○ claude-idle claude   ",
		"────────────────────────────────────────────────────────────────────────────────",
		"⏎ " + badgeBG + "Toggle\x1b[49m n/N New",
	}, "\n")
	body := listBodyLines(frame)
	for _, line := range body {
		if strings.Contains(line, badgeBG) {
			t.Fatalf("listBodyLines leaked a header/footer badge line into the body: %q\nfull body: %#v", line, body)
		}
	}
	found := false
	for _, line := range body {
		if strings.Contains(stripANSI(line), "claude-idle") {
			found = true
		}
	}
	if !found {
		t.Fatalf("listBodyLines dropped a real row; body: %#v", body)
	}
}

func TestListBodyLinesKeepsRowBesidePreviewDivider(t *testing.T) {
	frame := strings.Join([]string{
		"SESSIONS                         │ PREVIEW",
		"──────────────────────────────── │ ────────────────────────────────────────",
		"  ▶└─ ■ claude-stopped claude      │ " + strings.Repeat("─", 80),
		"Session: Enter Attach",
	}, "\n")
	if _, found := cursorOnRow(frame, "claude-stopped"); !found {
		t.Fatalf("selected session row was discarded because preview has a divider:\n%s", frame)
	}
}

func TestGalleryRowOrderHasNoDuplicates(t *testing.T) {
	seen := map[string]bool{}
	for _, row := range galleryRowOrder {
		if seen[row] {
			t.Fatalf("galleryRowOrder has a duplicate: %q", row)
		}
		seen[row] = true
	}
}

// TestVisualCheckAgainstRealBinary is the actual visual check: it drives a
// real agent-deck binary through every screen in a private tmux server and
// diffs frames against the committed goldens. It needs Linux (the hook
// fixture and status classification paths are exercised the same way
// production runs them) and a real tmux, so it skips outright on macOS —
// this is the g14-test.sh / `make visual-check` path, never bare `go test`
// on a dev machine. VISUALCHECK_BINARY may name an already-built binary
// (set by `make visual-check`); otherwise this builds cmd/agent-deck itself,
// so a plain `go test ./tools/visualcheck` on the test box is enough.
func TestVisualCheckAgainstRealBinary(t *testing.T) {
	if *regenerateGoldens {
		t.Skip("golden regeneration runs only in TestVisualCheckRegenerateGoldens")
	}
	runVisualCheckTest(t)
}

func TestVisualCheckRegenerateGoldens(t *testing.T) {
	if !*regenerateGoldens {
		t.Skip("pass -args -visualcheck.regenerate explicitly")
	}
	t.Setenv("UPDATE_GOLDEN", "1")
	runVisualCheckTest(t)
}

func runVisualCheckTest(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Skip("run on the g14 test box; see README.md")
	}
	testutil.RequireTmux(t)
	testutil.SkipShort(t, "builds and drives the real agent-deck binary")
	pinVisualCheckEnv(t)
	bin := os.Getenv("VISUALCHECK_BINARY")
	_, thisFile, _, _ := runtime.Caller(0)
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "agent-deck")
		cmd := exec.Command("go", "build", "-o", bin, "./cmd/agent-deck")
		cmd.Dir = repoRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build cmd/agent-deck: %v\n%s", err, out)
		}
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	code := runMain([]string{abs})
	artifacts := artifactDir()
	t.Logf("visualcheck artifacts: %s", artifacts)
	if err := os.MkdirAll(artifacts, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"contact-sheet.html", "visualcheck-report.json"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(artifacts, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if code != 0 {
		t.Fatalf("visualcheck exited %d against %s; see contact-sheet.html in %s", code, abs, artifacts)
	}
}

func TestPreviewShowsLivePane(t *testing.T) {
	frame := func(output ...string) string {
		rows := []string{
			"SESSIONS                     │ PREVIEW",
			"──────────────────────────── │ ──────────────────────",
			"1·▾ alpha (7) ● 1 ◐ 1        │ shell-live  ○ idle",
			"    ▾ backend (3) ● 1        │",
			"     ├─ ✕ codex-idle codex   │ ─────── Output ───────",
		}
		for _, o := range output {
			rows = append(rows, "     ├─ ● claude-ru… claude  │ "+o)
		}
		rows = append(rows,
			"  ▶└─ ○ shell-live shell     │",
			"                             │",
			"────────────────────────────────────────────────────",
			"⏎ Attach n/N New │ ↑↓ Nav q Quit",
		)
		return strings.Join(rows, "\n")
	}
	live := "$ \n\n\n"
	cases := []struct {
		name string
		pane string
		want bool
	}{
		{"refreshed", frame("$"), true},
		{"pre-attach cache", frame("$  export AGENTDECK_INSTANCE_ID=ab-cd AGENTDECK_PRO...", "/identity/ab-cd/identity.md", "$"), false},
		{"truncated live line", frame("$ echo hel..."), false},
		{"empty preview", frame(), false},
		{"no output section yet", "SESSIONS │ PREVIEW\n  ▶└─ ○ shell-live shell │ $", false},
		{"attached pane", "$ ", false},
	}
	for _, c := range cases {
		if got := previewShowsLivePane(c.pane, live); got != c.want {
			t.Errorf("%s: previewShowsLivePane = %v, want %v\n%s", c.name, got, c.want, c.pane)
		}
	}
	if !previewShowsLivePane(frame("$ echo hel..."), "$ echo hello world\n") {
		t.Error("a preview line truncated with ... should match the live line it abbreviates")
	}
	if !previewShowsLivePane(frame("$ echo hel…"), "$ echo hello world\n") {
		t.Error("a preview line truncated with … should match the live line it abbreviates")
	}
	goldens, err := filepath.Glob(filepath.Join("testdata", "golden", "13-detach-shell_*.golden"))
	if err != nil || len(goldens) == 0 {
		t.Fatalf("no 13-detach-shell goldens found: %v", err)
	}
	for _, g := range goldens {
		b, err := os.ReadFile(g)
		if err != nil {
			t.Fatal(err)
		}
		if !previewShowsLivePane(string(b), live) {
			t.Errorf("%s: the approved frame should count as a refreshed preview", g)
		}
	}
}

func TestClippedDialogBorder(t *testing.T) {
	whole := "  ╭────╮\n  │ hi │\n  ╰────╯"
	if reason := clippedDialogBorder(whole); reason != "" {
		t.Fatalf("whole box reported clipped: %s", reason)
	}
	clipped := "  │ hi │\n  ╰────╯"
	if clippedDialogBorder(clipped) == "" {
		t.Fatal("box without its top border was not reported")
	}
}

// TestCommittedGoldensKeepWholeDialogBoxes scans every committed frame for a
// dialog that lost its top or bottom border (17-local-search at 80x24 lost
// its top border once round 1's fitter and round 5's search composed).
func TestCommittedGoldensKeepWholeDialogBoxes(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(goldenDir, "*.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no goldens under %s", goldenDir)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if reason := clippedDialogBorder(string(data)); reason != "" {
			t.Errorf("%s: %s", filepath.Base(path), reason)
		}
	}
}

func TestTodayAcrossMidnight(t *testing.T) {
	start := time.Date(2026, 12, 30, 23, 59, 30, 0, time.UTC)
	loc, err := time.LoadLocation(visualTimeZone(start))
	if err != nil {
		t.Fatal(err)
	}
	for _, elapsed := range []time.Duration{0, time.Minute, 100 * time.Second} {
		now := start.Add(elapsed)
		t.Run(now.Format(time.TimeOnly), func(t *testing.T) {
			if !session.TimeFilterToday.Matches(start, now.In(loc)) {
				t.Fatal("Today lost the seeded session")
			}
		})
	}
}

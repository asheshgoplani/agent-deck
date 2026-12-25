package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The frames in testdata/codex-recovery are captures (tmux capture-pane -e) of
// real Codex with the recovery message typed into its composer. Codex 0.177.1
// and later draw it between two lines, or fill it with a colour when they know
// the terminal's background; older ones leave blank rows around it, or fill it.
const codexRecoveryFrames = "testdata/codex-recovery"

var codexRecoveryToken = regexp.MustCompile(`[0-9a-f]{8}-[0-9]{10}`)

// codexRecoveryAgent shows the first frame, and once the recovery message is
// typed the second one with this message's token. An Enter brings the first
// frame back, but the first ones ($ignore) do nothing. Every key is noted.
const codexRecoveryAgent = `#!/bin/bash
show() { stty sane; printf '\033[0m\033[2J\033[H'; printf '%s' "$1"; stty raw -echo; }
empty=$(cat empty) typed=$(cat typed) got= ignore=$(cat ignore)
show "$empty"; : > up
while IFS= read -r -N1 c; do
  printf k >> keys
  case "$c" in
  $'\r'|$'\n')
    echo enter >> enters
    if [ "$ignore" -gt 0 ]; then ignore=$((ignore-1)); else got=; show "$empty"; fi;;
  *)
    got=$got$c
    if [[ $got =~ token:\ ([0-9a-f]{8}-[0-9]{10})\.$ ]]; then show "${typed//TOKEN/${BASH_REMATCH[1]}}"; fi;;
  esac
done
`

// codexRecoveryPane starts the stand-in for Codex in a real pane of this size.
func codexRecoveryPane(t *testing.T, size, empty, typed, ignore string) (*Instance, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"empty":     codexRecoveryScreen(empty),
		"typed":     codexRecoveryScreen(typed),
		"ignore":    ignore,
		"bin/codex": codexRecoveryAgent,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	inst := NewInstanceWithTool("codex-recovery", dir, "codex")
	inst.IsConductor = true
	name := inst.tmuxSession.Name
	cols, rows, _ := strings.Cut(size, "x")
	if out, err := exec.Command("tmux", "new-session", "-d", "-s", name, "-x", cols, "-y", rows, "-c", dir, "bin/codex", ";", "set-option", "-t", name, "status", "off").CombinedOutput(); err != nil {
		t.Fatalf("tmux: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "up")); err == nil {
			return inst, dir
		}
		if time.Now().After(deadline) {
			t.Fatal("the stand-in for Codex did not start")
		}
	}
}

func readCodexRecoveryFrame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(codexRecoveryFrames, name+".ansi"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(string(b), "\n")
}

// codexRecoveryScreen makes a frame printable: a capture has no trace of the
// colour of blank cells, so each row is filled before its text is written.
func codexRecoveryScreen(frame string) string {
	leading := regexp.MustCompile(`^(\x1b\[[0-9;]*m)*`)
	rows := strings.Split(codexRecoveryToken.ReplaceAllString(frame, "TOKEN"), "\n")
	for i, r := range rows {
		at := len(leading.FindString(r))
		rows[i] = r[:at] + "\x1b[K" + r[at:]
	}
	return strings.Join(rows, "\r\n")
}

// A Codex conductor's recovery turn, from the empty composer to the Enter, on a
// real pane: submitted whenever the composer holds exactly the message, in
// every look and width, and never when it holds anything else.
func TestConductorRecoveryCodexComposer(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes for several seconds; runs in CI without -short")
	skipIfNoTmuxBinary(t)
	type run struct {
		box, size, typed, ignore string
		enters                   int
	}
	var runs []run
	for _, box := range []string{"0.167.0-plain", "0.167.0-filled", "0.169.1-plain", "0.169.1-filled", "0.177.1-lined", "0.177.1-filled", "0.180.0-lined", "0.180.0-filled"} {
		for _, size := range []string{"200x50", "80x24", "42x40"} {
			runs = append(runs, run{box, size, "body", "0", 1})
		}
	}
	runs = append(runs,
		run{"0.177.1-filled", "42x40", "live", "0", 1},
		run{"0.167.0-plain", "42x50", "live", "0", 1},
		run{"0.169.1-plain", "42x50", "live", "0", 1},
		// Other footers: the model alone, and an empty status line.
		run{"0.169.1-plain", "200x50", "model-only", "0", 1},
		run{"0.169.1-plain", "200x50", "nothing-below", "0", 1},
		run{"0.169.1-plain", "80x24", "no-status-body", "0", 1},
		run{"0.169.1-plain", "80x24", "no-status-body-blank-line", "0", 0},
		run{"0.169.1-plain", "80x24", "body-blank-line", "0", 0},
	)
	for _, box := range []string{"0.167.0-plain", "0.177.1-lined", "0.177.1-filled"} {
		runs = append(runs, run{box, "80x24", "body", "1", 1}) // the box keeps it: no second Enter, and an error
		for _, typed := range []string{"body-more", "body-line", "body-blank-line", "before-body", "menu", "shell-prompt"} {
			runs = append(runs, run{box, "80x24", typed, "0", 0})
		}
	}
	var rows testutil.Rows
	for _, r := range runs {
		rows.Add(strings.Join([]string{r.box, r.size, r.typed, r.ignore}, "/"), func(t *testing.T) {
			inst, dir := codexRecoveryPane(t, r.size, readCodexRecoveryFrame(t, r.box+"-"+strings.Replace(r.size, "42x50", "42x40", 1)+"-empty"), readCodexRecoveryFrame(t, r.box+"-"+r.size+"-"+r.typed), r.ignore)
			err := inst.wakeConductorAfterSpawn()
			b, _ := os.ReadFile(filepath.Join(dir, "enters"))
			if got := strings.Count(string(b), "enter"); got != r.enters || (err == nil) != (r.enters > 0 && r.ignore == "0") {
				pane, _ := inst.tmuxSession.CapturePaneFresh()
				t.Errorf("Enter pressed %d times, want %d; err=%v\n%s", got, r.enters, err, pane)
			}
		})
	}
	rows.Run(t, 20)
}

// Someone's draft whose first row is blank is a draft: not one key is typed.
func TestConductorRecoveryCodexDraftWithBlankFirstRow(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes for several seconds; runs in CI without -short")
	skipIfNoTmuxBinary(t)
	for _, box := range []string{"0.167.0-plain", "0.177.1-lined", "0.177.1-filled"} {
		for _, size := range []string{"80x24", "42x40"} {
			t.Run(box+"/"+size, func(t *testing.T) {
				t.Parallel()
				frame := readCodexRecoveryFrame(t, box+"-"+size+"-empty")
				at := strings.LastIndex(frame, "\n\x1b[1m")
				if at < 0 || !strings.Contains(frame[at:], "›") {
					t.Fatal("no composer in the frame")
				}
				draft := frame[:at] + regexp.MustCompile(`(›(?:\x1b\[[0-9;]*m)*) [^\n]*`).ReplaceAllString(frame[at:], "$1\n\n  my own text")
				inst, dir := codexRecoveryPane(t, size, draft, draft, "0")
				err := inst.wakeConductorAfterSpawn()
				if keys, _ := os.ReadFile(filepath.Join(dir, "keys")); err == nil || len(keys) > 0 {
					t.Errorf("%d keys typed into a draft, err=%v", len(keys), err)
				}
			})
		}
	}
}

// Every real capture of an empty composer lets the recovery start.
func TestConductorRecoveryCodexEmptyComposerIsFree(t *testing.T) {
	frames, _ := filepath.Glob(filepath.Join(codexRecoveryFrames, "*-empty.ansi"))
	if len(frames) != 24 {
		t.Fatalf("%d captures, want 24", len(frames))
	}
	for _, f := range frames {
		raw := readCodexRecoveryFrame(t, strings.TrimSuffix(filepath.Base(f), ".ansi"))
		if send.GuardComposerDraft(codexFrame(raw), send.ComposerGuardOptions{Strip: tmux.StripANSI, Draft: send.CodexComposerDraft}).Refused {
			t.Errorf("%s: the guard refuses an empty composer", f)
		}
		if !conductorRecoveryPromptSafe("codex", raw) {
			t.Errorf("%s: not safe to type", f)
		}
	}
}

// With the model alone in the footer, or an empty status line, an empty
// composer reads as empty too. Codex is at work in these captures, so only the
// composer is asked for.
func TestConductorRecoveryCodexEmptyComposerOtherFooters(t *testing.T) {
	for _, footer := range []string{"model-only", "no-status"} {
		raw := readCodexRecoveryFrame(t, "0.169.1-plain-200x50-working-"+footer)
		if send.GuardComposerDraft(codexFrame(raw), send.ComposerGuardOptions{Strip: tmux.StripANSI, Draft: send.CodexComposerDraft}).Refused {
			t.Errorf("%s: the guard refuses an empty composer", footer)
		}
		if draft, visible := send.CodexComposerInput(raw, tmux.StripANSI); draft != "" || !visible {
			t.Errorf("%s: draft %q, visible %v", footer, draft, visible)
		}
	}
}

type codexFrame string

func (f codexFrame) CapturePaneFresh() (string, error) { return string(f), nil }

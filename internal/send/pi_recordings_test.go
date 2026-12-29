package send

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestPiRecordedInputs(t *testing.T) {
	fastInput(t)
	const msg = "check build"
	// All screens accepting a send on caec56d7. New fixtures default to refusal.
	accepted := map[string]bool{
		"pi-local-conductor-agent-deck_0c83599d.txt":      true,
		"pi-local-idle-delegate-task-prose_747fe48a.txt":  true,
		"pi-local-subagent-working_747fe48a.txt":          true,
		"pi-local-switch-fresh-b9eefe64_c1254672.txt":     true,
		"pi-local-switch-fresh-b9eefe64_c3508d21.txt":     true,
		"pi-local-tets_22d69864.txt":                      true,
		"pi-remote-agentbox-no-cache-field.txt":           true,
		"pi-synth-idle-delegate-task-prose.txt":           true,
		"pi-issue2938-restarted-stale-timeout-banner.txt": true,
		"pi-issue2948-stale-working-banner.txt":           true,
		"pi-140x45-rest.ansi":                             true,
		"pi-80x24-rest.ansi":                              true,
		"pi-real30-rest.ansi":                             true,
		"pi-real42-rest.ansi":                             true,
		"pi-split-rest.ansi":                              true,
	}
	for _, pattern := range []string{"../tmux/testdata/status_corpus/pi-*.txt", "../tmux/testdata/pane_status/pi-*.txt", "testdata/questions/pi-*.ansi"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("fixtures %s: %v", pattern, err)
		}
		for _, path := range files {
			t.Run(filepath.Base(path), func(t *testing.T) {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				before := tmux.StripANSI(string(data))
				lines := strings.Split(before, "\n")
				for i := len(lines) - 1; i >= 2; i-- {
					rule := strings.TrimSpace(lines[i])
					if strings.HasPrefix(rule, "────────") && strings.Trim(rule, "─") == "" {
						if strings.TrimSpace(lines[i-1]) == "" {
							lines[i-1] = msg
						}
						break
					}
				}
				after := strings.Join(lines, "\n")
				p := &boxPane{before: before, after: after}
				err = sendTo(p, "pi", msg)
				accept := accepted[filepath.Base(path)]
				held := BoxStillHolds("pi", after, msg)
				if accept {
					if err != nil || len(p.sent) != 2 || p.sent[0] != msg || p.sent[1] != "Enter" || !held {
						t.Errorf("sent=%q held=%v err=%v", p.sent, held, err)
					}
				} else if err == nil || len(p.sent) != 0 || held {
					t.Errorf("unexpected acceptance: sent=%q held=%v err=%v", p.sent, held, err)
				}
			})
		}
	}
}

func TestPiDividedFallback(t *testing.T) {
	fastInput(t)
	rule := strings.Repeat("─", 32)
	row := func(s string) string { return s + strings.Repeat(" ", 32-len(s)) + "│" }
	for _, tc := range []struct {
		name, prefix, footer, msg, paint string
		accept                           bool
	}{
		{"chat rule", "answer one\n" + rule + "\nanswer two\n\n", "\n~/work\n0.0%/128k (auto)", "check build", "check build", false},
		{"blank separated draft", "answer one\n" + rule + "\nmy draft\n\n", "\n~/work\n0.0%/128k (auto)", "check build", "check build", false},
		{"padded draft", " " + rule + "\nmy draft\n", "\n~/work\n0.0%/128k (auto)", "check build", "check build", false},
		{"heavy draft", strings.Repeat("━", 32) + "\nmy draft\n", "\n~/work\n0.0%/128k (auto)", "check build", "check build", false},
		{"footer column", "", "\n" + row("~/work") + "\n" + row("0.0%/128k (auto)"), "check build", "check build", true},
		{"no footer", "", "", "check build", "check build", false},
		{"wrap", "", "\n~/work\n0.0%/128k (auto)", "check the status of the current build  ", "check the status of the current\nbuild", true},
		{"spaces", "", "\n~/work\n0.0%/128k (auto)", "check build  ", "check build", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := func(s string) string {
				rows := strings.Split(s, "\n")
				for i := range rows {
					rows[i] = row(rows[i])
				}
				return tc.prefix + rule + "│\n" + strings.Join(rows, "\n") + "\n" + rule + "│" + tc.footer
			}
			p := &boxPane{before: frame(""), after: frame(tc.paint)}
			err := sendTo(p, "pi", tc.msg)
			if tc.accept && (err != nil || len(p.sent) != 2 || p.sent[1] != "Enter") || !tc.accept && (err == nil || !strings.Contains(err.Error(), "divided") || len(p.sent) != 0) {
				t.Errorf("sent=%q err=%v", p.sent, err)
			}
		})
	}
}

func TestPiColumnRedraw(t *testing.T) {
	fastInput(t)
	rule := strings.Repeat("─", 32)
	col := rule + "│"
	blank := strings.Repeat(" ", 32) + "│"
	footer := "\n~/work\n0.0%/128k (auto)"
	plain := func(s string) string { return rule + "\n" + s + "\n" + rule }
	box := col + "\n" + blank + "\n" + col
	msg := "check build"
	p := &boxPane{before: plain("") + "\n~/proj │", after: plain(msg) + "\n~/proj │"}
	// The stock reader sees this box, but the separate send gate on
	// main refuses this footer. Preserve both decisions.
	if ok, _ := piBoxTakes(p.before, nil); !ok {
		t.Error("stock footer hid the input box")
	}
	if draft, ok := PiComposerDraft(p.after, nil); !ok || draft != msg {
		t.Errorf("stock footer hid draft %q (visible=%v)", draft, ok)
	}
	if err := sendTo(p, "pi", msg); err == nil || len(p.sent) != 0 {
		t.Errorf("stock footer: %v %q", err, p.sent)
	}
	for name, frame := range map[string]string{
		"two rows":     col + "  \nfirst                           │\nsecond                          │\n" + box,
		"sidebar text": rule + "\n" + col + "Sidebar\n" + blank + "status\n" + col + "info",
		"scroll":       "─── ↑ 3 more ───\nmy draft\n" + box,
	} {
		t.Run(name, func(t *testing.T) {
			p := &boxPane{before: frame + footer, after: plain(msg) + footer}
			if err := sendTo(p, "pi", msg); err == nil || len(p.sent) > 0 {
				t.Errorf("sent %q err %v", p.sent, err)
			}
		})
	}
	for _, text := range []string{"a│b", "a\tb", strings.Repeat("x\n", 12) + "y"} {
		p := &boxPane{before: box + footer, after: box + footer}
		if err := sendTo(p, "pi", text); err == nil || len(p.sent) > 0 {
			t.Errorf("unverifiable body typed: %q", p.sent)
		}
	}
	if piStillHolds(rule+"\n"+msg+"\n"+box+footer, squash(msg)) {
		t.Error("stale box triggered retry")
	}
}

// A stale plain box can be found by the stock reader. It must not be
// allowed to confirm a message typed using the new divided reader.
func TestPiDividedToStalePlain(t *testing.T) {
	fastInput(t)
	const msg = "check build"
	const footer = "\n~/work\n0.0%/128k (auto)"
	rule := strings.Repeat("─", 32)
	col := rule + "│"
	row := func(s string) string { return s + strings.Repeat(" ", 32-len(s)) + "│" }
	box := func(s string) string { return col + "\n" + row(s) + "\n" + col }
	plain := rule + "\n" + msg + "\n" + rule
	for _, frame := range []string{
		plain + "\n" + box("draft"),
		plain + "\n" + col + "\n" + row("Approve?"),
		plain + "\n" + row("my draft") + "Sidebar",
		col + "\n" + row("a") + "\n" + row("b") + "\n" + plain,
	} {
		p := &boxPane{before: box("") + footer, after: frame + footer}
		if err := sendTo(p, "pi", msg); err == nil || len(p.sent) != 1 || p.sent[0] != msg {
			t.Errorf("layout changed after typing: %q, %v", p.sent, err)
		}
	}
}

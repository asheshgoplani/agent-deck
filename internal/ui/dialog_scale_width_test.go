package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/ask"
	"github.com/asheshgoplani/agent-deck/internal/feedback"
	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/reportloop"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// dialogBoxWidth is the width in cells of the first box drawn in view (its
// top border, corner to corner), or -1 when there is none.
func dialogBoxWidth(view string) int {
	for _, row := range strings.Split(strings.ReplaceAll(stripAnsi(view), nbsp, " "), "\n") {
		start := strings.Index(row, "╭")
		end := strings.LastIndex(row, "╮")
		if start >= 0 && end > start {
			return cellWidth(row[start : end+len("╮")])
		}
	}
	return -1
}

// Ordinary values that wrapped, were cut or scrolled in the fixed-width
// dialogs.
const (
	scaleSessionName = "billing-service-refactor-with-migrations"
	scaleGroupPath   = "work/clients/acme-corp/backend-services"
	scaleProjectPath = "/srv/code/work/clients/acme-corp/backend-services/payments-gateway"
	scaleRepoPath    = "/srv/code/work/clients/acme-corp/backend-services"
	scaleBranch      = "feature/billing-service-refactor-migrations"
)

// dialogScaleCase is one pop-up. oldWide is its box width on main at 120 and
// 200 columns (it did not grow), old80 its box width at 80 columns. value,
// when set, is an ordinary name or path that must sit whole on one row of
// the box on a wide terminal.
type dialogScaleCase struct {
	name    string
	oldWide int
	old80   int
	value   string
	view    func(w, h int) string
}

func dialogScaleCases() []dialogScaleCase {
	return []dialogScaleCase{
		{"confirm create directory", 52, 52, scaleRepoPath, func(w, h int) string {
			c := NewConfirmDialog()
			c.SetSize(w, h)
			c.ShowCreateDirectory(scaleRepoPath, scaleSessionName, "claude", "", nil, nil, "", "", "", "", "")
			return c.View()
		}},
		{"edit session", 62, 62, "--model opus --append-system-prompt-file ~/prompts/code-review.md", func(w, h int) string {
			inst := sampleInstance()
			inst.ExtraArgs = []string{"--model", "opus", "--append-system-prompt-file", "~/prompts/code-review.md"}
			d := NewEditSessionDialog()
			d.SetSize(w, h)
			d.Show(inst)
			return d.View()
		}},
		{"fork", 52, 52, scaleSessionName + " (fork)", func(w, h int) string {
			d := NewForkDialog()
			d.SetSize(w, h)
			d.Show(scaleSessionName, "/nonexistent/probe-project", scaleGroupPath, nil, "")
			return d.View()
		}},
		{"mcp manager", 66, 66, "github-enterprise-mcp-server", func(w, h int) string {
			m := dialogFitMCP(w, h)
			m.localAvailable = append([]MCPItem{{Name: "github-enterprise-mcp-server", Transport: "stdio"}}, m.localAvailable...)
			return m.View()
		}},
		{"local search", 62, 62, "billing-api (claude)  work/clients/acme-corp · backend-services", func(w, h int) string {
			s := NewSearch()
			s.SetSize(w, h)
			s.SetItems([]*session.Instance{{ID: "s1", Title: "billing-api", Tool: "claude",
				GroupPath: "work/clients/acme-corp", ProjectPath: scaleRepoPath}})
			s.Show()
			return s.View()
		}},
		{"setup wizard", 62, 62, "~/.config/claude-profiles/work-account", func(w, h int) string {
			wz := NewSetupWizard()
			wz.SetSize(w, h)
			wz.Show()
			wz.currentStep = stepClaudeSettings
			wz.claudeSettingsCursor = 2
			wz.useDefaultConfigDir = false
			wz.configDirInput.SetValue("~/.config/claude-profiles/work-account")
			return wz.View()
		}},
		{"worktree finish", 50, 50, scaleBranch, func(w, h int) string {
			d := NewWorktreeFinishDialog()
			d.SetSize(w, h)
			d.Show("s1", scaleSessionName, scaleBranch, "/srv/repo", "/srv/repo/.worktrees/x", "main")
			return d.View()
		}},
		{"group create", 46, 46, "platform-infrastructure-oncall", func(w, h int) string {
			g := NewGroupDialog()
			g.SetSize(w, h)
			g.ShowCreateWithContext("alpha", "alpha")
			g.nameInput.SetValue("platform-infrastructure-oncall")
			return g.View()
		}},
		{"group rename", 46, 46, "platform-infrastructure-oncall-rotation", func(w, h int) string {
			g := NewGroupDialog()
			g.SetSize(w, h)
			g.ShowRename("work/platform-infrastructure-oncall-rotation", "platform-infrastructure-oncall-rotation")
			return g.View()
		}},
		{"rename session", 46, 46, scaleSessionName, func(w, h int) string {
			g := NewGroupDialog()
			g.SetSize(w, h)
			g.ShowRenameSession("s1", scaleSessionName)
			return g.View()
		}},
		{"move to group", 46, 46, "", func(w, h int) string {
			g := NewGroupDialog()
			g.SetSize(w, h)
			g.ShowMove([]string{"work", "personal"})
			return g.View()
		}},
		{"session picker", 46, 46, "", func(w, h int) string {
			d := NewSessionPickerDialog()
			d.SetSize(w, h)
			d.Show(&session.Instance{ID: "src", Title: "source", Tool: "claude", Status: session.StatusRunning},
				[]*session.Instance{{ID: "dst", Title: "api", Tool: "claude", Status: session.StatusWaiting}})
			return d.View()
		}},
		{"skills manager", 88, 72, "terraform-module-review-checker [pool]", func(w, h int) string {
			d := dialogFitSkills(w, h)
			d.available = append([]SkillDialogItem{{Candidate: session.SkillCandidate{Name: "terraform-module-review-checker", Source: "pool"}}}, d.available...)
			return d.View()
		}},
		{"new session", 86, 72, scaleProjectPath, func(w, h int) string {
			d := NewNewDialog()
			d.SetDefaultTool("claude")
			d.SetSize(w, h)
			d.ShowInGroup("projects", "Projects", scaleProjectPath, nil, "")
			return d.View()
		}},
		{"feedback", 82, 72, "", func(w, h int) string {
			d := NewFeedbackDialog()
			d.SetSize(w, h)
			d.Show("1.16.16", &feedback.State{MaxShows: 3, FeedbackEnabled: true}, feedback.NewSender())
			return d.View()
		}},
		{"zoxide quick open", 72, 72, scaleProjectPath, func(w, h int) string {
			z := NewZoxidePicker()
			z.SetSize(w, h)
			z.visible = true
			z.results = []string{scaleProjectPath, "/srv/code/agent-deck"}
			return z.View()
		}},
		{"edit multi-repo paths", 62, 62, scaleRepoPath, func(w, h int) string {
			d := NewEditPathsDialog()
			d.Show(newTestMultiRepoInstance([]string{scaleRepoPath, "/srv/code/agent-deck"}), nil)
			d.SetSize(w, h)
			return d.View()
		}},
		{"report", 86, 72, "", func(w, h int) string {
			d := NewReportDialog()
			d.SetSize(w, h)
			d.Show("claude")
			return d.View()
		}},
		{"ask", 86, 72, "", func(w, h int) string {
			d := NewAskDialog("default")
			d.SetSize(w, h)
			d.visible = true
			d.rec = ask.Record{RequestID: "r1", Kind: ask.KindText, SessionID: "s1", SessionTitle: scaleSessionName,
				Question: "Which database should the migration target?", ExpiresAt: time.Now().Add(time.Hour)}
			return d.View()
		}},
		{"hook trust", 86, 72, "", func(w, h int) string {
			d := NewHookTrustDialog()
			d.SetSize(w, h)
			d.Show(testHookIdentity(), make(chan git.ScriptConsentDecision, 1))
			return d.View()
		}},
		{"whats new", 82, 72, "", func(w, h int) string {
			d := NewWhatsNewDialog()
			d.SetSize(w, h)
			d.ShowNotes(&reportloop.WhatsNew{Versions: []reportloop.VersionNotes{{Version: "1.16.44", Highlights: []string{"Dialogs grow with the terminal."}}}})
			return d.View()
		}},
		{"plugin manager", 72, 72, "Posts review summaries and CI failures to the team Slack channel", func(w, h int) string {
			d := NewPluginDialog()
			d.SetSize(w, h)
			d.visible = true
			d.items = []pluginDialogItem{{name: "slack-review-notifier", id: "slack-review-notifier@acme-internal-marketplace",
				description: "Posts review summaries and CI failures to the team Slack channel"}}
			return d.View()
		}},
		{"watcher panel", 62, 62, "github-enterprise-pr-review-notifications", func(w, h int) string {
			wp := NewWatcherPanel()
			wp.SetSize(w, h)
			wp.SetWatchers([]WatcherDisplayItem{{ID: "w1", Name: "github-enterprise-pr-review-notifications", Type: "github", Status: "running"}})
			wp.Show()
			return wp.View()
		}},
		{"copy code block", 62, 62, "kubectl -n payments rollout restart deploy/gateway", func(w, h int) string {
			d := NewCodeBlockDialog()
			d.SetSize(w, h)
			d.Show(scaleSessionName, []CodeBlock{{Lang: "sh", Content: "kubectl -n payments rollout restart deploy/gateway"}})
			return d.View()
		}},
		{"gemini model", 52, 52, "", func(w, h int) string {
			d := NewGeminiModelDialog()
			d.SetSize(w, h)
			d.Show("s1", "gemini-2.5-pro")
			d.loading = false
			d.models = []string{"gemini-2.5-pro", "gemini-2.5-flash"}
			return d.View()
		}},
	}
}

// Feedback item 1, round 2: every pop-up was a fixed-width box, the same
// size on a 200-column terminal as on an 80-column one, so ordinary group
// paths, session names and long inputs wrapped, were cut or scrolled. They
// now grow with the terminal past 80 columns (scaledDialogWidth), up to a
// cap, and stay exactly as before on 80 columns and less.
func TestDialogsScaleWithTerminalWidth(t *testing.T) {
	isolateDialogFitHome(t)
	for _, tc := range dialogScaleCases() {
		t.Run(tc.name, func(t *testing.T) {
			prev := 0
			for _, sz := range [][2]int{{120, 40}, {200, 50}} {
				w, h := sz[0], sz[1]
				view := tc.view(w, h)
				got := dialogBoxWidth(view)
				if got <= tc.oldWide {
					t.Errorf("%dx%d: box is %d cells wide, want wider than the old fixed %d:\n%s", w, h, got, tc.oldWide, stripAnsi(view))
				}
				if got < prev {
					t.Errorf("%dx%d: box is %d cells wide, narrower than %d on a smaller terminal", w, h, got, prev)
				}
				prev = got
				if got > dialogMaxWidth+dialogBorderWidth {
					t.Errorf("%dx%d: box is %d cells wide, past the %d cap", w, h, got, dialogMaxWidth+dialogBorderWidth)
				}
				if tc.value != "" {
					if rows := rowsHolding(view, tc.value); len(rows) != 1 {
						t.Errorf("%dx%d: %q should sit whole on one row, found on %d rows:\n%s", w, h, tc.value, len(rows), stripAnsi(view))
					}
				}
				assertNoRowWiderThan(t, view, w)
			}
			for _, sz := range [][2]int{{80, 24}, {60, 15}} {
				w, h := sz[0], sz[1]
				view := tc.view(w, h)
				assertNoRowWiderThan(t, view, w)
				if got := dialogBoxWidth(view); w == 80 && got > tc.old80 {
					t.Errorf("80x24: box is %d cells wide, want at most the old %d", got, tc.old80)
				}
			}
		})
	}
}

// The shared rule: base width up to 80 columns, then half of every extra
// column, capped.
func TestScaledDialogWidth(t *testing.T) {
	tests := []struct {
		base, maxWidth, term, want int
	}{
		{44, 100, 0, 44},    // unknown terminal
		{44, 100, 60, 44},   // narrow: unchanged (fitDialogWidth clamps later)
		{44, 100, 80, 44},   // 80 columns: unchanged
		{44, 100, 120, 64},  // +20
		{44, 100, 200, 100}, // capped
		{86, 100, 120, 100}, // capped
		{110, 100, 200, 110},
		{50, dialogProseMaxWidth, 200, dialogProseMaxWidth},
	}
	for _, tt := range tests {
		if got := scaledDialogWidth(tt.base, tt.maxWidth, tt.term); got != tt.want {
			t.Errorf("scaledDialogWidth(%d, %d, %d) = %d, want %d", tt.base, tt.maxWidth, tt.term, got, tt.want)
		}
	}
}

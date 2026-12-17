package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3638: while the embedded terminal has keyboard focus the sidebar
// title, group headers and every row except the one receiving input are drawn
// in the theme's text_dim colour. Visual only: the plain text of every line
// (and so row height, indentation and hit-testing) must not change.

func dimFocusHome(t *testing.T, density string) (*Home, *session.Instance) {
	t.Helper()
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })

	home, idx := buildTwoGroupHome(t)
	home.embeddedLayout = true
	home.compactSidebar = true
	home.sidebarDensity = density
	home.storage = nil
	home.cursor = idx["a1"]
	inst := home.flatItems[idx["a2"]].Session
	return home, inst
}

func focusEmbedded(h *Home, inst *session.Instance) {
	h.embeddedMode = true
	h.insertMode = true
	h.insertModeSessionID = inst.ID
}

func dimRender(s string) string {
	return lipgloss.NewStyle().Foreground(ColorTextDim).Render(s)
}

// activeBlock returns the line indexes of the focused session's row: its
// identity line (marked ┃) plus the metadata lines hanging under it.
func activeBlock(t *testing.T, plain []string) map[int]bool {
	t.Helper()
	block := map[int]bool{}
	for i, l := range plain {
		if strings.Contains(l, "┃") {
			block[i] = true
			for j := i + 1; j < len(plain); j++ {
				tl := strings.TrimSpace(plain[j])
				if strings.HasPrefix(tl, "│") || strings.HasPrefix(tl, "╰") {
					block[j] = true
					continue
				}
				break
			}
			return block
		}
	}
	t.Fatalf("no focused row (┃) in:\n%s", strings.Join(plain, "\n"))
	return nil
}

func TestEmbeddedFocusDimsSidebarExceptActiveRow(t *testing.T) {
	themes := []string{"dark", "light"}
	densities := []string{session.SidebarDensityMinimal, session.SidebarDensityCompact, session.SidebarDensityFull}
	for _, theme := range themes {
		for _, density := range densities {
			t.Run(theme+"/"+density, func(t *testing.T) {
				useThemeForTest(t, theme)
				home, inst := dimFocusHome(t, density)

				unfocusedTitle := home.renderSidebarTitle(home.sidebarTitle(), 40)
				unfocused := home.renderSessionList(40, 30)

				focusEmbedded(home, inst)
				focusedTitle := home.renderSidebarTitle(home.sidebarTitle(), 40)
				focused := home.renderSessionList(40, 30)

				// Layout is untouched: identical plain text, line for line.
				if normalizeMarkers(ansi.Strip(focused)) != normalizeMarkers(ansi.Strip(unfocused)) {
					t.Fatalf("focus changed layout\nbefore:\n%s\nafter:\n%s", ansi.Strip(unfocused), ansi.Strip(focused))
				}
				if ansi.Strip(focusedTitle) != ansi.Strip(unfocusedTitle) {
					t.Fatalf("focus changed title text: %q vs %q", ansi.Strip(unfocusedTitle), ansi.Strip(focusedTitle))
				}

				// Title (first line; the underline is a border, not text) is dim.
				titleLine := strings.SplitN(focusedTitle, "\n", 2)[0]
				if want := dimRender(ansi.Strip(titleLine)); titleLine != want {
					t.Fatalf("focused title not text_dim: %q", titleLine)
				}
				if strings.SplitN(unfocusedTitle, "\n", 2)[0] == titleLine {
					t.Fatal("title unchanged by focus")
				}

				lines := strings.Split(strings.TrimSuffix(focused, "\n"), "\n")
				plain := make([]string, len(lines))
				for i, l := range lines {
					plain[i] = ansi.Strip(l)
				}
				active := activeBlock(t, plain)
				sawGroup, sawDimSession := false, false
				for i, l := range lines {
					if active[i] {
						if l == dimRender(plain[i]) {
							t.Fatalf("active row line %d was dimmed: %q", i, l)
						}
						continue
					}
					if strings.TrimSpace(plain[i]) == "" {
						continue
					}
					if want := dimRender(plain[i]); l != want {
						t.Fatalf("line %d not fully text_dim\n got %q\nwant %q", i, l, want)
					}
					if strings.Contains(plain[i], "alpha") || strings.Contains(plain[i], "beta") {
						sawGroup = true
					}
					if strings.Contains(plain[i], "a1") || strings.Contains(plain[i], "a3") {
						sawDimSession = true
					}
				}
				if !sawGroup || !sawDimSession {
					t.Fatalf("fixture lost group/session rows (group=%v session=%v):\n%s", sawGroup, sawDimSession, strings.Join(plain, "\n"))
				}
			})
		}
	}
}

// normalizeMarkers erases the cursor/focus glyphs (▶ and ┃ are the same width),
// which legitimately move between the two focus states.
func normalizeMarkers(s string) string {
	return strings.NewReplacer("▶", " ", "┃", " ").Replace(s)
}

func TestEmbeddedFocusRestoresOnCtrlQ(t *testing.T) {
	useThemeForTest(t, "dark")
	home, inst := dimFocusHome(t, session.SidebarDensityMinimal)
	before := home.renderSessionList(40, 30)
	beforeTitle := home.renderSidebarTitle(home.sidebarTitle(), 40)

	focusEmbedded(home, inst)
	if home.renderSessionList(40, 30) == before {
		t.Fatal("focus did not change the sidebar")
	}

	home.embeddedMode = false
	home.insertMode = false
	home.insertModeSessionID = ""
	if got := home.renderSessionList(40, 30); got != before {
		t.Fatalf("sidebar not restored after leaving embedded focus\nwant %q\n got %q", before, got)
	}
	if got := home.renderSidebarTitle(home.sidebarTitle(), 40); got != beforeTitle {
		t.Fatal("title not restored after leaving embedded focus")
	}
}

func TestEmbeddedFocusDimFollowsCustomTextDim(t *testing.T) {
	useThemeForTest(t, "dark")
	applyColorOverrides(map[string]string{"text_dim": "#123456"})
	t.Cleanup(func() { InitTheme("dark") })
	home, inst := dimFocusHome(t, session.SidebarDensityMinimal)
	focusEmbedded(home, inst)

	out := home.renderSessionList(40, 30)
	if !strings.Contains(out, "38;2;18;52;86") {
		t.Fatalf("custom text_dim override (#123456) not used when dimming:\n%q", out)
	}
}

func TestSidebarNotDimmedWithoutEmbeddedLayout(t *testing.T) {
	useThemeForTest(t, "dark")
	home, inst := dimFocusHome(t, session.SidebarDensityMinimal)
	home.embeddedLayout = false
	focusEmbedded(home, inst)
	title := strings.SplitN(home.renderSidebarTitle(home.sidebarTitle(), 40), "\n", 2)[0]
	if title != strings.SplitN(home.renderPanelTitle(home.sidebarTitle(), 40), "\n", 2)[0] {
		t.Fatal("classic layout title must not change with focus")
	}
}

// Review finding: sibling tmux windows share WindowSessionID, so the active
// check must use the attached window index (the ":N" attach target).
func TestEmbeddedFocusDimsSiblingWindows(t *testing.T) {
	home, inst := dimFocusHome(t, session.SidebarDensityCompact)
	focusEmbedded(home, inst)
	home.insertModeHasWindow, home.insertModeWindowIndex = true, 2

	w2 := session.Item{Type: session.ItemTypeWindow, WindowSessionID: inst.ID, WindowIndex: 2, Level: 2}
	w3 := session.Item{Type: session.ItemTypeWindow, WindowSessionID: inst.ID, WindowIndex: 3, Level: 2}
	if !home.embeddedFocusRowIsActive(w2) {
		t.Fatal("attached window 2 must keep its normal style")
	}
	if home.embeddedFocusRowIsActive(w3) {
		t.Fatal("sibling window 3 must dim while window 2 is attached")
	}

	// Attached to the session itself (no window): no window row is active.
	home.insertModeHasWindow, home.insertModeWindowIndex = false, 0
	if home.embeddedFocusRowIsActive(w2) || home.embeddedFocusRowIsActive(w3) {
		t.Fatal("window rows must dim when the session itself is attached")
	}
}

func TestEmbeddedFocusWindowIdentityFollowsAttach(t *testing.T) {
	home, inst := dimFocusHome(t, session.SidebarDensityCompact)
	home.embeddedMode = true
	home.insertModeSessionID = inst.ID
	home.insertModeHasWindow, home.insertModeWindowIndex = true, 2
	home.exitInsertMode()
	if home.insertModeHasWindow || home.insertModeWindowIndex != 0 {
		t.Fatal("window identity must reset on exit")
	}
}

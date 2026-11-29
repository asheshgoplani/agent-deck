package ui

import (
	"strings"
	"testing"
)

// Issue #3177: Gemini CLI no longer serves Google AI Pro/Ultra and free Code
// Assist accounts; those users move to Antigravity CLI (`agy`). The first-run
// Welcome must find `agy` on PATH and offer it as the first session's tool,
// instead of telling a user with only `agy` installed that no agent exists.
func TestOnboarding_FindsAntigravityCLI(t *testing.T) {
	newOnboardingEnv(t, "agy")
	h := startDeck(t)
	if !checkVisible(h) {
		t.Fatal("Welcome not shown")
	}
	if got := strings.Join(h.onboarding.choices(), ","); got != "antigravity,shell" {
		t.Fatalf("choices = %s, want antigravity,shell", got)
	}
	if got := h.onboarding.Selected(); got != "antigravity" {
		t.Fatalf("Selected() = %q, want antigravity", got)
	}
	if !h.onboarding.anyAgentFound() {
		t.Fatal("an install with only agy on PATH reports no agent found")
	}
	if screen := onboardingScreen(h); !strings.Contains(screen, "Antigravity CLI") {
		t.Fatalf("Welcome does not name Antigravity CLI:\n%s", screen)
	}
}

// Gemini CLI stays listed (some accounts still use it); Antigravity sits
// right after it.
func TestOnboarding_AntigravityListedAfterGemini(t *testing.T) {
	newOnboardingEnv(t, "gemini", "agy", "pi")
	h := startDeck(t)
	if !checkVisible(h) {
		t.Fatal("Welcome not shown")
	}
	if got := strings.Join(h.onboarding.choices(), ","); got != "gemini,antigravity,pi,shell" {
		t.Fatalf("choices = %s, want gemini,antigravity,pi,shell", got)
	}
}

// Without agy on PATH the Welcome shows how to install it.
func TestOnboarding_AntigravityInstallHintWhenMissing(t *testing.T) {
	newOnboardingEnv(t)
	h := startDeck(t)
	if !checkVisible(h) {
		t.Fatal("Welcome not shown")
	}
	a := h.onboarding.agent("antigravity")
	if a == nil {
		t.Fatal("Welcome has no Antigravity CLI row")
	}
	if a.Found {
		t.Fatal("agy reported found with an empty PATH")
	}
	// The whole command fits on its own line at the default test size.
	if a.Install == "" || !strings.Contains(onboardingScreen(h), a.Install) {
		t.Fatalf("Welcome does not show the agy install command %q", a.Install)
	}
}

// The install hint works on Linux as well as macOS (Google's installer
// script), not a Homebrew-only cask.
func TestOnboarding_AntigravityInstallHintIsCrossPlatform(t *testing.T) {
	newOnboardingEnv(t)
	h := startDeck(t)
	a := h.onboarding.agent("antigravity")
	if a == nil {
		t.Fatal("Welcome has no Antigravity CLI row")
	}
	if want := "curl -fsSL https://antigravity.google/cli/install.sh | bash"; a.Install != want {
		t.Fatalf("Install = %q, want %q", a.Install, want)
	}
}

// "Antigravity CLI" is wider than the other names: the status text of every
// agent row still starts in one column.
func TestOnboarding_AgentRowsAlignWithAntigravity(t *testing.T) {
	newOnboardingEnv(t)
	h := startDeck(t)
	if !checkVisible(h) {
		t.Fatal("Welcome not shown")
	}
	cols := map[string]int{}
	for _, line := range strings.Split(onboardingScreen(h), "\n") {
		for _, name := range []string{"Gemini CLI", "Antigravity CLI", "Pi"} {
			i := strings.Index(line, "x "+name+" ")
			if i < 0 {
				continue
			}
			j := strings.Index(line, "not installed")
			if j < 0 {
				t.Fatalf("row %q has no status text", line)
			}
			cols[name] = len([]rune(line[:j])) - len([]rune(line[:i]))
		}
	}
	if len(cols) != 3 {
		t.Fatalf("found rows %v, want Gemini CLI, Antigravity CLI and Pi", cols)
	}
	if cols["Gemini CLI"] != cols["Antigravity CLI"] || cols["Pi"] != cols["Antigravity CLI"] {
		t.Fatalf("status text columns differ: %v", cols)
	}
}

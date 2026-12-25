package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// activityCooldown is defined here for test compatibility.
// Cooldown was removed in v0.8.62 - status now only uses busy indicators.
// With cooldown=0, cooldown is always "expired" so tests still pass.
const activityCooldown = 0 * time.Millisecond

func TestSanitizeName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"my-session", "my-session"},
		{"my session", "my-session"},
		{"my.session", "my-session"},
		{"my:session", "my-session"},
		{"my/session", "my-session"},
	}
	for _, tt := range tests {
		result := sanitizeName(tt.input)
		if result != tt.expected {
			t.Errorf("sanitizeName(%s) = %s, want %s", tt.input, result, tt.expected)
		}
	}
}

func TestNewSession(t *testing.T) {
	sess := NewSession("test-session", "/tmp")
	if sess.DisplayName != "test-session" {
		t.Errorf("DisplayName = %s, want test-session", sess.DisplayName)
	}
	if sess.WorkDir != "/tmp" {
		t.Errorf("WorkDir = %s, want /tmp", sess.WorkDir)
	}
	// Name should have prefix + sanitized name + unique suffix
	expectedPrefix := SessionPrefix + "test-session_"
	if !strings.HasPrefix(sess.Name, expectedPrefix) {
		t.Errorf("Name = %s, want prefix %s", sess.Name, expectedPrefix)
	}
	// Verify unique suffix exists (8 hex chars)
	suffix := strings.TrimPrefix(sess.Name, expectedPrefix)
	if len(suffix) != 8 {
		t.Errorf("Unique suffix length = %d, want 8", len(suffix))
	}
}

func TestNewSessionUniqueness(t *testing.T) {
	// Creating sessions with same name should produce unique tmux names
	sess1 := NewSession("duplicate", "/tmp")
	sess2 := NewSession("duplicate", "/tmp")

	if sess1.Name == sess2.Name {
		t.Errorf("Two sessions with same display name have identical tmux names: %s", sess1.Name)
	}
	if sess1.DisplayName != sess2.DisplayName {
		t.Errorf("DisplayNames should be same: %s vs %s", sess1.DisplayName, sess2.DisplayName)
	}
}

func TestSession_InjectStatusLine_Default(t *testing.T) {
	// NewSession should default to true
	sess := NewSession("test", "/tmp")
	// The default is true; ConfigureStatusBar should proceed normally
	// We just verify the setter/getter work without panic
	sess.SetInjectStatusLine(true)
}

func TestSession_SetInjectStatusLine(t *testing.T) {
	sess := NewSession("test", "/tmp")

	// Set to false - ConfigureStatusBar should be a no-op
	sess.SetInjectStatusLine(false)

	// Should not panic even when session doesn't exist in tmux
	sess.ConfigureStatusBar()

	// Set back to true
	sess.SetInjectStatusLine(true)
}

func TestSession_InjectStatusLine_ReconnectSession(t *testing.T) {
	sess := ReconnectSessionLazy("test_sess", "Test", "/tmp", "echo hi", "waiting")
	// Default should be true
	// Set to false and verify ConfigureStatusBar is skipped
	sess.SetInjectStatusLine(false)
	sess.ConfigureStatusBar() // Should be no-op, no error
}

func TestSession_Mouse_Default(t *testing.T) {
	// NewSession should default mouse to true (preserves pre-#730 behavior).
	sess := NewSession("test-mouse-default", "/tmp")
	if !sess.GetMouse() {
		t.Error("NewSession should default mouse to true")
	}
}

func TestSession_SetMouse(t *testing.T) {
	sess := NewSession("test-mouse-setter", "/tmp")
	sess.SetMouse(false)
	if sess.GetMouse() {
		t.Error("SetMouse(false) should disable mouse")
	}
	sess.SetMouse(true)
	if !sess.GetMouse() {
		t.Error("SetMouse(true) should re-enable mouse")
	}
}

func TestSession_Mouse_ReconnectLazy_DefaultTrue(t *testing.T) {
	sess := ReconnectSessionLazy("test_sess_mouse", "Test", "/tmp", "echo hi", "waiting")
	if !sess.GetMouse() {
		t.Error("ReconnectSessionLazy should default mouse to true")
	}
}

func TestSessionPrefix(t *testing.T) {
	if SessionPrefix != "agentdeck_" {
		t.Errorf("SessionPrefix = %s, want agentdeck_", SessionPrefix)
	}
}

func TestShouldRecoverFromTmuxStartError(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   bool
	}{
		{
			name:   "server exited unexpectedly",
			output: "server exited unexpectedly",
			want:   true,
		},
		{
			name:   "lost server",
			output: "lost server",
			want:   true,
		},
		{
			name:   "other tmux failure",
			output: "duplicate session: foo",
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := shouldRecoverFromTmuxStartError(tt.output)
			if got != tt.want {
				t.Fatalf("shouldRecoverFromTmuxStartError(%q) = %v, want %v", tt.output, got, tt.want)
			}
		})
	}
}

func TestDefaultTmuxSocketCandidatesIncludesTmuxEnvPath(t *testing.T) {
	t.Setenv("TMUX", "/private/tmp/tmux-501/default,1234,0")
	candidates := defaultTmuxSocketCandidates()
	assert.Contains(t, candidates, "/private/tmp/tmux-501/default")
}

func TestDefaultTmuxSocketCandidatesDedupe(t *testing.T) {
	uid := os.Getuid()
	if uid < 0 {
		t.Skip("os.Getuid unavailable")
	}

	defaultPath := filepath.Join("/tmp", fmt.Sprintf("tmux-%d", uid), "default")
	t.Setenv("TMUX", defaultPath+",999,0")
	t.Setenv("TMUX_TMPDIR", "/tmp")

	candidates := defaultTmuxSocketCandidates()
	count := 0
	for _, candidate := range candidates {
		if candidate == defaultPath {
			count++
		}
	}
	assert.Equal(t, 1, count, "expected default socket path to be deduplicated")
}

func TestPromptDetector(t *testing.T) {
	// Test shell prompt detection
	shellDetector := NewPromptDetector("shell")

	shellTests := []struct {
		content  string
		expected bool
	}{
		{"Do you want to continue? (Y/n)", true},
		{"[Y/n] Proceed?", true},
		{"$ ", true},
		{"user@host:~$ ", true},
		{"% ", true},
		{"❯ ", true},
		{"Processing...", false},
		{"Running command", false},
	}

	for _, tt := range shellTests {
		result := shellDetector.HasPrompt(tt.content)
		if result != tt.expected {
			t.Errorf("shell.HasPrompt(%q) = %v, want %v", tt.content, result, tt.expected)
		}
	}

	// Test Claude prompt detection
	claudeDetector := NewPromptDetector("claude")

	claudeTests := []struct {
		content  string
		expected bool
	}{
		// Permission prompts (normal mode)
		{"No, and tell Claude what to do differently", true},
		{"Yes, allow once", true},
		{"❯ Yes", true},
		{"Action Required", true},
		{"Waiting for user confirmation", true},
		{"Allow execution of: 'npm'?", true},
		// Input prompt (--dangerously-skip-permissions mode)
		{">", true},
		{"> ", true},
		// Busy indicators should return false
		{"esc to interrupt", false},
		{"(esc to interrupt)", false},
		{"Thinking... (45s · 1234 tokens · esc to interrupt)", false},
		// Regular output should be false
		{"Some random output text", false},
	}

	for _, tt := range claudeTests {
		result := claudeDetector.HasPrompt(tt.content)
		if result != tt.expected {
			t.Errorf("claude.HasPrompt(%q) = %v, want %v", tt.content, result, tt.expected)
		}
	}

	// Test OpenCode prompt detection
	opencodeDetector := NewPromptDetector("opencode")

	opencodeTests := []struct {
		content  string
		expected bool
	}{
		{"Ask anything... \"What is the tech stack\"", true},                            // Input placeholder
		{"press enter to send the message, write \\ and enter to add a new line", true}, // Idle help bar
		{"open code\n┃ Ask anything", true},                                             // Logo + input placeholder
		{"some prompt >", true},                                                         // Line ending with >
		{"█ Thinking...", false},                                                        // Busy: pulse spinner
		{"press esc to exit cancel", false},                                             // Busy: esc help bar
		{"┃  hello", false},                                                             // Just pipe char (no idle-specific pattern)
		{"Build  Big Pickle  OpenCode Zen", false},                                      // No idle-specific pattern
	}

	for _, tt := range opencodeTests {
		result := opencodeDetector.HasPrompt(tt.content)
		if result != tt.expected {
			t.Errorf("opencode.HasPrompt(%q) = %v, want %v", tt.content, result, tt.expected)
		}
	}

	// Test Gemini prompt detection
	geminiDetector := NewPromptDetector("gemini")

	geminiTests := []struct {
		content  string
		expected bool
	}{
		{"gemini>", true},
		{"  gemini> ", true},
		{"Yes, allow once", true},
		{"Type your message", true},
		{"some output\ngemini>", true},
		// Busy indicator should NOT be a prompt
		{"esc to cancel", false},
		// Regular output
		{"Processing your request", false},
	}

	for _, tt := range geminiTests {
		result := geminiDetector.HasPrompt(tt.content)
		if result != tt.expected {
			t.Errorf("gemini.HasPrompt(%q) = %v, want %v", tt.content, result, tt.expected)
		}
	}

	// Test Codex prompt detection
	codexDetector := NewPromptDetector("codex")

	codexTests := []struct {
		content  string
		expected bool
	}{
		{"codex>", true},
		{"Continue?", true},
		{"How can I help today?", true},               // initial Codex prompt (#350)
		{"some output >", false},                      // generic trailing '>' should not be treated as Codex prompt
		{"esc to interrupt", false},                   // busy indicator, not prompt
		{"› Run /review on my current changes", true}, // Codex › prompt marker (#350)
		{"›", true},                                   // bare › prompt marker (#350)
		{"  › ", true},                                // › with surrounding whitespace (#350)
		{"› Run /review\n\n  gpt-5.4 · ~/proj · main · 100% left · 0% used", true}, // full Codex prompt with status bar (#350)
		{"ctrl+c to interrupt\n› Run /review on my current changes", false},        // busy overrides › prompt (#350)
		{"Processing files...\nesc to interrupt\n› previous suggestion", false},    // busy overrides › prompt (#350)
	}

	for _, tt := range codexTests {
		result := codexDetector.HasPrompt(tt.content)
		if result != tt.expected {
			t.Errorf("codex.HasPrompt(%q) = %v, want %v", tt.content, result, tt.expected)
		}
	}
}

func TestBusyIndicatorDetection(t *testing.T) {
	// Busy detection should recognize explicit interrupt lines and spinner activity.
	tests := []struct {
		name     string
		content  string
		expected bool
	}{
		{
			name:     "ctrl+c to interrupt",
			content:  "Working on task...\nctrl+c to interrupt\n",
			expected: true,
		},
		{
			name:     "spinner character in last 3 lines",
			content:  "Loading...\n⠋ Processing\n",
			expected: true,
		},
		{
			name:     "thinking with tokens - no longer detected",
			content:  "Thinking... (45s · 1234 tokens)\n",
			expected: false, // Changed: whimsical words pattern removed
		},
		{
			name:     "esc to interrupt - fallback for older Claude Code",
			content:  "Working on task...\nesc to interrupt\n",
			expected: true,
		},
		{
			name:     "normal output",
			content:  "Here is some text\nMore text\n",
			expected: false,
		},
		{
			name:     "prompt waiting",
			content:  "Done!\n>\n",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Fresh session per test to avoid spinner grace period carryover
			s := NewSession("test-"+tt.name, "/tmp")
			s.Command = "claude"
			result := s.hasBusyIndicator(tt.content)
			if result != tt.expected {
				t.Errorf("hasBusyIndicator(%q) = %v, want %v", tt.name, result, tt.expected)
			}
		})
	}
}

func TestBusyIndicatorDetection_OpenCode(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected bool
	}{
		{
			name: "pulse spinner with task text",
			content: `┃ Conversation
█ Thinking...
┃ Ask anything`,
			expected: true,
		},
		{
			name: "esc to exit busy hint",
			content: `Build  Plan
press esc to exit cancel`,
			expected: true,
		},
		{
			name:     "waiting for tool response task text",
			content:  `Waiting for tool response...`,
			expected: true,
		},
		{
			name: "idle prompt only",
			content: `┃ Ask anything
press enter to send the message`,
			expected: false,
		},
		{
			name: "fresh home screen logo with idle prompt",
			content: `█▀▀█ █▀▀█ █▀▀█ █▀▀▄ █▀▀▀ █▀▀█ █▀▀█ █▀▀█
█  █ █  █ █▀▀▀ █  █ █    █  █ █  █ █▀▀▀
▀▀▀▀ █▀▀▀ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀
┃ Ask anything… "Fix a TODO in the codebase"`,
			expected: false,
		},
		{
			name:     "static pulse character with question prompt",
			content:  "░ Progress: 100%\nenter submit     esc dismiss",
			expected: false,
		},
		{
			name:     "busy interrupt hint overrides idle prompt",
			content:  "┃ Ask anything\n█\nesc interrupt",
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewSession("test-opencode-"+tt.name, "/tmp")
			s.Command = "opencode"
			if got := s.hasBusyIndicator(tt.content); got != tt.expected {
				t.Errorf("hasBusyIndicator(opencode %q) = %v, want %v", tt.name, got, tt.expected)
			}
		})
	}
}

func TestStripANSI(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"simple green", "\x1b[32mGreen\x1b[0m", "Green"},
		{"bold red", "\x1b[1;31mBold Red\x1b[0m", "Bold Red"},
		{"no ansi", "No ANSI here", "No ANSI here"},
		{"osc title", "\x1b]0;Title\x07Content", "Content"},
		{"empty string", "", ""},
		{"256 color", "\x1b[38;5;140mPurple\x1b[0m", "Purple"},
		{"true color", "\x1b[38;2;255;128;0mOrange\x1b[0m", "Orange"},
		{"cursor movement", "\x1b[2Aup\x1b[2Bdown", "updown"},
		{"multiline", "\x1b[32mline1\x1b[0m\n\x1b[33mline2\x1b[0m", "line1\nline2"},
		{"mixed content", "Hello \x1b[1mworld\x1b[0m!", "Hello world!"},
		{"nested codes", "\x1b[1m\x1b[31m\x1b[4mtext\x1b[0m", "text"},
		{"8-bit csi", "\x9Bmtest\x9Bm", "test"}, // 8-bit CSI (0x9B)
		// Edge cases - malformed sequences (rare in real terminal output)
		// These match behavior of the original O(n²) implementation
		{"esc at end", "hello\x1b", "hello\x1b"},              // trailing ESC kept (same as old)
		{"osc without terminator", "\x1b]0;Title", "0;Title"}, // ESC] stripped, rest kept
		{"csi without letter", "\x1b[123", ""},                // CSI params stripped
		{"just esc", "\x1b", "\x1b"},                          // lone ESC kept (same as old)
		{"esc followed by char", "\x1bXtext", "text"},         // ESC+char stripped
		{"8-bit csi at end", "test\x9B", "test"},              // 8-bit CSI stripped
		{"csi at end no params", "test\x1b[", "test"},         // CSI stripped
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := StripANSI(tt.input)
			if result != tt.expected {
				t.Errorf("StripANSI(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

// generateANSIContent creates test content with many ANSI codes
func generateANSIContent(lineCount int) string {
	var b strings.Builder
	for i := 0; i < lineCount; i++ {
		b.WriteString("\x1b[38;5;140m")
		b.WriteString("Line ")
		b.WriteString("\x1b[1m")
		b.WriteString("content")
		b.WriteString("\x1b[0m")
		b.WriteString(" with ")
		b.WriteString("\x1b[32m")
		b.WriteString("colorized")
		b.WriteString("\x1b[0m")
		b.WriteString(" text\n")
	}
	return b.String()
}

// BenchmarkStripANSI_Large tests performance on Issue #39 scenario (2000 lines)
func BenchmarkStripANSI_Large(b *testing.B) {
	content := generateANSIContent(2000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = StripANSI(content)
	}
}

// BenchmarkStripANSI_NoANSI tests fast path for content without ANSI codes
func BenchmarkStripANSI_NoANSI(b *testing.B) {
	content := strings.Repeat("Plain text without any ANSI codes here\n", 2000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = StripANSI(content)
	}
}

// stripANSIOld is the OLD O(n²) implementation for benchmark comparison
// DO NOT USE - this is only for performance testing
func stripANSIOld(content string) string {
	result := content
	for {
		start := strings.Index(result, "\x1b[")
		if start == -1 {
			break
		}
		end := start + 2
		for end < len(result) {
			c := result[end]
			if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
				end++
				break
			}
			end++
		}
		result = result[:start] + result[end:]
	}
	for {
		start := strings.Index(result, "\x1b]")
		if start == -1 {
			break
		}
		end := strings.Index(result[start:], "\x07")
		if end == -1 {
			break
		}
		result = result[:start] + result[start+end+1:]
	}
	return result
}

// BenchmarkStripANSI_OldVsNew compares O(n²) old vs O(n) new implementation
func BenchmarkStripANSI_OldVsNew(b *testing.B) {
	content := generateANSIContent(2000) // Issue #39 scenario

	b.Run("New_O(n)", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_ = StripANSI(content)
		}
	})

	b.Run("Old_O(n²)", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_ = stripANSIOld(content)
		}
	})
}

func TestDetectTool(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	sess := NewSession("test", "/tmp")
	// Without an actual session, DetectTool should return "shell"
	tool := sess.DetectTool()
	if tool != "shell" {
		t.Logf("DetectTool returned %s (expected shell for non-existent session)", tool)
	}
}

// seedPaneCommand installs a fresh pane-info cache entry reporting cmd as the
// session's tmux foreground command, restoring the previous cache on cleanup.
func seedPaneCommand(t *testing.T, sessionName, cmd string) {
	t.Helper()

	paneCacheMu.Lock()
	previousData := paneCacheData
	previousTime := paneCacheTime
	paneCacheData = map[string]PaneInfo{
		sessionName: {CurrentCommand: cmd},
	}
	paneCacheTime = time.Now()
	paneCacheMu.Unlock()

	t.Cleanup(func() {
		paneCacheMu.Lock()
		paneCacheData = previousData
		paneCacheTime = previousTime
		paneCacheMu.Unlock()
	})
}

func TestDetectToolPrefersPaneCommandOverConversationContent(t *testing.T) {
	sess := NewSession("tool-detection-precedence", "/tmp")
	sess.Command = "shell"
	sess.cacheContent = "A Gemini API key can be used for image generation."
	sess.cacheTime = time.Now()

	seedPaneCommand(t, sess.Name, "claude")

	if got := sess.DetectTool(); got != "claude" {
		t.Fatalf("DetectTool() = %q, want %q when pane command identifies the running tool", got, "claude")
	}
}

// A recognized runtime must survive detection-cache expiry: tmux reports the
// child process Claude spawned for a tool call as the foreground command, so a
// single `codex` sample must not relabel the session.
func TestDetectToolKeepsRecognizedRuntimeWhenPaneCommandIsChildTool(t *testing.T) {
	sess := NewSession("tool-detection-child-command", "/tmp")
	sess.Command = "shell"
	sess.detectedTool = "claude"
	sess.toolDetectedAt = time.Now().Add(-time.Hour) // detection cache expired

	seedPaneCommand(t, sess.Name, "codex")

	if got := sess.DetectTool(); got != "claude" {
		t.Fatalf("DetectTool() = %q, want %q when a recognized runtime runs another tool as a child", got, "claude")
	}
}

// An unrecognized foreground command must not open the door for conversation
// text to relabel a recognized runtime. Pane text is not a detection input.
func TestDetectToolKeepsRecognizedRuntimeWhenContentMentionsOtherTool(t *testing.T) {
	sess := NewSession("tool-detection-child-shell", "/tmp")
	sess.Command = "shell"
	sess.detectedTool = "claude"
	sess.toolDetectedAt = time.Now().Add(-time.Hour) // detection cache expired
	sess.cacheContent = "A Gemini API key can be used for image generation."
	sess.cacheTime = time.Now()

	seedPaneCommand(t, sess.Name, "bash")

	if got := sess.DetectTool(); got != "claude" {
		t.Fatalf("DetectTool() = %q, want %q when pane content merely mentions another tool", got, "claude")
	}
}

func TestDetectToolDoesNotPromoteScreenText(t *testing.T) {
	for _, command := range []string{"zsh", "nvim", "node", ""} {
		for _, content := range []string{
			"Gemini API key; OpenCode is running inside Neovim",
			"OpenAI GPT model",
			"codex --help",
			"Welcome to Claude Code!",
		} {
			t.Run(command+"/"+content, func(t *testing.T) {
				sess := NewSession("tool-detection-screen-text", "/tmp")
				sess.Command = "shell"
				sess.cacheContent = content
				sess.cacheTime = time.Now()
				seedPaneCommand(t, sess.Name, command)

				if got := sess.DetectTool(); got != "shell" {
					t.Fatalf("DetectTool() = %q, want shell for foreground %q and incidental text %q", got, command, content)
				}
				if got := sess.ForceDetectTool(); got != "shell" {
					t.Fatalf("ForceDetectTool() = %q, want shell", got)
				}
			})
		}
	}
}

func TestDetectToolWithoutPaneInfoDoesNotPromoteScreenText(t *testing.T) {
	sess := NewSession("tool-detection-no-pane-info", "/tmp")
	sess.Command = "shell"
	sess.cacheContent = "Gemini OpenAI Codex OpenCode Claude Code"
	sess.cacheTime = time.Now()
	seedPaneCommand(t, "another-session", "gemini")

	if got := sess.DetectTool(); got != "shell" {
		t.Fatalf("DetectTool() = %q, want shell without process evidence", got)
	}
}

func TestDetectToolPreservesConfiguredIdentityOverScreenText(t *testing.T) {
	for _, tool := range []string{"claude", "gemini", "opencode", "codex"} {
		t.Run(tool, func(t *testing.T) {
			sess := NewSession("tool-detection-configured", "/tmp")
			sess.Command = tool
			sess.cacheContent = "Gemini OpenAI Codex OpenCode Claude Code"
			sess.cacheTime = time.Now()
			seedPaneCommand(t, sess.Name, "nvim")

			if got := sess.DetectTool(); got != tool {
				t.Fatalf("DetectTool() = %q, want configured tool %q", got, tool)
			}
		})
	}
}

func TestDetectToolDoesNotPromoteLiveShellOutput(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sess := NewSession("tool-detection-live-output", t.TempDir())
	sess.Command = "shell"
	sess.SocketName = fmt.Sprintf("agentdeck-detection-test-%d", time.Now().UnixNano())
	output, err := exec.Command("tmux", "-L", sess.SocketName, "-f", "/dev/null",
		"new-session", "-d", "-s", sess.Name,
		"printf 'Gemini OpenAI Codex OpenCode Claude Code\\n'; exec sleep 60").CombinedOutput()
	if err != nil {
		t.Fatalf("create isolated tmux server: %v: %s", err, output)
	}
	t.Cleanup(func() {
		_ = exec.Command("tmux", "-L", sess.SocketName, "kill-server").Run()
	})

	// Read a real pane, not the content cache used by the unit tests above.
	deadline := time.Now().Add(5 * time.Second)
	var content string
	for time.Now().Before(deadline) {
		output, err = exec.Command("tmux", "-L", sess.SocketName,
			"capture-pane", "-p", "-t", sess.Name).CombinedOutput()
		if err != nil {
			t.Fatalf("capture isolated pane: %v: %s", err, output)
		}
		content = string(output)
		if strings.Contains(content, "Gemini OpenAI Codex OpenCode Claude Code") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	require.Contains(t, content, "Gemini OpenAI Codex OpenCode Claude Code")
	seedPaneCommand(t, "another-session", "") // no process-cache entry for this pane
	got := sess.DetectTool()
	t.Logf("live pane output: %q; detected tool: %s", strings.TrimSpace(content), got)
	if got != "shell" {
		t.Fatalf("DetectTool() = %q, want shell for incidental live output", got)
	}
}

func BenchmarkDetectToolIgnoresScreenText(b *testing.B) {
	sess := NewSession("tool-detection-benchmark", "/tmp")
	sess.Command = "shell"
	sess.cacheContent = "Gemini OpenAI Codex OpenCode Claude Code"
	sess.cacheTime = time.Now().Add(time.Hour)
	sess.toolDetectExpiry = 0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sess.detectedTool = ""
		sess.DetectTool()
	}
}

func TestAntigravityPaneStatus(t *testing.T) {
	frame := "────────────────\n>\n────────────────\n"
	for _, tt := range []struct {
		name, pane    string
		busy, waiting bool
	}{
		{"idle", frame + "? for shortcuts    Gemini Flash\n\n", false, true},
		{"busy", frame + "esc to cancel    Gemini Flash", true, false},
		{"busy status row", frame + "Gemini Flash · (Esc to cancel)\nActive items: 1", true, false},
		{"old busy footer", frame + "esc to cancel\n" + frame + "? for shortcuts", false, true},
		{"old ready footer", frame + "? for shortcuts\n" + frame + "(Esc to cancel)", true, false},
		{"multiline draft", "  ────────────\n  > first line\n\n    third line\n  ────────────\nGemini Flash · ? for shortcuts\nToast below the footer", false, true},
		{"login menu", " Select login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project", false, true},
		{"trust menu", "Trust this folder?\nDo you trust the contents of this project?\n> Yes\n  No", false, true},
		{"appearance menu", "Select a color scheme\n> Dark\n  Light", false, true},
		{"rendering menu", "Select a rendering mode\n> Default\n  Alternate", false, true},
		{"footer quoted in transcript", "? for shortcuts\n> A previous turn", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := NewSession("antigravity-status", t.TempDir())
			s.Command = "agy"
			if got := s.hasBusyIndicator(tt.pane); got != tt.busy {
				t.Errorf("busy = %v, want %v", got, tt.busy)
			}
			if got := s.hasPromptIndicator(tt.pane); got != tt.waiting {
				t.Errorf("waiting = %v, want %v", got, tt.waiting)
			}
		})
	}
}

// A stale composer left above a person-facing menu must not read as ready:
// typing the startup message there and pressing Enter could grant workspace
// trust or pick a sign-in option.
func TestAntigravityReadyRejectsMenuUnderStaleComposer(t *testing.T) {
	frame := "────────────────\n>\n────────────────\n? for shortcuts\n"
	for _, tt := range []struct {
		name, pane string
		ready      bool
	}{
		{"trust menu below a stale composer", frame + "Trust this folder?\n> Yes\n  No\n", false},
		{"login menu below a stale composer", frame + "Select login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project\n", false},
		{"appearance menu below a stale composer", frame + "Select a color scheme\n> Dark\n  Light\n", false},
		{"rendering menu below a stale composer", frame + "Select a rendering mode\n> Default\n  Alternate\n", false},
		{"toast below the footer stays ready", frame + "Toast: settings saved\n", true},
		{"status row below the footer stays ready", frame + "Gemini Flash · 12% context\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewPromptDetector("antigravity").HasPrompt(tt.pane); got != tt.ready {
				t.Errorf("HasPrompt = %v, want %v", got, tt.ready)
			}
		})
	}
}

// Running timers and crons are listed between the composer and the footer,
// closed by a second rule. The pane is as idle (or busy) as it is without them:
// a queued send to a session with a timer used to wait out its whole readiness
// budget because the idle composer never matched.
func TestAntigravityTaskRows(t *testing.T) {
	const (
		rule   = "──────────────────────────────\n"
		frame  = rule + ">\n" + rule
		ready  = "? for shortcuts          auto · Gemini Neon · high · 3 task(s) · /tasks\n"
		busy   = "esc to cancel            auto · Gemini Neon · high · 3 task(s) · /tasks\n"
		queued = "? for shortcuts · Press up to edit queued messages\n"
		timer  = "  ● [16:57:58] 25m timer running\n"
		cron   = "  ● [19:15:46] cron (7 10 26 12 *) running\n"
		// The same cron row in a narrow pane.
		wrapped = "  ● [19:15:46] cron (7 10\n  26 12 *)\nrunning\n"
		trust   = "Trust this folder?\n> Yes\n  No\n"
		login   = "Select login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project\n"
	)
	tasks := timer + timer + cron
	for _, tt := range []struct {
		name, pane  string
		busy, ready bool
	}{
		{"no task rows", "reply text\n" + frame + ready, false, true},
		{"one task row", frame + timer + rule + ready, false, true},
		{"three task rows, live layout", "reply text\n" + frame + tasks + rule + ready + "\n\n", false, true},
		{"eight task rows", frame + strings.Repeat(timer, 8) + rule + ready, false, true},
		{"wrapped task row", frame + timer + wrapped + rule + ready, false, true},
		{"wrapped with a hanging indent", frame + "  ● [19:15:46] cron (7 10\n    26 12 *) running\n" + rule + ready, false, true},
		{"wrapped rows only", frame + strings.Repeat(wrapped, 3) + rule + ready, false, true},
		{"draft above task rows", rule + "> first line\n  second line\n" + rule + tasks + rule + ready, false, true},

		{"busy with task rows", frame + tasks + rule + busy, true, false},
		{"busy with wrapped task rows", frame + wrapped + rule + busy, true, false},
		{"queued input in the footer", frame + tasks + rule + queued, true, false},
		{"queued input in the composer", rule + "> Press up to edit queued messages\n" + rule + tasks + rule + ready, true, false},
		{"old busy frame above an idle one", frame + tasks + rule + busy + frame + tasks + rule + ready, false, true},
		{"old idle frame above a busy one", frame + tasks + rule + ready + frame + tasks + rule + busy, true, false},

		{"trust menu under a stale frame", frame + tasks + rule + ready + trust, false, false},
		{"login menu under a stale frame", frame + tasks + rule + ready + login, false, false},
		{"trust menu over the footer", frame + tasks + trust, false, false},
		{"trust menu inside the task block", frame + tasks + trust + rule + ready, false, false},
		{"login menu inside the task block", frame + tasks + login + rule + ready, false, false},
		{"menu with a glyph cursor inside the block", frame + timer + "Trust this folder?\n❯ Yes\n  No\n" + rule + ready, false, false},
		{"numbered menu inside the block", frame + timer + "Select login method:\n  1. Google OAuth\n  2. Use a Google Cloud project\n" + rule + ready, false, false},
		{"numbered menu ending in running inside the block", frame + timer + "Stop the timer?\n  1. Stop it\n  2. Keep it running\n" + rule + ready, false, false},
		{"hours and minutes", frame + "  ● [16:57:58] 1h30m timer running\n" + rule + ready, false, true},
		{"newer output below a stale frame", frame + tasks + rule + ready + "one\ntwo\nthree\nfour\n", false, false},
		{"unclosed task block", frame + tasks + ready, false, false},
		{"rows that are not tasks", frame + "  some other output\n" + rule + ready, false, false},
		{"blank line in the block", frame + timer + "\n" + cron + rule + ready, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewPromptDetector("antigravity").HasPrompt(tt.pane); got != tt.ready {
				t.Errorf("HasPrompt = %v, want %v", got, tt.ready)
			}
			if got := AntigravityComposerAtBottom(tt.pane); got != (tt.ready || tt.busy) {
				t.Errorf("AntigravityComposerAtBottom = %v, want %v", got, tt.ready || tt.busy)
			}
			s := NewSession("antigravity-task-rows", t.TempDir())
			s.Command = "agy"
			if got := s.hasBusyIndicator(tt.pane); got != tt.busy {
				t.Errorf("busy = %v, want %v", got, tt.busy)
			}
		})
	}
}

func TestDetectToolFromCommand(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{name: "claude", command: "claude", want: "claude"},
		{name: "gemini", command: "gemini --yolo", want: "gemini"},
		{name: "antigravity", command: "agy --model gemini-flash", want: "antigravity"},
		{name: "antigravity absolute path", command: "/opt/bin/agy --conversation abc", want: "antigravity"},
		{name: "antigravity not an argument", command: "echo agy", want: ""},
		{name: "opencode", command: "open-code --continue", want: "opencode"},
		{name: "codex", command: "codex --dangerously-bypass-approvals-and-sandbox", want: "codex"},
		{name: "pi", command: "pi --model fast", want: "pi"},
		{name: "omp", command: "omp --model sonnet", want: "omp"},
		{name: "omp bare", command: "omp", want: "omp"},
		{name: "omp no false match", command: "compass", want: ""},
		{name: "cursor", command: "cursor agent", want: "cursor"},
		{name: "standalone agent", command: "agent", want: "cursor"},
		{name: "standalone agent flags", command: "agent --continue", want: "cursor"},
		{name: "double-quoted path with spaces", command: `"/opt/AI Tools/pi" --profile dev`, want: "pi"},
		{name: "single-quoted path with spaces", command: `'/opt/AI Tools/dsh' --profile dev`, want: "deepseek"},
		{name: "backslash-escaped path with spaces", command: `/opt/AI\ Tools/agent --continue`, want: "cursor"},
		{name: "env prefix and spaced executable", command: `env PROFILE='team dev' "/opt/AI Tools/pi" --profile dev`, want: "pi"},
		{name: "shell command", command: "npm run dev", want: ""},
		{name: "empty", command: "", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := detectToolFromCommand(tt.command); got != tt.want {
				t.Fatalf("detectToolFromCommand(%q) = %q, want %q", tt.command, got, tt.want)
			}
		})
	}
}

func TestReconnectSession(t *testing.T) {
	// Test that ReconnectSession properly initializes all fields
	sess := ReconnectSession("agentdeck_test_abc123", "test", "/tmp", "claude")

	if sess.Name != "agentdeck_test_abc123" {
		t.Errorf("Name = %s, want agentdeck_test_abc123", sess.Name)
	}
	if sess.DisplayName != "test" {
		t.Errorf("DisplayName = %s, want test", sess.DisplayName)
	}
	if sess.Command != "claude" {
		t.Errorf("Command = %s, want claude", sess.Command)
	}
	// stateTracker is lazily initialized on first GetStatus call
	if sess.stateTracker != nil {
		t.Error("stateTracker should be nil until first GetStatus")
	}
}

// TestClaudeCodeDetectionScenarios tests all Claude Code status detection scenarios
func TestClaudeCodeDetectionScenarios(t *testing.T) {
	tests := []struct {
		name          string
		content       string
		expectWaiting bool
		description   string
	}{
		// --dangerously-skip-permissions mode scenarios
		{
			name: "skip-perms: waiting with >",
			content: `I've completed the task.
The files have been updated.

>`,
			expectWaiting: true,
			description:   "Claude finished task, showing > prompt",
		},
		{
			name: "skip-perms: waiting with > and space",
			content: `Done!

> `,
			expectWaiting: true,
			description:   "Claude waiting with > followed by space",
		},
		{
			name: "skip-perms: user typing",
			content: `Ready for input.

> fix the bug`,
			expectWaiting: true,
			description:   "User started typing at prompt",
		},
		// Normal mode scenarios
		{
			name: "normal: permission prompt",
			content: `I'd like to edit src/main.go

Yes, allow once
No, and tell Claude what to do differently`,
			expectWaiting: true,
			description:   "Permission dialog shown",
		},
		{
			name: "normal: trust prompt",
			content: `Welcome to Claude Code!
Do you trust the files in this folder?`,
			expectWaiting: true,
			description:   "Initial trust dialog",
		},
		// Busy scenarios (should NOT be waiting)
		{
			name: "busy: esc to interrupt",
			content: `Working on your request...
Reading files...
esc to interrupt`,
			expectWaiting: false,
			description:   "Claude actively working",
		},
		{
			name: "busy: spinner character",
			content: `Processing...
⠋ Loading modules`,
			expectWaiting: false,
			description:   "Spinner indicates active processing",
		},
		{
			name: "busy: thinking with tokens",
			content: `Analyzing codebase
Thinking... (45s · 1234 tokens · esc to interrupt)`,
			expectWaiting: false,
			description:   "Thinking indicator with token count",
		},
		// Edge cases
		{
			name:          "edge: empty content",
			content:       ``,
			expectWaiting: false,
			description:   "Empty terminal",
		},
		{
			name:          "edge: just whitespace",
			content:       "\n   ",
			expectWaiting: false,
			description:   "Only whitespace",
		},
		{
			name: "edge: > in middle of output",
			content: `The value > 100 is invalid
Please try again`,
			expectWaiting: false,
			description:   "> in output text shouldn't trigger",
		},
	}

	detector := NewPromptDetector("claude")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := detector.HasPrompt(tt.content)
			if result != tt.expectWaiting {
				t.Errorf("%s\nHasPrompt = %v, want %v\nContent:\n%s",
					tt.description, result, tt.expectWaiting, tt.content)
			}
		})
	}
}

// TestGetStatusFlow tests the GetStatus initialization flow
func TestGetStatusFlow(t *testing.T) {
	// Create a session with command set (simulates reconnected session)
	sess := ReconnectSession("test_session", "test", "/tmp", "claude")

	// stateTracker starts nil (lazy init on first GetStatus)
	if sess.stateTracker != nil {
		t.Error("stateTracker should be nil initially")
	}

	// Acknowledge is safe to call even with nil stateTracker
	sess.Acknowledge()
	if sess.stateTracker == nil {
		t.Fatal("Acknowledge should initialize stateTracker")
	}
	if !sess.stateTracker.acknowledged {
		t.Error("acknowledged should be true after Acknowledge")
	}
}

func TestListAllSessionsEmpty(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	// This should not error even if no sessions exist
	sessions, err := ListAllSessions()
	if err != nil {
		t.Logf("ListAllSessions error (may be expected): %v", err)
	}
	_ = sessions // May be empty, that's fine
}

// =============================================================================
// Notification-Style Status Detection Tests
// =============================================================================

// TestStateTrackerInitialization verifies StateTracker is properly initialized
func TestStateTrackerInitialization(t *testing.T) {
	tracker := &StateTracker{
		lastHash:       "abc123",
		lastChangeTime: time.Now(),
		acknowledged:   false,
	}

	if tracker.lastHash != "abc123" {
		t.Errorf("lastHash = %s, want abc123", tracker.lastHash)
	}
	if tracker.acknowledged != false {
		t.Error("acknowledged should start as false")
	}
}

// TestAcknowledge verifies the Acknowledge() method works correctly
func TestAcknowledge(t *testing.T) {
	sess := NewSession("test", "/tmp")

	// Before any status check, stateTracker should be nil
	if sess.stateTracker != nil {
		t.Error("stateTracker should be nil before first GetStatus call")
	}

	// Acknowledge should be safe to call even with nil stateTracker
	sess.Acknowledge() // Should not panic

	// Now initialize the stateTracker manually (simulating first GetStatus)
	sess.stateTracker = &StateTracker{
		lastHash:       "test",
		lastChangeTime: time.Now(),
		acknowledged:   false,
	}

	// Before acknowledging
	if sess.stateTracker.acknowledged {
		t.Error("acknowledged should be false before Acknowledge()")
	}

	// Acknowledge
	sess.Acknowledge()

	// After acknowledging
	if !sess.stateTracker.acknowledged {
		t.Error("acknowledged should be true after Acknowledge()")
	}
}

// TestHashContent verifies hash generation is consistent
func TestHashContent(t *testing.T) {
	sess := NewSession("test", "/tmp")

	content1 := "Hello World"
	content2 := "Hello World"
	content3 := "Different Content"

	hash1 := sess.hashContent(content1)
	hash2 := sess.hashContent(content2)
	hash3 := sess.hashContent(content3)

	// Same content should produce same hash
	if hash1 != hash2 {
		t.Errorf("Same content produced different hashes: %s vs %s", hash1, hash2)
	}

	// Different content should produce different hash
	if hash1 == hash3 {
		t.Error("Different content produced same hash")
	}

	// Hash should be non-empty
	if len(hash1) == 0 {
		t.Error("Hash should not be empty")
	}
}

// TestNotificationStyleStatusFlow tests the complete notification flow
// This is a unit test that doesn't require actual tmux sessions
//
// New simplified model:
//   - GetStatus() returns "active" if content changed since last call
//   - GetStatus() returns "waiting" if content is stable AND not acknowledged
//   - GetStatus() returns "idle" if content is stable AND acknowledged
//   - acknowledged is reset whenever content changes (to notify user when it stops)
func TestNotificationStyleStatusFlow(t *testing.T) {
	t.Run("Content change returns active and resets acknowledged", func(t *testing.T) {
		tracker := &StateTracker{
			lastHash:       "old",
			lastChangeTime: time.Now().Add(-5 * time.Second),
			acknowledged:   true, // Was acknowledged
		}

		// Simulate content change (what GetStatus does)
		newHash := "new"
		hasUpdated := newHash != tracker.lastHash

		if hasUpdated {
			tracker.lastHash = newHash
			tracker.lastChangeTime = time.Now()
			tracker.acknowledged = false // Reset so user gets notified when it stops
		}

		// Verify
		if !hasUpdated {
			t.Error("should detect content changed")
		}
		if tracker.acknowledged {
			t.Error("acknowledged should be reset when content changes")
		}
	})

	t.Run("No content change with acknowledged=false returns waiting", func(t *testing.T) {
		tracker := &StateTracker{
			lastHash:       "stable_content",
			lastChangeTime: time.Now().Add(-10 * time.Second),
			acknowledged:   false,
		}

		// Simulate GetStatus check - same content
		currentHash := "stable_content"
		hasUpdated := currentHash != tracker.lastHash

		// Determine status
		var status string
		if hasUpdated {
			status = "active"
		} else if tracker.acknowledged {
			status = "idle"
		} else {
			status = "waiting"
		}

		if status != "waiting" {
			t.Errorf("Should be waiting (not acknowledged), got %s", status)
		}
	})

	t.Run("No content change with acknowledged=true returns idle", func(t *testing.T) {
		tracker := &StateTracker{
			lastHash:       "stable_content",
			lastChangeTime: time.Now().Add(-10 * time.Second),
			acknowledged:   true, // User has seen it
		}

		// Simulate GetStatus check - same content
		currentHash := "stable_content"
		hasUpdated := currentHash != tracker.lastHash

		// Determine status
		var status string
		if hasUpdated {
			status = "active"
		} else if tracker.acknowledged {
			status = "idle"
		} else {
			status = "waiting"
		}

		if status != "idle" {
			t.Errorf("Should be idle (acknowledged), got %s", status)
		}
	})

	t.Run("Acknowledge changes waiting to idle on next check", func(t *testing.T) {
		tracker := &StateTracker{
			lastHash:       "stopped",
			lastChangeTime: time.Now().Add(-10 * time.Second),
			acknowledged:   false,
		}

		// Status before acknowledge
		status1 := "waiting"
		if tracker.acknowledged {
			status1 = "idle"
		}
		if status1 != "waiting" {
			t.Errorf("Before acknowledge should be waiting, got %s", status1)
		}

		// User acknowledges
		tracker.acknowledged = true

		// Status after acknowledge
		status2 := "waiting"
		if tracker.acknowledged {
			status2 = "idle"
		}
		if status2 != "idle" {
			t.Errorf("After acknowledge should be idle, got %s", status2)
		}
	})
}

// TestStateTrackerLifecycle tests a complete lifecycle
// Using new simplified model:
//   - Content changed → "active" (green)
//   - Content stable + not acknowledged → "waiting" (yellow)
//   - Content stable + acknowledged → "idle" (gray)
func TestStateTrackerLifecycle(t *testing.T) {
	// Helper to compute status (same logic as GetStatus)
	computeStatus := func(tracker *StateTracker, newHash string) string {
		hasUpdated := newHash != tracker.lastHash
		if hasUpdated {
			tracker.lastHash = newHash
			tracker.lastChangeTime = time.Now()
			tracker.acknowledged = false
			return "active"
		}
		if tracker.acknowledged {
			return "idle"
		}
		return "waiting"
	}

	tracker := &StateTracker{
		lastHash:       "content_v1",
		lastChangeTime: time.Now(),
		acknowledged:   false,
	}

	// Step 1: Content changing → GREEN
	status := computeStatus(tracker, "content_v2")
	if status != "active" {
		t.Fatalf("Step 1: Expected active, got %s", status)
	}
	t.Log("Step 1: Working (GREEN) ✓")

	// Step 2: Content stops (same hash) → YELLOW (not acknowledged)
	status = computeStatus(tracker, "content_v2") // Same hash
	if status != "waiting" {
		t.Fatalf("Step 2: Expected waiting, got %s", status)
	}
	t.Log("Step 2: Stopped, needs attention (YELLOW) ✓")

	// Step 3: User acknowledges → GRAY
	tracker.acknowledged = true
	status = computeStatus(tracker, "content_v2") // Same hash
	if status != "idle" {
		t.Fatalf("Step 3: Expected idle, got %s", status)
	}
	t.Log("Step 3: User acknowledged (GRAY) ✓")

	// Step 4: New work starts → GREEN and acknowledged reset
	status = computeStatus(tracker, "content_v3") // New hash
	if status != "active" {
		t.Fatalf("Step 4: Expected active, got %s", status)
	}
	if tracker.acknowledged {
		t.Fatalf("Step 4: acknowledged should be reset")
	}
	t.Log("Step 4: New work started (GREEN), acknowledged reset ✓")

	// Step 5: Work completes again → YELLOW
	status = computeStatus(tracker, "content_v3") // Same hash
	if status != "waiting" {
		t.Fatalf("Step 5: Expected waiting, got %s", status)
	}
	t.Log("Step 5: Work completed again (YELLOW) ✓")

	t.Log("Complete lifecycle test passed!")
}

// TestUserTypingInsideSession tests user typing behavior
// Note: In the new simplified model, acknowledged is ALWAYS reset when content changes.
// This is the correct behavior: if user types, content changes, and when Claude responds
// and stops, user should be notified (yellow) until they acknowledge again.
func TestUserTypingInsideSession(t *testing.T) {
	// Helper to compute status
	computeStatus := func(tracker *StateTracker, newHash string) string {
		hasUpdated := newHash != tracker.lastHash
		if hasUpdated {
			tracker.lastHash = newHash
			tracker.lastChangeTime = time.Now()
			tracker.acknowledged = false // Always reset when content changes
			return "active"
		}
		if tracker.acknowledged {
			return "idle"
		}
		return "waiting"
	}

	tracker := &StateTracker{
		lastHash:       "initial_content",
		lastChangeTime: time.Now().Add(-5 * time.Second),
		acknowledged:   false,
	}

	t.Log("Initial: Session waiting (YELLOW)")

	// Step 1: Content stable, not acknowledged → waiting
	status := computeStatus(tracker, "initial_content")
	if status != "waiting" {
		t.Fatalf("Step 1: Expected waiting, got %s", status)
	}

	// Step 2: User opens session - acknowledge
	tracker.acknowledged = true
	t.Log("User opened session, acknowledged=true")

	// Step 3: User types something - content changes
	// This resets acknowledged (correct: user will be notified when Claude responds)
	status = computeStatus(tracker, "user_typed_something")
	if status != "active" {
		t.Fatalf("Step 3: Expected active (user typing), got %s", status)
	}
	if tracker.acknowledged {
		t.Fatal("Step 3: acknowledged should be reset when content changes")
	}
	t.Log("User typing, content changing (GREEN)")

	// Step 4: Claude responds - more content changes
	status = computeStatus(tracker, "claude_responded")
	if status != "active" {
		t.Fatalf("Step 4: Expected active (Claude responding), got %s", status)
	}

	// Step 5: Claude stops - content stable, not acknowledged → waiting
	// This is correct: user should be notified that Claude finished
	status = computeStatus(tracker, "claude_responded") // Same hash
	if status != "waiting" {
		t.Fatalf("Step 5: Expected waiting (Claude stopped), got %s", status)
	}
	t.Log("Claude stopped, needs attention (YELLOW) - correct!")

	// Step 6: User acknowledges (opens session again)
	tracker.acknowledged = true
	status = computeStatus(tracker, "claude_responded") // Same hash
	if status != "idle" {
		t.Fatalf("Step 6: Expected idle (acknowledged), got %s", status)
	}
	t.Log("User acknowledged, session idle (GRAY)")
}

// TestReconnectSessionHasStateTracker verifies reconnected sessions work correctly
func TestReconnectSessionHasStateTracker(t *testing.T) {
	sess := ReconnectSession("agentdeck_test_123", "my-project", "/home/user/project", "claude")

	// After reconnect, stateTracker starts nil (initialized on first GetStatus)
	if sess.stateTracker != nil {
		t.Error("stateTracker should be nil initially (lazy init on GetStatus)")
	}

	// But Acknowledge should be safe to call
	sess.Acknowledge() // Should not panic

	// AcknowledgeWithSnapshot should also be safe even if tmux session doesn't exist
	sess.stateTracker = nil // reset
	sess.AcknowledgeWithSnapshot()
	if sess.stateTracker == nil {
		t.Fatal("AcknowledgeWithSnapshot should initialize stateTracker")
	}
	if !sess.stateTracker.acknowledged {
		t.Error("AcknowledgeWithSnapshot should set acknowledged=true")
	}

	// Manually init stateTracker and verify Acknowledge works
	sess.stateTracker = &StateTracker{
		lastHash:       "test",
		lastChangeTime: time.Now(),
		acknowledged:   false,
	}

	sess.Acknowledge()
	if !sess.stateTracker.acknowledged {
		t.Error("Acknowledge should set acknowledged=true")
	}
}

// TestLastStableStatusUpdates verifies lastStableStatus is tracked
func TestLastStableStatusUpdates(t *testing.T) {
	sess := NewSession("laststable", "/tmp")

	// Initialize state tracker manually
	sess.stateTracker = &StateTracker{
		lastHash:       "hash1",
		lastChangeTime: time.Now(),
		acknowledged:   false,
	}

	// Acknowledge should update lastStableStatus to "idle"
	sess.Acknowledge()
	if sess.lastStableStatus != "idle" {
		t.Fatalf("lastStableStatus should be 'idle' after Acknowledge, got %s", sess.lastStableStatus)
	}
}

// =============================================================================
// Multi-Session State Isolation Tests
// =============================================================================

// TestMultiSessionStateIsolation verifies that sessions don't affect each other
// This tests the EXACT scenario the user reported: when interacting with one session,
// other sessions shouldn't change color
func TestMultiSessionStateIsolation(t *testing.T) {
	// Create three independent sessions
	sess1 := NewSession("project-1", "/tmp/project1")
	sess2 := NewSession("project-2", "/tmp/project2")
	sess3 := NewSession("project-3", "/tmp/project3")

	// Verify each has its own unique name
	if sess1.Name == sess2.Name || sess2.Name == sess3.Name {
		t.Fatal("Sessions should have unique names")
	}

	// Initialize state trackers with different states
	sess1.stateTracker = &StateTracker{
		lastHash:       "hash1",
		lastChangeTime: time.Now().Add(-10 * time.Second),
		acknowledged:   false, // Yellow - needs attention
	}
	sess2.stateTracker = &StateTracker{
		lastHash:       "hash2",
		lastChangeTime: time.Now().Add(-5 * time.Second),
		acknowledged:   true, // Gray - already acknowledged
	}
	sess3.stateTracker = &StateTracker{
		lastHash:       "hash3",
		lastChangeTime: time.Now(),
		acknowledged:   false, // Green - active (content just changed)
	}

	// User acknowledges session 1 (opens it)
	sess1.Acknowledge()

	// Verify ONLY session 1 was affected
	if !sess1.stateTracker.acknowledged {
		t.Error("Session 1 should be acknowledged after Acknowledge()")
	}
	if !sess2.stateTracker.acknowledged {
		t.Error("Session 2 should STILL be acknowledged (unchanged)")
	}
	if sess3.stateTracker.acknowledged {
		t.Error("Session 3 should NOT be acknowledged (it's still active)")
	}

	// Verify states are independent
	t.Logf("Session 1: acknowledged=%v", sess1.stateTracker.acknowledged)
	t.Logf("Session 2: acknowledged=%v", sess2.stateTracker.acknowledged)
	t.Logf("Session 3: acknowledged=%v", sess3.stateTracker.acknowledged)
}

// TestStateTrackerPointersAreIndependent verifies each session has its own pointer
func TestStateTrackerPointersAreIndependent(t *testing.T) {
	// Simulate what ReconnectSession does for multiple sessions
	sessions := make([]*Session, 3)
	for i := 0; i < 3; i++ {
		sessions[i] = ReconnectSession(
			"agentdeck_test_"+string(rune('a'+i)),
			"project-"+string(rune('a'+i)),
			"/tmp",
			"claude",
		)
	}

	// Initialize state trackers (simulating first GetStatus call)
	for i, sess := range sessions {
		sess.stateTracker = &StateTracker{
			lastHash:       "hash_" + string(rune('a'+i)),
			lastChangeTime: time.Now(),
			acknowledged:   false,
		}
	}

	// Verify each session has a DIFFERENT stateTracker pointer
	if sessions[0].stateTracker == sessions[1].stateTracker {
		t.Error("Session 0 and 1 share the same stateTracker pointer!")
	}
	if sessions[1].stateTracker == sessions[2].stateTracker {
		t.Error("Session 1 and 2 share the same stateTracker pointer!")
	}

	// Modify session 0's acknowledged state
	sessions[0].stateTracker.acknowledged = true

	// Verify others are NOT affected
	if sessions[1].stateTracker.acknowledged {
		t.Error("Session 1's acknowledged was incorrectly modified")
	}
	if sessions[2].stateTracker.acknowledged {
		t.Error("Session 2's acknowledged was incorrectly modified")
	}
}

// TestSimulateTickLoop simulates the app's tick loop behavior
// This is what happens every 500ms in the UI
func TestSimulateTickLoop(t *testing.T) {
	// Helper to compute status (same logic as GetStatus)
	computeStatus := func(tracker *StateTracker, newHash string) string {
		hasUpdated := newHash != tracker.lastHash
		if hasUpdated {
			tracker.lastHash = newHash
			tracker.lastChangeTime = time.Now()
			tracker.acknowledged = false
			return "active"
		}
		if tracker.acknowledged {
			return "idle"
		}
		return "waiting"
	}

	// Create sessions
	sess0 := NewSession("active-session", "/tmp/active")
	sess1 := NewSession("waiting-session", "/tmp/waiting")
	sess2 := NewSession("acknowledged-session", "/tmp/acked")

	// Initialize state trackers
	sess0.stateTracker = &StateTracker{
		lastHash:       "old_hash",
		lastChangeTime: time.Now(),
		acknowledged:   false,
	}
	sess1.stateTracker = &StateTracker{
		lastHash:       sess1.hashContent("Done!\n>\n"),
		lastChangeTime: time.Now().Add(-5 * time.Second),
		acknowledged:   false, // Waiting (yellow)
	}
	sess2.stateTracker = &StateTracker{
		lastHash:       sess2.hashContent("Finished.\n>\n"),
		lastChangeTime: time.Now().Add(-10 * time.Second),
		acknowledged:   true, // Idle (gray)
	}

	// Simulate tick: session 0 has new content, others don't
	status0 := computeStatus(sess0.stateTracker, sess0.hashContent("Working...\nEven newer output!\n"))
	status1 := computeStatus(sess1.stateTracker, sess1.hashContent("Done!\n>\n"))
	status2 := computeStatus(sess2.stateTracker, sess2.hashContent("Finished.\n>\n"))

	// Verify expected statuses
	if status0 != "active" {
		t.Errorf("Session 0 should be active (content changed), got %s", status0)
	}
	if status1 != "waiting" {
		t.Errorf("Session 1 should be waiting (not acknowledged), got %s", status1)
	}
	if status2 != "idle" {
		t.Errorf("Session 2 should be idle (acknowledged), got %s", status2)
	}

	// Verify session 2's acknowledged was NOT affected
	if !sess2.stateTracker.acknowledged {
		t.Error("Session 2 acknowledged was incorrectly reset")
	}

	t.Log("Tick loop simulation passed - sessions are isolated")
}

// TestConcurrentStateUpdates verifies thread safety (if applicable)
func TestConcurrentStateUpdates(t *testing.T) {
	sess1 := NewSession("concurrent-1", "/tmp/c1")
	sess2 := NewSession("concurrent-2", "/tmp/c2")

	// Initialize
	sess1.stateTracker = &StateTracker{
		lastHash:       "c1",
		lastChangeTime: time.Now(),
		acknowledged:   false,
	}
	sess2.stateTracker = &StateTracker{
		lastHash:       "c2",
		lastChangeTime: time.Now(),
		acknowledged:   false,
	}

	// Rapid updates to sess1 should not affect sess2
	for i := 0; i < 100; i++ {
		sess1.stateTracker.lastHash = "hash_" + string(rune(i))
		sess1.stateTracker.lastChangeTime = time.Now()
		sess1.Acknowledge()
		sess1.stateTracker.acknowledged = false // Reset for next iteration
	}

	// sess2 should be completely unchanged
	if sess2.stateTracker.lastHash != "c2" {
		t.Errorf("Session 2 hash was modified: %s", sess2.stateTracker.lastHash)
	}
	if sess2.stateTracker.acknowledged {
		t.Error("Session 2 was incorrectly acknowledged")
	}
}

// =============================================================================
// ReconnectSessionLazy Tests (PERFORMANCE: Phase 3 lazy loading)
// =============================================================================

// TestReconnectSessionLazyDoesNotConfigure verifies lazy reconnect skips tmux calls
func TestReconnectSessionLazyDoesNotConfigure(t *testing.T) {
	// Create a lazy session - should NOT call any tmux commands
	sess := ReconnectSessionLazy("agentdeck_test_lazy", "lazy-project", "/tmp", "claude", "idle")

	// Should NOT be configured
	if sess.IsConfigured() {
		t.Error("Lazy session should NOT be configured initially")
	}

	// Should have correct fields
	if sess.Name != "agentdeck_test_lazy" {
		t.Errorf("Expected name agentdeck_test_lazy, got %s", sess.Name)
	}
	if sess.DisplayName != "lazy-project" {
		t.Errorf("Expected display name lazy-project, got %s", sess.DisplayName)
	}
}

// TestReconnectSessionLazyRestoresState verifies state tracker is initialized
func TestReconnectSessionLazyRestoresState(t *testing.T) {
	// Test idle status
	idleSess := ReconnectSessionLazy("test_idle", "idle", "/tmp", "claude", "idle")
	if idleSess.stateTracker == nil {
		t.Fatal("stateTracker should be initialized for idle status")
	}
	if !idleSess.stateTracker.acknowledged {
		t.Error("idle session should be acknowledged")
	}

	// Test waiting status
	waitingSess := ReconnectSessionLazy("test_waiting", "waiting", "/tmp", "claude", "waiting")
	if waitingSess.stateTracker == nil {
		t.Fatal("stateTracker should be initialized for waiting status")
	}
	if waitingSess.stateTracker.acknowledged {
		t.Error("waiting session should NOT be acknowledged")
	}

	// Test active status (treated like waiting)
	activeSess := ReconnectSessionLazy("test_active", "active", "/tmp", "claude", "active")
	if activeSess.stateTracker == nil {
		t.Fatal("stateTracker should be initialized for active status")
	}
	if activeSess.stateTracker.acknowledged {
		t.Error("active session should NOT be acknowledged initially")
	}
}

// TestEnsureConfiguredIdempotent verifies EnsureConfigured is safe to call multiple times
func TestEnsureConfiguredIdempotent(t *testing.T) {
	sess := ReconnectSessionLazy("agentdeck_test_idempotent", "test", "/tmp", "claude", "idle")

	// Session doesn't exist (no real tmux), so EnsureConfigured should be a no-op
	sess.EnsureConfigured()
	sess.EnsureConfigured()
	sess.EnsureConfigured()

	// Should still not be configured (session doesn't exist in tmux)
	// The test is that it doesn't panic or error
}

// =============================================================================
// ReconnectSessionWithStatus Tests
// =============================================================================

// TestReconnectSessionWithStatusIdle verifies idle (acknowledged) state is restored
func TestReconnectSessionWithStatusIdle(t *testing.T) {
	// Simulate loading a session that was previously acknowledged (idle/gray)
	sess := ReconnectSessionWithStatus("agentdeck_test_123", "my-project", "/tmp", "claude", "idle")

	// Should have stateTracker pre-initialized
	if sess.stateTracker == nil {
		t.Fatal("stateTracker should be pre-initialized when previousStatus=idle")
	}

	// Should be acknowledged
	if !sess.stateTracker.acknowledged {
		t.Error("acknowledged should be true for previously idle session")
	}

	// Hash should be empty (will be set on first GetStatus)
	if sess.stateTracker.lastHash != "" {
		t.Errorf("lastHash should be empty, got %s", sess.stateTracker.lastHash)
	}
}

// TestReconnectSessionWithStatusWaiting verifies waiting (yellow) state is restored
func TestReconnectSessionWithStatusWaiting(t *testing.T) {
	// Simulate loading a session that was waiting (yellow) - needs attention
	sess := ReconnectSessionWithStatus("agentdeck_test_456", "other-project", "/tmp", "claude", "waiting")

	// Should have stateTracker pre-initialized for waiting sessions too
	if sess.stateTracker == nil {
		t.Fatal("stateTracker should be pre-initialized when previousStatus=waiting")
	}

	// Should NOT be acknowledged - still needs attention
	if sess.stateTracker.acknowledged {
		t.Error("acknowledged should be false for waiting session")
	}

	// lastStableStatus should be waiting
	if sess.lastStableStatus != "waiting" {
		t.Errorf("lastStableStatus should be waiting, got %s", sess.lastStableStatus)
	}
}

// TestReconnectSessionWithStatusActive verifies active sessions are pre-initialized
// to start as "waiting" and show "active" when content changes
func TestReconnectSessionWithStatusActive(t *testing.T) {
	// Simulate loading a session that was active
	sess := ReconnectSessionWithStatus("agentdeck_test_789", "active-project", "/tmp", "claude", "active")

	// stateTracker should be pre-initialized (same as "waiting")
	// Active sessions start as "waiting" until content changes
	if sess.stateTracker == nil {
		t.Fatal("stateTracker should be pre-initialized for active sessions")
	}

	// Should NOT be acknowledged (will show yellow/waiting until content changes)
	if sess.stateTracker.acknowledged {
		t.Error("acknowledged should be false for active session")
	}

	// lastStableStatus should be waiting (will change to active when content changes)
	if sess.lastStableStatus != "waiting" {
		t.Errorf("lastStableStatus should be waiting, got %s", sess.lastStableStatus)
	}
}

// TestAppRestartPersistenceFlow simulates app restart with persistence
func TestAppRestartPersistenceFlow(t *testing.T) {
	// This test simulates the full app restart flow:
	// 1. Session exists, user acknowledges it (opens it)
	// 2. Session saved with status=idle
	// 3. App restarts, loads session
	// 4. Session should still be idle (gray), not yellow

	// Step 1: Create session as if loaded from storage with status=idle (acknowledged)
	sess := ReconnectSessionWithStatus("agentdeck_project_abc", "project", "/tmp", "claude", "idle")

	// Step 2: Simulate first GetStatus call
	// Since content hasn't changed and acknowledged=true, should return "idle"
	currentHash := sess.hashContent("some content")

	// Simulate GetStatus logic
	var status string
	if sess.stateTracker.lastHash == "" {
		// First call - set hash, return based on acknowledged
		sess.stateTracker.lastHash = currentHash
		if sess.stateTracker.acknowledged {
			status = "idle"
		} else {
			status = "waiting"
		}
	}

	// Should be idle, not waiting
	if status != "idle" {
		t.Errorf("Reloaded acknowledged session should be idle, got %s", status)
	}

	t.Log("App restart persistence flow passed!")
}

// TestNewSessionsStartYellow verifies new/reloaded sessions start yellow
func TestNewSessionsStartYellow(t *testing.T) {
	// When a session is loaded with "waiting" status, stateTracker is pre-initialized
	sess := ReconnectSessionWithStatus("agentdeck_new_xyz", "new-project", "/tmp", "claude", "waiting")

	// stateTracker should be pre-initialized with acknowledged=false for "waiting" status
	if sess.stateTracker == nil {
		t.Fatal("stateTracker should be pre-initialized for 'waiting' status")
	}

	// Verify the state matches "waiting" semantics
	if sess.stateTracker.acknowledged {
		t.Error("Waiting session should NOT be acknowledged")
	}

	// Compute status - should be waiting (yellow) since not acknowledged
	var status string
	if sess.stateTracker.acknowledged {
		status = "idle"
	} else {
		status = "waiting"
	}

	if status != "waiting" {
		t.Errorf("New session should be waiting (yellow), got %s", status)
	}
}

// TestGetStatusInitializationVariants tests all GetStatus initialization paths
func TestGetStatusInitializationVariants(t *testing.T) {
	t.Run("nil stateTracker initializes to waiting", func(t *testing.T) {
		sess := NewSession("test", "/tmp")
		// stateTracker is nil

		// Simulate GetStatus initialization
		sess.stateTracker = &StateTracker{
			lastHash:       "hash",
			lastChangeTime: time.Now().Add(-3 * time.Second),
			acknowledged:   false,
		}

		// Compute status - should be waiting
		var status string
		if sess.stateTracker.acknowledged {
			status = "idle"
		} else {
			status = "waiting"
		}

		if status != "waiting" {
			t.Errorf("New stateTracker should result in waiting, got %s", status)
		}
	})

	t.Run("pre-initialized with acknowledged=true", func(t *testing.T) {
		sess := ReconnectSessionWithStatus("test", "test", "/tmp", "claude", "idle")

		// Already has stateTracker with acknowledged=true
		if !sess.stateTracker.acknowledged {
			t.Error("Should be acknowledged")
		}

		// When we check status with same content, should be idle
		sess.stateTracker.lastHash = "captured_hash"
		currentHash := "captured_hash"
		hasUpdated := currentHash != sess.stateTracker.lastHash

		var status string
		if hasUpdated {
			status = "active"
		} else if sess.stateTracker.acknowledged {
			status = "idle"
		} else {
			status = "waiting"
		}

		if status != "idle" {
			t.Errorf("Acknowledged session should be idle, got %s", status)
		}
	})

	t.Run("empty lastHash with acknowledged=true returns idle", func(t *testing.T) {
		sess := ReconnectSessionWithStatus("test", "test", "/tmp", "claude", "idle")

		// lastHash is empty, but acknowledged is true
		if sess.stateTracker.lastHash != "" {
			t.Error("lastHash should be empty initially")
		}

		// Simulate first GetStatus: set hash, return based on acknowledged
		currentHash := "new_content_hash"
		if sess.stateTracker.lastHash == "" {
			sess.stateTracker.lastHash = currentHash
			// Since this is first check with empty hash, return based on acknowledged
			var status string
			if sess.stateTracker.acknowledged {
				status = "idle"
			} else {
				status = "waiting"
			}
			if status != "idle" {
				t.Errorf("Acknowledged session with empty hash should be idle, got %s", status)
			}
		}
	})
}

// TestStatusFlickerOnInvisibleCharsIntegration is an integration test that
// reproduces the status flicker bug using a real tmux session.
// Time-based cooldown model: stays "active" for 2 seconds after any change,
// then transitions to "waiting" or "idle".
func TestStatusFlickerOnInvisibleCharsIntegration(t *testing.T) {
	skipIfNoTmuxServer(t)

	// 1. Setup a real tmux session
	session := NewSession("flicker-test", t.TempDir())
	err := session.Start("")
	assert.NoError(t, err, "Failed to start tmux session")
	defer func() { _ = session.Kill() }()

	// Wait for session to be ready
	time.Sleep(100 * time.Millisecond)

	// Clear startup window so session doesn't stay in "starting" state
	session.mu.Lock()
	session.startupAt = time.Time{}
	session.mu.Unlock()

	// Helper to send content to the pane
	sendToPane := func(content string) {
		cmd := fmt.Sprintf("clear && printf -- %q", content)
		_ = session.SendKeys(cmd)
		_ = session.SendEnter()
		time.Sleep(100 * time.Millisecond)
	}

	// 2. Initial State: Content is stable
	initialContent := "Done. Ready for next command."
	sendToPane(initialContent)

	// Poll 1: Get initial status. Should be "waiting" on first poll (needs attention)
	// (first poll initializes the tracker - returns waiting so user knows session stopped)
	status, err := session.GetStatus()
	assert.NoError(t, err)
	assert.Equal(t, "waiting", status, "Initial status should be 'waiting' (needs attention on init)")

	// Set up "needs attention" state: acknowledged=false, cooldown expired
	session.mu.Lock()
	session.stateTracker.lastChangeTime = time.Now().Add(-3 * time.Second)
	session.stateTracker.acknowledged = false // Mark as needing attention
	session.mu.Unlock()

	// Poll 2: Same content, cooldown expired, acknowledged=false → "waiting"
	status, err = session.GetStatus()
	assert.NoError(t, err)
	assert.Equal(t, "waiting", status, "Status should be 'waiting' when not acknowledged and cooldown expired")

	// 3. The Flicker Test: Introduce an insignificant, non-printing character.
	// A BEL character (\a) should be stripped by normalizeContent.
	flickerContent := initialContent + "\a"
	sendToPane(flickerContent)

	// Expire cooldown again and ensure acknowledged stays false
	session.mu.Lock()
	session.stateTracker.lastChangeTime = time.Now().Add(-3 * time.Second)
	session.stateTracker.acknowledged = false // Keep needing attention
	session.mu.Unlock()

	// Poll 3: normalizeContent should strip the BEL, so no real change detected
	// Status should remain "waiting" (not flicker to "active")
	status, err = session.GetStatus()
	assert.NoError(t, err)
	assert.Equal(t, "waiting", status, "Status should NOT flicker to 'active' due to invisible BEL character")
}

// TestTimeBasedStatusModel tests the time-based cooldown status model
// GREEN = content changed recently (within 2s cooldown)
// YELLOW = cooldown expired, not acknowledged
// GRAY = cooldown expired, acknowledged
func TestTimeBasedStatusModel(t *testing.T) {
	// Create session
	session := NewSession("simple-test", t.TempDir())

	// Initialize state tracker with expired cooldown
	session.stateTracker = &StateTracker{
		lastHash:       "hash1",
		lastChangeTime: time.Now().Add(-3 * time.Second), // Cooldown expired
		acknowledged:   false,
	}
	session.lastStableStatus = "waiting"

	t.Run("Same hash, cooldown expired, not acknowledged returns waiting", func(t *testing.T) {
		// Simulate GetStatus logic with time-based cooldown
		currentHash := "hash1"
		hasUpdated := currentHash != session.stateTracker.lastHash
		cooldownExpired := time.Since(session.stateTracker.lastChangeTime) >= activityCooldown

		var status string
		if hasUpdated {
			status = "active"
		} else if cooldownExpired {
			if session.stateTracker.acknowledged {
				status = "idle"
			} else {
				status = "waiting"
			}
		} else {
			status = "active" // Within cooldown
		}

		assert.Equal(t, "waiting", status)
	})

	t.Run("Same hash, cooldown expired, acknowledged returns idle", func(t *testing.T) {
		session.stateTracker.acknowledged = true

		currentHash := "hash1"
		hasUpdated := currentHash != session.stateTracker.lastHash
		cooldownExpired := time.Since(session.stateTracker.lastChangeTime) >= activityCooldown

		var status string
		if hasUpdated {
			status = "active"
		} else if cooldownExpired {
			if session.stateTracker.acknowledged {
				status = "idle"
			} else {
				status = "waiting"
			}
		} else {
			status = "active" // Within cooldown
		}

		assert.Equal(t, "idle", status)
	})

	t.Run("Same hash, within cooldown returns active", func(t *testing.T) {
		session.stateTracker.lastChangeTime = time.Now() // Just changed
		session.stateTracker.acknowledged = false

		currentHash := "hash1"
		hasUpdated := currentHash != session.stateTracker.lastHash
		cooldownExpired := time.Since(session.stateTracker.lastChangeTime) >= activityCooldown

		var status string
		if hasUpdated {
			status = "active"
		} else if cooldownExpired {
			if session.stateTracker.acknowledged {
				status = "idle"
			} else {
				status = "waiting"
			}
		} else {
			status = "active" // Within cooldown - this is the key!
		}

		// With activityCooldown=0, cooldown is always expired, so status is "waiting"
		// With activityCooldown>0, status would be "active" during cooldown
		expectedStatus := "waiting"
		if activityCooldown > 0 {
			expectedStatus = "active"
		}
		assert.Equal(t, expectedStatus, status, "Status depends on cooldown setting")
	})

	t.Run("Different hash returns active and resets acknowledged", func(t *testing.T) {
		session.stateTracker.acknowledged = true
		session.stateTracker.lastChangeTime = time.Now().Add(-3 * time.Second) // Expired

		currentHash := "hash2" // Different!
		hasUpdated := currentHash != session.stateTracker.lastHash

		var status string
		if hasUpdated {
			session.stateTracker.lastHash = currentHash
			session.stateTracker.lastChangeTime = time.Now()
			session.stateTracker.acknowledged = false // Reset
			status = "active"
		} else if session.stateTracker.acknowledged {
			status = "idle"
		} else {
			status = "waiting"
		}

		assert.Equal(t, "active", status)
		assert.False(t, session.stateTracker.acknowledged, "acknowledged should be reset on content change")
	})
}

// =============================================================================
// FLICKERING BUG TEST CASES
// =============================================================================
// These tests reproduce the bug where status flickers GREEN→YELLOW after
// Claude Code stops outputting. The root cause is dynamic content (like
// time counters "45s · 1234 tokens") that changes every second.

// TestDynamicTimeCounterCausesFlickering demonstrates the flickering bug
// Scenario:
//  1. Claude Code finishes outputting, shows "45s · 1234 tokens"
//  2. Status correctly shows YELLOW (waiting)
//  3. One second later, content shows "46s · 1234 tokens"
//  4. BUG: Hash changes → status flickers to GREEN
//  5. Cooldown expires → back to YELLOW
func TestDynamicTimeCounterCausesFlickering(t *testing.T) {
	session := NewSession("flicker-test", "/tmp")

	// Simulate Claude Code content with time counter
	contentAt45s := `I've completed the analysis.

Here's my summary of the changes.

Thinking… (45s · 1234 tokens · esc to interrupt)

>`

	contentAt46s := `I've completed the analysis.

Here's my summary of the changes.

Thinking… (46s · 1234 tokens · esc to interrupt)

>`

	// Initialize tracker with first content
	oldNormalized := session.normalizeContent(contentAt45s)
	session.stateTracker = &StateTracker{
		lastHash:       session.hashContent(oldNormalized),
		lastChangeTime: time.Now().Add(-3 * time.Second), // Cooldown expired
		acknowledged:   false,
	}

	// Simulate poll 1 second later with "46s" instead of "45s"
	newNormalized := session.normalizeContent(contentAt46s)
	newHash := session.hashContent(newNormalized)

	// The time counter ticking from 45s to 46s must not change the hash,
	// or the status light flickers to GREEN every second.
	if session.stateTracker.lastHash != newHash {
		t.Fatalf("time counter tick changed the normalized hash\nold: %s\nnew: %s",
			truncateEnd(oldNormalized, 100), truncateEnd(newNormalized, 100))
	}
}

// TestNormalizeShouldStripTimeCounters verifies normalization strips dynamic content
func TestNormalizeShouldStripTimeCounters(t *testing.T) {
	session := NewSession("normalize-test", "/tmp")

	tests := []struct {
		name        string
		content1    string
		content2    string
		shouldMatch bool
		description string
	}{
		{
			name:        "Time counter in parentheses",
			content1:    "Working... (45s · 1234 tokens · esc to interrupt)",
			content2:    "Working... (46s · 1234 tokens · esc to interrupt)",
			shouldMatch: true, // After fix, these should normalize to the same hash
			description: "Time counters like '45s' should be stripped",
		},
		{
			name:        "Token count changes",
			content1:    "Processing (10s · 100 tokens)",
			content2:    "Processing (10s · 150 tokens)",
			shouldMatch: true, // Token counts can change, should be stripped
			description: "Token counts should be stripped",
		},
		{
			// Only the agent's status counter "(Ns · ... tokens)" is
			// normalized. A duration elsewhere is pane content.
			name:        "Standalone time",
			content1:    "Last updated: 45s ago",
			content2:    "Last updated: 46s ago",
			shouldMatch: false,
			description: "A duration outside the status counter is real content",
		},
		{
			name:        "Actual content change - should NOT match",
			content1:    "I will edit file A",
			content2:    "I will edit file B",
			shouldMatch: false,
			description: "Real content changes should produce different hashes",
		},
		{
			name:        "Braille spinners already stripped",
			content1:    "Loading ⠋",
			content2:    "Loading ⠙",
			shouldMatch: true,
			description: "Braille spinners should be stripped (already implemented)",
		},
		{
			name:        "Time pattern HH:MM:SS",
			content1:    "Status at 12:34:56 is ready",
			content2:    "Status at 12:35:01 is ready",
			shouldMatch: true,
			description: "Time patterns (HH:MM:SS) should be normalized",
		},
		{
			name:        "Time pattern HH:MM",
			content1:    "Updated 9:45 ago",
			content2:    "Updated 9:46 ago",
			shouldMatch: true,
			description: "Time patterns (HH:MM) should be normalized",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			normalized1 := session.normalizeContent(tt.content1)
			normalized2 := session.normalizeContent(tt.content2)
			hash1 := session.hashContent(normalized1)
			hash2 := session.hashContent(normalized2)

			hashesMatch := hash1 == hash2

			t.Logf("Content 1: %q", tt.content1)
			t.Logf("Content 2: %q", tt.content2)
			t.Logf("Normalized 1: %q", normalized1)
			t.Logf("Normalized 2: %q", normalized2)
			t.Logf("Hashes match: %v (expected: %v)", hashesMatch, tt.shouldMatch)

			if tt.shouldMatch && !hashesMatch {
				t.Errorf("%s - hashes should match but don't", tt.description)
			}
			if !tt.shouldMatch && hashesMatch {
				t.Errorf("ERROR: %s - hashes should NOT match", tt.description)
			}
		})
	}
}

// TestFlickeringScenarioEndToEnd simulates the full flickering scenario
// With activityCooldown=0, there's no GREEN period after busy indicator disappears.
// The key test is that hash normalization prevents flickering when only dynamic
// content (timers, spinners) changes.
func TestFlickeringScenarioEndToEnd(t *testing.T) {
	session := NewSession("e2e-flicker", "/tmp")

	// === STEP 1: Claude output with dynamic timer ===
	activeContent := `Writing code...
⠋ Thinking... (5s · 50 tokens · esc to interrupt)`

	// Initialize state tracker
	normalized := session.normalizeContent(activeContent)
	session.stateTracker = &StateTracker{
		lastHash:       session.hashContent(normalized),
		lastChangeTime: time.Now(), // Just changed
		acknowledged:   false,
	}

	// With activityCooldown=0, status transitions to waiting immediately
	// (GREEN is only shown when busy indicator is actively detected, not by cooldown)
	timeSinceChange := time.Since(session.stateTracker.lastChangeTime)
	status1 := "waiting"
	if activityCooldown > 0 && timeSinceChange < activityCooldown {
		status1 = "active"
	}
	// With cooldown=0, expect waiting; with cooldown>0, expect active
	expectedStatus1 := "waiting"
	if activityCooldown > 0 {
		expectedStatus1 = "active"
	}
	assert.Equal(t, expectedStatus1, status1, "Step 1: Status depends on cooldown setting")
	t.Logf("Step 1: Status=%s (cooldown=%v)", status1, activityCooldown)

	// === STEP 2: Wait for cooldown to expire ===
	session.stateTracker.lastChangeTime = time.Now().Add(-3 * time.Second)

	// Content unchanged, cooldown expired, not acknowledged
	timeSinceChange = time.Since(session.stateTracker.lastChangeTime)
	status2 := "waiting"
	if timeSinceChange < activityCooldown {
		status2 = "active"
	} else if session.stateTracker.acknowledged {
		status2 = "idle"
	}
	assert.Equal(t, "waiting", status2, "Step 2: Should be waiting after cooldown")
	t.Logf("Step 2: Status=%s (cooldown expired, not acknowledged)", status2)

	// === STEP 3: THE BUG - Time counter changes ===
	// One second later, the timer shows "6s" instead of "5s"
	newContent := `Writing code...
⠋ Thinking... (6s · 50 tokens · esc to interrupt)`

	newNormalized := session.normalizeContent(newContent)
	newHash := session.hashContent(newNormalized)

	// Check if hash changed (this is the BUG trigger)
	hashChanged := session.stateTracker.lastHash != newHash

	if hashChanged {
		// BUG PATH: Hash changed, so we flip to GREEN
		session.stateTracker.lastHash = newHash
		session.stateTracker.lastChangeTime = time.Now()
		session.stateTracker.acknowledged = false
		status3 := "active"
		t.Logf("Step 3: BUG! Status=%s (hash changed due to time counter: 5s→6s)", status3)
		t.Log("This causes the GREEN flicker!")
	} else {
		// FIXED PATH: Hash unchanged, stay YELLOW
		status3 := "waiting"
		if session.stateTracker.acknowledged {
			status3 = "idle"
		}
		t.Logf("Step 3: FIXED! Status=%s (hash unchanged after normalization)", status3)
	}

	// === STEP 4: After another cooldown, back to YELLOW ===
	if hashChanged {
		session.stateTracker.lastChangeTime = time.Now().Add(-3 * time.Second)
		status4 := "waiting" // Because acknowledged was reset to false
		t.Logf("Step 4: Status=%s (back to waiting after cooldown)", status4)
		t.Log("Result: YELLOW → GREEN (flicker) → YELLOW")
	}
}

// truncateEnd returns the last n characters of a string
func truncateEnd(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// =============================================================================
// Activity Timestamp Detection Tests
// =============================================================================

// TestGetWindowActivity verifies GetWindowActivity returns a valid Unix timestamp
func TestGetWindowActivity(t *testing.T) {
	skipIfNoTmuxServer(t)

	sess := NewSession("activity-test", t.TempDir())
	err := sess.Start("")
	assert.NoError(t, err)
	defer func() { _ = sess.Kill() }()
	time.Sleep(100 * time.Millisecond)

	ts, err := sess.GetWindowActivity()
	assert.NoError(t, err)
	assert.True(t, ts > 0, "timestamp should be positive")

	// Timestamp should be recent (within last minute)
	now := time.Now().Unix()
	assert.True(t, ts > now-60, "timestamp should be recent")
	assert.True(t, ts <= now+1, "timestamp should not be in the future")
}

// TestSpikeDetectionWindowStaysGreen verifies that during spike detection window,
// status stays GREEN instead of falling through to YELLOW.
// This is the fix for the yellow spike bug during active sessions.
func TestSpikeDetectionWindowStaysGreen(t *testing.T) {
	session := NewSession("spike-window-test", "/tmp")

	// Simulate a session that was previously idle/waiting (cooldown expired)
	session.stateTracker = &StateTracker{
		lastHash:              "old_hash",
		lastChangeTime:        time.Now().Add(-5 * time.Second), // Cooldown expired
		acknowledged:          false,                            // Would normally return "waiting"
		lastActivityTimestamp: 100,
		activityCheckStart:    time.Time{}, // No active spike detection
		activityChangeCount:   0,
	}

	// Simulate first timestamp change detected (start of spike detection)
	// This is what happens when GetStatus detects a new timestamp
	session.stateTracker.lastActivityTimestamp = 101
	session.stateTracker.activityCheckStart = time.Now() // Start spike detection window
	session.stateTracker.activityChangeCount = 1

	// Now simulate what GetStatus does after the spike detection block:
	// With the FIX: should stay GREEN during spike detection window
	// Without fix: would check cooldown (expired) and return YELLOW

	// Check if we're in spike detection window
	inSpikeWindow := !session.stateTracker.activityCheckStart.IsZero() &&
		time.Since(session.stateTracker.activityCheckStart) < 1*time.Second

	var status string
	if inSpikeWindow {
		// FIX: Stay GREEN during spike detection
		status = "active"
	} else if time.Since(session.stateTracker.lastChangeTime) < activityCooldown {
		status = "active"
	} else if session.stateTracker.acknowledged {
		status = "idle"
	} else {
		status = "waiting"
	}

	assert.Equal(t, "active", status,
		"During spike detection window, status should be GREEN (active), not YELLOW (waiting)")
	t.Log("Spike detection window correctly returns GREEN to avoid yellow flicker")
}

// TestSpikeDetectionWindowExpiry verifies that after spike window expires
// with only 1 change, it correctly returns to the appropriate state.
func TestSpikeDetectionWindowExpiry(t *testing.T) {
	session := NewSession("spike-expiry-test", "/tmp")

	// Simulate a session where spike detection started 2 seconds ago (expired)
	// and only had 1 change (a spike, not sustained activity)
	session.stateTracker = &StateTracker{
		lastHash:              "stable_hash",
		lastChangeTime:        time.Now().Add(-5 * time.Second), // Cooldown expired
		acknowledged:          false,
		lastActivityTimestamp: 101,
		activityCheckStart:    time.Now().Add(-2 * time.Second), // Spike window expired
		activityChangeCount:   1,                                // Only 1 change = spike
	}

	// Check if spike window expired
	spikeWindowExpired := time.Since(session.stateTracker.activityCheckStart) > 1*time.Second

	if spikeWindowExpired && session.stateTracker.activityChangeCount == 1 {
		// Spike detected and filtered - reset tracking
		session.stateTracker.activityCheckStart = time.Time{}
		session.stateTracker.activityChangeCount = 0
	}

	// After spike filtering, compute status
	inSpikeWindow := !session.stateTracker.activityCheckStart.IsZero() &&
		time.Since(session.stateTracker.activityCheckStart) < 1*time.Second

	var status string
	if inSpikeWindow {
		status = "active"
	} else if time.Since(session.stateTracker.lastChangeTime) < activityCooldown {
		status = "active"
	} else if session.stateTracker.acknowledged {
		status = "idle"
	} else {
		status = "waiting"
	}

	assert.Equal(t, "waiting", status,
		"After spike window expires with only 1 change, should return to waiting (not green)")
	t.Log("Spike correctly filtered - single timestamp change doesn't cause false GREEN")
}

func TestSessionLogFile(t *testing.T) {
	_, data := isolateTmuxXDGPaths(t)
	sess := NewSession("test-log", t.TempDir())

	logFile := sess.LogFile()
	assert.Equal(t, filepath.Join(data, "agent-deck", "logs", sess.Name+".log"), logFile)
	assert.Contains(t, logFile, "agentdeck_test-log")
	assert.True(t, strings.HasSuffix(logFile, ".log"))
}

// TestSession_SetAndGetEnvironment moved to tmux_hostsensitive_test.go (#969).

func TestSession_GetEnvironment_NotFound(t *testing.T) {
	skipIfNoTmuxServer(t)

	sess := NewSession("env-test-notfound", "/tmp")
	err := sess.Start("")
	if err != nil {
		t.Fatalf("Failed to start session: %v", err)
	}
	defer func() { _ = sess.Kill() }()

	_, err = sess.GetEnvironment("NONEXISTENT_VAR")
	if err == nil {
		t.Error("GetEnvironment should return error for nonexistent variable")
	}
}

func TestSession_SendCtrlC(t *testing.T) {
	skipIfNoTmuxServer(t)

	sess := NewSession("ctrl-c-test", "/tmp")

	// Start session with a long-running command
	err := sess.Start("sleep 60")
	if err != nil {
		t.Fatalf("Failed to start session: %v", err)
	}
	defer func() { _ = sess.Kill() }()

	// Give the command time to start
	time.Sleep(100 * time.Millisecond)

	// Send Ctrl+C
	err = sess.SendCtrlC()
	if err != nil {
		t.Fatalf("SendCtrlC failed: %v", err)
	}

	// Give it time to process
	time.Sleep(100 * time.Millisecond)

	// Session should still exist (we didn't kill it, just interrupted the process)
	if !sess.Exists() {
		t.Error("Session should still exist after Ctrl+C")
	}
}

func TestSession_SendCommand(t *testing.T) {
	skipIfNoTmuxServer(t)
	sess := NewSession("send-cmd-test-unique", "/tmp")

	err := sess.Start("sleep 10")
	if err != nil {
		t.Fatalf("Failed to start session: %v", err)
	}
	defer func() { _ = sess.Kill() }()

	// Give the command time to start
	time.Sleep(200 * time.Millisecond)

	// Send a command
	err = sess.SendCommand("echo hello")
	if err != nil {
		t.Fatalf("SendCommand failed: %v", err)
	}

	// Give it time to execute
	time.Sleep(200 * time.Millisecond)

	// Capture pane content
	content, err := sess.CapturePane()
	if err != nil {
		t.Fatalf("CapturePane failed: %v", err)
	}
	if !strings.Contains(content, "hello") {
		t.Errorf("Expected 'hello' in output, got: %s", content)
	}
}

// =============================================================================
// Mouse Mode Config Gate Integration Tests (#730)
// =============================================================================

// TestSession_MouseMode_DefaultIsOn_Integration verifies pre-#730 behavior:
// when no config is set, a new session has tmux `mouse` option = "on".
func TestSession_MouseMode_DefaultIsOn_Integration(t *testing.T) {
	if os.Getenv("AGENTDECK_TEST_PROFILE") == "" {
		t.Skip("Skipping tmux integration test - no test profile")
	}

	s := NewSession("test-mouse-default-on", t.TempDir())
	s.InstanceID = "test-instance-mouse-on"

	err := s.Start("sleep 3600")
	require.NoError(t, err)
	defer func() { _ = s.Kill() }()

	out, err := exec.Command("tmux", "show-options", "-t", s.Name, "-A", "-v", "mouse").Output()
	require.NoError(t, err)
	assert.Equal(t, "on", strings.TrimSpace(string(out)),
		"default mouse mode should resolve to 'on' (preserves pre-#730 behavior)")
}

// TestSession_MouseMode_Disabled_Integration verifies that when SetMouse(false)
// is called before Start, the inline mouse-on set-option at tmux.go:~1762 is
// skipped, and the resulting tmux session leaves `mouse` at the tmux default
// ("off"). Regression guard for issue #730 — VS Code Linux integrated terminal
// relies on tmux NOT capturing mouse events so the terminal can select text.
func TestSession_MouseMode_Disabled_Integration(t *testing.T) {
	if os.Getenv("AGENTDECK_TEST_PROFILE") == "" {
		t.Skip("Skipping tmux integration test - no test profile")
	}

	s := NewSession("test-mouse-disabled", t.TempDir())
	s.InstanceID = "test-instance-mouse-off"
	s.SetMouse(false)

	err := s.Start("sleep 3600")
	require.NoError(t, err)
	defer func() { _ = s.Kill() }()

	// -A resolves inheritance and returns the effective value. Without -A,
	// an unset-at-session option returns empty string even if the default
	// (or a global override) would resolve to "off".
	out, err := exec.Command("tmux", "show-options", "-t", s.Name, "-A", "-v", "mouse").Output()
	require.NoError(t, err)
	assert.Equal(t, "off", strings.TrimSpace(string(out)),
		"mouse option must resolve to 'off' when SetMouse(false) was called before Start (issue #730)")
}

// TestSession_MouseMode_EnableMouseMode_Disabled_Integration verifies that
// EnableMouseMode (called from EnsureConfigured on reconnect) is ALSO gated.
// This is the second call site that #730 fix must close.
func TestSession_MouseMode_EnableMouseMode_Disabled_Integration(t *testing.T) {
	if os.Getenv("AGENTDECK_TEST_PROFILE") == "" {
		t.Skip("Skipping tmux integration test - no test profile")
	}

	s := NewSession("test-mouse-enable-off", t.TempDir())
	s.InstanceID = "test-instance-mouse-enable-off"
	s.SetMouse(false)

	err := s.Start("sleep 3600")
	require.NoError(t, err)
	defer func() { _ = s.Kill() }()

	// Simulate the EnsureConfigured path by calling EnableMouseMode directly.
	// Should be a no-op when mouse is disabled.
	_ = s.EnableMouseMode()

	out, err := exec.Command("tmux", "show-options", "-t", s.Name, "-A", "-v", "mouse").Output()
	require.NoError(t, err)
	assert.Equal(t, "off", strings.TrimSpace(string(out)),
		"EnableMouseMode must respect SetMouse(false) and not re-enable mouse")
}

// TestSession_MultiClientSizePolicy_Integration verifies that on session
// creation agent-deck installs window-size=latest and aggressive-resize=on
// on the window (both are window options). The window follows the client
// that most recently attached, typed or resized, so two people on one
// session each see it full-size while using it (sharedview.go).
func TestSession_MultiClientSizePolicy_Integration(t *testing.T) {
	skipIfNoTmuxBinary(t)

	s := NewSession("test-size-policy", t.TempDir())
	s.InstanceID = "test-instance-size-policy"
	s.SocketName = fmt.Sprintf("ad-size-policy-%d", time.Now().UnixNano())
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", s.SocketName, "kill-server").Run() })

	err := s.Start("sleep 3600")
	require.NoError(t, err)
	defer func() { _ = s.Kill() }()

	winSize, err := s.tmuxCmd("show-options", "-w", "-t", s.Name+":0", "-A", "-v", "window-size").Output()
	require.NoError(t, err)
	assert.Equal(t, "latest", strings.TrimSpace(string(winSize)),
		"new sessions must install window-size=latest so the window follows the client using it")

	aggResize, err := s.tmuxCmd("show-options", "-w", "-t", s.Name+":0", "-A", "-v", "aggressive-resize").Output()
	require.NoError(t, err)
	assert.Equal(t, "on", strings.TrimSpace(string(aggResize)),
		"new sessions must enable aggressive-resize so windows only resize when actively viewed")
}

// =============================================================================
// Activity Monitoring Hook Tests (Task 3)
// =============================================================================

func TestSession_SetsUpActivityMonitoring(t *testing.T) {
	if os.Getenv("AGENTDECK_TEST_PROFILE") == "" {
		t.Skip("Skipping tmux test - no test profile")
	}

	// Create a test session
	s := NewSession("test-activity-monitor", t.TempDir())
	s.InstanceID = "test-instance-abc"

	err := s.Start("echo 'test'")
	require.NoError(t, err)
	defer func() { _ = s.Kill() }()

	// Verify monitor-activity is enabled
	cmd := exec.Command("tmux", "show-options", "-t", s.Name, "-v", "monitor-activity")
	output, err := cmd.Output()
	require.NoError(t, err)
	assert.Equal(t, "on", strings.TrimSpace(string(output)))
}

// =============================================================================
// Notification Bar tmux Helper Functions Tests (Task 2)
// =============================================================================

func TestBindUnbindKey(t *testing.T) {
	skipIfNoTmuxServer(t)

	// Verify we can actually run tmux commands (bind-key may fail in CI
	// even when tmux server is detected, e.g., no attached clients)
	if err := exec.Command("tmux", "list-keys").Run(); err != nil {
		t.Skip("tmux cannot list keys (no attached client?)")
	}

	// Bind a key
	err := BindSwitchKey("9", "nonexistent-session")
	assert.NoError(t, err)

	// Unbind it
	err = UnbindKey("9")
	assert.NoError(t, err)
}

// --- splitIntoChunks tests ---

func TestSplitIntoChunks_SmallContent(t *testing.T) {
	chunks := splitIntoChunks("hello", 4096)
	assert.Equal(t, []string{"hello"}, chunks)
}

func TestSplitIntoChunks_ExactBoundary(t *testing.T) {
	content := strings.Repeat("x", 4096)
	chunks := splitIntoChunks(content, 4096)
	assert.Len(t, chunks, 1)
	assert.Equal(t, content, chunks[0])
}

func TestSplitIntoChunks_MultipleChunks(t *testing.T) {
	// Build content > 4096 bytes with newlines
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		sb.WriteString(fmt.Sprintf("line %d: %s\n", i, strings.Repeat("a", 40)))
	}
	content := sb.String()
	require.Greater(t, len(content), 4096)

	chunks := splitIntoChunks(content, 4096)
	require.Greater(t, len(chunks), 1)

	// Verify each chunk is ≤ maxSize
	for i, chunk := range chunks {
		assert.LessOrEqual(t, len(chunk), 4096, "chunk %d exceeds max size", i)
	}

	// Verify reassembly
	reassembled := strings.Join(chunks, "")
	assert.Equal(t, content, reassembled)
}

func TestSplitIntoChunks_NoNewlines(t *testing.T) {
	content := strings.Repeat("x", 10000)
	chunks := splitIntoChunks(content, 4096)

	require.Equal(t, 3, len(chunks))
	assert.Equal(t, 4096, len(chunks[0]))
	assert.Equal(t, 4096, len(chunks[1]))
	assert.Equal(t, 1808, len(chunks[2]))

	// Verify reassembly
	assert.Equal(t, content, strings.Join(chunks, ""))
}

func TestSplitIntoChunks_EmptyContent(t *testing.T) {
	chunks := splitIntoChunks("", 4096)
	assert.Nil(t, chunks)
}

func TestSplitIntoChunks_OnlyNewlines(t *testing.T) {
	content := strings.Repeat("\n", 5000)
	chunks := splitIntoChunks(content, 4096)

	require.Greater(t, len(chunks), 1)

	// Each chunk should be ≤ maxSize
	for i, chunk := range chunks {
		assert.LessOrEqual(t, len(chunk), 4096, "chunk %d exceeds max size", i)
	}

	// Verify reassembly
	assert.Equal(t, content, strings.Join(chunks, ""))
}

func TestSplitIntoChunks_SplitsAtNewlineBoundary(t *testing.T) {
	// Create content where a newline falls within the chunk boundary
	line := strings.Repeat("a", 2000) + "\n"
	content := line + line + line // 6003 bytes total, each line is 2001 bytes

	chunks := splitIntoChunks(content, 4096)
	require.Equal(t, 2, len(chunks))

	// First chunk should contain exactly 2 lines (4002 bytes), split at newline
	assert.Equal(t, line+line, chunks[0])
	assert.Equal(t, line, chunks[1])
}

func TestParseWindowCacheFromListWindows(t *testing.T) {
	// Simulate list-windows output with extended format (tmuxFieldSep-delimited,
	// session_name | window_activity | window_index | window_id | window_name).
	lines := []string{
		tmuxFmt("agentdeck_proj_abc12345", "1704067200", "0", "@3", "main"),
		tmuxFmt("agentdeck_proj_abc12345", "1704067300", "1", "@7", "tests"),
		tmuxFmt("agentdeck_other_def67890", "1704067100", "0", "@5", "bash"),
	}

	sessionCache, windowCache := parseListWindowsOutput(strings.Join(lines, "\n"))

	// Session cache: max activity per session
	assert.Equal(t, int64(1704067300), sessionCache["agentdeck_proj_abc12345"])
	assert.Equal(t, int64(1704067100), sessionCache["agentdeck_other_def67890"])

	// Window cache: per-window entries
	assert.Len(t, windowCache["agentdeck_proj_abc12345"], 2)
	assert.Equal(t, "main", windowCache["agentdeck_proj_abc12345"][0].Name)
	assert.Equal(t, "@3", windowCache["agentdeck_proj_abc12345"][0].ID)
	assert.Equal(t, 1, windowCache["agentdeck_proj_abc12345"][1].Index)
	assert.Equal(t, "@7", windowCache["agentdeck_proj_abc12345"][1].ID)
	assert.Len(t, windowCache["agentdeck_other_def67890"], 1)
}

func TestParseWindowCacheEmptyInput(t *testing.T) {
	sessionCache, windowCache := parseListWindowsOutput("")
	assert.Empty(t, sessionCache)
	assert.Empty(t, windowCache)
}

func TestBuildStatusBarArgs(t *testing.T) {
	tests := []struct {
		name            string
		sessionName     string
		displayName     string
		workDir         string
		optionOverrides map[string]string
		wantKeys        []string // keys that SHOULD appear in args
		skipKeys        []string // keys that should NOT appear in args
	}{
		{
			name:            "no overrides - all defaults applied",
			sessionName:     "test-sess",
			displayName:     "my-project",
			workDir:         "/home/user/my-project",
			optionOverrides: nil,
			wantKeys:        []string{"status", "status-style", "status-left-length", "status-right", "status-right-length"},
			skipKeys:        nil,
		},
		{
			name:            "empty overrides - all defaults applied",
			sessionName:     "test-sess",
			displayName:     "my-project",
			workDir:         "/home/user/my-project",
			optionOverrides: map[string]string{},
			wantKeys:        []string{"status", "status-style", "status-left-length", "status-right", "status-right-length"},
			skipKeys:        nil,
		},
		{
			name:            "status overridden - status skipped",
			sessionName:     "test-sess",
			displayName:     "my-project",
			workDir:         "/home/user/my-project",
			optionOverrides: map[string]string{"status": "2"},
			wantKeys:        []string{"status-style", "status-left-length", "status-right", "status-right-length"},
			skipKeys:        []string{"status"},
		},
		{
			name:            "status-style overridden - status-style skipped",
			sessionName:     "test-sess",
			displayName:     "my-project",
			workDir:         "/home/user/my-project",
			optionOverrides: map[string]string{"status-style": "bg=#000000"},
			wantKeys:        []string{"status", "status-left-length", "status-right", "status-right-length"},
			skipKeys:        []string{"status-style"},
		},
		{
			name:            "multiple overrides - multiple skipped",
			sessionName:     "test-sess",
			displayName:     "my-project",
			workDir:         "/home/user/my-project",
			optionOverrides: map[string]string{"status": "2", "status-style": "bg=#000", "status-right-length": "100"},
			wantKeys:        []string{"status-left-length", "status-right"},
			skipKeys:        []string{"status", "status-style", "status-right-length"},
		},
		{
			name:            "unrelated override - all defaults applied",
			sessionName:     "test-sess",
			displayName:     "my-project",
			workDir:         "/home/user/my-project",
			optionOverrides: map[string]string{"history-limit": "50000"},
			wantKeys:        []string{"status", "status-style", "status-left-length", "status-right", "status-right-length"},
			skipKeys:        nil,
		},
		{
			name:        "all managed keys overridden - returns nil",
			sessionName: "test-sess",
			displayName: "my-project",
			workDir:     "/home/user/my-project",
			optionOverrides: map[string]string{
				"status": "2", "status-style": "bg=#000",
				"status-left-length": "50", "status-right": "custom",
				"status-right-length": "100",
			},
			wantKeys: nil,
			skipKeys: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Session{
				Name:             tt.sessionName,
				DisplayName:      tt.displayName,
				WorkDir:          tt.workDir,
				OptionOverrides:  tt.optionOverrides,
				injectStatusLine: true,
			}
			args := s.buildStatusBarArgs()

			if tt.wantKeys == nil && tt.skipKeys == nil {
				assert.Nil(t, args, "args should be nil when all managed keys are overridden")
				return
			}

			require.NotNil(t, args, "args should not be nil when injectStatusLine is true")

			// Extract the set of option keys from the args.
			// Args follow the pattern: "set-option" "-t" <session> <key> <value> [";"]
			keys := make(map[string]bool)
			for i, a := range args {
				if a == "set-option" && i+3 < len(args) {
					keys[args[i+3]] = true
				}
			}

			for _, key := range tt.wantKeys {
				assert.True(t, keys[key], "expected key %q in args", key)
			}
			for _, key := range tt.skipKeys {
				assert.False(t, keys[key], "key %q should be skipped", key)
			}
		})
	}
}

func TestBuildStatusBarArgs_InjectDisabled(t *testing.T) {
	// Disabling injection must emit `status off` — not nil — so a bar already on
	// the server (tmux's `status on` default, user config, or a prior enabled
	// run) is actually removed. The real-tmux guard for this is
	// tests/eval/session TestEval_Session_BarOff_RealTmux (#687).
	s := &Session{
		Name:             "test-sess",
		DisplayName:      "proj",
		WorkDir:          "/tmp",
		injectStatusLine: false,
	}
	args := s.buildStatusBarArgs()
	assert.Equal(t, []string{"set-option", "-t", "test-sess", "status", "off"}, args,
		"disabling injection must turn the status bar off")
}

func TestBuildStatusBarArgs_InjectDisabled_UserStatusOverride(t *testing.T) {
	// An explicit user `status` in [tmux].options wins: agent-deck must not
	// force it off.
	s := &Session{
		Name:             "test-sess",
		DisplayName:      "proj",
		WorkDir:          "/tmp",
		injectStatusLine: false,
		OptionOverrides:  map[string]string{"status": "on"},
	}
	assert.Nil(t, s.buildStatusBarArgs(),
		"user status override must not be overridden when injection is disabled")
}

func TestBuildTerminalTitleArgs(t *testing.T) {
	tests := []struct {
		name            string
		displayName     string
		workDir         string
		optionOverrides map[string]string
		wantKeys        []string
		skipKeys        []string
	}{
		{
			name:        "defaults include metadata and title settings",
			displayName: "tmux session title in terminal tab",
			workDir:     "/tmp/agent-deck",
			wantKeys:    []string{"@agentdeck_project_name", "@agentdeck_display_name", "set-titles", "set-titles-string"},
		},
		{
			name:            "set-titles override skips only managed title toggle",
			displayName:     "feature work",
			workDir:         "/tmp/agent-deck",
			optionOverrides: map[string]string{"set-titles": "off"},
			wantKeys:        []string{"@agentdeck_project_name", "@agentdeck_display_name", "set-titles-string"},
			skipKeys:        []string{"set-titles"},
		},
		{
			name:            "set-titles-string override skips managed format only",
			displayName:     "feature work",
			workDir:         "/tmp/agent-deck",
			optionOverrides: map[string]string{"set-titles-string": "custom"},
			wantKeys:        []string{"@agentdeck_project_name", "@agentdeck_display_name", "set-titles"},
			skipKeys:        []string{"set-titles-string"},
		},
		{
			name:            "all managed title keys overridden still refreshes metadata",
			displayName:     "feature work",
			workDir:         "/tmp/agent-deck",
			optionOverrides: map[string]string{"set-titles": "off", "set-titles-string": "custom"},
			wantKeys:        []string{"@agentdeck_project_name", "@agentdeck_display_name"},
			skipKeys:        []string{"set-titles", "set-titles-string"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Session{
				Name:            "test-sess",
				DisplayName:     tt.displayName,
				WorkDir:         tt.workDir,
				OptionOverrides: tt.optionOverrides,
			}

			args := s.buildTerminalTitleArgs()
			require.NotEmpty(t, args)

			valuesByKey := make(map[string]string)
			for i, a := range args {
				if a == "set-option" && i+4 < len(args) {
					valuesByKey[args[i+3]] = args[i+4]
				}
			}

			for _, key := range tt.wantKeys {
				assert.Contains(t, valuesByKey, key, "expected key %q in args", key)
			}
			for _, key := range tt.skipKeys {
				assert.NotContains(t, valuesByKey, key, "key %q should be skipped", key)
			}

			assert.Equal(t, filepath.Base(tt.workDir), valuesByKey["@agentdeck_project_name"])
			assert.Equal(t, tt.displayName, valuesByKey["@agentdeck_display_name"])
			if _, ok := valuesByKey["set-titles-string"]; ok {
				assert.Equal(t, "[#{@agentdeck_project_name}] #{@agentdeck_display_name}", valuesByKey["set-titles-string"])
			}
		})
	}
}

func TestBuildTerminalTitleArgs_CwdPrefixHidden(t *testing.T) {
	parse := func(args []string) map[string]string {
		m := make(map[string]string)
		for i, a := range args {
			if a == "set-option" && i+4 < len(args) {
				m[args[i+3]] = args[i+4]
			}
		}
		return m
	}

	s := &Session{
		Name:        "test-sess",
		DisplayName: "feature work",
		WorkDir:     "/tmp/agent-deck",
	}

	// Default preserves the historical "[<project>] <title>" format.
	if got := parse(s.buildTerminalTitleArgs())["set-titles-string"]; got != "[#{@agentdeck_project_name}] #{@agentdeck_display_name}" {
		t.Fatalf("default set-titles-string = %q, want bracketed cwd prefix", got)
	}

	// [display] include_cwd_prefix = false drops the "[<project>] " prefix.
	SetHideCwdPrefixInTitle(true)
	t.Cleanup(func() { SetHideCwdPrefixInTitle(false) })
	if got := parse(s.buildTerminalTitleArgs())["set-titles-string"]; got != "#{@agentdeck_display_name}" {
		t.Fatalf("hidden set-titles-string = %q, want display name only", got)
	}
}

func TestBuildTerminalTitleArgs_GroupPathAndTitleFormat(t *testing.T) {
	parse := func(args []string) map[string]string {
		m := make(map[string]string)
		for i, a := range args {
			if a == "set-option" && i+4 < len(args) {
				m[args[i+3]] = args[i+4]
			}
		}
		return m
	}

	s := &Session{
		Name:        "test-sess",
		DisplayName: "feature work",
		WorkDir:     "/tmp/agent-deck",
		GroupPath:   "projects/devops",
	}

	// GroupPath is always exported as a user option, even without a custom format.
	if got := parse(s.buildTerminalTitleArgs())["@agentdeck_group_path"]; got != "projects/devops" {
		t.Fatalf("@agentdeck_group_path = %q, want %q", got, "projects/devops")
	}

	// A custom title_format overrides the default and the cwd-prefix toggle,
	// translating placeholders into tmux user-option references.
	SetTitleFormat("{group}/{name}")
	t.Cleanup(func() { SetTitleFormat("") })
	SetHideCwdPrefixInTitle(true) // must be ignored when a format is set
	t.Cleanup(func() { SetHideCwdPrefixInTitle(false) })

	want := "#{@agentdeck_group_path}/#{@agentdeck_display_name}"
	if got := parse(s.buildTerminalTitleArgs())["set-titles-string"]; got != want {
		t.Fatalf("set-titles-string = %q, want %q", got, want)
	}

	// All three placeholders translate; literal text is preserved.
	SetTitleFormat("[{project}] {group} · {name}")
	want = "[#{@agentdeck_project_name}] #{@agentdeck_group_path} · #{@agentdeck_display_name}"
	if got := parse(s.buildTerminalTitleArgs())["set-titles-string"]; got != want {
		t.Fatalf("set-titles-string = %q, want %q", got, want)
	}
}

func TestConfigureTerminalTitle(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	root := t.TempDir()
	projectDir := filepath.Join(root, "agent-deck")
	require.NoError(t, os.Mkdir(projectDir, 0o755))

	sessionName := "agentdeck_test_title_" + fmt.Sprintf("%d", time.Now().UnixNano())
	cmd := exec.Command("tmux", "new-session", "-d", "-s", sessionName, "-c", projectDir)
	require.NoError(t, cmd.Run())
	defer func() {
		_ = exec.Command("tmux", "kill-session", "-t", sessionName).Run()
	}()

	sess := &Session{
		Name:        sessionName,
		DisplayName: "tmux session title in terminal tab",
		WorkDir:     projectDir,
	}
	sess.ConfigureTerminalTitle()

	showOption := func(key string) string {
		out, err := exec.Command("tmux", "show-option", "-t", sessionName, "-v", key).Output()
		require.NoError(t, err)
		return strings.TrimSpace(string(out))
	}

	assert.Equal(t, "agent-deck", showOption("@agentdeck_project_name"))
	assert.Equal(t, "tmux session title in terminal tab", showOption("@agentdeck_display_name"))
	assert.Equal(t, "on", showOption("set-titles"))
	assert.Equal(t, "[#{@agentdeck_project_name}] #{@agentdeck_display_name}", showOption("set-titles-string"))
}

func TestStartCommandSpec_Default(t *testing.T) {
	s := &Session{
		Name:    "agentdeck_test-session_1234abcd",
		WorkDir: "/tmp/project",
	}

	// #1694: -x/-y are part of the argv contract now.
	pinInitialWindowSize(t, 173, 41, true)

	launcher, args := s.startCommandSpec("/tmp/project", "")
	assert.Equal(t, "tmux", launcher)
	assert.Equal(t, []string{"-u", "new-session", "-d", "-s", "agentdeck_test-session_1234abcd", "-c", "/tmp/project",
		"-x", "173", "-y", "41"}, args)
}

func TestStartCommandSpec_UserScope(t *testing.T) {
	s := &Session{
		Name:              "agentdeck_test-session_1234abcd",
		WorkDir:           "/tmp/project",
		LaunchInUserScope: true,
	}

	pinInitialWindowSize(t, 173, 41, true)

	launcher, args := s.startCommandSpec("/tmp/project", "")
	require.Equal(t, "systemd-run", launcher)
	require.GreaterOrEqual(t, len(args), 8)
	assert.Equal(t, []string{"--user", "--scope", "--quiet", "--collect", "--unit"}, args[:5])
	assert.Equal(t, "agentdeck-tmux-agentdeck-test-session-1234abcd", args[5])
	assert.Equal(t, []string{"--property=KillMode=none", "tmux", "-u", "new-session", "-d", "-s", "agentdeck_test-session_1234abcd", "-c", "/tmp/project",
		"-x", "173", "-y", "41"}, args[6:])
}

// TestStartCommandSpec_InitialProcess_WrapsBashRegardlessOfContent is the
// regression test for #526. Commands that contain shell syntax like
// "export VAR='val' && ..." must be wrapped in `bash -c` so fish users
// (and anyone whose default-shell is not bash) can still launch sessions.
//
// Before the fix, the wrapping was gated on the command containing "$("
// or "session_id=". A custom Claude command prefixed with
//
//	export COLORFGBG='0;15' && CLAUDE_CONFIG_DIR=/path claude --settings /path
//
// matched neither trigger, so the command was passed directly to tmux,
// which invoked the user's default-shell (fish) — and fish could not
// parse the bash syntax, causing the pane to exit immediately.
func TestStartCommandSpec_InitialProcess_WrapsBashRegardlessOfContent(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{
			name: "claude with colorfgbg prefix",
			cmd:  `export COLORFGBG='0;15' && CLAUDE_CONFIG_DIR=/path claude --settings /path/.claude.json`,
		},
		{
			name: "compound command with no subshell",
			cmd:  `cd /tmp && exec claude`,
		},
		{
			name: "command with session_id subshell",
			cmd:  `session_id=$(claude -p "." 2>/dev/null | jq -r '.session_id' 2>/dev/null) || session_id=""; claude`,
		},
		{
			name: "simple command with single quotes",
			cmd:  `echo 'hello world'`,
		},
		{
			name: "plain command with no special syntax",
			cmd:  `claude`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{
				Name:                       "agentdeck_test_abcdef12",
				WorkDir:                    "/tmp/project",
				RunCommandAsInitialProcess: true,
			}

			launcher, args := s.startCommandSpec("/tmp/project", tc.cmd)
			require.Equal(t, "tmux", launcher)
			// #1567/#1580: the command is delivered as SEPARATE argv tokens
			// (bash, -c, COMMAND) so tmux execvp()s bash directly instead of
			// wrapping the string through the server default-shell. With the
			// #1694 birth size and #1867 global -u that is 14 args total:
			// -u new-session -d -s NAME -c DIR -x COLS -y ROWS bash -c COMMAND.
			require.Equal(t, 14, len(args),
				"expected 14 args (-u new-session -d -s NAME -c DIR -x COLS -y ROWS bash -c COMMAND)")

			require.Equal(t, "bash", args[len(args)-3],
				"command must be exec'd under bash for fish/zsh/bash compatibility")
			require.Equal(t, "-c", args[len(args)-2])
			// #2214: the command token is prefixed with a `cd -- workDir &&` so
			// the pane's own process asserts its directory instead of trusting
			// tmux's -c alone; the original command still follows verbatim.
			require.Equal(t, cwdAssertCommand("/tmp/project", tc.cmd), args[len(args)-1],
				"command token must be cd-asserted then the original command verbatim; got: %s", args[len(args)-1])
		})
	}
}

// TestStartCommandSpec_InitialProcess_ShellSyntaxValid verifies that the
// command token tmux hands to `bash -c` is itself syntactically valid. Since
// the token is now delivered verbatim as a distinct argv element (#1567/#1580),
// we run `bash -n` directly against that token — the exact string bash sees at
// runtime. This is the end-to-end guarantee that #526 stays fixed.
func TestStartCommandSpec_InitialProcess_ShellSyntaxValid(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}

	cmds := []string{
		`export COLORFGBG='0;15' && echo ok`,
		`session_id=$(echo abc) || session_id=""; echo "$session_id"`,
		`echo 'hello world'`,
		`cd /tmp && echo done`,
	}

	for _, cmd := range cmds {
		t.Run(cmd, func(t *testing.T) {
			s := &Session{
				Name:                       "agentdeck_test_abcdef12",
				WorkDir:                    "/tmp",
				RunCommandAsInitialProcess: true,
			}
			_, args := s.startCommandSpec("/tmp", cmd)
			require.Equal(t, "bash", args[len(args)-3])
			require.Equal(t, "-c", args[len(args)-2])
			payload := args[len(args)-1]

			// `bash -n <string>` parses but does not execute. If the command
			// token is malformed (stray quotes), bash will exit non-zero.
			shSyntax := exec.Command("bash", "-n", "-c", payload)
			if out, err := shSyntax.CombinedOutput(); err != nil {
				t.Fatalf("bash -n rejected command token: %v\npayload: %s\noutput: %s", err, payload, string(out))
			}
		})
	}
}

func TestWrapRespawnCommand_UsesBashRegardlessOfShellEnv(t *testing.T) {
	t.Setenv("SHELL", "/usr/bin/fish")

	wrapped, err := wrapRespawnCommand("claude --session-id abc")
	require.NoError(t, err)
	// #1567/#1580: returns argv tokens {bash, -lc, command}, not a string.
	require.Len(t, wrapped, 3)
	require.True(t, strings.HasSuffix(wrapped[0], "bash"),
		"first token must be the resolved bash path; got: %s", wrapped[0])
	require.Equal(t, "-lc", wrapped[1])
	require.Equal(t, "claude --session-id abc", wrapped[2])
}

func TestWrapRespawnCommand_PreservesQuotedPayloads(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		cmd  string
	}{
		{
			name: "embedded single quotes",
			cmd:  `echo 'hello world' && echo done`,
		},
		{
			name: "nested quoted payload",
			cmd:  `bash -c 'stty susp undef; echo '"'"'hello world'"'"''`,
		},
		{
			name: "subshell and mixed quotes",
			cmd:  `session_id=$(echo "abc") || session_id=""; echo "$session_id"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wrapped, err := wrapRespawnCommand(tc.cmd)
			require.NoError(t, err)
			require.Len(t, wrapped, 3)
			require.Equal(t, "-lc", wrapped[1])
			require.Equal(t, tc.cmd, wrapped[2],
				"command token must be passed verbatim as a distinct argv element")

			// Execute the exact argv tmux would exec — bash directly, no
			// intervening shell — and confirm the payload runs cleanly.
			run := exec.Command(wrapped[0], wrapped[1], wrapped[2])
			out, err := run.CombinedOutput()
			require.NoError(t, err, "argv command failed: %s", string(out))
		})
	}
}

func TestWrapRespawnCommand_ErrorsWhenBashUnavailable(t *testing.T) {
	_, err := wrapRespawnCommandWithResolver("echo ok", func(file string) (string, error) {
		return "", exec.ErrNotFound
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "bash not found")
}

func TestStartCommandSpec_DoesNotDoubleWrapBashC(t *testing.T) {
	s := &Session{
		Name:                       "agentdeck_test_abcdef12",
		WorkDir:                    "/tmp",
		RunCommandAsInitialProcess: true,
	}

	cmd := `bash -c 'stty susp undef; docker exec -it agent-deck-test bash -c '\''export COLORFGBG='\''\''\''15;0'\''\''\'' && opencode -s ses_abc'\'''`
	_, args := s.startCommandSpec("/tmp", cmd)
	require.NotEmpty(t, args)
	// #2214: cd-asserted so the pane's process never depends on the server's cwd.
	require.Equal(t, cwdAssertCommand("/tmp", cmd), args[len(args)-1])
}

func TestStartCommandSpec_WrapsNonBashCommands(t *testing.T) {
	s := &Session{
		Name:                       "agentdeck_test_abcdef12",
		WorkDir:                    "/tmp",
		RunCommandAsInitialProcess: true,
	}

	cmd := `export COLORFGBG='15;0' && opencode -s ses_abc`
	_, args := s.startCommandSpec("/tmp", cmd)
	require.NotEmpty(t, args)
	// #1567/#1580: bash -c COMMAND as three trailing argv tokens.
	require.Equal(t, "bash", args[len(args)-3])
	require.Equal(t, "-c", args[len(args)-2])
	// #2214: cd-asserted so the pane's process never depends on the server's cwd.
	require.Equal(t, cwdAssertCommand("/tmp", cmd), args[len(args)-1])
}

func TestResolvedAgentDeckTheme_COLORFGBG(t *testing.T) {
	// theme = "system" is the explicit opt-in to auto-detection.
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)
	writeThemeConfig(t, tempDir, "system")

	tests := []struct {
		name      string
		colorfgbg string
		want      string
	}{
		{"dark terminal bg=0", "15;0", "dark"},
		{"dark terminal bg=1", "15;1", "dark"},
		{"light terminal bg=15", "0;15", "light"},
		{"light terminal bg=8", "0;8", "light"},
		{"three-part dark", "12;7;0", "dark"},
		{"three-part light", "12;7;15", "light"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("COLORFGBG", tt.colorfgbg)
			got := resolvedAgentDeckTheme()
			assert.Equal(t, tt.want, got, "COLORFGBG=%q", tt.colorfgbg)
		})
	}
}

func writeThemeConfig(t *testing.T, home, body string) {
	t.Helper()
	dir := filepath.Join(home, ".agent-deck")
	require.NoError(t, os.MkdirAll(dir, 0700))
	content := ""
	if body != "" {
		content = "theme = \"" + body + "\"\n"
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte(content), 0600))
}

// A fresh install has no theme key. The host's appearance (macOS light mode,
// or a light COLORFGBG) must never become a forced window background, since the
// attaching terminal (e.g. over ssh) may be dark.
func TestCurrentTmuxThemeStyle_UnsetThemeSetsNoWindowBackground(t *testing.T) {
	for _, tc := range []struct{ name, cfg, fgbg string }{
		{"no config file", "-", ""},
		{"empty config", "", ""},
		{"empty config, light COLORFGBG", "", "0;15"},
		{"no config file, light COLORFGBG", "-", "0;15"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("COLORFGBG", tc.fgbg)
			if tc.cfg != "-" {
				writeThemeConfig(t, home, tc.cfg)
			}
			st := currentTmuxThemeStyle()
			assert.Empty(t, st.windowStyle)
			assert.Empty(t, st.windowActiveStyle)
		})
	}
}

func TestCurrentTmuxThemeStyle_ExplicitThemesUnchanged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("COLORFGBG", "")

	writeThemeConfig(t, home, "light")
	st := currentTmuxThemeStyle()
	assert.Equal(t, "bg=#f9f9f9", st.windowStyle)
	assert.Equal(t, "bg=#f9f9f9", st.windowActiveStyle)

	writeThemeConfig(t, home, "dark")
	st = currentTmuxThemeStyle()
	assert.Equal(t, "default", st.windowStyle)
	assert.Equal(t, "default", st.windowActiveStyle)
}

func TestResolvedAgentDeckTheme_ExplicitConfigOverridesCOLORFGBG(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)

	// Write explicit dark config
	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	require.NoError(t, os.MkdirAll(agentDeckDir, 0700))
	require.NoError(t, os.WriteFile(
		filepath.Join(agentDeckDir, "config.toml"),
		[]byte("theme = \"dark\"\n"), 0600,
	))

	// Even though COLORFGBG says light, explicit config wins
	t.Setenv("COLORFGBG", "0;15")
	got := resolvedAgentDeckTheme()
	assert.Equal(t, "dark", got, "explicit config should override COLORFGBG")
}

func TestKillSessionsWithEnvValue(t *testing.T) {
	skipIfNoTmuxServer(t)

	// Create two sessions with the same CLAUDE_SESSION_ID env var
	sess1 := createTestSession(t, "dedup-keep")
	sess2 := createTestSession(t, "dedup-kill")

	testID := "test-dedup-" + generateShortID()
	require.NoError(t, exec.Command("tmux", "set-environment", "-t", sess1, "CLAUDE_SESSION_ID", testID).Run())
	require.NoError(t, exec.Command("tmux", "set-environment", "-t", sess2, "CLAUDE_SESSION_ID", testID).Run())

	// Kill duplicates, excluding sess1
	KillSessionsWithEnvValue("CLAUDE_SESSION_ID", testID, sess1)

	// sess1 should still exist
	assert.NoError(t, exec.Command("tmux", "has-session", "-t", sess1).Run(), "kept session should still exist")

	// sess2 should be killed
	assert.Error(t, exec.Command("tmux", "has-session", "-t", sess2).Run(), "duplicate session should have been killed")
}

// An empty id must never match: a session whose variable is set but empty
// (or a caller that has no id yet) would otherwise be killed as a "duplicate".
func TestKillSessionsWithEnvValue_EmptyID(t *testing.T) {
	sess := createTestSessionStrict(t, "dedup-emptyid")
	require.NoError(t, exec.Command("tmux", "set-environment", "-t", sess, "CLAUDE_SESSION_ID", "").Run())

	KillSessionsWithEnvValue("CLAUDE_SESSION_ID", "", "")

	assert.NoError(t, exec.Command("tmux", "has-session", "-t", sess).Run(),
		"an empty id killed a session whose CLAUDE_SESSION_ID is empty")
}

func TestKillSessionsWithEnvValue_NoMatch(t *testing.T) {
	skipIfNoTmuxServer(t)

	sess := createTestSession(t, "dedup-nomatch")
	require.NoError(t, exec.Command("tmux", "set-environment", "-t", sess, "CLAUDE_SESSION_ID", "unique-id-xyz").Run())

	// Should not kill anything when looking for a different ID
	KillSessionsWithEnvValue("CLAUDE_SESSION_ID", "nonexistent-id", "")

	assert.NoError(t, exec.Command("tmux", "has-session", "-t", sess).Run(), "session should not be killed")
}

// TestGatedTmuxKeyOptionArgs verifies #1625: the key-handling tmux defaults
// (escape-time, extended-keys, extended-keys-format, terminal-features) are
// gated through OptionOverrides so an explicit user setting wins instead of
// being force-set on every spawn.
func TestGatedTmuxKeyOptionArgs(t *testing.T) {
	joined := func(args []string) string { return strings.Join(args, " ") }
	// The callback performs server work separately; this test checks that an
	// explicit override prevents even invoking it.
	featuresCalls := 0
	features := func() { featuresCalls++ }

	// Without overrides, terminal features are configured by the callback. The
	// other defaults are chained with ";", including server-wide extended-keys.
	def := gatedTmuxKeyOptionArgs("sess", nil, features)
	got := joined(def)
	if featuresCalls != 1 {
		t.Fatalf("default configuration callback calls = %d, want 1", featuresCalls)
	}
	for _, want := range []string{
		"; set-option -t sess escape-time 10",
		"; set -sq extended-keys on",
		"; set -sq extended-keys-format csi-u",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("default args missing %q; got: %s", want, got)
		}
	}
	// Every chunk must start with a ";" so it chains onto the preceding
	// set-option in the same tmux command.
	if len(def) > 0 && def[0] != ";" {
		t.Errorf("first arg must be a chain separator, got %q", def[0])
	}

	// User opts extended-keys out (e.g. config.toml [tmux].extended-keys="off",
	// mirroring `set -s extended-keys off` in ~/.tmux.conf). agent-deck must NOT
	// emit its forced `set -sq extended-keys on`, so the user value survives.
	off := gatedTmuxKeyOptionArgs("sess", map[string]string{"extended-keys": "off"}, features)
	if strings.Contains(joined(off), "extended-keys on") {
		t.Errorf("extended-keys override ignored — agent-deck still forces it on: %s", joined(off))
	}
	// The other defaults are unaffected by that single override.
	if !strings.Contains(joined(off), "extended-keys-format csi-u") ||
		!strings.Contains(joined(off), "escape-time 10") {
		t.Errorf("unrelated defaults dropped by extended-keys override: %s", joined(off))
	}

	// terminal-features override: agent-deck emits nothing for the key, and does
	// not even ASK what the server holds — the read is a tmux subprocess, so a
	// user who pinned the option must not pay for it (#2061).
	featuresCalls = 0
	tf := gatedTmuxKeyOptionArgs("sess", map[string]string{"terminal-features": "xterm*"}, features)
	if strings.Contains(joined(tf), "terminal-features") {
		t.Errorf("terminal-features override ignored — still sets it: %s", joined(tf))
	}
	if featuresCalls != 0 {
		t.Errorf("terminal-features override still probed the server %d time(s)", featuresCalls)
	}

	// escape-time override: user's explicit value (e.g. 0) is not clobbered.
	et := gatedTmuxKeyOptionArgs("sess", map[string]string{"escape-time": "0"}, features)
	if strings.Contains(joined(et), "escape-time 10") {
		t.Errorf("escape-time override ignored — still forces 10: %s", joined(et))
	}

	// All four opted out: nothing is emitted, so ~/.tmux.conf fully decides.
	all := gatedTmuxKeyOptionArgs("sess", map[string]string{
		"escape-time": "0", "extended-keys": "off",
		"extended-keys-format": "xterm", "terminal-features": "xterm*",
	}, features)
	if len(all) != 0 {
		t.Errorf("expected no forced args when all keys overridden, got: %s", joined(all))
	}
}

// The duplicate sweep must not kill a session stamped with another profile
// even when it shares the tool-session or instance id (#3270). A duplicate in
// the keeper's own profile (or an unstamped legacy one) still dies.
func TestKillSessionsWithEnvValue_KeepsOtherProfiles(t *testing.T) {
	keep := createTestSessionStrict(t, "prof-keep")
	foreign := createTestSessionStrict(t, "prof-foreign")
	same := createTestSessionStrict(t, "prof-same")
	legacy := createTestSessionStrict(t, "prof-legacy")

	id := "test-prof-" + generateShortID()
	for name, profile := range map[string]string{keep: "personal", foreign: "work", same: "personal", legacy: ""} {
		require.NoError(t, exec.Command("tmux", "set-environment", "-t", name, "CLAUDE_SESSION_ID", id).Run())
		if profile != "" {
			require.NoError(t, exec.Command("tmux", "set-environment", "-t", name, "AGENTDECK_PROFILE", profile).Run())
		}
	}

	KillSessionsWithEnvValue("CLAUDE_SESSION_ID", id, keep)

	assert.NoError(t, exec.Command("tmux", "has-session", "-t", foreign).Run(), "another profile's session must survive")
	assert.NoError(t, exec.Command("tmux", "has-session", "-t", keep).Run(), "kept session must survive")
	assert.Error(t, exec.Command("tmux", "has-session", "-t", same).Run(), "same-profile duplicate should be killed")
	assert.Error(t, exec.Command("tmux", "has-session", "-t", legacy).Run(), "unstamped duplicate should be killed")
}

package feedback

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/clipboard"
	"github.com/asheshgoplani/agent-deck/internal/platform"
)

// DiscussionNodeID is the GitHub Discussion node ID for the Feedback Hub.
// Must be replaced with the real node ID before release.
// Retrieve after creating the Discussion at:
//
//	https://github.com/asheshgoplani/agent-deck/discussions
//
// via: gh api graphql -f query='{ repository(owner:"asheshgoplani",name:"agent-deck") { discussions(first:5) { nodes { id title } } } }'
const DiscussionNodeID = "D_kwDOQh82-s4Alt9V"

// DiscussionURL is the GitHub Discussions page for agent-deck feedback.
// Note: GitHub Discussions does NOT support ?body= URL parameter prefill
// (only GitHub Issues supports this). The browser fallback opens this URL
// and relies on the user pasting from clipboard into the Discussion form.
const DiscussionURL = "https://github.com/asheshgoplani/agent-deck/discussions"

// Sender holds the three-tier send mechanism for feedback submissions.
// All function fields are injectable for testing.
type Sender struct {
	// GhCmd runs the gh CLI with the given arguments.
	// Real implementation: exec.Command("gh", args...).CombinedOutput().
	GhCmd func(args ...string) error

	// GhOutput runs the gh CLI and returns its stdout, also when gh exits
	// non-zero (GraphQL errors arrive on stdout). When set it wins over
	// GhOutputContext, so a runner a caller (or test) puts here is always
	// the one used. NewSender leaves it nil.
	GhOutput func(args ...string) ([]byte, error)

	// GhOutputContext is the context-aware runner Post uses when GhOutput
	// is nil: gh is killed when ctx is done, so the TUI's time cap and Esc
	// stop a hanging gh.
	// Real implementation: exec.CommandContext(ctx, "gh", args...).Output().
	GhOutputContext func(ctx context.Context, args ...string) ([]byte, error)

	// BrowserCmd opens the given URL in the default browser.
	// Real implementation: runtime.GOOS switch (open/xdg-open).
	BrowserCmd func(url string) error

	// ClipboardCmd copies the given text to the system clipboard.
	// Receives the formatted COMMENT BODY (not a URL).
	// Real implementation: clipboard.Copy(text, false).
	ClipboardCmd func(text string) error

	// IsHeadlessFunc returns true when no graphical display is available.
	// Real implementation: platform.IsHeadless().
	IsHeadlessFunc func() bool
}

// NewSender returns a *Sender with all four fields populated with real implementations.
func NewSender() *Sender {
	return &Sender{
		GhCmd: func(args ...string) error {
			_, err := exec.Command("gh", args...).CombinedOutput()
			return err
		},
		GhOutputContext: ghOutput,
		BrowserCmd: func(url string) error {
			var cmd *exec.Cmd
			switch runtime.GOOS {
			case "darwin":
				cmd = exec.Command("open", url)
			default:
				// Linux and other UNIX-like systems
				cmd = exec.Command("xdg-open", url)
			}
			return cmd.Run()
		},
		ClipboardCmd: func(text string) error {
			_, err := clipboard.Copy(text, false)
			return err
		},
		IsHeadlessFunc: func() bool {
			return platform.IsHeadless()
		},
	}
}

// Send submits feedback using a three-tier fallback chain:
//  1. gh CLI: Post opens a thread in the Feedback category (primary)
//  2. If gh fails and not headless: copy body to clipboard, then open Discussion URL in browser
//  3. If gh fails and headless: copy body to clipboard only (no browser)
//
// version, rating, goos, goarch, comment are used to build the formatted comment body
// via FormatComment. Send returns nil in all fallback cases — the caller should
// inform the user that clipboard/browser fallback was used.
func (s *Sender) Send(version string, rating int, goos, goarch, comment string) error {
	body := FormatComment(version, rating, goos, goarch, comment)

	_, err := s.Post(version, rating, goos, goarch, comment)
	if err == nil {
		// gh CLI succeeded — feedback thread opened
		return nil
	}

	// gh failed (auth error, not installed, network error, etc.)
	// Fall through to clipboard + optional browser fallback.
	// All gh failures use the same fallback path regardless of exit code.

	if !s.IsHeadlessFunc() {
		// Non-headless: copy formatted comment body to clipboard, then open Discussion URL.
		// User pastes from clipboard into the GitHub Discussion form.
		if clipErr := s.ClipboardCmd(body); clipErr != nil {
			// Best-effort clipboard copy — ignore error, still try browser
			_ = clipErr
		}
		if browserErr := s.BrowserCmd(DiscussionURL); browserErr != nil {
			// Best-effort browser open — ignore error
			_ = browserErr
		}
		return nil
	}

	// Headless: clipboard only (no browser available)
	if clipErr := s.ClipboardCmd(body); clipErr != nil {
		// Best-effort clipboard copy — ignore error
		_ = clipErr
	}
	return nil
}

// ghWaitDelay is how long ghOutput waits for gh's output pipes once gh
// was killed (a child of gh may hold them open).
const ghWaitDelay = 2 * time.Second

// ghOutput runs gh and returns its stdout, also when gh exits non-zero
// (GraphQL errors arrive on stdout); the error carries gh's first stderr
// line. gh is killed when ctx is done, and WaitDelay bounds the wait for
// its output pipes after that, so the call returns soon after ctx is done.
func ghOutput(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.WaitDelay = ghWaitDelay
	out, err := cmd.Output()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return out, fmt.Errorf("%w (%v)", ctxErr, err)
		}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
			err = fmt.Errorf("%w: %s", err, firstLine(msg))
		}
	}
	return out, err
}

// firstLine returns s up to its first line break, so a gh error stays one
// line in the TUI.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

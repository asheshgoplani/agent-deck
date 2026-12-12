package ui

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ASK-92: the TUI's attach arms the image-paste hint over plain ssh, for a
// tool that reads pasted images, and leaves the rest of its options alone.
func TestWithSSHPasteHint_ArmsTheTUIAttachOnlyOverSSH(t *testing.T) {
	pane := func() string { return "" }
	notice := func(string) {}
	base := tmux.AttachOptions{DetachByte: 17, SwitchKeyByte: 7}

	t.Setenv("SSH_CONNECTION", "10.0.0.2 52144 10.0.0.9 22")
	opts, stop := withSSHPasteHint(base, "claude", pane, notice)
	if opts.OnCtrlV == nil {
		t.Fatal("over ssh, a Claude attach reports Ctrl+V to the hint")
	}
	if stop == nil {
		t.Fatal("withSSHPasteHint must return a non-nil stop func")
	}
	stop()
	if opts.DetachByte != 17 || opts.SwitchKeyByte != 7 {
		t.Fatalf("the other attach options are kept: %+v", opts)
	}
	shellOpts, shellStop := withSSHPasteHint(base, "shell", pane, notice)
	if shellOpts.OnCtrlV != nil {
		t.Fatal("a shell reads no pasted image: no hint")
	}
	shellStop()

	t.Setenv("SSH_CONNECTION", "")
	localOpts, localStop := withSSHPasteHint(base, "claude", pane, notice)
	if localOpts.OnCtrlV != nil {
		t.Fatal("not over ssh: no hint")
	}
	localStop()
}

// SPH(3): window attaches must wire AttachOptions (including OnCtrlV over SSH
// for image-paste tools and OnClientStarted for active client pane capture)
// and return a stop func for attachWindowCmd.onExit.
func TestAttachWindowCmdWiresSSHPasteHint(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "10.0.0.2 52144 10.0.0.9 22")
	h := NewHome()
	sess := tmux.NewSession("win-sph3", t.TempDir())
	opts, stop := h.windowAttachOptions(sess, "claude")
	if opts.OnCtrlV == nil {
		t.Fatal("windowAttachOptions over SSH for claude must wire OnCtrlV")
	}
	if opts.OnClientStarted == nil {
		t.Fatal("windowAttachOptions must wire OnClientStarted for active client pane capture")
	}
	if stop == nil {
		t.Fatal("windowAttachOptions must return a non-nil stop func")
	}
	stop()
	shellOpts, shellStop := h.windowAttachOptions(sess, "shell")
	if shellOpts.OnCtrlV != nil {
		t.Fatal("windowAttachOptions for shell must not wire OnCtrlV")
	}
	shellStop()
}

package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// handleDesktopRead is the private entry point used by Linux alert windows.
// Resolve an exact ID in the notification's profile, never a title or prefix.
func handleDesktopRead(profile string, args []string) {
	if len(args) != 1 || !session.ValidRemoteSessionID(args[0]) || strings.HasPrefix(args[0], "-") {
		return
	}
	requireExistingProfile(profile)
	peers, release, err := openSessionInstances(profile)
	if err != nil {
		return
	}
	inst := findTransferSessionByID(peers, args[0])
	if inst == nil || inst.IsArchived() {
		release()
		return
	}
	text := "No assistant reply available."
	if response, err := inst.GetLastResponseBestEffortChecked(peers); err == nil && response != nil && strings.TrimSpace(response.Content) != "" {
		text = response.Content
	}
	title, id := inst.Title, inst.ID
	allowReply := session.InputGateTool(inst.Tool) != send.GateShell
	release()
	action, reply := desktopReadPrompt(os.Stdin, os.Stdout, title, text, allowReply)
	if action == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := desktopReadCommand(exe, profile, id, action, reply, os.Stdin, os.Stdout, os.Stderr)
	if err := cmd.Run(); err != nil {
		fmt.Println("Action failed. Press Enter to close.")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
}

// Focus inherits the viewer terminal. A reply is data for the CLI's stdin.
func desktopReadCommand(exe, profile, id, action, reply string, in, out, errOut *os.File) *exec.Cmd {
	argv := []string{"-p", profile, "session"}
	if action == "o" {
		argv = append(argv, "focus", "--attach", id)
	} else {
		argv = append(argv, "send", "--require-input-prompt", "--queue", "--message-file", "-", id)
	}
	cmd := exec.Command(exe, argv...) //nolint:gosec // G702: re-exec of this binary without a shell, ID validated and resolved in the store, reply on stdin
	cmd.Env = childenv.WithoutClaudeJobDir()
	if action == "o" {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	} else {
		cmd.Stdin = strings.NewReader(reply)
	}
	return cmd
}

func desktopReadPrompt(in io.Reader, out io.Writer, title, text string, allowReply bool) (string, string) {
	fmt.Fprintf(out, "%s\n\n%s\n\n", termtext.CleanField(title), termtext.CleanText(text))
	if allowReply {
		fmt.Fprint(out, "[r] Reply   ")
	}
	fmt.Fprint(out, "[o] Open session   [q] Close   (press Enter) ")
	input := bufio.NewScanner(in)
	if !input.Scan() {
		return "", ""
	}
	switch strings.ToLower(strings.TrimSpace(input.Text())) {
	case "o":
		return "o", ""
	case "r":
		if allowReply {
			fmt.Fprint(out, "\nReply: ")
			if input.Scan() && strings.TrimSpace(input.Text()) != "" {
				return "r", input.Text()
			}
		}
	}
	return "", ""
}

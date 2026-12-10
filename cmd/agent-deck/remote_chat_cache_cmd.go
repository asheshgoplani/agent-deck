package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func handleRemoteClearChatCache(profile string, args []string) {
	if code := runRemoteClearChatCache(os.Stdout, os.Stderr, profile, args); code != 0 {
		exitCLI(code)
	}
}

func printRemoteClearChatCacheUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: agent-deck remote clear-chat-cache <name> [session] [--json]")
	fmt.Fprintln(w, "\nDrops the transcript rows this machine cached for Chat mode on the remote's sessions")
	fmt.Fprintln(w, "(or one session), under the local profile. Drafts and unsent messages stay; an open")
	fmt.Fprintln(w, "chat reads its recent history again. No SSH call. Exit status: 0 done, 1 a chat could")
	fmt.Fprintln(w, "not be cleared (the others were), 2 a bad name or usage.")
	fmt.Fprintln(w, "\nOptions:")
	fmt.Fprintln(w, "  --json")
	fmt.Fprintln(w, "        Output as JSON: {\"remote\",\"session\",\"cleared\"}")
}

// runRemoteClearChatCache clears the local Chat cache of a remote's chats
// (#3404). It works on the local profile directory only: the remote does
// not need to be reachable, or even still configured.
func runRemoteClearChatCache(stdout, stderr io.Writer, profile string, args []string) int {
	fs := flag.NewFlagSet("remote clear-chat-cache", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { printRemoteClearChatCacheUsage(stderr) }
	jsonOut := fs.Bool("json", false, "Output as JSON")
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return 2
	}
	rest := fs.Args()
	if len(rest) < 1 || len(rest) > 2 {
		printRemoteClearChatCacheUsage(stderr)
		return 2
	}
	remote, sess := rest[0], ""
	if len(rest) == 2 {
		sess = rest[1]
	}
	probe := remotechat.Key{Remote: remote, Profile: "default", Session: "x"}
	if sess != "" {
		probe.Session = sess
	}
	if err := probe.Validate(); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	// The profile the TUI keeps its chats under (an inferred profile that
	// does not exist falls back to the configured default, as there).
	resolved, err := session.ResolveProfileForStorageQuiet(profile)
	if err != nil {
		fmt.Fprintf(stderr, "Error: resolving the profile: %v\n", err)
		return 1
	}
	profileDir, err := session.GetProfileDir(resolved)
	if err != nil {
		fmt.Fprintf(stderr, "Error: resolving the profile directory: %v\n", err)
		return 1
	}
	n, err := remotechat.ClearCaches(profileDir, remote, sess)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v (cleared %d before it)\n", err, n)
		return 1
	}
	if *jsonOut {
		b, _ := json.Marshal(map[string]any{"remote": remote, "session": sess, "cleared": n})
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	noun := "chats"
	if n == 1 {
		noun = "chat"
	}
	fmt.Fprintf(stdout, "Cleared the Chat cache of %d %s on %s\n", n, noun, remote)
	return 0
}

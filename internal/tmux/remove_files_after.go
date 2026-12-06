package tmux

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
)

// RemoveFilesAfter asks this session's tmux server to delete paths once
// delay has passed, as a background `run-shell -b` job. The tmux server
// outlives the agent-deck process that started the pane (a CLI `session
// start` exits right away), so the delete happens even when nothing in
// agent-deck runs again. Used for files a pane is meant to read and delete
// at once (secret launch env files): if the pane never gets that far, the
// server still removes them.
//
// Every path is one single-quoted shell word, and '#' is doubled because
// tmux expands formats in a run-shell command; nothing else in the paths is
// interpreted.
func (s *Session) RemoveFilesAfter(delay time.Duration, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	secs := int64((delay + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	words := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || strings.ContainsAny(p, "\x00\n\r") {
			return errors.New("remove files after: path is empty or contains a control character")
		}
		words = append(words, strings.ReplaceAll(shellescape.Quote(p), "#", "##"))
	}
	script := fmt.Sprintf("sleep %d; command -p rm -f -- %s", secs, strings.Join(words, " "))
	return s.runBoundedMutation("run-shell", "-b", script)
}

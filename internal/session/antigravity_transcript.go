package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	antigravityTailMaxBytes = 8 << 20
	antigravityLineMaxBytes = 8 << 20
)

// errAntigravityTurnOpen: the transcript shows a turn without a finished reply.
var errAntigravityTurnOpen = errors.New("no completed Antigravity turn found")

type antigravityTranscript struct {
	*os.File
	id   string
	path string
}

// agy identifies a conversation by its directory. There is no session header
// in the JSONL that could establish the identity of a discovered file.
func (i *Instance) openAntigravityTranscript(requested string) (*antigravityTranscript, error) {
	if i == nil || (i.Tool != "antigravity" && i.Tool != "agy") {
		return nil, fmt.Errorf("Antigravity transcript requires an Antigravity session")
	}
	if i.IsSSH() || i.IsSandboxed() || !i.TranscriptIsResolvableLocally() {
		return nil, fmt.Errorf("session %q has no locally readable Antigravity transcript", i.Title)
	}
	id := antigravityValidConversationID(i.effectiveAntigravitySessionID())
	if id == "" || id == "." || id == ".." || validateExactSessionID(id) != nil {
		return nil, fmt.Errorf("missing or invalid Antigravity conversation ID")
	}
	if requested = strings.TrimSpace(requested); requested != "" && requested != id {
		return nil, fmt.Errorf("Antigravity conversation identity mismatch: requested %q, bound %q", requested, id)
	}
	// After /clear or /resume inside agy the stored binding lags behind until
	// the next status pass. The old conversation would be the wrong one.
	if live := i.LiveAntigravityConversationID(); live != "" && live != id {
		return nil, fmt.Errorf("Antigravity conversation changed: bound %q, open %q", id, live)
	}
	dir := i.antigravityDataDir()
	if dir == "" {
		return nil, fmt.Errorf("cannot resolve Antigravity data directory")
	}
	// The data directory is the user's own choice and may sit behind a
	// symlink (dotfile managers, /var on macOS). Below it, nothing may.
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w for Antigravity conversation %s", errNoExactContextArtifact, id)
		}
		return nil, err
	}
	logs := filepath.Join("brain", id, ".system_generated", "logs")
	if err := ensureNoSymlinkPath(filepath.Join(real, logs)); err != nil {
		return nil, fmt.Errorf("unsafe Antigravity transcript directory: %w", err)
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w for Antigravity conversation %s", errNoExactContextArtifact, id)
		}
		return nil, err
	}
	defer root.Close()

	// The short copy is eligible only when the full copy is absent. An
	// unsafe or unreadable full copy must not silently change the source.
	for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
		rel := filepath.Join(logs, name)
		info, err := root.Lstat(rel)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("Antigravity transcript is not a regular non-symlink file: %s", rel)
		}
		f, err := root.Open(rel)
		if err != nil {
			return nil, err
		}
		opened, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
			f.Close()
			return nil, fmt.Errorf("Antigravity transcript changed while opening %s", rel)
		}
		return &antigravityTranscript{File: f, id: id, path: filepath.Join(dir, rel)}, nil
	}
	return nil, fmt.Errorf("%w for Antigravity conversation %s", errNoExactContextArtifact, id)
}

// Deliberately omit thinking, model details and error payloads.
type antigravityStep struct {
	Index           int               `json:"step_index"`
	Type            string            `json:"type"`
	Source          string            `json:"source"`
	Status          string            `json:"status"`
	CreatedAt       string            `json:"created_at"`
	Content         string            `json:"content"`
	ToolCalls       []json.RawMessage `json:"tool_calls"`
	TruncatedFields []string          `json:"truncated_fields"`
}

func (s antigravityStep) isAnswer() bool {
	return s.Type == "PLANNER_RESPONSE" && s.Source == "MODEL" &&
		s.Status == "DONE" && len(s.ToolCalls) == 0 &&
		!slices.Contains(s.TruncatedFields, "tool_calls") &&
		strings.TrimSpace(s.Content) != ""
}

// scanAntigravitySteps accepts a complete final record without a newline.
// Only an unfinished final JSON value can be skipped. The return value
// records any loss already present in the source.
func scanAntigravitySteps(r io.Reader, size int64, visit func(antigravityStep) error) (bool, error) {
	reader := bufio.NewReaderSize(r, int(min(size, int64(antigravityLineMaxBytes)))+1)
	seen := make(map[int]struct{})
	shortened := false
	for lineNo := 1; ; lineNo++ {
		line, err := reader.ReadSlice('\n')
		if err != nil && err != io.EOF {
			return false, fmt.Errorf("read Antigravity transcript line %d: %w", lineNo, err)
		}
		line = bytes.TrimSpace(line)
		if len(line) != 0 {
			if err == io.EOF && !json.Valid(line) {
				return true, nil
			}
			step := antigravityStep{Index: -1}
			if !utf8.Valid(line) || json.Unmarshal(line, &step) != nil ||
				step.Index < 0 || step.Type == "" || step.Source == "" || step.Status == "" {
				return false, fmt.Errorf("invalid Antigravity transcript record at line %d", lineNo)
			}
			if _, exists := seen[step.Index]; exists {
				return false, fmt.Errorf("ambiguous Antigravity transcript: duplicate step %d", step.Index)
			}
			seen[step.Index] = struct{}{}
			shortened = shortened || len(step.TruncatedFields) != 0
			if err := visit(step); err != nil {
				return false, err
			}
		}
		if err == io.EOF {
			return shortened, nil
		}
	}
}

func (i *Instance) getAntigravityLastResponse(pane func() (*ResponseOutput, error)) (*ResponseOutput, error) {
	transcript, err := i.openAntigravityTranscript("")
	if err != nil {
		return pane()
	}
	defer transcript.Close()

	var reply *ResponseOutput
	var sawStep bool
	_, err = scanTranscriptTailWindows(transcript.File, 64<<10, antigravityTailMaxBytes, func(data []byte) (bool, error) {
		// agy occasionally writes steps out of order. Inspect the whole
		// window before deciding which input and answer belong together.
		user, answer, failed := -1, -1, -1
		var candidate antigravityStep
		reply = nil
		sawStep = false
		_, err := scanAntigravitySteps(bytes.NewReader(data), int64(len(data)), func(s antigravityStep) error {
			sawStep = true
			switch {
			case s.Type == "USER_INPUT":
				user = max(user, s.Index)
			case s.isAnswer():
				if s.Index > answer {
					answer, candidate = s.Index, s
				}
			// Any further model or tool step means the turn went on.
			case s.Type == "ERROR_MESSAGE", s.Type == "PLANNER_RESPONSE", s.Type == "GENERIC":
				failed = max(failed, s.Index)
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if answer > user && answer > failed {
			reply = &ResponseOutput{
				Tool: i.Tool, Role: "assistant", Content: candidate.Content,
				Timestamp: candidate.CreatedAt, SessionID: transcript.id, TranscriptStep: candidate.Index,
			}
		}
		// Widen until the input is in view. A turn longer than the ceiling
		// keeps the answer found so far: a newer input would be in the tail.
		return user >= 0, nil
	})
	if err != nil || !sawStep {
		return pane()
	}
	if reply == nil {
		// Like Codex with no completed turn, return an error and never an
		// older answer. Best-effort callers then read the pane, which shows
		// what the transcript cannot: an approval prompt or a quota error.
		return nil, errAntigravityTurnOpen
	}
	return reply, nil
}

func antigravityUserRequest(content string) (string, error) {
	const closeTag = "</USER_REQUEST>"
	body, ok := strings.CutPrefix(strings.TrimSpace(content), "<USER_REQUEST>")
	if !ok {
		return "", fmt.Errorf("missing Antigravity request wrapper")
	}
	// A user can quote an entire example of agy's wrapper in a prompt.
	// Only the last closing tag followed by metadata ends the request.
	for end := len(body); end > 0; {
		end = strings.LastIndex(body[:end], closeTag)
		if end < 0 {
			break
		}
		rest := strings.TrimSpace(body[end+len(closeTag):])
		if strings.HasPrefix(rest, "<ADDITIONAL_METADATA>") {
			return strings.TrimSpace(body[:end]), nil
		}
	}
	return "", fmt.Errorf("cannot identify the end of the Antigravity request")
}

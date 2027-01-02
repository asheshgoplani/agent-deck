package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// MatchesAgyConversation checks a local hook against one registered row.
// PreInvocation runs on every model call, so avoid loading the entire registry.
func (s *Storage) MatchesAgyConversation(id, conversation string, until time.Time) bool {
	if conversation == "" || antigravityValidConversationID(conversation) != conversation {
		return false
	}
	for {
		record, err := s.GetDB().LoadInstanceByID(id)
		if err != nil || record == nil {
			return false
		}
		row := instanceDataFromRow(record)
		if row.IsConductor || row.ConductorName != "" || !row.ArchivedAt.IsZero() || row.SupersededBy != "" ||
			row.SSHHost != "" || (row.Sandbox != nil && row.Sandbox.Enabled) || !IsAntigravityCompatible(row.Tool) {
			return false
		}
		if row.AntigravitySessionID != "" {
			return row.AntigravitySessionID == conversation
		}
		// Fresh sessions need two sightings by normal discovery. Never let
		// the hook itself choose the registered conversation.
		if !time.Now().Before(until) {
			return false
		}
		time.Sleep(min(200*time.Millisecond, time.Until(until)))
	}
}

// GetAgyDisplayResponse is for output display, never a submission receipt.
// Inspect only the terminal step. Falling back to an older model step when
// the latest turn is unfinished would return somebody else's answer.
func (i *Instance) GetAgyDisplayResponse() (*ResponseOutput, error) {
	i.conductorNameMu.Lock()
	named := i.ConductorName != ""
	i.conductorNameMu.Unlock()
	i.mu.RLock()
	id, tool := i.AntigravitySessionID, i.Tool
	local := !named && !i.IsSSH() && !i.IsSandboxed() && !i.IsConductor && i.ArchivedAt.IsZero() && i.SupersededBy == ""
	i.mu.RUnlock()
	if !IsAntigravityCompatible(tool) {
		return nil, fmt.Errorf("session is not an Antigravity session")
	}
	dir := i.antigravityDataDir()
	if !local || dir == "" || id == "" || antigravityValidConversationID(id) != id {
		return nil, fmt.Errorf("no bound Antigravity conversation")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Do not accept a symlink to another conversation under the same root.
	path := ""
	for _, part := range []string{"brain", id, ".system_generated", "logs"} {
		path = filepath.Join(path, part)
		if d, err := root.Lstat(path); err != nil || !d.IsDir() {
			return nil, fmt.Errorf("invalid Antigravity conversation directory")
		}
	}
	brief := filepath.Join(path, "transcript.jsonl")
	row, err := agyFinalStep(root, brief)
	if err != nil {
		return nil, err
	}
	if row.contentClipped {
		full, err := agyFinalStep(root, filepath.Join(path, "transcript_full.jsonl"))
		if err != nil || row.CreatedAt == "" || full.contentClipped || *full.StepIndex != *row.StepIndex || full.CreatedAt != row.CreatedAt {
			return nil, fmt.Errorf("missing matching full Antigravity step")
		}
		// A new step may have landed while opening the second file.
		if !row.unchanged(root, brief) {
			return nil, fmt.Errorf("Antigravity transcript changed")
		}
		row = full
	}
	return &ResponseOutput{Tool: tool, SessionID: id, Role: "assistant", Content: row.Content, Timestamp: row.CreatedAt}, nil
}

type agyStep struct {
	StepIndex      *int              `json:"step_index"`
	Type           string            `json:"type"`
	Status         string            `json:"status"`
	Source         string            `json:"source"`
	Content        string            `json:"content"`
	CreatedAt      string            `json:"created_at"`
	Truncated      []string          `json:"truncated_fields"`
	ToolCalls      []json.RawMessage `json:"tool_calls"`
	file           os.FileInfo
	contentClipped bool
}

func (r *agyStep) unchanged(root *os.Root, path string) bool {
	now, err := root.Lstat(path)
	return err == nil && os.SameFile(r.file, now) && r.file.Size() == now.Size() && r.file.ModTime().Equal(now.ModTime())
}

func agyFinalStep(root *os.Root, path string) (*agyStep, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid Antigravity transcript")
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return nil, fmt.Errorf("Antigravity transcript changed")
	}
	size := current.Size()
	const limit = 4 << 20
	start := max(int64(0), size-limit)
	tail, err := io.ReadAll(io.NewSectionReader(f, start, size-start))
	if err != nil {
		return nil, err
	}
	if int64(len(tail)) != size-start || !bytes.HasSuffix(tail, []byte("\n")) {
		return nil, fmt.Errorf("incomplete Antigravity transcript")
	}
	tail = bytes.TrimSpace(tail)
	offset := bytes.LastIndexByte(tail, '\n') + 1
	if offset == 0 && start > 0 {
		return nil, fmt.Errorf("Antigravity transcript step exceeds limit")
	}
	row := &agyStep{file: current}
	if json.Unmarshal(tail[offset:], row) != nil || !row.unchanged(root, path) ||
		row.StepIndex == nil || *row.StepIndex < 0 || row.Type != "PLANNER_RESPONSE" ||
		row.Source != "MODEL" || row.Status != "DONE" || len(row.ToolCalls) > 0 || strings.TrimSpace(row.Content) == "" {
		return nil, fmt.Errorf("no complete Antigravity reply")
	}
	for _, field := range row.Truncated {
		switch field {
		case "thinking": // Never returned.
		case "content":
			row.contentClipped = true
		default:
			return nil, fmt.Errorf("unsupported truncated field")
		}
	}
	return row, nil
}

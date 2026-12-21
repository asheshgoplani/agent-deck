package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MatchesAgyConversation checks a local hook against one registered row.
// PreInvocation runs on every model call, so avoid loading the entire registry.
func (s *Storage) MatchesAgyConversation(id, conversation string) bool {
	if conversation == "" || antigravityValidConversationID(conversation) != conversation {
		return false
	}
	record, err := s.GetDB().LoadInstanceByID(id)
	if err != nil || record == nil {
		return false
	}
	row := instanceDataFromRow(record)
	return row.ArchivedAt.IsZero() && row.SupersededBy == "" &&
		row.SSHHost == "" && (row.Sandbox == nil || !row.Sandbox.Enabled) &&
		IsAntigravityCompatible(row.Tool) && row.AntigravitySessionID == conversation
}

// getAgyLastResponse is for output display, never a submission receipt.
// Inspect only the terminal step. Falling back to an older model step when
// the latest turn is unfinished would return somebody else's answer.
func (i *Instance) getAgyLastResponse() (*ResponseOutput, error) {
	i.mu.RLock()
	id, tool := i.AntigravitySessionID, i.Tool
	local := !i.IsSSH() && !i.IsSandboxed()
	i.mu.RUnlock()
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
	path = filepath.Join(path, "transcript.jsonl")
	info, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid Antigravity transcript")
	}
	f, err := root.Open(path)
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
	var row struct {
		Type      string   `json:"type"`
		Status    string   `json:"status"`
		Source    string   `json:"source"`
		Content   string   `json:"content"`
		CreatedAt string   `json:"created_at"`
		Truncated []string `json:"truncated_fields"`
	}
	if json.Unmarshal(tail[offset:], &row) != nil || row.Type != "PLANNER_RESPONSE" || row.Source != "MODEL" || row.Status != "DONE" || strings.TrimSpace(row.Content) == "" || len(row.Truncated) != 0 {
		return nil, fmt.Errorf("no complete Antigravity reply")
	}
	return &ResponseOutput{Tool: tool, SessionID: id, Role: "assistant", Content: row.Content, Timestamp: row.CreatedAt}, nil
}

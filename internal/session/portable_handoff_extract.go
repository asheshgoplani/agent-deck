package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// extractHandoffItems maps a validated exact source transcript into the
// harness-neutral items rendered by portable handoff. Unknown records and
// private fields (system instructions, thinking, attachments, bridge/account
// metadata) are omitted. Recognized tool activity is represented as rendered
// commands, file changes, and tool calls — never as raw native tool state.
func extractHandoffItems(source string, data []byte) ([]handoffItem, error) {
	switch {
	case IsClaudeCompatible(source):
		return extractClaudeHandoffItems(data), nil
	case IsCodexCompatible(source):
		return extractCodexHandoffItems(data), nil
	case source == "pi":
		branch, err := piPersistedBranch(data)
		if err != nil {
			return nil, err
		}
		return extractPiHandoffItems(branch), nil
	default:
		return nil, fmt.Errorf("portable handoff extraction is unsupported for tool %q", source)
	}
}

func handoffLines(data []byte) [][]byte {
	raw := bytes.Split(data, []byte("\n"))
	lines := make([][]byte, 0, len(raw))
	for _, line := range raw {
		if line = bytes.TrimSpace(line); len(line) != 0 {
			lines = append(lines, line)
		}
	}
	return lines
}

// --- Claude Code JSONL ------------------------------------------------------

func extractClaudeHandoffItems(data []byte) []handoffItem {
	var items []handoffItem
	pending := make(map[string]int)
	for _, line := range handoffLines(data) {
		var rec struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			IsMeta      bool   `json:"isMeta"`
			IsCompact   bool   `json:"isCompactSummary"`
			TurnOrigin  string `json:"turnOrigin"`
			Origin      struct {
				Kind string `json:"kind"`
			} `json:"origin"`
			UUID    string `json:"uuid"`
			Message struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain || rec.IsMeta ||
			rec.TurnOrigin == "task_notification" || rec.Origin.Kind == "task-notification" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(rec.Message.Role))
		if role == "" {
			role = strings.ToLower(strings.TrimSpace(rec.Type))
		}
		if role != "user" && role != "assistant" {
			continue
		}
		turnKind := handoffUser
		switch {
		case rec.IsCompact:
			// Claude Code writes its compaction summary as a user record.
			turnKind = handoffSummary
		case role == "assistant":
			turnKind = handoffAssistant
		}
		// Reminders and command output that Claude Code writes into a user
		// record are not the user's words.
		turnText := strings.TrimSpace
		if turnKind == handoffUser {
			turnText = claudeStripInjected
		}
		content := bytes.TrimSpace(rec.Message.Content)
		if len(content) == 0 || string(content) == "null" {
			continue
		}
		if content[0] == '"' {
			var text string
			if json.Unmarshal(content, &text) == nil {
				if text = turnText(text); text != "" {
					items = append(items, handoffItem{ID: rec.UUID, Kind: turnKind, Text: text})
				}
			}
			continue
		}
		var blocks []map[string]json.RawMessage
		if json.Unmarshal(content, &blocks) != nil {
			continue
		}
		var textParts []string
		var toolBlocks []map[string]json.RawMessage
		for _, block := range blocks {
			typ := strings.ToLower(handoffJSONString(block["type"]))
			switch typ {
			case "text":
				if text := turnText(handoffJSONString(block["text"])); text != "" {
					textParts = append(textParts, text)
				}
			case "tool_use":
				if role == "assistant" {
					toolBlocks = append(toolBlocks, block)
				}
			case "tool_result":
				id := handoffJSONString(block["tool_use_id"])
				idx, ok := pending[id]
				if !ok {
					// An orphan result is raw tool state, not a conversation
					// turn; keep it out unless it pairs with a known call.
					continue
				}
				output := handoffRawText(block["content"])
				isError := handoffJSONBool(block["is_error"])
				attachHandoffToolResult(&items[idx], output, isError)
			}
		}
		if len(textParts) != 0 {
			items = append(items, handoffItem{ID: rec.UUID, Kind: turnKind, Text: strings.Join(textParts, "\n")})
		}
		for _, block := range toolBlocks {
			item, id := handoffToolItemFromRaw(handoffJSONString(block["name"]), block["input"], handoffJSONString(block["id"]))
			if item == nil {
				continue
			}
			items = append(items, *item)
			if id != "" {
				pending[id] = len(items) - 1
			}
		}
	}
	return items
}

// --- Codex rollout JSONL ----------------------------------------------------

func extractCodexHandoffItems(data []byte) []handoffItem {
	var items []handoffItem
	pending := make(map[string]int)
	for _, line := range handoffLines(data) {
		var rec struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "response_item":
			var p struct {
				Type      string `json:"type"`
				ID        string `json:"id"`
				Role      string `json:"role"`
				Name      string `json:"name"`
				CallID    string `json:"call_id"`
				Arguments string `json:"arguments"`
				Input     string `json:"input"`
				Content   []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				Output json.RawMessage `json:"output"`
				Action struct {
					Command []string `json:"command"`
				} `json:"action"`
			}
			if json.Unmarshal(rec.Payload, &p) != nil {
				continue
			}
			switch p.Type {
			case "message", "":
				if p.Type == "" && strings.TrimSpace(p.Role) == "" {
					continue
				}
				role := strings.ToLower(strings.TrimSpace(p.Role))
				if role != "user" && role != "assistant" {
					continue
				}
				var parts []string
				for _, block := range p.Content {
					switch block.Type {
					case "input_text", "output_text", "text":
						if text := strings.TrimSpace(block.Text); text != "" {
							parts = append(parts, text)
						}
					}
				}
				text := strings.Join(parts, "\n")
				if text == "" {
					continue
				}
				if role == "user" && isInjectedCodexHandoffText(text) {
					continue
				}
				kind := handoffUser
				if role == "assistant" {
					kind = handoffAssistant
				}
				items = append(items, handoffItem{ID: p.ID, Kind: kind, Text: text})
			case "function_call", "custom_tool_call", "local_shell_call":
				name := p.Name
				var input any
				if p.Type == "local_shell_call" {
					if name == "" {
						name = "shell"
					}
					input = strings.Join(p.Action.Command, " ")
				} else if p.Arguments != "" {
					input = p.Arguments
				} else {
					input = p.Input
				}
				raw, _ := json.Marshal(input)
				item, callID := handoffToolItemFromRaw(name, raw, p.CallID)
				if item == nil {
					continue
				}
				if item.ID == "" {
					item.ID = p.ID
				}
				items = append(items, *item)
				if callID != "" {
					pending[callID] = len(items) - 1
				}
			case "function_call_output", "custom_tool_call_output":
				idx, ok := pending[p.CallID]
				if !ok {
					continue
				}
				output := handoffRawText(p.Output)
				attachHandoffToolResult(&items[idx], output, handoffOutputLooksError(output))
			}
		case "compacted":
			var p struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(rec.Payload, &p) == nil {
				if text := strings.TrimSpace(p.Message); text != "" {
					items = append(items, handoffItem{Kind: handoffSummary, Text: text})
				}
			}
		}
	}
	return items
}

func isInjectedCodexHandoffText(text string) bool {
	t := strings.TrimSpace(text)
	for _, prefix := range []string{
		"# AGENTS.md instructions",
		"<environment_context>",
		"<permissions instructions>",
		"<user_instructions>",
	} {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func handoffOutputLooksError(text string) bool {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "Error:") || strings.HasPrefix(t, "error:") || strings.HasPrefix(t, "failed:") {
		return true
	}
	if code, ok := parseHandoffExitCode(t); ok && code != 0 {
		return true
	}
	return strings.Contains(t, "\nExit code: ") && !strings.Contains(t, "\nExit code: 0")
}

// --- Pi JSONL ---------------------------------------------------------------

func extractPiHandoffItems(branch [][]byte) []handoffItem {
	var items []handoffItem
	pending := make(map[string]int)
	for _, line := range branch {
		var rec struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			Summary string `json:"summary"`
			Message struct {
				Role       string          `json:"role"`
				Content    json.RawMessage `json:"content"`
				ToolName   string          `json:"toolName"`
				ToolCallID string          `json:"toolCallId"`
				IsError    bool            `json:"isError"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "message":
			switch rec.Message.Role {
			case "user":
				if text := handoffTurnText(rec.Message.Content); text != "" {
					items = append(items, handoffItem{ID: rec.ID, Kind: handoffUser, Text: text})
				}
			case "assistant":
				content := bytes.TrimSpace(rec.Message.Content)
				var blocks []map[string]json.RawMessage
				var textParts []string
				var toolItems []handoffItem
				var toolIDs []string
				if len(content) != 0 && content[0] != '"' && json.Unmarshal(content, &blocks) == nil {
					for _, block := range blocks {
						switch strings.ToLower(handoffJSONString(block["type"])) {
						case "text":
							if text := strings.TrimSpace(handoffJSONString(block["text"])); text != "" {
								textParts = append(textParts, text)
							}
						case "toolcall":
							item, id := handoffToolItemFromRaw(handoffJSONString(block["name"]), block["arguments"], handoffJSONString(block["id"]))
							if item != nil {
								toolItems = append(toolItems, *item)
								toolIDs = append(toolIDs, id)
							}
						}
					}
				} else if text := handoffTurnText(rec.Message.Content); text != "" {
					textParts = append(textParts, text)
				}
				if len(textParts) != 0 {
					items = append(items, handoffItem{ID: rec.ID, Kind: handoffAssistant, Text: strings.Join(textParts, "\n")})
				}
				for i, item := range toolItems {
					items = append(items, item)
					if toolIDs[i] != "" {
						pending[toolIDs[i]] = len(items) - 1
					}
				}
			case "toolResult":
				idx, ok := pending[rec.Message.ToolCallID]
				if !ok {
					continue
				}
				attachHandoffToolResult(&items[idx], handoffRawText(rec.Message.Content), rec.Message.IsError)
			}
		case "compaction":
			if text := strings.TrimSpace(rec.Summary); text != "" {
				items = append(items, handoffItem{ID: rec.ID, Kind: handoffSummary, Text: text})
			}
		}
	}
	return items
}

// --- Gemini CLI JSON document ----------------------------------------------

func extractGeminiHandoffItems(data []byte, expectedID string) ([]handoffItem, error) {
	var doc struct {
		SessionID string `json:"sessionId"`
		Messages  []struct {
			ID        string          `json:"id"`
			Timestamp string          `json:"timestamp"`
			Type      string          `json:"type"`
			Content   json.RawMessage `json:"content"`
			ToolCalls []struct {
				ID     string          `json:"id"`
				Name   string          `json:"name"`
				Args   json.RawMessage `json:"args"`
				Result json.RawMessage `json:"result"`
				Status string          `json:"status"`
			} `json:"toolCalls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse Gemini session document: %w", err)
	}
	expectedID = strings.TrimSpace(expectedID)
	if expectedID == "" || strings.TrimSpace(doc.SessionID) == "" {
		return nil, fmt.Errorf("Gemini session identity is missing")
	}
	if doc.SessionID != expectedID {
		return nil, fmt.Errorf("Gemini session identity mismatch: requested %q, file contains %q", expectedID, doc.SessionID)
	}
	var items []handoffItem
	for _, msg := range doc.Messages {
		switch strings.ToLower(strings.TrimSpace(msg.Type)) {
		case "user":
			if text := handoffTurnText(msg.Content); text != "" {
				items = append(items, handoffItem{ID: msg.ID, Kind: handoffUser, Text: text})
			}
		case "gemini":
			if text := handoffTurnText(msg.Content); text != "" {
				items = append(items, handoffItem{ID: msg.ID, Kind: handoffAssistant, Text: text})
			}
			for _, call := range msg.ToolCalls {
				item, _ := handoffToolItemFromRaw(call.Name, call.Args, call.ID)
				if item == nil {
					continue
				}
				output := handoffGeminiResultText(call.Result)
				status := strings.ToLower(strings.TrimSpace(call.Status))
				if status == "success" {
					status = "completed"
				}
				if status == "failed" {
					status = "error"
				}
				if status != "" {
					item.Status = status
				}
				if output != "" || status != "" {
					attachHandoffToolResult(item, output, status == "error")
				}
				items = append(items, *item)
			}
		case "error":
			if text := handoffRawText(msg.Content); text != "" {
				items = append(items, handoffItem{ID: msg.ID, Kind: handoffError, Text: text})
			}
		}
	}
	return items, nil
}

func handoffGeminiResultText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	var parts []struct {
		FunctionResponse struct {
			Response struct {
				Output string `json:"output"`
				Error  string `json:"error"`
			} `json:"response"`
		} `json:"functionResponse"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var out []string
		for _, p := range parts {
			if text := strings.TrimSpace(p.FunctionResponse.Response.Output); text != "" {
				out = append(out, text)
			}
			if text := strings.TrimSpace(p.FunctionResponse.Response.Error); text != "" {
				out = append(out, text)
			}
		}
		return strings.Join(out, "\n")
	}
	return handoffRawText(raw)
}

// --- shared item construction ----------------------------------------------

func handoffJSONString(raw json.RawMessage) string {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func handoffJSONBool(raw json.RawMessage) bool {
	var value bool
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return false
	}
	return value
}

// handoffRawText decodes the common readable content shapes across harnesses:
// a string, or a list of text/input_text/output_text blocks. Non-text blocks
// (images, reasoning, private metadata) are dropped.
func handoffRawText(raw json.RawMessage) string { return handoffReadableText(raw, true) }

// handoffTurnText is handoffRawText for a user or assistant turn. Tool results
// nested in the turn are left out: they are tool output, which a handoff
// carries only on request and always redacted.
func handoffTurnText(raw json.RawMessage) string { return handoffReadableText(raw, false) }

func handoffReadableText(raw json.RawMessage, toolResults bool) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return ""
		}
		return strings.TrimSpace(value)
	}
	if raw[0] == '{' {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) == nil {
			keys := []string{"text", "content", "output"}
			if !toolResults {
				switch strings.ToLower(strings.TrimSpace(handoffJSONString(obj["type"]))) {
				case "", "text", "input_text", "output_text":
				default:
					return ""
				}
				keys = keys[:2]
			}
			for _, key := range keys {
				if text := handoffReadableText(obj[key], toolResults); text != "" {
					return text
				}
			}
		}
		return ""
	}
	if raw[0] == '[' {
		var blocks []map[string]json.RawMessage
		if json.Unmarshal(raw, &blocks) != nil {
			var parts []string
			if json.Unmarshal(raw, &parts) == nil {
				return strings.TrimSpace(strings.Join(parts, "\n"))
			}
			return ""
		}
		var parts []string
		for _, block := range blocks {
			typ := strings.ToLower(strings.TrimSpace(handoffJSONString(block["type"])))
			switch typ {
			case "text", "input_text", "output_text":
				if text := strings.TrimSpace(handoffJSONString(block["text"])); text != "" {
					parts = append(parts, text)
				}
			case "tool_result":
				if text := handoffRawText(block["content"]); toolResults && text != "" {
					parts = append(parts, text)
				}
			default:
				if typ == "" {
					if text := handoffReadableText(block["text"], toolResults); text != "" {
						parts = append(parts, text)
					}
				}
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	}
	return ""
}

func handoffDecodeInput(raw json.RawMessage) map[string]json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var input json.RawMessage
	if raw[0] == '"' {
		var encoded string
		if json.Unmarshal(raw, &encoded) == nil {
			input = json.RawMessage(encoded)
		} else {
			return nil
		}
	} else {
		input = raw
	}
	input = bytes.TrimSpace(input)
	if len(input) == 0 {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(input, &obj) == nil {
		return obj
	}
	// Some Gemini files serialize args as a Python dict string. Accept the
	// simple single-quoted form only when it becomes valid JSON.
	if bytes.Contains(input, []byte("'")) {
		candidate := bytes.ReplaceAll(input, []byte("'"), []byte(`"`))
		if json.Unmarshal(candidate, &obj) == nil {
			return obj
		}
	}
	return nil
}

func handoffToolItemFromRaw(name string, rawInput json.RawMessage, id string) (*handoffItem, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, ""
	}
	lower := strings.ToLower(name)
	input := handoffDecodeInput(rawInput)
	item := &handoffItem{ID: id, Name: name, Kind: handoffTool}
	if isHandoffCommandTool(lower) {
		item.Kind = handoffCommand
		item.Text = handoffCommandText(input, rawInput)
		if item.Text == "" {
			item.Text = compactHandoffInput(handoffRawJSONText(rawInput), 1000)
		}
	} else if isHandoffFileTool(lower) {
		item.Kind = handoffFile
		item.Files = handoffFilePaths(lower, input, rawInput)
		if len(item.Files) == 0 {
			// Never fall back to the raw input: it holds file contents.
			item.Text = "(file path not recorded)"
		}
	} else {
		item.Text = compactHandoffInput(handoffRawJSONText(rawInput), 1000)
	}
	return item, strings.TrimSpace(id)
}

func isHandoffCommandTool(lower string) bool {
	switch lower {
	case "bash", "shell", "sh", "terminal", "exec", "exec_command", "run_shell_command", "local_shell_call", "powershell", "command":
		return true
	}
	return strings.Contains(lower, "bash") || strings.Contains(lower, "shell_command")
}

func isHandoffFileTool(lower string) bool {
	switch lower {
	case "edit", "write", "multiedit", "notebookedit", "apply_patch", "replace", "patch", "create_file", "edit_file", "write_file", "delete_file":
		return true
	}
	return strings.Contains(lower, "file_write") || strings.Contains(lower, "file_edit")
}

func handoffCommandText(input map[string]json.RawMessage, raw json.RawMessage) string {
	if input != nil {
		for _, key := range []string{"command", "cmd", "script"} {
			if value, ok := input[key]; ok {
				if text := handoffCommandArray(value); text != "" {
					return text
				}
				if text := handoffStringList(value); text != "" {
					return text
				}
				if text := handoffRawText(value); text != "" {
					return text
				}
			}
		}
	}
	// Codex custom `exec` tool input is a JS snippet embedding exec_command;
	// keep it as a readable command line rather than raw JSON.
	rawText := strings.TrimSpace(handoffRawString(raw))
	if strings.Contains(rawText, "exec_command") || strings.Contains(rawText, "tools.") {
		return compactHandoffInput(rawText, 1000)
	}
	return ""
}

func handoffCommandArray(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return ""
	}
	var words []string
	if json.Unmarshal(raw, &words) != nil {
		return ""
	}
	return strings.TrimSpace(strings.Join(words, " "))
}

func handoffStringList(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return ""
	}
	var parts []string
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func handoffFilePaths(lower string, input map[string]json.RawMessage, raw json.RawMessage) []string {
	var paths []string
	seen := make(map[string]bool)
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path != "" && !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	if input != nil {
		for _, key := range []string{"file_path", "filePath", "path", "notebook_path", "target_file", "filename"} {
			if value, ok := input[key]; ok {
				add(handoffJSONString(value))
			}
		}
		if value, ok := input["files"]; ok {
			var list []json.RawMessage
			if json.Unmarshal(value, &list) == nil {
				for _, entry := range list {
					if item := handoffDecodeInput(entry); item != nil {
						if path := handoffJSONString(item["file_path"]); path != "" {
							add(path)
						} else if path := handoffJSONString(item["path"]); path != "" {
							add(path)
						}
					} else {
						add(handoffJSONString(entry))
					}
				}
			}
		}
	}
	if lower == "apply_patch" || lower == "patch" {
		text := handoffRawJSONText(raw)
		// JSON arguments escape the patch's newlines; read the decoded field.
		for _, key := range []string{"input", "patch", "patchText", "patch_text"} {
			text += "\n" + handoffJSONString(input[key])
		}
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			for _, prefix := range []string{"*** Update File:", "*** Add File:", "*** Delete File:", "*** Move to:"} {
				if strings.HasPrefix(line, prefix) {
					add(strings.TrimSpace(strings.TrimPrefix(line, prefix)))
				}
			}
		}
	}
	return paths
}

func handoffRawString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			return value
		}
		return ""
	}
	if raw[0] == '[' {
		if text := handoffRawText(raw); text != "" {
			return text
		}
	}
	return string(raw)
}

func handoffRawJSONText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	if input := handoffDecodeInput(raw); input != nil {
		if encoded, err := json.Marshal(input); err == nil {
			return string(encoded)
		}
	}
	if text := handoffRawString(raw); text != "" {
		return text
	}
	var compacted bytes.Buffer
	if json.Compact(&compacted, raw) == nil {
		return compacted.String()
	}
	return string(raw)
}

func attachHandoffToolResult(item *handoffItem, output string, isError bool) {
	if item == nil {
		return
	}
	output = strings.TrimSpace(output)
	if output != "" {
		item.Output = output
	}
	if isError {
		item.Status = "error"
	} else if item.Status == "" {
		item.Status = "completed"
	}
	if item.Kind == handoffCommand && item.ExitCode == nil {
		if code, ok := parseHandoffExitCode(output); ok {
			item.ExitCode = &code
			if code != 0 {
				item.Status = "error"
			}
		}
	}
}

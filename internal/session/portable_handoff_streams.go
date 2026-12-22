package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// handoffStreamParser accumulates harness-neutral handoff items from a
// normalized conversation stream. It keeps tool-call ids paired with their
// results so tool output can be omitted by default and attached only when the
// operator opts in.
type handoffStreamParser struct {
	items   []handoffItem
	pending map[string]int
	nextID  int
	// dedupeUser suppresses back-to-back copies of the same user prompt, which
	// several event-sourced harnesses write in more than one record shape. The
	// same words sent again later ("continue") are a new turn and are kept.
	dedupeUser bool
}

func newHandoffStreamParser() *handoffStreamParser {
	return &handoffStreamParser{pending: make(map[string]int)}
}

func (p *handoffStreamParser) fallbackID(kind string) string {
	p.nextID++
	return fmt.Sprintf("%s-%d", kind, p.nextID)
}

func (p *handoffStreamParser) addTurn(id, role, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "user" && role != "assistant" {
		return
	}
	if role == "user" && p.dedupeUser {
		if last := len(p.items) - 1; last >= 0 && p.items[last].Kind == handoffUser &&
			strings.Join(strings.Fields(p.items[last].Text), " ") == strings.Join(strings.Fields(text), " ") {
			return
		}
	}
	kind := handoffUser
	if role == "assistant" {
		kind = handoffAssistant
	}
	if strings.TrimSpace(id) == "" {
		id = p.fallbackID("msg")
	}
	p.items = append(p.items, handoffItem{ID: id, Kind: kind, Text: text})
}

func (p *handoffStreamParser) addToolCall(name string, input json.RawMessage, id string) string {
	item, callID := handoffToolItemFromRaw(name, input, id)
	if item == nil {
		return ""
	}
	if item.ID == "" {
		if id = strings.TrimSpace(id); id == "" {
			id = p.fallbackID("tool")
		}
		item.ID = id
	}
	p.items = append(p.items, *item)
	if callID != "" {
		p.pending[callID] = len(p.items) - 1
	} else if item.ID != "" {
		p.pending[item.ID] = len(p.items) - 1
	}
	if callID != "" {
		return callID
	}
	return item.ID
}

func (p *handoffStreamParser) attachToolResult(callID, output string, isError bool) {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return
	}
	idx, ok := p.pending[callID]
	if !ok {
		return
	}
	attachHandoffToolResult(&p.items[idx], output, isError)
}

func (p *handoffStreamParser) attachGenericResult(callID string, raw json.RawMessage, isError bool) {
	output := handoffRawText(raw)
	if output == "" {
		output = handoffRawJSONText(raw)
	}
	if output == "[null]" {
		output = ""
	}
	if output != "" || isError {
		p.attachToolResult(callID, output, isError)
	}
}

type handoffContentCall struct {
	ID    string
	Name  string
	Input json.RawMessage
}

type handoffContentResult struct {
	CallID string
	Output json.RawMessage
	Error  bool
}

// parseHandoffContentParts accepts the common content shapes across Claude,
// Pi, Cursor, Kimi, OpenCode, and OpenAI-compatible JSONL streams. Reasoning,
// thinking, images, and attachments are dropped.
func parseHandoffContentParts(raw json.RawMessage) (text string, calls []handoffContentCall, results []handoffContentResult) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	if raw[0] == '"' {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			return strings.TrimSpace(value), nil, nil
		}
		return "", nil, nil
	}
	if raw[0] == '{' {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) == nil {
			return parseHandoffContentObject(obj, raw)
		}
		return "", nil, nil
	}
	if raw[0] != '[' {
		return "", nil, nil
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		var stringsOnly []string
		if json.Unmarshal(raw, &stringsOnly) == nil {
			return strings.TrimSpace(strings.Join(stringsOnly, "\n")), nil, nil
		}
		return "", nil, nil
	}
	var parts []string
	for _, blockRaw := range blocks {
		blockRaw = bytes.TrimSpace(blockRaw)
		if len(blockRaw) == 0 {
			continue
		}
		if blockRaw[0] == '"' {
			var value string
			if json.Unmarshal(blockRaw, &value) == nil && strings.TrimSpace(value) != "" {
				parts = append(parts, strings.TrimSpace(value))
			}
			continue
		}
		if blockRaw[0] != '{' {
			continue
		}
		var block map[string]json.RawMessage
		if json.Unmarshal(blockRaw, &block) != nil {
			continue
		}
		t, c, r := parseHandoffContentObject(block, blockRaw)
		if t != "" {
			parts = append(parts, t)
		}
		calls = append(calls, c...)
		results = append(results, r...)
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), calls, results
}

func parseHandoffContentObject(block map[string]json.RawMessage, raw json.RawMessage) (string, []handoffContentCall, []handoffContentResult) {
	typ := strings.ToLower(strings.TrimSpace(firstNonEmptyString(handoffJSONString(block["type"]), handoffJSONString(block["kind"]))))
	switch typ {
	case "thinking", "reasoning", "redacted-reasoning", "redacted_thinking", "image", "file", "attachment":
		return "", nil, nil
	case "tool_use", "tool-call", "tool_call", "toolcall", "function_call":
		name := firstNonEmptyString(handoffJSONString(block["name"]), handoffJSONString(block["toolName"]), handoffJSONString(block["tool_name"]), handoffJSONString(block["function_name"]))
		input := firstNonEmptyRaw(block["input"], block["args"], block["arguments"])
		if fn := handoffDecodeInput(block["function"]); fn != nil {
			if name == "" {
				name = handoffJSONString(fn["name"])
			}
			if len(input) == 0 {
				input = fn["arguments"]
			}
		}
		id := firstNonEmptyString(handoffJSONString(block["id"]), handoffJSONString(block["toolCallId"]), handoffJSONString(block["tool_call_id"]), handoffJSONString(block["callID"]), handoffJSONString(block["call_id"]))
		return "", []handoffContentCall{{ID: id, Name: name, Input: input}}, nil
	case "tool_result", "tool-result", "tool-result-part", "tool_output", "function_call_output":
		callID := firstNonEmptyString(handoffJSONString(block["tool_use_id"]), handoffJSONString(block["tool_call_id"]), handoffJSONString(block["toolCallId"]), handoffJSONString(block["call_id"]))
		outputRaw := firstNonEmptyRaw(block["content"], block["result"], block["output"], block["text"])
		isErr := handoffJSONBool(block["is_error"]) || handoffJSONBool(block["isError"]) || strings.EqualFold(handoffJSONString(block["status"]), "error")
		return "", nil, []handoffContentResult{{CallID: callID, Output: outputRaw, Error: isErr}}
	case "text", "input_text", "output_text", "markdown":
		if text := firstNonEmptyString(handoffJSONString(block["text"]), handoffJSONString(block["content"])); text != "" {
			return strings.TrimSpace(text), nil, nil
		}
		return "", nil, nil
	case "":
		if text := strings.TrimSpace(handoffJSONString(block["text"])); text != "" {
			return text, nil, nil
		}
		if content, ok := block["content"]; ok {
			// OpenAI message envelope: {"role":"assistant","content":...}
			if role := strings.ToLower(strings.TrimSpace(handoffJSONString(block["role"]))); role != "" {
				return "", nil, nil
			}
			t, c, r := parseHandoffContentParts(content)
			return t, c, r
		}
		return "", nil, nil
	default:
		// An unknown block may hold tool output, so its text is not a turn.
		return "", nil, nil
	}
}

func firstNonEmptyRaw(values ...json.RawMessage) json.RawMessage {
	for _, value := range values {
		value = bytes.TrimSpace(value)
		if len(value) != 0 && string(value) != "null" {
			return value
		}
	}
	return nil
}

func parseOpenAIToolCalls(raw json.RawMessage) []handoffContentCall {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var entries []map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var calls []handoffContentCall
	for _, entry := range entries {
		name := firstNonEmptyString(handoffJSONString(entry["name"]), handoffJSONString(entry["toolName"]), handoffJSONString(entry["tool_name"]))
		input := firstNonEmptyRaw(entry["input"], entry["args"], entry["arguments"])
		id := firstNonEmptyString(handoffJSONString(entry["id"]), handoffJSONString(entry["callID"]), handoffJSONString(entry["call_id"]), handoffJSONString(entry["tool_call_id"]))
		if fn := handoffDecodeInput(entry["function"]); fn != nil {
			if name == "" {
				name = handoffJSONString(fn["name"])
			}
			if len(input) == 0 {
				input = fn["arguments"]
			}
		}
		if name != "" {
			calls = append(calls, handoffContentCall{ID: id, Name: name, Input: input})
		}
	}
	return calls
}

// parseGenericMessageRecord handles the OpenAI/Cursor/Kimi context message
// envelope: role + content (+ tool_calls / tool_call_id).
func parseGenericMessageRecord(parser *handoffStreamParser, obj map[string]json.RawMessage, fallbackID string) bool {
	role := strings.ToLower(strings.TrimSpace(firstNonEmptyString(handoffJSONString(obj["role"]), handoffJSONString(obj["message_role"]))))
	if role == "" {
		return false
	}
	id := firstNonEmptyString(handoffJSONString(obj["id"]), handoffJSONString(obj["message_id"]), handoffJSONString(obj["uuid"]), fallbackID)
	if role == "tool" || role == "function" {
		callID := firstNonEmptyString(handoffJSONString(obj["tool_call_id"]), handoffJSONString(obj["toolCallId"]), handoffJSONString(obj["call_id"]), handoffJSONString(obj["id"]))
		raw := firstNonEmptyRaw(obj["content"], obj["output"], obj["result"])
		isErr := handoffJSONBool(obj["is_error"]) || handoffJSONBool(obj["isError"]) || strings.EqualFold(handoffJSONString(obj["status"]), "error")
		parser.attachGenericResult(callID, raw, isErr)
		return true
	}
	if role != "user" && role != "assistant" && role != "developer" && role != "system" {
		return false
	}
	if role == "system" || role == "developer" {
		return true
	}
	contentRaw := firstNonEmptyRaw(obj["content"], obj["text"])
	text, calls, results := parseHandoffContentParts(contentRaw)
	if text == "" {
		if direct := strings.TrimSpace(handoffJSONString(obj["text"])); direct != "" {
			text = direct
		}
	}
	calls = append(calls, parseOpenAIToolCalls(obj["tool_calls"])...)
	calls = append(calls, parseOpenAIToolCalls(obj["toolCalls"])...)
	if role == "user" {
		for _, result := range results {
			parser.attachGenericResult(result.CallID, result.Output, result.Error)
		}
	}
	if text != "" {
		parser.addTurn(id, role, text)
	}
	if role == "assistant" {
		for _, call := range calls {
			parser.addToolCall(call.Name, call.Input, call.ID)
		}
	}
	return true
}

// parseGenericJSONL scans newline-delimited JSON records, accepting both
// direct message records and records with a nested message object or payload.
func parseGenericJSONL(data []byte, parser *handoffStreamParser) {
	for index, raw := range handoffLines(data) {
		fallbackID := fmt.Sprintf("line-%d", index+1)
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			continue
		}
		parseGenericStreamRecord(parser, obj, fallbackID)
	}
}

func parseGenericStreamRecord(parser *handoffStreamParser, obj map[string]json.RawMessage, fallbackID string) {
	// Cursor's JSONL mirror and many events wrap the model message in a
	// "message" object.
	if raw, ok := obj["message"]; ok {
		raw = bytes.TrimSpace(raw)
		if len(raw) > 0 && raw[0] == '{' {
			var nested map[string]json.RawMessage
			if json.Unmarshal(raw, &nested) == nil {
				if strings.TrimSpace(handoffJSONString(nested["role"])) == "" {
					if role, ok := obj["role"]; ok {
						nested["role"] = role
					}
				}
				if strings.TrimSpace(handoffJSONString(nested["id"])) == "" {
					if id, ok := obj["id"]; ok {
						nested["id"] = id
					}
				}
				if parseGenericMessageRecord(parser, nested, firstNonEmptyString(handoffJSONString(obj["id"]), fallbackID)) {
					return
				}
			}
		}
	}
	if parseGenericMessageRecord(parser, obj, fallbackID) {
		return
	}
	if raw, ok := obj["payload"]; ok {
		if nested, ok := decodeHandoffObject(raw); ok {
			if parseGenericMessageRecord(parser, nested, fallbackID) {
				return
			}
		}
	}
}

func decodeHandoffObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil, false
	}
	return obj, true
}

func decodeHandoffArray(raw json.RawMessage) ([]map[string]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	return list, true
}

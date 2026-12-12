package links

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// This file turns one transcript record into error kinds. Every harness is
// pre-filtered on the raw line with byte markers (a structural key with its
// JSON value, which a quoted string inside text cannot contain unescaped),
// so only the rare candidate lines are decoded. Message text is read only
// to sub-classify a record the structure already marked as an error, and is
// never returned or stored.

// errorEvent is one error occurrence: its kind and the record's time (zero
// when the record has none).
type errorEvent struct {
	kind ErrorKind
	at   time.Time
}

// lineHandler extracts the error events of one JSONL record.
type lineHandler func(line []byte, emit func(errorEvent))

var (
	claudeToolErr  = []byte(`"is_error":true`)
	claudeAPIMsg   = []byte(`"isApiErrorMessage":true`)
	claudeAPIRec   = []byte(`"subtype":"api_error"`)
	codexError     = []byte(`"type":"error"`)
	codexStreamErr = []byte(`"type":"stream_error"`)
	codexOutput    = []byte(`_call_output"`)
	piToolErr      = []byte(`"isError":true`)
	piStopErr      = []byte(`"stopReason":"error"`)
)

// claudeErrors: tool_result blocks with is_error, system api_error records
// (one per retry) and the synthetic assistant record Claude Code writes when
// a request is refused (isApiErrorMessage with apiErrorStatus and error).
func claudeErrors(line []byte, emit func(errorEvent)) {
	toolErr := bytes.Contains(line, claudeToolErr)
	apiMsg := bytes.Contains(line, claudeAPIMsg)
	apiRec := bytes.Contains(line, claudeAPIRec)
	if !toolErr && !apiMsg && !apiRec {
		return
	}
	var rec struct {
		Type              string          `json:"type"`
		Subtype           string          `json:"subtype"`
		Timestamp         string          `json:"timestamp"`
		IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
		APIErrorStatus    int             `json:"apiErrorStatus"`
		Error             json.RawMessage `json:"error"`
		Message           struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	at := parseTime(rec.Timestamp)
	switch {
	case rec.Type == "system" && rec.Subtype == "api_error":
		var e struct {
			Status int `json:"status"`
		}
		_ = json.Unmarshal(rec.Error, &e)
		kind := classifyStatus(e.Status)
		if kind == "" {
			kind = classifyText(string(rec.Error), ErrAPI)
		}
		emit(errorEvent{kind: kind, at: at})
	case rec.Type == "assistant" && rec.IsAPIErrorMessage:
		kind := classifyStatus(rec.APIErrorStatus)
		if kind == "" {
			kind = classifyText(string(rec.Error)+" "+blockText(rec.Message.Content), ErrAPI)
		}
		emit(errorEvent{kind: kind, at: at})
	case rec.Type == "user" && toolErr:
		var blocks []struct {
			Type    string `json:"type"`
			IsError bool   `json:"is_error"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			return
		}
		for _, b := range blocks {
			if b.Type == "tool_result" && b.IsError {
				emit(errorEvent{kind: ErrTool, at: at})
			}
		}
	}
}

// codexErrors: event_msg error and stream_error events, and tool outputs
// that report failure (Codex has no is_error flag; the shell wrapper's own
// prefix or a non-zero exit code is the signal, as in recall/reader).
func codexErrors(line []byte, emit func(errorEvent)) {
	if !bytes.Contains(line, codexError) && !bytes.Contains(line, codexStreamErr) && !bytes.Contains(line, codexOutput) {
		return
	}
	var rec struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			Type    string          `json:"type"`
			Message string          `json:"message"`
			Output  json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	at := parseTime(rec.Timestamp)
	switch {
	case rec.Type == "event_msg" && (rec.Payload.Type == "error" || rec.Payload.Type == "stream_error"):
		emit(errorEvent{kind: classifyText(rec.Payload.Message, ErrAPI), at: at})
	case rec.Type == "response_item" && (rec.Payload.Type == "function_call_output" || rec.Payload.Type == "custom_tool_call_output"):
		if codexOutputFailed(rec.Payload.Output) {
			emit(errorEvent{kind: ErrTool, at: at})
		}
	}
}

func codexOutputFailed(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	var s string
	if raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return codexFailureText(s)
	}
	if raw[0] == '[' {
		var blocks []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &blocks) == nil {
			for _, b := range blocks {
				if codexFailureText(b.Text) {
					return true
				}
			}
		}
	}
	return false
}

func codexFailureText(s string) bool {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "Error:") || strings.HasPrefix(t, "error:") || strings.HasPrefix(t, "failed:") {
		return true
	}
	i := strings.Index(t, "Exit code: ")
	if i < 0 || (i > 0 && t[i-1] != '\n') {
		return false
	}
	rest := t[i+len("Exit code: "):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	return end > 0 && strings.TrimLeft(rest[:end], "0") != ""
}

// piErrors: tool results flagged isError, and assistant turns that ended
// with stopReason "error" (classified from errorMessage).
func piErrors(line []byte, emit func(errorEvent)) {
	toolErr := bytes.Contains(line, piToolErr)
	stopErr := bytes.Contains(line, piStopErr)
	if !toolErr && !stopErr {
		return
	}
	var rec struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Message   struct {
			Role         string `json:"role"`
			IsError      bool   `json:"isError"`
			StopReason   string `json:"stopReason"`
			ErrorMessage string `json:"errorMessage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "message" {
		return
	}
	at := parseTime(rec.Timestamp)
	switch {
	case rec.Message.Role == "toolResult" && rec.Message.IsError:
		emit(errorEvent{kind: ErrTool, at: at})
	case rec.Message.Role == "assistant" && rec.Message.StopReason == "error":
		emit(errorEvent{kind: classifyText(rec.Message.ErrorMessage, ErrAPI), at: at})
	}
}

// geminiMessage is the part of one Gemini chat message the scan reads.
type geminiMessage struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []struct {
		Status string `json:"status"`
	} `json:"toolCalls"`
}

// geminiErrors: messages of type "error" and tool calls with status
// "error".
func geminiErrors(m *geminiMessage, emit func(errorEvent)) {
	at := parseTime(m.Timestamp)
	if m.Type == "error" {
		emit(errorEvent{kind: classifyText(geminiText(m.Content), ErrAPI), at: at})
	}
	for _, tc := range m.ToolCalls {
		if tc.Status == "error" {
			emit(errorEvent{kind: ErrTool, at: at})
		}
	}
}

// geminiText returns a content value as text: a string, or the text parts
// of an array.
func geminiText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	return blockText(raw)
}

// blockText joins the "text" fields of a content block array.
func blockText(raw json.RawMessage) string {
	var blocks []struct {
		Text string `json:"text"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var sb strings.Builder
	for _, b := range blocks {
		sb.WriteString(b.Text)
		sb.WriteByte(' ')
	}
	return sb.String()
}

// classifyStatus maps an HTTP status to a kind ("" for 0, unknown).
func classifyStatus(status int) ErrorKind {
	switch {
	case status == 0:
		return ""
	case status == 429:
		return ErrRateLimit
	case status == 401 || status == 403:
		return ErrAuth
	default:
		return ErrAPI
	}
}

var (
	// Status codes ("429", "401", "403") match only as a whole number (see
	// containsWord): "14290" or "0x403a" is not a status.
	rateLimitWords = []string{"429", "rate_limit", "rate limit", "ratelimit", "usage limit", "too many requests",
		"quota", "resource_exhausted", "limit reached", "out of usage credits", "hit your limit"}
	authWords = []string{"401", "403", "unauthorized", "unauthenticated", "authentication", "invalid api key",
		"invalid_api_key", "invalid x-api-key", "oauth", "/login", "permission_denied", "forbidden"}
)

// classifyText sub-classifies an error record from its message. The text
// is only inspected here; it never leaves this function.
func classifyText(s string, fallback ErrorKind) ErrorKind {
	if s == "" {
		return fallback
	}
	t := strings.ToLower(s)
	for _, w := range rateLimitWords {
		if containsWord(t, w) {
			return ErrRateLimit
		}
	}
	for _, w := range authWords {
		if containsWord(t, w) {
			return ErrAuth
		}
	}
	return fallback
}

// containsWord reports whether t contains w. A w that is all digits must
// also not touch a letter, digit or underscore on either side.
func containsWord(t, w string) bool {
	if !isDigits(w) {
		return strings.Contains(t, w)
	}
	for off := 0; ; {
		k := strings.Index(t[off:], w)
		if k < 0 {
			return false
		}
		start, end := off+k, off+k+len(w)
		if (start == 0 || !isWordByte(t[start-1])) && (end == len(t) || !isWordByte(t[end])) {
			return true
		}
		off = start + 1
	}
}

func isDigits(s string) bool {
	for k := 0; k < len(s); k++ {
		if s[k] < '0' || s[k] > '9' {
			return false
		}
	}
	return s != ""
}

// isWordByte reports whether c can be part of a number or identifier.
func isWordByte(c byte) bool {
	return c == '_' || isAlnum(c)
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

var timestampKey = []byte(`"timestamp":"`)

// lineTime returns the first "timestamp" value of a JSONL record (all three
// JSONL harnesses write one at the top level), zero when absent.
func lineTime(line []byte) time.Time {
	i := bytes.Index(line, timestampKey)
	if i < 0 {
		return time.Time{}
	}
	rest := line[i+len(timestampKey):]
	j := bytes.IndexByte(rest, '"')
	if j < 0 || j > 40 {
		return time.Time{}
	}
	return parseTime(string(rest[:j]))
}

// parseTime parses an RFC 3339 timestamp, zero on failure.
func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

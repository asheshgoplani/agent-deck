package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	agyTestID      = "11111111-2222-4333-8444-555555555555"
	agyOtherTestID = "22222222-3333-4444-8555-666666666666"
	agyTestTime    = "2026-03-04T05:06:07Z"
)

func agyTestInstance(t *testing.T) (*Instance, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	inst := &Instance{
		ID: "agy-test", Tool: "antigravity", AntigravitySessionID: agyTestID,
		ProjectPath: filepath.Join(home, "project"),
	}
	dir := inst.antigravityDataDir()
	rel, err := filepath.Rel(home, dir)
	if err != nil || !filepath.IsLocal(rel) {
		t.Fatalf("refusing to write outside temporary home: %q", dir)
	}
	return inst, dir
}

func agyTestPath(dir, id, name string) string {
	return filepath.Join(dir, "brain", id, ".system_generated", "logs", name)
}

func agyTestWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func agyTestStep(index int, kind, status, content string, calls bool) string {
	source := "MODEL"
	switch kind {
	case "USER_INPUT":
		source = "USER_EXPLICIT"
		content = "<USER_REQUEST>\n" + content + "\n</USER_REQUEST>\n" +
			"<ADDITIONAL_METADATA>private-metadata</ADDITIONAL_METADATA>\n" +
			"<USER_SETTINGS_CHANGE>private-settings</USER_SETTINGS_CHANGE>"
	case "ERROR_MESSAGE", "CHECKPOINT", "SYSTEM_MESSAGE":
		source = "SYSTEM"
	}
	record := map[string]any{
		"step_index": index, "type": kind, "source": source, "status": status,
		"created_at": agyTestTime, "content": content,
	}
	if kind == "PLANNER_RESPONSE" {
		record["thinking"] = "private-thinking"
		record["tool_calls"] = []any{}
		if calls {
			record["tool_calls"] = []any{map[string]string{"name": "private-tool"}}
		}
	}
	data, err := json.Marshal(record)
	if err != nil {
		panic(err)
	}
	return string(data) + "\n"
}

func agyTestUser(index int, text string) string {
	return agyTestStep(index, "USER_INPUT", "DONE", text, false)
}

func agyTestAnswer(index int, text string) string {
	return agyTestStep(index, "PLANNER_RESPONSE", "DONE", text, false)
}

func TestAntigravityGetLastResponse(t *testing.T) {
	user := agyTestUser(0, "question")
	answer := agyTestAnswer(4, "real answer")
	tool := agyTestStep(2, "GENERIC", "DONE", "private-tool-output", false)
	comment := agyTestStep(1, "PLANNER_RESPONSE", "DONE", "working on it", true)
	previous := user + answer + agyTestUser(5, "next question")
	for _, tc := range []struct {
		name string
		data string
		want string
	}{
		{"plain", user + answer, "real answer"},
		{"tools", user + comment + tool + agyTestStep(3, "PLANNER_RESPONSE", "DONE", "", true) + answer, "real answer"},
		{"running", previous, ""},
		{"running tool", previous + agyTestStep(6, "GENERIC", "RUNNING", "working", false), ""},
		{"canceled", previous + agyTestStep(6, "PLANNER_RESPONSE", "CANCELED", "partial", false), ""},
		{"error", previous + agyTestStep(6, "PLANNER_RESPONSE", "ERROR", "failed", false), ""},
		{"system error", previous + agyTestStep(6, "ERROR_MESSAGE", "DONE", "failure", false), ""},
		{"commentary only", user + comment + tool, ""},
		{"commentary on new turn", previous + agyTestStep(6, "PLANNER_RESPONSE", "DONE", "checking", true), ""},
		{"works on after an answer", user + answer + agyTestStep(5, "PLANNER_RESPONSE", "DONE", "", true) + agyTestStep(6, "GENERIC", "DONE", "result", false), ""},
		{"empty content", previous + agyTestAnswer(6, "  \n"), ""},
		{"half-written last line", user + answer + `{"step_index":5,"type":"GEN`, "real answer"},
		{"complete without newline", user + strings.TrimSuffix(answer, "\n"), "real answer"},
		{"out of order", answer + tool + user + comment, "real answer"},
		{"out of order newer question", agyTestUser(5, "new question") + user + answer, ""},
		{"multiple answers", user + agyTestAnswer(3, "older") + answer, "real answer"},
		{"answer after earlier failure", user + agyTestStep(1, "PLANNER_RESPONSE", "ERROR", "failure", false) + answer, "real answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, dir := agyTestInstance(t)
			agyTestWrite(t, agyTestPath(dir, agyTestID, "transcript_full.jsonl"), tc.data)
			got, err := inst.GetLastResponse()
			if tc.want == "" {
				if err == nil || got != nil || !strings.Contains(err.Error(), "no completed Antigravity turn") {
					t.Fatalf("expected no completed turn, got %+v, %v", got, err)
				}
				return
			}
			if err != nil || got == nil || got.Content != tc.want || got.Role != "assistant" ||
				got.Tool != inst.Tool || got.SessionID != agyTestID || got.Timestamp != agyTestTime {
				t.Fatalf("wrong reply: %+v, %v", got, err)
			}
		})
	}
}

func TestAntigravityTranscriptExactIdentityAndPreference(t *testing.T) {
	inst, dir := agyTestInstance(t)
	full := agyTestPath(dir, agyTestID, "transcript_full.jsonl")
	short := agyTestPath(dir, agyTestID, "transcript.jsonl")
	foreign := agyTestPath(dir, agyOtherTestID, "transcript_full.jsonl")
	user := agyTestUser(0, "question")
	agyTestWrite(t, full, user+agyTestAnswer(1, "bound full answer"))
	agyTestWrite(t, short, user+agyTestAnswer(1, "short answer"))
	agyTestWrite(t, foreign, user+agyTestAnswer(1, "foreign answer"))
	newer := time.Now().Add(time.Hour)
	if err := os.Chtimes(foreign, newer, newer); err != nil {
		t.Fatal(err)
	}

	got, err := inst.GetLastResponse()
	if err != nil || got == nil || got.Content != "bound full answer" {
		t.Fatalf("read a different conversation or copy: %+v, %v", got, err)
	}
	export, err := exportContext(inst, ContextExportOptions{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if export.Manifest.Artifact.Path != full || export.Manifest.Source.SessionID != agyTestID ||
		string(export.Payload) != "User: question\n\nAssistant: bound full answer" {
		t.Fatalf("wrong export: %+v, %q", export.Manifest, export.Payload)
	}
	if _, err := exportContext(inst, ContextExportOptions{SessionID: agyOtherTestID}, false); err == nil {
		t.Fatal("explicit foreign ID overrode the binding")
	}
	for _, id := range []string{"", "../" + agyOtherTestID, "..", "not-an-id"} {
		inst.AntigravitySessionID = id
		if _, err := exportContext(inst, ContextExportOptions{}, false); err == nil {
			t.Fatalf("export accepted identity %q", id)
		}
	}
	inst.Command = "agy --conversation " + agyTestID
	inst.AntigravitySessionID = ""
	got, err = inst.GetLastResponse()
	if err != nil || got == nil || got.Content != "bound full answer" {
		t.Fatalf("explicit command binding was lost: %+v, %v", got, err)
	}
}

func TestAntigravityPaneFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
	}{
		{"missing", ""},
		{"unreadable JSON", "not-json\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, dir := agyTestInstance(t)
			agyTestWrite(t, agyTestPath(dir, agyOtherTestID, "transcript_full.jsonl"),
				agyTestUser(0, "question")+agyTestAnswer(1, "foreign answer"))
			if tc.data != "" {
				agyTestWrite(t, agyTestPath(dir, agyTestID, "transcript_full.jsonl"), tc.data)
			}
			pane := &ResponseOutput{Content: "existing pane response"}
			calls := 0
			got, err := inst.getAntigravityLastResponse(func() (*ResponseOutput, error) {
				calls++
				return pane, nil
			})
			if err != nil || got != pane || calls != 1 {
				t.Fatalf("pane fallback: got %+v, %v, calls=%d", got, err, calls)
			}
			if _, err := exportContext(inst, ContextExportOptions{}, false); err == nil {
				t.Fatal("export accepted missing or unreadable bound transcript")
			}
		})
	}
}

func TestAntigravityShortTranscript(t *testing.T) {
	inst, dir := agyTestInstance(t)
	path := agyTestPath(dir, agyTestID, "transcript.jsonl")
	answer := strings.TrimSuffix(agyTestAnswer(1, "short answer"), "}\n") +
		`,"truncated_fields":["content"]}` + "\n"
	agyTestWrite(t, path, agyTestUser(0, "question")+answer)

	got, err := inst.GetLastResponse()
	if err != nil || got == nil || got.Content != "short answer" {
		t.Fatalf("short reply: %+v, %v", got, err)
	}
	export, err := ExportPortableContext(inst, ContextExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if export.Manifest.Artifact.Path != path || !export.Manifest.Artifact.Truncated ||
		string(export.Payload) != "User: question\n\nAssistant: short answer" {
		t.Fatalf("short export: %+v, %q", export.Manifest, export.Payload)
	}
}

func TestAntigravityRefusesUnsafeTranscript(t *testing.T) {
	for _, kind := range []string{"file symlink", "directory symlink", "nonregular file"} {
		t.Run(kind, func(t *testing.T) {
			inst, dir := agyTestInstance(t)
			path := agyTestPath(dir, agyTestID, "transcript_full.jsonl")
			outside := filepath.Join(t.TempDir(), "transcript_full.jsonl")
			data := agyTestUser(0, "question") + agyTestAnswer(1, "outside answer")
			agyTestWrite(t, outside, data)
			if kind == "directory symlink" {
				if err := os.MkdirAll(filepath.Dir(filepath.Dir(path)), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Dir(outside), filepath.Dir(path)); err != nil {
					t.Fatal(err)
				}
			} else {
				// An unsafe full copy must not fall through to a readable short copy.
				agyTestWrite(t, agyTestPath(dir, agyTestID, "transcript.jsonl"), data)
				if kind == "file symlink" {
					if err := os.Symlink(outside, path); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := exportContext(inst, ContextExportOptions{}, false); err == nil {
				t.Fatal("export accepted unsafe transcript")
			}
			pane := &ResponseOutput{Content: "pane"}
			got, err := inst.getAntigravityLastResponse(func() (*ResponseOutput, error) {
				return pane, nil
			})
			if err != nil || got != pane {
				t.Fatalf("unsafe transcript supplied a reply: %+v, %v", got, err)
			}
		})
	}
}

func TestAntigravityBoundedReplyScan(t *testing.T) {
	inst, dir := agyTestInstance(t)
	path := agyTestPath(dir, agyTestID, "transcript_full.jsonl")
	agyTestWrite(t, path, agyTestUser(0, "outside the window"))
	f, err := os.OpenFile(path, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	// A sparse prefix makes an accidental whole-file read observable without
	// building a hundreds-of-megabytes fixture in memory.
	if _, err := f.Seek(256<<20, 0); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n" + agyTestAnswer(1, "answer of a very long turn")); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := inst.getAntigravityLastResponse(func() (*ResponseOutput, error) {
		t.Fatal("bounded scan tried to parse the sparse prefix")
		return nil, nil
	})
	// The turn is longer than the ceiling. A newer question would be in the
	// tail, so the newest answer there is still the last reply.
	if err != nil || got == nil || got.Content != "answer of a very long turn" {
		t.Fatalf("lost the answer of a turn longer than the window: %+v, %v", got, err)
	}

	f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	data := agyTestUser(2, "current question") +
		agyTestStep(3, "GENERIC", "DONE", strings.Repeat("x", 1<<20), false) +
		agyTestAnswer(4, "after large tool result")
	if _, err := f.WriteString(data); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err = inst.GetLastResponse()
	if err != nil || got == nil || got.Content != "after large tool result" {
		t.Fatalf("scan did not widen to the current input: %+v, %v", got, err)
	}
}

func TestAntigravityExportProjectionAndHashes(t *testing.T) {
	inst, dir := agyTestInstance(t)
	path := agyTestPath(dir, agyTestID, "transcript_full.jsonl")
	request := "quote </USER_REQUEST>\n<ADDITIONAL_METADATA>example</ADDITIONAL_METADATA>\nthen continue"
	answer := strings.Repeat("世界🙂", 12)
	data := agyTestAnswer(4, answer) +
		agyTestStep(1, "PLANNER_RESPONSE", "DONE", "private-commentary", true) +
		agyTestUser(0, request) +
		agyTestStep(2, "GENERIC", "DONE", "private-tool-output", false) +
		agyTestStep(3, "SYSTEM_MESSAGE", "DONE", "private-system", false)
	agyTestWrite(t, path, data)
	sourceHash := sha256.Sum256([]byte(data))
	full := "User: " + request + "\n\nAssistant: " + answer

	for _, portable := range []bool{false, true} {
		for _, budget := range []int{0, len(full), 17, 7, 4} {
			t.Run(fmt.Sprintf("portable=%t/budget=%d", portable, budget), func(t *testing.T) {
				export, err := exportContext(inst, ContextExportOptions{MaxBytes: budget}, portable)
				if err != nil {
					t.Fatal(err)
				}
				artifact := export.Manifest.Artifact
				want := full
				truncated := budget > 0 && budget < len(full)
				if truncated {
					want = full[len(full)-budget:]
					for len(want) > 0 && !utf8.RuneStart(want[0]) {
						want = want[1:]
					}
				}
				if string(export.Payload) != want || !utf8.Valid(export.Payload) ||
					(budget > 0 && len(export.Payload) > budget) {
					t.Fatalf("wrong UTF-8 tail: got %q, want %q", export.Payload, want)
				}
				if strings.Contains(string(export.Payload), "private-") {
					t.Fatalf("private transcript fields escaped: %q", export.Payload)
				}
				payloadHash := sha256.Sum256(export.Payload)
				if artifact.SourceSHA256 != hex.EncodeToString(sourceHash[:]) ||
					artifact.SourceBytes != int64(len(data)) ||
					artifact.PayloadSHA256 != hex.EncodeToString(payloadHash[:]) ||
					artifact.PayloadBytes != len(export.Payload) ||
					artifact.Truncated != truncated || artifact.Path != path {
					t.Fatalf("wrong artifact: %+v", artifact)
				}
				if export.portable != portable || export.Manifest.Source.SessionID != agyTestID ||
					export.Manifest.Source.InstanceID != inst.ID || export.Manifest.Continuity != "transferred" {
					t.Fatalf("wrong manifest: %+v", export.Manifest)
				}
			})
		}
	}
}

func TestAntigravityExportRefusesAmbiguousOrEmptyInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
	}{
		{"empty", ""},
		{"tools only", agyTestStep(0, "GENERIC", "DONE", "private-tool-output", false)},
		{"commentary only", agyTestStep(0, "PLANNER_RESPONSE", "DONE", "working", true)},
		{"duplicate step", agyTestUser(0, "question") + agyTestAnswer(0, "answer")},
		{"malformed prefix", "broken\n" + agyTestUser(1, "question")},
		{"missing request boundary", strings.Replace(agyTestUser(0, "question"), "USER_REQUEST\\u003e\\n\\u003cADDITIONAL", "X\\u003e\\n\\u003cADDITIONAL", 1)},
		{"overlong line", agyTestUser(0, "question") + strings.Repeat("x", antigravityLineMaxBytes+2) + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, dir := agyTestInstance(t)
			agyTestWrite(t, agyTestPath(dir, agyTestID, "transcript_full.jsonl"), tc.data)
			if _, err := ExportPortableContext(inst, ContextExportOptions{}); err == nil {
				t.Fatal("accepted ambiguous or empty conversation")
			}
		})
	}
}

func TestAntigravityDataDirBehindSymlink(t *testing.T) {
	inst, dir := agyTestInstance(t)
	real := filepath.Join(t.TempDir(), "dotfiles")
	agyTestWrite(t, agyTestPath(real, agyTestID, "transcript_full.jsonl"), agyTestUser(0, "question")+agyTestAnswer(1, "real answer"))
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, dir); err != nil {
		t.Fatal(err)
	}
	if got, err := inst.GetLastResponse(); err != nil || got == nil || got.Content != "real answer" {
		t.Fatalf("linked data directory: %+v, %v", got, err)
	}
	if _, err := ExportPortableContext(inst, ContextExportOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestAntigravityOpenTurnNeverReturnsOlderAnswer(t *testing.T) {
	inst, dir := agyTestInstance(t)
	agyTestWrite(t, agyTestPath(dir, agyTestID, "transcript_full.jsonl"),
		agyTestUser(0, "question")+agyTestAnswer(1, "older answer")+agyTestUser(2, "next question"))
	got, err := inst.GetLastResponseBestEffort()
	// No pane here, so the caller must get an error and not "older answer".
	if err == nil || got != nil {
		t.Fatalf("open turn: %+v, %v", got, err)
	}
}

func TestAntigravityWorkAfterAnswerIsOpen(t *testing.T) {
	truncated := `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + agyTestTime +
		`","content":"next","truncated_fields":["tool_calls"]}` + "\n"
	for name, tc := range map[string]struct {
		after string
		open  bool
	}{
		"tool calls cut from the short copy": {truncated, true},
		"thinking only":                      {agyTestStep(2, "PLANNER_RESPONSE", "DONE", "", false), true},
		"tool result":                        {agyTestStep(2, "GENERIC", "DONE", "result", false), true},
		"tool waiting":                       {agyTestStep(2, "GENERIC", "WAITING", "", false), true},
		"system note":                        {agyTestStep(2, "SYSTEM_MESSAGE", "DONE", "note", false), false},
	} {
		t.Run(name, func(t *testing.T) {
			inst, dir := agyTestInstance(t)
			agyTestWrite(t, agyTestPath(dir, agyTestID, "transcript.jsonl"),
				agyTestUser(0, "question")+agyTestAnswer(1, "interim")+tc.after)
			got, err := inst.GetLastResponse()
			if tc.open {
				if err == nil {
					t.Fatalf("open turn returned %+v", got)
				}
				return
			}
			if err != nil || got.Content != "interim" || got.TranscriptStep != 1 {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

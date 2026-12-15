package session

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// t3code-style portable handoff budget. A handoff is a bounded selection of
// readable conversation history plus structured activity (commands, file
// changes, tool calls, errors). Reasoning, attachments, and raw tool state are
// never copied. The newest request is reserved separately and is never
// truncated.
const (
	DefaultHandoffTokenCap = 16000
	MinHandoffTokenCap     = 1024
	MaxHandoffTokenCap     = 64000
	HandoffMaxByteCap      = 64000

	handoffCommandOutputChars     = 2000
	maxListedOmittedHandoffIDs    = 20
	handoffItemSeparator          = "\n\n"
	handoffSelectedCoverageFormat = "Portable context: selected %d of %d items; omitted %d."
)

type handoffItemKind string

const (
	handoffUser      handoffItemKind = "user_message"
	handoffAssistant handoffItemKind = "assistant_message"
	handoffCommand   handoffItemKind = "command_execution"
	handoffFile      handoffItemKind = "file_change"
	handoffTool      handoffItemKind = "tool_call"
	handoffError     handoffItemKind = "error"
	handoffSummary   handoffItemKind = "summary"
)

// handoffItem is one rendered unit of portable context. It is deliberately
// structured so selection can prioritize conversation turns and outcomes
// without carrying harness-private JSONL or reasoning records.
type handoffItem struct {
	ID       string
	Kind     handoffItemKind
	Role     string
	Name     string
	Text     string
	Output   string
	Status   string
	ExitCode *int
	Files    []string
}

// PortableHandoffSummary describes what a portable handoff carried. It is
// safe to expose in JSON receipts and previews: it contains counts and item
// IDs only, never transferred conversation text.
type PortableHandoffSummary struct {
	Total          int      `json:"total"`
	Selected       int      `json:"selected"`
	Omitted        int      `json:"omitted"`
	BudgetBytes    int      `json:"budget_bytes"`
	OmittedItemIDs []string `json:"omitted_item_ids,omitempty"`
	Truncated      bool     `json:"truncated"`
}

func (it handoffItem) isConversation() bool {
	switch it.Kind {
	case handoffUser, handoffAssistant, handoffSummary, handoffError:
		return true
	default:
		return false
	}
}

func (it *handoffItem) normalize(index int) bool {
	it.Text = strings.TrimSpace(it.Text)
	it.Output = strings.TrimSpace(it.Output)
	it.Name = strings.TrimSpace(it.Name)
	it.Status = strings.TrimSpace(it.Status)
	if it.ID == "" {
		it.ID = fmt.Sprintf("item-%d", index+1)
	}
	if it.Kind == handoffCommand && it.ExitCode == nil {
		if code, ok := parseHandoffExitCode(it.Output); ok {
			it.ExitCode = &code
		}
	}
	if it.Kind == handoffCommand && it.ExitCode != nil && *it.ExitCode != 0 && it.Status == "" {
		it.Status = "error"
	}
	switch it.Kind {
	case handoffUser, handoffAssistant, handoffSummary, handoffError:
		return it.Text != ""
	case handoffCommand:
		return it.Text != ""
	case handoffFile:
		cleaned := it.Files[:0]
		for _, file := range it.Files {
			if file = strings.TrimSpace(file); file != "" {
				cleaned = append(cleaned, file)
			}
		}
		it.Files = cleaned
		return it.Text != "" || len(it.Files) != 0
	case handoffTool:
		return it.Name != "" || it.Text != ""
	default:
		return it.Text != ""
	}
}

func (it handoffItem) render() string {
	switch it.Kind {
	case handoffUser:
		return "[USER]\n" + it.Text
	case handoffAssistant:
		return "[ASSISTANT]\n" + it.Text
	case handoffSummary:
		return "[SUMMARY]\n" + it.Text
	case handoffError:
		return "[ERROR]\n" + it.Text
	case handoffFile:
		files := it.Files
		if len(files) == 0 && it.Text != "" {
			files = []string{it.Text}
		}
		return "[FILE CHANGE]\n" + strings.Join(files, ", ")
	case handoffTool:
		name := it.Name
		if name == "" {
			name = "tool"
		}
		body := "[TOOL " + name + "]"
		if it.Text != "" {
			body += "\n" + compactHandoffInput(it.Text, 1000)
		}
		if it.Status != "" && it.Status != "completed" && it.Status != "success" {
			body += "\nStatus: " + it.Status
		}
		return body
	case handoffCommand:
		var b strings.Builder
		b.WriteString("[COMMAND]\n")
		b.WriteString(it.Text)
		b.WriteString("\nExit code: ")
		if it.ExitCode != nil {
			b.WriteString(strconv.Itoa(*it.ExitCode))
		} else {
			b.WriteString("unknown")
		}
		if it.Status != "" && it.Status != "success" && it.Status != "completed" {
			b.WriteString("\nStatus: ")
			b.WriteString(it.Status)
		}
		if it.Output != "" {
			b.WriteString("\n")
			b.WriteString(boundedHandoffOutput(it.Output))
		}
		return b.String()
	default:
		return "[" + strings.ToUpper(string(it.Kind)) + "]\n" + it.Text
	}
}

func compactHandoffInput(text string, maxBytes int) string {
	text = strings.Join(strings.Fields(text), " ")
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}
	// Input summaries are diagnostic context, not display text; still cut on a
	// valid UTF-8 boundary so the prompt never carries invalid bytes.
	cut := maxBytes - len("…")
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8StartByte(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

func utf8StartByte(b byte) bool { return b&0xc0 != 0x80 }

func boundedHandoffOutput(output string) string {
	output = strings.TrimSpace(output)
	if len(output) <= handoffCommandOutputChars {
		return output
	}
	keep := output[len(output)-handoffCommandOutputChars:]
	for len(keep) > 0 && !utf8StartByte(keep[0]) {
		keep = keep[1:]
	}
	return "[truncated]\n" + strings.TrimPrefix(keep, "\n")
}

var handoffExitCodeRE = regexp.MustCompile(`(?m)(?:^|\n)(?:Exit code|exit status|exited with status)[: ]+(-?\d+)`)

func parseHandoffExitCode(output string) (int, bool) {
	m := handoffExitCodeRE.FindStringSubmatch(output)
	if len(m) != 2 {
		return 0, false
	}
	code, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return code, true
}

func handoffCoverage(selected, total, omitted int, omittedIDs []string, wide bool) string {
	noun := func(count int, one, many string) string {
		if count == 1 && !wide {
			return one
		}
		return many
	}
	var b strings.Builder
	fmt.Fprintf(&b, handoffSelectedCoverageFormat, selected, total, omitted)
	if len(omittedIDs) != 0 {
		fmt.Fprintf(&b, " Omitted item IDs, newest last: %s.", strings.Join(omittedIDs, ", "))
		unlisted := omitted - len(omittedIDs)
		if unlisted > 0 {
			fmt.Fprintf(&b, " %d older omitted %s not listed.", unlisted, noun(unlisted, "item is", "items are"))
		}
	}
	b.WriteString(" Context only; not a new request. Files, tool state and reasoning are not replayed.")
	return b.String()
}

// selectHandoffItems mirrors t3code's handoff selection priorities:
//  1. the latest user message and latest assistant message (the recent turn),
//  2. the original request (first user message),
//  3. the latest activity/outcome (command, tool, file change),
//  4. the latest file change,
//  5. remaining conversation turns newest-first,
//  6. all remaining activity newest-first.
//
// Selected items are never partially truncated; omitted items are referenced
// by ID so the new provider knows history exists without guessing that the
// selection was the whole conversation.
func selectHandoffItems(items []handoffItem, budget int) ([]handoffItem, PortableHandoffSummary, string) {
	normalized := make([]handoffItem, 0, len(items))
	seenIDs := make(map[string]bool)
	for i := range items {
		item := items[i]
		if !item.normalize(len(normalized)) {
			continue
		}
		if seenIDs[item.ID] {
			item.ID = fmt.Sprintf("%s-%d", item.ID, len(normalized)+1)
		}
		seenIDs[item.ID] = true
		normalized = append(normalized, item)
	}
	total := len(normalized)
	summary := PortableHandoffSummary{Total: total, BudgetBytes: budget}
	if total == 0 {
		return nil, summary, ""
	}
	if budget < 0 {
		budget = 0
	}

	// Reserve room for the widest coverage text (including omitted IDs capped
	// at an eighth of the budget, matching t3code's reservation rule).
	widest := make([]string, 0, len(normalized))
	for _, item := range normalized {
		widest = append(widest, item.ID)
	}
	sort.SliceStable(widest, func(i, j int) bool { return len(widest[i]) > len(widest[j]) })
	if len(widest) > maxListedOmittedHandoffIDs {
		widest = widest[:maxListedOmittedHandoffIDs]
	}
	for len(widest) > 0 {
		probe := handoffCoverage(total, total, total, widest, true)
		if len(probe) <= budget/8 {
			break
		}
		widest = widest[:len(widest)-1]
	}
	reservedCoverage := handoffCoverage(total, total, total, widest, true)
	remaining := budget - len(reservedCoverage) - len(handoffItemSeparator)
	if remaining < 0 {
		remaining = budget
	}
	selected := make(map[int]bool)
	used := 0
	tryAdd := func(index int) {
		if index < 0 || index >= total || selected[index] {
			return
		}
		cost := len(normalized[index].render())
		if len(selected) > 0 {
			cost += len(handoffItemSeparator)
		}
		if cost > remaining-used {
			return
		}
		selected[index] = true
		used += cost
	}
	findLast := func(match func(handoffItem) bool) int {
		for i := total - 1; i >= 0; i-- {
			if match(normalized[i]) {
				return i
			}
		}
		return -1
	}
	findFirst := func(match func(handoffItem) bool) int {
		for i := 0; i < total; i++ {
			if match(normalized[i]) {
				return i
			}
		}
		return -1
	}
	tryAdd(findLast(func(it handoffItem) bool { return it.Kind == handoffUser }))
	tryAdd(findLast(func(it handoffItem) bool { return it.Kind == handoffAssistant }))
	tryAdd(findFirst(func(it handoffItem) bool { return it.Kind == handoffUser }))
	tryAdd(findLast(func(it handoffItem) bool { return !it.isConversation() }))
	tryAdd(findLast(func(it handoffItem) bool { return it.Kind == handoffFile }))
	for i := total - 1; i >= 0; i-- {
		if normalized[i].isConversation() {
			tryAdd(i)
		}
	}
	for i := total - 1; i >= 0; i-- {
		tryAdd(i)
	}

	chosen := make([]handoffItem, 0, len(selected))
	omittedIDs := make([]string, 0, total-len(selected))
	for i := range normalized {
		if selected[i] {
			chosen = append(chosen, normalized[i])
		} else {
			omittedIDs = append(omittedIDs, normalized[i].ID)
		}
	}
	listed := omittedIDs
	if len(listed) > maxListedOmittedHandoffIDs {
		listed = listed[len(listed)-maxListedOmittedHandoffIDs:]
	}
	summary.Selected = len(chosen)
	summary.Omitted = total - len(chosen)
	summary.Truncated = summary.Omitted > 0
	summary.OmittedItemIDs = append([]string(nil), listed...)

	// Compose the shortest coverage that fits while keeping every selected
	// item intact. With the normal budget the full coverage is retained.
	variants := []string{
		handoffCoverage(len(chosen), total, summary.Omitted, listed, false),
		handoffCoverage(len(chosen), total, summary.Omitted, nil, false),
		fmt.Sprintf(handoffSelectedCoverageFormat, len(chosen), total, summary.Omitted),
		"",
	}
	coverage := variants[len(variants)-1]
	for _, candidate := range variants {
		sample := renderHandoffChosen(chosen, candidate)
		if len(sample) <= budget {
			coverage = candidate
			break
		}
	}
	if len(chosen) == 0 {
		// Keep the full coverage even when budget is smaller than it, so an
		// all-omitted handoff still explains the omission instead of emitting
		// an empty prompt.
		coverage = variants[0]
	}
	return chosen, summary, coverage
}

func renderHandoffChosen(chosen []handoffItem, coverage string) string {
	parts := make([]string, 0, len(chosen)+1)
	if coverage != "" {
		parts = append(parts, coverage)
	}
	for _, item := range chosen {
		parts = append(parts, item.render())
	}
	return strings.Join(parts, handoffItemSeparator)
}

// renderPortableHandoff builds the bounded portable context payload for items.
// It returns ok=false when there is no readable item at all, which is the
// caller's signal to refuse creating a blank target.
func renderPortableHandoff(items []handoffItem, maxBytes int, currentPrompt string) (string, PortableHandoffSummary, bool) {
	if maxBytes <= 0 {
		maxBytes = DefaultHandoffMaxChars
	}
	promptBytes := len(continuationPromptBlock(currentPrompt))
	historyBudget := maxBytes - promptBytes
	if historyBudget < 0 {
		historyBudget = 0
	}
	chosen, summary, coverage := selectHandoffItems(items, historyBudget)
	if summary.Total == 0 {
		return "", summary, false
	}
	summary.BudgetBytes = maxBytes
	return renderHandoffChosen(chosen, coverage), summary, true
}

func continuationPromptBlock(prompt string) string {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return ""
	}
	return "The user's next request is below. Continue the session from the transferred context and act on this request. It has not been shortened.\nUser message:\n" + prompt
}

// HandoffByteBudgetFromTokens applies t3code's token cap range and byte cap.
func HandoffByteBudgetFromTokens(tokenCap int) int {
	if tokenCap < MinHandoffTokenCap {
		tokenCap = MinHandoffTokenCap
	}
	if tokenCap > MaxHandoffTokenCap {
		tokenCap = MaxHandoffTokenCap
	}
	budget := tokenCap * 4
	if budget > HandoffMaxByteCap {
		budget = HandoffMaxByteCap
	}
	return budget
}

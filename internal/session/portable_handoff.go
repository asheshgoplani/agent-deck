package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// t3code-style portable handoff budget. A handoff is a bounded selection of
// readable conversation history plus structured activity (commands, file
// changes, tool calls, errors). Reasoning, attachments, tool output by default,
// and raw tool state are never copied. The newest request is reserved
// separately and is never truncated.
const (
	DefaultHandoffTokenCap = 16000
	MinHandoffTokenCap     = 1024
	MaxHandoffTokenCap     = 64000
	HandoffMaxByteCap      = 64000

	handoffCommandOutputChars     = 2000
	maxListedOmittedHandoffIDs    = 20
	maxHandoffItemIDBytes         = 64
	minSharedHandoffTurnBytes     = 256
	handoffItemSeparator          = "\n\n"
	handoffSelectedCoverageFormat = "Portable context: selected %d of %d items; omitted %d."
	handoffTruncatedMarker        = "\n[truncated]"
)

var (
	// ErrNoReadableHandoffConversation means a source artifact had only tool
	// activity or metadata, with no user/assistant turn to carry over.
	ErrNoReadableHandoffConversation = errors.New("exact context artifact has no readable user or assistant text; refusing to create a target from non-conversation or unknown records")
	// ErrHandoffBudgetTooSmall means the byte budget cannot carry any readable
	// conversation turn even after truncating the newest one.
	ErrHandoffBudgetTooSmall = errors.New("portable handoff budget is too small to carry a readable conversation")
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
	ID        string
	Kind      handoffItemKind
	Role      string
	Name      string
	Text      string
	Output    string
	Status    string
	ExitCode  *int
	Files     []string
	Truncated bool
}

// PortableHandoffOptions controls portable handoff rendering.
type PortableHandoffOptions struct {
	MaxBytes          int
	CurrentPrompt     string
	IncludeToolOutput bool
}

// PortableHandoffSummary describes what a portable handoff carried. It is
// safe to expose in JSON receipts and previews: it contains counts and item
// IDs only, never transferred conversation text.
type PortableHandoffSummary struct {
	Total              int      `json:"total"`
	Selected           int      `json:"selected"`
	Omitted            int      `json:"omitted"`
	BudgetBytes        int      `json:"budget_bytes"`
	OmittedItemIDs     []string `json:"omitted_item_ids,omitempty"`
	Truncated          bool     `json:"truncated"`
	ToolOutputIncluded bool     `json:"tool_output_included,omitempty"`
}

func (it handoffItem) isConversation() bool {
	switch it.Kind {
	case handoffUser, handoffAssistant, handoffSummary, handoffError:
		return true
	default:
		return false
	}
}

func (it handoffItem) isTurn() bool {
	return it.Kind == handoffUser || it.Kind == handoffAssistant
}

func (it *handoffItem) normalize() bool {
	it.Text = strings.TrimSpace(it.Text)
	it.Output = strings.TrimSpace(it.Output)
	it.Name = strings.TrimSpace(it.Name)
	it.Status = strings.TrimSpace(it.Status)
	if it.Kind == handoffCommand && it.ExitCode == nil {
		if code, ok := parseHandoffExitCode(it.Output); ok {
			it.ExitCode = &code
		}
	}
	if it.Kind == handoffCommand && it.ExitCode != nil && *it.ExitCode != 0 && it.Status == "" {
		it.Status = "error"
	}
	switch it.Kind {
	case handoffUser, handoffAssistant, handoffSummary:
		it.Text = redactHandoffConversation(it.Text)
		return it.Text != ""
	case handoffError:
		it.Text = redactHandoffSecrets(it.Text)
		return it.Text != ""
	case handoffCommand:
		it.Text = redactHandoffSecrets(it.Text)
		it.Output = redactHandoffSecrets(it.Output)
		return it.Text != ""
	case handoffTool:
		it.Text = redactHandoffSecrets(it.Text)
		it.Output = redactHandoffSecrets(it.Output)
		return it.Name != "" || it.Text != ""
	case handoffFile:
		// With no recognizable path, Text is the raw tool input.
		it.Text = redactHandoffSecrets(it.Text)
		it.Output = redactHandoffSecrets(it.Output)
		cleaned := it.Files[:0]
		for _, file := range it.Files {
			if file = strings.TrimSpace(file); file != "" {
				cleaned = append(cleaned, redactHandoffSecrets(file))
			}
		}
		it.Files = cleaned
		return it.Text != "" || len(it.Files) != 0
	default:
		return it.Text != ""
	}
}

func (it handoffItem) render(includeToolOutput bool) string {
	switch it.Kind {
	case handoffUser:
		return "[USER]\n" + neutralizeHandoffLines(it.Text) + truncatedSuffix(it.Truncated)
	case handoffAssistant:
		return "[ASSISTANT]\n" + neutralizeHandoffLines(it.Text) + truncatedSuffix(it.Truncated)
	case handoffSummary:
		return "[SUMMARY]\n" + neutralizeHandoffLines(it.Text)
	case handoffError:
		return "[ERROR]\n" + neutralizeHandoffLines(redactHandoffSecrets(it.Text))
	case handoffFile, handoffTool:
		var body string
		if it.Kind == handoffFile {
			files := it.Files
			if len(files) == 0 && it.Text != "" {
				files = []string{it.Text}
			}
			body = "[FILE CHANGE]\n" + neutralizeHandoffLines(strings.Join(files, ", "))
		} else {
			name := it.Name
			if name == "" {
				name = "tool"
			}
			body = "[TOOL " + neutralizeHandoffLines(name) + "]"
			if it.Text != "" {
				body += "\n" + neutralizeHandoffLines(redactHandoffSecrets(compactHandoffInput(it.Text, 1000)))
			}
		}
		if it.Status != "" && it.Status != "completed" && it.Status != "success" {
			body += "\nStatus: " + neutralizeHandoffLines(it.Status)
		}
		if includeToolOutput && it.Output != "" {
			body += "\n[output]\n" + neutralizeHandoffLines(boundedHandoffOutput(redactHandoffSecrets(it.Output)))
		}
		return body
	case handoffCommand:
		var b strings.Builder
		b.WriteString("[COMMAND]\n")
		b.WriteString(neutralizeHandoffLines(redactHandoffSecrets(it.Text)))
		b.WriteString("\nExit code: ")
		if it.ExitCode != nil {
			b.WriteString(strconv.Itoa(*it.ExitCode))
		} else {
			b.WriteString("unknown")
		}
		if it.Status != "" && it.Status != "success" && it.Status != "completed" {
			b.WriteString("\nStatus: ")
			b.WriteString(neutralizeHandoffLines(it.Status))
		}
		if includeToolOutput && it.Output != "" {
			b.WriteString("\n")
			b.WriteString(neutralizeHandoffLines(boundedHandoffOutput(redactHandoffSecrets(it.Output))))
		}
		return b.String()
	default:
		return "[" + strings.ToUpper(string(it.Kind)) + "]\n" + neutralizeHandoffLines(it.Text)
	}
}

func truncatedSuffix(truncated bool) string {
	if truncated {
		return handoffTruncatedMarker
	}
	return ""
}

func compactHandoffInput(text string, maxBytes int) string {
	// Cutting a URI before its @ can hide the password from the later
	// normalization pass. Scrub the complete input while it is still intact.
	text = redactHandoffSecrets(text)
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

var handoffProtectedLineRE = regexp.MustCompile(`(?i)^\[(?:user|assistant|command|file change|summary|error|tool[^\]]*)\]$`)

// neutralizeHandoffLines prefixes line-leading framing/role markers inside
// transferred content so tool output or a quoted message cannot close the
// handoff frame or impersonate a role/status line.
func neutralizeHandoffLines(text string) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		harmful := strings.HasPrefix(lower, "--- begin transferred context") ||
			strings.HasPrefix(lower, "--- end transferred context") ||
			strings.HasPrefix(lower, "--- begin agentdeck handoff") ||
			strings.HasPrefix(lower, "--- end agentdeck handoff") ||
			strings.HasPrefix(lower, "act on the following request") ||
			strings.HasPrefix(lower, "the user's next request is below") ||
			strings.HasPrefix(lower, "user message:") ||
			strings.HasPrefix(lower, "exit code:") ||
			strings.HasPrefix(lower, "status:") ||
			handoffProtectedLineRE.MatchString(trimmed)
		if harmful {
			lines[i] = "quoted: " + line
		}
	}
	return strings.Join(lines, "\n")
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

func prepareHandoffItems(items []handoffItem) ([]handoffItem, bool) {
	normalized := make([]handoffItem, 0, len(items))
	for i := range items {
		item := items[i]
		if !item.normalize() {
			continue
		}
		item.ID = capHandoffItemID(item.ID)
		normalized = append(normalized, item)
	}
	reserved := make(map[string]bool, len(normalized))
	for _, item := range normalized {
		if item.ID != "" {
			reserved[item.ID] = true
		}
	}
	used := make(map[string]bool, len(normalized))
	nextSuffix := make(map[string]int)
	for i := range normalized {
		explicit := normalized[i].ID != ""
		base := normalized[i].ID
		if base == "" {
			base = fmt.Sprintf("item-%d", i+1)
		}
		candidate := base
		if used[candidate] || (!explicit && reserved[candidate]) {
			for n := max(2, nextSuffix[base]); ; n++ {
				suffix := fmt.Sprintf("~%d", n)
				next := base[:min(len(base), maxHandoffItemIDBytes-len(suffix))] + suffix
				if !used[next] && !reserved[next] {
					candidate = next
					nextSuffix[base] = n + 1
					break
				}
			}
		}
		normalized[i].ID = candidate
		used[candidate] = true
	}
	hasConversation := false
	for _, item := range normalized {
		if item.isTurn() && strings.TrimSpace(item.Text) != "" {
			hasConversation = true
			break
		}
	}
	return normalized, hasConversation
}

var handoffSafeIDRE = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

func capHandoffItemID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if len(id) <= maxHandoffItemIDBytes && handoffSafeIDRE.MatchString(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	prefix := make([]byte, 0, 40)
	for i := 0; i < len(id) && len(prefix) < 40; i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' || c == ':' {
			prefix = append(prefix, c)
		} else {
			break
		}
	}
	if len(prefix) == 0 {
		prefix = []byte("item")
	}
	return string(prefix) + "~" + hex.EncodeToString(sum[:4])
}

func itemRenderCost(item handoffItem, includeToolOutput bool) int {
	return len(item.render(includeToolOutput))
}

// truncatedHandoffTurn shortens a turn until it renders within available bytes.
// Rendering can grow the text (neutralizeHandoffLines prefixes some lines), so
// the cut is scaled down by the measured growth until the result fits.
func truncatedHandoffTurn(item handoffItem, available int, includeToolOutput bool) (handoffItem, bool) {
	if !item.isTurn() || available <= 0 {
		return handoffItem{}, false
	}
	item.Truncated = true
	full := item.Text
	item.Text = ""
	room := available - itemRenderCost(item, includeToolOutput)
	for keep := min(room, len(full)); keep > 0; {
		item.Text = strings.TrimSpace(truncateValidUTF8(full, keep))
		if item.Text == "" {
			break
		}
		cost := itemRenderCost(item, includeToolOutput)
		if cost <= available {
			return item, true
		}
		keep = min(keep-1, keep*room/(cost-(available-room)))
	}
	return handoffItem{}, false
}

func truncateValidUTF8(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	cut := maxBytes
	for cut > 0 && !utf8StartByte(text[cut]) {
		cut--
	}
	return text[:cut]
}

// selectHandoffItemsWithOptions mirrors t3code's handoff selection priorities:
//  1. the latest user message and latest assistant message (the recent turn),
//  2. the original request (first user message),
//  3. the latest command,
//  4. the latest file change,
//  5. remaining conversation turns newest-first,
//  6. all remaining activity newest-first.
//
// An oversized newest user/assistant turn is truncated (marked [truncated])
// instead of being dropped whole. Every rendered payload is bounded by budget.
func selectHandoffItemsWithOptions(items []handoffItem, budget int, includeToolOutput bool) ([]handoffItem, PortableHandoffSummary, string, error) {
	normalized, hasConversation := prepareHandoffItems(items)
	total := len(normalized)
	summary := PortableHandoffSummary{Total: total, BudgetBytes: budget, ToolOutputIncluded: includeToolOutput}
	if !hasConversation {
		return nil, summary, "", ErrNoReadableHandoffConversation
	}
	if budget < 0 {
		budget = 0
	}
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
	if len(reservedCoverage)+len(handoffItemSeparator) > budget/2 {
		reservedCoverage = ""
	}
	remaining := budget - len(reservedCoverage)
	if reservedCoverage != "" {
		remaining -= len(handoffItemSeparator)
	}
	if remaining < 0 {
		remaining = budget
	}
	selected := make(map[int]bool)
	used := 0
	tryAdd := func(index int) bool {
		if index < 0 || index >= total || selected[index] {
			return false
		}
		cost := itemRenderCost(normalized[index], includeToolOutput)
		if len(selected) > 0 {
			cost += len(handoffItemSeparator)
		}
		if cost > remaining-used {
			return false
		}
		selected[index] = true
		used += cost
		return true
	}
	tryAddTruncated := func(index, limit int) bool {
		if index < 0 || index >= total || selected[index] || !normalized[index].isTurn() {
			return false
		}
		separator := 0
		if len(selected) > 0 {
			separator = len(handoffItemSeparator)
		}
		available := min(remaining-used-separator, limit)
		truncated, ok := truncatedHandoffTurn(normalized[index], available, includeToolOutput)
		if !ok {
			return false
		}
		cost := itemRenderCost(truncated, includeToolOutput) + separator
		if cost > remaining-used {
			return false
		}
		normalized[index] = truncated
		selected[index] = true
		used += cost
		return true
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
	newestTurn := findLast(func(it handoffItem) bool { return it.isTurn() })
	// The newest exchange comes first. When both of its turns do not fit whole,
	// each is entitled to half the room and what one leaves goes to the other,
	// so a long answer cannot push out the request it answers or the reverse.
	lastUser := findLast(func(it handoffItem) bool { return it.Kind == handoffUser })
	lastAssistant := findLast(func(it handoffItem) bool { return it.Kind == handoffAssistant })
	exchange := []int{lastUser, lastAssistant}
	if lastUser >= 0 && lastAssistant >= 0 {
		userCost := itemRenderCost(normalized[lastUser], includeToolOutput)
		if itemRenderCost(normalized[lastAssistant], includeToolOutput) < userCost {
			exchange = []int{lastAssistant, lastUser}
		}
	}
	for position, index := range exchange {
		limit := remaining
		if position == 0 && exchange[0] >= 0 && exchange[1] >= 0 {
			limit = (remaining - len(handoffItemSeparator)) / 2
			if limit < minSharedHandoffTurnBytes { // too small to share
				if index != newestTurn {
					continue
				}
				limit = remaining
			}
		}
		if index >= 0 && itemRenderCost(normalized[index], includeToolOutput) <= limit && tryAdd(index) {
			continue
		}
		tryAddTruncated(index, limit)
	}
	tryAdd(findFirst(func(it handoffItem) bool { return it.Kind == handoffUser }))
	tryAdd(findLast(func(it handoffItem) bool { return it.Kind == handoffCommand }))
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
	chosenHasConversation := false
	truncatedAny := false
	omittedIDs := make([]string, 0, total-len(selected))
	for i := range normalized {
		if selected[i] {
			chosen = append(chosen, normalized[i])
			if normalized[i].isTurn() && strings.TrimSpace(normalized[i].Text) != "" {
				chosenHasConversation = true
			}
			if normalized[i].Truncated {
				truncatedAny = true
			}
		} else {
			omittedIDs = append(omittedIDs, normalized[i].ID)
		}
	}
	if !chosenHasConversation {
		return nil, summary, "", ErrHandoffBudgetTooSmall
	}
	listed := omittedIDs
	if len(listed) > maxListedOmittedHandoffIDs {
		listed = listed[len(listed)-maxListedOmittedHandoffIDs:]
	}
	summary.Selected = len(chosen)
	summary.Omitted = total - len(chosen)
	summary.Truncated = summary.Omitted > 0 || truncatedAny
	summary.OmittedItemIDs = append([]string(nil), listed...)

	variants := []string{
		handoffCoverage(len(chosen), total, summary.Omitted, listed, false),
		handoffCoverage(len(chosen), total, summary.Omitted, nil, false),
		fmt.Sprintf(handoffSelectedCoverageFormat, len(chosen), total, summary.Omitted),
		"",
	}
	coverage := ""
	chosenPayload := ""
	for _, candidate := range variants {
		sample := renderHandoffChosen(chosen, candidate, includeToolOutput)
		if len(sample) <= budget {
			coverage = candidate
			chosenPayload = sample
			break
		}
	}
	if chosenPayload == "" {
		return nil, summary, "", fmt.Errorf("%w: no payload fits within %d bytes", ErrHandoffBudgetTooSmall, budget)
	}
	return chosen, summary, coverage, nil
}

func renderHandoffChosen(chosen []handoffItem, coverage string, includeToolOutput bool) string {
	parts := make([]string, 0, len(chosen)+1)
	if coverage != "" {
		parts = append(parts, coverage)
	}
	for _, item := range chosen {
		parts = append(parts, item.render(includeToolOutput))
	}
	return strings.Join(parts, handoffItemSeparator)
}

// renderPortableHandoffWithOptions builds the bounded portable context payload
// for items and enforces the byte budget on the whole history payload.
func renderPortableHandoffWithOptions(items []handoffItem, opts PortableHandoffOptions) (string, PortableHandoffSummary, error) {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultHandoffMaxChars
	}
	promptBytes := len(continuationPromptBlock(opts.CurrentPrompt))
	historyBudget := maxBytes - promptBytes
	if historyBudget <= 0 {
		summary := PortableHandoffSummary{Total: len(items), BudgetBytes: maxBytes, ToolOutputIncluded: opts.IncludeToolOutput}
		return "", summary, fmt.Errorf("%w: %d-byte budget leaves no room after the continuation request", ErrHandoffBudgetTooSmall, maxBytes)
	}
	chosen, summary, coverage, err := selectHandoffItemsWithOptions(items, historyBudget, opts.IncludeToolOutput)
	if err != nil {
		return "", summary, err
	}
	payload := renderHandoffChosen(chosen, coverage, opts.IncludeToolOutput)
	if len(payload) > historyBudget {
		return "", summary, fmt.Errorf("%w: payload %d bytes exceeds budget %d", ErrHandoffBudgetTooSmall, len(payload), historyBudget)
	}
	summary.BudgetBytes = maxBytes
	return payload, summary, nil
}

// selectHandoffItems is the legacy wrapper for tests.
func selectHandoffItems(items []handoffItem, budget int) ([]handoffItem, PortableHandoffSummary, string) {
	chosen, summary, coverage, err := selectHandoffItemsWithOptions(items, budget, false)
	if err != nil {
		return nil, summary, ""
	}
	return chosen, summary, coverage
}

func continuationPromptBlock(prompt string) string {
	if strings.TrimSpace(prompt) == "" {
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

// handoffRequestFingerprint hashes the continuation request and rendering
// options without persisting the prompt text in journals or previews.
func handoffRequestFingerprint(prompt string, includeToolOutput bool, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = DefaultHandoffMaxChars
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("v2\x00%d\x00%t\x00%s", maxBytes, includeToolOutput, prompt)))
	return hex.EncodeToString(sum[:])
}

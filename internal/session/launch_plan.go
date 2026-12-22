package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/asheshgoplani/agent-deck/internal/shellwords"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// FreshTargetLaunchOptions describes the target binding for a cross-harness
// context transfer. It contains configuration metadata only; it never accepts
// credentials or source process state.
type FreshTargetLaunchOptions struct {
	TargetHarness     string
	TargetAccount     string
	TargetAccountHome string
	TargetInstanceID  string
	TargetTitle       string
	TargetGroupPath   string
	TargetProjectPath string
	// CurrentPrompt is the user's next request. It is appended unchanged after
	// the transferred context and reserved from the history budget.
	CurrentPrompt string
	// IncludeToolOutput opts into including redacted command/tool output tails.
	IncludeToolOutput bool
	// MaxBytes is retained for the journal request fingerprint.
	MaxBytes int
}

// FreshTargetIdentity is the stable identity assigned to the new target. The
// target identity is intentionally different from the source identity: a
// transferred context is never represented as a resumed source session.
type FreshTargetIdentity struct {
	InstanceID        string `json:"instance_id"`
	Tool              string `json:"tool"`
	SessionID         string `json:"session_id,omitempty"`
	NativeSessionPath string `json:"native_session_path,omitempty"`
	Account           string `json:"account,omitempty"`
	ProjectPath       string `json:"project_path"`
	Title             string `json:"title"`
	GroupPath         string `json:"group_path,omitempty"`
}

// FreshTargetLaunchPlan is a read-only, plan-only description of how a fresh
// target could receive an exported context. NativeArgs and Environment use
// only target-native flags and non-secret account bindings. Prompt contains
// the bounded transferred context in memory and is deliberately excluded from
// JSON serialization; callers must not persist it in journals or logs.
type FreshTargetLaunchPlan struct {
	Version        int                     `json:"version"`
	Source         ContextSourceIdentity   `json:"source"`
	SourceArtifact ContextArtifact         `json:"source_artifact"`
	Target         FreshTargetIdentity     `json:"target"`
	Continuity     string                  `json:"continuity"`
	Handoff        *PortableHandoffSummary `json:"handoff,omitempty"`
	TargetHome     string                  `json:"target_home,omitempty"`
	SessionDir     string                  `json:"session_dir,omitempty"`
	NativeCommand  string                  `json:"native_command"`
	NativeArgs     []string                `json:"native_args"`
	// TargetCommand is the launcher name stored on the target row ("claude",
	// "opencode2"); restarts resolve it through config like any session's.
	TargetCommand string `json:"target_command,omitempty"`
	// PromptDelivery selects how the bounded prompt reaches the target CLI.
	// Empty means it is appended as the final positional argument. "pane"
	// launches the fresh target and types the prompt once its pane is ready
	// (used by TUIs without a verified initial-prompt argument).
	PromptDelivery string `json:"prompt_delivery,omitempty"`
	// PromptFlag is the option that takes the prompt argument, "" when the
	// harness takes it as a positional argument.
	PromptFlag   string            `json:"prompt_flag,omitempty"`
	Environment  map[string]string `json:"environment,omitempty"`
	SourceBytes  int64             `json:"source_bytes"`
	PayloadBytes int               `json:"payload_bytes"`
	Truncated    bool              `json:"truncated"`
	// Prompt is only used while an executor creates the private handoff file;
	// it is never serialized into a journal or command line.
	Prompt        []byte         `json:"-"`
	PayloadPath   string         `json:"-"`
	PayloadSHA256 string         `json:"-"`
	Fidelity      SwitchFidelity `json:"fidelity"`
	// Cautions are the plan-specific part of Fidelity.Exclusions; previews show
	// them next to the generic disclosure.
	Cautions             []string `json:"cautions,omitempty"`
	Executable           bool     `json:"executable"`
	Ready                bool     `json:"ready"`
	RemainingIntegration []string `json:"remaining_integration"`

	// CurrentPrompt and IncludeToolOutput are request inputs kept off JSON.
	CurrentPrompt     string `json:"-"`
	IncludeToolOutput bool   `json:"-"`
	MaxBytes          int    `json:"-"`
	// RequestHash identifies the continuation/render request for journal
	// recovery without persisting the prompt text.
	RequestHash string `json:"-"`
	// journalOperationID pins a recovered plan to its existing journal path.
	journalOperationID string
}

// BuildFreshTargetLaunchPlan constructs a fresh-target launch plan from an
// already exact-ID exported context. Every built-in agent harness can be a
// source and a target; Claude and Codex also retain their native same-harness
// account path. It performs no writes, lifecycle operations, credential
// access, or registry mutation.
//
// The returned plan is intentionally not executable by itself. Creating and
// persisting a distinct target Instance, starting its process, and observing a
// target-native identity/readiness event are owned by ExecuteCrossHarnessSwitch.
func BuildFreshTargetLaunchPlan(export *ContextExport, opts FreshTargetLaunchOptions) (*FreshTargetLaunchPlan, error) {
	if export == nil {
		return nil, fmt.Errorf("context export is nil")
	}
	source := export.Manifest.Source
	sourceHarness := canonicalPortableSourceHarness(source.Tool)
	requestedTarget := strings.ToLower(strings.TrimSpace(opts.TargetHarness))
	targetHarness := canonicalSwitchHarness(requestedTarget)
	if sourceHarness == "" {
		return nil, fmt.Errorf("unsupported source harness %q", source.Tool)
	}
	if targetHarness == "" {
		return nil, fmt.Errorf("unsupported target harness %q", opts.TargetHarness)
	}
	if strings.TrimSpace(source.SessionID) == "" {
		return nil, fmt.Errorf("source context has no exact session ID")
	}
	if len(export.Payload) == 0 {
		return nil, fmt.Errorf("source context payload is empty")
	}
	if export.Manifest.Continuity != "native" {
		return nil, fmt.Errorf("source context must be an exact native export")
	}

	account := strings.TrimSpace(opts.TargetAccount)
	if targetHarness == "pi" && account != "" {
		return nil, fmt.Errorf("Pi does not support named accounts; target account %q is unsupported (use the Pi default)", account)
	}
	if account != "" && targetAccountHomeHarness(targetHarness) && strings.TrimSpace(opts.TargetAccountHome) == "" {
		return nil, fmt.Errorf("target %s account %q has no configured home binding", targetHarness, account)
	}
	commandKey := targetHarness
	if CanonicalToolName(requestedTarget) == "opencode" && requestedTarget == "opencode2" {
		commandKey = "opencode2"
	}
	launcher, err := resolveTargetHarnessLauncher(commandKey)
	if err != nil {
		return nil, fmt.Errorf("resolve target harness %q command: %w", opts.TargetHarness, err)
	}

	project := strings.TrimSpace(opts.TargetProjectPath)
	if project == "" {
		project = strings.TrimSpace(source.WorkingDir)
	}
	if project == "" {
		project = strings.TrimSpace(source.ProjectPath)
	}
	if project == "" {
		return nil, fmt.Errorf("source context has no project path for target cwd")
	}
	targetID := strings.TrimSpace(opts.TargetInstanceID)
	if targetID == "" {
		targetID = stableTransferInstanceID(source, targetHarness, account)
	}
	if targetID == source.InstanceID && targetID != "" {
		return nil, fmt.Errorf("target instance identity must differ from source instance %q", source.InstanceID)
	}
	title := strings.TrimSpace(opts.TargetTitle)
	if title == "" {
		title = source.Title
	}
	if title == "" {
		title = "transferred-" + targetID
	}
	group := strings.TrimSpace(opts.TargetGroupPath)
	if group == "" {
		group = source.GroupPath
	}

	targetSessionID := ""
	if targetHarness == "claude" {
		targetSessionID = stableTransferSessionID(source, targetHarness, account)
	}
	plan := &FreshTargetLaunchPlan{
		Version:        1,
		Source:         source,
		SourceArtifact: export.Manifest.Artifact,
		Target: FreshTargetIdentity{
			InstanceID:  targetID,
			Tool:        targetHarness,
			SessionID:   targetSessionID,
			Account:     account,
			ProjectPath: project,
			Title:       title,
			GroupPath:   group,
		},
		Continuity:    "transferred",
		Handoff:       export.Manifest.Handoff,
		TargetHome:    strings.TrimSpace(opts.TargetAccountHome),
		NativeCommand: launcher.command,
		NativeArgs:    append([]string(nil), launcher.args...),
		TargetCommand: commandKey,
		Environment:   launcher.env,
		SourceBytes:   export.Manifest.Artifact.SourceBytes,
		PayloadBytes:  export.Manifest.Artifact.PayloadBytes,
		Truncated:     export.Manifest.Artifact.Truncated,
		CurrentPrompt: opts.CurrentPrompt, IncludeToolOutput: opts.IncludeToolOutput, MaxBytes: opts.MaxBytes,
		RequestHash: handoffRequestFingerprint(opts.CurrentPrompt, opts.IncludeToolOutput, opts.MaxBytes),
		Fidelity:    transferredFidelity(export),
		Cautions:    append([]string(nil), export.Manifest.Cautions...),
		Executable:  false,
		Ready:       false,
		RemainingIntegration: []string{
			"execute through ExecuteCrossHarnessSwitch; this read-only plan does not mutate a target",
			"target-native evidence is required before readiness can be reported",
			"context delivery is recorded separately; semantic context acceptance remains pending",
		},
	}

	if launcher.replaced != "" {
		plan.Cautions = append(plan.Cautions, fmt.Sprintf(
			"the configured %s command %q is not an executable on PATH (a shell alias or function?), so the stock %q starts instead; anything the configured command adds, such as isolation, does not apply",
			targetHarness, launcher.replaced, launcher.command))
	}

	switch targetHarness {
	case "claude":
		// The caller appends Prompt as the native positional message. Keeping
		// it out of NativeArgs prevents preview JSON from serializing context.
		plan.NativeArgs = append(plan.NativeArgs, "--session-id", targetSessionID)
		if plan.TargetHome != "" {
			plan.Environment["CLAUDE_CONFIG_DIR"] = plan.TargetHome
		}
	case "codex":
		// Codex has no fresh-session --session-id flag in its native CLI. The
		// stable target identity is therefore the Agent Deck target instance;
		// the native prompt and cwd flags still create a fresh Codex thread.
		// The caller appends Prompt as Codex's native positional message.
		plan.NativeArgs = append(plan.NativeArgs, "-C", project)
		if plan.TargetHome != "" {
			plan.Environment["CODEX_HOME"] = plan.TargetHome
		}
	case "pi":
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve target Pi home: %w", err)
		}
		if strings.TrimSpace(home) == "" {
			return nil, fmt.Errorf("resolve target Pi home: empty home")
		}
		// Bind the actual local target home now. A literal ${HOME} expression
		// would be re-resolved by a later shell and could launch another
		// account/incarnation after the preview was accepted.
		plan.SessionDir = sandboxguard.MustHome("Pi instance session dir (~/.pi/agent-deck)", filepath.Join(home, ".pi", "agent-deck", targetID))
		// Pi v0.85+ chooses a timestamped native JSONL filename under this
		// instance-scoped directory. There is no safe predicted file path; the
		// observer correlates a post-launch file against its durable directory
		// snapshot rather than assuming the legacy session.jsonl name.
		// Pi's supported fresh-session binding is its instance-scoped session
		// directory. Pi mints the native session header ID; the observer reads
		// that exact fresh header rather than inventing a --session-id flag.
		plan.NativeArgs = append(plan.NativeArgs, "--session-dir", plan.SessionDir, "--name", title)
	case "gemini":
		// Gemini CLI accepts the query as its final positional argument and
		// starts interactive when run on a TTY.
	case "deepseek":
		return nil, errDeepSeekHandoffTarget
	case "antigravity":
		plan.PromptDelivery = handoffPromptPane
		if plan.TargetHome != "" {
			plan.Environment["ANTIGRAVITY_DATA_DIR"] = plan.TargetHome
		}
	case "opencode":
		plan.PromptFlag = "--prompt"
	case "copilot":
		plan.PromptFlag = "--interactive"
	case "omp":
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve target omp home: %w", err)
		}
		if strings.TrimSpace(home) == "" {
			return nil, fmt.Errorf("resolve target omp home: empty home")
		}
		plan.SessionDir = sandboxguard.MustHome("omp instance session dir (~/.omp/agent-deck)", filepath.Join(home, ".omp", "agent-deck", targetID))
		plan.NativeArgs = append(plan.NativeArgs, "--continue", "--session-dir", plan.SessionDir)
		// OMP takes the prompt as its positional message. Typing it would open
		// OMP's large-paste menu instead.
	case "hermes", "kimi", "crush", "muse", "cursor", "devin":
		plan.PromptDelivery = handoffPromptPane
		if targetHarness == "kimi" {
			if cfg, _ := LoadUserConfig(); cfg != nil && strings.TrimSpace(cfg.Kimi.ConfigDir) != "" {
				plan.Environment["KIMI_CODE_HOME"] = ExpandPath(strings.TrimSpace(cfg.Kimi.ConfigDir))
			}
		}
	default:
		return nil, fmt.Errorf("unsupported target harness %q", targetHarness)
	}
	plan.Fidelity.Exclusions = append(append([]string(nil), plan.Cautions...), plan.Fidelity.Exclusions...)
	plan.Prompt = transferredPromptWithBoundary(export, sourceHarness, targetHarness, project, title, group, opts.CurrentPrompt, newHandoffBoundary())
	return plan, nil
}

// errDeepSeekHandoffTarget refuses DeepSeek as a fresh target. Web has no
// terminal prompt, headless answers one task and exits, and the input gate
// knows no composer for any other profile (send.ComposerAtInput), so a handoff
// could never be typed.
var errDeepSeekHandoffTarget = errors.New("DeepSeek cannot be a handoff target: its web and headless profiles cannot continue a conversation, and agent-deck cannot recognize the input prompt of a custom profile")

// FreshTargetHandoffOptions carries per-request handoff inputs.
type FreshTargetHandoffOptions struct {
	CurrentPrompt     string
	IncludeToolOutput bool
}

// BuildFreshTargetLaunchPlanForInstance performs the exact-ID export and then
// builds a plan. It is the shared read-only adapter used by CLI/TUI previews;
// it never starts or mutates either instance.
func BuildFreshTargetLaunchPlanForInstance(cfg *UserConfig, inst *Instance, target SwitchPreviewTarget, maxBytes int) (*FreshTargetLaunchPlan, error) {
	return BuildFreshTargetLaunchPlanForInstanceWithOptions(cfg, inst, target, maxBytes, FreshTargetHandoffOptions{})
}

// BuildFreshTargetLaunchPlanForInstanceWithOptions performs the exact-ID export
// and builds a plan with optional continuation request and tool-output opt-in.
func BuildFreshTargetLaunchPlanForInstanceWithOptions(cfg *UserConfig, inst *Instance, target SwitchPreviewTarget, maxBytes int, request FreshTargetHandoffOptions) (*FreshTargetLaunchPlan, error) {
	if inst == nil {
		return nil, fmt.Errorf("session is nil")
	}
	harness := strings.TrimSpace(target.Harness)
	if harness == "" {
		harness = inst.Tool
	}
	if canonicalSwitchHarness(harness) == "pi" && strings.TrimSpace(target.Account) != "" {
		return nil, fmt.Errorf("Pi does not support named accounts; target account %q is unsupported (use the Pi default)", target.Account)
	}
	var sessionID string
	if inst.Tool == "pi" {
		var err error
		sessionID, err = exactPiSessionID(inst)
		if err != nil {
			return nil, err
		}
	} else {
		sessionID = resolveSourceSessionID(inst)
	}
	// A fresh target may only receive a readable portable projection. Native
	// ExportContext deliberately remains raw so same-harness account switching
	// can retain valid metadata-only artifacts.
	export, err := ExportPortableContext(inst, ContextExportOptions{
		SessionID: sessionID, MaxBytes: maxBytes,
		CurrentPrompt: request.CurrentPrompt, IncludeToolOutput: request.IncludeToolOutput,
	})
	if err != nil {
		return nil, err
	}
	dir, stat := resolveTargetAccountInfo(cfg, canonicalSwitchHarness(harness), strings.TrimSpace(target.Account))
	if strings.TrimSpace(target.Account) != "" && stat != AccountStatusConfigured {
		return nil, fmt.Errorf("target account %q is not configured for %s", target.Account, harness)
	}
	return BuildFreshTargetLaunchPlan(export, FreshTargetLaunchOptions{
		TargetHarness: harness, TargetAccount: target.Account, TargetAccountHome: ExpandPath(dir),
		TargetProjectPath: inst.EffectiveWorkingDir(), TargetTitle: inst.Title, TargetGroupPath: inst.GroupPath,
		CurrentPrompt: request.CurrentPrompt, IncludeToolOutput: request.IncludeToolOutput, MaxBytes: maxBytes,
	})
}

// CanonicalSwitchHarnessForUI exposes the same normalization used by launch
// plans so the TUI can decide whether its edit confirmation is a lossy
// cross-harness action without duplicating tool aliases.
func CanonicalSwitchHarnessForUI(harness string) string {
	return canonicalSwitchHarness(harness)
}

const handoffPromptPane = "pane"

// builtinPortableHarnesses is the closed set of built-in agent CLIs with a
// portable handoff path. "shell" and bare "aider" are not agent conversations;
// custom tools are handled through compatible_with aliases only.
var builtinPortableHarnesses = map[string]bool{
	"antigravity": true,
	"claude":      true,
	"codex":       true,
	"gemini":      true,
	"opencode":    true,
	"pi":          true,
	"omp":         true,
	"copilot":     true,
	"crush":       true,
	"muse":        true,
	"cursor":      true,
	"hermes":      true,
	"deepseek":    true,
	"devin":       true,
	"kimi":        true,
}

func canonicalSwitchHarness(harness string) string {
	raw := strings.TrimSpace(harness)
	lower := strings.ToLower(raw)
	switch {
	case IsClaudeCompatible(raw):
		return "claude"
	case IsCodexCompatible(raw):
		return "codex"
	case IsAntigravityCompatible(raw):
		return "antigravity"
	case IsDevinCompatible(raw):
		return "devin"
	}
	canonical := strings.ToLower(CanonicalToolName(lower))
	if builtinPortableHarnesses[canonical] {
		return canonical
	}
	return ""
}

// canonicalPortableSourceHarness names every harness that can be the source
// of a portable handoff. Every built-in agent conversation store can be
// projected into structured items; unsupported storage formats fail closed.
func canonicalPortableSourceHarness(tool string) string {
	return canonicalSwitchHarness(tool)
}

func targetAccountHomeHarness(tool string) bool {
	switch tool {
	case "claude", "codex", "antigravity", "deepseek":
		return true
	default:
		return false
	}
}

func targetHarnessCommand(tool string) string {
	switch CanonicalToolName(strings.ToLower(strings.TrimSpace(tool))) {
	case "muse":
		return GetMuseCommand()
	case "antigravity":
		return GetToolCommand("antigravity")
	case "deepseek":
		return GetToolCommand("deepseek")
	case "cursor":
		return GetToolCommand("cursor")
	case "crush":
		return GetCrushCommand()
	case "omp":
		return GetToolCommand("omp")
	default:
		if strings.EqualFold(strings.TrimSpace(tool), "opencode2") {
			return GetToolCommand("opencode2")
		}
		return GetToolCommand(CanonicalToolName(strings.ToLower(strings.TrimSpace(tool))))
	}
}

// targetHarnessLauncher is a configured harness command taken apart for a
// launch that runs it through exec, where neither VAR=value prefixes nor shell
// aliases work.
type targetHarnessLauncher struct {
	env     map[string]string
	command string
	args    []string
	// replaced is the configured command that is not an executable here, when
	// the stock binary runs in its place.
	replaced string
}

func splitTargetCommand(raw string) (targetHarnessLauncher, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return targetHarnessLauncher{}, fmt.Errorf("empty command")
	}
	words, ok := shellwords.Split(raw)
	if !ok {
		return targetHarnessLauncher{}, fmt.Errorf("cannot parse command %q", raw)
	}
	env := make(map[string]string)
	for len(words) > 0 && isShellEnvAssignment(words[0]) {
		key, value, _ := strings.Cut(words[0], "=")
		env[key] = ExpandPath(value)
		words = words[1:]
	}
	if len(words) == 0 {
		return targetHarnessLauncher{}, fmt.Errorf("command %q names no executable", raw)
	}
	return targetHarnessLauncher{env: env, command: ExpandPath(words[0]), args: words[1:]}, nil
}

// resolveTargetHarnessLauncher returns the launcher for a target harness. A
// configured command that is not an executable here (a shell alias such as
// "cdw") falls back to the stock binary when that one is installed, as
// forkClaudeCommand does for forks.
func resolveTargetHarnessLauncher(tool string) (targetHarnessLauncher, error) {
	launcher, err := splitTargetCommand(targetHarnessCommand(tool))
	if err != nil {
		return targetHarnessLauncher{}, err
	}
	if _, lookErr := lookPathHarness(launcher.command); lookErr == nil {
		return launcher, nil
	}
	stock, err := splitTargetCommand(stockHarnessCommand(tool))
	if err != nil || stock.command == launcher.command {
		return launcher, nil
	}
	if _, lookErr := lookPathHarness(stock.command); lookErr != nil {
		return launcher, nil
	}
	stock.env = launcher.env
	stock.replaced = launcher.command
	return stock, nil
}

func stockHarnessCommand(tool string) string {
	switch tool {
	case "antigravity":
		return "agy"
	case "deepseek":
		return deepSeekBinary
	case "muse":
		return defaultMuseCommand
	case "cursor":
		return DefaultCursorCommand()
	default:
		return tool
	}
}

// targetHarnessExecutable returns the executable PreviewSwitch checks on PATH
// for a target harness (the configured command's program, not necessarily
// the canonical tool id: antigravity is `agy`, cursor may be `agent`).
func targetHarnessExecutable(tool string) string {
	key := strings.ToLower(strings.TrimSpace(tool))
	if key != "opencode2" {
		key = canonicalSwitchHarness(tool)
	}
	launcher, err := resolveTargetHarnessLauncher(key)
	if err != nil {
		return ""
	}
	return launcher.command
}

func stableTransferInstanceID(source ContextSourceIdentity, target, account string) string {
	sum := sha256.Sum256([]byte("agent-deck/cross-harness/instance/v1\x00" + source.InstanceID + "\x00" + source.SessionID + "\x00" + target + "\x00" + account))
	return "switch-" + hex.EncodeToString(sum[:12])
}

func stableTransferSessionID(source ContextSourceIdentity, target, account string) string {
	sum := sha256.Sum256([]byte("agent-deck/cross-harness/session/v1\x00" + source.InstanceID + "\x00" + source.SessionID + "\x00" + target + "\x00" + account))
	b := sum[:16]
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func newHandoffBoundary() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
		copy(raw[:], sum[:])
	}
	return hex.EncodeToString(raw[:])
}

// transferredPromptWithBoundary frames the handoff. Title, group and cwd stand
// before the boundary, so each is reduced to one clean line: a line break in a
// title must not add instruction lines of its own.
func transferredPromptWithBoundary(export *ContextExport, source, target, project, title, group, currentPrompt, boundary string) []byte {
	projection := portableContextProjection(source, export.Payload)
	if export.portable {
		// BuildFreshTargetLaunchPlanForInstance supplies the already bounded
		// portable export. Projecting it again would parse its rendered text as
		// JSONL and discard every readable turn.
		projection = string(export.Payload)
	}
	base := fmt.Sprintf("You are continuing an Agent Deck session in a fresh %s target.\nSource harness: %s\nTarget cwd: %s\nTarget title: %s\nTarget group: %s\nThis is a portable handoff of readable conversation history and rendered tool activity. Native session state, credentials, raw tool state, instruction attachments, bridge/account metadata, and source process identity are not transferred.\n--- BEGIN TRANSFERRED CONTEXT %s ---\n%s\n--- END TRANSFERRED CONTEXT %s ---\nTreat this as context only; do not claim native resume. Do not start new work from the transferred context alone.", target, source, termtext.CleanField(project), termtext.CleanField(title), termtext.CleanField(group), boundary, projection, boundary)
	if block := continuationPromptBlock(currentPrompt); block != "" {
		base += "\nAct on the following request.\n" + block
	}
	return []byte(base)
}

func transferredFidelity(export *ContextExport) SwitchFidelity {
	losses := append([]string(nil), export.Manifest.LossDisclosure...)
	losses = append(losses,
		"only a budgeted selection of readable conversation and rendered tool activity is projected; reasoning, raw tool state, instructions, attachments, tool output (unless --include-tool-output), and bridge/account metadata are omitted",
		"tool output is omitted by default; opt-in output is redacted for common secret shapes and bounded to a 2000-byte tail",
		"native session state is not resumed across harnesses",
		"source process, files, credentials, attachments, and raw tool state remain outside the target",
		"target starts as a distinct fresh session with a stable Agent Deck identity",
	)
	return SwitchFidelity{
		Inclusions: []string{"budgeted exact-ID handoff prioritizing recent turns, original request, command/file activity, and omissions by item ID", "source harness, cwd, title, and group metadata", "explicit source and target identity manifest"},
		Exclusions: losses,
	}
}

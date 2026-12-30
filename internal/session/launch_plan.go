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
	// Only the executor can replace or retain a journaled Claude UUID.
	claudeSessionID   string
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
// target could receive an exported context. NativeArgs may contain private
// configured arguments; use ForPreview before displaying a plan. Prompt contains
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
	Environment    map[string]string       `json:"environment,omitempty"`
	SourceBytes    int64                   `json:"source_bytes"`
	PayloadBytes   int                     `json:"payload_bytes"`
	Truncated      bool                    `json:"truncated"`
	// Prompt is only used while an executor creates the private handoff file;
	// it is never serialized into a journal or command line.
	Prompt               []byte         `json:"-"`
	PayloadPath          string         `json:"-"`
	PayloadSHA256        string         `json:"-"`
	Fidelity             SwitchFidelity `json:"fidelity"`
	Executable           bool           `json:"executable"`
	Ready                bool           `json:"ready"`
	RemainingIntegration []string       `json:"remaining_integration"`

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

// nativeTargetArgs are the flags Agent Deck adds after the configured launcher.
func (p *FreshTargetLaunchPlan) nativeTargetArgs() []string {
	switch p.Target.Tool {
	case "claude":
		return []string{"--session-id", p.Target.SessionID}
	case "codex":
		return []string{"-C", p.Target.ProjectPath}
	case "pi":
		return []string{"--session-dir", p.SessionDir, "--name", p.Target.Title}
	default:
		return nil
	}
}

// ForPreview omits configured arguments without modifying the execution plan.
func (p *FreshTargetLaunchPlan) ForPreview() *FreshTargetLaunchPlan {
	if p == nil {
		return nil
	}
	display := *p
	display.NativeArgs = p.nativeTargetArgs()
	if usesAntigravityHandoff(p) {
		// Antigravity stores the entire configured command in NativeCommand.
		display.NativeCommand, _ = antigravitySwitchExecutable(p.NativeCommand)
	}
	return &display
}

// BuildFreshTargetLaunchPlan constructs a fresh-target launch plan from an
// already exact-ID exported context. It performs no writes, lifecycle
// operations, credential access, or registry mutation. Antigravity uses the
// same configured command as a fresh interactive session.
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
	targetHarness := canonicalSwitchHarness(opts.TargetHarness)
	if sourceHarness == "" {
		return nil, fmt.Errorf("unsupported source harness %q", source.Tool)
	}
	if targetHarness == "" {
		return nil, fmt.Errorf("unsupported target harness %q", opts.TargetHarness)
	}
	if sourceHarness == targetHarness {
		return nil, fmt.Errorf("fresh target plan requires different harnesses, got %s", targetHarness)
	}
	if strings.TrimSpace(source.SessionID) == "" {
		return nil, fmt.Errorf("source context has no exact session ID")
	}
	if len(export.Payload) == 0 {
		return nil, fmt.Errorf("source context payload is empty")
	}
	if sourceHarness == "antigravity" {
		// The Antigravity reader has already removed reasoning and tool results.
		if export.Manifest.Continuity != "transferred" || export.Manifest.Artifact.Format != "antigravity-jsonl" ||
			antigravityValidConversationID(source.SessionID) != source.SessionID {
			return nil, fmt.Errorf("source context must be an exact Antigravity conversation projection")
		}
	} else if export.Manifest.Continuity != "native" || export.Manifest.Artifact.Format == "antigravity-jsonl" {
		return nil, fmt.Errorf("source context must be an exact native export")
	}

	account := strings.TrimSpace(opts.TargetAccount)
	if targetHarness == "antigravity" && (account != "" || strings.TrimSpace(opts.TargetAccountHome) != "") {
		return nil, fmt.Errorf("Antigravity supports only the default target account")
	}
	if targetHarness == "pi" && account != "" {
		return nil, fmt.Errorf("Pi does not support named accounts; target account %q is unsupported (use the Pi default)", account)
	}
	if account != "" && (targetHarness == "claude" || targetHarness == "codex") && strings.TrimSpace(opts.TargetAccountHome) == "" {
		return nil, fmt.Errorf("target %s account %q has no configured home binding", targetHarness, account)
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
		targetSessionID = opts.claudeSessionID
		if targetSessionID == "" {
			targetSessionID = stableTransferSessionID(source, targetHarness, account)
		} else if !IsBareClaudeSessionUUID(targetSessionID) {
			return nil, fmt.Errorf("invalid journaled Claude session ID")
		}
	}
	target := FreshTargetIdentity{
		InstanceID: targetID, Tool: targetHarness, SessionID: targetSessionID,
		Account: account, ProjectPath: project, Title: title, GroupPath: group,
	}
	var launcher targetHarnessLauncher
	if targetHarness != "antigravity" {
		var err error
		launcher, err = resolveTargetHarnessLauncher(target)
		if err != nil {
			return nil, err
		}
	}
	plan := &FreshTargetLaunchPlan{
		Version:        1,
		Source:         source,
		SourceArtifact: export.Manifest.Artifact,
		Target:         target,
		Continuity:     "transferred",
		Handoff:        export.Manifest.Handoff,
		TargetHome:     strings.TrimSpace(opts.TargetAccountHome),
		NativeCommand:  launcher.command,
		NativeArgs:     launcher.args,
		Environment:    make(map[string]string),
		SourceBytes:    export.Manifest.Artifact.SourceBytes,
		PayloadBytes:   export.Manifest.Artifact.PayloadBytes,
		Truncated:      export.Manifest.Artifact.Truncated,
		CurrentPrompt:  opts.CurrentPrompt, IncludeToolOutput: opts.IncludeToolOutput, MaxBytes: opts.MaxBytes,
		RequestHash: handoffRequestFingerprint(opts.CurrentPrompt, opts.IncludeToolOutput, opts.MaxBytes),
		Fidelity:    transferredFidelity(export),
		Executable:  false,
		Ready:       false,
		RemainingIntegration: []string{
			"execute through ExecuteCrossHarnessSwitch; this read-only plan does not mutate a target",
			"target-native evidence is required before readiness can be reported",
			"context delivery is recorded separately; semantic context acceptance remains pending",
		},
	}

	plan.Prompt = transferredPromptWithBoundary(export, sourceHarness, targetHarness, project, title, group, opts.CurrentPrompt, newHandoffBoundary())
	switch targetHarness {
	case "antigravity":
		// agy creates its own conversation when the first message arrives.
		plan.NativeCommand = antigravityCommandFor("")
		// Clean and check the text here, so that nothing exists yet when
		// it is refused.
		plan.Prompt = []byte(composerSafeText(string(plan.Prompt)))
		if err := MessageRefusal(targetHarness, string(plan.Prompt)); err != nil {
			return nil, err
		}
		if _, err := antigravitySwitchExecutable(plan.NativeCommand); err != nil {
			return nil, err
		}
	case "claude":
		// The caller appends Prompt as the native positional message. Keeping
		// it out of NativeArgs prevents preview JSON from serializing context.
		if plan.TargetHome != "" {
			plan.Environment["CLAUDE_CONFIG_DIR"] = plan.TargetHome
		}
	case "codex":
		// Codex has no fresh-session --session-id flag in its native CLI. The
		// stable target identity is therefore the Agent Deck target instance;
		// the native prompt and cwd flags still create a fresh Codex thread.
		// The caller appends Prompt as Codex's native positional message.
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
	default:
		return nil, fmt.Errorf("unsupported target harness %q", targetHarness)
	}
	plan.NativeArgs = append(plan.NativeArgs, plan.nativeTargetArgs()...)
	return plan, nil
}

// FreshTargetHandoffOptions carries per-request handoff inputs.
type FreshTargetHandoffOptions struct {
	CurrentPrompt     string
	IncludeToolOutput bool
	claudeSessionID   string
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
	if canonicalSwitchHarness(harness) == "antigravity" && strings.TrimSpace(target.Account) != "" {
		return nil, fmt.Errorf("Antigravity supports only the default target account")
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
	if canonicalSwitchHarness(inst.Tool) == "antigravity" && sessionID == "" {
		return nil, fmt.Errorf("Antigravity source has no valid bound conversation ID")
	}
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
		claudeSessionID:   request.claudeSessionID,
		TargetProjectPath: inst.EffectiveWorkingDir(), TargetTitle: inst.Title, TargetGroupPath: inst.GroupPath,
		CurrentPrompt: request.CurrentPrompt, IncludeToolOutput: request.IncludeToolOutput, MaxBytes: maxBytes,
	})
}

var exportSwitchAntigravityContext = exportAntigravityContext

// CanonicalSwitchHarnessForUI exposes the same normalization used by launch
// plans so the TUI can decide whether its edit confirmation is a lossy
// cross-harness action without duplicating tool aliases.
func CanonicalSwitchHarnessForUI(harness string) string {
	return canonicalSwitchHarness(harness)
}

func canonicalSwitchHarness(harness string) string {
	name := strings.TrimSpace(harness)
	harness = strings.ToLower(name)
	switch {
	case harness == "antigravity" || harness == "agy":
		return "antigravity"
	// A custom tool is looked up under the exact name the user gave it.
	case IsClaudeCompatible(harness) || IsClaudeCompatible(name):
		return "claude"
	case IsCodexCompatible(harness) || IsCodexCompatible(name):
		return "codex"
	case harness == "pi":
		return "pi"
	default:
		return ""
	}
}

// canonicalPortableSourceHarness names every harness that can be the source
// of a portable handoff, including the source-only harnesses.
func canonicalPortableSourceHarness(tool string) string {
	if canonical := canonicalSwitchHarness(tool); canonical != "" {
		return canonical
	}
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "gemini":
		return "gemini"
	case "opencode", "opencode2":
		return "opencode"
	default:
		return ""
	}
}

// targetHarnessLauncher is a configured harness command taken apart for a
// launch that runs it through exec.
type targetHarnessLauncher struct {
	command string
	args    []string
}

// errTargetCommand refuses a configured harness command that a handoff could
// not start exactly as a later restart would.
var errTargetCommand = errors.New("configured target command cannot be used for a handoff")

// resolveTargetHarnessLauncher returns the launcher for a target harness. A
// handoff runs it through exec, where shell aliases and functions do not
// exist and a VAR=value prefix is no command. Starting the stock binary
// instead would drop what the configured command adds, such as isolation, so
// both are refused.
func resolveTargetHarnessLauncher(target FreshTargetIdentity) (targetHarnessLauncher, error) {
	tool := target.Tool
	// Match the new row's restart, including Claude's conductor and ancestor
	// group overrides. Never inherit the source's custom command or roles.
	raw := strings.TrimSpace(resolvedSessionCommand(&Instance{
		Tool: tool, Title: target.Title, GroupPath: target.GroupPath, ProjectPath: target.ProjectPath,
	}))
	// Only a home prefix on the executable has a defined expansion here.
	// Split the rest before joining so spaces in HOME stay in one argument
	// and single-quoted or escaped dollars remain literal.
	home := ""
	for _, prefix := range []string{"~", "$HOME", "${HOME}", `"$HOME`, `"${HOME}`} {
		if strings.HasPrefix(raw, prefix+"/") {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				return targetHarnessLauncher{}, fmt.Errorf("%w: resolve launcher home: %w", errTargetCommand, err)
			}
			raw = strings.TrimPrefix(raw, prefix)
			if prefix[0] == '"' {
				raw = `"` + raw
			}
			break
		}
	}
	words, ok := shellwords.SplitSimple(raw)
	if !ok || len(words) == 0 {
		return targetHarnessLauncher{}, fmt.Errorf("%w: invalid quoting, shell operator or unsupported expansion in the %s command; use a wrapper script on PATH", errTargetCommand, tool)
	}
	if words[0] == "exec" || words[0] == "command" {
		return targetHarnessLauncher{}, fmt.Errorf("%w: %q is a shell builtin; use an executable or wrapper script on PATH", errTargetCommand, words[0])
	}
	if isShellEnvAssignment(words[0]) {
		return targetHarnessLauncher{}, fmt.Errorf("%w: the %s command sets environment variables before the program; put them in a wrapper script on PATH", errTargetCommand, tool)
	}
	launcher := targetHarnessLauncher{command: home + words[0], args: words[1:]}
	if err := validateHandoffExecutable(launcher.command); err != nil {
		return targetHarnessLauncher{}, err
	}
	if _, err := lookPathHarness(launcher.command); err != nil && launcher.command != tool {
		return targetHarnessLauncher{}, fmt.Errorf("%w: the %s command %q is not an executable on PATH (a shell alias or function?); use a wrapper script on PATH", errTargetCommand, tool, launcher.command)
	}
	return launcher, nil
}

// The target launches in its project directory, which can differ from the
// directory where the CLI or TUI checked the executable.
func validateHandoffExecutable(command string) error {
	if strings.ContainsRune(command, filepath.Separator) && !filepath.IsAbs(command) {
		return fmt.Errorf("%w: use an absolute executable path or a command on PATH", errTargetCommand)
	}
	return nil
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
	// Both Antigravity export modes already contain rendered conversation text.
	projection := string(export.Payload)
	if !export.portable && source != "antigravity" {
		projection = portableContextProjection(source, export.Payload)
	}
	base := fmt.Sprintf("You are continuing an Agent Deck session in a fresh %s target.\nSource harness: %s\nTarget cwd: %s\nTarget title: %s\nTarget group: %s\nThis is a portable handoff of readable conversation history and rendered tool activity. Native session state, credentials, raw tool state, instruction attachments, bridge/account metadata, and source process identity are not transferred.\n--- BEGIN TRANSFERRED CONTEXT %s ---\n%s\n--- END TRANSFERRED CONTEXT %s ---\nTreat this as context only; do not claim native resume. Do not start new work from the transferred context alone.", target, source, termtext.CleanField(project), termtext.CleanField(title), termtext.CleanField(group), boundary, projection, boundary)
	if block := continuationPromptBlock(currentPrompt); block != "" {
		base += "\nAct on the following request.\n" + block
	}
	return []byte(base)
}

func transferredFidelity(export *ContextExport) SwitchFidelity {
	losses := append([]string(nil), export.Manifest.LossDisclosure...)
	if canonicalSwitchHarness(export.Manifest.Source.Tool) == "antigravity" {
		losses = append(losses, "Antigravity thinking and tool results are omitted")
	}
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

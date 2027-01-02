package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
)

// CrossHarnessTargetStore persists only the distinct target. Implementations
// must never replace or update the source record as part of a transfer.
type CrossHarnessTargetStore interface {
	LoadTarget(id string) (*Instance, error)
	CreateTarget(target *Instance) error
	SaveTarget(target *Instance) error
	// FinalizeTargetHandoff atomically archives the still-intact source and
	// reveals the already-ready destination. It must be scoped to these two
	// rows; a full registry save is not a valid implementation.
	FinalizeTargetHandoff(source, target *Instance) error
}

// CrossHarnessTargetLifecycle starts a target through the application's normal
// lifecycle ownership. It intentionally has no Stop method: a failed or
// unverified transfer must not signal either the source or target implicitly.
type CrossHarnessTargetLifecycle interface {
	// StartTarget must execute exactly the supplied immutable plan. It must not
	// resolve an account, home, cwd, native arguments, or identity again.
	StartTarget(ctx context.Context, target *Instance, plan *FreshTargetLaunchPlan) error
}

// CrossHarnessTargetObserver supplies evidence emitted by the target harness.
// Ready is insufficient by itself: the evidence must correlate to the exact
// target instance and native identity before a transfer can be completed.
type CrossHarnessTargetObserver interface {
	ObserveTarget(ctx context.Context, target *Instance, expected FreshTargetIdentity) (CrossHarnessTargetEvidence, error)
}

// CrossHarnessTargetObservationPreparer is optional. Native observers use it
// to capture a pre-launch evidence lower bound; older injected observers remain
// valid and are still required to provide independent native evidence.
type CrossHarnessTargetObservationPreparer interface {
	BeginTargetObservation(target *Instance, expected FreshTargetIdentity)
}

// CrossHarnessTargetObservationJournaler supplies a durable pre-launch
// baseline. The optional interface keeps older injected observers compatible,
// while the production observer uses it to retain Pi's pre-launch native
// identity through uncertain-launch recovery.
type CrossHarnessTargetObservationJournaler interface {
	PrepareTargetObservation(target *Instance, expected FreshTargetIdentity) crossHarnessObservationBaseline
	RestoreTargetObservation(target *Instance, baseline crossHarnessObservationBaseline)
}

type CrossHarnessTargetEvidence struct {
	InstanceID   string
	Tool         string
	SessionID    string
	ArtifactPath string
	Ready        bool
	// Evidence names the independent native signal used by the observer; it is
	// diagnostic only and never substitutes for identity correlation.
	Evidence string
}

type CrossHarnessSwitchOptions struct {
	Target   SwitchPreviewTarget
	MaxBytes int
	NoStart  bool
	// Timeout bounds the wait for target-native readiness after launch.
	// Planning, staging, and launch use the caller's context.
	Timeout time.Duration
	// Message is an optional continuation request appended unchanged after
	// the portable handoff so the target starts on the user's next task.
	Message string
	// IncludeToolOutput opts into including redacted command/tool output tails.
	IncludeToolOutput bool
	// SourceSnapshot is retained for preview compatibility only. Execution
	// ignores it and requires SourceOwnership to re-read current state.
	SourceSnapshot *SwitchSourceSnapshot
}

// CrossHarnessSourceOwnershipValidator re-reads the current source row,
// dependent-child graph, and watcher routing. It is mandatory for execution:
// a caller-owned preview snapshot is advisory only and must never authorize a
// source replacement after it has become stale.
//
// Watcher routing lives outside the session database. Validation is therefore
// deliberately repeated before staging and final commit, but cannot make the
// external watcher read atomic with the database supersession transaction.
type CrossHarnessSourceOwnershipValidator interface {
	ValidateCrossHarnessSource(source *Instance) (SwitchSourceSnapshot, error)
}

// CrossHarnessSourceOwnershipValidatorFunc adapts a current-state validator
// without making ownership validation optional.
type CrossHarnessSourceOwnershipValidatorFunc func(source *Instance) (SwitchSourceSnapshot, error)

func (f CrossHarnessSourceOwnershipValidatorFunc) ValidateCrossHarnessSource(source *Instance) (SwitchSourceSnapshot, error) {
	if f == nil {
		return SwitchSourceSnapshot{ManagementUnknown: true}, fmt.Errorf("source ownership validator is nil")
	}
	return f(source)
}

type CrossHarnessSwitchDependencies struct {
	Store           CrossHarnessTargetStore
	Lifecycle       CrossHarnessTargetLifecycle
	Observer        CrossHarnessTargetObserver
	SourceOwnership CrossHarnessSourceOwnershipValidator
}

// StorageCrossHarnessTargetStore adapts the existing targeted storage APIs.
// It deliberately saves only the target row, avoiding a stale full-registry
// write that could overwrite the unchanged source or unrelated sessions.
type StorageCrossHarnessTargetStore struct {
	Storage *Storage
}

func (s StorageCrossHarnessTargetStore) LoadTarget(id string) (*Instance, error) {
	if s.Storage == nil {
		return nil, fmt.Errorf("cross-harness storage is unavailable")
	}
	instances, err := s.Storage.Load()
	if err != nil {
		return nil, err
	}
	for _, inst := range instances {
		if inst != nil && inst.ID == id {
			return inst, nil
		}
	}
	return nil, nil
}

func (s StorageCrossHarnessTargetStore) CreateTarget(target *Instance) error {
	if s.Storage == nil {
		return fmt.Errorf("cross-harness storage is unavailable")
	}
	return s.Storage.InsertSessionAndVerify(target, nil)
}

func (s StorageCrossHarnessTargetStore) SaveTarget(target *Instance) error {
	if s.Storage == nil {
		return fmt.Errorf("cross-harness storage is unavailable")
	}
	return s.Storage.InsertSessionAndVerify(target, nil)
}

func (s StorageCrossHarnessTargetStore) FinalizeTargetHandoff(source, target *Instance) error {
	if s.Storage == nil {
		return fmt.Errorf("cross-harness storage is unavailable")
	}
	return s.Storage.FinalizeCrossHarnessSupersession(source, target)
}

type CrossHarnessSwitchResult struct {
	Preview         *SwitchPreview
	Target          *Instance
	OperationID     string
	TargetCreated   bool
	TargetStarted   bool
	TargetReady     bool
	Pending         bool
	MissingContract string
	SourceSHA256    string
	LossDisclosure  []string
	// ConfiguredAccount is configuration presence only. Authentication is
	// intentionally never inferred from it or from a successful process start.
	ConfiguredAccount  string
	Authentication     string
	ContextDelivery    string
	SemanticAcceptance string
	Handoff            *PortableHandoffSummary
}

var (
	ErrCrossHarnessPending          = errors.New("cross-harness target is pending readiness evidence")
	ErrCrossHarnessRecoveryRequired = errors.New("cross-harness target recovery is required")
)

const (
	crossHarnessPrepared        = "prepared"
	crossHarnessCreated         = "target-created"
	crossHarnessLaunchAttempted = "launch-attempted"
	crossHarnessStarted         = "target-started"
	crossHarnessReady           = "ready"
	crossHarnessFailed          = "failed"
)

type crossHarnessLaunchBinding struct {
	TargetHome    string            `json:"target_home,omitempty"`
	SessionDir    string            `json:"session_dir,omitempty"`
	NativeCommand string            `json:"native_command"`
	NativeArgs    []string          `json:"native_args"`
	Environment   map[string]string `json:"environment,omitempty"`
	PayloadPath   string            `json:"payload_path"`
	PayloadSHA256 string            `json:"payload_sha256"`
}

type crossHarnessJournal struct {
	Version      int                       `json:"version"`
	OperationID  string                    `json:"operation_id"`
	State        string                    `json:"state"`
	Source       ContextSourceIdentity     `json:"source"`
	Target       FreshTargetIdentity       `json:"target"`
	Launch       crossHarnessLaunchBinding `json:"launch"`
	SourceSHA256 string                    `json:"source_sha256"`
	TargetID     string                    `json:"target_id"`
	// Superseded is written only after the scoped source+target storage CAS
	// succeeds. It makes recovery idempotent without replaying the launch.
	Superseded      bool   `json:"superseded"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	NoStart         bool   `json:"no_start"`
	// Launched records that the target was started at least once.
	Launched    bool                            `json:"launched,omitempty"`
	Observation crossHarnessObservationBaseline `json:"observation,omitempty"`
	RequestHash string                          `json:"request_hash,omitempty"`
	Handoff     *PortableHandoffSummary         `json:"handoff,omitempty"`
	UpdatedAt   time.Time                       `json:"updated_at"`
	Failure     string                          `json:"failure,omitempty"`
}

// unlaunched reports whether the target was never started. Older versions also
// marked pre-launch failures failed; those have no observation baseline.
func (j *crossHarnessJournal) unlaunched() bool {
	return j.State == crossHarnessPrepared || j.State == crossHarnessCreated ||
		(j.State == crossHarnessFailed && !j.Launched && j.Observation.StartedAt.IsZero())
}

// A removed row cannot consume a recovery. A stopped row may still own the
// previous handoff, particularly after a completed switch or a composer send.
func crossHarnessTargetAbandoned(journal *crossHarnessJournal, target *Instance, expected FreshTargetIdentity) bool {
	if target == nil {
		return true
	}
	if journal.Superseded || journal.unlaunched() || expected.Tool == "antigravity" || target.GetStatusThreadSafe() != StatusStopped {
		return false
	}
	if expected.Tool == "claude" {
		// Claude refuses to start a second conversation under the same ID.
		_, err := readCrossHarnessNativeArtifact(target, expected)
		return err != nil
	}
	return true
}

func expectedCrossHarnessSourceIdentity(inst *Instance) ContextSourceIdentity {
	tool := inst.Tool
	if canonicalPortableSourceHarness(tool) == "opencode" {
		tool = "opencode"
	}
	sessionID := resolveSourceSessionID(inst)
	if inst.Tool == "pi" {
		if exactID, err := exactPiSessionID(inst); err == nil {
			sessionID = exactID
		}
	}
	return ContextSourceIdentity{
		InstanceID: inst.ID, Tool: tool, SessionID: sessionID, Account: inst.Account,
		ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(), Title: inst.Title, GroupPath: inst.GroupPath,
	}
}

// lookupCrossHarnessJournal resolves the same operation for preview and
// execution. Execution re-reads the journal under its lock before using it.
func lookupCrossHarnessJournal(source *Instance, target SwitchPreviewTarget) (string, ContextSourceIdentity, error) {
	identity := expectedCrossHarnessSourceIdentity(source)
	tool, account := canonicalSwitchHarness(strings.TrimSpace(target.Harness)), strings.TrimSpace(target.Account)
	if source.Tool == "pi" && identity.SessionID == "" && source.PiSessionPath == "" {
		// A legacy Pi row has only an instance directory. If its header is
		// gone or ambiguous, only a unique launched journal can supply the ID.
		id, err := pendingPiSourceID(source.ID, tool, account)
		if err != nil {
			return "", identity, err
		}
		identity.SessionID = id
	}
	path, err := crossHarnessJournalPath(&FreshTargetLaunchPlan{
		Source: identity,
		Target: FreshTargetIdentity{InstanceID: stableTransferInstanceID(identity, tool, account), Tool: tool, Account: account},
	})
	return path, identity, err
}

func pendingPiSourceID(instanceID, tool, account string) (string, error) {
	root, err := runtimeDataPath("cross-harness-switch")
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("list Pi recovery journals: %w", err)
	}
	var id string
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		j, err := loadCrossHarnessJournal(filepath.Join(root, entry.Name()))
		if err != nil {
			return "", err
		}
		if j == nil || j.Source.Tool != "pi" || j.Source.InstanceID != instanceID ||
			j.Target.Tool != tool || j.Target.Account != account || j.unlaunched() || j.Superseded {
			continue
		}
		if validateExactSessionID(j.Source.SessionID) != nil || entry.Name() != j.OperationID+".json" ||
			j.OperationID != crossHarnessOperationID(&FreshTargetLaunchPlan{Source: j.Source, Target: j.Target}) {
			return "", fmt.Errorf("refusing recovery: invalid Pi journal identity")
		}
		if id != "" {
			return "", fmt.Errorf("refusing recovery: ambiguous Pi switch journals")
		}
		id = j.Source.SessionID
	}
	return id, nil
}

func validateCrossHarnessJournalSource(journal *crossHarnessJournal, expectedSource ContextSourceIdentity, target SwitchPreviewTarget, noStart bool) error {
	if journal == nil {
		return fmt.Errorf("cross-harness journal is nil")
	}
	if journal.Version != 4 {
		return fmt.Errorf("unsupported cross-harness journal version %d", journal.Version)
	}
	if journal.Source != expectedSource {
		return fmt.Errorf("refusing recovery: cross-harness journal source identity does not match the current source")
	}
	rawHarness := strings.TrimSpace(target.Harness)
	targetHarness := canonicalSwitchHarness(rawHarness)
	account := strings.TrimSpace(target.Account)
	if targetHarness == "" {
		return fmt.Errorf("refusing recovery: target harness %q is unsupported", rawHarness)
	}
	if journal.Target.Tool != targetHarness || journal.Target.Account != account {
		return fmt.Errorf("refusing recovery: cross-harness journal target does not match the requested target")
	}
	if journal.Target.InstanceID != stableTransferInstanceID(expectedSource, targetHarness, account) || journal.Target.InstanceID == expectedSource.InstanceID {
		return fmt.Errorf("refusing recovery: cross-harness journal target identity does not match the source")
	}
	if journal.Target.ProjectPath != strings.TrimSpace(expectedSource.WorkingDir) ||
		journal.Target.Title != strings.TrimSpace(expectedSource.Title) ||
		journal.Target.GroupPath != strings.TrimSpace(expectedSource.GroupPath) {
		return fmt.Errorf("refusing recovery: cross-harness journal target metadata drifted from the source")
	}
	if journal.NoStart != noStart {
		return fmt.Errorf("refusing recovery: cross-harness journal launch mode does not match")
	}
	expectedOperationID := crossHarnessOperationID(&FreshTargetLaunchPlan{Source: journal.Source, Target: journal.Target})
	if journal.OperationID != expectedOperationID {
		return fmt.Errorf("refusing recovery: cross-harness journal operation identity does not match")
	}
	return nil
}

func cloneCrossHarnessStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func crossHarnessPlanFromJournal(cfg *UserConfig, journal *crossHarnessJournal, preview *SwitchPreview, opts SwitchPreviewOptions) (*FreshTargetLaunchPlan, error) {
	// Legacy journals predate continuation requests and have no fingerprint.
	if (journal.RequestHash == "" && strings.TrimSpace(opts.CurrentPrompt) != "") ||
		(journal.RequestHash != "" && journal.RequestHash != handoffRequestFingerprint(opts.CurrentPrompt, opts.IncludeToolOutput, opts.MaxBytes)) {
		return nil, fmt.Errorf("refusing recovery: continuation request differs from the launched cross-harness switch")
	}
	plan := &FreshTargetLaunchPlan{
		Version:              1,
		Source:               journal.Source,
		SourceArtifact:       ContextArtifact{SourceSHA256: journal.SourceSHA256},
		Target:               journal.Target,
		Continuity:           "transferred",
		Handoff:              journal.Handoff,
		TargetHome:           journal.Launch.TargetHome,
		SessionDir:           journal.Launch.SessionDir,
		NativeCommand:        journal.Launch.NativeCommand,
		NativeArgs:           append([]string(nil), journal.Launch.NativeArgs...),
		Environment:          cloneCrossHarnessStringMap(journal.Launch.Environment),
		PayloadPath:          journal.Launch.PayloadPath,
		PayloadSHA256:        journal.Launch.PayloadSHA256,
		RequestHash:          journal.RequestHash,
		journalOperationID:   journal.OperationID,
		RemainingIntegration: []string{"recovered from journaled launch binding; observation continues without re-rendering or replaying launch"},
	}
	if journal.Handoff != nil {
		plan.Truncated = journal.Handoff.Truncated
	}
	plan.Fidelity = preview.Fidelity
	path, err := crossHarnessPayloadPath(plan)
	if err != nil || path != plan.PayloadPath {
		return nil, fmt.Errorf("refusing recovery: invalid staged handoff path")
	}
	if err := validateStagedCrossHarnessPayload(plan); err != nil {
		return nil, fmt.Errorf("validate journaled cross-harness handoff payload: %w", err)
	}
	if err := crossHarnessPlanMatchesConfig(cfg, plan); err != nil {
		return nil, err
	}
	return plan, nil
}

// ExecuteCrossHarnessSwitch creates and starts a fresh target while preserving
// the source instance, process, transcript, account, children, and routing.
// It never reports completion from mutable target fields: completion requires
// independent target-native evidence from Observer.
func ExecuteCrossHarnessSwitch(ctx context.Context, cfg *UserConfig, source *Instance, opts CrossHarnessSwitchOptions, deps CrossHarnessSwitchDependencies) (*CrossHarnessSwitchResult, error) {
	if source == nil {
		return nil, fmt.Errorf("session is nil")
	}
	if !validSwitchIdentity(source.ID) {
		return nil, fmt.Errorf("session id is not a safe switch identity: %q", source.ID)
	}
	// A fresh target is deliberately distinct, but the export/lifecycle
	// transaction still acts on this source. Share the native source lock so a
	// same-source native switch cannot race target planning or source handling.
	sourceLock, err := acquireHarnessSwitchSourceLock(source.ID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSwitchBusy, err)
	}
	defer sourceLock.Release()
	if deps.Store == nil {
		return nil, fmt.Errorf("cross-harness target store is required")
	}
	if deps.SourceOwnership == nil {
		return nil, fmt.Errorf("switch refused [management-unknown]: authoritative source ownership validation is required")
	}
	if deps.Lifecycle == nil && !opts.NoStart {
		return nil, fmt.Errorf("cross-harness target lifecycle is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	validateSourceOwnership := func() (SwitchSourceSnapshot, error) {
		snapshot, validateErr := deps.SourceOwnership.ValidateCrossHarnessSource(source)
		if validateErr != nil {
			return SwitchSourceSnapshot{}, fmt.Errorf("switch refused [management-unknown]: authoritative source ownership validation failed: %w", validateErr)
		}
		if refusal := refusalForCrossHarnessSource(source, &snapshot); refusal != nil {
			return SwitchSourceSnapshot{}, fmt.Errorf("switch refused [%s]: %s", refusal.Code, refusal.Message)
		}
		return snapshot, nil
	}

	// Never authorize execution from a caller-provided snapshot. The authority
	// must read current graph/routing state before any export, target creation,
	// staging, or lifecycle work.
	snapshot, err := validateSourceOwnership()
	if err != nil {
		return nil, err
	}
	preview := PreflightSwitch(cfg, source, opts.Target, &snapshot)
	if preview.Refusal != nil {
		return nil, fmt.Errorf("switch refused [%s]: %s", preview.Refusal.Code, preview.Refusal.Message)
	}
	if preview.Execution != ExecutionPlanned {
		return nil, fmt.Errorf("cross-harness switch requires an executable fresh-target plan for %s -> %s", preview.SourceTool, preview.TargetHarness)
	}

	// Locate the journal before exporting: a launched operation must resume
	// from its journaled payload even when the source transcript or the
	// exporter's rendering has changed since the payload was staged.
	journalPath, lookupSource, err := lookupCrossHarnessJournal(source, opts.Target)
	if err != nil {
		return nil, err
	}
	lock, err := AcquireConfigFileLock(journalPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSwitchBusy, err)
	}
	defer lock.Release()
	journal, err := loadCrossHarnessJournal(journalPath)
	if err != nil {
		return nil, err
	}

	var plan *FreshTargetLaunchPlan
	var claudeSessionID string
	if journal != nil {
		if err := validateCrossHarnessJournalSource(journal, lookupSource, opts.Target, opts.NoStart); err != nil {
			return nil, err
		}
		launchedTarget, loadErr := deps.Store.LoadTarget(journal.Target.InstanceID)
		if loadErr != nil {
			return nil, fmt.Errorf("load target %q: %w", journal.Target.InstanceID, loadErr)
		}
		if journal.unlaunched() || crossHarnessTargetAbandoned(journal, launchedTarget, journal.Target) {
			if journal.Target.Tool == "claude" {
				// Deleting a row preserves its transcript. A replacement must
				// never reuse that UUID, even on a retry after staging.
				claudeSessionID = journal.Target.SessionID
				if launchedTarget == nil && !journal.unlaunched() {
					claudeSessionID = NewClaudeSessionUUID()
				}
			}
			// Nothing can consume the old payload. Restage the current source,
			// including any new turns or a changed continuation request.
			journal = nil
		}
	}
	if journal != nil {
		plan, err = crossHarnessPlanFromJournal(cfg, journal, preview, SwitchPreviewOptions{
			MaxBytes: opts.MaxBytes, CurrentPrompt: opts.Message, IncludeToolOutput: opts.IncludeToolOutput,
		})
		if err != nil {
			return nil, err
		}
	}
	// Only a fresh operation depends on this export. During recovery it serves
	// solely to disclose whether the source changed after launch.
	current, exportErr := BuildFreshTargetLaunchPlanForInstanceWithOptions(cfg, source, opts.Target, opts.MaxBytes, FreshTargetHandoffOptions{
		CurrentPrompt: opts.Message, IncludeToolOutput: opts.IncludeToolOutput,
		claudeSessionID: claudeSessionID,
	})
	if journal == nil {
		if errors.Is(exportErr, ErrHandoffBudgetTooSmall) || errors.Is(exportErr, ErrNoReadableHandoffConversation) {
			return nil, fmt.Errorf("switch refused [handoff-unavailable]: %w", exportErr)
		}
		if exportErr != nil {
			return nil, fmt.Errorf("exact source export for target failed: %w", exportErr)
		}
		plan = current
		if plan.Source != lookupSource {
			return nil, fmt.Errorf("source identity changed during handoff export; retry the switch")
		}
		if plan.Target.InstanceID == source.ID {
			return nil, fmt.Errorf("target instance identity unexpectedly equals source")
		}
		// The export may be slow enough for a new dependent or watcher route to
		// be added. Revalidate immediately before the first staging side effect.
		if _, err := validateSourceOwnership(); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := crossHarnessPlanMatchesConfig(cfg, plan); err != nil {
			return nil, err
		}
		// The target receives an immutable, operation-bound file rather than
		// the raw JSONL or an enormous shell-quoted command.
		if err := stageCrossHarnessPayload(plan); err != nil {
			return nil, err
		}
		journal = &crossHarnessJournal{Version: 4, OperationID: crossHarnessOperationID(plan), State: crossHarnessPrepared,
			Source: plan.Source, Target: plan.Target, Launch: launchBindingForPlan(plan), SourceSHA256: plan.SourceArtifact.SourceSHA256,
			TargetID: plan.Target.InstanceID, NoStart: opts.NoStart, RequestHash: plan.RequestHash, Handoff: plan.Handoff}
		if err := writeCrossHarnessJournal(journalPath, journal); err != nil {
			return nil, err
		}
	}

	preview.LaunchPlan = plan
	preview.Fidelity = plan.Fidelity
	result := &CrossHarnessSwitchResult{
		Preview: preview, OperationID: journal.OperationID, SourceSHA256: journal.SourceSHA256,
		LossDisclosure:    append([]string(nil), plan.Fidelity.Exclusions...),
		ConfiguredAccount: configuredCrossHarnessAccount(plan.Target), Authentication: "unverified",
		ContextDelivery: "not-delivered", SemanticAcceptance: "pending",
		Handoff: plan.Handoff,
	}
	if result.Handoff == nil {
		result.Handoff = journal.Handoff
	}
	// A launched target keeps the payload it was started with. Say so when the
	// source has moved on, before a late confirmation supersedes it.
	if exportErr != nil {
		result.LossDisclosure = append(result.LossDisclosure, "the current source could not be exported; the target retains the previously staged handoff")
	} else if current.SourceArtifact.SourceSHA256 != journal.SourceSHA256 {
		result.LossDisclosure = append(result.LossDisclosure, crossHarnessStaleHandoffDisclosure)
	}
	target, err := deps.Store.LoadTarget(plan.Target.InstanceID)
	if err != nil {
		return failCrossHarness(journalPath, journal, result, fmt.Errorf("load target %q: %w", plan.Target.InstanceID, err))
	}
	if target == nil {
		if !journal.unlaunched() {
			return nil, fmt.Errorf("target removed during recovery; retry to stage a new handoff")
		}
		target = newCrossHarnessTarget(plan)
		// Replacement preserves the source's visible placement and parent routing;
		// only the fresh harness/native identity changes.
		target.Order = source.Order
		target.ParentSessionID = source.ParentSessionID
		target.ParentProjectPath = source.ParentProjectPath
		target.ReportsTo = source.ReportsTo
		target.ForkedFrom = source.ForkedFrom // #3639: a switched fork is still a fork of its origin
		target.NoTransitionNotify = source.NoTransitionNotify
		// #3206: the session's standing instructions follow it to the new
		// harness; its identity block carries them from the first spawn.
		target.InstructionsFiles = append([]string(nil), source.InstructionsFiles...)
		// Keep an unready destination out of the default active list. The target
		// remains durable and directly addressable for recovery, while the source
		// remains the sole visible row until final atomic supersession.
		target.SetArchivedAtThreadSafe(time.Now().UTC())
		target.Supersedes = source.ID
		if err := deps.Store.CreateTarget(target); err != nil {
			return failCrossHarness(journalPath, journal, result, fmt.Errorf("persist fresh target: %w", err))
		}
		// Creation is the durable cross-harness commit. Retain the target
		// metadata even if recording the following journal transition fails.
		result.Target, result.TargetCreated = target, true
		journal.State, journal.Failure = crossHarnessCreated, ""
		if err := writeCrossHarnessJournal(journalPath, journal); err != nil {
			return crossHarnessRecoveryRequired(result, "target creation was committed but its journal transition was not persisted", err)
		}
	} else if !crossHarnessTargetMatches(target, plan.Target) {
		return failCrossHarness(journalPath, journal, result, fmt.Errorf("persisted target %q does not match planned distinct target identity", plan.Target.InstanceID))
	}
	result.Target = target

	if opts.NoStart {
		return pendingCrossHarness(journalPath, journal, result, "target lifecycle start and target-native readiness observation were deferred by --no-start")
	}
	uncertainLaunch := journal.State == crossHarnessLaunchAttempted
	if journal.State == crossHarnessCreated || journal.State == crossHarnessPrepared {
		if err := crossHarnessPlanMatchesConfig(cfg, plan); err != nil {
			return failCrossHarness(journalPath, journal, result, err)
		}
		if journaler, ok := deps.Observer.(CrossHarnessTargetObservationJournaler); ok {
			journal.Observation = journaler.PrepareTargetObservation(target, plan.Target)
		} else if preparer, ok := deps.Observer.(CrossHarnessTargetObservationPreparer); ok {
			preparer.BeginTargetObservation(target, plan.Target)
		}
		if plan.Target.Tool == "antigravity" && journal.Observation.AntigravitySnapshot == nil {
			return pendingCrossHarness(journalPath, journal, result, "cannot establish the pre-launch Antigravity conversation snapshot")
		}
		// Consume the previous stop durably before recording launch intent.
		// Otherwise a crash after spawning but before SaveTarget would leave
		// that same stop authorizing a second delivery on the next retry.
		if target.GetStatusThreadSafe() == StatusStopped {
			target.SetStatusThreadSafe(StatusStarting)
			if err := deps.Store.SaveTarget(target); err != nil {
				return failCrossHarness(journalPath, journal, result, fmt.Errorf("persist replacement start: %w", err))
			}
		}
		// This receipt is intentionally durable before the lifecycle call. A
		// crash or ambiguous lifecycle error after this point is recovery-only:
		// observe this exact target, never start or deliver the prompt again.
		journal.State, journal.Failure, journal.Launched = crossHarnessLaunchAttempted, "", true
		if err := writeCrossHarnessJournal(journalPath, journal); err != nil {
			return nil, err
		}
		uncertainLaunch = true
		// Best-effort, like every other launch path: a Claude target in a
		// never-trusted directory would otherwise sit at the folder-trust
		// prompt and never become ready (#2677).
		if err := preSeedCrossHarnessClaudeTrust(target); err != nil {
			journal.Failure = "folder trust pre-seed: " + err.Error()
		}
		if err := deps.Lifecycle.StartTarget(ctx, target, plan); err != nil {
			journal.Failure = "launch result uncertain: " + err.Error()
			if writeErr := writeCrossHarnessJournal(journalPath, journal); writeErr != nil {
				return result, fmt.Errorf("launch result uncertain: %v; persist recovery journal: %w", err, writeErr)
			}
		} else {
			journal.State, journal.Failure = crossHarnessStarted, ""
			if err := deps.Store.SaveTarget(target); err != nil {
				journal.State, journal.Failure = crossHarnessLaunchAttempted, "persist started target uncertain: "+err.Error()
				return pendingCrossHarness(journalPath, journal, result, journal.Failure)
			}
			if err := writeCrossHarnessJournal(journalPath, journal); err != nil {
				journal.State, journal.Failure = crossHarnessLaunchAttempted, "persist started journal uncertain: "+err.Error()
				return pendingCrossHarness(journalPath, journal, result, journal.Failure)
			}
			uncertainLaunch = false
			result.TargetStarted = true
			result.ContextDelivery = "lifecycle prompt delivery returned; native semantic acceptance remains pending"
		}
	}
	if uncertainLaunch && usesAntigravityHandoff(plan) {
		// An uncertain composer send must never be replayed or treated as a
		// successful delivery merely because a process later became visible.
		contract := "recovery required after uncertain handoff delivery"
		if strings.HasPrefix(journal.Failure, contract) {
			contract = journal.Failure
		} else if journal.Failure != "" {
			contract += ": " + journal.Failure
		}
		if hint := antigravityRetryHint(target); !strings.Contains(contract, hint) {
			contract += "; " + hint
		}
		return pendingCrossHarness(journalPath, journal, result, contract)
	}
	if deps.Observer == nil {
		contract := missingTargetContract(plan.Target.Tool)
		if uncertainLaunch {
			contract = "recovery required after uncertain launch; " + contract
		}
		return pendingCrossHarness(journalPath, journal, result, contract)
	}
	if restorer, ok := deps.Observer.(CrossHarnessTargetObservationJournaler); ok && !journal.Observation.StartedAt.IsZero() {
		restorer.RestoreTargetObservation(target, journal.Observation)
	}
	// Timeout bounds the wait for target-native readiness, not export or
	// staging: a caller-canceled switch is refused above, before any side
	// effect, while an expired readiness budget is recovery-only.
	readinessTimeout := opts.Timeout
	if readinessTimeout <= 0 {
		readinessTimeout = 30 * time.Second
	}
	observeCtx, cancelObserve := context.WithTimeout(ctx, readinessTimeout)
	defer cancelObserve()
	evidence, observeErr := deps.Observer.ObserveTarget(observeCtx, target, plan.Target)
	if observeErr != nil {
		contract := missingTargetContract(plan.Target.Tool) + ": " + observeErr.Error()
		if plan.Target.Tool == "antigravity" {
			return pendingCrossHarness(journalPath, journal, result, contract)
		}
		if uncertainLaunch || observeCtx.Err() != nil {
			return pendingCrossHarness(journalPath, journal, result, "recovery required after uncertain launch; "+contract)
		}
		return failCrossHarness(journalPath, journal, result, fmt.Errorf("observe target-native readiness: %w", observeErr))
	}
	if err := validateCrossHarnessEvidence(evidence, plan); err != nil {
		if plan.Target.Tool == "antigravity" {
			return pendingCrossHarness(journalPath, journal, result, err.Error())
		}
		if uncertainLaunch {
			return pendingCrossHarness(journalPath, journal, result, "recovery required after uncertain launch; exact target evidence not yet valid: "+err.Error())
		}
		return failCrossHarness(journalPath, journal, result, err)
	}
	switch plan.Target.Tool {
	case "antigravity":
		if err := bindAntigravitySwitch(target, evidence.SessionID, journal.Observation.AntigravitySnapshot); err != nil {
			return pendingCrossHarness(journalPath, journal, result, err.Error())
		}
		if err := deps.Store.SaveTarget(target); err != nil {
			return pendingCrossHarness(journalPath, journal, result, "persist observed Antigravity conversation: "+err.Error())
		}
	case "pi":
		if evidence.ArtifactPath == "" {
			return failCrossHarness(journalPath, journal, result, fmt.Errorf("Pi readiness evidence has no exact native artifact path"))
		}
		target.PiSessionID, target.PiSessionPath = evidence.SessionID, evidence.ArtifactPath
		if err := deps.Store.SaveTarget(target); err != nil {
			return pendingCrossHarness(journalPath, journal, result, "persist observed Pi native identity/path: "+err.Error())
		}
	case "codex":
		// The observed rollout ID, not a launch field, is the fresh Codex
		// identity. Persist it before replacement so recovery cannot mistake a
		// ready target for an unbound fresh shell.
		target.CodexSessionID = evidence.SessionID
		if err := deps.Store.SaveTarget(target); err != nil {
			return pendingCrossHarness(journalPath, journal, result, "persist observed Codex native identity: "+err.Error())
		}
	}
	// Older ready journals predate pending-target archival. Bind their target
	// to this exact source before finalization so recovery can atomically fold a
	// formerly duplicated ready row into the same reversible lineage without
	// replaying launch or prompt delivery.
	if target.Supersedes != source.ID {
		target.Supersedes = source.ID
		if err := deps.Store.SaveTarget(target); err != nil {
			return pendingCrossHarness(journalPath, journal, result, "persist target recovery lineage: "+err.Error())
		}
	}
	// Source replacement is intentionally last: readiness evidence and target
	// persistence are already proven. Recheck external ownership immediately
	// before the DB CAS; the storage boundary independently guards current
	// source/child state. A failed check leaves the original visible and the
	// target hidden as a recoverable pending row.
	if _, err := validateSourceOwnership(); err != nil {
		return pendingCrossHarness(journalPath, journal, result, err.Error())
	}
	if err := deps.Store.FinalizeTargetHandoff(source, target); err != nil {
		return pendingCrossHarness(journalPath, journal, result, "atomic source/target supersession pending: "+err.Error())
	}
	source.SetArchivedAtThreadSafe(time.Now().UTC())
	source.SetSupersededByThreadSafe(target.ID)
	target.SetArchivedAtThreadSafe(time.Time{})
	target.Supersedes = source.ID
	journal.State, journal.Failure, journal.NativeSessionID, journal.Superseded = crossHarnessReady, "", evidence.SessionID, true
	result.TargetReady = true
	result.ContextDelivery = "lifecycle prompt delivery returned; native semantic acceptance remains pending"
	if err := writeCrossHarnessJournal(journalPath, journal); err != nil {
		return crossHarnessRecoveryRequired(result, "target-native readiness was observed but its journal transition was not persisted", err)
	}
	result.SemanticAcceptance = "pending"
	return result, nil
}

// stageCrossHarnessPayload makes the portable handoff available to the target
// without putting its contents in a tmux command, launch record, or failure
// sidecar. The source artifact remains at Manifest.Artifact.Path as the raw
// evidence; this file is only the lossy portable projection.
func crossHarnessPayloadPath(plan *FreshTargetLaunchPlan) (string, error) {
	root, err := runtimeDataPath("cross-harness-handoff-staging")
	if err != nil {
		return "", err
	}
	stageDir := filepath.Join(root, crossHarnessOperationID(plan))
	if err := ensureNoSymlinkPath(stageDir); err != nil {
		return "", fmt.Errorf("unsafe cross-harness handoff stage: %w", err)
	}
	return filepath.Join(stageDir, "portable-context.txt"), nil
}

func stageCrossHarnessPayload(plan *FreshTargetLaunchPlan) error {
	if plan == nil || len(plan.Prompt) == 0 {
		return fmt.Errorf("cross-harness handoff has no portable payload to stage")
	}
	path, err := crossHarnessPayloadPath(plan)
	if err != nil {
		return err
	}
	stageDir := filepath.Dir(path)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return fmt.Errorf("create cross-harness handoff stage: %w", err)
	}
	if err := os.Chmod(stageDir, 0o700); err != nil {
		return fmt.Errorf("secure cross-harness handoff stage: %w", err)
	}
	stageInfo, err := os.Lstat(stageDir)
	if err != nil || stageInfo.Mode()&os.ModeSymlink != 0 || !stageInfo.IsDir() || stageInfo.Mode().Perm() != 0o700 {
		if err != nil {
			return fmt.Errorf("inspect cross-harness handoff stage: %w", err)
		}
		return fmt.Errorf("cross-harness handoff stage is not a private directory")
	}
	sum := sha256.Sum256(plan.Prompt)
	hash := hex.EncodeToString(sum[:])
	if info, statErr := os.Lstat(path); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("cross-harness handoff payload is not a private regular file")
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("inspect cross-harness handoff payload: %w", statErr)
	}
	tmp, err := os.CreateTemp(stageDir, ".portable-context-*")
	if err != nil {
		return fmt.Errorf("create cross-harness handoff payload: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if chmodErr := tmp.Chmod(0o600); chmodErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("secure cross-harness handoff payload: %w", chmodErr)
	}
	if _, writeErr := tmp.Write(plan.Prompt); writeErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("write cross-harness handoff payload: %w", writeErr)
	}
	if syncErr := tmp.Sync(); syncErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync cross-harness handoff payload: %w", syncErr)
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return fmt.Errorf("close cross-harness handoff payload: %w", closeErr)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install cross-harness handoff payload: %w", err)
	}
	plan.PayloadPath, plan.PayloadSHA256 = path, hash
	if err := validateStagedCrossHarnessPayload(plan); err != nil {
		return err
	}
	// No later executor path needs an in-memory copy. In particular, this keeps
	// a recovery launch from accidentally passing the context to StartWithMessage.
	plan.Prompt = nil
	return nil
}

func validateStagedCrossHarnessPayload(plan *FreshTargetLaunchPlan) error {
	_, err := readStagedCrossHarnessPayload(plan)
	return err
}

func readStagedCrossHarnessPayload(plan *FreshTargetLaunchPlan) ([]byte, error) {
	if plan == nil || plan.PayloadPath == "" || plan.PayloadSHA256 == "" {
		return nil, fmt.Errorf("cross-harness lifecycle plan has no staged payload binding")
	}
	if err := ensureNoSymlinkPath(plan.PayloadPath); err != nil {
		return nil, fmt.Errorf("unsafe cross-harness handoff payload: %w", err)
	}
	info, err := os.Lstat(plan.PayloadPath)
	if err != nil {
		return nil, fmt.Errorf("inspect cross-harness handoff payload: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("cross-harness handoff payload is not a private regular file")
	}
	data, err := os.ReadFile(plan.PayloadPath)
	if err != nil {
		return nil, fmt.Errorf("read cross-harness handoff payload: %w", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != plan.PayloadSHA256 {
		return nil, fmt.Errorf("cross-harness handoff payload hash does not match launch binding")
	}
	return data, nil
}

const crossHarnessStaleHandoffDisclosure = "the source transcript changed after this handoff was launched; turns added since then are not in the target"

func launchBindingForPlan(plan *FreshTargetLaunchPlan) crossHarnessLaunchBinding {
	if plan == nil {
		return crossHarnessLaunchBinding{}
	}
	binding := crossHarnessLaunchBinding{TargetHome: plan.TargetHome, SessionDir: plan.SessionDir, NativeCommand: plan.NativeCommand, PayloadPath: plan.PayloadPath, PayloadSHA256: plan.PayloadSHA256}
	binding.NativeArgs = append([]string(nil), plan.NativeArgs...)
	if len(plan.Environment) > 0 {
		binding.Environment = make(map[string]string, len(plan.Environment))
		for key, value := range plan.Environment {
			binding.Environment[key] = value
		}
	}
	return binding
}

func validateCrossHarnessLauncher(plan *FreshTargetLaunchPlan) error {
	launcher, err := resolveTargetHarnessLauncher(plan.Target)
	if err != nil {
		return err
	}
	flags := plan.nativeTargetArgs()
	if len(flags) == 0 || plan.NativeCommand != launcher.command ||
		!slices.Equal(plan.NativeArgs, append(launcher.args, flags...)) {
		return fmt.Errorf("cross-harness launch plan no longer matches the configured %s command", plan.Target.Tool)
	}
	return nil
}

func crossHarnessPlanMatchesConfig(cfg *UserConfig, plan *FreshTargetLaunchPlan) error {
	if plan == nil || plan.Target.InstanceID == "" || plan.Target.ProjectPath == "" || canonicalSwitchHarness(plan.Target.Tool) != plan.Target.Tool {
		return fmt.Errorf("cross-harness launch plan has an invalid target binding")
	}
	if plan.Target.Tool == "antigravity" {
		if !validAntigravitySwitchPlan(plan) || plan.NativeCommand != antigravityCommandFor("") {
			return fmt.Errorf("Antigravity launch command changed or contains a session selector")
		}
		return nil
	}
	if err := validateCrossHarnessLauncher(plan); err != nil {
		return err
	}
	if plan.Target.Account != "" {
		dir, status := resolveTargetAccountInfo(cfg, plan.Target.Tool, plan.Target.Account)
		if status != AccountStatusConfigured || ExpandPath(dir) != plan.TargetHome {
			return fmt.Errorf("refusing target launch: configured %s account %q drifted from the immutable plan", plan.Target.Tool, plan.Target.Account)
		}
	}
	return nil
}

func cloneCrossHarnessLaunchPlan(plan *FreshTargetLaunchPlan) *FreshTargetLaunchPlan {
	if plan == nil {
		return nil
	}
	clone := *plan
	clone.NativeArgs = append([]string(nil), plan.NativeArgs...)
	clone.Prompt = append([]byte(nil), plan.Prompt...)
	clone.Environment = cloneCrossHarnessStringMap(plan.Environment)
	return &clone
}

func crossHarnessPlanCommand(target *Instance, plan *FreshTargetLaunchPlan, _ string) (string, bool, error) {
	if target == nil || plan == nil || !crossHarnessTargetMatches(target, plan.Target) || filepath.Clean(target.EffectiveWorkingDir()) != filepath.Clean(plan.Target.ProjectPath) {
		return "", false, fmt.Errorf("cross-harness lifecycle target no longer matches its immutable launch plan")
	}
	if err := validateStagedCrossHarnessPayload(plan); err != nil {
		return "", false, err
	}
	if plan.Target.Tool == "antigravity" {
		if !validAntigravitySwitchPlan(plan) || target.Command != plan.NativeCommand ||
			antigravityHasSessionSelector(plan.NativeCommand, target.Wrapper) ||
			resolveSourceSessionID(target) != "" {
			return "", false, fmt.Errorf("Antigravity target is no longer a fresh launch")
		}
		// The shared composer delivery path owns the first message. A wrapper
		// must receive exactly its configured command without the handoff.
		command := target.buildAntigravityLaunchCommand("unset ANTIGRAVITY_SESSION_ID; " + plan.NativeCommand)
		return command, false, nil
	}
	if err := validateCrossHarnessLauncher(plan); err != nil {
		return "", false, err
	}
	keys := make([]string, 0, len(plan.Environment))
	for key := range plan.Environment {
		if !IsValidEnvKey(key) {
			return "", false, fmt.Errorf("cross-harness lifecycle plan has invalid environment key (%s, %d bytes)", EnvKeyRejectReason(key), len(key))
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	prelude := target.buildEnvSourceCommand()
	prefix := target.agentDeckEnvAssignments(target.Tool)
	for _, key := range keys {
		prefix += key + "=" + shellescape.Quote(plan.Environment[key]) + " "
	}
	// A Claude target keeps the source's parent, so its first launch follows
	// the same prompt-suggestion policy as every other Claude launch
	// (prompt_suggestions.go); later restarts get it from the resume path.
	if _, planned := plan.Environment[promptSuggestionEnvVar]; !planned && target.PromptSuggestionsDisabled() {
		prefix += promptSuggestionOffEnv + " "
	}
	// The shell receives only fixed script text and quoted plan values. It reads
	// the handoff file into one quoted argv element; payload bytes are never
	// parsed as shell syntax or embedded in the tmux start command.
	args := []string{shellescape.Quote(plan.PayloadPath), shellescape.Quote(plan.NativeCommand)}
	for _, arg := range plan.NativeArgs {
		args = append(args, shellescape.Quote(arg))
	}
	// Identity injection (identity_injection.go): the switched-to session is a
	// NEW instance in a NEW harness, so it gets its own identity block, built
	// from the target record, through the target harness's native flag. Added
	// at command-build time only; the journaled plan stays immutable and never
	// carries the block. Each argv element is quoted like the plan's own.
	// Command substitution drops trailing newlines; the added "x" keeps the
	// request's own.
	readPayload := shellescape.Quote(`payload=$(cat "$1" && printf x) || exit 1; payload=${payload%x}; shift; command=$1; shift; exec "$command" "$@" "$payload"`)
	command := prefix + "sh -c " + readPayload + " agent-deck-handoff " + strings.Join(args, " ")
	return target.withLaunchIdentity(plan.Target.Tool, plan.Environment["CODEX_HOME"], prelude, command, ""), true, nil
}

// preSeedCrossHarnessClaudeTrust marks a Claude target's working directory as
// trusted before its first launch, mirroring the launch and account-switch
// paths. The trust entry is keyed by the realpath (Claude resolves symlinks)
// and written to the .claude.json the target Claude actually reads: the config
// dir resolved for the target through the full chain (account, conductor,
// group, env, profile, global), or ~/.claude.json when nothing sets one. A
// worker-scratch .claude.json is a symlink into that resolved dir, so seeding
// the resolved dir covers it too.
func preSeedCrossHarnessClaudeTrust(target *Instance) error {
	if target == nil || !IsClaudeCompatible(target.Tool) {
		return nil
	}
	dir := target.EffectiveWorkingDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return PreAcceptClaudeTrust(crossHarnessClaudeTrustPath(target), dir)
}

// crossHarnessClaudeTrustPath returns the .claude.json that holds folder
// trust for target.
func crossHarnessClaudeTrustPath(target *Instance) string {
	configDir, source := GetClaudeConfigDirSourceForInstance(target)
	if source == "default" || configDir == "" {
		return GetUserMCPRootPath()
	}
	return filepath.Join(configDir, ".claude.json")
}

func newCrossHarnessTarget(plan *FreshTargetLaunchPlan) *Instance {
	target := NewInstanceWithGroupAndTool(plan.Target.Title, plan.Target.ProjectPath, plan.Target.GroupPath, plan.Target.Tool)
	target.ID = plan.Target.InstanceID
	target.Account = plan.Target.Account
	// The harness's own name, as for any other session, so that a restart
	// resolves the configured command again, with its arguments.
	target.Command = plan.Target.Tool
	if usesAntigravityHandoff(plan) {
		target.Command = plan.NativeCommand
	}
	if target.tmuxSession != nil {
		target.tmuxSession.InstanceID = target.ID
	}
	if IsClaudeCompatible(target.Tool) {
		// StartWithMessage selects --session-id when no matching native
		// transcript exists, yielding the planned fresh Claude target ID.
		target.ClaudeSessionID = plan.Target.SessionID
	}
	return target
}

func crossHarnessTargetMatches(target *Instance, expected FreshTargetIdentity) bool {
	return target != nil && target.ID == expected.InstanceID && canonicalSwitchHarness(target.Tool) == expected.Tool &&
		target.Account == expected.Account && target.ProjectPath == expected.ProjectPath && target.Title == expected.Title && target.GroupPath == expected.GroupPath
}

func validateCrossHarnessEvidence(e CrossHarnessTargetEvidence, plan *FreshTargetLaunchPlan) error {
	if !e.Ready {
		return fmt.Errorf("target-native readiness event has not been observed")
	}
	if e.InstanceID != plan.Target.InstanceID || canonicalSwitchHarness(e.Tool) != plan.Target.Tool {
		return fmt.Errorf("target-native readiness event belongs to wrong or stale target")
	}
	if strings.TrimSpace(e.SessionID) == "" {
		return fmt.Errorf("target-native readiness event has no native session identity")
	}
	if plan.Target.Tool == "claude" {
		if e.SessionID != plan.Target.SessionID {
			return fmt.Errorf("target-native session identity %q does not match planned target %q", e.SessionID, plan.Target.SessionID)
		}
	} else if e.SessionID == plan.Source.SessionID {
		return fmt.Errorf("target-native session identity reuses the source identity")
	}
	return nil
}

func pendingCrossHarness(path string, journal *crossHarnessJournal, result *CrossHarnessSwitchResult, contract string) (*CrossHarnessSwitchResult, error) {
	// Pending is the in-memory safety state as well as a journalled state. Set
	// it before persistence so a journal I/O failure can never be misreported as
	// a ready target by a caller that retains the committed target metadata.
	result.Pending, result.MissingContract = true, contract
	journal.Failure = contract
	if err := writeCrossHarnessJournal(path, journal); err != nil {
		return crossHarnessRecoveryRequired(result, contract, err)
	}
	return result, fmt.Errorf("%w: %s", ErrCrossHarnessPending, contract)
}

func crossHarnessRecoveryRequired(result *CrossHarnessSwitchResult, contract string, persistErr error) (*CrossHarnessSwitchResult, error) {
	result.Pending = true
	result.MissingContract = fmt.Sprintf("recovery required: %s; journal persistence failed: %v", contract, persistErr)
	return result, fmt.Errorf("%w: %s; %w: persist pending journal: %v", ErrCrossHarnessPending, contract, ErrCrossHarnessRecoveryRequired, persistErr)
}

func failCrossHarness(path string, journal *crossHarnessJournal, result *CrossHarnessSwitchResult, cause error) (*CrossHarnessSwitchResult, error) {
	journal.Failure = cause.Error()
	// A failure before the launch leaves nothing to observe: keep the state, so
	// the next attempt starts the target instead of waiting for one.
	if !journal.unlaunched() {
		journal.State = crossHarnessFailed
	}
	if err := writeCrossHarnessJournal(path, journal); err != nil {
		return result, fmt.Errorf("%w; persist failure journal: %v", cause, err)
	}
	return result, cause
}

func configuredCrossHarnessAccount(target FreshTargetIdentity) string {
	if strings.TrimSpace(target.Account) == "" {
		return "default"
	}
	return target.Account + " (configured slot; authentication unverified)"
}

func missingTargetContract(tool string) string {
	return fmt.Sprintf("missing target-native readiness contract for %s: observer must report the distinct target instance ID, fresh native session identity, and ready event (if the target shows a sign-in or trust screen, finish it there and repeat the switch)", tool)
}

func crossHarnessOperationID(plan *FreshTargetLaunchPlan) string {
	sum := sha256.Sum256([]byte("agent-deck/cross-harness-operation/v1\x00" + plan.Source.InstanceID + "\x00" + plan.Source.SessionID + "\x00" + plan.Target.InstanceID + "\x00" + plan.Target.Tool + "\x00" + plan.Target.Account))
	return hex.EncodeToString(sum[:16])
}

func crossHarnessJournalPath(plan *FreshTargetLaunchPlan) (string, error) {
	root, err := runtimeDataPath("cross-harness-switch")
	if err != nil {
		return "", err
	}
	return filepath.Join(root, crossHarnessOperationID(plan)+".json"), nil
}

func loadCrossHarnessJournal(path string) (*crossHarnessJournal, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var journal crossHarnessJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		return nil, fmt.Errorf("read cross-harness journal %q: %w", path, err)
	}
	return &journal, nil
}

func writeCrossHarnessJournal(path string, journal *crossHarnessJournal) error {
	if journal == nil {
		return fmt.Errorf("nil cross-harness journal")
	}
	journal.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(journal, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cross-harness-journal-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func crossHarnessJournalMatches(journal *crossHarnessJournal, plan *FreshTargetLaunchPlan, noStart bool) bool {
	if journal == nil || plan == nil || journal.Version != 4 || journal.OperationID != crossHarnessOperationID(plan) || journal.NoStart != noStart || journal.SourceSHA256 != plan.SourceArtifact.SourceSHA256 {
		return false
	}
	return journal.Source == plan.Source && journal.Target == plan.Target &&
		reflect.DeepEqual(journal.Launch, launchBindingForPlan(plan))
}

// InstanceCrossHarnessLifecycle is the production adapter. It is deliberately
// small so tests can inject a no-process lifecycle. It does not stop or alter
// the source and does not attempt rollback by signalling the target.
type InstanceCrossHarnessLifecycle struct{}

func (InstanceCrossHarnessLifecycle) StartTarget(ctx context.Context, target *Instance, plan *FreshTargetLaunchPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if target == nil || plan == nil || !crossHarnessTargetMatches(target, plan.Target) {
		return fmt.Errorf("refusing lifecycle start for an unbound cross-harness target")
	}
	// StartWithMessage normally resolves command details from mutable config.
	// This temporary in-memory binding makes its launch path consume the exact
	// validated plan instead; it is never persisted or reused on recovery.
	target.crossHarnessLaunch = cloneCrossHarnessLaunchPlan(plan)
	defer func() { target.crossHarnessLaunch = nil }()
	if usesAntigravityHandoff(plan) {
		data, err := readStagedCrossHarnessPayload(plan)
		if err != nil {
			return err
		}
		message := string(data)
		// The plan was cleaned when it was built; the staged file must match.
		if message != composerSafeText(message) {
			return fmt.Errorf("handoff contains terminal control characters")
		}
		if err := MessageRefusal(target.Tool, message); err != nil {
			return err
		}
		if err := target.StartWithMessage(message); err != nil {
			return err
		}
		return antigravityHandoffDelivery(target)
	}
	// crossHarnessPlanCommand reads the already staged payload at exec time;
	// passing it here would recreate the oversized tmux command failure.
	return target.StartWithMessage("")
}

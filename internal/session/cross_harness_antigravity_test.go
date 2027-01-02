package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const switchAgyID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

func TestCrossHarnessStoppedAntigravityKeepsJournal(t *testing.T) {
	journal := &crossHarnessJournal{Launched: true, Target: FreshTargetIdentity{Tool: "antigravity"}}
	stopped := &Instance{Tool: "antigravity", Status: StatusStopped}
	if crossHarnessTargetAbandoned(journal, stopped, journal.Target) || !crossHarnessTargetAbandoned(journal, nil, journal.Target) {
		t.Fatal("only a removed Antigravity target should allow a second delivery")
	}
}

func stubSwitchAgyPath(t *testing.T) {
	t.Helper()
	old := lookPathHarness
	lookPathHarness = func(name string) (string, error) {
		return filepath.Join("/fake", name), nil
	}
	t.Cleanup(func() { lookPathHarness = old })
}

func switchAgyExport(inst *Instance, id string, _ int, portable bool) (*ContextExport, error) {
	payload := []byte("User: seed context\n\nAssistant: completed answer")
	return &ContextExport{
		Manifest: ContextManifest{
			Version: 1,
			Source: ContextSourceIdentity{
				InstanceID: inst.ID, Tool: inst.Tool, SessionID: id,
				ProjectPath: inst.ProjectPath, WorkingDir: inst.EffectiveWorkingDir(),
				Title: inst.Title, GroupPath: inst.GroupPath,
			},
			Artifact: ContextArtifact{
				Format: "antigravity-jsonl", SourceSHA256: strings.Repeat("a", 64),
				PayloadBytes: len(payload),
			},
			Continuity:     "transferred",
			LossDisclosure: []string{"Antigravity export contains user requests and completed answers only"},
		},
		Payload: payload, portable: portable,
	}, nil
}

func stubSwitchAgyExport(t *testing.T) {
	t.Helper()
	old := exportSwitchAntigravityContext
	exportSwitchAntigravityContext = switchAgyExport
	t.Cleanup(func() { exportSwitchAntigravityContext = old })
}

func TestSwitchAntigravityDirections(t *testing.T) {
	cfg, claude := seededCrossHarnessExecutorSource(t)
	stubSwitchAgyPath(t)
	stubSwitchAgyExport(t)

	for _, other := range []string{"claude", "codex", "pi"} {
		for _, agy := range []string{"antigravity", "agy"} {
			if determineCapability(other, agy) != CapabilityTranscriptTail ||
				determineCapability(agy, other) != CapabilityTranscriptTail {
				t.Fatalf("missing direction between %s and %s", other, agy)
			}
		}
	}
	if determineCapability("antigravity", "agy") != CapabilityUnsupported ||
		determineCapability("agy", "antigravity") != CapabilityUnsupported {
		t.Fatal("same-harness Antigravity switch must remain unsupported")
	}

	for _, harness := range []string{"antigravity", "agy"} {
		p := PreviewSwitch(cfg, claude, SwitchPreviewTarget{Harness: harness})
		if p.Refusal != nil || p.Execution != ExecutionPlanned || p.LaunchPlan == nil ||
			p.TargetHarness != "antigravity" || p.TargetAccountStat != AccountStatusUnknown {
			t.Fatalf("Claude to %s: %#v", harness, p)
		}
		plan := p.LaunchPlan
		if plan.NativeCommand != antigravityCommandFor("") || len(plan.NativeArgs) != 0 ||
			plan.Target.SessionID != "" || plan.Target.NativeSessionPath != "" ||
			plan.Executable || plan.Ready || plan.Target.InstanceID == claude.ID {
			t.Fatalf("unexpected fresh target plan: %#v", plan)
		}
		if err := crossHarnessPlanMatchesConfig(cfg, plan); err != nil {
			t.Fatal(err)
		}
		target := newCrossHarnessTarget(plan)
		if target.AntigravitySessionID != "" || target.ClaudeSessionID != "" || target.CodexSessionID != "" {
			t.Fatal("fresh target inherited a conversation ID")
		}
	}

	agy := &Instance{
		ID: "agy-source", Tool: "antigravity", ProjectPath: claude.ProjectPath,
		AntigravitySessionID: switchAgyID, ClaudeSessionID: "stale-claude",
		CodexSessionID: "stale-codex", Command: "agy --conversation stale-command",
	}
	for _, harness := range []string{"claude", "codex"} {
		p := PreviewSwitch(cfg, agy, SwitchPreviewTarget{Harness: harness})
		if p.Refusal != nil || p.Execution != ExecutionPlanned || p.LaunchPlan == nil ||
			p.SourceSessionID != switchAgyID || p.SourceAccountStat != AccountStatusUnknown {
			t.Fatalf("Antigravity to %s: %#v", harness, p)
		}
		if p.LaunchPlan.Source.SessionID != switchAgyID ||
			!strings.Contains(string(p.LaunchPlan.Prompt), "Assistant: completed answer") {
			t.Fatal("exact readable projection was lost")
		}
		for _, fidelity := range []SwitchFidelity{p.Fidelity, p.LaunchPlan.Fidelity} {
			loss := strings.Join(fidelity.Exclusions, " ")
			if !strings.Contains(loss, "completed answers only") || !strings.Contains(loss, "tool results") {
				t.Fatalf("missing projection disclosure: %s", loss)
			}
		}
	}
	if agy.AntigravitySessionID != switchAgyID {
		t.Fatal("preview changed the source binding")
	}

	codex := switchPreviewCodex(t)
	export := &ContextExport{
		Manifest: ContextManifest{
			Source: ContextSourceIdentity{
				InstanceID: codex.ID, Tool: "codex", SessionID: codex.CodexSessionID,
				ProjectPath: codex.ProjectPath,
			},
			Continuity: "native",
		},
		Payload: []byte("[USER]\nCodex context"), portable: true,
	}
	plan, err := BuildFreshTargetLaunchPlan(export, FreshTargetLaunchOptions{TargetHarness: "agy"})
	if err != nil || plan.Target.Tool != "antigravity" || plan.Target.SessionID != "" ||
		!strings.Contains(string(plan.Prompt), "Codex context") {
		t.Fatalf("Codex to Antigravity: plan=%#v err=%v", plan, err)
	}
}

func TestSwitchAntigravityExactProjectionOnly(t *testing.T) {
	_, source := seededCrossHarnessExecutorSource(t)
	source.Tool = "antigravity"
	opts := FreshTargetLaunchOptions{TargetHarness: "codex"}
	for _, portable := range []bool{false, true} {
		export, _ := switchAgyExport(source, switchAgyID, 0, portable)
		plan, err := BuildFreshTargetLaunchPlan(export, opts)
		if err != nil || plan.Continuity != "transferred" ||
			!strings.Contains(string(plan.Prompt), "completed answer") {
			t.Fatalf("projection was re-parsed or relabelled: %#v %v", plan, err)
		}
		export.Manifest.Artifact.Format = "other"
		if _, err := BuildFreshTargetLaunchPlan(export, opts); err == nil {
			t.Fatal("accepted unknown transferred format")
		}
		export.Manifest.Artifact.Format = "antigravity-jsonl"
		export.Manifest.Continuity = "native"
		if _, err := BuildFreshTargetLaunchPlan(export, opts); err == nil {
			t.Fatal("accepted native continuity for Antigravity")
		}
		export.Manifest.Continuity = "transferred"
		export.Manifest.Source.Tool = "claude"
		if _, err := BuildFreshTargetLaunchPlan(export, opts); err == nil {
			t.Fatal("accepted transferred continuity for another source")
		}
	}
}

func TestSwitchAntigravityRefusals(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	stubSwitchAgyPath(t)
	target := SwitchPreviewTarget{Harness: "agy"}
	p := PreviewSwitch(cfg, source, SwitchPreviewTarget{Harness: "agy", Account: "work"})
	if p.Refusal == nil || p.Refusal.Code != "antigravity-account-unsupported" {
		t.Fatalf("named account: %#v", p.Refusal)
	}
	if _, err := BuildFreshTargetLaunchPlanForInstance(cfg, source, SwitchPreviewTarget{
		Harness: "antigravity", Account: "work",
	}, 1024); err == nil {
		t.Fatal("plan accepted a named Antigravity account")
	}

	for _, tc := range []struct {
		code     string
		snapshot SwitchSourceSnapshot
	}{
		{"managed-conductor", SwitchSourceSnapshot{IsConductor: true}},
		{"dependent-children", SwitchSourceSnapshot{HasChildren: true}},
		{"watcher-bridge-target", SwitchSourceSnapshot{WatcherBridgeTarget: true}},
		{"management-unknown", SwitchSourceSnapshot{ManagementUnknown: true}},
	} {
		p := PreviewSwitchWithMaxBytesAndSnapshot(cfg, source, target, 1024, &tc.snapshot)
		if p.Refusal == nil || p.Refusal.Code != tc.code || p.LaunchPlan != nil {
			t.Fatalf("%s: %#v", tc.code, p)
		}
	}
	source.SSHHost = "remote"
	p = PreviewSwitch(cfg, source, target)
	if p.Refusal == nil || p.Refusal.Code != "remote" {
		t.Fatalf("remote source: %#v", p)
	}
	source.SSHHost = ""

	source.Tool = "antigravity"
	source.Command = "agy --conversation " + switchAgyID
	source.CodexSessionID = "stale-codex"
	for _, id := range []string{"", "../invalid"} {
		source.AntigravitySessionID = id
		p := PreviewSwitch(cfg, source, SwitchPreviewTarget{Harness: "claude"})
		if p.SourceSessionID != "" || p.Refusal == nil || p.Refusal.Code != "no-session-id" {
			t.Fatalf("used a fallback identity: %#v", p)
		}
	}
	source.AntigravitySessionID = switchAgyID
	stubSwitchAgyExport(t)
	exportSwitchAntigravityContext = func(_ *Instance, id string, _ int, _ bool) (*ContextExport, error) {
		if id != switchAgyID {
			t.Fatalf("wrong export ID %q", id)
		}
		return nil, errors.New("unreadable exact conversation")
	}
	p = PreviewSwitch(cfg, source, SwitchPreviewTarget{Harness: "codex"})
	if p.Refusal == nil || p.Refusal.Code != "context-export-failed" || p.LaunchPlan != nil {
		t.Fatalf("failed export appeared executable: %#v", p)
	}
}

func TestSwitchAntigravityWrapperAndLookup(t *testing.T) {
	withTempAgentDeckHome(t, `
[antigravity]
command = "/opt/tools/agy-wrapper --mode plan"
`)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	stubSwitchAgyPath(t)
	var lookedUp string
	lookPathHarness = func(name string) (string, error) {
		lookedUp = name
		return "", os.ErrNotExist
	}
	source := switchPreviewClaude(t, "", "11111111-2222-3333-4444-555555555555")
	p := PreviewSwitch(cfg, source, SwitchPreviewTarget{Harness: "agy"})
	if lookedUp != "/opt/tools/agy-wrapper" || p.Refusal == nil || p.Refusal.Code != "target-harness-missing" {
		t.Fatalf("lookup=%q refusal=%#v", lookedUp, p.Refusal)
	}

	export := &ContextExport{
		Manifest: ContextManifest{
			Source: ContextSourceIdentity{
				InstanceID: source.ID, Tool: "claude", SessionID: source.ClaudeSessionID,
				ProjectPath: source.ProjectPath,
			},
			Continuity: "native",
		},
		Payload: []byte("$(touch /tmp/never-run)\n`echo unsafe`"), portable: true,
	}
	plan, err := BuildFreshTargetLaunchPlan(export, FreshTargetLaunchOptions{TargetHarness: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.NativeCommand != "/opt/tools/agy-wrapper --mode plan" || len(plan.NativeArgs) != 0 {
		t.Fatalf("wrapper changed: %#v", plan)
	}
	if err := stageCrossHarnessPayload(plan); err != nil {
		t.Fatal(err)
	}
	target := newCrossHarnessTarget(plan)
	command, embedded, err := crossHarnessPlanCommand(target, plan, "")
	if err != nil || embedded || !strings.Contains(command, plan.NativeCommand) ||
		strings.Contains(command, "never-run") || strings.Contains(command, "echo unsafe") ||
		strings.Contains(command, plan.PayloadPath) || strings.Contains(command, "agent-deck-handoff") {
		t.Fatalf("unsafe launch command=%q embedded=%t err=%v", command, embedded, err)
	}
	if _, err := antigravitySwitchExecutable("env MODE=plan ./agy-wrapper"); err == nil {
		t.Fatal("accepted a relative Antigravity executable")
	}
	for _, selector := range []string{"--conversation=" + switchAgyID, "--resume", "--continue", "--fork"} {
		if _, err := antigravitySwitchExecutable("agy " + selector); err == nil {
			t.Fatalf("accepted selector %q", selector)
		}
	}
}

func TestSwitchAntigravityObservation(t *testing.T) {
	_, source := seededCrossHarnessExecutorSource(t)
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_DATA_DIR", dir)
	oldID := "bbbbbbbb-cccc-dddd-eeee-ffffffffffff"
	for _, path := range []string{
		filepath.Join(dir, "conversations", oldID+".db"),
		filepath.Join(dir, "presence", oldID+".lock"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	target := &Instance{ID: "agy-target", Tool: "antigravity", ProjectPath: source.ProjectPath}
	expected := FreshTargetIdentity{InstanceID: target.ID, Tool: target.Tool}
	observer := NewNativeCrossHarnessTargetObserver()
	baseline := observer.PrepareTargetObservation(target, expected)
	raw, err := json.Marshal(baseline)
	if err != nil {
		t.Fatal(err)
	}
	var restored crossHarnessObservationBaseline
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.AntigravitySnapshot == nil || !restored.AntigravitySnapshot.IDs[oldID] {
		t.Fatalf("lost prior IDs: %s", raw)
	}

	for _, tc := range []struct {
		name    string
		id      string
		foreign bool
		alive   bool
		ready   bool
	}{
		{"old", oldID, false, true, false},
		{"foreign", switchAgyID, true, true, false},
		{"ambiguous", "", false, true, false},
		{"missing", "", false, true, false},
		{"dead", switchAgyID, false, false, false},
		{"invalid", "../bad", false, true, false},
		{"fresh", switchAgyID, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := NewNativeCrossHarnessTargetObserver()
			o.RestoreTargetObservation(target, restored)
			o.Reader.ProcessAlive = func(*Instance) (bool, error) { return tc.alive, nil }
			o.Reader.LiveAntigravityID = func(*Instance) string { return tc.id }
			o.Reader.AntigravityBoundElsewhere = func(*Instance, string) bool { return tc.foreign }
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			evidence, err := o.ObserveTarget(ctx, target, expected)
			if tc.ready {
				if err != nil || !evidence.Ready || evidence.SessionID != switchAgyID {
					t.Fatalf("fresh evidence=%#v err=%v", evidence, err)
				}
			} else if err == nil || evidence.Ready {
				t.Fatalf("accepted insufficient evidence: %#v", evidence)
			}
		})
	}
	if target.AntigravitySessionID != "" {
		t.Fatal("observer published a binding before executor validation")
	}
	if _, ready := observeAntigravitySwitch(target, expected, nil, observer.Reader); ready {
		t.Fatal("missing snapshot was accepted")
	}
}

type switchAgyLifecycle struct {
	executorFakeLifecycle
}

func (l *switchAgyLifecycle) StartTarget(ctx context.Context, target *Instance, plan *FreshTargetLaunchPlan) error {
	// The fake has no tmux server. Keep binding writes in the temporary fixture.
	target.tmuxSession = nil
	return l.executorFakeLifecycle.StartTarget(ctx, target, plan)
}

func TestSwitchAntigravityPendingKeepsSource(t *testing.T) {
	for _, name := range []string{"old", "foreign", "ambiguous", "missing"} {
		t.Run(name, func(t *testing.T) {
			cfg, source := seededCrossHarnessExecutorSource(t)
			stubSwitchAgyPath(t)
			dir := t.TempDir()
			t.Setenv("ANTIGRAVITY_DATA_DIR", dir)
			if name == "old" {
				path := filepath.Join(dir, "conversations", switchAgyID+".db")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			o := NewNativeCrossHarnessTargetObserver()
			o.Reader.ProcessAlive = func(*Instance) (bool, error) { return true, nil }
			o.Reader.LiveAntigravityID = func(*Instance) string {
				cancel()
				if name == "missing" || name == "ambiguous" {
					return ""
				}
				return switchAgyID
			}
			o.Reader.AntigravityBoundElsewhere = func(*Instance, string) bool { return name == "foreign" }
			lifecycle := &switchAgyLifecycle{}
			result, err := ExecuteCrossHarnessSwitch(ctx, cfg, source, CrossHarnessSwitchOptions{
				Target: SwitchPreviewTarget{Harness: "antigravity"},
			}, CrossHarnessSwitchDependencies{
				Store: &executorFakeStore{targets: map[string]*Instance{}}, Lifecycle: lifecycle,
				Observer: o, SourceOwnership: executorSourceOwnership(),
			})
			if !errors.Is(err, ErrCrossHarnessPending) || result == nil || !result.Pending ||
				result.TargetReady || lifecycle.calls != 1 || !source.ArchivedAt.IsZero() ||
				source.SupersededBy != "" || result.Target.AntigravitySessionID != "" {
				t.Fatalf("source was not preserved: result=%#v err=%v", result, err)
			}
		})
	}
}

func TestSwitchClaudeAntigravityClaudeRoundTrip(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	t.Setenv("ANTIGRAVITY_DATA_DIR", t.TempDir())
	stubSwitchAgyPath(t)
	stubSwitchAgyExport(t)

	store := &executorFakeStore{targets: map[string]*Instance{}}
	lifecycle := &switchAgyLifecycle{}
	o := NewNativeCrossHarnessTargetObserver()
	o.PollInterval = time.Millisecond
	o.Reader.ProcessAlive = func(*Instance) (bool, error) { return true, nil }
	probes := 0
	o.Reader.LiveAntigravityID = func(*Instance) string {
		probes++
		if lifecycle.calls == 0 || probes == 1 {
			return ""
		}
		return switchAgyID
	}
	o.Reader.AntigravityBoundElsewhere = func(*Instance, string) bool { return false }
	deps := CrossHarnessSwitchDependencies{
		Store: store, Lifecycle: lifecycle, Observer: o, SourceOwnership: executorSourceOwnership(),
	}
	first, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, CrossHarnessSwitchOptions{
		Target: SwitchPreviewTarget{Harness: "agy"}, Timeout: 2 * time.Second,
	}, deps)
	if err != nil || first == nil || !first.TargetReady || first.Pending || probes < 2 ||
		first.Target.AntigravitySessionID != switchAgyID || source.ArchivedAt.IsZero() {
		t.Fatalf("Claude to Antigravity: result=%#v err=%v probes=%d", first, err, probes)
	}
	if source.SupersededBy != first.Target.ID || first.Target.ID == source.ID {
		t.Fatal("first transfer did not preserve distinct lineage")
	}

	back := SwitchPreviewTarget{Harness: "claude", Account: "personal"}
	plan, err := BuildFreshTargetLaunchPlanForInstance(cfg, first.Target, back, 4096)
	if err != nil {
		t.Fatal(err)
	}
	deps.Observer = &executorFakeObserver{evidence: &CrossHarnessTargetEvidence{
		InstanceID: plan.Target.InstanceID, Tool: "claude", SessionID: plan.Target.SessionID,
		Ready: true, Evidence: "claude-native-hook",
	}}
	second, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, first.Target, CrossHarnessSwitchOptions{
		Target: back, MaxBytes: 4096,
	}, deps)
	if err != nil || second == nil || !second.TargetReady || second.Pending ||
		second.Target.Tool != "claude" || second.Target.ClaudeSessionID == source.ClaudeSessionID ||
		second.Target.ID == source.ID || first.Target.ArchivedAt.IsZero() ||
		first.Target.SupersededBy != second.Target.ID || lifecycle.calls != 2 {
		t.Fatalf("Antigravity to Claude: result=%#v err=%v", second, err)
	}
	payload, err := readStagedCrossHarnessPayload(lifecycle.plan)
	if err != nil || !strings.Contains(string(payload), "completed answer") {
		t.Fatalf("return handoff lost projected text: %v", err)
	}
	// Claude reads the staged file at exec time. The text itself must never be
	// part of the command.
	command, _, err := crossHarnessPlanCommand(second.Target, lifecycle.plan, "")
	if err != nil || strings.Contains(command, "completed answer") ||
		!strings.Contains(command, lifecycle.plan.PayloadPath) {
		t.Fatalf("return handoff entered launch command: %q %v", command, err)
	}
}

func TestComposerSafeText(t *testing.T) {
	for in, want := range map[string]string{
		"a\r\nb\rc\td":          "a\nb\nc\td",
		"x\x1b[201~y\x00\x7fz":  "x[201~yz",
		"c1 \u009b31m":          "c1 31m",
		"raw \x9b byte":         "raw \uFFFD byte",
		"Grüße 世界 🙂\nnext line": "Grüße 世界 🙂\nnext line",
	} {
		got := composerSafeText(in)
		if got != want || composerSafeText(got) != got {
			t.Errorf("composerSafeText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSwitchHarnessKeepsCustomToolNames(t *testing.T) {
	seededCrossHarnessExecutorSource(t)
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tools == nil {
		cfg.Tools = map[string]ToolDef{}
	}
	cfg.Tools["MyClaude"] = ToolDef{Command: "my-claude", CompatibleWith: "claude"}
	cfg.Tools["MyCodex"] = ToolDef{Command: "my-codex", CompatibleWith: "codex"}
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	for name, want := range map[string]string{"MyClaude": "claude", "MyCodex": "codex", "Claude": "claude", "AGY": "antigravity", "unknown": ""} {
		if got := canonicalSwitchHarness(name); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	if got := determineCapability("MyClaude", "MyClaude"); got != CapabilityNativeResume {
		t.Errorf("custom Claude tool lost its native switch: %v", got)
	}
}

func TestSwitchAntigravityUnconfirmedHandoff(t *testing.T) {
	target := &Instance{ID: "x", Tool: "antigravity"}
	if err := antigravityHandoffDelivery(target); err != nil {
		t.Fatal(err)
	}
	target.noteFirstMessage(firstMessageNotConfirmed)
	if err := antigravityHandoffDelivery(target); err == nil {
		t.Fatal("a handoff that may still be in the input box counts as delivered")
	}
}

// An unconfirmed handoff is never sent twice while its target exists. Once the
// user removed the target, switching again starts over.
func TestSwitchAntigravityStartsOverAfterTargetRemoval(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	stubSwitchAgyPath(t)
	t.Setenv("ANTIGRAVITY_DATA_DIR", t.TempDir())
	store := &executorFakeStore{targets: map[string]*Instance{}}
	lifecycle := &switchAgyLifecycle{}
	lifecycle.err = errors.New("folder trust is open")
	run := func() (*CrossHarnessSwitchResult, error) {
		return ExecuteCrossHarnessSwitch(context.Background(), cfg, source, CrossHarnessSwitchOptions{
			Target: SwitchPreviewTarget{Harness: "antigravity"},
		}, CrossHarnessSwitchDependencies{
			Store: store, Lifecycle: lifecycle, Observer: NewNativeCrossHarnessTargetObserver(),
			SourceOwnership: executorSourceOwnership(),
		})
	}
	for range 2 {
		result, err := run()
		if !errors.Is(err, ErrCrossHarnessPending) || lifecycle.calls != 1 || !source.ArchivedAt.IsZero() {
			t.Fatalf("result=%#v calls=%d err=%v", result, lifecycle.calls, err)
		}
		if strings.Count(result.MissingContract, "remove it and switch again") != 1 {
			t.Fatalf("no way out named: %q", result.MissingContract)
		}
	}
	// The user goes on working in the old session, then removes the new one.
	path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", ConvertToClaudeDirName(source.ProjectPath), source.ClaudeSessionID+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"sessionId":"` + source.ClaudeSessionID + `","type":"user","message":{"role":"user","content":"a new turn"}}` + "\n")
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	if _, err := run(); err == nil || lifecycle.calls != 1 {
		t.Fatalf("sent again while the first target exists: calls=%d err=%v", lifecycle.calls, err)
	}
	clear(store.targets)
	if _, err := run(); !errors.Is(err, ErrCrossHarnessPending) || lifecycle.calls != 2 {
		t.Fatalf("removal did not allow a new attempt: calls=%d err=%v", lifecycle.calls, err)
	}
}

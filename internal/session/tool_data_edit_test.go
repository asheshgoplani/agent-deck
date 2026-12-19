package session

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// toolDataFixtures are instances that set (and clear) every extras-zone key
// instanceToRow writes, so a single-pass edit that drops, reorders or
// double-applies one shows up as a byte difference.
func toolDataFixtures() []*Instance {
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	bare := NewInstance("bare", "/tmp/p")
	bare.ID = "fx-bare"

	full := NewInstance("full", "/tmp/p")
	full.ID = "fx-full"
	full.Tool = "claude"
	full.ClaudeSessionID = "c-1"
	full.IdleTimeoutSecs = 90
	full.Favorite = true
	full.SubcommandPassthrough = true
	full.TrackCommandExit = true
	full.IdentityInjectionDisabled = true
	full.ReportsTo = "parent-1"
	full.ForkedFrom = "origin-1"
	full.ContextLevel = "full"
	full.InstructionsFiles = []string{"a.md", "b <&> c.md"}
	full.QueuedMessage = "hello \"quoted\" <b>"
	full.PromptSuggestions = "off"
	full.WaitTimeout = "5m"
	full.IntendedSwitch = &IntendedSwitch{Account: "work", Model: "m", Reason: "r", At: at, ExpiresAt: at.Add(time.Hour)}
	full.LimitVerdictResetAt = at
	full.LastStartedAt = at
	full.GenericSessionID = "g-1"
	full.GenericDetectedAt = at
	full.GenericSessionTool = "mytool"
	full.GenericSessionCommand = "mytool --x"
	full.GenericSessionLocation = "/tmp/loc"
	full.lastActivityAt = at
	full.DeepSeekTask = "  task  "
	full.HermesSessionID = "h-1"
	full.AntigravitySessionID = "ag-1"
	full.AntigravityDetectedAt = at
	full.antigravityForkParentID = "ag-0"
	full.SupersededBy = "next"
	full.Supersedes = "prev"

	cleared := NewInstance("cleared", "/tmp/p")
	cleared.ID = "fx-cleared"
	cleared.favoriteCleared = true
	cleared.reportsToCleared = true
	cleared.genericSessionIDCleared = true
	cleared.antigravitySessionCleared = true
	cleared.ClaudeSessionID = "c-2"

	return []*Instance{bare, full, cleared}
}

// chainedExtras is instanceToRow's extras zone written the way it was before
// the single pass: one public Write*ToToolData helper (one decode and one
// encode) per key, in the same order and under the same conditions.
func chainedExtras(t *testing.T, inst *Instance) json.RawMessage {
	t.Helper()
	row, err := instanceToRow(inst)
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild from the positional blob only: drop every extras key the
	// single pass wrote, then replay the chain.
	base := statedb.MarshalToolData(
		inst.ClaudeSessionID, inst.ClaudeDetectedAt,
		inst.GeminiSessionID, inst.GeminiDetectedAt,
		inst.GeminiYoloMode, inst.GeminiModel,
		"", time.Time{},
		inst.CodexSessionID, inst.CodexDetectedAt,
		inst.LatestPrompt, inst.Notes, inst.LoadedMCPNames,
		inst.ToolOptionsJSON,
		nil, inst.SandboxContainer,
		inst.SSHHost, inst.SSHRemotePath,
		inst.MultiRepoEnabled, inst.AdditionalPaths,
		inst.MultiRepoTempDir, nil,
		inst.Channels, inst.ExtraArgs, inst.Plugins,
		inst.PluginChannelLinkDisabled, inst.AutoLinkedChannels, inst.Color,
	)
	td := base
	td = WriteIdleTimeoutSecsToToolData(td, inst.IdleTimeoutSecs)
	td = WriteFavoriteToToolData(td, inst.Favorite, inst.favoriteCleared)
	td = WriteSubcommandPassthroughToToolData(td, inst.SubcommandPassthrough)
	td = writeTrackCommandExitToToolData(td, inst.TrackCommandExit)
	if inst.launchUnrecorded.Load() {
		td = writeLaunchDecisionToToolData(td, row.TmuxSession, inst.LaunchedTool, inst.PiSocketExported)
	}
	td = WriteIdentityInjectionDisabledToToolData(td, inst.IdentityInjectionDisabled)
	td = WriteConductorNameToToolData(td, inst.storedConductorName())
	td = WriteReportsToToToolData(td, inst.ReportsTo, inst.reportsToCleared)
	td = WriteForkedFromToToolData(td, inst.ForkedFrom)
	td = WriteContextLevelToToolData(td, inst.ContextLevel)
	td = WriteInstructionsFilesToToolData(td, inst.InstructionsFiles)
	td = WriteQueuedMessageToToolData(td, inst.QueuedMessage)
	td = WritePromptSuggestionsToToolData(td, inst.PromptSuggestions)
	td = WriteWaitTimeoutToToolData(td, inst.WaitTimeout)
	td = WriteIntendedSwitchToToolData(td, inst.IntendedSwitch)
	td = WriteLimitVerdictResetToToolData(td, inst.LimitVerdictResetAt)
	if inst.ClaudeSessionID != "" {
		td = WriteClaudeSessionUnverifiedToToolData(td, inst.claudeSessionIDIsUnverified())
	}
	td = WriteLastStartedAtToToolData(td, inst.LastStartedAt)
	td = WriteOpenCodeSessionDirToToolData(td, "", "")
	td = WriteGenericSessionIDToToolData(td, inst.GenericSessionID, inst.GenericDetectedAt, inst.genericSessionIDCleared)
	td = WriteGenericSessionScopeToToolData(td, inst.GenericSessionTool, inst.GenericSessionCommand, inst.GenericSessionLocation, inst.genericSessionIDCleared)
	td = WriteLastActivityAtToToolData(td, inst.LastActivityAt())
	td = WriteDeepSeekTaskToToolData(td, inst.DeepSeekTask)
	td = WriteHermesSessionIDToToolData(td, inst.HermesSessionID)
	td = WriteKimiSessionIDToToolData(td, inst.KimiSessionID)
	td = WriteAntigravitySessionIDToToolData(td, inst.AntigravitySessionID, inst.AntigravityDetectedAt, inst.antigravitySessionCleared)
	td = WriteAntigravityForkParentToToolData(td, inst.antigravityForkParentID)
	td = WriteCrossHarnessLineageToToolData(td, inst.SupersededBy, inst.Supersedes)
	return td
}

// TestInstanceToRowToolDataMatchesChainedWriters pins the stored bytes: the
// single-pass extras edit must produce exactly what the per-key helper chain
// produced, or every load would see a changed row and every save would
// rewrite rows nobody touched.
func TestInstanceToRowToolDataMatchesChainedWriters(t *testing.T) {
	for _, inst := range toolDataFixtures() {
		t.Run(inst.ID, func(t *testing.T) {
			row, err := instanceToRow(inst)
			if err != nil {
				t.Fatal(err)
			}
			want := chainedExtras(t, inst)
			if string(row.ToolData) != string(want) {
				t.Fatalf("tool_data differs from the chained writers\n got: %s\nwant: %s", row.ToolData, want)
			}
		})
	}
}

// TestInstanceToRowEncodesToolDataOnce bounds the allocations of one row
// conversion. Every load converts every session once (the save snapshot) and
// every save converts it again; decoding and re-encoding the whole tool_data
// blob once per extras key cost ~25 round trips per row.
func TestInstanceToRowEncodesToolDataOnce(t *testing.T) {
	inst := toolDataFixtures()[1]
	allocs := testing.AllocsPerRun(50, func() {
		if _, err := instanceToRow(inst); err != nil {
			t.Fatal(err)
		}
	})
	const max = 450
	if allocs > max {
		t.Fatalf("instanceToRow: %.0f allocs per row, want <= %d (tool_data decoded/encoded per key again?)", allocs, max)
	}
	t.Logf("instanceToRow: %.0f allocs per row", allocs)
}

func BenchmarkInstanceToRow(b *testing.B) {
	for _, inst := range toolDataFixtures()[:2] {
		b.Run(fmt.Sprintf("fixture=%s", inst.ID), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := instanceToRow(inst); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

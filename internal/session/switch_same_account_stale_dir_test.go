package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A running session on account "work" whose account config_dir was changed
// in config.toml after it started keeps running on a scratch generation
// seeded from the old dir. Switching it onto "work" again must not be a
// no-op just because the account NAME matches: it has to restart the session
// (same conversation, new scratch generation from the configured dir).
func TestSwitchSameAccount_StaleLiveConfigDir(t *testing.T) {
	const sid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	const turn = `{"type":"user","sessionId":"` + sid + `","message":{"role":"user","content":"hello"}}` + "\n"
	other := strings.Replace(turn, "hello", "other", 1)
	last := strings.TrimSuffix(other, "\n")
	const partial = `{"type":"assistant","sessionId":`
	cases := []struct {
		name         string
		running      bool
		seededFrom   string // "old", "account" or "" (no scratch generation)
		noStart      bool
		store        string
		explicitID   string
		diskOnly     bool
		changedID    bool
		afterStop    string
		beforeStop   string
		appendOnStop string
		syncCopies   bool
		staleScratch bool
		liveScratch  bool
		lostAtStart  bool
		olderAtStart bool
		thirdProfile bool
		wantError    bool
		wantRestart  bool
		wantText     string
	}{
		{name: "scratch seeded from old dir restarts", store: "shared", running: true, seededFrom: "old", wantRestart: true, wantText: "restarted onto"},
		{name: "identical separate stores resume", running: true, seededFrom: "old", store: "copy", wantRestart: true, wantText: "restarted onto"},
		{name: "live scratch holds private projects after reload", running: true, liveScratch: true, store: "copy", wantError: true},
		{name: "source only", running: true, seededFrom: "old", wantError: true},
		{name: "stale target", running: true, seededFrom: "old", store: "stale", wantError: true},
		{name: "disk scan is not ownership", running: true, seededFrom: "old", store: "copy", diskOnly: true, wantError: true},
		{name: "command selects another id", running: true, seededFrom: "old", store: "copy", explicitID: "11111111-2222-3333-4444-555555555555", wantError: true},
		{name: "source advances on stop", running: true, seededFrom: "old", store: "copy", afterStop: turn + turn + turn, wantError: true},
		{name: "torn append obscures final turn", running: true, seededFrom: "old", store: "shared", beforeStop: turn + last, appendOnStop: partial, wantError: true},
		{name: "torn append after spaces obscures final turn", running: true, seededFrom: "old", store: "copy", beforeStop: turn + last + "  ", appendOnStop: partial, syncCopies: true, wantError: true},
		{name: "torn append on new line preserves final turn", running: true, seededFrom: "old", store: "shared", beforeStop: turn + last, appendOnStop: " \r\n" + partial, wantRestart: true, wantText: "restarted onto"},
		{name: "stop finishes a partial turn", running: true, seededFrom: "old", store: "shared", beforeStop: turn + last[:len(last)-1], appendOnStop: "}", wantRestart: true, wantText: "restarted onto"},
		{name: "shared final append", running: true, seededFrom: "old", store: "shared", afterStop: turn + turn + other, wantRestart: true, wantText: "restarted onto"},
		{name: "shared rollback at stop", running: true, seededFrom: "old", store: "shared", afterStop: turn, wantError: true},
		{name: "shared same size rewrite at stop", running: true, seededFrom: "old", store: "shared", afterStop: other + turn, wantError: true},
		{name: "longer replacement at stop", running: true, seededFrom: "old", store: "shared", afterStop: other + turn + turn, wantError: true},
		{name: "both copies rolled back", running: true, seededFrom: "old", store: "copy", afterStop: turn, syncCopies: true, wantError: true},
		{name: "both copies appended", running: true, seededFrom: "old", store: "copy", afterStop: turn + turn + other, syncCopies: true, wantRestart: true, wantText: "restarted onto"},
		{name: "launch keeps old scratch with shared projects", running: true, seededFrom: "old", store: "shared", staleScratch: true, wantError: true},
		{name: "launch changes identity", running: true, seededFrom: "old", store: "copy", changedID: true, wantError: true},
		{name: "launch finds an older copy", running: true, seededFrom: "old", store: "copy", olderAtStart: true, wantError: true},
		{name: "shared store rolls back at launch", running: true, seededFrom: "old", store: "shared", olderAtStart: true, wantError: true},
		{name: "launch falls back to fresh with same id", running: true, seededFrom: "old", store: "copy", lostAtStart: true, wantError: true},
		{name: "launch must not import another profile", thirdProfile: true, running: true, seededFrom: "old", store: "copy", lostAtStart: true, wantError: true},
		{name: "scratch seeded from account dir stays a no-op", running: true, seededFrom: "account", wantText: "no-op"},
		{name: "no scratch and no live evidence stays a no-op", running: true, seededFrom: "", wantText: "no-op"},
		{name: "stopped session stays a no-op", running: false, seededFrom: "old", wantText: "no-op"},
		{name: "no-restart reports the stale dir without restarting", running: true, seededFrom: "old", noStart: true, wantText: "restart the session"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := withTempAgentDeckHome(t, `
[profiles.work.claude]
config_dir = "~/acct-work"
[profiles.previous.claude]
config_dir = "~/acct-previous"
`)
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			cfg, err := LoadUserConfig()
			require.NoError(t, err)
			project := filepath.Join(home, "project")
			require.NoError(t, os.MkdirAll(project, 0o755))
			accountDir := cfg.GetProfileClaudeConfigDir("work")
			require.NotEmpty(t, accountDir)
			oldDir := filepath.Join(home, "acct-old")
			for _, d := range []string{accountDir, oldDir} {
				require.NoError(t, os.MkdirAll(d, 0o700))
			}

			key := ConvertToClaudeDirName(project)
			write := func(dir, body string) {
				t.Helper()
				path := filepath.Join(dir, "projects", key, sid+".jsonl")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
			}
			initial := tc.beforeStop
			if initial == "" {
				initial = turn + turn
			}
			if tc.liveScratch {
				// The CLI reload does not have WorkerScratchConfigDir. Only the live
				// process points at this generation, whose projects are local files.
				require.NoError(t, os.WriteFile(filepath.Join(oldDir, scratchSourceMarker), []byte(filepath.Join(home, "old-profile")), 0600))
				prior := nativeSwitchLiveOffAccount
				nativeSwitchLiveOffAccount = func(*Instance, string) string { return oldDir }
				t.Cleanup(func() { nativeSwitchLiveOffAccount = prior })
			}
			write(oldDir, initial)
			if tc.thirdProfile {
				previous := cfg.GetProfileClaudeConfigDir("previous")
				write(previous, turn)
				require.NoError(t, os.WriteFile(filepath.Join(previous, "settings.json"), []byte(`{"cleanupPeriodDays":36500}`), 0o600))
			}
			switch tc.store {
			case "shared":
				require.NoError(t, os.Symlink(filepath.Join(oldDir, "projects"), filepath.Join(accountDir, "projects")))
			case "copy":
				write(accountDir, initial)
			case "stale":
				write(accountDir, turn)
			}
			scratch := ""
			if tc.seededFrom != "" {
				scratch = filepath.Join(home, "scratch", "generation-1")
				require.NoError(t, os.MkdirAll(scratch, 0o700))
				source := oldDir
				if tc.seededFrom == "account" {
					source = accountDir
				}
				require.NoError(t, os.Symlink(filepath.Join(source, "projects"), filepath.Join(scratch, "projects")))
				require.NoError(t, os.WriteFile(filepath.Join(scratch, ".agentdeck-scratch-source"), []byte(source+"\n"), 0o600))
			}

			for _, dir := range []string{oldDir, accountDir, scratch} {
				if dir != "" {
					require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"cleanupPeriodDays":36500}`), 0o600))
				}
			}

			origRunning, origStart, origStop := nativeSwitchRunning, nativeSwitchStart, nativeSwitchStop
			t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStart, nativeSwitchStop = origRunning, origStart, origStop })
			nativeSwitchRunning = func(*Instance) bool { return tc.running }
			stops, starts := 0, 0
			nativeSwitchStop = func(*Instance) error {
				stops++
				if tc.appendOnStop != "" {
					appendRecord := func(dir string) {
						t.Helper()
						f, err := os.OpenFile(filepath.Join(dir, "projects", key, sid+".jsonl"), os.O_WRONLY|os.O_APPEND, 0)
						require.NoError(t, err)
						_, err = f.WriteString(tc.appendOnStop)
						require.NoError(t, f.Close())
						require.NoError(t, err)
					}
					appendRecord(oldDir)
					if tc.syncCopies {
						appendRecord(accountDir)
					}
				}
				if tc.afterStop != "" {
					write(oldDir, tc.afterStop)
					if tc.syncCopies {
						write(accountDir, tc.afterStop)
					}
				}
				return nil
			}
			var command string
			nativeSwitchStart = func(i *Instance) error {
				starts++
				if tc.lostAtStart {
					write(accountDir, "")
				} else if tc.olderAtStart {
					write(accountDir, turn)
				}
				if !tc.staleScratch {
					i.prepareWorkerScratchConfigDirForSpawn()
				}
				i.ensureClaudeSessionIDFromDisk()
				command = i.buildClaudeResumeCommand()
				if tc.changedID {
					i.ClaudeSessionID = "11111111-2222-3333-4444-555555555555"
				}
				return nil
			}

			inst := &Instance{ID: "same-acct-" + strings.ReplaceAll(tc.name, " ", "-"), Title: "worker", ProjectPath: project, GroupPath: "test", Tool: "claude", Command: "claude", Account: "work", ClaudeSessionID: sid, Status: StatusWaiting, CreatedAt: time.Now(), WorkerScratchConfigDir: scratch}

			if tc.store == "shared" {
				inst.Channels = []string{"plugin:telegram@claude-plugins-official"}
			}
			if tc.explicitID != "" {
				inst.Command = "claude --session-id " + tc.explicitID
			}
			if tc.diskOnly {
				inst.markClaudeSessionIDFromDiskScan(sid)
			}
			result, err := ExecuteHarnessSwitch(cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "work"}, NoStart: tc.noStart})
			if tc.appendOnStop != "" {
				data, readErr := os.ReadFile(filepath.Join(oldDir, "projects", key, sid+".jsonl"))
				require.NoError(t, readErr)
				require.Equal(t, initial+tc.appendOnStop, string(data), "refresh must leave the final flush untouched")
			}
			if tc.wantError {
				require.Errorf(t, err, "stops=%d starts=%d fresh=%t", stops, starts, strings.Contains(command, "--session-id "))
				require.Nil(t, result)
				if tc.staleScratch || tc.lostAtStart || tc.olderAtStart {
					require.Empty(t, command, "no command may launch against changed bytes")
					if tc.lostAtStart {
						data, err := os.ReadFile(filepath.Join(accountDir, "projects", key, sid+".jsonl"))
						require.NoError(t, err)
						require.Empty(t, data, "another profile must not fill the empty destination")
					}
				}
				if tc.staleScratch || tc.lostAtStart || tc.olderAtStart || tc.changedID {
					require.Equal(t, 1, starts)
				} else {
					require.Zero(t, starts)
					if tc.afterStop != "" || tc.appendOnStop != "" {
						require.Equal(t, 1, stops)
					} else {
						require.Zero(t, stops)
					}
					require.Equal(t, sid, inst.ClaudeSessionID)
				}
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.Committed)
			require.Equal(t, "work", result.NewAccount)
			require.Equal(t, "work", inst.Account)
			require.Equal(t, sid, inst.ClaudeSessionID, "the conversation id must be kept")
			require.Contains(t, result.Conversation, tc.wantText)
			if tc.wantRestart {
				require.Equal(t, 1, stops, "the stale session must be stopped once")
				require.Equal(t, 1, starts, "the stale session must be started once (resume onto a new generation)")
				require.True(t, result.Restarted)
				require.Contains(t, command, "--resume "+sid)
				require.NotContains(t, command, "--session-id ")
				require.Equal(t, inst.ClaudeSessionID, result.nativeTarget.ClaudeID)
				if tc.store == "shared" {
					require.NotEmpty(t, inst.WorkerScratchConfigDir)
					require.NotEqual(t, scratch, inst.WorkerScratchConfigDir)
					require.Contains(t, command, "CLAUDE_CONFIG_DIR="+inst.WorkerScratchConfigDir)
				}
			} else {
				require.Zero(t, stops)
				require.Zero(t, starts)
				require.False(t, result.Restarted)
			}
		})
	}
}

// Both stores can contain identical bytes while the first turn is still
// being written. Only an interrupted append after a complete turn is safe.
func TestSwitchSameAccount_RefreshNeedsARecord(t *testing.T) {
	const sid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	const part = `{"type":"user","sessionId":"` + sid + `","message":`
	const turn = part + `{"role":"user","content":"hello"}}`
	const metadata = `{"type":"progress","sessionId":"` + sid + `"}` + "\n"
	for _, tc := range []struct {
		name, body string
		resumable  bool
	}{
		{"complete", turn + "\n", true},
		{"no-terminator", turn, true},
		{"complete-plus-torn", turn + "\n" + part, true},
		{"torn-only", part, false},
		{"torn-terminated", part + "\n", false},
		{"empty", "", false},
		{"metadata-plus-torn", metadata + part, false},
		{"unbound-turn", metadata + `{"type":"user","message":{"content":"hello"}}`, false},
		{"missing-message", `{"type":"user","sessionId":"` + sid + `"}`, false},
		{"null-message", part + `null}`, false},
		{"sidechain-only", part + `{"content":"hello"},"isSidechain":true}`, false},
		{"string-message", part + `"hello"}`, true},
		{"assistant", metadata + `{"type":"assistant","sessionId":"` + sid + `","message":{"content":[{"type":"text","text":"hello"}]}}`, true},
		{"foreign-after-turn", turn + "\n" + strings.Replace(turn, sid, "other", 1), false},
		{"malformed-prefix", part + "\n" + turn, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, home, project, restore := setupSwitchStaleDestinationFixture(t)
			defer restore()
			require.NoError(t, os.MkdirAll(project, 0o700))
			for _, account := range []string{"personal", "seminno"} {
				writeAccountTranscript(t, home, account, project, sid, tc.body)
				require.NoError(t, os.WriteFile(filepath.Join(home, ".claude-"+account, "settings.json"), []byte(`{"cleanupPeriodDays":36500}`), 0o600))
			}
			source := cfg.GetProfileClaudeConfigDir("personal")
			scratch := filepath.Join(home, "scratch")
			require.NoError(t, os.MkdirAll(scratch, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(scratch, "settings.json"), []byte(`{"cleanupPeriodDays":36500}`), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(scratch, scratchSourceMarker), []byte(source), 0o600))
			require.NoError(t, os.Symlink(filepath.Join(source, "projects"), filepath.Join(scratch, "projects")))

			nativeSwitchRunning = func(*Instance) bool { return true }
			stops, starts := 0, 0
			nativeSwitchStop = func(*Instance) error { stops++; return nil }
			nativeSwitchStart = func(i *Instance) error {
				starts++
				i.prepareWorkerScratchConfigDirForSpawn()
				i.ensureClaudeSessionIDFromDisk()
				require.Contains(t, i.buildClaudeResumeCommand(), "--resume "+sid)
				return nil
			}
			inst := &Instance{ID: "refresh-" + tc.name, Title: "worker", ProjectPath: project, GroupPath: "test", Tool: "claude", Command: "claude", Account: "seminno", ClaudeSessionID: sid, Status: StatusWaiting, WorkerScratchConfigDir: scratch}
			result, err := ExecuteHarnessSwitch(cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "seminno"}})
			if !tc.resumable {
				require.Zero(t, stops, "must refuse before stopping the worker")
				require.Zero(t, starts)
				require.Error(t, err)
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.True(t, result.Restarted)
			require.Equal(t, 1, stops)
			require.Equal(t, 1, starts)
		})
	}
}

func TestSwitchSameAccount_RefreshFileChanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "record")
	require.NoError(t, os.WriteFile(path, []byte("fixture"), 0600))
	candidate := TranscriptCandidate{Path: path, Size: 7}
	data, err := readRefreshTranscript(candidate)
	require.NoError(t, err)
	require.Equal(t, "fixture", string(data))
	candidate.Size = 6
	_, err = readRefreshTranscript(candidate)
	require.Error(t, err)
	candidate.Path = filepath.Join(dir, "link")
	candidate.Size = 7
	require.NoError(t, os.Symlink(path, candidate.Path))
	_, err = readRefreshTranscript(candidate)
	require.Error(t, err)
}

func TestSwitchSameAccountScratchMarker(t *testing.T) {
	old := nativeSwitchLiveOffAccount
	t.Cleanup(func() { nativeSwitchLiveOffAccount = old })
	nativeSwitchLiveOffAccount = func(*Instance, string) string { return "" }
	for _, kind := range []string{"symlink", "oversized", "regular"} {
		t.Run(kind, func(t *testing.T) {
			account, scratch := t.TempDir(), t.TempDir()
			path := filepath.Join(scratch, scratchSourceMarker)
			data := account + "\n"
			if kind == "oversized" {
				data += strings.Repeat(" ", 65536)
			}
			if kind == "symlink" {
				require.NoError(t, os.Symlink(filepath.Join(account, "source"), path))
				path = filepath.Join(account, "source")
			}
			require.NoError(t, os.WriteFile(path, []byte(data), 0600))
			require.Equal(t, kind == "regular", settleRunsOnAccount(scratch, account))
			got := offAccountClaudeDir(&Instance{WorkerScratchConfigDir: scratch}, t.TempDir())
			require.Equal(t, kind == "regular", got == scratch)
		})
	}
}

func TestSwitchSameAccountSpawnBoundary(t *testing.T) {
	const sid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	const turn = `{"type":"user","sessionId":"` + sid + `","message":{"role":"user","content":"hello"}}` + "\n"
	for _, stage := range []string{"before-build", "after-prepare", "unverified-command"} {
		t.Run(stage, func(t *testing.T) {
			home := withTempAgentDeckHome(t, `
[profiles.work.claude]
config_dir = "~/acct-work"
`)
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			t.Setenv("PATH", t.TempDir()) // Even on regression, no tmux or tool may start.
			project := t.TempDir()
			i := NewInstanceWithTool("worker", project, "claude")
			i.Account, i.Command, i.ClaudeSessionID = "work", "claude", sid
			dir := filepath.Join(home, "acct-work")
			path := filepath.Join(dir, "projects", ConvertToClaudeDirName(project), sid+".jsonl")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			require.NoError(t, os.WriteFile(path, []byte(turn), 0600))
			root := claudeProjectsRoot(dir)
			refresh := claudeRefresh{account: "work", accountDir: dir, id: sid, sourceRoot: root, targetRoot: root}
			plan, err := refresh.afterStop(i, snapshotTranscript([]byte(turn)))
			require.NoError(t, err)
			i.switchResume.Store(plan)
			appendTurn := func() {
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				require.NoError(t, err)
				_, err = f.WriteString(turn)
				require.NoError(t, f.Close())
				require.NoError(t, err)
			}
			want := "refusing to launch a different conversation"
			if stage == "before-build" {
				appendTurn()
			} else {
				plan.beforeSpawn = func() {
					require.True(t, plan.built.Load())
					if stage == "unverified-command" {
						plan.built.Store(false)
					} else {
						appendTurn()
					}
				}
				want = "refusing to resume during account refresh: the transcript changed"
				if stage == "unverified-command" {
					want = "refusing an unverified launch"
				}
			}
			require.ErrorContains(t, i.Start(), want)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			if stage == "unverified-command" {
				require.Equal(t, turn, string(data))
			} else {
				require.Equal(t, turn+turn, string(data))
			}
		})
	}
}

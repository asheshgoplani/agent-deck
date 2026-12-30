package ui

// #924 follow-up — picking a Claude account from the TUI.
//
// The CLI could already create a session under a named account
// (`launch --account`) and move one between accounts
// (`session switch-account`), but the TUI could only DISPLAY the slot on the
// session card. These tests lock the two selection surfaces: the account row
// in the New Session dialog's Claude options panel, and the account row in the
// Edit Session dialog.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/quota"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
)

// withAccountsConfig points the config loader at a temp HOME whose config.toml
// declares the named accounts, and returns the loaded config.
func withAccountsConfig(t *testing.T, accounts ...string) *session.UserConfig {
	t.Helper()
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tempDir, ".config"))

	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	if err := os.MkdirAll(filepath.Join(tempDir, ".agent-deck"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	cfg := &session.UserConfig{Profiles: map[string]session.ProfileSettings{}}
	for _, name := range accounts {
		cfg.Profiles[name] = session.ProfileSettings{
			Claude: session.ProfileClaudeSettings{ConfigDir: filepath.Join(tempDir, ".claude-"+name)},
		}
	}
	if err := session.SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	session.ClearUserConfigCache()

	loaded, err := session.LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}
	return loaded
}

// A machine with a single login has nothing to choose between, so the row must
// not exist at all — no dead control, and no shifted focus indices for the
// options that were there before.
func TestClaudeOptionsAccountRowHiddenWithoutAccounts(t *testing.T) {
	p := NewClaudeOptionsPanel()
	before := p.getFocusCount()

	p.SetAccounts(nil)
	if p.hasAccountRow() {
		t.Fatal("no configured accounts must mean no account row")
	}
	if got := p.getFocusCount(); got != before {
		t.Errorf("focus count = %d, want %d unchanged when the row is hidden", got, before)
	}
	if strings.Contains(p.View(), "Account:") {
		t.Error("the panel must not render an account row it cannot populate")
	}
	if p.GetAccount() != "" {
		t.Errorf("GetAccount() = %q, want empty", p.GetAccount())
	}
}

// The row defaults to "inherit" (no per-session slot) so opening the dialog
// and pressing Enter keeps today's behaviour, and cycles through every
// configured account.
func TestClaudeOptionsAccountRowCycles(t *testing.T) {
	p := NewClaudeOptionsPanel()
	p.SetAccounts([]string{"personal", "work"})

	if !p.hasAccountRow() {
		t.Fatal("configured accounts must produce an account row")
	}
	if p.GetAccount() != "" {
		t.Errorf("default selection = %q, want inherit (empty)", p.GetAccount())
	}

	// Focus the row: it is the last focusable control in the panel.
	p.focusIndex = p.getFocusCount() - 1
	if got := p.getFocusType(); got != "account" {
		t.Fatalf("focus type at last index = %q, want \"account\"", got)
	}

	p.Update(tea.KeyMsg{Type: tea.KeyRight})
	if got := p.GetAccount(); got != "personal" {
		t.Errorf("after one right: %q, want \"personal\"", got)
	}
	p.Update(tea.KeyMsg{Type: tea.KeyRight})
	if got := p.GetAccount(); got != "work" {
		t.Errorf("after two rights: %q, want \"work\"", got)
	}
	// Wraps back to inherit rather than sticking on the last account.
	p.Update(tea.KeyMsg{Type: tea.KeyRight})
	if got := p.GetAccount(); got != "" {
		t.Errorf("after wrapping: %q, want inherit (empty)", got)
	}
	p.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if got := p.GetAccount(); got != "work" {
		t.Errorf("left from inherit: %q, want \"work\" (wrap backwards)", got)
	}

	view := p.View()
	for _, want := range []string{"Account:", "inherit", "personal", "work"} {
		if !strings.Contains(view, want) {
			t.Errorf("View() missing %q; got:\n%s", want, view)
		}
	}
}

// Space toggles every other control in this panel; the account row must follow
// the same convention rather than being keyboard-reachable but inert.
func TestClaudeOptionsAccountRowSpaceCycles(t *testing.T) {
	p := NewClaudeOptionsPanel()
	p.SetAccounts([]string{"work"})
	p.focusIndex = p.getFocusCount() - 1

	p.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
	if got := p.GetAccount(); got != "work" {
		t.Errorf("space on the account row: %q, want \"work\"", got)
	}
}

// SetDefaults is the panel's one config hook, so the New Session dialog picks
// up configured accounts without any extra wiring at the call site.
func TestClaudeOptionsSetDefaultsLoadsAccounts(t *testing.T) {
	cfg := withAccountsConfig(t, "work", "personal")

	p := NewClaudeOptionsPanel()
	p.SetDefaults(cfg)

	if !p.hasAccountRow() {
		t.Fatal("SetDefaults must populate the account row from [profiles.*.claude].config_dir")
	}
	p.SetAccount("work")
	if got := p.GetAccount(); got != "work" {
		t.Errorf("SetAccount/GetAccount round trip = %q, want \"work\"", got)
	}
	// An account that is no longer configured falls back to inherit rather
	// than selecting some unrelated neighbour.
	p.SetAccount("deleted-account")
	if got := p.GetAccount(); got != "" {
		t.Errorf("unknown account = %q, want inherit (empty)", got)
	}
}

// Fork inherits the parent session's slot, so the fork panel must stay as it
// was — no extra row, no shifted focus indices.
func TestClaudeOptionsAccountRowAbsentInForkMode(t *testing.T) {
	p := NewClaudeOptionsPanelForFork()
	p.SetAccounts([]string{"work"})
	if p.hasAccountRow() {
		t.Error("fork mode must not offer an account row")
	}
	if strings.Contains(p.View(), "Account:") {
		t.Error("fork view must not render an account row")
	}
}

// The Edit dialog is the only place a RUNNING session's account can be
// changed. The row must appear for claude sessions once accounts exist, and
// report the change through GetChanges so the commit path can route it into
// session.SwitchAccount.
func TestEditSessionDialogAccountRow(t *testing.T) {
	withAccountsConfig(t, "work", "personal")

	inst := sampleInstance()
	inst.Account = "personal"

	d := NewEditSessionDialog()
	d.Show(inst)

	idx := -1
	for i, f := range d.fields {
		if f.key == session.FieldAccount {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("a claude session on a machine with configured accounts must get an account row")
	}
	field := d.fields[idx]
	if got := field.pillOptions[field.pillCursor]; got != "personal" {
		t.Errorf("preselected account = %q, want the session's stored slot \"personal\"", got)
	}
	if got := field.pillLabels[0]; got != "inherit" {
		t.Errorf("first pill label = %q, want \"inherit\"", got)
	}

	// No edit → no change (a save-without-touching must not rewrite the slot).
	for _, c := range d.GetChanges(inst) {
		if c.Field == session.FieldAccount {
			t.Fatalf("untouched account row produced a change to %q", c.Value)
		}
	}

	// Move the pill to "work" and confirm it surfaces as a restart-required
	// change — the running process keeps the login it launched with.
	d.focusIndex = idx
	d.Update(tea.KeyMsg{Type: tea.KeyRight})
	var found *Change
	for i, c := range d.GetChanges(inst) {
		if c.Field == session.FieldAccount {
			found = &d.GetChanges(inst)[i]
		}
	}
	if found == nil {
		t.Fatal("moving the account pill must produce an account change")
	}
	if found.Value != "work" {
		t.Errorf("changed account = %q, want \"work\"", found.Value)
	}
	if found.IsLive {
		t.Error("an account change needs a restart; it must not be reported as live")
	}
}

// Without configured accounts the Edit dialog stays exactly as it was.
func TestEditSessionDialogAccountRowHiddenWithoutAccounts(t *testing.T) {
	withAccountsConfig(t)

	d := NewEditSessionDialog()
	d.Show(sampleInstance())
	for _, f := range d.fields {
		if f.key == session.FieldAccount {
			t.Fatal("no configured accounts must mean no account row")
		}
	}
}

// Account selection belongs to the requested target harness. A Codex source
// therefore receives the target-account row even when its current harness has
// no configured named slots; "inherit" is the only valid current-target value.
func TestEditSessionDialogAccountRowClaudeOnly(t *testing.T) {
	withAccountsConfig(t, "work")

	inst := sampleInstance()
	inst.Tool = "codex"
	inst.Command = "codex"

	d := NewEditSessionDialog()
	d.Show(inst)
	idx := accountFieldIndex(t, d)
	field := d.fields[idx]
	if len(field.pillOptions) != 1 || field.pillOptions[0] != "" {
		t.Fatalf("Codex target account picker = %#v, want inherit-only", field.pillOptions)
	}
	if !strings.Contains(field.label, "Account for selected harness") {
		t.Fatalf("account row label = %q, want target-harness disclosure", field.label)
	}
}

// The Edit dialog's commit path must NOT write the account through the
// generic SetField loop: a bare field write leaves the conversation in the old
// account's config dir and the restarted `claude --resume` finds nothing. This
// locks the routing — the submit produces a command that runs the full
// session.SwitchAccount flow and reports back as an accountSwitchedMsg.
func TestEditSessionDialogCommitRoutesAccountThroughSwitch(t *testing.T) {
	withAccountsConfig(t, "work", "personal")

	home := NewHome()
	home.width, home.height = 120, 40

	inst := session.NewInstanceWithTool("acct-commit", t.TempDir(), "claude")
	inst.Account = "personal"
	home.instancesMu.Lock()
	home.instances = []*session.Instance{inst}
	home.instanceByID[inst.ID] = inst
	home.instancesMu.Unlock()
	home.groupTree = session.NewGroupTree(home.instances)
	home.rebuildFlatItems()
	// The switch now persists its own account mutation atomically with the
	// transcript install (instead of relying solely on a later, skippable
	// caller-side commit), so the storage row must exist beforehand exactly
	// like it would for any real, already-saved session.
	if home.storage == nil {
		t.Fatal("test setup requires a real storage instance")
	}
	if err := home.storage.Save([]*session.Instance{inst}); err != nil {
		t.Fatalf("seed storage: %v", err)
	}

	home.editSessionDialog.SetSize(home.width, home.height)
	home.editSessionDialog.Show(inst)

	idx := -1
	for i, f := range home.editSessionDialog.fields {
		if f.key == session.FieldAccount {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("expected an account row on a claude session with configured accounts")
	}
	home.editSessionDialog.focusIndex = idx
	home.editSessionDialog.Update(tea.KeyMsg{Type: tea.KeyRight}) // personal -> work

	// A same-harness account change is a stop + conversation move + restart:
	// Enter asks first (the cross-harness path already does), and the Switch
	// button runs the switch.
	_, cmd := home.handleEditSessionDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || !home.confirmDialog.IsVisible() || home.confirmDialog.GetConfirmType() != ConfirmSwitchAccount {
		t.Fatal("Enter on a changed account row must ask for confirmation before switching")
	}
	if !home.editSessionDialog.IsVisible() || inst.Account != "personal" {
		t.Fatal("while the confirmation is open the dialog stays and nothing is written")
	}
	_, cmd = home.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if cmd == nil {
		t.Fatal("confirming the account change must return the switch command")
	}
	if home.confirmDialog.IsVisible() {
		t.Fatal("the confirmation must close once accepted")
	}
	// The switch flow captures the SOURCE config dir from the pre-switch
	// account. If the generic SetField loop wrote the field first, that capture
	// would read the already-switched account, decide there was nothing to
	// migrate, and resume with no conversation.
	if inst.Account != "personal" {
		t.Fatalf("account = %q before the switch runs; the ordered SetField loop must not write it", inst.Account)
	}
	if _, ok := home.resumingSessions[inst.ID]; !ok {
		t.Error("commit must mark the session resuming so the spinner runs during the switch")
	}
	if home.editSessionDialog.IsVisible() {
		t.Error("the dialog must close on commit")
	}

	msg, ok := cmd().(accountSwitchedMsg)
	if !ok {
		t.Fatalf("commit produced %T, want accountSwitchedMsg", cmd())
	}
	if msg.err != nil {
		t.Fatalf("switch failed: %v", msg.err)
	}
	if !msg.committed {
		t.Error("a successful switch must report committed so the caller persists it")
	}
	if msg.account != "work" {
		t.Errorf("switched to %q, want \"work\"", msg.account)
	}
	if inst.Account != "work" {
		t.Errorf("instance account = %q, want \"work\" (the switch flow owns the write)", inst.Account)
	}
}

// Clearing the slot back to "inherit" is a supported mutation everywhere else
// (SetField treats "" as "drop the override"), so the TUI must be able to undo
// an account assignment. It is NOT a switch: there is no target config dir to
// migrate into, and routing it through SwitchAccount would fail with
// "unknown account slot".
func TestEditSessionDialogClearingAccountIsNotASwitch(t *testing.T) {
	checkClearAccount(t, "")
}
func TestEditSessionDialogClearingAccountWarning(t *testing.T) {
	checkClearAccount(t, "Preserve the running copy before restart, then use session switch-account.")
}
func checkClearAccount(t *testing.T, warning string) {
	t.Helper()
	withAccountsConfig(t, "work", "personal")

	home := NewHome()
	home.width, home.height = 120, 40

	inst := session.NewInstanceWithTool("acct-clear", t.TempDir(), "claude")
	inst.Account = "work"
	home.instancesMu.Lock()
	home.instances = []*session.Instance{inst}
	home.instanceByID[inst.ID] = inst
	home.instancesMu.Unlock()
	home.groupTree = session.NewGroupTree(home.instances)
	home.rebuildFlatItems()

	home.editSessionDialog.SetSize(home.width, home.height)
	home.editSessionDialog.Show(inst)
	home.editSessionDialog.focusIndex = accountFieldIndex(t, home.editSessionDialog)
	// options are ["", personal, work]; cursor sits on "work" (index 2).
	home.editSessionDialog.Update(tea.KeyMsg{Type: tea.KeyRight}) // wrap to "" (inherit)

	_, cmd := home.editSessionKey(tea.KeyMsg{Type: tea.KeyEnter}, func(current *session.Instance) string {
		if current != inst || current.Account != "" {
			t.Fatal("warning checked before clearing the account")
		}
		return warning
	})
	if warning != "" && (home.err == nil || home.err.Error() != warning) {
		t.Fatalf("missing account warning: %v", home.err)
	}
	if inst.Account != "" {
		t.Fatalf("account = %q after clearing to inherit, want empty", inst.Account)
	}
	if cmd != nil {
		if _, isSwitch := cmd().(accountSwitchedMsg); isSwitch {
			t.Error("clearing the slot must not run the switch flow — there is no target dir to migrate into")
		}
	}
}

// A stored slot whose profile was removed from config.toml must stay
// selectable, so opening the dialog for an unrelated edit and saving does not
// silently rewrite the account (and does not swallow the restart the other
// edits needed).
func TestEditSessionDialogKeepsUnconfiguredAccountPill(t *testing.T) {
	withAccountsConfig(t, "work", "personal")

	inst := sampleInstance()
	inst.Account = "removed-slot"

	d := NewEditSessionDialog()
	d.Show(inst)

	idx := accountFieldIndex(t, d)
	field := d.fields[idx]
	if got := field.pillOptions[field.pillCursor]; got != "removed-slot" {
		t.Errorf("selected pill = %q, want the stored slot \"removed-slot\"", got)
	}
	if !strings.Contains(field.pillLabels[field.pillCursor], "not configured") {
		t.Errorf("label = %q, want it to mark the slot as no longer configured", field.pillLabels[field.pillCursor])
	}
	for _, c := range d.GetChanges(inst) {
		if c.Field == session.FieldAccount {
			t.Fatalf("save-without-editing rewrote the account to %q", c.Value)
		}
	}
}

// A supported harness/account pair is a lossy fresh-target transfer, not a
// direct same-instance account write. Submitting it must leave the source
// untouched and show the explicit loss confirmation before any lifecycle work.
func TestEditSessionDialogRefusesAccountSwitchWithToolChange(t *testing.T) {
	cfg := withAccountsConfig(t, "work", "personal")
	// A cross-harness preview refuses when the target CLI is not on PATH;
	// this test is about the loss confirmation, so give it a stub codex.
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	work := cfg.Profiles["work"]
	work.Codex = session.ProfileCodexSettings{ConfigDir: filepath.Join(t.TempDir(), "codex-work")}
	cfg.Profiles["work"] = work
	if err := session.SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()

	home := NewHome()
	home.width, home.height = 120, 40

	project := t.TempDir()
	const sourceSessionID = "11111111-2222-3333-4444-555555555555"
	inst := session.NewInstanceWithTool("acct-tool", project, "claude")
	inst.Account = "personal"
	inst.ClaudeSessionID = sourceSessionID
	// Cross-harness confirmation is gated on an exact, exportable source
	// transcript. Seed the native Claude identity rather than weakening that
	// safety gate for an otherwise fresh-session fixture.
	transcript := filepath.Join(cfg.Profiles["personal"].Claude.ConfigDir, "projects", session.ConvertToClaudeDirName(project), sourceSessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"sessionId":"`+sourceSessionID+`","type":"user","message":{"role":"user","content":"seeded source context"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home.instancesMu.Lock()
	home.instances = []*session.Instance{inst}
	home.instanceByID[inst.ID] = inst
	home.instancesMu.Unlock()
	home.groupTree = session.NewGroupTree(home.instances)
	home.rebuildFlatItems()

	home.editSessionDialog.SetSize(home.width, home.height)
	home.editSessionDialog.Show(inst)

	// Select work, then select the supported Codex target. Tool navigation
	// refreshes the picker, preserving work only because Codex configures it.
	home.editSessionDialog.focusIndex = accountFieldIndex(t, home.editSessionDialog)
	home.editSessionDialog.Update(tea.KeyMsg{Type: tea.KeyRight})
	for i, f := range home.editSessionDialog.fields {
		if f.key != session.FieldTool {
			continue
		}
		home.editSessionDialog.focusIndex = i
		for attempts := 0; attempts < len(f.pillOptions); attempts++ {
			if home.editSessionDialog.fields[i].pillOptions[home.editSessionDialog.fields[i].pillCursor] == "codex" {
				break
			}
			home.editSessionDialog.Update(tea.KeyMsg{Type: tea.KeyRight})
		}
		if home.editSessionDialog.fields[i].pillOptions[home.editSessionDialog.fields[i].pillCursor] != "codex" {
			t.Fatal("Codex is not available in the edit tool picker")
		}
	}
	// Navigating through an unsupported tool clears a now-invalid account slot.
	// Once Codex is selected, choose its configured work slot through the same
	// keyboard path a user takes and lock the exact selected value before Enter.
	home.editSessionDialog.focusIndex = accountFieldIndex(t, home.editSessionDialog)
	accountField := &home.editSessionDialog.fields[home.editSessionDialog.focusIndex]
	for attempts := 0; attempts < len(accountField.pillOptions); attempts++ {
		if accountField.pillOptions[accountField.pillCursor] == "work" {
			break
		}
		home.editSessionDialog.Update(tea.KeyMsg{Type: tea.KeyRight})
	}
	if got := accountField.pillOptions[accountField.pillCursor]; got != "work" {
		t.Fatalf("selected Codex account = %q, want work", got)
	}

	_, cmd := home.handleEditSessionDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Error("loss confirmation must precede a cross-harness switch")
	}
	if home.editSessionDialog.IsVisible() {
		t.Error("the edit dialog must yield to the loss confirmation")
	}
	if !home.confirmDialog.IsVisible() || home.confirmDialog.GetConfirmType() != ConfirmCrossHarnessTransfer {
		t.Fatal("supported target harness/account change must require loss confirmation")
	}
	if home.confirmDialog.TargetHarness() != "codex" || home.confirmDialog.TargetAccount() != "work" {
		t.Fatalf("confirmation target = %q/%q, want codex/work", home.confirmDialog.TargetHarness(), home.confirmDialog.TargetAccount())
	}
	if inst.Account != "personal" || inst.Tool != "claude" {
		t.Errorf("confirmation must not mutate source: account=%q tool=%q", inst.Account, inst.Tool)
	}
}

// The account pick is per-session, like the start query (#741): a session
// created on "work" must not silently put the NEXT one on "work" too.
func TestNewDialogAccountDoesNotLeakAcrossOpenings(t *testing.T) {
	withAccountsConfig(t, "work", "personal")

	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.SetSize(120, 50)
	d.ShowInGroup("projects", "Projects", "/tmp", nil, "")
	d.claudeOptions.SetAccount("work")
	if got := d.GetClaudeAccount(); got != "work" {
		t.Fatalf("GetClaudeAccount() = %q, want \"work\"", got)
	}

	d.Hide()
	d.ShowInGroup("projects", "Projects", "/tmp", nil, "")
	if got := d.GetClaudeAccount(); got != "" {
		t.Errorf("reopened dialog carries account %q; each opening must start at inherit", got)
	}
}

// accountFieldIndex returns the index of the account row, failing the test
// when it is absent.
func accountFieldIndex(t *testing.T, d *EditSessionDialog) int {
	t.Helper()
	for i, f := range d.fields {
		if f.key == session.FieldAccount {
			return i
		}
	}
	t.Fatal("expected an account row")
	return -1
}

// Declining the "Switch Account?" confirmation returns to the Edit Session
// dialog with focus on the account row and nothing written; the row's footer
// says that Enter asks first.
func TestEditSessionDialogAccountSwitchCancelReturnsToRow(t *testing.T) {
	withAccountsConfig(t, "work", "personal")

	home := NewHome()
	home.width, home.height = 120, 40

	inst := session.NewInstanceWithTool("acct-cancel", t.TempDir(), "claude")
	inst.Account = "personal"
	home.instancesMu.Lock()
	home.instances = []*session.Instance{inst}
	home.instanceByID[inst.ID] = inst
	home.instancesMu.Unlock()
	home.groupTree = session.NewGroupTree(home.instances)
	home.rebuildFlatItems()

	home.editSessionDialog.SetSize(home.width, home.height)
	home.editSessionDialog.Show(inst)
	idx := accountFieldIndex(t, home.editSessionDialog)
	home.editSessionDialog.focusIndex = idx
	if view := stripAnsi(home.editSessionDialog.View()); !strings.Contains(view, "Enter save") || strings.Contains(view, "asks first") {
		t.Fatalf("unchanged account row must offer a plain save:\n%s", view)
	}
	home.editSessionDialog.Update(tea.KeyMsg{Type: tea.KeyRight}) // personal -> work
	if view := stripAnsi(home.editSessionDialog.View()); !strings.Contains(view, "Enter switch (asks first)") {
		t.Fatalf("changed account row footer must say Enter asks first:\n%s", view)
	}
	home.editSessionDialog.focusIndex = 0 // wander off to Title before saving

	home.handleEditSessionDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
	if !home.confirmDialog.IsVisible() {
		t.Fatal("precondition: confirmation open")
	}
	view := stripAnsi(home.confirmDialog.View())
	for _, want := range []string{"Switch Account?", "personal", "work", "acct-cancel", "conversation"} {
		if !strings.Contains(view, want) {
			t.Fatalf("confirmation lacks %q:\n%s", want, view)
		}
	}

	_, cmd := home.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	if cmd != nil {
		t.Fatal("declining must not start a switch")
	}
	if home.confirmDialog.IsVisible() || !home.editSessionDialog.IsVisible() {
		t.Fatal("decline must close the confirmation and keep the Edit Session dialog open")
	}
	if home.editSessionDialog.focusIndex != idx {
		t.Fatalf("focus after decline = %d, want the account row %d", home.editSessionDialog.focusIndex, idx)
	}
	if inst.Account != "personal" {
		t.Fatalf("account = %q after decline, want personal", inst.Account)
	}
}

// withDefaultAccountConfig is withAccountsConfig plus [claude].default_account
// (#2895), and lets the caller add group or conductor overrides before save.
func withDefaultAccountConfig(t *testing.T, defaultAccount string, edit func(*session.UserConfig), accounts ...string) {
	t.Helper()
	cfg := withAccountsConfig(t, accounts...)
	cfg.Claude.DefaultAccount = defaultAccount
	if edit != nil {
		edit(cfg)
	}
	if err := session.SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	session.ClearUserConfigCache()
}

// #2895: with [claude].default_account set, every opening starts on that slot
// instead of inherit, and the pill says it is the default.
func TestNewDialogAccountPreselectsConfiguredDefault(t *testing.T) {
	withDefaultAccountConfig(t, "work", nil, "ai", "it", "work")

	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.SetSize(120, 50)
	d.ShowInGroup("projects", "Projects", "/tmp", nil, "")

	if got := d.GetClaudeAccount(); got != "work" {
		t.Fatalf("GetClaudeAccount() = %q, want the configured default \"work\"", got)
	}
	view := stripAnsi(d.claudeOptions.View())
	if !strings.Contains(view, "work (default)") {
		t.Fatalf("the default slot's pill must read \"work (default)\":\n%s", view)
	}
	if strings.Contains(view, "ai (default)") || strings.Contains(view, "inherit (default)") {
		t.Fatalf("only the configured slot may carry the default label:\n%s", view)
	}

	// ←/→ still reaches inherit and every slot.
	p := d.claudeOptions
	p.focusIndex = p.getFocusCount() - 1
	seen := map[string]bool{}
	for i := 0; i < 4; i++ {
		p.Update(tea.KeyMsg{Type: tea.KeyRight})
		seen[p.GetAccount()] = true
	}
	for _, want := range []string{"", "ai", "it", "work"} {
		if !seen[want] {
			t.Errorf("cycling never reached %q (saw %v)", want, seen)
		}
	}
}

// #2895 keeps the #924/#2152 no-leak rule: a one-off pick (another slot, or
// inherit) is not remembered; the next opening returns to the default.
func TestNewDialogOneOffAccountRevertsToDefault(t *testing.T) {
	withDefaultAccountConfig(t, "work", nil, "ai", "work")

	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.SetSize(120, 50)
	for _, oneOff := range []string{"ai", ""} {
		d.ShowInGroup("projects", "Projects", "/tmp", nil, "")
		d.claudeOptions.SetAccount(oneOff)
		if got := d.GetClaudeAccount(); got != oneOff {
			t.Fatalf("one-off pick = %q, want %q", got, oneOff)
		}
		d.Hide()
		d.ShowInGroup("projects", "Projects", "/tmp", nil, "")
		if got := d.GetClaudeAccount(); got != "work" {
			t.Errorf("after a one-off %q the next opening carries %q, want the default \"work\"", oneOff, got)
		}
		d.Hide()
	}
}

// A group or conductor config_dir is scoped more narrowly than a machine-wide
// default, and Instance.Account would beat it, so the dialog starts on inherit
// there.
func TestNewDialogDefaultAccountYieldsToGroupConfigDir(t *testing.T) {
	withDefaultAccountConfig(t, "work", func(cfg *session.UserConfig) {
		cfg.Groups = map[string]session.GroupSettings{
			"pinned": {Claude: session.GroupClaudeSettings{ConfigDir: "/tmp/claude-pinned"}},
		}
		cfg.Conductors = map[string]session.ConductorOverrides{
			"ops": {Claude: session.ConductorClaudeSettings{ConfigDir: "/tmp/claude-ops"}},
		}
	}, "ai", "work")

	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.SetSize(120, 50)

	d.ShowInGroup("pinned", "Pinned", "/tmp", nil, "")
	if got := d.GetClaudeAccount(); got != "" {
		t.Errorf("group with config_dir: account = %q, want inherit", got)
	}
	d.Hide()

	d.ShowInGroup("pinned/child", "Child", "/tmp", nil, "")
	if got := d.GetClaudeAccount(); got != "" {
		t.Errorf("subgroup of a group with config_dir: account = %q, want inherit", got)
	}
	d.Hide()

	ops := &session.Instance{ID: "cond-ops", Title: "conductor-ops", IsConductor: true, ConductorName: "ops"}
	d.ShowInGroup("projects", "Projects", "/tmp", []*session.Instance{ops}, ops.ID)
	if got := d.GetClaudeAccount(); got != "" {
		t.Errorf("conductor parent with config_dir: account = %q, want inherit", got)
	}
	d.Hide()

	d.ShowInGroup("projects", "Projects", "/tmp", []*session.Instance{ops}, "")
	if got := d.GetClaudeAccount(); got != "work" {
		t.Errorf("no override in play: account = %q, want the default \"work\"", got)
	}
}

// Moving the Parent row onto or off a conductor with its own config_dir
// re-applies the rule while the Account row is untouched; a pick the user
// made on the Account row is never overwritten.
func TestNewDialogDefaultAccountFollowsConductorPick(t *testing.T) {
	withDefaultAccountConfig(t, "work", func(cfg *session.UserConfig) {
		cfg.Conductors = map[string]session.ConductorOverrides{
			"ops": {Claude: session.ConductorClaudeSettings{ConfigDir: "/tmp/claude-ops"}},
		}
	}, "ai", "work")
	ops := &session.Instance{ID: "cond-ops", Title: "conductor-ops", IsConductor: true, ConductorName: "ops"}

	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.SetSize(120, 50)
	d.ShowInGroup("projects", "Projects", "/tmp", []*session.Instance{ops}, "")
	if got := d.GetClaudeAccount(); got != "work" {
		t.Fatalf("no parent: account = %q, want the default \"work\"", got)
	}
	d.focusIndex = d.indexOf(focusConductor)
	d.updateFocus()

	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyDown})
	if d.GetParentSessionID() != ops.ID {
		t.Fatalf("parent = %q, want %q", d.GetParentSessionID(), ops.ID)
	}
	if got := d.GetClaudeAccount(); got != "" {
		t.Fatalf("moved onto a conductor with config_dir: account = %q, want inherit", got)
	}
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyUp})
	if got := d.GetClaudeAccount(); got != "work" {
		t.Fatalf("moved back to no parent: account = %q, want the default \"work\"", got)
	}

	// A pick on the Account row stays put when the parent changes.
	d.claudeOptions.cycleAccount(-1) // work -> ai, as a left arrow on the row
	if got := d.GetClaudeAccount(); got != "ai" {
		t.Fatalf("cycle: account = %q, want \"ai\"", got)
	}
	d, _ = d.Update(tea.KeyMsg{Type: tea.KeyDown})
	if got := d.GetClaudeAccount(); got != "ai" {
		t.Fatalf("user pick overwritten on parent change: account = %q, want \"ai\"", got)
	}
}

// A default naming a slot that was removed from config.toml lands on inherit
// (and is logged) rather than on some neighbour, and no pill claims it.
func TestNewDialogUnknownDefaultAccountFallsBackToInherit(t *testing.T) {
	withDefaultAccountConfig(t, "gone", nil, "ai", "work")

	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.SetSize(120, 50)
	d.ShowInGroup("projects", "Projects", "/tmp", nil, "")

	if got := d.GetClaudeAccount(); got != "" {
		t.Fatalf("GetClaudeAccount() = %q, want inherit for a removed slot", got)
	}
	if view := stripAnsi(d.claudeOptions.View()); strings.Contains(view, "(default)") {
		t.Fatalf("no pill may carry the default label for a removed slot:\n%s", view)
	}
}

// Fork and non-Claude tools show no account row, default or not, and a
// non-Claude session never gets the default.
func TestNewDialogDefaultAccountOnlyForClaude(t *testing.T) {
	withDefaultAccountConfig(t, "work", nil, "work")

	d := NewNewDialog()
	d.SetDefaultTool("gemini")
	d.SetSize(120, 50)
	d.ShowInGroup("projects", "Projects", "/tmp", nil, "")
	if got := d.GetClaudeAccount(); got != "" {
		t.Errorf("gemini session account = %q, want none", got)
	}

	fork := NewClaudeOptionsPanelForFork()
	cfg, _ := session.LoadUserConfig()
	fork.SetDefaults(cfg)
	if fork.hasAccountRow() || strings.Contains(fork.View(), "(default)") {
		t.Error("fork mode must not offer an account row")
	}
}

func TestAutoAccountDialog(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	withDefaultAccountConfig(t, "auto", nil, "ai", "work")
	for _, name := range []string{".claude", ".claude-work"} {
		dir := filepath.Join(os.Getenv("HOME"), name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.SetSize(120, 50)
	show := func() { d.ShowInGroup("projects", "Projects", "/tmp", nil, "") }
	show()
	if got := stripAnsi(d.claudeOptions.View()); !strings.Contains(got, "auto: no usage data yet, using inherit") {
		t.Errorf("missing reason in %s", got)
	}
	store, err := quota.NewStore("work")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(quota.Snapshot{ID: quota.ProviderClaude, UpdatedAt: time.Now().Unix(), Windows: []quota.Window{{Kind: quota.WindowFiveHour, UsedPercentage: 12}, {Kind: quota.WindowSevenDay, UsedPercentage: 40}}}); err != nil {
		t.Fatal(err)
	}
	show()
	if got := stripAnsi(d.claudeOptions.View()); d.GetClaudeAccount() != "work" || !strings.Contains(got, "work (auto · 5h 12%, 7d 40%)") {
		t.Fatalf("missing selection in %s", got)
	}
	d.claudeOptions.cycleAccount(1)
	if d.GetClaudeAccount() != "" {
		t.Fatal("cannot select inherit")
	}
	if got, err := resolveCreateAccount(d.GetClaudeAccount(), "claude", "claude", false, "projects", nil); got != "" || err != nil {
		t.Fatalf("inherit changed on submit: %q, %v", got, err)
	}
	show()
	if d.GetClaudeAccount() != "work" {
		t.Fatal("one-off selection leaked")
	}
}

func TestAutoAccountAvailability(t *testing.T) {
	for _, tc := range []struct {
		name   string
		count  int
		preset string
		want   bool
	}{
		{"zero", 0, "", false}, {"one", 1, "", false}, {"two", 2, "", true}, {"already set", 1, "auto", true}, {"empty preset", 0, "auto", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := withAccountsConfig(t, []string{"one", "two"}[:tc.count]...)
			cfg.Claude.DefaultAccount = tc.preset
			settings := NewSettingsPanel()
			settings.LoadConfig(cfg)
			d := NewNewDialog()
			d.claudeOptions.SetDefaults(cfg)
			for label, items := range map[string][]string{"settings": settings.claudeAccountSlots, "dialog": d.claudeOptions.accounts} {
				got := false
				for _, item := range items {
					if item == "auto" {
						got = true
					}
				}
				want := label == "settings" && tc.want
				if got != want {
					t.Errorf("%s options %v, want auto=%t", label, items, want)
				}
			}
		})
	}
}

func TestAutoAccountNamedSlot(t *testing.T) {
	cfg := withAccountsConfig(t, "auto", "example")
	cfg.Claude.DefaultAccount = "auto"
	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.claudeOptions.SetDefaults(cfg)
	d.claudeOptions.SetAccount("auto")
	if len(d.claudeOptions.accounts) != 2 || d.GetClaudeAccount() != "auto" {
		t.Fatal("a configured slot named auto must stay a literal account")
	}
}

func TestAutoAccountOnlyLoginExhausted(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"} {
		t.Setenv(key, "")
	}
	withDefaultAccountConfig(t, "auto", nil, "example")
	dir := filepath.Join(os.Getenv("HOME"), ".claude-example")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	prev := session.ClaudeLoginProbe
	session.ClaudeLoginProbe = func(path string) bool { return path == dir }
	t.Cleanup(func() { session.ClaudeLoginProbe = prev })
	st, err := quota.NewStore("example")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(quota.Snapshot{ID: quota.ProviderClaude, UpdatedAt: time.Now().Unix(), Windows: []quota.Window{{Kind: quota.WindowFiveHour, UsedPercentage: 100}, {Kind: quota.WindowSevenDay, UsedPercentage: 100}}}); err != nil {
		t.Fatal(err)
	}
	d := NewNewDialog()
	d.SetDefaultTool("claude")
	d.SetSize(140, 60)
	d.ShowInGroup("projects", "Projects", "/tmp", nil, "")
	if got := d.Validate(); !strings.Contains(got, "blocked or exhausted") || d.GetClaudeAccount() != "" {
		t.Fatalf("selection %q, refusal %q", d.GetClaudeAccount(), got)
	}
}

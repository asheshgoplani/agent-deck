package session

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression for #1571: a pre-account-tracking session (empty account field)
// whose resolver answers the TARGET account's dir (here via CLAUDE_CONFIG_DIR)
// made switch-account see src == dst, declare "nothing to migrate" and flip the
// account; the restarted `claude --resume` then died with "No conversation
// found" because the real conversation sat in another account's config dir.
// Driven through the real SwitchAccount entry point (the CLI and TUI both go
// through it), not just the locate helper.
func TestRegression_Issue1571_SwitchAccountNeverFlipsWithoutTheConversation(t *testing.T) {
	home := withTempAgentDeckHome(t, twoAccountConfig)
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(home, ".claude-work")
	personalDir := filepath.Join(home, ".claude-personal")
	// The legacy resolver falls through to the env var, which equals the
	// switch target.
	t.Setenv("CLAUDE_CONFIG_DIR", workDir)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)

	project := filepath.Join(home, "proj1571")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	inst := migTestInstance(t, project)
	inst.Account = ""
	writeConversation(t, personalDir, project, migTestSID, migTestLines)

	if got := GetClaudeConfigDirForInstance(inst); got != workDir {
		t.Fatalf("precondition: legacy resolver = %q, want the target dir %q", got, workDir)
	}

	_, switchErr := SwitchAccount(cfg, inst, "work", AccountSwitchOptions{NoRestart: true})

	want := filepath.Join(workDir, "projects", ConvertToClaudeDirName(project), migTestSID+".jsonl")
	_, statErr := os.Stat(want)
	switch {
	case switchErr == nil:
		// Success is only acceptable if the conversation really followed the
		// account: otherwise the next resume dies with "No conversation found".
		if statErr != nil {
			t.Fatalf("switch reported success but the conversation is not in the target account dir (resume would die): %v", statErr)
		}
		if inst.Account != "work" {
			t.Errorf("account = %q after a successful switch, want work", inst.Account)
		}
	default:
		// Refusing is also safe, provided the account field was NOT flipped.
		if inst.Account != "" {
			t.Fatalf("switch failed (%v) but still flipped the account to %q; the session would resume against a dir with no conversation", switchErr, inst.Account)
		}
	}
}

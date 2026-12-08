package main

import (
	"slices"
	"testing"
)

// Owner rule "no security holes": the standing-order timer types unattended,
// so its send must refuse an open permission dialog or picker, never press
// Enter on it.
func TestOrderSendArgvRequiresInputPrompt(t *testing.T) {
	for _, profile := range []string{"", "work"} {
		argv := orderSendArgv(profile, "conductor-ops", "orders:x")
		if !slices.Contains(argv, "--require-input-prompt") {
			t.Fatalf("order send must carry --require-input-prompt: %q", argv)
		}
		if !slices.Contains(argv, "--no-wait") || !slices.Contains(argv, "--json") {
			t.Fatalf("order send lost its other flags: %q", argv)
		}
	}
}

// A permission dialog whose command text reads like an auth or availability
// banner is still a dialog: the guard refuses before and after typing.
func TestPromptGuardRefusesDialogWithBannerLookingText(t *testing.T) {
	for _, text := range []string{"Please run /login", "model is currently unavailable", "socket connection closed"} {
		dialog := "Bash command\n  echo '" + text + "'\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
		g := &promptGuardTarget{tool: "claude"}
		if err := g.check(dialog, nil); err == nil {
			t.Fatalf("%q: dialog passed the guard before typing", text)
		}
		g2 := &promptGuardTarget{tool: "claude"}
		if err := g2.checkAfterTyping(dialog, nil); err == nil {
			t.Fatalf("%q: dialog passed the guard after typing", text)
		}
	}
}

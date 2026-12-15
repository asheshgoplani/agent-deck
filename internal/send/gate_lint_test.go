package send

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The input gate is the one chokepoint for automated keystrokes into an
// agent pane (gate.go). This guard keeps it that way: outside the tmux
// transport and the gate itself, a production call to a raw pane write is
// allowed only on a value fresh from send.Gated / session.GatedPane, or at a
// call site listed below with the reason it is gated or exempt. A new call
// site fails here until it is routed through the gate or listed with a
// reason a reviewer can check.
var rawPaneWrites = map[string]bool{
	"SendKeysAndEnter": true, "SendKeysAndEnterChecked": true, "SendKeysAndEnterCheckedGuarded": true,
	"SendKeysAndEnterToWindow": true, "SendKeys": true, "SendKeysChunked": true, "SendKeysChunkedChecked": true,
	"SendEnter": true, "SendEnterChecked": true, "SendEnterToPrimaryWindow": true, "SendKeysToPrimaryWindow": true,
	"SendNamedKey": true, "SendNamedKeyToPrimaryWindow": true, "SendCtrlC": true, "SendCtrlCChecked": true,
	"SendCtrlU": true, "InsertTextToPrimaryWindow": true, "InsertTextToPrimaryWindowChecked": true,
}

// paneWriteSites lists every other production call site, keyed
// "path:function", with why it is safe.
var paneWriteSites = map[string]string{
	"cmd/agent-deck/launch_verify_prompt.go:verifyPromptConsumedAfterLaunchAttributed":      "gated: target is the gated pane sendLaunchPromptNoWait returned",
	"cmd/agent-deck/session_context_verify.go:gatedContextPane.SendCtrlC":                   "gated: forwards to the pane's send.Gated",
	"cmd/agent-deck/session_context_verify.go:gatedContextPane.SendKeysAndEnter":            "gated: forwards to the pane's send.Gated",
	"cmd/agent-deck/session_context_verify.go:gatedContextPane.SendKeysChunked":             "gated: forwards to the pane's send.Gated",
	"cmd/agent-deck/session_context_verify.go:restoreContextVerifyDraft":                    "gated: sess is contextLivePane's gatedContextPane",
	"cmd/agent-deck/session_send_cmd.go:executeDraft":                                       "gated: target comes from newDraftTarget",
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendCtrlC":               "gated: the guard wraps a target executeSend / newDraftTarget already gated",
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendEnter":               "gated: the guard wraps a gated target",
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendKeysAndEnter":        "gated: the guard wraps a gated target",
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendKeysAndEnterChecked": "gated: the guard wraps a gated target",
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendKeysChunked":         "gated: the guard wraps a gated target",
	"cmd/agent-deck/stalled_queue_flush.go:stalledQueueFlush.observe":                       "gated: target is sendWithRetryTarget's, gated by executeSend / sendLaunchPromptNoWait",
	"internal/ctxinspect/verify/live.go:RunLive":                                            "gated: keys is contextLivePane's gatedContextPane",
	"internal/send/attribution.go:EnterAttribution.NudgeEnter":                              "gated: every caller passes its gated pane",
	"internal/send/typedcheck.go:typeAndSubmit":                                             "gated: every caller passes its gated pane",
	"internal/session/conductor_recovery.go:Instance.wakeConductorAfterSpawn":               "gated: target.pane is GatedPane",
	"internal/session/conductor_recovery.go:conductorRecoveryTarget.SendEnterChecked":       "gated: forwards to GatedPane",
	"internal/session/conductor_recovery.go:confirmConductorRecoverySubmitted":              "gated: target is conductorRecoveryTarget",
	"internal/ui/home_conductor_delivery.go:deliverToConductorPaneAttributed":               "gated: p is the GatedPane deliverToConductorPaneGated made",
	"cmd/agent-deck/session_send_keys_cmd.go:guardBareKey":                                  "operator: `session send-keys` types what the operator asked for",
	"cmd/agent-deck/session_send_keys_cmd.go:handleSessionSendKeys":                         "operator: `session send-keys`",
	"cmd/agent-deck/session_send_keys_cmd.go:primaryWindowKeySink.SendEnter":                "operator: `session send-keys`",
	"cmd/agent-deck/session_send_keys_cmd.go:primaryWindowKeySink.SendKeys":                 "operator: `session send-keys`",
	"cmd/agent-deck/session_send_keys_cmd.go:primaryWindowKeySink.SendNamedKey":             "operator: `session send-keys`",
	"cmd/agent-deck/session_send_keys_cmd.go:runSendKeysStream":                             "operator: `session send-keys --stream`",
	"cmd/agent-deck/session_switch_settle.go:settleTmuxDeps":                                "operator: the settle keys of a session switch the operator ran",
	"internal/session/wait_timer.go:waitTimerSendKey":                                       "operator: the key of a wait timer the operator set",
	"internal/sessionref/sessionref.go:insertTmux":                                          "operator: `session ref` inserts one line, never Enter, behind its own menu guard",
	"internal/slashcmd/screen.go:runner.modelDialog":                                        "operator: `session command` answers the dialog of the slash command it ran",
	"internal/slashcmd/screen.go:runner.navigatePicker":                                     "operator: `session command` picker navigation",
	"internal/slashcmd/screen.go:runner.pickerKey":                                          "operator: `session command` picker navigation",
	"internal/slashcmd/slashcmd.go:runner.closePickerAndErase":                              "operator: `session command` cleanup of its own line",
	"internal/slashcmd/slashcmd.go:runner.eraseOwnLine":                                     "operator: `session command` cleanup of its own line",
	"internal/slashcmd/slashcmd.go:runner.run":                                              "operator: `session command`, typed only after send.ClaudeComposerReady",
	"internal/ui/home.go:Home.quickApprove":                                                 "operator: the TUI approve key the operator pressed on a recognized prompt",
	"internal/ui/insert_mode.go:Home.dispatchInsertKey":                                     "operator: TUI insert mode forwards the operator's keystrokes",
	"internal/ui/insert_mode.go:Home.dispatchInsertNamedKey":                                "operator: TUI insert mode forwards the operator's keystrokes",
	"internal/send/codex_approval.go:ApproveCodexPrompt":                                    "menu by design: answers a Codex approval it re-read and fingerprinted right before the key",
	"internal/session/claude_resume_picker.go:autoResolveClaudeResumePicker":                "menu by design: presses Enter only on a recognized Claude resume picker",
	"internal/session/instance_cmd_build.go:Instance.ensureInteractiveShellEnv":             "bootstrap: agent-deck's own export line into a shell session it just created",
}

func TestPaneWritesGoThroughTheInputGate(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]bool{}
	var unlisted []string
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if rel == "internal/tmux" || strings.Contains(rel, "testdata") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || rel == "internal/send/gate.go" {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				name := fn.Name.Name
				if fn.Recv != nil && len(fn.Recv.List) > 0 {
					name = recvName(fn.Recv.List[0].Type) + "." + name
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || !rawPaneWrites[sel.Sel.Name] || freshFromGate(sel.X) {
						return true
					}
					key := rel + ":" + name
					found[key] = true
					if _, listed := paneWriteSites[key]; !listed {
						unlisted = append(unlisted, key+" ("+sel.Sel.Name+")")
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(unlisted)
	if len(unlisted) > 0 {
		t.Errorf("pane writes outside the input gate (route them through send.Gated / session.GatedPane, or list them in paneWriteSites with the reason they are safe):\n  %s", strings.Join(unlisted, "\n  "))
	}
	var stale []string
	for key := range paneWriteSites {
		if !found[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("paneWriteSites lists call sites that no longer exist; remove them:\n  %s", strings.Join(stale, "\n  "))
	}
}

// freshFromGate: the receiver is send.Gated(...) or session.GatedPane(...)
// itself.
func freshFromGate(x ast.Expr) bool {
	call, ok := x.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name == "Gated" || f.Sel.Name == "GatedPane"
	case *ast.Ident:
		return f.Name == "Gated" || f.Name == "GatedPane"
	}
	return false
}

func recvName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return recvName(t.X)
	}
	return "?"
}

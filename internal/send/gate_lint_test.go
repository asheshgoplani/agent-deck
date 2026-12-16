package send

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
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
	"SendCommand": true,
}

// paneWriteSites lists every other production use, keyed
// "path:function:writer", with how many uses that function has and why
// they are safe. A new use, also inside a listed function, changes the
// count and fails the guard.
type paneSite struct {
	n   int
	why string
}

var paneWriteSites = map[string]paneSite{
	"cmd/agent-deck/launch_verify_prompt.go:verifyPromptConsumedAfterLaunchAttributed:SendEnter":                           {1, "gated: target is the gated pane sendLaunchPromptNoWait returned"},
	"cmd/agent-deck/session_context_verify.go:gatedContextPane.SendCtrlC:SendCtrlC":                                        {1, "gated: forwards to the pane's send.Gated"},
	"cmd/agent-deck/session_context_verify.go:gatedContextPane.SendKeysAndEnter:SendKeysAndEnter":                          {1, "gated: forwards to the pane's send.Gated"},
	"cmd/agent-deck/session_context_verify.go:gatedContextPane.SendKeysChunked:SendKeysChunked":                            {1, "gated: forwards to the pane's send.Gated"},
	"cmd/agent-deck/session_context_verify.go:gatedContextPane.InputGate:InputGate":                                        {1, "gated: returns the pane's send.Gated"},
	"cmd/agent-deck/session_context_verify.go:restoreContextVerifyDraft:SendKeysChunked":                                   {1, "gated: sess is contextLivePane's gatedContextPane"},
	"cmd/agent-deck/session_send_cmd.go:executeDraft:SendKeysChunked":                                                      {1, "gated: target comes from newDraftTarget"},
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendCtrlC:SendCtrlC":                                    {1, "gated: the guard wraps a target executeSend / newDraftTarget already gated"},
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendEnter:SendEnter":                                    {1, "gated: the guard wraps a gated target"},
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendEnter:SendEnterChecked":                             {1, "gated: the guard wraps a gated target"},
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendKeysAndEnter:SendKeysAndEnterChecked":               {1, "gated: the guard wraps a gated target"},
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendKeysAndEnterChecked:SendKeysAndEnterChecked":        {1, "gated: the guard wraps a gated target"},
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendKeysAndEnterChecked:SendKeysAndEnterCheckedGuarded": {1, "gated: the guard wraps a gated target"},
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendKeysChunked:SendKeysChunked":                        {1, "gated: the guard wraps a gated target"},
	"cmd/agent-deck/session_send_prompt_guard.go:promptGuardTarget.SendKeysChunked:SendKeysChunkedChecked":                 {1, "gated: the guard wraps a gated target"},
	"cmd/agent-deck/stalled_queue_flush.go:stalledQueueFlush.observe:SendEnter":                                            {1, "gated: target is sendWithRetryTarget's, gated by executeSend / sendLaunchPromptNoWait"},
	"internal/ctxinspect/verify/live.go:RunLive:SendKeysAndEnter":                                                          {1, "gated: keys is contextLivePane's gatedContextPane"},
	"internal/send/attribution.go:EnterAttribution.NudgeEnter:SendEnter":                                                   {1, "gated: ensureGated re-gates any target that can reach a pane"},
	"internal/send/typedcheck.go:typeAndSubmit:SendKeysAndEnter":                                                           {1, "gated: ensureGated re-gates any target that can reach a pane"},
	"internal/send/typedcheck.go:typeAndSubmit:SendKeysAndEnterChecked":                                                    {1, "gated: ensureGated re-gates any target that can reach a pane"},
	"internal/session/conductor_recovery.go:Instance.wakeConductorAfterSpawn:SendKeysAndEnterChecked":                      {1, "gated: target.pane is GatedPane"},
	"internal/session/conductor_recovery.go:conductorRecoveryTarget.SendEnterChecked:SendEnterChecked":                     {1, "gated: forwards to GatedPane"},
	"internal/session/conductor_recovery.go:confirmConductorRecoverySubmitted:SendEnterChecked":                            {1, "gated: target is conductorRecoveryTarget"},
	"internal/ui/home_conductor_delivery.go:deliverToConductorPaneAttributed:SendEnter":                                    {2, "gated: p is the GatedPane deliverToConductorPaneGated made"},
	"internal/ui/home_conductor_delivery.go:deliverToConductorPaneAttributed:SendKeysAndEnter":                             {1, "gated: p is the GatedPane deliverToConductorPaneGated made"},
	"cmd/agent-deck/session_send_keys_cmd.go:guardBareKey:SendNamedKey":                                                    {1, "operator: `session send-keys` types what the operator asked for"},
	"cmd/agent-deck/session_send_keys_cmd.go:handleSessionSendKeys:SendEnter":                                              {1, "operator: `session send-keys`"},
	"cmd/agent-deck/session_send_keys_cmd.go:handleSessionSendKeys:SendKeys":                                               {1, "operator: `session send-keys`"},
	"cmd/agent-deck/session_send_keys_cmd.go:handleSessionSendKeys:SendNamedKey":                                           {1, "operator: `session send-keys`"},
	"cmd/agent-deck/session_send_keys_cmd.go:handleSessionSendKeys:shell tmux write":                                       {1, "not a write: the --text flag's help text"},
	"cmd/agent-deck/session_send_keys_cmd.go:primaryWindowKeySink.SendEnter:SendEnterToPrimaryWindow":                      {1, "operator: `session send-keys`"},
	"cmd/agent-deck/session_send_keys_cmd.go:primaryWindowKeySink.SendKeys:SendKeysToPrimaryWindow":                        {1, "operator: `session send-keys`"},
	"cmd/agent-deck/session_send_keys_cmd.go:primaryWindowKeySink.SendNamedKey:SendNamedKeyToPrimaryWindow":                {1, "operator: `session send-keys`"},
	"cmd/agent-deck/session_send_keys_cmd.go:runSendKeysStream:SendEnter":                                                  {1, "operator: `session send-keys --stream`"},
	"cmd/agent-deck/session_send_keys_cmd.go:runSendKeysStream:SendKeys":                                                   {1, "operator: `session send-keys --stream`"},
	"cmd/agent-deck/session_send_keys_cmd.go:runSendKeysStream:SendNamedKey":                                               {1, "operator: `session send-keys --stream`"},
	"internal/session/remote_keysender.go:OpenStreamingRemoteKeySender:tmux send-keys":                                     {1, "operator: runs `agent-deck session send-keys --stream` on the remote for TUI insert mode"},
	"cmd/agent-deck/session_switch_settle.go:settleTmuxDeps:SendNamedKeyToPrimaryWindow":                                   {1, "operator: the settle keys of a session switch the operator ran"},
	"internal/session/wait_timer.go:waitTimerSendKey:SendNamedKeyToPrimaryWindow":                                          {1, "operator: the key of a wait timer the operator set"},
	"internal/sessionref/sessionref.go:insertTmux:InsertTextToPrimaryWindowChecked":                                        {1, "operator: `session ref` inserts one line, never Enter, behind its own menu guard"},
	"internal/slashcmd/screen.go:runner.modelDialog:SendNamedKey":                                                          {2, "operator: `session command` answers the dialog of the slash command it ran"},
	"internal/slashcmd/screen.go:runner.navigatePicker:SendKeys":                                                           {1, "operator: `session command` picker navigation"},
	"internal/slashcmd/screen.go:runner.navigatePicker:SendNamedKey":                                                       {1, "operator: `session command` picker navigation"},
	"internal/slashcmd/screen.go:runner.pickerKey:SendNamedKey":                                                            {1, "operator: `session command` picker navigation"},
	"internal/slashcmd/slashcmd.go:runner.closePickerAndErase:SendNamedKey":                                                {1, "operator: `session command` cleanup of its own line"},
	"internal/slashcmd/slashcmd.go:runner.eraseOwnLine:SendNamedKey":                                                       {1, "operator: `session command` cleanup of its own line"},
	"internal/slashcmd/slashcmd.go:runner.run:SendKeys":                                                                    {1, "operator: `session command`, typed only after send.ClaudeComposerReady"},
	"internal/slashcmd/slashcmd.go:runner.run:SendNamedKey":                                                                {1, "operator: `session command`, typed only after send.ClaudeComposerReady"},
	"internal/ui/home.go:Home.quickApprove:SendKeysAndEnter":                                                               {1, "operator: the TUI approve key the operator pressed on a recognized prompt"},
	"internal/ui/home.go:Home.quickApprove:SendKeysAndEnterToWindow":                                                       {1, "operator: the TUI approve key the operator pressed on a recognized prompt"},
	"internal/ui/insert_mode.go:Home.dispatchInsertKey:SendEnter":                                                          {2, "operator: TUI insert mode forwards the operator's keystrokes"},
	"internal/ui/insert_mode.go:Home.dispatchInsertKey:SendKeys":                                                           {2, "operator: TUI insert mode forwards the operator's keystrokes"},
	"internal/ui/insert_mode.go:Home.dispatchInsertNamedKey:SendNamedKey":                                                  {2, "operator: TUI insert mode forwards the operator's keystrokes"},
	"internal/send/codex_approval.go:ApproveCodexPrompt:SendNamedKey":                                                      {1, "menu by design: answers a Codex approval it re-read and fingerprinted right before the key"},
	"internal/session/claude_resume_picker.go:autoResolveClaudeResumePicker:SendEnter":                                     {1, "menu by design: presses Enter only on a recognized Claude resume picker"},
	"internal/session/instance_cmd_build.go:Instance.ensureInteractiveShellEnv:SendKeysAndEnter":                           {1, "bootstrap: agent-deck's own export line into a shell session it just created"},
	"internal/tmux/tmux.go:Session.Start:SendKeysAndEnter":                                                                 {1, "bootstrap: the start command typed into the pane's fresh shell when it is not the initial process"},
	"internal/tmux/controlpipe.go:ControlPipe.CapturePaneVia:SendCommand":                                                  {1, "not a pane write: ControlPipe.SendCommand runs a tmux control-mode query"},
	"internal/tmux/pipemanager.go:PipeManager.AttachedSessionsViaPipe:SendCommand":                                         {1, "not a pane write: ControlPipe.SendCommand runs a tmux control-mode query"},
	"internal/tmux/pipemanager.go:PipeManager.GetWindowActivity:SendCommand":                                               {1, "not a pane write: ControlPipe.SendCommand runs a tmux control-mode query"},
	"internal/tmux/pipemanager.go:PipeManager.RefreshAllPaneAndActivityBySocket:SendCommand":                               {1, "not a pane write: ControlPipe.SendCommand runs a tmux control-mode query"},
	"internal/tmux/pipemanager.go:PipeManager.RefreshAllPaneInfo:SendCommand":                                              {1, "not a pane write: ControlPipe.SendCommand runs a tmux control-mode query"},
	"internal/tmux/pipemanager.go:PipeManager.refreshAllActivitiesBySocket:SendCommand":                                    {1, "not a pane write: ControlPipe.SendCommand runs a tmux control-mode query"},
	"internal/tmux/config_error_view.go:Session.DismissConfigErrorView:tmux send-keys":                                     {1, "not app input: `send-keys -X cancel` leaves tmux copy mode"},
}

// transportFiles are the gate and the tmux transport it drives: the only
// code that may write to a pane directly.
var transportFiles = map[string]bool{
	"internal/send/gate.go":          true,
	"internal/tmux/tmux_sendkeys.go": true,
	"internal/tmux/pinned_pane.go":   true,
}

// tmuxWriteCommands are tmux commands that put keys or text into a pane.
// A string literal naming one, passed to any call (exec.Command, a tmux
// helper, a remote runner), is a pane write.
var tmuxWriteCommands = map[string]bool{"send-keys": true, "paste-buffer": true, "load-buffer": true, "set-buffer": true}

// tmuxShellWrite is a shell command line that writes keys into a pane.
var tmuxShellWrite = regexp.MustCompile(`tmux\s+(?:-\S+\s+\S+\s+)*(?:send-keys|send|paste-buffer|pasteb|load-buffer|loadb|set-buffer|setb)\b`)

type paneWriteUse struct {
	key  string // path:function:what
	line int
}

// paneWriteUses returns every pane write in a production file: a reference
// (call or method value) to a raw writer, a tmux write command literal
// passed to a call, a tmux shell command line, and a method named InputGate
// (which marks a target as gated).
func paneWriteUses(rel string, file *ast.File, fset *token.FileSet) []paneWriteUse {
	var uses []paneWriteUse
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		name := fn.Name.Name
		if fn.Recv != nil && len(fn.Recv.List) > 0 {
			name = recvName(fn.Recv.List[0].Type) + "." + name
			if fn.Name.Name == "InputGate" {
				uses = append(uses, paneWriteUse{rel + ":" + name + ":InputGate", fset.Position(fn.Pos()).Line})
			}
		}
		gatedVars := map[string]bool{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				// Only a definition (x := Gated(...)) marks x gated: a
				// reassignment may sit in one branch only.
				if x.Tok != token.DEFINE {
					return true
				}
				for i, rhs := range x.Rhs {
					if i < len(x.Lhs) && freshFromGate(rhs) {
						if id, ok := x.Lhs[i].(*ast.Ident); ok {
							gatedVars[id.Name] = true
						}
					}
				}
			case *ast.SelectorExpr:
				if !rawPaneWrites[x.Sel.Name] || freshFromGate(x.X) {
					return true
				}
				if id, ok := x.X.(*ast.Ident); ok && gatedVars[id.Name] {
					return true
				}
				uses = append(uses, paneWriteUse{rel + ":" + name + ":" + x.Sel.Name, fset.Position(x.Pos()).Line})
			case *ast.CallExpr:
				for _, arg := range x.Args {
					lit, ok := arg.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					if v, err := strconv.Unquote(lit.Value); err == nil && tmuxWriteCommands[v] {
						uses = append(uses, paneWriteUse{rel + ":" + name + ":tmux " + v, fset.Position(lit.Pos()).Line})
					}
				}
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					if v, err := strconv.Unquote(x.Value); err == nil && tmuxShellWrite.MatchString(v) {
						uses = append(uses, paneWriteUse{rel + ":" + name + ":shell tmux write", fset.Position(x.Pos()).Line})
					}
				}
			}
			return true
		})
	}
	return uses
}

func TestPaneWritesGoThroughTheInputGate(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]int{}
	lines := map[string][]int{}
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if strings.Contains(rel, "testdata") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || transportFiles[rel] {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			for _, u := range paneWriteUses(rel, file, fset) {
				found[u.key]++
				lines[u.key] = append(lines[u.key], u.line)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var wrong []string
	for key, n := range found {
		site, listed := paneWriteSites[key]
		switch {
		case !listed:
			wrong = append(wrong, fmt.Sprintf("%s: %d unlisted use(s) at line(s) %v", key, n, lines[key]))
		case site.n != n:
			wrong = append(wrong, fmt.Sprintf("%s: %d use(s) at line(s) %v, the list allows %d (%s)", key, n, lines[key], site.n, site.why))
		}
	}
	sort.Strings(wrong)
	if len(wrong) > 0 {
		t.Errorf("pane writes outside the input gate (route them through send.Gated / session.GatedPane, or list them in paneWriteSites with their count and the reason they are safe):\n  %s", strings.Join(wrong, "\n  "))
	}
	var stale []string
	for key := range paneWriteSites {
		if found[key] == 0 {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("paneWriteSites lists uses that no longer exist; remove them:\n  %s", strings.Join(stale, "\n  "))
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
		return gateConstructors[f.Sel.Name]
	case *ast.Ident:
		return gateConstructors[f.Name]
	}
	return false
}

var gateConstructors = map[string]bool{"Gated": true, "GatedPane": true, "GatedWithPatterns": true}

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

// The guard sees the shapes a review used to get around it: a raw tmux
// command, a method value, a shell command line, a wrapper marked gated,
// a write reached through a reassigned variable, and a second write
// inside a function that is already listed (the count changes).
func TestPaneWriteGuard_CatchesBypassShapes(t *testing.T) {
	src := `package p
func bypass(s *tmux.Session) {
	_ = exec.Command("tmux", "send-keys", "-t", s.Name, "y", "Enter").Run()
	press := s.SendEnter
	_ = press()
	_ = exec.Command("sh", "-c", "tmux send-keys -t x y Enter").Run()
	var t any = s
	if s != nil {
		t = send.Gated(s, "shell")
	}
	_ = t.(*tmux.Session).SendKeysAndEnter("y")
}
func (w wrapped) InputGate() *send.GatedPane { return nil }
func gated(s *tmux.Session) {
	g := send.Gated(s, "shell")
	_ = g.SendKeysAndEnter("y")
	_ = send.Gated(s, "shell").SendEnter()
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "bypass.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, u := range paneWriteUses("x/bypass.go", file, fset) {
		got[u.key]++
	}
	want := map[string]int{
		"x/bypass.go:bypass:tmux send-keys":       1,
		"x/bypass.go:bypass:SendEnter":            1,
		"x/bypass.go:bypass:shell tmux write":     1,
		"x/bypass.go:bypass:SendKeysAndEnter":     1,
		"x/bypass.go:wrapped.InputGate:InputGate": 1,
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s: guard saw %d use(s), want %d (all: %v)", k, got[k], n, got)
		}
	}
	for k := range got {
		if strings.HasPrefix(k, "x/bypass.go:gated:") {
			t.Errorf("%s: a write on a fresh gate was flagged", k)
		}
	}
}

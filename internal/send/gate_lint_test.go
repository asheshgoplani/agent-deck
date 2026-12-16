package send

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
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
// "path:function:writer" (for a package-level const, var or type, the
// first name it declares stands in for the function), with how many uses
// that function has and why
// they are safe. A new use, also inside a listed function, changes the
// count and fails the guard.
type paneSite struct {
	n   int
	why string
}

var paneWriteSites = map[string]paneSite{
	"cmd/agent-deck/mcp_cmd.go:mcpContinueSend:SendKeysAndEnter":                                                           {1, "gated: p is the session.GatedPane that handleMCPAttach / handleMCPDetach made"},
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
	"internal/session/remote_keysender.go:RemoteKeySender.run:tmux send-keys":                                              {1, "operator: runs `agent-deck session send-keys` on the remote for TUI insert mode"},
	"internal/tmux/keysender.go:localKeySender.SendEnter:tmux send-keys":                                                   {1, "operator: control-mode stream writer used only by TUI insert mode (session send-keys --stream)"},
	"internal/tmux/keysender.go:localKeySender.SendKeys:tmux send-keys":                                                    {1, "operator: control-mode stream writer used only by TUI insert mode (session send-keys --stream)"},
	"internal/tmux/keysender.go:localKeySender.SendNamedKey:tmux send-keys":                                                {1, "operator: control-mode stream writer used only by TUI insert mode (session send-keys --stream)"},
	"internal/session/remote_keysender.go:OpenStreamingRemoteKeySender:tmux send-keys":                                     {1, "operator: runs `agent-deck session send-keys --stream` on the remote for TUI insert mode"},
	"cmd/agent-deck/session_switch_settle.go:settleTmuxDeps:SendNamedKeyToPrimaryWindow":                                   {1, "menu by design: answers the trust and setup dialogs that finish a session switch without a human"},
	"internal/session/wait_timer.go:waitTimerSendKey:SendNamedKeyToPrimaryWindow":                                          {1, "menu by design: presses the wait timer's key only when no person is attached"},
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
	"cmd/agent-deck/completion_cmd.go:completionTree:tmux send-keys":                                                       {2, "not a write: the agent-deck `session send-keys` subcommand name"},
	"cmd/agent-deck/perf_cmd.go:cliTimedSubcommands:tmux send-keys":                                                        {1, "not a write: the agent-deck `session send-keys` subcommand name"},
	"cmd/agent-deck/remote_exec.go:remoteCommandArgs:tmux send-keys":                                                       {1, "not a write: matches the agent-deck `session send-keys` subcommand name"},
	"cmd/agent-deck/session_cmd.go:handleSession:tmux send-keys":                                                           {1, "not a write: dispatches the agent-deck `session send-keys` subcommand"},
	"cmd/agent-deck/telemetry_features.go:cliFeatures:tmux send-keys":                                                      {1, "not a write: the agent-deck `session send-keys` subcommand name"},
	"cmd/agent-deck/session_send_keys_cmd.go:handleSessionSendKeys:tmux send-keys":                                         {2, "not a write: error text"},
	"cmd/agent-deck/session_send_keys_cmd.go:refuseIfSuggestionShown:tmux send-keys":                                       {1, "not a write: error text"},
	"internal/tmux/socket.go:errSendKeysTimeout:shell tmux write":                                                          {1, "not a write: error text"},
}

// transportFiles are the gate and the tmux transport it drives: the only
// code that may write to a pane directly.
var transportFiles = map[string]bool{
	"internal/send/gate.go":          true,
	"internal/tmux/tmux_sendkeys.go": true,
	"internal/tmux/pinned_pane.go":   true,
}

// tmuxWriteCommands are tmux commands that put keys or text into a pane. A
// string literal anywhere in a production file (call argument, slice or
// array element, const, var, ...) whose value is one, or whose first word
// is one ("send-keys -l -t"), is a pane write.
var tmuxWriteCommands = map[string]bool{"send-keys": true, "paste-buffer": true, "load-buffer": true, "set-buffer": true}

// tmuxWriteAliases are tmux's short names for the write commands. "send" is
// also an ordinary word and an agent-deck subcommand, so an alias counts
// only where it reads as a tmux command: followed by a flag ("send -t x"),
// or as the whole literal at tmux's command position (see markArgv).
var tmuxWriteAliases = map[string]bool{"send": true, "pasteb": true, "loadb": true, "setb": true}

// tmuxShellWrite is a shell command line that writes keys into a pane.
var tmuxShellWrite = regexp.MustCompile(`tmux\s+(?:-\S+\s+\S+\s+)*(?:send-keys|send|paste-buffer|pasteb|load-buffer|loadb|set-buffer|setb)\b`)

const (
	sendPkgPath    = "github.com/asheshgoplani/agent-deck/internal/send"
	sessionPkgPath = "github.com/asheshgoplani/agent-deck/internal/session"
)

// gateConstructors are the functions that return a gated pane, by the
// import path of the package that declares them.
var gateConstructors = map[string]map[string]bool{
	sendPkgPath:    {"Gated": true, "GatedWithPatterns": true},
	sessionPkgPath: {"GatedPane": true},
}

type paneWriteUse struct {
	key  string // path:function:what
	line int
}

// gateScan is what the guard knows about one file: what each identifier
// resolves to (go/types on the file alone, imports left unresolved), which
// package the file itself is, and which variables (by declaration, not by
// name) hold a fresh gate.
type gateScan struct {
	rel      string
	fset     *token.FileSet
	info     *types.Info
	selfPath string // import path of the file's own package, if it is send or session
	gated    map[types.Object]bool
	argvLits map[*ast.BasicLit]bool // literals that read as a tmux argv word
	uses     []paneWriteUse
}

// noImports fails every import, so go/types gives each one a stand-in
// package that keeps its import path and accepts any selector on it.
type noImports struct{}

func (noImports) Import(path string) (*types.Package, error) {
	return nil, fmt.Errorf("guard resolves identifiers only, not %s", path)
}

func newGateScan(rel string, file *ast.File, fset *token.FileSet) *gateScan {
	g := &gateScan{rel: rel, fset: fset, argvLits: map[*ast.BasicLit]bool{}}
	g.info = &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	// The file is checked alone, so names from its package's other files
	// and its imports are errors; they are ignored. What matters is that
	// each local identifier resolves to its own declaration, scope by scope.
	conf := types.Config{Importer: noImports{}, Error: func(error) {}, DisableUnusedImportCheck: true}
	_, _ = conf.Check(file.Name.Name, fset, []*ast.File{file}, g.info)
	// A bare Gated(...) / GatedPane(...) is the real one only inside the
	// real package: the file's path and its package clause must both say so.
	dir := rel[:max(strings.LastIndex(rel, "/"), 0)]
	switch {
	case dir == "internal/send" && file.Name.Name == "send":
		g.selfPath = sendPkgPath
	case dir == "internal/session" && file.Name.Name == "session":
		g.selfPath = sessionPkgPath
	}
	g.gated = g.gatedObjects(file)
	return g
}

// freshFromGate: x is a call of the real send.Gated / send.GatedWithPatterns
// / session.GatedPane, resolved through the file's imports, not by name.
func (g *gateScan) freshFromGate(x ast.Expr) bool {
	call, ok := x.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		pkg, ok := f.X.(*ast.Ident)
		if !ok {
			return false
		}
		// Not a *types.PkgName: a local variable named like the package.
		pn, ok := g.info.Uses[pkg].(*types.PkgName)
		return ok && gateConstructors[pn.Imported().Path()][f.Sel.Name]
	case *ast.Ident:
		if g.selfPath == "" || !gateConstructors[g.selfPath][f.Name] {
			return false
		}
		// Unresolved: declared in another file of the package. A func at
		// package scope: this file's own (the real package cannot declare
		// it twice). A local variable or func literal of that name is never
		// the gate.
		switch obj := g.info.Uses[f].(type) {
		case nil:
			return true
		case *types.Func:
			return obj.Parent() == obj.Pkg().Scope()
		}
	}
	return false
}

// objectOf is the declaration an identifier defines or refers to.
func (g *gateScan) objectOf(e ast.Expr) types.Object {
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	return g.info.ObjectOf(id)
}

// gatedObjects returns the variables defined as x := <fresh gate> and
// never assigned again or have their address taken. Keyed by declaration,
// so an inner `g := s` that shadows a gated g is a different variable.
func (g *gateScan) gatedObjects(file *ast.File) map[types.Object]bool {
	fresh := map[types.Object]bool{}
	assigns := map[types.Object]int{}
	escaped := map[types.Object]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				obj := g.objectOf(lhs)
				if obj == nil {
					continue
				}
				assigns[obj]++
				// Defs, not Uses: a := that redeclares an existing
				// variable is an assignment to it, not a fresh one.
				if id := lhs.(*ast.Ident); x.Tok == token.DEFINE && len(x.Lhs) == len(x.Rhs) && g.info.Defs[id] != nil && g.freshFromGate(x.Rhs[i]) {
					fresh[obj] = true
				}
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{x.Key, x.Value} {
				if obj := g.objectOf(e); obj != nil {
					assigns[obj]++
				}
			}
		case *ast.UnaryExpr:
			if obj := g.objectOf(x.X); obj != nil && x.Op == token.AND {
				escaped[obj] = true
			}
		}
		return true
	})
	gated := map[types.Object]bool{}
	for obj := range fresh {
		if assigns[obj] == 1 && !escaped[obj] {
			gated[obj] = true
		}
	}
	return gated
}

func (g *gateScan) add(site, what string, pos token.Pos) {
	g.uses = append(g.uses, paneWriteUse{g.rel + ":" + site + ":" + what, g.fset.Position(pos).Line})
}

// tmuxWriteLiteral reports the tmux write command a string literal names.
func (g *gateScan) tmuxWriteLiteral(lit *ast.BasicLit, v string) (string, bool) {
	words := strings.Fields(v)
	if len(words) == 0 {
		return "", false
	}
	switch first := words[0]; {
	case tmuxWriteCommands[first]:
		return first, true
	case tmuxWriteAliases[first] && len(words) > 1 && strings.HasPrefix(words[1], "-"):
		return first, true
	case tmuxWriteAliases[first] && len(words) == 1 && strings.TrimSpace(v) == v && g.argvLits[lit]:
		return first, true
	}
	return "", false
}

// markArgv records the literal at tmux's command position in list, where
// an alias is a write: the first word after a "tmux" literal and its global
// flags, the first literal argument of a call whose name says tmux, or the
// first element of a slice or array literal (an argv for tmux).
func (g *gateScan) markArgv(list []ast.Expr, tmuxCall bool, isList bool) {
	if isList && len(list) > 0 {
		g.markCommandPos(list[:1])
	}
	for i, e := range list {
		v, ok := stringLit(e)
		if !ok {
			continue
		}
		if tmuxCall {
			g.markCommandPos(list[i:])
			tmuxCall = false
		}
		if v == "tmux" {
			g.markCommandPos(list[i+1:])
		}
	}
}

// tmuxValueFlags are tmux's global flags that take a value.
var tmuxValueFlags = map[string]bool{"-L": true, "-S": true, "-f": true, "-c": true, "-T": true}

// markCommandPos marks the first literal of list that is not a tmux global
// flag or a flag's value.
func (g *gateScan) markCommandPos(list []ast.Expr) {
	for j := 0; j < len(list); {
		v, ok := stringLit(list[j])
		switch {
		case !ok:
			return
		case tmuxValueFlags[v]:
			j += 2
		case strings.HasPrefix(v, "-"):
			j++
		default:
			g.argvLits[list[j].(*ast.BasicLit)] = true
			return
		}
	}
}

func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	return v, err == nil
}

// inspect records every pane write under n, naming the site `site`.
func (g *gateScan) inspect(site string, n ast.Node) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			name := ""
			switch f := x.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				name = f.Sel.Name
			}
			g.markArgv(x.Args, strings.Contains(strings.ToLower(name), "tmux"), false)
		case *ast.CompositeLit:
			// An argv is a slice or array literal, or an element literal
			// with its type elided ([][]string{{"send-keys", ...}}).
			_, isList := x.Type.(*ast.ArrayType)
			isList = isList || x.Type == nil
			g.markArgv(x.Elts, false, isList)
		case *ast.SelectorExpr:
			if !rawPaneWrites[x.Sel.Name] || g.freshFromGate(x.X) {
				return true
			}
			if obj := g.objectOf(x.X); obj != nil && g.gated[obj] {
				return true
			}
			g.add(site, x.Sel.Name, x.Pos())
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return true
			}
			v, err := strconv.Unquote(x.Value)
			if err != nil {
				return true
			}
			if cmd, ok := g.tmuxWriteLiteral(x, v); ok {
				g.add(site, "tmux "+cmd, x.Pos())
			} else if tmuxShellWrite.MatchString(v) {
				g.add(site, "shell tmux write", x.Pos())
			}
		}
		return true
	})
}

// paneWriteUses returns every pane write in a production file: a reference
// (call or method value) to a raw writer, a string literal naming a tmux
// write command, a tmux shell command line, and a method named InputGate
// (which marks a target as gated). It walks the whole file: function
// bodies, and the values of package-level const and var declarations
// (named by their first declared name).
func paneWriteUses(rel string, file *ast.File, fset *token.FileSet) []paneWriteUse {
	g := newGateScan(rel, file, fset)
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				name = recvName(d.Recv.List[0].Type) + "." + name
				if d.Name.Name == "InputGate" {
					g.add(name, "InputGate", d.Pos())
				}
			}
			if d.Body != nil {
				g.inspect(name, d.Body)
			}
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.ValueSpec:
					for _, v := range s.Values {
						g.inspect(s.Names[0].Name, v)
					}
				case *ast.TypeSpec:
					g.inspect(s.Name.Name, s.Type)
				}
			}
		}
	}
	return g.uses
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

import "github.com/asheshgoplani/agent-deck/internal/send"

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

// scanInline runs the guard over one inline source file at a path outside
// internal/send and internal/session, as any other package would be.
func scanInline(t *testing.T, src string) map[string]int {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "bypass.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, u := range paneWriteUses("x/bypass.go", file, fset) {
		got[u.key]++
	}
	return got
}

// Each shape here compiled and passed the guard before round 3 of review:
// tmux aliases, a write command in a slice literal, a const or a Fields
// string, a package-level func literal, a gated name shadowed or reassigned,
// and a local function or variable posing as the gate. Method values and
// wrappers were already caught; they stay pinned here.
func TestPaneWriteGuard_Round3BypassShapes(t *testing.T) {
	const imports = `import (
	"os/exec"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

var _ = strings.Fields
var _ = session.GatedPane
var _ = send.Gated
var _ = exec.Command
`
	cases := []struct {
		name string
		src  string
		want map[string]int
	}{
		{"alias send", `package p
` + imports + `
func bypass(s *tmux.Session) {
	_ = exec.Command("tmux", "send", "-t", s.Name(), "y", "Enter").Run()
	_ = exec.Command("tmux", "-S", "/tmp/sock", "send", "-t", s.Name(), "Enter").Run()
}
`, map[string]int{"x/bypass.go:bypass:tmux send": 2}},
		{"alias pasteb loadb setb", `package p
` + imports + `
func bypass(s *tmux.Session) {
	_ = exec.Command("tmux", "loadb", "-").Run()
	_ = exec.Command("tmux", "setb", "y").Run()
	_ = exec.Command("tmux", "pasteb", "-t", s.Name()).Run()
}
`, map[string]int{"x/bypass.go:bypass:tmux loadb": 1, "x/bypass.go:bypass:tmux setb": 1, "x/bypass.go:bypass:tmux pasteb": 1}},
		{"slice literal argv", `package p
` + imports + `
func bypass(s *tmux.Session) {
	args := []string{"send-keys", "-t", s.Name(), "y", "Enter"}
	_ = exec.Command("tmux", args...).Run()
	short := []string{"send", "-t", s.Name(), "Enter"}
	_ = exec.Command("tmux", short...).Run()
}
`, map[string]int{"x/bypass.go:bypass:tmux send-keys": 1, "x/bypass.go:bypass:tmux send": 1}},
		{"Fields literal", `package p
` + imports + `
func bypass(s *tmux.Session) {
	args := append(strings.Fields("send-keys -t"), s.Name(), "y", "Enter")
	_ = exec.Command("tmux", args...).Run()
}
`, map[string]int{"x/bypass.go:bypass:tmux send-keys": 1}},
		{"const write command", `package p
` + imports + `
const writeCmd = "send-keys"

func bypass(s *tmux.Session) {
	const pasteCmd = "paste-buffer"
	_ = exec.Command("tmux", writeCmd, "-t", s.Name(), "y", "Enter").Run()
	_ = exec.Command("tmux", pasteCmd, "-t", s.Name()).Run()
}
`, map[string]int{"x/bypass.go:writeCmd:tmux send-keys": 1, "x/bypass.go:bypass:tmux paste-buffer": 1}},
		{"package-level func literal var", `package p
` + imports + `
var press = func(s *tmux.Session) error { return s.SendEnter() }

var (
	argv = []string{"load-buffer", "-"}
)
`, map[string]int{"x/bypass.go:press:SendEnter": 1, "x/bypass.go:argv:tmux load-buffer": 1}},
		{"shadowed gated name in inner block", `package p
` + imports + `
func bypass(s *tmux.Session) {
	g := send.Gated(s, "shell")
	_ = g.SendEnter()
	if s != nil {
		g := s
		_ = g.SendKeysAndEnter("y")
	}
}
`, map[string]int{"x/bypass.go:bypass:SendKeysAndEnter": 1}},
		{"shadowed gated name in bare block", `package p
` + imports + `
func bypass(s *tmux.Session) error {
	g := send.Gated(s, "shell")
	_ = g.SendKeysAndEnter("y")
	{
		g := s
		return g.SendEnter()
	}
}
`, map[string]int{"x/bypass.go:bypass:SendEnter": 1}},
		{"gated name reassigned", `package p
` + imports + `
type keys interface{ SendEnter() error }

func bypass(s *tmux.Session) error {
	var g keys
	g2 := send.Gated(s, "shell")
	g = g2
	g2 = nil
	_ = g
	_ = g2
	h := session.GatedPane(s, "shell")
	h = nil
	return h.SendEnter()
}
`, map[string]int{"x/bypass.go:bypass:SendEnter": 1}},
		{"local Gated spoof", `package p
` + imports + `
func Gated(s *tmux.Session, tool string) *tmux.Session { return s }

func bypass(s *tmux.Session) {
	_ = Gated(s, "shell").SendEnter()
	g := Gated(s, "shell")
	_ = g.SendKeysAndEnter("y")
}
`, map[string]int{"x/bypass.go:bypass:SendEnter": 1, "x/bypass.go:bypass:SendKeysAndEnter": 1}},
		{"local GatedPane and GatedWithPatterns spoof", `package p
` + imports + `
func GatedPane(s *tmux.Session, tool string) *tmux.Session { return s }

type spoof struct{}

func (spoof) GatedWithPatterns(s *tmux.Session, tool string, p any) *tmux.Session { return s }

func bypass(s *tmux.Session) {
	_ = GatedPane(s, "shell").SendEnter()
	sp := spoof{}
	_ = sp.GatedWithPatterns(s, "shell", nil).SendKeysAndEnter("y")
}
`, map[string]int{"x/bypass.go:bypass:SendEnter": 1, "x/bypass.go:bypass:SendKeysAndEnter": 1}},
		{"bare Gated in a package named send outside internal/send", `package send

import "github.com/asheshgoplani/agent-deck/internal/tmux"

func Gated(s *tmux.Session, tool string) *tmux.Session { return s }

func bypass(s *tmux.Session) {
	_ = Gated(s, "shell").SendEnter()
}
`, map[string]int{"x/bypass.go:bypass:SendEnter": 1}},
		{"package named send from another path or shadowed by a variable", `package p

import (
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	session "example.com/not/agentdeck/session"
)

type spoof struct{}

func (spoof) Gated(s *tmux.Session, tool string) *tmux.Session { return s }

func bypass(s *tmux.Session) {
	_ = session.GatedPane(s, "shell").SendEnter()
	send := spoof{}
	_ = send.Gated(s, "shell").SendKeysAndEnter("y")
}
`, map[string]int{"x/bypass.go:bypass:SendEnter": 1, "x/bypass.go:bypass:SendKeysAndEnter": 1}},
		{"method value and wrapper", `package p
` + imports + `
type rawPresser struct{ s *tmux.Session }

func (r rawPresser) Go() error { return r.s.SendEnter() }

func bypass(s *tmux.Session) {
	f := s.SendKeysAndEnter
	_ = f("y")
}
`, map[string]int{"x/bypass.go:rawPresser.Go:SendEnter": 1, "x/bypass.go:bypass:SendKeysAndEnter": 1}},
		{"legitimate gate and ordinary strings are not flagged", `package p
` + imports + `
const hint = "send a message first so the agent can start"

var subcommands = []string{"start", "send", "send-status"}

func gated(s *tmux.Session, cmd string) error {
	g := send.Gated(s, "shell")
	_ = g.SendKeysAndEnter("y")
	_ = send.Gated(s, "shell").SendEnter()
	p := session.GatedPane(s, "claude")
	_ = p.SendEnter()
	switch cmd {
	case "send", "loadb":
		return exec.Command("agent-deck", "session", "send", "x", "please send it").Run()
	}
	_ = []string{"session", "send", "x"}
	_ = []string{"tmux", "session_start", "send", "worktree"}
	return nil
}
`, map[string]int{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scanInline(t, tc.src)
			for k, n := range tc.want {
				if got[k] != n {
					t.Errorf("%s: guard saw %d use(s), want %d (all: %v)", k, got[k], n, got)
				}
			}
			for k, n := range got {
				if _, ok := tc.want[k]; !ok {
					t.Errorf("%s: %d unexpected use(s) (all: %v)", k, n, got)
				}
			}
		})
	}
}

package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/shellwords"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Registry is the unified, in-memory view of every tool agent-deck knows about:
// the canonical built-ins (static, from builtins.go) plus any user-defined
// [tools.<name>] entries merged in at Init time.
//
// It replaces the two-source-of-truth split that issue #1258 describes:
//   - detectTool()        -> Registry.Match()
//   - isBuiltinToolName()  -> Registry.IsBuiltin()
//   - GetToolDef()         -> Registry.GetCustom()  (see note below)
//   - GetCustomToolNames() -> Registry.CustomNames()
//
// Precedence rule (issue #1258 — chose option (a): reject + warn):
//
//	A custom [tools.<name>] whose name EXACTLY matches a built-in is rejected
//	with a startup warning, and the built-in is kept. This preserves the prior
//	"built-in wins" behavior while making the previously-silent shadow (#13)
//	explicit. To customize a built-in's command, use a different name plus
//	compatible_with = "<builtin>".
//
// A Registry is immutable after Init; rebuild via Init for a new config.
type Registry struct {
	order    []string               // built-in precedence order, drives Match()
	builtins map[string]builtinTool // name -> built-in record
	custom   map[string]ToolDef     // name -> user-defined tool (shadows dropped)

	// --- show_only_installed_tools filter state (issue #1259) ---
	// These are populated ONLY when the filter is enabled at Init. With the
	// filter off they stay zero-valued and every visibility method short-circuits
	// to "show everything", so the default path is byte-identical to before.
	filterInstalled bool            // the flag was on at Init (probe ran)
	installed       map[string]bool // name -> command resolved on PATH (shell always true)
	fallback        bool            // filter on AND nothing but shell resolved -> show all + hint

	// userHidden is the [ui].hidden_tools denylist (always applied).
	userHidden map[string]bool
}

var registryLog = logging.ForComponent(logging.CompSession)

// lookPathFn and statFn are indirections over exec.LookPath / os.Stat so tests
// can simulate a host where specific commands are (or are not) on PATH without
// mutating the real environment. Production code uses the real implementations.
var (
	lookPathFn = exec.LookPath
	statFn     = os.Stat
)

// probeInstalled reports whether a tool command resolves on the host.
//
//   - Absolute paths are checked with os.Stat (the binary must exist on disk).
//   - Commands that contain whitespace and are NOT absolute paths are inline
//     shell expressions or wrapper invocations (e.g. `bash -c "..."` or
//     `my-wrapper claude`); splitting and probing the wrapper is more work than
//     it's worth and would surprise users with intentional wrapper setups, so we
//     treat them as installed (issue #1259).
//   - Everything else is a bare command name, resolved with exec.LookPath.
func probeInstalled(command string) bool {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return false
	}
	if filepath.IsAbs(cmd) {
		_, err := statFn(cmd)
		return err == nil
	}
	if strings.ContainsAny(cmd, " \t") {
		return true
	}
	if _, err := lookPathFn(cmd); err == nil {
		return true
	}
	for _, dir := range localSpawnPathDirs() {
		if executableFile(filepath.Join(dir, cmd)) {
			return true
		}
	}
	return false
}

// Init builds a Registry from the static built-ins plus the supplied custom
// tools (typically config.Tools from LoadUserConfig). Custom entries whose name
// shadows a built-in are dropped with a warning (precedence rule (a)). Their
// detection pattern fields are still applied by MergeToolPatterns, so an entry
// that sets only those is accepted silently, and one that also sets other
// fields warns that only the patterns are used.
//
// Init is the single explicit constructor — tests build registries directly via
// Init(map[string]ToolDef{...}) rather than poking package globals. It builds an
// UNFILTERED registry (show_only_installed_tools off): no PATH probing happens,
// so behavior is byte-identical to before issue #1259.
func Init(custom map[string]ToolDef) *Registry {
	return InitFiltered(custom, false, nil)
}

// InitFiltered builds a Registry, optionally running the show_only_installed_tools
// probe (issue #1259). When showOnlyInstalled is false the probe is skipped
// ENTIRELY — not "probe then ignore" — so the default path makes zero LookPath
// calls and is byte-identical to Init's prior behavior.
//
// Caching policy: the probe runs only here, at construction time. The process
// registry (currentRegistry) rebuilds whenever the cached *UserConfig pointer
// changes, so a mid-session config edit re-probes on the next dialog open. There
// is deliberately no separate timer/refresh path (issue #1259 caching note).
func InitFiltered(custom map[string]ToolDef, showOnlyInstalled bool, hiddenTools []string) *Registry {
	r := &Registry{
		builtins: make(map[string]builtinTool),
		custom:   make(map[string]ToolDef),
	}
	for _, bt := range builtinTools() {
		r.order = append(r.order, bt.Name)
		r.builtins[bt.Name] = bt
	}
	for name, def := range custom {
		if name == "opencode2" {
			registryLog.Warn("ignored custom tool: name shadows a built-in launcher", "name", name)
			continue
		}
		if _, isBuiltin := r.builtins[name]; isBuiltin {
			applied, ignored := builtinOverrideFields(name, def)
			switch {
			case applied && !ignored:
				// Honored as is, nothing to report.
			case applied:
				message := "custom tool for a built-in: only its detection patterns are used, other fields are ignored"
				if name == "antigravity" {
					message = "custom tool for a built-in: only its command and detection patterns are used, other fields are ignored"
				}
				if name == "devin" {
					message = "custom tool for a built-in: only its command, wrapper and detection patterns are used, other fields are ignored"
				}
				registryLog.Warn(message,
					"name", name,
					"hint", "move unsupported fields to a renamed custom tool with compatible_with = \""+name+"\"")
			default:
				registryLog.Warn("ignored custom tool: name shadows a built-in",
					"name", name,
					"hint", "rename your custom tool and set compatible_with = \""+name+"\" instead")
			}
			continue
		}
		r.custom[name] = def
	}

	if len(hiddenTools) > 0 {
		r.userHidden = make(map[string]bool, len(hiddenTools))
		for _, name := range hiddenTools {
			r.userHidden[name] = true
		}
	}

	if showOnlyInstalled {
		r.runInstalledProbe()
	}
	return r
}

// commandPositionMatch reports whether tok is the command of one of line's
// simple commands: `cd /p && devin` matches, `echo devin` does not.
func commandPositionMatch(line, tok string) bool {
	commands, ok := shellwords.Commands(line)
	if !ok {
		return false
	}
	for _, cmd := range commands {
		if words, valid := shellwords.Split(cmd); valid && shellwords.ExecutableBase(words) == tok {
			return true
		}
	}
	return false
}

// builtinLegacyWrapper is the wrapper of a [tools.<name>] entry for a tool
// that was a custom tool before it was built in (devin), which GetToolDef no
// longer returns for the built-in name. "" for every other tool.
func builtinLegacyWrapper(name string) string {
	if name != "devin" {
		return ""
	}
	config, _ := LoadUserConfig()
	if config == nil {
		return ""
	}
	return strings.TrimSpace(config.Tools[name].Wrapper)
}

// builtinOverrideFields splits a [tools.<builtin>] entry into what is used and
// what is not. applied is true when the entry sets detection pattern fields and
// the built-in has pattern defaults, which is when MergeToolPatterns applies
// them. ignored is true when the entry sets any other field, which the built-in
// never takes. A built-in without pattern defaults gets no merge, so its pattern
// fields count as neither.
func builtinOverrideFields(name string, def ToolDef) (applied, ignored bool) {
	rest := def
	rest.BusyPatterns, rest.PromptPatterns, rest.SpinnerChars = nil, nil, nil
	rest.BusyPatternsExtra, rest.PromptPatternsExtra, rest.SpinnerCharsExtra = nil, nil, nil
	applied = tmux.DefaultRawPatterns(name) != nil && !reflect.DeepEqual(def, rest)
	if name == "antigravity" {
		// Keep the command from the custom preset recommended before this tool
		// was built in. GetToolCommand reads it as a fallback.
		applied = applied || rest.Command != ""
		rest.Command = ""
	}
	if name == "devin" {
		// devin was a custom tool before it was built in: an existing
		// [tools.devin] keeps its command (GetToolCommand) and wrapper
		// (builtinLegacyWrapper).
		applied = applied || rest.Command != "" || rest.Wrapper != ""
		rest.Command, rest.Wrapper = "", ""
	}
	ignored = !reflect.DeepEqual(rest, ToolDef{})
	return applied, ignored
}

// runInstalledProbe resolves every registered tool's command against the host
// PATH and records the result. It is the only place the probe runs. shell is
// hardcoded installed (the catch-all; bash/sh is universal and we never want to
// trap users with an empty dialog). When nothing but shell resolves the empty
// fallback engages and visibility reverts to "show all" + a hint.
func (r *Registry) runInstalledProbe() {
	r.filterInstalled = true
	r.installed = make(map[string]bool, len(r.order)+len(r.custom))
	nonShellInstalled := 0

	for _, name := range r.order {
		if name == "shell" {
			r.installed[name] = true // shell is always shown
			continue
		}
		// Built-in probe uses the bare tool name, except Cursor: honor an
		// explicit [cursor].command override, otherwise accept either stock
		// entrypoint (`agent` or `cursor`).
		//
		// DeepSeek is the same shape of exception, twice over. The tool is named
		// for the vendor and the binary it launches is `dsh`, so probing the
		// bare name would hide it on a host that has it — and `dsh` is ALSO a
		// long-standing Debian/Ubuntu command ("dancer's shell", a distributed
		// shell), so merely finding one on PATH is not evidence of DeepSeek
		// Harness. DeepSeekInstalled resolves the configured command and, for
		// the bare default name, confirms the binary identifies itself.
		ok := false
		switch name {
		case "cursor":
			ok = cursorCommandInstalled()
		case "deepseek":
			ok = DeepSeekInstalled(GetToolCommand("deepseek"))
		case "antigravity", "devin":
			ok = paneCommandInstalled(GetToolCommand(name))
		default:
			ok = probeInstalled(name)
		}
		r.installed[name] = ok
		if ok {
			nonShellInstalled++
		}
	}
	for name, def := range r.custom {
		// Probe the custom entry's OWN command. For compatible_with tools this is
		// the user's wrapper binary, NOT the parent built-in — a missing wrapper is
		// hidden even though the built-in it's compatible with resolves.
		ok := probeInstalled(def.Command)
		r.installed[name] = ok
		if ok {
			nonShellInstalled++
		}
	}
	r.installed["opencode2"] = probeInstalled("opencode2")
	if r.installed["opencode2"] {
		nonShellInstalled++
	}

	r.fallback = nonShellInstalled == 0
}

// IsBuiltin reports whether name is one of the canonical built-in tools.
// Replaces isBuiltinToolName().
func (r *Registry) IsBuiltin(name string) bool {
	name = CanonicalToolName(name)
	_, ok := r.builtins[name]
	return ok
}

// GetCustom returns the user-defined ToolDef for name, or nil if name is not a
// custom tool. Built-in names return nil here (a shadowing custom entry was
// already rejected at Init), which is exactly the legacy GetToolDef() contract
// that many callers rely on (they branch on a nil result to fall back to
// built-in handling). GetToolDef() delegates here, NOT to Get().
func (r *Registry) GetCustom(name string) *ToolDef {
	if def, ok := r.custom[name]; ok {
		d := def
		return &d
	}
	return nil
}

// Get returns the unified entry for name as a *ToolDef: a custom tool if one is
// defined, otherwise a synthesized ToolDef for the built-in, otherwise nil.
//
// This is the new single lookup surface for NEW code that genuinely wants "tell
// me about this tool, built-in or custom." Existing callers stay on GetCustom
// via GetToolDef() to remain byte-identical (see GetCustom).
func (r *Registry) Get(name string) *ToolDef {
	if def := r.GetCustom(name); def != nil {
		return def
	}
	if bt, ok := r.builtins[name]; ok {
		return &ToolDef{Command: bt.Name, Icon: bt.Icon}
	}
	return nil
}

// Icon returns the display icon for name: a custom tool's configured icon
// when set, otherwise the built-in icon, otherwise "" for names the registry
// does not know. Callers treat "" as "use your own fallback".
func (r *Registry) Icon(name string) string {
	name = CanonicalToolName(name)
	if def, ok := r.custom[name]; ok && def.Icon != "" {
		return def.Icon
	}
	if bt, ok := r.builtins[name]; ok {
		return bt.Icon
	}
	return ""
}

// Color returns the display color for name. For custom tools it is the
// [tools.<name>] color value verbatim (a lipgloss color such as "#ff9e64");
// for built-ins it is a theme palette slot name (see builtinTool.Color).
// "" means the registry has no color for name and the caller should use its
// default.
func (r *Registry) Color(name string) string {
	name = CanonicalToolName(name)
	if def, ok := r.custom[name]; ok && def.Color != "" {
		return def.Color
	}
	if bt, ok := r.builtins[name]; ok {
		return bt.Color
	}
	return ""
}

// Match resolves a command string to a tool name. Replaces detectTool().
//
// Resolution order, preserving the legacy semantics exactly:
//  1. Exact custom-tool name match on the RAW command (pre-lowercase), mirroring
//     detectTool's leading `GetToolDef(cmd) != nil` check.
//  2. Built-in detect patterns in canonical order (substring or token match,
//     case-insensitive).
//  3. Fallback to "shell".
func (r *Registry) Match(cmd string) string {
	if _, ok := r.custom[cmd]; ok {
		return cmd
	}

	lower := strings.ToLower(cmd)
	fields, valid := shellwords.Split(lower)
	exe := ""
	if valid {
		exe = shellwords.ExecutableBase(fields)
	}
	for _, name := range r.order {
		bt := r.builtins[name]
		for _, sub := range bt.detectSubstrings {
			if strings.Contains(lower, sub) {
				return name
			}
		}
		// Token match: every field is compared whole, and the executable field
		// is additionally compared by basename so "/usr/local/bin/dsh" and
		// "./pi" match like the bare command (#2024). Only the executable
		// position gets basename treatment — argument paths such as
		// "copilot --cwd /home/pi" must not flip detection.
		for _, tok := range bt.detectTokens {
			// executableOnly tools match solely on the executable slot:
			// `echo kimi` must not classify. All other tools keep
			// the legacy whole-line token match.
			if bt.executableOnly {
				if exe != "" && exe == tok {
					return name
				}
				continue
			}
			if bt.commandPosition {
				if commandPositionMatch(lower, tok) {
					return name
				}
				continue
			}
			if slices.Contains(fields, tok) || exe == tok {
				return name
			}
		}
	}
	return "shell"
}

// CustomNames returns the sorted names of user-defined tools (built-in shadows
// already excluded at Init). Returns nil when there are no custom tools, exactly
// like the legacy GetCustomToolNames(). Replaces GetCustomToolNames()'s body.
func (r *Registry) CustomNames() []string {
	if len(r.custom) == 0 {
		return nil
	}
	names := make([]string, 0, len(r.custom))
	for name := range r.custom {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// All returns every canonical built-in as a ToolDef, in precedence order. This
// is the registry-as-data answer to "what are the built-ins?" (the old
// isBuiltinToolName set). Custom tools are reached via CustomNames()/Get().
func (r *Registry) All() []ToolDef {
	out := make([]ToolDef, 0, len(r.order))
	for _, name := range r.order {
		bt := r.builtins[name]
		out = append(out, ToolDef{Command: bt.Name, Icon: bt.Icon})
	}
	return out
}

// --- show_only_installed_tools visibility surface (issue #1259) --------------
//
// This is a PRESENTATION-layer concern applied AFTER Match()/All() resolve. The
// match/resolution logic from #1261 is untouched; the CLI dispatch path never
// consults these methods, so `agent-deck launch -c <hidden-tool>` still works.

// IsVisible reports whether a tool name should appear in the new-session dialogs.
// The [ui].hidden_tools denylist is always applied. show_only_installed_tools
// is applied when enabled unless the empty-fallback is active. "shell" (and its
// empty-command alias "") is always visible.
func (r *Registry) IsVisible(name string) bool {
	if name == "" || name == "shell" {
		return true
	}
	if r.userHidden[name] {
		return false
	}
	if name == "opencode2" && r.userHidden["opencode"] {
		return false
	}
	if !r.filterInstalled || r.fallback {
		return true
	}
	return r.installed[name]
}

// FilterActive reports whether the show_only_installed_tools filter is on,
// regardless of whether the empty-fallback engaged.
func (r *Registry) FilterActive() bool {
	return r.filterInstalled
}

// FilterFallback reports the empty-fallback state: the filter is on but nothing
// other than shell resolved on PATH, so the dialogs show the full list plus a
// one-line hint instead of trapping the user with an empty selection.
func (r *Registry) FilterFallback() bool {
	return r.fallback
}

// Visible returns the built-in ToolDefs that should be shown in dialogs, in
// precedence order. With the filter off (or in fallback) it equals All().
func (r *Registry) Visible() []ToolDef {
	out := make([]ToolDef, 0, len(r.order))
	for _, name := range r.order {
		if !r.IsVisible(name) {
			continue
		}
		bt := r.builtins[name]
		out = append(out, ToolDef{Command: bt.Name, Icon: bt.Icon})
	}
	return out
}

// FilterVisibleNames returns names with hidden tools removed. The empty command
// "" (shell) is always kept.
func (r *Registry) FilterVisibleNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if r.IsVisible(n) {
			out = append(out, n)
		}
	}
	return out
}

// HiddenToolNames returns the configured [ui].hidden_tools denylist.
func (r *Registry) HiddenToolNames() []string {
	out := make([]string, 0, len(r.userHidden))
	for name := range r.userHidden {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// --- process-wide accessor ---------------------------------------------------
//
// The package-level helpers below back the retargeted call sites. The registry
// is rebuilt only when the user config changes, keyed on LoadUserConfig's cached
// *UserConfig identity (stable until config.toml's mtime changes). This keeps a
// single source of truth for built-in identity while preserving the prior
// runtime-reload behavior of the custom-tool path (GetToolDef used to read live
// config on every call).

var (
	registryMu       sync.Mutex
	registryCache    *Registry
	registryCacheCfg *UserConfig
)

// currentRegistry returns the process registry, rebuilding it lazily whenever
// the user config pointer changes.
func currentRegistry() *Registry {
	cfg, _ := LoadUserConfig()
	return registryFor(cfg)
}

// registryFor returns the process registry built for cfg, rebuilding the
// cached one when cfg is not the config it was built from. A status pass
// calls it once with the config it resolved (StatusUpdatePass.toolDef).
func registryFor(cfg *UserConfig) *Registry {
	registryMu.Lock()
	defer registryMu.Unlock()

	if registryCache != nil && registryCacheCfg == cfg {
		return registryCache
	}

	var custom map[string]ToolDef
	showOnlyInstalled := false
	var hiddenTools []string
	if cfg != nil {
		custom = cfg.Tools
		showOnlyInstalled = cfg.UI.ShowOnlyInstalledTools
		hiddenTools = cfg.UI.HiddenTools
	}
	registryCache = InitFiltered(custom, showOnlyInstalled, hiddenTools)
	registryCacheCfg = cfg
	return registryCache
}

// MatchTool resolves a command string to a tool name using the process
// registry. It is the exported seam that cmd/agent-deck's detectTool() wraps.
//
// NOTE: Match never consults the show_only_installed_tools filter — resolution
// is display-independent, so the CLI dispatch path keeps spawning tools that the
// dialogs would hide (issue #1259 non-goal: display filter only, not a gate).
func MatchTool(cmd string) string {
	return currentRegistry().Match(cmd)
}

// ToolIconFor returns the process registry's icon for name ("" if unknown).
// It is the seam internal/ui's ToolIcon() reads before its static fallback.
func ToolIconFor(name string) string {
	return currentRegistry().Icon(name)
}

// ToolColorFor returns the process registry's color for name ("" if unknown).
// It is the seam internal/ui's ToolColor() reads before its static fallback.
func ToolColorFor(name string) string {
	return currentRegistry().Color(name)
}

// --- process-wide show_only_installed_tools accessors (issue #1259) ----------
//
// These back the new-session dialog call sites. They read the cached registry,
// so they reflect the current config and re-probe only when config changes.

// FilterVisibleToolNames removes tools hidden by show_only_installed_tools from
// names. The empty command "" (shell) is always kept. With the flag off it
// returns names unchanged (byte-identical default behavior).
func FilterVisibleToolNames(names []string) []string {
	return currentRegistry().FilterVisibleNames(names)
}

// VisibleToolNames returns the names of every tool (built-in + custom) that
// passes the show_only_installed_tools filter, in built-in-precedence order then
// sorted custom names. With the flag off it returns the full set. Used by the
// web new-session dialog to intersect its static tool list.
func VisibleToolNames() []string {
	r := currentRegistry()
	names := make([]string, 0, len(r.order)+len(r.custom))
	for _, name := range r.order {
		if r.IsVisible(name) {
			names = append(names, name)
		}
		if name == "opencode" && r.IsVisible("opencode2") {
			names = append(names, "opencode2")
		}
	}
	for _, n := range r.CustomNames() {
		if r.IsVisible(n) {
			names = append(names, n)
		}
	}
	return names
}

// ToolFilterActive reports whether show_only_installed_tools is enabled.
func ToolFilterActive() bool {
	return currentRegistry().FilterActive()
}

// ToolFilterFallbackActive reports whether the empty-fallback engaged (filter on,
// nothing but shell resolved) so dialogs can surface the "showing all" hint.
func ToolFilterFallbackActive() bool {
	return currentRegistry().FilterFallback()
}

// ConfiguredHiddenToolNames returns the [ui].hidden_tools denylist from config.
func ConfiguredHiddenToolNames() []string {
	return currentRegistry().HiddenToolNames()
}

// pickerPresetOrder matches buildPresetCommands in internal/ui/newdialog.go.
var pickerPresetOrder = []string{"", "claude", "gemini", "opencode", "opencode2", "codex", "pi", "copilot", "crush", "cursor", "hermes", "deepseek", "omp", "antigravity", "kimi", "devin"}

// PickerToolNames returns tool names for the new-session picker after applying
// hidden_tools and show_only_installed_tools. The empty command "" is mapped
// to "shell" for web consumers.
func PickerToolNames() []string {
	r := currentRegistry()
	presets := append([]string{}, pickerPresetOrder...)
	if custom := r.CustomNames(); len(custom) > 0 {
		presets = append(presets, custom...)
	}
	filtered := r.FilterVisibleNames(presets)
	out := make([]string, 0, len(filtered))
	for _, name := range filtered {
		if name == "" {
			out = append(out, "shell")
			continue
		}
		out = append(out, name)
	}
	return out
}

// ToolInstalled reports whether a new-session tool can start on this machine:
// the program its command runs resolves where a local pane would look
// (paneCommandInstalled). It runs on every call whatever
// show_only_installed_tools says, so the new-session dialog can mark missing
// tools and pick the first installed agent as the default (onboarding).
// A built-in is probed by its configured command ([claude].command and the
// like, arguments allowed), then by its bare name. Claude also counts when its own local install exists
// (~/.claude/local/claude, often reached only through a shell alias).
// "" and "shell" are always installed.
func ToolInstalled(name string) bool {
	switch name {
	case "", "shell":
		return true
	case "cursor":
		return cursorCommandInstalled()
	case "deepseek":
		return DeepSeekInstalled(GetToolCommand("deepseek"))
	case "antigravity":
		return paneCommandInstalled(GetToolCommand(name))
	}
	r := currentRegistry()
	if def, ok := r.custom[name]; ok {
		return paneCommandInstalled(def.Command)
	}
	if cmd := strings.TrimSpace(GetToolCommand(name)); cmd != "" && cmd != name && paneCommandInstalled(cmd) {
		return true
	}
	if paneCommandInstalled(name) {
		return true
	}
	if name == "claude" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if _, err := statFn(filepath.Join(home, ".claude", "local", "claude")); err == nil {
				return true
			}
		}
	}
	return false
}

// paneCommandInstalled reports whether the program a configured command runs
// can be found the way a local pane finds it. The command is split into
// shell words and the program is the first word after any assignments and
// exec/env-style prefixes (shellwords.CommandWords), so
// "/opt/bin/claude --verbose" probes /opt/bin/claude and "npx -y pkg" probes
// npx. A leading ~/ is expanded. A program with a slash must exist as an
// executable file; a bare name is looked up on the process PATH and then in
// the user bin dirs the pane prepends (localSpawnPathDirs: ~/.local/bin,
// ~/bin, Homebrew on macOS). A command this cannot judge without a shell
// (unbalanced quotes, an expansion, a pipe or a relative path) counts as
// installed, so nothing is flagged on a guess.
func paneCommandInstalled(command string) bool {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return false
	}
	if strings.ContainsAny(cmd, "$`|&;<>()") {
		return true
	}
	words, ok := shellwords.Split(cmd)
	if !ok {
		return true
	}
	words = shellwords.CommandWords(words)
	if len(words) == 0 {
		return true
	}
	prog := expandHomeCommand(words[0])
	if strings.Contains(prog, "/") {
		if !filepath.IsAbs(prog) {
			return true
		}
		return executableFile(prog)
	}
	if _, err := lookPathFn(prog); err == nil {
		return true
	}
	for _, dir := range localSpawnPathDirs() {
		if executableFile(filepath.Join(dir, prog)) {
			return true
		}
	}
	return false
}

// executableFile reports whether path is a file someone may execute.
func executableFile(path string) bool {
	info, err := statFn(path)
	return err == nil && info != nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
}

// expandHomeCommand turns a leading "~/" into the home folder, so a
// configured "~/bin/claude" is probed as the absolute path it is.
func expandHomeCommand(cmd string) string {
	if !strings.HasPrefix(cmd, "~/") {
		return cmd
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return cmd
	}
	return filepath.Join(home, cmd[2:])
}

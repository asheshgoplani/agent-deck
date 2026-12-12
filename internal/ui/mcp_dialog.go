package ui

import (
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var mcpDialogLog = logging.ForComponent(logging.CompMCP)

// MCPScope represents LOCAL, GLOBAL, or USER scope
type MCPScope int

const (
	MCPScopeLocal MCPScope = iota
	MCPScopeGlobal
	MCPScopeUser // NEW: Manages ~/.claude.json (ROOT)
)

// MCPColumn represents Attached or Available column
type MCPColumn int

const (
	MCPColumnAttached MCPColumn = iota
	MCPColumnAvailable

	mcpTypeJumpTimeout = 1200 * time.Millisecond
)

// MCPItem represents an MCP in the dialog list
type MCPItem struct {
	Name         string
	Description  string
	IsOrphan     bool   // True if MCP is attached but not in config.toml pool
	IsPooled     bool   // True if this MCP uses socket pool
	Transport    string // "stdio", "http", or "sse"
	HTTPStatus   string // For HTTP MCPs: "running", "stopped", "external", etc.
	HasServerCfg bool   // True if HTTP MCP has [mcps.X.server] config
}

// MCPDialog handles MCP management for Claude, Gemini, Codex, Cursor Agent CLI,
// and OpenCode sessions.
// Hermes uses its own ~/.hermes/config.yaml `mcp_servers:` schema (user-scoped,
// YAML) which is not compatible with Claude's project-scoped .mcp.json — it is
// excluded from the MCP trigger in home.go (see ToolSupportsMCPManager).
type MCPDialog struct {
	visible     bool
	width       int
	height      int
	projectPath string
	sessionID   string // ID of the session being managed (for restart)
	tool        string

	// Current scope and column
	scope  MCPScope
	column MCPColumn

	// Items per scope (attached = enabled, available = pool - attached)
	localAttached   []MCPItem
	localAvailable  []MCPItem
	globalAttached  []MCPItem
	globalAvailable []MCPItem
	userAttached    []MCPItem // USER scope: ~/.claude.json (ROOT)
	userAvailable   []MCPItem // USER scope: ~/.claude.json (ROOT)

	// Selection index per scope/column (6 combinations)
	localAttachedIdx   int
	localAvailableIdx  int
	globalAttachedIdx  int
	globalAvailableIdx int
	userAttachedIdx    int // USER scope index
	userAvailableIdx   int // USER scope index

	// Track changes
	localChanged  bool
	globalChanged bool
	userChanged   bool // USER scope changed

	// Optional writers for the LOCAL/GLOBAL stores of project+global tools
	// (Cursor, OpenCode), set by Home to the session's own writers so a
	// session-specific format (OpenCode v2's native mcp.servers) is kept.
	// Nil means the tool-level WriteLocal/GlobalMCPConfigForTool.
	writeLocal  func([]string) error
	writeGlobal func([]string) error

	err           error
	configError   string // Error message from config parsing
	typeJumpBuf   string
	typeJumpUntil time.Time
}

// NewMCPDialog creates a new MCP management dialog
func NewMCPDialog() *MCPDialog {
	return &MCPDialog{}
}

// mcpDialogProjectAndGlobal reports whether the tool keeps MCPs in a
// project file and a user-level file of its own (LOCAL + GLOBAL, no USER):
// Cursor (.cursor/mcp.json) and OpenCode (opencode.json).
func mcpDialogProjectAndGlobal(tool string) bool {
	return tool == "cursor" || session.CanonicalToolName(tool) == "opencode"
}

// projectAndGlobalMCPInfo reads the LOCAL and GLOBAL stores of a tool for
// which mcpDialogProjectAndGlobal is true.
func projectAndGlobalMCPInfo(tool, projectPath string) *session.MCPInfo {
	if session.CanonicalToolName(tool) == "opencode" {
		return session.GetOpenCodeMCPInfo(projectPath)
	}
	return session.GetCursorMCPInfo(projectPath)
}

// SetWriters routes LOCAL and GLOBAL writes for Cursor/OpenCode through the
// given functions (normally the session's WriteLocalMCPConfig and
// WriteGlobalMCPConfig). Call after Show, which clears them.
func (m *MCPDialog) SetWriters(local, global func([]string) error) {
	m.writeLocal = local
	m.writeGlobal = global
}

// Show displays the MCP dialog for a project
func (m *MCPDialog) Show(projectPath string, sessionID string, tool string) error {
	// Reload config to pick up any changes to config.toml
	// Capture any parse errors to display in dialog
	m.configError = ""
	if _, err := session.ReloadUserConfig(); err != nil {
		m.configError = err.Error()
	}

	// Store session ID and tool for restart
	m.sessionID = sessionID
	m.tool = tool
	m.writeLocal = nil
	m.writeGlobal = nil

	// Get all available MCPs from config.toml (the pool)
	availableMCPs := session.GetAvailableMCPs()
	allNames := session.GetAvailableMCPNames()

	// Build items lookup for descriptions, transport, and pool status
	pool := session.GetGlobalPool()
	httpPool := session.GetGlobalHTTPPool()
	itemsMap := make(map[string]MCPItem)
	for _, name := range allNames {
		def, ok := availableMCPs[name]
		desc := ""
		if ok {
			desc = def.Description
		}

		// Determine transport type and status
		transport := "stdio"
		httpStatus := ""
		hasServerCfg := false
		isPooled := false

		if ok && def.IsHTTP() {
			transport = def.GetTransport()
			hasServerCfg = def.HasAutoStartServer()

			// Check HTTP server status
			if httpPool != nil && httpPool.IsRunning(name) {
				server := httpPool.GetServer(name)
				if server != nil && server.StartedByUs() {
					httpStatus = "running"
				} else {
					httpStatus = "external"
				}
			} else if hasServerCfg {
				httpStatus = "stopped"
			} else {
				httpStatus = "external"
			}
		} else {
			// stdio MCP - check socket pool
			isPooled = pool != nil && pool.ShouldPool(name) && pool.IsRunning(name)
		}

		itemsMap[name] = MCPItem{
			Name:         name,
			Description:  desc,
			IsPooled:     isPooled,
			Transport:    transport,
			HTTPStatus:   httpStatus,
			HasServerCfg: hasServerCfg,
		}
	}

	// Track which MCPs are in the config.toml pool
	poolNames := make(map[string]bool)
	for _, name := range allNames {
		poolNames[name] = true
	}

	// Reset lists
	m.localAttached = nil
	m.localAvailable = nil
	m.globalAttached = nil
	m.globalAvailable = nil
	m.userAttached = nil
	m.userAvailable = nil

	if tool == "gemini" || session.IsCodexCompatible(tool) {
		// Gemini/Codex: only global MCPs from the tool's user config.
		mcpInfo := session.GetGeminiMCPInfo(projectPath)
		if session.IsCodexCompatible(tool) {
			mcpInfo = session.GetCodexMCPInfo("")
		}
		globalAttachedNames := make(map[string]bool)
		for _, name := range mcpInfo.Global {
			globalAttachedNames[name] = true
		}

		// Build attached/available lists for GLOBAL only
		for _, name := range allNames {
			item := itemsMap[name]
			if globalAttachedNames[name] {
				m.globalAttached = append(m.globalAttached, item)
			} else {
				m.globalAvailable = append(m.globalAvailable, item)
			}
		}

		// Add orphan GLOBAL MCPs (attached in settings.json but not in config.toml pool)
		for name := range globalAttachedNames {
			if !poolNames[name] {
				m.globalAttached = append(m.globalAttached, MCPItem{
					Name:        name,
					Description: "(not in config.toml)",
					IsOrphan:    true,
				})
			}
		}
	} else if mcpDialogProjectAndGlobal(tool) {
		// Cursor Agent CLI: project .cursor/mcp.json (local) + ~/.cursor/mcp.json (global)
		// OpenCode: project opencode.json (local) + ~/.config/opencode/opencode.json (global)
		mcpInfo := projectAndGlobalMCPInfo(tool, projectPath)
		localAttachedNames := make(map[string]bool)
		for _, name := range mcpInfo.Local() {
			localAttachedNames[name] = true
		}
		globalAttachedNames := make(map[string]bool)
		for _, name := range mcpInfo.Global {
			globalAttachedNames[name] = true
		}

		for _, name := range allNames {
			item := itemsMap[name]
			if localAttachedNames[name] {
				m.localAttached = append(m.localAttached, item)
			} else if !globalAttachedNames[name] {
				m.localAvailable = append(m.localAvailable, item)
			}
		}
		for name := range localAttachedNames {
			if !poolNames[name] {
				m.localAttached = append(m.localAttached, MCPItem{
					Name:        name,
					Description: "(not in config.toml)",
					IsOrphan:    true,
				})
			}
		}

		for _, name := range allNames {
			item := itemsMap[name]
			if globalAttachedNames[name] {
				m.globalAttached = append(m.globalAttached, item)
			} else {
				m.globalAvailable = append(m.globalAvailable, item)
			}
		}
		for name := range globalAttachedNames {
			if !poolNames[name] {
				m.globalAttached = append(m.globalAttached, MCPItem{
					Name:        name,
					Description: "(not in config.toml)",
					IsOrphan:    true,
				})
			}
		}
	} else {
		// Claude: Load LOCAL attached from .mcp.json
		localAttachedNames := make(map[string]bool)
		mcpInfo := session.GetMCPInfo(projectPath)
		for _, name := range mcpInfo.Local() {
			localAttachedNames[name] = true
		}

		// Load GLOBAL attached from Claude config (includes both global and project-specific MCPs)
		globalAttachedNames := make(map[string]bool)
		for _, name := range session.GetGlobalMCPNames() {
			globalAttachedNames[name] = true
		}
		// Also include project-specific MCPs from Claude's config (projects[path].mcpServers)
		for _, name := range session.GetProjectMCPNames(projectPath) {
			globalAttachedNames[name] = true
		}

		// Build attached/available lists for LOCAL
		for _, name := range allNames {
			item := itemsMap[name]
			if localAttachedNames[name] {
				m.localAttached = append(m.localAttached, item)
			} else if !globalAttachedNames[name] {
				// Only show in LOCAL Available if not already attached globally
				m.localAvailable = append(m.localAvailable, item)
			}
		}

		// Add orphan LOCAL MCPs (attached in .mcp.json but not in config.toml pool)
		// These are "ghost" MCPs that Claude loads but agent-deck couldn't previously manage
		for name := range localAttachedNames {
			if !poolNames[name] {
				m.localAttached = append(m.localAttached, MCPItem{
					Name:        name,
					Description: "(not in config.toml)",
					IsOrphan:    true,
				})
			}
		}

		// Build attached/available lists for GLOBAL
		for _, name := range allNames {
			item := itemsMap[name]
			if globalAttachedNames[name] {
				m.globalAttached = append(m.globalAttached, item)
			} else {
				m.globalAvailable = append(m.globalAvailable, item)
			}
		}

		// Add orphan GLOBAL MCPs (attached in Claude config but not in config.toml pool)
		for name := range globalAttachedNames {
			if !poolNames[name] {
				m.globalAttached = append(m.globalAttached, MCPItem{
					Name:        name,
					Description: "(not in config.toml)",
					IsOrphan:    true,
				})
			}
		}

		// Load USER attached from ~/.claude.json (ROOT config)
		userAttachedNames := make(map[string]bool)
		for _, name := range session.GetUserMCPNames() {
			userAttachedNames[name] = true
		}

		// Build attached/available lists for USER
		for _, name := range allNames {
			item := itemsMap[name]
			if userAttachedNames[name] {
				m.userAttached = append(m.userAttached, item)
			} else {
				m.userAvailable = append(m.userAvailable, item)
			}
		}

		// Add orphan USER MCPs (attached in ~/.claude.json but not in config.toml pool)
		for name := range userAttachedNames {
			if !poolNames[name] {
				m.userAttached = append(m.userAttached, MCPItem{
					Name:        name,
					Description: "(not in config.toml)",
					IsOrphan:    true,
				})
			}
		}
	}

	m.visible = true
	m.projectPath = projectPath
	// Gemini/Codex only have global scope; Cursor/OpenCode use LOCAL+GLOBAL (no USER); Claude uses all three
	if tool == "gemini" || session.IsCodexCompatible(tool) {
		m.scope = MCPScopeGlobal
	} else if mcpDialogProjectAndGlobal(tool) {
		switch session.GetMCPDefaultScope() {
		case "global", "user":
			m.scope = MCPScopeGlobal
		default:
			m.scope = MCPScopeLocal
		}
	} else {
		switch session.GetMCPDefaultScope() {
		case "global":
			m.scope = MCPScopeGlobal
		case "user":
			m.scope = MCPScopeUser
		default:
			m.scope = MCPScopeLocal
		}
	}
	m.column = MCPColumnAttached
	m.localAttachedIdx = 0
	m.localAvailableIdx = 0
	m.globalAttachedIdx = 0
	m.globalAvailableIdx = 0
	m.userAttachedIdx = 0
	m.userAvailableIdx = 0
	m.localChanged = false
	m.globalChanged = false
	m.userChanged = false
	m.err = nil
	m.typeJumpBuf = ""
	m.typeJumpUntil = time.Time{}

	return nil
}

// Hide hides the dialog
func (m *MCPDialog) Hide() {
	m.visible = false
	m.localAttached = nil
	m.localAvailable = nil
	m.globalAttached = nil
	m.globalAvailable = nil
	m.userAttached = nil
	m.userAvailable = nil
	m.err = nil
	m.typeJumpBuf = ""
	m.typeJumpUntil = time.Time{}
}

// IsVisible returns whether the dialog is visible
func (m *MCPDialog) IsVisible() bool {
	return m.visible
}

// HasItems returns true if there are MCPs to manage
func (m *MCPDialog) HasItems() bool {
	return len(m.localAttached)+len(m.localAvailable)+len(m.globalAttached)+len(m.globalAvailable) > 0
}

// HasChanged returns true if any MCPs were changed (any scope)
func (m *MCPDialog) HasChanged() bool {
	result := m.localChanged || m.globalChanged || m.userChanged
	mcpDialogLog.Debug("has_changed_check",
		slog.Bool("local_changed", m.localChanged),
		slog.Bool("global_changed", m.globalChanged),
		slog.Bool("user_changed", m.userChanged),
		slog.Bool("result", result))
	return result
}

// GetProjectPath returns the project path being managed
func (m *MCPDialog) GetProjectPath() string {
	return m.projectPath
}

// GetSessionID returns the session ID being managed
func (m *MCPDialog) GetSessionID() string {
	return m.sessionID
}

// GetError returns any error that occurred
func (m *MCPDialog) GetError() error {
	return m.err
}

// ScrollUp moves the active list cursor up by one (mouse wheel support).
func (m *MCPDialog) ScrollUp() {
	list, idx := m.getCurrentList()
	if len(*list) > 0 && *idx > 0 {
		*idx--
	}
}

// ScrollDown moves the active list cursor down by one (mouse wheel support).
func (m *MCPDialog) ScrollDown() {
	list, idx := m.getCurrentList()
	if len(*list) > 0 && *idx < len(*list)-1 {
		*idx++
	}
}

// SetSize sets the dialog size
func (m *MCPDialog) SetSize(width, height int) {
	m.width = width
	m.height = height
}

// getCurrentList returns the currently focused list and index pointer
func (m *MCPDialog) getCurrentList() (*[]MCPItem, *int) {
	switch {
	case m.scope == MCPScopeLocal && m.column == MCPColumnAttached:
		return &m.localAttached, &m.localAttachedIdx
	case m.scope == MCPScopeLocal && m.column == MCPColumnAvailable:
		return &m.localAvailable, &m.localAvailableIdx
	case m.scope == MCPScopeGlobal && m.column == MCPColumnAttached:
		return &m.globalAttached, &m.globalAttachedIdx
	case m.scope == MCPScopeGlobal && m.column == MCPColumnAvailable:
		return &m.globalAvailable, &m.globalAvailableIdx
	case m.scope == MCPScopeUser && m.column == MCPColumnAttached:
		return &m.userAttached, &m.userAttachedIdx
	case m.scope == MCPScopeUser && m.column == MCPColumnAvailable:
		return &m.userAvailable, &m.userAvailableIdx
	}
	return &m.localAttached, &m.localAttachedIdx
}

// Move moves the selected item between Attached <-> Available
func (m *MCPDialog) Move() {
	mcpDialogLog.Debug("mcp_move_start",
		slog.Int("scope", int(m.scope)),
		slog.Int("column", int(m.column)))
	list, idx := m.getCurrentList()
	if len(*list) == 0 || *idx < 0 || *idx >= len(*list) {
		mcpDialogLog.Debug("mcp_move_early_return", slog.String("reason", "list_empty_or_invalid_index"))
		return
	}

	item := (*list)[*idx]
	mcpDialogLog.Debug("mcp_move_item", slog.String("name", item.Name))

	// Remove from current list
	*list = append((*list)[:*idx], (*list)[*idx+1:]...)

	// Add to other column
	if m.column == MCPColumnAttached {
		// Moving from Attached -> Available
		switch m.scope {
		case MCPScopeLocal:
			m.localAvailable = append(m.localAvailable, item)
			m.localChanged = true
			mcpDialogLog.Debug("mcp_moved_to_available", slog.String("scope", "local"))
		case MCPScopeGlobal:
			m.globalAvailable = append(m.globalAvailable, item)
			m.globalChanged = true
			mcpDialogLog.Debug("mcp_moved_to_available", slog.String("scope", "global"))
		case MCPScopeUser:
			m.userAvailable = append(m.userAvailable, item)
			m.userChanged = true
			mcpDialogLog.Debug("mcp_moved_to_available", slog.String("scope", "user"))
		}
	} else {
		// Moving from Available -> Attached
		switch m.scope {
		case MCPScopeLocal:
			m.localAttached = append(m.localAttached, item)
			m.localChanged = true
			mcpDialogLog.Debug("mcp_moved_to_attached", slog.String("scope", "local"))
		case MCPScopeGlobal:
			m.globalAttached = append(m.globalAttached, item)
			m.globalChanged = true
			mcpDialogLog.Debug("mcp_moved_to_attached", slog.String("scope", "global"))
		case MCPScopeUser:
			m.userAttached = append(m.userAttached, item)
			m.userChanged = true
			mcpDialogLog.Debug("mcp_moved_to_attached", slog.String("scope", "user"))
		}
	}

	mcpDialogLog.Debug("mcp_move_complete",
		slog.Bool("local_changed", m.localChanged),
		slog.Bool("global_changed", m.globalChanged),
		slog.Bool("user_changed", m.userChanged))

	// Adjust index if needed
	if *idx >= len(*list) && len(*list) > 0 {
		*idx = len(*list) - 1
	}
}

func (m *MCPDialog) resetTypeJump() {
	m.typeJumpBuf = ""
	m.typeJumpUntil = time.Time{}
}

func (m *MCPDialog) typeJump(r rune) {
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' {
		return
	}

	now := time.Now()
	if now.After(m.typeJumpUntil) {
		m.typeJumpBuf = ""
	}
	m.typeJumpBuf += strings.ToLower(string(r))
	m.typeJumpUntil = now.Add(mcpTypeJumpTimeout)

	list, idx := m.getCurrentList()
	if len(*list) == 0 {
		return
	}

	findFrom := func(prefix string) int {
		start := *idx + 1
		for i := 0; i < len(*list); i++ {
			j := (start + i) % len(*list)
			name := strings.ToLower((*list)[j].Name)
			if strings.HasPrefix(name, prefix) {
				return j
			}
		}
		return -1
	}

	if match := findFrom(m.typeJumpBuf); match >= 0 {
		*idx = match
		return
	}

	// Fallback: if multi-char prefix misses, try latest rune by itself.
	last := strings.ToLower(string(r))
	if match := findFrom(last); match >= 0 {
		m.typeJumpBuf = last
		*idx = match
	}
}

// Apply saves the changes to the active tool's local, global, or user MCP store.
func (m *MCPDialog) Apply() error {
	mcpDialogLog.Debug("mcp_apply_start",
		slog.String("tool", m.tool),
		slog.Bool("local_changed", m.localChanged),
		slog.Bool("global_changed", m.globalChanged),
		slog.Bool("user_changed", m.userChanged),
		slog.String("project_path", m.projectPath))

	if m.tool == "gemini" || session.IsCodexCompatible(m.tool) {
		// Gemini/Codex: only global scope, write to the tool's user config.
		if m.globalChanged {
			enabledNames := make([]string, len(m.globalAttached))
			for i, item := range m.globalAttached {
				enabledNames[i] = item.Name
			}

			if err := session.WriteGlobalMCPConfigForTool(m.tool, enabledNames); err != nil {
				m.err = err
				return err
			}

			session.InvalidateProjectMCPIntegrationsCache(m.projectPath)
		}
		return nil
	}

	if mcpDialogProjectAndGlobal(m.tool) {
		if m.localChanged {
			enabledNames := make([]string, len(m.localAttached))
			for i, item := range m.localAttached {
				enabledNames[i] = item.Name
			}
			write := m.writeLocal
			if write == nil {
				write = func(names []string) error {
					return session.WriteLocalMCPConfigForTool(m.tool, m.projectPath, names)
				}
			}
			if err := write(enabledNames); err != nil {
				m.err = err
				return err
			}
		}
		if m.globalChanged {
			enabledNames := make([]string, len(m.globalAttached))
			for i, item := range m.globalAttached {
				enabledNames[i] = item.Name
			}
			write := m.writeGlobal
			if write == nil {
				write = func(names []string) error {
					return session.WriteGlobalMCPConfigForTool(m.tool, names)
				}
			}
			if err := write(enabledNames); err != nil {
				m.err = err
				return err
			}
		}
		if m.localChanged || m.globalChanged {
			session.InvalidateProjectMCPIntegrationsCache(m.projectPath)
		}
		return nil
	}

	// Claude: Apply LOCAL changes
	if m.localChanged {
		// Get names of attached MCPs
		enabledNames := make([]string, len(m.localAttached))
		for i, item := range m.localAttached {
			enabledNames[i] = item.Name
		}

		// Write to .mcp.json
		if err := session.WriteMCPJsonFromConfig(m.projectPath, enabledNames); err != nil {
			m.err = err
			return err
		}

		// Clear MCP cache so preview updates
		session.ClearMCPCache(m.projectPath)
	}

	// Claude: Apply GLOBAL changes
	if m.globalChanged {
		// Get names of attached MCPs
		enabledNames := make([]string, len(m.globalAttached))
		for i, item := range m.globalAttached {
			enabledNames[i] = item.Name
		}

		// Write the global set and clear the project half under ONE lock. The
		// global view merges projects[path].mcpServers into what it shows, so
		// these two writes are a single logical change: run as separate calls
		// they take and drop the lock twice, and another writer landing in
		// between sees the new global set with the stale project set still
		// merged in — MCPs the user just removed reading as still attached.
		if err := session.WriteGlobalMCPAndClearProjectMCPs(m.projectPath, enabledNames); err != nil {
			m.err = err
			return err
		}

		// Clear MCP cache so preview updates
		session.ClearMCPCache(m.projectPath)
	}

	// Claude: Apply USER changes (affects ALL sessions!)
	if m.userChanged {
		// Get names of attached MCPs
		enabledNames := make([]string, len(m.userAttached))
		for i, item := range m.userAttached {
			enabledNames[i] = item.Name
		}

		// Write to ~/.claude.json (ROOT config)
		if err := session.WriteUserMCP(enabledNames); err != nil {
			m.err = err
			return err
		}

		// Clear MCP cache so preview updates
		session.ClearMCPCache(m.projectPath)
	}

	return nil
}

// Update handles input
func (m *MCPDialog) Update(msg tea.KeyMsg) (*MCPDialog, tea.Cmd) {
	list, idx := m.getCurrentList()

	switch msg.String() {
	case "tab":
		// Switch scope: LOCAL -> GLOBAL -> USER -> LOCAL (Claude only)
		// Gemini/Codex only have global scope, so Tab does nothing
		// Cursor/OpenCode: LOCAL <-> GLOBAL only
		if m.tool == "gemini" || session.IsCodexCompatible(m.tool) {
			// no-op
		} else if mcpDialogProjectAndGlobal(m.tool) {
			switch m.scope {
			case MCPScopeLocal:
				m.scope = MCPScopeGlobal
			case MCPScopeGlobal:
				m.scope = MCPScopeLocal
			}
		} else {
			switch m.scope {
			case MCPScopeLocal:
				m.scope = MCPScopeGlobal
			case MCPScopeGlobal:
				m.scope = MCPScopeUser
			case MCPScopeUser:
				m.scope = MCPScopeLocal
			}
		}
		m.resetTypeJump()

	case "left", "h":
		// Switch to Attached column
		m.column = MCPColumnAttached
		m.resetTypeJump()

	case "right", "l":
		// Switch to Available column
		m.column = MCPColumnAvailable
		m.resetTypeJump()

	case "up", "k":
		m.resetTypeJump()
		if len(*list) > 0 && *idx > 0 {
			*idx--
		}

	case "down", "j":
		m.resetTypeJump()
		if len(*list) > 0 && *idx < len(*list)-1 {
			*idx++
		}

	case " ":
		m.resetTypeJump()
		m.Move()

	default:
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 {
			m.typeJump(msg.Runes[0])
		}
	}

	return m, nil
}

// View renders the dialog
func (m *MCPDialog) View() string {
	if !m.visible {
		return ""
	}

	// Title varies by tool
	title := "MCP Manager"
	switch {
	case m.tool == "gemini":
		title = "MCP Manager (Gemini)"
	case session.IsCodexCompatible(m.tool):
		title = "MCP Manager (Codex)"
	case m.tool == "cursor":
		title = "MCP Manager (Cursor)"
	case session.CanonicalToolName(m.tool) == "opencode":
		title = "MCP Manager (OpenCode)"
	}

	// Scope tabs - Gemini/Codex only global; Cursor/OpenCode LOCAL+GLOBAL; Claude all three
	var tabs string
	switch {
	case m.tool == "gemini" || session.IsCodexCompatible(m.tool):
		globalTab := lipgloss.NewStyle().Bold(true).Foreground(ColorAccent).Render("[GLOBAL]")
		tabs = "──────────────── " + globalTab + " ────────────────"
	case mcpDialogProjectAndGlobal(m.tool):
		localTab := "LOCAL"
		globalTab := "GLOBAL"
		localStyle := lipgloss.NewStyle().Foreground(ColorTextDim)
		globalStyle := lipgloss.NewStyle().Foreground(ColorTextDim)
		switch m.scope {
		case MCPScopeLocal:
			localStyle = lipgloss.NewStyle().Bold(true).Foreground(ColorAccent)
			localTab = "[" + localTab + "]"
			globalTab = " " + globalTab + " "
		case MCPScopeGlobal:
			globalStyle = lipgloss.NewStyle().Bold(true).Foreground(ColorAccent)
			localTab = " " + localTab + " "
			globalTab = "[" + globalTab + "]"
		}
		tabs = localStyle.Render(localTab) + " ─────────── " + globalStyle.Render(globalTab)
	default:
		// Claude: Show LOCAL/GLOBAL/USER tabs
		localTab := "LOCAL"
		globalTab := "GLOBAL"
		userTab := "USER"

		localStyle := lipgloss.NewStyle().Foreground(ColorTextDim)
		globalStyle := lipgloss.NewStyle().Foreground(ColorTextDim)
		userStyle := lipgloss.NewStyle().Foreground(ColorTextDim)

		switch m.scope {
		case MCPScopeLocal:
			localStyle = lipgloss.NewStyle().Bold(true).Foreground(ColorAccent)
			localTab = "[" + localTab + "]"
			globalTab = " " + globalTab + " "
			userTab = " " + userTab + " "
		case MCPScopeGlobal:
			globalStyle = lipgloss.NewStyle().Bold(true).Foreground(ColorAccent)
			localTab = " " + localTab + " "
			globalTab = "[" + globalTab + "]"
			userTab = " " + userTab + " "
		case MCPScopeUser:
			userStyle = lipgloss.NewStyle().Bold(true).Foreground(ColorYellow) // Yellow to indicate caution
			localTab = " " + localTab + " "
			globalTab = " " + globalTab + " "
			userTab = "[" + userTab + "]"
		}

		tabs = localStyle.Render(localTab) + " ─── " + globalStyle.Render(globalTab) + " ─── " + userStyle.Render(userTab)
	}

	// Get current scope's lists
	var attached, available []MCPItem
	var attachedIdx, availableIdx int
	switch m.scope {
	case MCPScopeLocal:
		attached = m.localAttached
		available = m.localAvailable
		attachedIdx = m.localAttachedIdx
		availableIdx = m.localAvailableIdx
	case MCPScopeGlobal:
		attached = m.globalAttached
		available = m.globalAvailable
		attachedIdx = m.globalAttachedIdx
		availableIdx = m.globalAvailableIdx
	case MCPScopeUser:
		attached = m.userAttached
		available = m.userAvailable
		attachedIdx = m.userAttachedIdx
		availableIdx = m.userAvailableIdx
	}

	// Render columns
	attachedCol := m.renderColumn("Attached", attached, attachedIdx, m.column == MCPColumnAttached)
	availableCol := m.renderColumn("Available", available, availableIdx, m.column == MCPColumnAvailable)

	columns := lipgloss.JoinHorizontal(lipgloss.Top, attachedCol, "  ", availableCol)

	// Scope description
	var scopeDesc string
	switch {
	case m.tool == "gemini":
		scopeDesc = DimStyle.Render("Writes to: ~/.gemini/settings.json")
	case session.IsCodexCompatible(m.tool):
		scopeDesc = DimStyle.Render("Writes to: ~/.codex/config.toml")
	case m.tool == "cursor":
		switch m.scope {
		case MCPScopeLocal:
			if !session.GetManageMCPJson() {
				scopeDesc = lipgloss.NewStyle().Foreground(ColorYellow).Render("⚠ .cursor/mcp.json management disabled (manage_mcp_json = false in config.toml)")
			} else {
				scopeDesc = DimStyle.Render("Writes to: .cursor/mcp.json (project, Cursor Agent CLI)")
			}
		case MCPScopeGlobal:
			scopeDesc = DimStyle.Render("Writes to: ~/.cursor/mcp.json (global, Cursor Agent CLI)")
		default:
			scopeDesc = ""
		}
	case session.CanonicalToolName(m.tool) == "opencode":
		switch m.scope {
		case MCPScopeLocal:
			if !session.GetManageMCPJson() {
				scopeDesc = lipgloss.NewStyle().Foreground(ColorYellow).Render("⚠ opencode.json management disabled (manage_mcp_json = false in config.toml)")
			} else {
				scopeDesc = DimStyle.Render("Writes to: opencode.json (project, OpenCode)")
			}
		case MCPScopeGlobal:
			// WriteOpenCodeGlobalMCP also honours manage_mcp_json.
			if !session.GetManageMCPJson() {
				scopeDesc = lipgloss.NewStyle().Foreground(ColorYellow).Render("⚠ opencode.json management disabled (manage_mcp_json = false in config.toml)")
			} else {
				scopeDesc = DimStyle.Render("Writes to: ~/.config/opencode/opencode.json (global, OpenCode)")
			}
		default:
			scopeDesc = ""
		}
	default:
		switch m.scope {
		case MCPScopeLocal:
			if !session.GetManageMCPJson() {
				scopeDesc = lipgloss.NewStyle().Foreground(ColorYellow).Render("⚠ .mcp.json management disabled (manage_mcp_json = false in config.toml)")
			} else {
				scopeDesc = DimStyle.Render("Writes to: .mcp.json (this project only)")
			}
		case MCPScopeGlobal:
			scopeDesc = DimStyle.Render("Writes to: Claude config (profile-specific)")
		case MCPScopeUser:
			scopeDesc = lipgloss.NewStyle().Foreground(ColorYellow).Render("⚠ Writes to: ~/.claude.json (ALL sessions!)")
		}
	}

	// Error display
	var errText string
	if m.err != nil {
		errText = lipgloss.NewStyle().Foreground(ColorRed).Render("Error: " + m.err.Error())
	}

	// Responsive dialog width
	dialogWidth := m.dialogWidth()
	titleWidth := dialogWidth - 4

	// Hint with consistent styling, on at most two rows broken between
	// items instead of wrapping to a stray "│ Esc". Only when two rows are
	// too narrow do Type jump and ←→ column drop out; Tab scope never does.
	hintStyle := lipgloss.NewStyle().Foreground(ColorComment)
	hintItems := []string{"Tab scope", "←→ column", "Type jump", "Space move", "Enter apply", "Esc cancel"}
	hintDrop := []int{2, 1} // Type jump, ←→ column
	if m.tool == "gemini" || session.IsCodexCompatible(m.tool) {
		hintItems = hintItems[1:]
		hintDrop = []int{1, 0} // Type jump, ←→ column
	}
	jumpSuffix := ""
	if m.typeJumpBuf != "" && time.Now().Before(m.typeJumpUntil) {
		jumpSuffix = "  (" + m.typeJumpBuf + ")"
	}
	hint := hintStyle.Render(renderDialogFooterRows(titleWidth-lipgloss.Width(jumpSuffix), 2, " │ ", hintItems, hintDrop...))
	if jumpSuffix != "" {
		hint += lipgloss.NewStyle().Foreground(ColorTextDim).Render(jumpSuffix)
	}

	// Legend for orphan MCPs
	orphanLegend := ""
	hasOrphans := false
	for _, item := range m.localAttached {
		if item.IsOrphan {
			hasOrphans = true
			break
		}
	}
	if !hasOrphans {
		for _, item := range m.globalAttached {
			if item.IsOrphan {
				hasOrphans = true
				break
			}
		}
	}
	if hasOrphans {
		orphanLegend = lipgloss.NewStyle().Foreground(ColorYellow).Render("⚠ = not in config.toml (add to manage)")
	}

	// Transport legend
	transportLegend := lipgloss.NewStyle().Foreground(ColorTextDim).Render(
		"[S]=stdio  [H]=http  [E]=sse  ●=running  ○=external  ✗=stopped")

	// Assemble dialog
	titleStyle := DialogTitleStyle.Width(titleWidth)

	// Check if we should show empty state help instead of columns
	showEmptyHelp := len(m.localAttached) == 0 && len(m.localAvailable) == 0 &&
		len(m.globalAttached) == 0 && len(m.globalAvailable) == 0 &&
		m.configError == ""

	parts := []string{
		titleStyle.Render(title),
		"",
		tabs,
		scopeDesc,
		"",
	}

	// Show config error prominently if present
	if m.configError != "" {
		errorStyle := lipgloss.NewStyle().Foreground(ColorRed)
		parts = append(parts, errorStyle.Render("⚠ "+m.configError))
		parts = append(parts, "")
	}

	// Show empty state help or columns
	headParts := len(parts)
	body := columns
	bodyFocus := -1
	if showEmptyHelp {
		body = m.renderEmptyStateHelp()
	} else {
		// The selected row of the focused column (row 0 is its header).
		bodyFocus = attachedIdx + 1
		if m.column == MCPColumnAvailable {
			bodyFocus = availableIdx + 1
		}
	}
	parts = append(parts, body)

	if errText != "" {
		parts = append(parts, "", errText)
	}
	if orphanLegend != "" {
		parts = append(parts, orphanLegend)
	}
	parts = append(parts, transportLegend)
	parts = append(parts, "", hint)

	dialogContent := lipgloss.JoinVertical(lipgloss.Left, parts...)

	// Split the joined rows into head / body / foot so a long MCP list
	// scrolls inside the box on a short terminal, following the cursor.
	rows := strings.Split(dialogContent, "\n")
	headRows := lipgloss.Height(lipgloss.JoinVertical(lipgloss.Left, parts[:headParts]...))
	bodyRows := lipgloss.Height(body)
	sections := dialogSections{
		head:  []string{strings.Join(rows[:headRows], "\n")},
		body:  rows[headRows : headRows+bodyRows],
		focus: bodyFocus,
		foot:  []string{strings.Join(rows[headRows+bodyRows:], "\n")},
	}
	dialog := renderFittedDialog(DialogBoxStyle.Width(dialogWidth), m.height, sections)

	// Center the dialog
	return lipgloss.Place(
		m.width,
		m.height,
		lipgloss.Center,
		lipgloss.Center,
		dialog,
	)
}

// renderEmptyStateHelp returns a helpful message when no MCPs are configured
func (m *MCPDialog) renderEmptyStateHelp() string {
	helpStyle := lipgloss.NewStyle().Foreground(ColorTextDim)
	highlightStyle := lipgloss.NewStyle().Foreground(ColorYellow)
	pathStyle := lipgloss.NewStyle().Foreground(ColorCyan)

	lines := []string{
		"",
		highlightStyle.Render("No MCPs configured"),
		"",
		helpStyle.Render("To add MCPs, edit:"),
		pathStyle.Render("  " + userConfigPathForDisplay()),
		"",
		helpStyle.Render("Example:"),
		helpStyle.Render("  [mcps.example]"),
		helpStyle.Render("  command = \"npx\""),
		helpStyle.Render("  args = [\"-y\", \"@example/mcp\"]"),
		"",
		helpStyle.Render(m.reopenHint()),
	}
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

// MCP Manager widths up to 80 columns: the box's .Width() and each of the
// two columns. On a wider terminal the box grows (scaledDialogWidth) and the
// columns share the extra cells, so long MCP names are not cut at 24 cells.
const (
	mcpDialogBaseWidth = 64
	mcpColumnBaseWidth = 28
)

// dialogWidth is the box's .Width() for the current terminal.
func (m *MCPDialog) dialogWidth() int {
	return fitDialogWidth(scaledDialogWidth(mcpDialogBaseWidth, dialogMaxWidth, m.width), 50, m.width)
}

// columnWidth is the width of one list column: the base width plus half of
// what the box gained past its base width.
func (m *MCPDialog) columnWidth() int {
	return mcpColumnBaseWidth + max(0, m.dialogWidth()-mcpDialogBaseWidth)/2
}

// renderColumn renders a single column (Attached or Available)
func (m *MCPDialog) renderColumn(title string, items []MCPItem, selectedIdx int, focused bool) string {
	// Header
	headerStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)
	if focused {
		headerStyle = headerStyle.Foreground(ColorAccent)
	}
	header := headerStyle.Render("- " + title + " ")

	// Pad header to column width
	colWidth := m.columnWidth()
	headerLen := len("- " + title + " ")
	headerPad := colWidth - headerLen
	if headerPad > 0 {
		header += headerStyle.Render(repeatStr("-", headerPad))
	}

	// Items
	var lines []string
	lines = append(lines, header)

	if len(items) == 0 {
		emptyStyle := lipgloss.NewStyle().Foreground(ColorTextDim).Italic(true)
		lines = append(lines, emptyStyle.Render("  (empty)"))
	} else {
		for i, item := range items {
			// Build transport/status prefix
			prefix := "[S]" // Default: stdio
			switch item.Transport {
			case "http":
				prefix = "[H]"
				// Add server status indicator for HTTP MCPs
				switch item.HTTPStatus {
				case "running":
					prefix += "●" // Green dot for running
				case "external":
					prefix += "○" // Hollow dot for external
				case "stopped":
					prefix += "✗" // X for stopped
				default:
					prefix += " "
				}
			case "sse":
				prefix = "[E]"
			default:
				// stdio - add pool indicator
				if item.IsPooled {
					prefix += "●" // Green dot for pooled
				} else {
					prefix += " "
				}
			}

			name := prefix + " " + item.Name

			// Add orphan indicator for MCPs not in config.toml
			if item.IsOrphan {
				name = name + " ⚠"
			}
			name = truncateDisplay(name, colWidth-4, "...")

			var line string
			if i == selectedIdx && focused {
				line = lipgloss.NewStyle().
					Background(ColorAccent).
					Foreground(ColorBg).
					Bold(true).
					Width(colWidth).
					Render(" > " + name)
			} else if item.IsOrphan {
				// Orphan MCPs shown in yellow/warning color
				line = lipgloss.NewStyle().
					Foreground(ColorYellow).
					Width(colWidth).
					Render("   " + name)
			} else if item.Transport == "http" || item.Transport == "sse" {
				// HTTP/SSE MCPs get a subtle highlight
				line = lipgloss.NewStyle().
					Foreground(ColorPurple).
					Width(colWidth).
					Render("   " + name)
			} else {
				line = lipgloss.NewStyle().
					Foreground(ColorText).
					Width(colWidth).
					Render("   " + name)
			}
			lines = append(lines, line)
		}
	}

	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

// repeatStr repeats a string n times
func repeatStr(s string, n int) string {
	result := ""
	for i := 0; i < n; i++ {
		result += s
	}
	return result
}

// reopenHint tells the user how to come back after editing the config. It
// names the MCP Manager's actual key (default m; M is Move to group) and
// follows a [hotkeys] override.
func (m *MCPDialog) reopenHint() string {
	key := actionHotkey(resolveHotkeys(session.GetHotkeyOverrides()), hotkeyMCPManager)
	if key == "" {
		return "Then reopen the MCP Manager to see them here."
	}
	return "Then press " + key + " again to see them here."
}

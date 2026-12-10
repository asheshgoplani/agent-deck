package session

import "sync"

// passConfig is the user config and tool registry one StatusUpdatePass
// resolved. Every LoadUserConfig call resolves the config path and stats
// config.toml (two or three stats), and the tool-family checks below
// (IsClaudeCompatible, IsCodexCompatible, HookStatusTool) each make one such
// call for a tool that is not the built-in name. A status pass asked them
// several times for each session, so with hundreds of sessions the stats
// were about a fifth of the pass's own CPU. The pass now reads the config
// once, on first use, and answers the rest from that read.
//
// An edit to config.toml still takes effect on the next pass: the next pass
// is a new StatusUpdatePass and reads the file again. Only a pass that is
// already running keeps the config it started with.
type passConfig struct {
	once sync.Once
	cfg  *UserConfig
	reg  *Registry
}

func (p *StatusUpdatePass) resolveConfig() {
	p.config.once.Do(func() {
		cfg, _ := LoadUserConfig()
		p.config.cfg = cfg
		p.config.reg = registryFor(cfg)
	})
}

// UserConfig returns the user config this pass read on first use. A nil pass
// reads it now, as LoadUserConfig does.
func (p *StatusUpdatePass) UserConfig() *UserConfig {
	if p == nil {
		cfg, _ := LoadUserConfig()
		return cfg
	}
	p.resolveConfig()
	return p.config.cfg
}

// toolDef is GetToolDef answered from this pass's config.
func (p *StatusUpdatePass) toolDef(name string) *ToolDef {
	if p == nil {
		return GetToolDef(name)
	}
	p.resolveConfig()
	return p.config.reg.GetCustom(name)
}

// IsClaudeCompatible is the package IsClaudeCompatible answered from this
// pass's config. A nil pass falls back to the package function.
func (p *StatusUpdatePass) IsClaudeCompatible(tool string) bool {
	return claudeCompatible(tool, p.toolDef)
}

// IsCodexCompatible is the package IsCodexCompatible answered from this
// pass's config. A nil pass falls back to the package function.
func (p *StatusUpdatePass) IsCodexCompatible(tool string) bool {
	return codexCompatible(tool, p.toolDef)
}

// IsAntigravityCompatible is the package IsAntigravityCompatible answered from
// this pass's config. A nil pass falls back to the package function.
func (p *StatusUpdatePass) IsAntigravityCompatible(tool string) bool {
	return antigravityCompatible(tool, p.toolDef)
}

// HookStatusTool is the package HookStatusTool answered from this pass's
// config. A nil pass falls back to the package function.
func (p *StatusUpdatePass) HookStatusTool(tool string) bool {
	return hookStatusTool(tool, p.toolDef)
}

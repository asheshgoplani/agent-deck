package session

// ToggleYoloThreadSafe flips the YOLO launch option of a Gemini, Codex,
// Hermes or Kimi session (the TUI's `y` key) as one read-modify-write
// under mu, so it never overlaps the render-snapshot copy of
// ToolOptionsJSON (DisplayFieldsThreadSafe) or a web option edit
// (#3639). tool is the caller's locked read of the session's tool; a
// session with no stored choice starts from cfg's default (nil: off,
// Kimi: always-ask). It reports whether tool has the toggle.
func (i *Instance) ToggleYoloThreadSafe(tool string, cfg *UserConfig) bool {
	switch tool {
	case "gemini", "codex", "hermes", "kimi":
	default:
		return false
	}
	i.withWriteLock(func() { toggleYoloLocked(i, tool, cfg) })
	return true
}

// toggleYoloLocked is ToggleYoloThreadSafe; the caller holds mu.
func toggleYoloLocked(i *Instance, tool string, cfg *UserConfig) {
	switch tool {
	case "gemini":
		current := false
		if i.GeminiYoloMode != nil {
			current = *i.GeminiYoloMode
		} else if cfg != nil {
			current = cfg.Gemini.YoloMode
		}
		next := !current
		i.GeminiYoloMode = &next

	case "codex":
		current := false
		opts := i.GetCodexOptions()
		if opts != nil && opts.YoloMode != nil {
			current = *opts.YoloMode
		} else if cfg != nil {
			current = cfg.Codex.YoloMode
		}
		next := !current
		if opts == nil {
			opts = &CodexOptions{}
		}
		opts.YoloMode = &next
		_ = i.SetCodexOptions(opts)

	case "hermes":
		current := false
		opts := i.GetHermesOptions()
		if opts != nil && opts.YoloMode != nil {
			current = *opts.YoloMode
		} else if cfg != nil {
			current = cfg.Hermes.YoloMode
		}
		next := !current
		if opts == nil {
			opts = &HermesOptions{}
		}
		opts.YoloMode = &next
		_ = i.SetHermesOptions(opts)

	case "kimi":
		mode := KimiPermissionAlwaysAsk
		opts := i.GetKimiOptions()
		if opts != nil && opts.PermissionMode != "" {
			mode = opts.PermissionMode
		} else if cfg != nil {
			mode = NormalizeKimiPermissionMode(cfg.Kimi.PermissionMode)
		}
		if opts == nil {
			opts = &KimiOptions{}
		}
		switch mode {
		case KimiPermissionAlwaysAsk:
			opts.PermissionMode = KimiPermissionAskWhenNeeded
		default:
			// ask-when-needed or never-ask: "y" turns yolo off.
			opts.PermissionMode = KimiPermissionAlwaysAsk
		}
		_ = i.SetKimiOptions(opts)
	}
}

package tmuxutf8

// Moved from internal/tmuxutf8/tmuxutf8.go.
//
// HasFlag reports whether argv carries Flag in its GLOBAL flag position, i.e.
// as the leading token. It deliberately does not scan the whole slice: `-u` is
// also a per-subcommand option with an unrelated meaning ("unset") on
// set-option and set-environment, and matching those would report UTF-8 safety
// that is not there.
func HasFlag(args []string) bool {
	return len(args) > 0 && args[0] == Flag
}

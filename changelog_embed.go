// Package agentdeck carries files from the module root into the binary.
package agentdeck

import _ "embed"

// Changelog is CHANGELOG.md as of this build. The web "What's new" route and
// the TUI's What's new dialog read it, so release notes show offline and
// always match the running binary.
//
//go:embed CHANGELOG.md
var Changelog string

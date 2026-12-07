// Package unitenv renders the environment a generated systemd unit or
// launchd plist hands the program it runs. Every generator of a background
// service (the update timer, the notify daemon, the conductor bridge and
// heartbeat, the standing-orders tick) uses it to carry this run's
// XDG_CONFIG_HOME, so the service reads the same config.toml as the run
// that wrote it: a config.toml that turns automatic updates off must not
// be lost because launchd or the systemd user manager starts the service
// without the variable.
package unitenv

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// ConfigHomeEnv is the variable every generated service carries.
const ConfigHomeEnv = "XDG_CONFIG_HOME"

// Normalize is the XDG_CONFIG_HOME value a service carries: the trimmed
// value when absolute, "" otherwise (the rule agentpaths applies, so the
// service resolves the same config dir as this run). A value whose raw
// form no unit can carry (see Check) is returned untrimmed, so Check
// refuses it instead of the trim turning it into another, acceptable
// value.
func Normalize(v string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return ""
	}
	if Check(ConfigHomeEnv, v, "a service") != nil {
		return v
	}
	return trimmed
}

// ConfigHome is this run's XDG_CONFIG_HOME as a service carries it, ""
// when it has none (or one agentpaths ignores).
func ConfigHome() string {
	return Normalize(os.Getenv(ConfigHomeEnv))
}

// Check refuses a value no unit file can carry as one value: a control
// character (a newline above all) would end the systemd line, bytes that
// are not UTF-8 would be written as another path, and a Unicode
// noncharacter (U+FDD0..U+FDEF, U+xFFFE, U+xFFFF) is written by a plist
// as U+FFFD (another directory) and refused by systemd. what names the
// service in the error ("the update timer").
func Check(name, value, what string) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s is not valid UTF-8; %s cannot carry it (set a plain path or unset it)", name, what)
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s contains a control character; %s cannot carry it (set a plain path or unset it)", name, what)
		}
		if isNoncharacter(r) {
			return fmt.Errorf("%s contains a Unicode noncharacter; %s cannot carry it (set a plain path or unset it)", name, what)
		}
	}
	return nil
}

// isNoncharacter reports a Unicode noncharacter: U+FDD0..U+FDEF and the
// last two code points of every plane.
func isNoncharacter(r rune) bool {
	return (r >= 0xFDD0 && r <= 0xFDEF) || r&0xFFFE == 0xFFFE
}

// SystemdLine is a service's Environment= line (with its newline) setting
// name to value. The whole assignment is one double-quoted word: backslash
// and quote are escaped, % is doubled so no specifier expands, and any
// control character is a C escape, so the value can never end the line or
// add a setting. Callers Check the value first.
func SystemdLine(name, value string) string {
	var sb strings.Builder
	for _, r := range name + "=" + value {
		switch {
		case r == '\\':
			sb.WriteString(`\\`)
		case r == '"':
			sb.WriteString(`\"`)
		case r == '%':
			sb.WriteString("%%")
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&sb, `\x%02x`, r)
		default:
			sb.WriteRune(r)
		}
	}
	return `Environment="` + sb.String() + "\"\n"
}

// LaunchdEntry is a plist EnvironmentVariables entry (a <key> and a
// <string> line, each after a newline and the usual eight-space indent)
// setting name to value, XML-escaped. Callers Check the value first.
func LaunchdEntry(name, value string) string {
	return "\n        <key>" + xmlText(name) + "</key>\n        <string>" + xmlText(value) + "</string>"
}

// XMLText escapes s for a plist <string>.
func XMLText(s string) string { return xmlText(s) }

func xmlText(s string) string {
	var sb strings.Builder
	_ = xml.EscapeText(&sb, []byte(s))
	return sb.String()
}

// SystemdConfigHomeLine is the Environment= line carrying configHome, ""
// when it is "".
func SystemdConfigHomeLine(configHome string) string {
	if configHome == "" {
		return ""
	}
	return SystemdLine(ConfigHomeEnv, configHome)
}

// LaunchdConfigHomeEntry is the EnvironmentVariables entry carrying
// configHome, "" when it is "".
func LaunchdConfigHomeEntry(configHome string) string {
	if configHome == "" {
		return ""
	}
	return LaunchdEntry(ConfigHomeEnv, configHome)
}

// CarriedConfigHome is this run's XDG_CONFIG_HOME for a generated service
// (see ConfigHome), refused when no unit can carry it (see Check).
func CarriedConfigHome(what string) (string, error) {
	v := ConfigHome()
	if err := Check(ConfigHomeEnv, v, what); err != nil {
		return "", err
	}
	return v, nil
}

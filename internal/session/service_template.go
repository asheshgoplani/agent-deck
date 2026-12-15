package session

import (
	"fmt"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/unitenv"
)

// serviceFieldKind is the syntax a value lands in inside a generated
// systemd unit or launchd plist, and so how it is encoded.
type serviceFieldKind int

const (
	// plistText is the text of a plist <string> (or <integer>): XML-escaped.
	plistText serviceFieldKind = iota
	// systemdQuoted is inside a double-quoted Environment= word: backslash
	// and quote are escaped and '%' is doubled, so no specifier expands.
	systemdQuoted
	// systemdExecArg is inside a double-quoted ExecStart= argument: as
	// systemdQuoted, and '$' is doubled, so no variable expands.
	systemdExecArg
	// systemdExecPath is the double-quoted program path, the first word of
	// ExecStart=: as systemdQuoted. '$' is left single, because systemd
	// substitutes variables (and unescapes "$$") in the arguments only, so a
	// doubled '$' there would name another file (systemd.service(5)).
	systemdExecPath
	// systemdPathValue is an unquoted path setting (WorkingDirectory=,
	// StandardOutput=append:), which a template may also put inside a
	// double-quoted Environment= word (HOME): '%' is doubled, and a
	// backslash or double quote, which the two syntaxes read differently,
	// is refused.
	systemdPathValue
	// serviceRaw is already encoded for the destination (a whole
	// Environment= line built by unitenv.SystemdLine).
	serviceRaw
)

// serviceField is one template placeholder and the raw value it stands for.
type serviceField struct {
	placeholder string
	value       string
	kind        serviceFieldKind
}

// renderServiceTemplate fills tmpl's placeholders, each value encoded for
// the syntax it lands in, in a single pass, so no substituted value is
// scanned for another placeholder. A value holding a control character (a
// newline above all) is refused: no encoding keeps it one value on one
// line. what names the service in the error ("the notify daemon").
//
// A value of ordinary characters is written unchanged, so the units and
// plists of ordinary paths are byte for byte what they were.
func renderServiceTemplate(tmpl, what string, fields ...serviceField) (string, error) {
	pairs := make([]string, 0, 2*len(fields))
	for _, f := range fields {
		enc, err := encodeServiceField(f, what)
		if err != nil {
			return "", err
		}
		pairs = append(pairs, f.placeholder, enc)
	}
	return strings.NewReplacer(pairs...).Replace(tmpl), nil
}

func encodeServiceField(f serviceField, what string) (string, error) {
	if f.kind == serviceRaw {
		return f.value, nil
	}
	for _, r := range f.value {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("path %s contains a control character; %s cannot carry it", agentpaths.DisplayPath(f.value), what)
		}
	}
	switch f.kind {
	case plistText:
		return unitenv.XMLText(f.value), nil
	case systemdPathValue:
		if strings.ContainsAny(f.value, `\"`) {
			return "", fmt.Errorf("path %s contains a backslash or double quote; %s cannot carry it", agentpaths.DisplayPath(f.value), what)
		}
		return strings.ReplaceAll(f.value, "%", "%%"), nil
	}
	var sb strings.Builder
	for _, r := range f.value {
		switch {
		case r == '\\':
			sb.WriteString(`\\`)
		case r == '"':
			sb.WriteString(`\"`)
		case r == '%':
			sb.WriteString("%%")
		case r == '$' && f.kind == systemdExecArg:
			sb.WriteString("$$")
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String(), nil
}

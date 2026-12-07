package main

import (
	"context"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The security guide names real flags, config keys and files. These tests keep
// it honest: every relative link resolves, every TOML example decodes into the
// real config with no unknown keys, every `[section] key` it names exists,
// every `agent-deck web` line parses with the real flag set, and every flag on
// any other `agent-deck` line is printed by that command's own --help.

const securityGuideRel = "docs/guide/security.md"

func securityGuideRepoFile(t *testing.T, rel string) string {
	t.Helper()
	return readAcceptanceFixture(t, "..", "..", filepath.FromSlash(rel))
}

type mdCodeBlock struct {
	lang string
	body string
}

// splitMarkdown returns the fenced code blocks and the prose with those blocks
// blanked out, so link and inline-code scans never read inside a fence.
func splitMarkdown(md string) (blocks []mdCodeBlock, prose string) {
	var out strings.Builder
	var cur *mdCodeBlock
	var body strings.Builder
	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if cur == nil {
				cur = &mdCodeBlock{lang: strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))}
				body.Reset()
			} else {
				cur.body = body.String()
				blocks = append(blocks, *cur)
				cur = nil
			}
			out.WriteString("\n")
			continue
		}
		if cur != nil {
			body.WriteString(line + "\n")
			out.WriteString("\n")
			continue
		}
		out.WriteString(line + "\n")
	}
	return blocks, out.String()
}

var (
	mdLinkRe       = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	mdInlineCodeRe = regexp.MustCompile("`([^`\n]+)`")
	mdHeadingRe    = regexp.MustCompile(`(?m)^#{1,6}\s+(.+?)\s*$`)
	mdSlugDropRe   = regexp.MustCompile(`[^a-z0-9 _-]`)
	// `[section] key` or `[section] key = value`, as the guide names settings.
	mdConfigKeyRe = regexp.MustCompile(`^\[([a-z0-9_.<>-]+)\] ([a-z0-9_]+)(?: = (.+))?$`)
)

func githubHeadingSlugs(md string) map[string]bool {
	_, prose := splitMarkdown(md)
	slugs := map[string]bool{}
	for _, m := range mdHeadingRe.FindAllStringSubmatch(prose, -1) {
		h := strings.ToLower(strings.ReplaceAll(m[1], "`", ""))
		h = mdSlugDropRe.ReplaceAllString(h, "")
		slugs[strings.ReplaceAll(h, " ", "-")] = true
	}
	return slugs
}

func TestSecurityGuide_OpensWithResearchPreviewNotice(t *testing.T) {
	t.Parallel()
	md := securityGuideRepoFile(t, securityGuideRel)
	lines := strings.Split(md, "\n")
	if len(lines) == 0 || lines[0] != "# Securing your agent-deck setup" {
		t.Fatalf("first line must be the title %q, got %q", "# Securing your agent-deck setup", lines[0])
	}
	var para []string
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		para = append(para, l)
	}
	first := strings.ToLower(strings.Join(para, " "))
	for _, want := range []string{"research preview", "as is", "license", "responsible", "your own environment", "this guide"} {
		if !strings.Contains(first, want) {
			t.Errorf("opening paragraph must say %q; got:\n%s", want, first)
		}
	}
}

func TestSecurityGuide_RelativeLinksResolve(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{securityGuideRel, "SECURITY.md", "docs/guide/README.md"} {
		md := securityGuideRepoFile(t, rel)
		_, prose := splitMarkdown(md)
		links := mdLinkRe.FindAllStringSubmatch(prose, -1)
		if rel == securityGuideRel && len(links) < 5 {
			t.Fatalf("%s: expected the guide to link its references, found %d links", rel, len(links))
		}
		for _, m := range links {
			target := m[1]
			if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			file, anchor, _ := strings.Cut(target, "#")
			resolved := rel
			if file != "" {
				resolved = path.Clean(path.Join(path.Dir(rel), file))
				if strings.HasPrefix(resolved, "../") {
					t.Errorf("%s: link %q leaves the repository", rel, target)
					continue
				}
				if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(resolved))); err != nil {
					t.Errorf("%s: link %q points at a missing path %s", rel, target, resolved)
					continue
				}
			}
			if anchor != "" && strings.HasSuffix(resolved, ".md") {
				if !githubHeadingSlugs(securityGuideRepoFile(t, resolved))[anchor] {
					t.Errorf("%s: link %q names an anchor #%s that %s does not have", rel, target, anchor, resolved)
				}
			}
		}
	}
	if !strings.Contains(securityGuideRepoFile(t, "SECURITY.md"), "](docs/guide/security.md)") {
		t.Error("SECURITY.md must link the user guide docs/guide/security.md")
	}
}

func TestSecurityGuide_TOMLExamplesDecodeIntoRealConfig(t *testing.T) {
	t.Parallel()
	blocks, _ := splitMarkdown(securityGuideRepoFile(t, securityGuideRel))
	n := 0
	for _, b := range blocks {
		if b.lang != "toml" {
			continue
		}
		n++
		var cfg session.UserConfig
		md, err := toml.Decode(b.body, &cfg)
		if err != nil {
			t.Errorf("toml example does not decode into config.toml: %v\n%s", err, b.body)
			continue
		}
		if undecoded := md.Undecoded(); len(undecoded) > 0 {
			t.Errorf("toml example names keys config.toml does not have: %v\n%s", undecoded, b.body)
		}
	}
	if n < 4 {
		t.Fatalf("expected at least 4 toml examples in the guide, found %d", n)
	}
}

// tomlPathExists walks the config struct by toml tags. A map consumes one
// path segment (a user-chosen name such as a conductor bridge or MCP name).
func tomlPathExists(typ reflect.Type, segs []string) bool {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if len(segs) == 0 {
		return true
	}
	switch typ.Kind() {
	case reflect.Map:
		return tomlPathExists(typ.Elem(), segs[1:])
	case reflect.Struct:
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
			if name == segs[0] {
				return tomlPathExists(f.Type, segs[1:])
			}
		}
	}
	return false
}

func TestSecurityGuide_ConfigKeysNamedExist(t *testing.T) {
	t.Parallel()
	md := securityGuideRepoFile(t, securityGuideRel)
	blocks, prose := splitMarkdown(md)
	cfgType := reflect.TypeOf(session.UserConfig{})
	n := 0
	for _, m := range mdInlineCodeRe.FindAllStringSubmatch(prose, -1) {
		km := mdConfigKeyRe.FindStringSubmatch(m[1])
		if km == nil {
			continue
		}
		n++
		section := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(km[1], "example")
		segs := append(strings.Split(section, "."), km[2])
		if !tomlPathExists(cfgType, segs) {
			t.Errorf("guide names `%s`, but config.toml has no %s", m[1], strings.Join(segs, "."))
			continue
		}
		if km[3] != "" {
			var cfg session.UserConfig
			doc := "[" + section + "]\n" + km[2] + " = " + km[3] + "\n"
			meta, err := toml.Decode(doc, &cfg)
			if err != nil || len(meta.Undecoded()) > 0 {
				t.Errorf("guide value `%s` is not valid for config.toml: err=%v undecoded=%v", m[1], err, meta.Undecoded())
			}
		}
	}
	if n < 15 {
		t.Fatalf("expected the guide to name at least 15 `[section] key` settings, found %d", n)
	}
	// `agent-deck config get|set <key>` must name a key the config command knows.
	for _, line := range securityGuideCommandLines(blocks, prose) {
		f := strings.Fields(line)
		if len(f) >= 4 && f[1] == "config" && (f[2] == "get" || f[2] == "set") {
			if _, ok := session.LookupConfigKey(f[3]); !ok {
				t.Errorf("guide runs %q, but %q is not an agent-deck config key", line, f[3])
			}
		}
	}
}

// securityGuideCommandLines returns every `agent-deck ...` command the guide
// shows: lines in shell blocks and inline code spans that start with it.
func securityGuideCommandLines(blocks []mdCodeBlock, prose string) []string {
	var lines []string
	for _, b := range blocks {
		if b.lang != "bash" && b.lang != "sh" {
			continue
		}
		for _, l := range strings.Split(b.body, "\n") {
			l, _, _ = strings.Cut(l, " #")
			if l = strings.TrimSpace(l); strings.HasPrefix(l, "agent-deck ") {
				lines = append(lines, l)
			}
		}
	}
	for _, m := range mdInlineCodeRe.FindAllStringSubmatch(prose, -1) {
		if strings.HasPrefix(m[1], "agent-deck ") {
			lines = append(lines, m[1])
		}
	}
	return lines
}

func TestSecurityGuide_WebCommandsParse(t *testing.T) {
	t.Parallel()
	blocks, prose := splitMarkdown(securityGuideRepoFile(t, securityGuideRel))
	n := 0
	for _, line := range securityGuideCommandLines(blocks, prose) {
		f := strings.Fields(line)
		if len(f) < 2 || f[1] != "web" {
			continue
		}
		n++
		if _, err := parseWebCommandOptions(f[2:]); err != nil {
			t.Errorf("guide shows %q, which agent-deck web rejects: %v", line, err)
		}
	}
	if n < 3 {
		t.Fatalf("expected at least 3 agent-deck web examples, found %d", n)
	}
	// A bare flag in prose is a web flag; it must exist on the web command.
	for _, m := range mdInlineCodeRe.FindAllStringSubmatch(prose, -1) {
		if !regexp.MustCompile(`^--[a-z][a-z-]*$`).MatchString(m[1]) {
			continue
		}
		args := []string{m[1]}
		if m[1] != "--read-only" && m[1] != "--insecure-bind" && m[1] != "--no-tui" && m[1] != "--push" && m[1] != "--phone-view" {
			args = append(args, "x")
		}
		// A value error is fine (the test passes a dummy value); it names the
		// flag. Any other error, or an undefined flag, fails.
		if _, err := parseWebCommandOptions(args); err != nil &&
			(strings.Contains(err.Error(), "flag provided but not defined") || !strings.Contains(err.Error(), "-"+strings.TrimLeft(m[1], "-"))) {
			t.Errorf("guide names %s, which agent-deck web does not accept: %v", m[1], err)
		}
	}
}

func TestSecurityGuide_CLIFlagsExist(t *testing.T) {
	t.Parallel()
	bin := channelsCLIBinary(t)
	blocks, prose := splitMarkdown(securityGuideRepoFile(t, securityGuideRel))
	helpCache := map[string]string{}
	help := func(words ...string) string {
		key := strings.Join(words, " ")
		if out, ok := helpCache[key]; ok {
			return out
		}
		home := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append(words, "--help")...)
		cmd.Env = append(os.Environ(),
			"AGENTDECK_TELEMETRY=0",
			"AGENTDECK_SKIP_UPDATE_CHECK=1",
			"HOME="+home,
			"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
			"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
			"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
			"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		)
		out, _ := cmd.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("agent-deck %s --help did not return:\n%s", key, out)
		}
		helpCache[key] = string(out)
		return string(out)
	}
	n := 0
	for _, line := range securityGuideCommandLines(blocks, prose) {
		f := strings.Fields(line)[1:]
		// The global profile flag goes before the subcommand
		// ("agent-deck -p <name> hooks uninstall"); the top-level help must
		// list it, and the rest is checked as usual.
		if len(f) > 2 && (f[0] == "-p" || f[0] == "--profile") {
			n++
			if !regexp.MustCompile(`(?m)^\s*-p\b.*--profile\b`).MatchString(help()) {
				t.Errorf("guide line %q uses -p, which agent-deck --help does not list", line)
			}
			f = f[2:]
		}
		var words, flags []string
		for _, w := range f {
			if strings.HasPrefix(w, "--") {
				name, _, _ := strings.Cut(strings.TrimPrefix(w, "--"), "=")
				flags = append(flags, name)
			} else if len(flags) == 0 && len(words) < 2 {
				words = append(words, w)
			}
		}
		if len(words) == 0 {
			t.Errorf("guide line %q names no subcommand", line)
			continue
		}
		// The command must exist: its own --help names it, and an unknown
		// command (which prints a top-level error) never does.
		top := help(words[0])
		if strings.Contains(top, "not a recognized command") || !strings.Contains(top, "agent-deck "+words[0]) {
			t.Errorf("guide line %q: agent-deck has no %q command:\n%s", line, words[0], top)
			continue
		}
		out := top
		if len(words) > 1 && !strings.HasPrefix(words[1], "<") {
			// The subcommand must be listed by its parent or name itself in
			// its own usage ("agent-deck remote drain", "Usage of config get").
			sub := help(words[0], words[1])
			listed := regexp.MustCompile(`(^|[\s<|/])` + regexp.QuoteMeta(words[1]) + `($|[\s>|/,])`).MatchString(top)
			own := strings.Contains(sub, words[0]+" "+words[1])
			if !listed && !own {
				t.Errorf("guide line %q: agent-deck %s has no %q subcommand", line, words[0], words[1])
				continue
			}
			out += sub
		}
		for _, fl := range flags {
			n++
			if !regexp.MustCompile(`(?m)^\s*--?` + regexp.QuoteMeta(fl) + `\b`).MatchString(out) {
				t.Errorf("guide line %q uses --%s, which agent-deck %s --help does not list", line, fl, strings.Join(words, " "))
			}
		}
	}
	if n < 10 {
		t.Fatalf("expected the guide to use at least 10 command flags, found %d", n)
	}
}

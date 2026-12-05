package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

// configKey is one config.toml key reachable from session.UserConfig.
type configKey struct {
	Key  string // dotted path, "<name>" for map keys, e.g. "tools.<name>.command"
	Type string // Go type as written
	Doc  string // first sentence-ish of the field's doc comment
}

const modulePath = "github.com/asheshgoplani/agent-deck"

// goPackage holds the parsed struct types and import map of one directory.
type goPackage struct {
	dir     string
	structs map[string]*ast.StructType
	imports map[string]string // file-independent alias -> import path (module-local only)
}

type configWalker struct {
	root string
	pkgs map[string]*goPackage
	keys []configKey
	seen map[string]bool // struct "dir.Type" on the current path, to stop recursion
}

func loadPackage(root, rel string) (*goPackage, error) {
	dir := filepath.Join(root, rel)
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading package dir %s: %w", rel, err)
	}
	p := &goPackage{dir: rel, structs: map[string]*ast.StructType{}, imports: map[string]string{}}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", n, err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(path, modulePath+"/") {
				continue
			}
			alias := filepath.Base(path)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			p.imports[alias] = strings.TrimPrefix(path, modulePath+"/")
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, s := range gd.Specs {
				ts := s.(*ast.TypeSpec)
				if st, ok := ts.Type.(*ast.StructType); ok {
					p.structs[ts.Name.Name] = st
				}
			}
		}
	}
	return p, nil
}

func (w *configWalker) pkg(rel string) (*goPackage, error) {
	if p, ok := w.pkgs[rel]; ok {
		return p, nil
	}
	p, err := loadPackage(w.root, rel)
	if err != nil {
		return nil, err
	}
	w.pkgs[rel] = p
	return p, nil
}

// collectConfigKeys walks UserConfig in internal/session.
func collectConfigKeys(root string) ([]configKey, error) {
	w := &configWalker{root: root, pkgs: map[string]*goPackage{}, seen: map[string]bool{}}
	p, err := w.pkg("internal/session")
	if err != nil {
		return nil, err
	}
	st, ok := p.structs["UserConfig"]
	if !ok {
		return nil, fmt.Errorf("type UserConfig not found in internal/session")
	}
	if err := w.walkStruct(p, "UserConfig", st, ""); err != nil {
		return nil, err
	}
	sort.SliceStable(w.keys, func(i, j int) bool { return w.keys[i].Key < w.keys[j].Key })
	return w.keys, nil
}

func (w *configWalker) walkStruct(p *goPackage, name string, st *ast.StructType, prefix string) error {
	id := p.dir + "." + name
	if w.seen[id] {
		return nil
	}
	w.seen[id] = true
	defer delete(w.seen, id)
	for _, f := range st.Fields.List {
		tag := ""
		if f.Tag != nil {
			tag = reflect.StructTag(strings.Trim(f.Tag.Value, "`")).Get("toml")
		}
		key := strings.Split(tag, ",")[0]
		if key == "-" {
			continue
		}
		if len(f.Names) == 0 {
			// Embedded struct without a key: its fields sit at this level.
			if key == "" {
				if err := w.walkType(p, f.Type, prefix, true); err != nil {
					return err
				}
				continue
			}
		}
		if key == "" {
			continue // untagged fields are not config keys
		}
		full := key
		if prefix != "" {
			full = prefix + "." + key
		}
		w.keys = append(w.keys, configKey{Key: full, Type: exprString(f.Type), Doc: docOf(f)})
		if err := w.walkType(p, f.Type, full, false); err != nil {
			return err
		}
	}
	return nil
}

// walkType descends into struct-valued types: T, *T, map[K]T, []T, pkg.T.
func (w *configWalker) walkType(p *goPackage, e ast.Expr, prefix string, inline bool) error {
	switch t := e.(type) {
	case *ast.StarExpr:
		return w.walkType(p, t.X, prefix, inline)
	case *ast.MapType:
		return w.walkType(p, t.Value, prefix+".<name>", false)
	case *ast.ArrayType:
		return w.walkType(p, t.Elt, prefix+"[]", false)
	case *ast.Ident:
		if st, ok := p.structs[t.Name]; ok {
			return w.walkStruct(p, t.Name, st, prefix)
		}
	case *ast.SelectorExpr:
		x, ok := t.X.(*ast.Ident)
		if !ok {
			return nil
		}
		rel, ok := p.imports[x.Name]
		if !ok {
			return nil // a type from outside the module (time.Duration...)
		}
		op, err := w.pkg(rel)
		if err != nil {
			return err
		}
		if st, ok := op.structs[t.Sel.Name]; ok {
			return w.walkStruct(op, t.Sel.Name, st, prefix)
		}
	case *ast.StructType:
		return w.walkStruct(p, fmt.Sprintf("anon@%d", t.Pos()), t, prefix)
	}
	return nil
}

func exprString(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + exprString(t.X)
	case *ast.SelectorExpr:
		return exprString(t.X) + "." + t.Sel.Name
	case *ast.ArrayType:
		return "[]" + exprString(t.Elt)
	case *ast.MapType:
		return "map[" + exprString(t.Key) + "]" + exprString(t.Value)
	case *ast.InterfaceType:
		return "any"
	case *ast.StructType:
		return "struct"
	}
	return "?"
}

// docOf returns the field's doc comment joined into one line, without the
// leading Go field name ("Theme sets the..." -> "Sets the...").
func docOf(f *ast.Field) string {
	cg := f.Doc
	if cg == nil {
		cg = f.Comment
	}
	if cg == nil {
		return ""
	}
	text := strings.Join(strings.Fields(cg.Text()), " ")
	if len(f.Names) > 0 {
		text = strings.TrimPrefix(text, f.Names[0].Name+" ")
	}
	const max = 300
	if r := []rune(text); len(r) > max {
		text = string(r[:max]) + "…"
	}
	return text
}

// renderConfigKeys renders the generated config key index.
func renderConfigKeys(keys []configKey) string {
	var b strings.Builder
	b.WriteString(generatedHeader("Config key index", "the `UserConfig` struct in internal/session"))
	b.WriteString("Every key `config.toml` accepts, read from the Go struct it is decoded into.\n")
	b.WriteString("`<name>` is a table name you choose; `[]` is an array of tables.\n")
	b.WriteString("What each key does, defaults and examples: the [config reference](../../skills/agent-deck/references/config-reference.md).\n\n")
	b.WriteString("| Key | Type | Description |\n|-----|------|-------------|\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "| `%s` | `%s` | %s |\n", k.Key, k.Type, mdCell(k.Doc))
	}
	return b.String()
}

func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "<", "&lt;")
	return s
}

// leafName is the last real key of a dotted path ("tools.<name>.command" -> "command").
func leafName(key string) string {
	parts := strings.Split(key, ".")
	for i := len(parts) - 1; i >= 0; i-- {
		p := strings.TrimSuffix(parts[i], "[]")
		if p != "<name>" && p != "" {
			return p
		}
	}
	return key
}

// undocumentedKeys returns every key the hand-written config reference does
// not document. A key is documented by a table row whose first cell names it
// (`leaf`, `table.leaf` or the full dotted path) or by an uncommented
// "leaf = ..." line under its TOML header in a code block. Prose and
// commented-out lines do not count. When the reference has a section for the
// key's table (a heading with "[claude]" for claude.x, "[tools.*]" for
// tools.<name>.x; the longest match wins), only that section counts.
func undocumentedKeys(keys []configKey, reference string) []string {
	secs := referenceSections(reference)
	isTable := map[string]bool{}
	for _, k := range keys {
		parts := strings.Split(strings.ReplaceAll(k.Key, "[]", ""), ".")
		for i := 1; i < len(parts); i++ {
			isTable[strings.Join(parts[:i], ".")] = true
		}
	}
	documented := func(k configKey) bool {
		// Inside the key's own section its leaf names it; anywhere else the
		// row must name at least "table.leaf" (a bare "command" row belongs
		// to some other table).
		scope, minTail, inSection := reference, 2, false
		if s, ok := sectionFor(secs, k.Key); ok {
			scope, minTail, inSection = s, 1, true
		}
		if tablePath(k.Key) == "" {
			minTail = 1 // a top-level key is its own leaf
		}
		return inTableRow(scope, k.Key, minTail, inSection) || inTomlTable(scope, tablePath(k.Key), leafName(k.Key))
	}
	var missing []string
	for _, k := range keys {
		if documented(k) {
			continue
		}
		if isTable[k.Key] {
			// A table is documented by a section heading or a TOML header of
			// its own ([costs.budgets], [mcps.*], [mcps.exa]), or through a
			// documented key inside it.
			if headingNames(secs, k.Key) || hasTomlHeader(reference, k.Key) || anyChildDocumented(keys, k.Key, documented) {
				continue
			}
		}
		missing = append(missing, k.Key)
	}
	return missing
}

func anyChildDocumented(keys []configKey, table string, documented func(configKey) bool) bool {
	for _, c := range keys {
		if strings.HasPrefix(c.Key, table+".") && documented(c) {
			return true
		}
	}
	return false
}

// headingNames reports a heading that names the table: "[costs.budgets]",
// or "[mcps.*]" for mcps.<name>.
func headingNames(secs []refSection, table string) bool {
	re := regexp.MustCompile(`\[` + strings.ReplaceAll(dottedPattern(table), `[^.]+`, `(?:[^.\]]+|\*)`) + `[\].]`)
	for _, s := range secs {
		if re.MatchString(s.heading) {
			return true
		}
	}
	return false
}

// hasTomlHeader reports a "[table]" header line (any name for <name>) in a
// fenced code block.
func hasTomlHeader(md, table string) bool {
	re := regexp.MustCompile(`^\s*\[\[?(?:[A-Za-z0-9_-]+\.)*` + dottedPattern(table) + `\]\]?\s*(#.*)?$`)
	inFence := false
	for _, l := range strings.Split(md, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inFence = !inFence
			continue
		}
		if inFence && re.MatchString(l) {
			return true
		}
	}
	return false
}

// inTableRow reports a Markdown table row whose first cell holds a code span
// naming the key: any dotted tail of its path at least minTail segments long ("bot_token",
// "discord.bot_token", "conductor.discord.bot_token"), where a "<placeholder>"
// or "*" segment in the cell stands for any one segment ("<tool>.list" names
// models.claude.list).
func inTableRow(md, key string, minTail int, inSection bool) bool {
	parts := strings.Split(strings.ReplaceAll(key, "[]", ""), ".")
	var tails []string
	for i := range parts {
		if len(parts)-i >= minTail {
			tails = append(tails, strings.Join(parts[i:], "."))
		}
	}
	for _, l := range strings.Split(md, "\n") {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "|") {
			continue
		}
		cells := strings.Split(t, "|")
		if len(cells) < 3 {
			continue
		}
		for _, m := range backtickRe.FindAllStringSubmatch(cells[1], -1) {
			re := cellPattern(strings.Trim(strings.TrimSpace(m[1]), "[]"), inSection)
			for _, tail := range tails {
				if re.MatchString(tail) {
					return true
				}
			}
		}
	}
	return false
}

var placeholderSeg = regexp.MustCompile(`^(<[^<>]+>|\*)$`)

// cellPattern turns a key name written in a table cell into a pattern. Inside
// the key's own section (loose) a placeholder stands for any segment
// ("<tool>.list" for models.claude.list); elsewhere it only stands for a
// "<name>" segment of the key, so a "<name>.command" row of [tools.*] does
// not document crush.command.
func cellPattern(name string, loose bool) *regexp.Regexp {
	var pat strings.Builder
	for i, seg := range strings.Split(name, ".") {
		if i > 0 {
			pat.WriteString(`\.`)
		}
		if placeholderSeg.MatchString(seg) {
			if loose {
				pat.WriteString(`[^.]+`)
			} else {
				pat.WriteString(`<name>`)
			}
		} else {
			pat.WriteString(regexp.QuoteMeta(seg))
		}
	}
	return regexp.MustCompile(`^` + pat.String() + `$`)
}

func dottedPattern(key string) string {
	var pat strings.Builder
	for i, seg := range strings.Split(key, ".") {
		if i > 0 {
			pat.WriteString(`\.`)
		}
		seg = strings.TrimSuffix(seg, "[]")
		if seg == "<name>" {
			pat.WriteString(`[^.]+`)
		} else {
			pat.WriteString(regexp.QuoteMeta(seg))
		}
	}
	return pat.String()
}

// tablePath is everything above a key's leaf: "mcps.<name>.command" ->
// "mcps.<name>".
func tablePath(key string) string {
	if i := strings.LastIndex(key, "."); i >= 0 {
		return strings.TrimSuffix(key[:i], "[]")
	}
	return ""
}

// inTomlTable reports, inside a fenced code block, a TOML header naming the
// table path ("[claude]", "[groups.x.claude]", "[mcps.exa]" for mcps.<name>)
// followed, before the next header, blank line or fence, by an uncommented
// "leaf = ..." line. An empty table path is a top-level key: the assignment
// must come before any header in its block.
func inTomlTable(md, table, leaf string) bool {
	header := regexp.MustCompile(`^\s*\[\[?([A-Za-z0-9_.<>*"-]+)\]\]?\s*(#.*)?$`)
	// A table path also matches as the tail of a longer header:
	// [profiles.work.claude] for claude.
	tableRe := regexp.MustCompile(`(^|\.)` + dottedPattern(table) + `$`)
	assign := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(leaf) + `\s*=`)
	inFence, in := false, false
	for _, l := range strings.Split(md, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			inFence = !inFence
			in = inFence && table == ""
			continue
		}
		if !inFence {
			continue
		}
		if m := header.FindStringSubmatch(l); m != nil {
			in = table != "" && tableRe.MatchString(strings.Trim(m[1], `"`))
			continue
		}
		if t == "" {
			in = in && table == "" // a blank line ends a table's block
			continue
		}
		if in && assign.MatchString(l) {
			return true
		}
	}
	return false
}

type refSection struct {
	heading string
	body    string
}

// referenceSections splits Markdown at its headings; each section runs to the
// next heading of the same or a higher level.
func referenceSections(md string) []refSection {
	lines := strings.Split(md, "\n")
	type head struct{ line, level int }
	var heads []head
	inFence := false
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inFence = !inFence
		}
		if inFence || !strings.HasPrefix(l, "#") {
			continue
		}
		lv := len(l) - len(strings.TrimLeft(l, "#"))
		if lv >= 1 && lv <= 6 && strings.HasPrefix(l[lv:], " ") {
			heads = append(heads, head{i, lv})
		}
	}
	var out []refSection
	for i, h := range heads {
		end := len(lines)
		for _, n := range heads[i+1:] {
			if n.level <= h.level {
				end = n.line
				break
			}
		}
		out = append(out, refSection{heading: lines[h.line], body: strings.Join(lines[h.line:end], "\n")})
	}
	return out
}

// sectionFor returns the text of the sections whose heading names the key's
// table, using the longest table prefix any heading names.
func sectionFor(secs []refSection, key string) (string, bool) {
	parts := strings.Split(key, ".")
	for n := len(parts) - 1; n >= 1; n-- {
		table := strings.Join(parts[:n], ".")
		if strings.Contains(table, "[]") {
			continue
		}
		cands := []string{"[" + table + "]"}
		if strings.Contains(table, "<name>") {
			cands = append(cands, "["+strings.ReplaceAll(table, "<name>", "*")+"]")
		}
		var bodies []string
		for _, s := range secs {
			for _, c := range cands {
				if strings.Contains(s.heading, c) {
					bodies = append(bodies, s.body)
					break
				}
			}
		}
		if len(bodies) > 0 {
			return strings.Join(bodies, "\n"), true
		}
	}
	return "", false
}

// checkConfigBaseline splits the gaps into new ones (not in the baseline: a
// failure) and stale baseline entries (documented now, or the key is gone).
func checkConfigBaseline(keys []configKey, reference string, baseline []string) (newGaps, stale []string) {
	gaps := map[string]bool{}
	for _, k := range undocumentedKeys(keys, reference) {
		gaps[k] = true
	}
	inBase := map[string]bool{}
	for _, k := range baseline {
		inBase[k] = true
		if !gaps[k] {
			stale = append(stale, k)
		}
	}
	for _, k := range keys {
		if gaps[k.Key] && !inBase[k.Key] {
			newGaps = append(newGaps, k.Key)
		}
	}
	return newGaps, stale
}

func readBaseline(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config key baseline: %w", err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out, nil
}

// writeBaseline rewrites the baseline without the dropped entries, keeping
// its comment header. It never adds entries.
func writeBaseline(path string, baseline, drop []string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading config key baseline: %w", err)
	}
	gone := map[string]bool{}
	for _, k := range drop {
		gone[k] = true
	}
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if gone[strings.TrimSpace(l)] {
			continue
		}
		out = append(out, l)
	}
	return os.WriteFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o644) // #nosec G306 -- repo file
}

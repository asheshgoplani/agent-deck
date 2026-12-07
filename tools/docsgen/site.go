package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The website is built only from files in this repository. stageSite copies
// website/ (layouts, CSS, site-only pages) into out, then adds the docs as
// Hugo content with front matter and site links:
//
//	README.md                         -> /            (home)
//	docs/guide/*.md                   -> /guide/...
//	docs/assistants/README.md         -> /guide/assistants/
//	docs/reference/*.md (generated)   -> /reference/...
//	skills/agent-deck/SKILL.md, references/*.md -> /skill/...
//	CHANGELOG.md, CONTRIBUTING.md     -> /changelog/, /contributing/
//
// A link to another staged file becomes its site URL; a link to any other
// repo file becomes its GitHub URL; images the docs use are copied to
// /repo/<path>.

const repoBlob = "https://github.com/asheshgoplani/agent-deck/blob/main/"

type sitePage struct {
	src     string // repo-relative source
	url     string // site URL, e.g. /guide/install/
	content string // content path under content/, e.g. guide/install.md
	section string
	weight  int
	title   string // overrides the first heading when set
}

// guideOrder is the reading order of the guide's sidebar.
var guideOrder = []string{"install", "quick-start", "sessions", "worktrees", "conductor", "tools", "remote-and-web", "faq", "contributing"}

func sitePages(root string) ([]sitePage, error) {
	var pages []sitePage
	add := func(src, url, content, section string, weight int, title string) {
		pages = append(pages, sitePage{src: src, url: url, content: content, section: section, weight: weight, title: title})
	}
	add("README.md", "/", "_index.md", "", 0, "Agent Deck")
	add("docs/guide/README.md", "/guide/", "guide/_index.md", "guide", 0, "Guide")
	guides, err := filepath.Glob(filepath.Join(root, "docs/guide/*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(guides)
	for _, g := range guides {
		name := strings.TrimSuffix(filepath.Base(g), ".md")
		if name == "README" {
			continue
		}
		w := 100
		for i, n := range guideOrder {
			if n == name {
				w = i + 1
			}
		}
		add("docs/guide/"+name+".md", "/guide/"+name+"/", "guide/"+name+".md", "guide", w, "")
	}
	add("docs/assistants/README.md", "/guide/assistants/", "guide/assistants.md", "guide", 50, "Connect an assistant")

	add(cliRefPath, "/reference/cli/", "reference/cli.md", "reference", 1, "")
	add(configRefPath, "/reference/config-keys/", "reference/config-keys.md", "reference", 2, "")
	add(configDocPath, "/reference/config/", "reference/config.md", "reference", 3, "Config reference")
	add("skills/agent-deck/references/cli-reference.md", "/reference/cli-guide/", "reference/cli-guide.md", "reference", 4, "CLI guide")
	add("skills/agent-deck/references/troubleshooting.md", "/reference/troubleshooting/", "reference/troubleshooting.md", "reference", 5, "")
	add("skills/agent-deck/references/tui-reference.md", "/reference/tui/", "reference/tui.md", "reference", 6, "")

	add("skills/agent-deck/SKILL.md", "/skill/", "skill/_index.md", "skill", 0, "The agent-deck skill")
	refs, err := filepath.Glob(filepath.Join(root, "skills/agent-deck/references/*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(refs)
	taken := map[string]bool{}
	for _, p := range pages {
		taken[p.src] = true
	}
	for i, r := range refs {
		rel := "skills/agent-deck/references/" + filepath.Base(r)
		if taken[rel] {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(r), ".md")
		add(rel, "/skill/"+name+"/", "skill/"+name+".md", "skill", 10+i, "")
	}
	add("CHANGELOG.md", "/changelog/", "changelog.md", "", 0, "Changelog")
	add("CONTRIBUTING.md", "/contributing/", "contributing.md", "", 0, "Contributing")
	return pages, nil
}

var (
	mdLinkRe   = regexp.MustCompile(`(!?)\[([^\]]*)\]\(([^)\s]+)((?:\s+"[^"]*")?)\)`)
	htmlSrcRe  = regexp.MustCompile(`(<(?:img|source|video)\b[^>]*?\s(?:src|poster)=")([^"]+)(")`)
	htmlHrefRe = regexp.MustCompile(`(<a\b[^>]*?\shref=")([^"]+)(")`)
	h1Re       = regexp.MustCompile(`(?m)^#\s+(.+?)\s*$`)
	backNavRe  = regexp.MustCompile(`(?m)^\[Back to the README\]\([^)]*\).*\n+`)
	// GitHub renders a bare user-attachments URL on its own line as a video.
	videoLineRe = regexp.MustCompile(`(?m)^(https://github\.com/user-attachments/assets/[0-9a-f-]+)[ \t]*$`)
)

// siteLinker rewrites repo-relative links for one source file.
type siteLinker struct {
	repo   *os.Root // the repository; every read goes through it
	root   string
	byPath map[string]string // repo path -> site URL
	assets map[string]bool   // repo paths to copy under /repo/
}

func (l *siteLinker) rewrite(src, target string, image bool) string {
	if target == "" || strings.HasPrefix(target, "#") || strings.Contains(target, "://") ||
		strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "data:") {
		return target
	}
	frag := ""
	if i := strings.Index(target, "#"); i >= 0 {
		target, frag = target[:i], target[i:]
	}
	// Resolve against the repo root and stay inside it: a link that climbs
	// out (../, /x/../../) is left as written and never copied.
	var p string
	if strings.HasPrefix(target, "/") {
		p = path.Clean(strings.TrimPrefix(target, "/"))
	} else {
		p = path.Clean(path.Join(path.Dir(src), target))
	}
	if p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(p) {
		return target + frag
	}
	if u, ok := l.byPath[p]; ok {
		return u + frag
	}
	if u, ok := l.byPath[strings.TrimSuffix(p, "/")+"/README.md"]; ok {
		return u + frag
	}
	if image || isImage(p) {
		if fi, err := l.repo.Lstat(filepath.FromSlash(p)); err == nil && fi.Mode().IsRegular() {
			l.assets[p] = true
			return "/repo/" + p
		}
	}
	return repoBlob + p + frag
}

func isImage(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".mp4", ".webm":
		return true
	}
	return false
}

// transformDoc turns one repo Markdown file into site content: links
// rewritten, the first H1 lifted into the title, the "Back to the README"
// line dropped (the site has its own navigation).
func (l *siteLinker) transformDoc(p sitePage, body string) (title, out string) {
	title = p.title
	if m := h1Re.FindStringSubmatchIndex(body); m != nil && !inFence(body, m[0]) {
		if title == "" {
			title = body[m[2]:m[3]]
		}
		if p.src != "README.md" {
			body = body[:m[0]] + body[m[1]:]
		}
	}
	if title == "" {
		title = strings.TrimSuffix(path.Base(p.src), ".md")
	}
	body = backNavRe.ReplaceAllString(body, "")
	body = rewriteOutsideFences(body, func(s string) string {
		s = headingLineRe.ReplaceAllStringFunc(s, escapeHeadingPlaceholders)
		s = videoLineRe.ReplaceAllString(s, `<video src="$1" controls muted playsinline preload="metadata"></video>`)
		s = mdLinkRe.ReplaceAllStringFunc(s, func(m string) string {
			g := mdLinkRe.FindStringSubmatch(m)
			return g[1] + "[" + g[2] + "](" + l.rewrite(p.src, g[3], g[1] == "!") + g[4] + ")"
		})
		s = htmlSrcRe.ReplaceAllStringFunc(s, func(m string) string {
			g := htmlSrcRe.FindStringSubmatch(m)
			return g[1] + l.rewrite(p.src, g[2], true) + g[3]
		})
		return htmlHrefRe.ReplaceAllStringFunc(s, func(m string) string {
			g := htmlHrefRe.FindStringSubmatch(m)
			return g[1] + l.rewrite(p.src, g[2], false) + g[3]
		})
	})
	return title, body
}

var (
	headingLineRe = regexp.MustCompile(`(?m)^#{1,6}[ \t].*$`)
	placeholderRe = regexp.MustCompile(`<([a-z][a-z0-9_-]*)>`)
)

// escapeHeadingPlaceholders turns a <placeholder> in a Markdown heading
// (outside code spans) into literal text. GitHub shows "[remotes.<name>]
// Talkback" and anchors it #remotesname-talkback; Hugo would drop <name> as
// raw HTML, losing the text and changing the anchor the TOC links to.
func escapeHeadingPlaceholders(line string) string {
	parts := strings.Split(line, "`")
	for i := 0; i < len(parts); i += 2 {
		parts[i] = placeholderRe.ReplaceAllString(parts[i], "&lt;$1&gt;")
	}
	return strings.Join(parts, "`")
}

func inFence(body string, offset int) bool {
	return strings.Count(body[:offset], "\n```")%2 == 1
}

// rewriteOutsideFences applies f to the text outside fenced code blocks.
func rewriteOutsideFences(body string, f func(string) string) string {
	lines := strings.SplitAfter(body, "\n")
	var out, chunk strings.Builder
	in := false
	flush := func() {
		out.WriteString(f(chunk.String()))
		chunk.Reset()
	}
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			if !in {
				flush()
				in = true
				out.WriteString(line)
				continue
			}
			in = false
			out.WriteString(line)
			continue
		}
		if in {
			out.WriteString(line)
		} else {
			chunk.WriteString(line)
		}
	}
	flush()
	return out.String()
}

func frontMatter(title, url string, weight int, section string) string {
	q := func(s string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"` }
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", q(title))
	fmt.Fprintf(&b, "url: %s\n", q(url))
	if weight > 0 {
		fmt.Fprintf(&b, "weight: %d\n", weight)
	}
	if section != "" {
		fmt.Fprintf(&b, "navsection: %s\n", q(section))
	}
	b.WriteString("---\n\n")
	return b.String()
}

// stageSite writes a buildable Hugo source tree into out.
// It refuses a non-empty out, so no stale page from an earlier run survives.
func stageSite(root, out string) error {
	if entries, err := os.ReadDir(out); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s is not empty; stage into a new directory", out)
	}
	repo, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("opening repository: %w", err)
	}
	defer repo.Close()
	if err := copyTree(repo, "website", out); err != nil {
		return fmt.Errorf("copying website/: %w", err)
	}
	pages, err := sitePages(root)
	if err != nil {
		return err
	}
	l := &siteLinker{repo: repo, root: root, byPath: map[string]string{}, assets: map[string]bool{}}
	for _, p := range pages {
		l.byPath[p.src] = p.url
	}
	for _, p := range pages {
		body, err := readRepoFile(repo, p.src)
		if err != nil {
			return fmt.Errorf("reading %s: %w", p.src, err)
		}
		text := string(body)
		tagline := ""
		if p.src == "README.md" {
			tagline, text = readmeHero(text)
		}
		title, content := l.transformDoc(p, text)
		dst := filepath.Join(out, "content", filepath.FromSlash(p.content))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		fm := frontMatter(title, p.url, p.weight, p.section)
		extra := fmt.Sprintf("source: %q\n", p.src)
		if tagline != "" {
			extra += fmt.Sprintf("tagline: %q\n", tagline)
		}
		fm = strings.Replace(fm, "---\n\n", extra+"---\n\n", 1)
		if err := os.WriteFile(dst, []byte(fm+content), 0o644); err != nil { // #nosec G306 -- public docs
			return fmt.Errorf("writing %s: %w", dst, err)
		}
	}
	assets := make([]string, 0, len(l.assets))
	for a := range l.assets {
		assets = append(assets, a)
	}
	sort.Strings(assets)
	for _, a := range assets {
		if err := copyRepoFile(repo, a, filepath.Join(out, "static", "repo", filepath.FromSlash(a))); err != nil {
			return err
		}
	}
	harnesses, err := harnessDisplayNames(root)
	if err != nil {
		return err
	}
	hj, err := json.Marshal(harnesses)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(out, "data"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "data", "harnesses.json"), hj, 0o644); err != nil { // #nosec G306 -- public data
		return err
	}
	changelog, err := readRepoFile(repo, "CHANGELOG.md")
	if err != nil {
		return err
	}
	version, date, ok := latestRelease(string(changelog))
	if !ok {
		return fmt.Errorf("CHANGELOG.md has no released version heading (## [x.y.z] - yyyy-mm-dd)")
	}
	rj, err := json.Marshal(map[string]string{"version": version, "date": date})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "data", "release.json"), rj, 0o644); err != nil { // #nosec G306 -- public data
		return err
	}
	// The brand files live in site/ (one copy for the README and the site).
	for _, f := range []string{"logo.svg", "favicon.svg", "favicon.ico", "favicon-32.png", "apple-touch-icon.png", "og-image.svg", "logo-header-dark.svg", "google3f6b5033fa3a2e63.html"} {
		if err := copyRepoFile(repo, "site/"+f, filepath.Join(out, "static", f)); err != nil {
			return err
		}
	}
	return nil
}

// readRepoFile reads one regular file through repo, an os.Root on the
// repository: a path that leaves the repository, by ".." or through a
// symlink anywhere along it (a linked parent directory included), is
// refused, and so is a symlink or other non-regular file at the end.
func readRepoFile(repo *os.Root, rel string) ([]byte, error) {
	rel = filepath.FromSlash(rel)
	fi, err := repo.Lstat(rel)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", rel, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing %s: not a regular file", rel)
	}
	b, err := repo.ReadFile(rel)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", rel, err)
	}
	return b, nil
}

func copyRepoFile(repo *os.Root, rel, dst string) error {
	b, err := readRepoFile(repo, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644) // #nosec G306 -- public site files
}

// copyTree copies the repo directory dir into dst, refusing symlinks.
func copyTree(repo *os.Root, dir, dst string) error {
	return fs.WalkDir(repo.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, dir), "/")
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink %s", p)
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, filepath.FromSlash(rel)), 0o755)
		}
		return copyRepoFile(repo, p, filepath.Join(dst, filepath.FromSlash(rel)))
	})
}

var releaseHeadRe = regexp.MustCompile(`(?m)^## \[(\d+\.\d+\.\d+)\] - (\d{4}-\d{2}-\d{2})\s*$`)

// latestRelease returns the newest released version in CHANGELOG.md (the
// first "## [x.y.z] - yyyy-mm-dd" heading; [Unreleased] is skipped), so the
// home page shows the current release without a hand-edited string.
func latestRelease(changelog string) (version, date string, ok bool) {
	m := releaseHeadRe.FindStringSubmatch(changelog)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

var boldLineRe = regexp.MustCompile(`(?m)^\*\*(.+?)\*\*\s*$`)

// readmeHero removes the README's centered header block (logo, title,
// badges, link row): the home page draws its own hero. It returns the
// block's bold tagline line, if any, for the hero.
func readmeHero(body string) (tagline, rest string) {
	start := strings.Index(body, "<div align=\"center\">")
	if start < 0 || strings.TrimSpace(body[:start]) != "" {
		return "", body
	}
	end := strings.Index(body[start:], "</div>")
	if end < 0 {
		return "", body
	}
	block := body[start : start+end]
	if m := boldLineRe.FindStringSubmatch(block); m != nil {
		tagline = m[1]
	}
	return tagline, strings.TrimLeft(body[start+end+len("</div>"):], "\n")
}

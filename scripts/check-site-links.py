#!/usr/bin/env python3
"""Crawl a built static site directory and fail on broken internal links,
broken internal fragment anchors, missing local assets, placeholder or
protocol-relative links, empty main content, CSP/script-src violations,
inline event handlers, or buttons without a wired action.

Usage: python3 scripts/check-site-links.py <built-public-dir>
"""

import os
import posixpath
import sys
from html.parser import HTMLParser
from urllib.parse import unquote, urlsplit

# Known interactive button data-* attributes handled by website/static/site.js.
WIRED_BUTTON_ATTRS = ("data-install-tab", "data-copy-target", "data-media-tab")

# HTML void elements that never have closing tags.
VOID_TAGS = {
    "area", "base", "br", "col", "embed", "hr", "img",
    "input", "link", "meta", "param", "source", "track", "wbr",
}

# Pages intentionally skipped from empty-main and CSP checks (e.g. verification files).
SKIP_HTML_BASENAMES = {"google3f6b5033fa3a2e63.html", "404.html"}


class PageInspector(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.ids = set()
        self.links = []            # (tag, attr, value)
        self.assets = []           # (tag, attr, value)
        self.scripts = []          # list of src values (None for inline)
        self.inline_handlers = []  # (tag, attr)
        self.buttons = []          # list of dicts describing each <button>
        self.forms = []            # list of all <form> attribute dicts
        self.csp_values = []       # list of Content-Security-Policy meta contents
        self.main_text_parts = []
        self.main_media_count = 0
        self._in_main = 0
        self._in_script_or_style = 0
        self._hidden_depth = 0
        self._open_stack = []      # stack of (tag, is_hidden) for non-void elements
        self._form_stack = []      # stack of dict(id, action, data_action, privacy_ready, hidden)

    def handle_starttag(self, tag, attrs):
        attr_map = {k.lower(): ("" if v is None else v) for k, v in attrs}
        is_hidden = "hidden" in attr_map
        is_void = tag in VOID_TAGS

        if not is_void:
            self._open_stack.append((tag, is_hidden))
            if is_hidden:
                self._hidden_depth += 1

        if tag in ("script", "style"):
            self._in_script_or_style += 1
        if tag == "main":
            self._in_main += 1
        if self._in_main > 0 and tag in ("img", "video", "svg"):
            self.main_media_count += 1

        if tag == "meta" and attr_map.get("http-equiv", "").lower() == "content-security-policy":
            self.csp_values.append(attr_map.get("content", ""))

        if "id" in attr_map and attr_map["id"]:
            self.ids.add(attr_map["id"])
        if tag == "a" and "name" in attr_map and attr_map["name"]:
            self.ids.add(attr_map["name"])

        for k in attr_map:
            if k.startswith("on"):
                self.inline_handlers.append((tag, k))

        if tag == "a" and "href" in attr_map:
            self.links.append((tag, "href", attr_map["href"]))
        elif tag == "link" and "href" in attr_map:
            rel = attr_map.get("rel", "").lower()
            if rel != "canonical":
                self.assets.append((tag, "href", attr_map["href"]))
        elif tag in ("img", "source", "video"):
            if "src" in attr_map:
                self.assets.append((tag, "src", attr_map["src"]))
            if "poster" in attr_map:
                self.assets.append((tag, "poster", attr_map["poster"]))
            if "srcset" in attr_map:
                for entry in attr_map["srcset"].split(","):
                    part = entry.strip().split()
                    if part:
                        self.assets.append((tag, "srcset", part[0]))
        elif tag == "script":
            self.scripts.append(attr_map.get("src"))

        if tag == "form":
            form_info = {
                "id": attr_map.get("id", ""),
                "action": attr_map.get("action", ""),
                "data_action": attr_map.get("data-action", ""),
                "privacy_ready": attr_map.get("data-privacy-ready", ""),
                "hidden": self._hidden_depth > 0,
            }
            self._form_stack.append(form_info)
            self.forms.append(form_info)

        if tag == "button":
            btn_hidden = self._hidden_depth > 0 or is_hidden
            self.buttons.append({
                "type": attr_map.get("type", "").lower(),
                "disabled": "disabled" in attr_map,
                "hidden": btn_hidden,
                "attrs": attr_map,
                "form": self._form_stack[-1] if self._form_stack else None,
            })

    def handle_endtag(self, tag):
        if tag in VOID_TAGS:
            return
        # Unwind matching open element from the stack so stray/unclosed tags
        # cannot corrupt _hidden_depth.
        for idx in range(len(self._open_stack) - 1, -1, -1):
            open_tag, was_hidden = self._open_stack[idx]
            if open_tag == tag:
                for _, h in self._open_stack[idx:]:
                    if h:
                        self._hidden_depth = max(0, self._hidden_depth - 1)
                del self._open_stack[idx:]
                break

        if tag in ("script", "style"):
            self._in_script_or_style = max(0, self._in_script_or_style - 1)
        if tag == "main":
            self._in_main = max(0, self._in_main - 1)
        if tag == "form" and self._form_stack:
            self._form_stack.pop()

    def handle_data(self, data):
        if self._in_main > 0 and self._in_script_or_style == 0:
            s = data.strip()
            if s:
                self.main_text_parts.append(s)


def _inside_root(public_dir, candidate):
    real_root = os.path.realpath(public_dir)
    real_cand = os.path.realpath(candidate)
    try:
        return os.path.commonpath([real_root, real_cand]) == real_root
    except ValueError:
        return False


def resolve_local_path(public_dir, page_rel, url_path):
    """Resolve an internal URL path to a file strictly inside public_dir, or None."""
    if not url_path:
        return os.path.join(public_dir, page_rel)
    decoded = unquote(url_path)
    if decoded.startswith("/"):
        norm = posixpath.normpath(decoded)
    else:
        base_dir = posixpath.dirname("/" + page_rel.replace(os.sep, "/"))
        norm = posixpath.normpath(posixpath.join(base_dir, decoded))

    # Reject any path that tries to climb above the site root.
    if norm == ".." or norm.startswith("../") or "/../" in norm:
        return None
    rel_norm = norm.lstrip("/")
    if rel_norm == ".":
        rel_norm = ""

    for cand in (
        os.path.join(public_dir, rel_norm),
        os.path.join(public_dir, rel_norm, "index.html"),
        os.path.join(public_dir, rel_norm + ".html") if rel_norm and not rel_norm.endswith(".html") else None,
    ):
        if cand and os.path.isfile(cand) and _inside_root(public_dir, cand):
            return cand
    return None


def main():
    if len(sys.argv) != 2:
        print("Usage: check-site-links.py <built-public-dir>", file=sys.stderr)
        sys.exit(2)

    public_dir = os.path.abspath(sys.argv[1])
    if not os.path.isdir(public_dir):
        print(f"error: not a directory: {public_dir}", file=sys.stderr)
        sys.exit(2)

    html_files = []
    for root, _, files in os.walk(public_dir):
        for fn in sorted(files):
            if fn.endswith(".html"):
                full = os.path.join(root, fn)
                rel = os.path.relpath(full, public_dir)
                html_files.append((rel, full))

    if not html_files:
        print(f"error: no HTML files found in {public_dir}", file=sys.stderr)
        sys.exit(1)

    parsed = {}
    for rel, full in html_files:
        inspector = PageInspector()
        with open(full, "r", encoding="utf-8") as fh:
            inspector.feed(fh.read())
        parsed[os.path.abspath(full)] = (rel, inspector)

    js_cache = {}
    errors = []
    checked_links = 0
    checked_assets = 0
    checked_buttons = 0

    for full, (rel, page) in sorted(parsed.items(), key=lambda kv: kv[1][0]):
        basename = os.path.basename(rel)

        # 1. Empty <main> content check & CSP script-src 'self' check
        if basename not in SKIP_HTML_BASENAMES:
            main_text = " ".join(page.main_text_parts).strip()
            if len(main_text) < 20 and page.main_media_count == 0:
                errors.append(f"{rel}: <main> content is empty or too short ({len(main_text)} chars)")
            if not any("script-src 'self'" in c for c in page.csp_values):
                errors.append(f"{rel}: missing CSP meta tag enforcing script-src 'self'")

        # 2. Script checks (strict script-src 'self': no inline, no external scripts)
        loaded_js_texts = []
        for src in page.scripts:
            if src is None or src.strip() == "":
                errors.append(f"{rel}: inline <script> without src violates strict CSP")
                continue
            checked_assets += 1
            u = urlsplit(src.strip())
            if u.scheme or u.netloc:
                errors.append(f"{rel}: external script '{src}' violates script-src 'self'")
                continue
            script_file = resolve_local_path(public_dir, rel, u.path)
            if script_file is None:
                errors.append(f"{rel}: missing local script '{src}'")
            else:
                if script_file not in js_cache:
                    with open(script_file, "r", encoding="utf-8", errors="replace") as sf:
                        js_cache[script_file] = sf.read()
                loaded_js_texts.append((src, js_cache[script_file]))

        for tag, attr in page.inline_handlers:
            errors.append(f"{rel}: inline event handler '{attr}' on <{tag}> violates strict CSP")

        # 3. Internal links + placeholder/protocol-relative checks + fragment anchor checks
        for tag, attr, raw in page.links:
            val = raw.strip()
            if val in ("", "#", "javascript:", "javascript:void(0)") or val.lower().startswith("javascript:"):
                errors.append(f"{rel}: placeholder or javascript link <{tag} {attr}=\"{raw}\">")
                continue
            u = urlsplit(val)
            if not u.scheme and u.netloc:
                errors.append(f"{rel}: protocol-relative link '{raw}' is disallowed")
                continue
            if u.scheme in ("http", "https", "mailto", "tel", "data"):
                checked_links += 1
                continue
            if u.scheme:
                errors.append(f"{rel}: unexpected link scheme in '{raw}'")
                continue

            checked_links += 1
            target_file = resolve_local_path(public_dir, rel, u.path)
            if target_file is None:
                errors.append(f"{rel}: broken internal link '{raw}'")
                continue
            if u.fragment:
                frag = unquote(u.fragment)
                target_abs = os.path.abspath(target_file)
                if target_abs in parsed:
                    target_ids = parsed[target_abs][1].ids
                    if frag not in target_ids:
                        errors.append(f"{rel}: broken anchor '{raw}' (no id='{frag}' in {parsed[target_abs][0]})")

        # 4. Local assets (<img src/srcset>, <link href>, <video src/poster>, <source src/srcset>)
        for tag, attr, raw in page.assets:
            val = raw.strip()
            if not val:
                errors.append(f"{rel}: empty asset attribute <{tag} {attr}=\"\">")
                continue
            u = urlsplit(val)
            if not u.scheme and u.netloc:
                errors.append(f"{rel}: protocol-relative asset '{raw}' is disallowed")
                continue
            if u.scheme in ("http", "https", "data"):
                checked_assets += 1
                continue
            checked_assets += 1
            if resolve_local_path(public_dir, rel, u.path) is None:
                errors.append(f"{rel}: missing local asset <{tag} {attr}=\"{raw}\">")

        # 5. Early-access form contract check (both closed and open builds)
        for form in page.forms:
            if form["id"] == "ea-form":
                if not any(s.endswith("/early-access.js") or s == "early-access.js" for s, _ in loaded_js_texts):
                    errors.append(f"{rel}: #ea-form present without loading early-access.js")
                if form["privacy_ready"] == "true":
                    act = form["data_action"].strip()
                    if act and not act.startswith("https://"):
                        errors.append(f"{rel}: #ea-form data-action must be https:// when enabled (got '{act}')")

        # 6. Buttons without action check
        combined_js = "\n".join(text for _, text in loaded_js_texts)
        for btn in page.buttons:
            checked_buttons += 1
            if btn["disabled"] or btn["hidden"]:
                continue
            btype = btn["type"]
            battrs = btn["attrs"]
            form = btn["form"]

            if btype in ("submit", ""):
                if form is not None and not form["hidden"]:
                    if not (form["action"].strip() or form["data_action"].strip()):
                        errors.append(f"{rel}: visible submit button inside form without action")
                    continue
                errors.append(f"{rel}: <button type=\"{btype or 'submit'}\"> outside an active <form>")
                continue

            wired = [a for a in WIRED_BUTTON_ATTRS if a in battrs]
            if not wired:
                errors.append(f"{rel}: <button type=\"{btype}\"> has no wired action attribute")
                continue
            if not loaded_js_texts or not any(attr in combined_js for attr in wired):
                errors.append(f"{rel}: interactive <button> ({wired[0]}) has no matching handler in loaded local JS")
            if "data-copy-target" in battrs:
                tid = battrs["data-copy-target"]
                if tid not in page.ids:
                    errors.append(f"{rel}: copy button targets missing id='{tid}'")
            if "data-media-src" in battrs:
                msrc = battrs["data-media-src"]
                if resolve_local_path(public_dir, rel, msrc) is None:
                    errors.append(f"{rel}: media button references missing asset '{msrc}'")

    if errors:
        print(f"FAIL site link/button check ({len(errors)} issue(s) across {len(html_files)} pages):", file=sys.stderr)
        for e in errors:
            print(f"  - {e}", file=sys.stderr)
        sys.exit(1)

    print(
        f"ok   site link/button check: {len(html_files)} pages, "
        f"{checked_links} links, {checked_assets} assets, {checked_buttons} buttons — 0 issues"
    )


if __name__ == "__main__":
    main()

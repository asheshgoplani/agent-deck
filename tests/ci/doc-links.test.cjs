// tests/ci/doc-links.test.cjs -- every relative link in the contributor docs
// resolves: the file exists and, for a #fragment, the heading exists (GitHub's
// anchor rules). The checker is tested on a throwaway fixture tree first, then
// run on the real docs.
// Run: node --test tests/ci/doc-links.test.cjs

'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const ROOT = path.resolve(__dirname, '..', '..')

// The contributor docs: the entry points an agent follows and what they link to.
const DOCS = [
  'CONTRIBUTING.md',
  'AGENTS.md',
  '.github/INTAKE.md',
  '.github/workflows/README.md',
  'skills/agent-deck/references/contributing.md',
  'skills/agent-deck/references/contributing-gate-spec.md',
  'skills/agent-deck/references/contributing-pr-body-template.md',
]

// Lines outside fenced code blocks, with inline code spans blanked out.
function proseLines(text) {
  const out = []
  let fence = null
  for (const line of text.split('\n')) {
    const m = line.match(/^\s*(```|~~~)/)
    if (m) {
      fence = fence === m[1] ? null : (fence || m[1])
      out.push('')
      continue
    }
    out.push(fence ? '' : line.replace(/`[^`]*`/g, (s) => ' '.repeat(s.length)))
  }
  return out
}

// GitHub's heading anchor: rendered text, lower case, punctuation dropped,
// spaces to hyphens; a repeated heading gets -1, -2, ...
function slug(heading) {
  const text = heading
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/<[^>]+>/g, '')
    .trim()
    .toLowerCase()
  return text.replace(/[^\p{L}\p{M}\p{N}\p{Pc} -]/gu, '').replace(/ /g, '-')
}

function anchors(text) {
  const seen = new Map()
  const out = new Set()
  let fence = null
  for (const line of text.split('\n')) {
    const f = line.match(/^\s*(```|~~~)/)
    if (f) {
      fence = fence === f[1] ? null : (fence || f[1])
      continue
    }
    if (fence) continue
    const h = line.match(/^#{1,6}\s+(.*?)\s*#*\s*$/)
    if (h) {
      const base = slug(h[1])
      const n = seen.get(base) || 0
      seen.set(base, n + 1)
      out.add(n ? `${base}-${n}` : base)
    }
    for (const a of line.matchAll(/<a\s+(?:name|id)="([^"]+)"/g)) out.add(a[1])
  }
  return out
}

// Problems with the relative links of one markdown file (path relative to root).
function checkFile(root, rel) {
  const abs = path.join(root, rel)
  const text = fs.readFileSync(abs, 'utf8')
  const problems = []
  const lines = proseLines(text)
  lines.forEach((line, i) => {
    for (const m of line.matchAll(/!?\[[^\]]*\]\(\s*<?([^)\s>]*)>?(?:\s+"[^"]*")?\s*\)/g)) {
      const target = m[1]
      if (!target || /^[a-z][a-z0-9+.-]*:/i.test(target)) continue // http:, mailto:, ...
      const [pathPart, frag] = target.split('#')
      const clean = decodeURIComponent(pathPart.split('?')[0])
      let file = abs
      if (clean) {
        file = clean.startsWith('/') ? path.join(root, clean) : path.resolve(path.dirname(abs), clean)
        if (!fs.existsSync(file)) {
          problems.push(`${rel}:${i + 1}: missing file ${target}`)
          continue
        }
      }
      if (frag && file.endsWith('.md') && fs.statSync(file).isFile()) {
        if (!anchors(fs.readFileSync(file, 'utf8')).has(decodeURIComponent(frag))) {
          problems.push(`${rel}:${i + 1}: missing anchor ${target}`)
        }
      }
    }
  })
  return problems
}

const made = []
test.after(() => {
  for (const d of made) fs.rmSync(d, { recursive: true, force: true })
})

function fixture(files) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'doc-links-'))
  made.push(dir)
  for (const [rel, body] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(dir, rel)), { recursive: true })
    fs.writeFileSync(path.join(dir, rel), body)
  }
  return dir
}

test('slug follows GitHub: code, punctuation and dashes', () => {
  assert.equal(slug('8. What the `pr-check` bot returns, and how to fix it'),
    '8-what-the-pr-check-bot-returns-and-how-to-fix-it')
  assert.equal(slug('Layer 1 — intake gate (`.github/workflows/pr-intake.yml`, instant)'),
    'layer-1--intake-gate-githubworkflowspr-intakeyml-instant')
  assert.equal(slug('Do not touch without asking first (in the issue, and wait for a yes before the PR)'),
    'do-not-touch-without-asking-first-in-the-issue-and-wait-for-a-yes-before-the-pr')
})

test('good links pass', () => {
  const dir = fixture({
    'a.md': [
      '# Top',
      'See [b](docs/b.md), [b sec](docs/b.md#second-part), [self](#top), [dir](docs/),',
      '[abs](/docs/b.md), [web](https://example.com/x.md), [mail](mailto:x@y.z).',
      '[dup](docs/b.md#same-1)',
    ].join('\n'),
    'docs/b.md': '# B\n## Second part\n## Same\n## Same\n',
  })
  assert.deepEqual(checkFile(dir, 'a.md'), [])
})

test('a missing file, a missing anchor and a missing self anchor are reported', () => {
  const dir = fixture({
    'a.md': '# Top\n[x](gone.md)\n[y](b.md#nope)\n[z](#elsewhere)\n',
    'b.md': '# B\n',
  })
  assert.deepEqual(checkFile(dir, 'a.md'), [
    'a.md:2: missing file gone.md',
    'a.md:3: missing anchor b.md#nope',
    'a.md:4: missing anchor #elsewhere',
  ])
})

test('links inside code are not links', () => {
  const dir = fixture({
    'a.md': '# A\n```\n[x](gone.md)\n```\nand `[y](gone.md)` inline\n',
  })
  assert.deepEqual(checkFile(dir, 'a.md'), [])
})

test('headings inside code fences are not anchors', () => {
  const dir = fixture({ 'a.md': '# A\n```\n## Fake\n```\n[x](#fake)\n' })
  assert.deepEqual(checkFile(dir, 'a.md'), ['a.md:5: missing anchor #fake'])
})

for (const rel of DOCS) {
  test(`every relative link in ${rel} resolves`, () => {
    assert.deepEqual(checkFile(ROOT, rel), [])
  })
}

// tests/ci/approve-fork-runs-sensitive.test.cjs -- every repo-local file a
// workflow runs must be SENSITIVE for scripts/maintainer/approve-fork-runs.sh.
// Run: node --test tests/ci/approve-fork-runs-sensitive.test.cjs
//
// A fork PR's `pull_request` runs execute the PR's own copy of the workflows and
// of every script they call. The approval script auto-approves a fork run only
// when the PR touches nothing in SENSITIVE_RE, so a CI script that the regex
// misses would let a fork change what a gate does without the owner reading it.
// This test reads every .github/workflows/*.yml, pulls out the repo-local paths
// its `run:` steps invoke (and the Makefile plus the files named in the recipes
// of the make targets those steps call), and asks the script itself, through
// `--check-paths`, to classify each one. Adding a new CI script to a workflow
// without covering it in SENSITIVE_RE turns this test red.

'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const { execFileSync } = require('node:child_process')

const ROOT = path.resolve(__dirname, '..', '..')
const SCRIPT = path.join(ROOT, 'scripts', 'maintainer', 'approve-fork-runs.sh')
const WORKFLOWS = path.join(ROOT, '.github', 'workflows')

// Product code and its tests. Workflows build, compile or test these, which is
// exactly what an approved fork run is for; they are not CI plumbing. Anything
// else a run: step names must be SENSITIVE.
const PRODUCT_PREFIXES = ['cmd/', 'internal/', 'conductor/', 'tests/web/', 'tests/eval/']
// Dependency manifests, lockfiles and npm / node version config are never
// exempt, even inside a product directory: `npm ci` runs their install scripts
// and reads the project .npmrc (registry, script-shell), setup-node reads
// .nvmrc, and they decide which third-party code a CI job pulls in, like
// go.mod / go.sum (nested modules included).
const MANIFEST = /(^|\/)(package(-lock)?\.json|npm-shrinkwrap\.json|yarn\.lock|pnpm-lock\.yaml|\.npmrc|\.nvmrc|go\.(mod|sum|work|work\.sum))$/
function exempt(p) { return !MANIFEST.test(p) && PRODUCT_PREFIXES.some(pre => p.startsWith(pre)) }

// run: steps of a workflow file: { body, wd }. Handles `run: cmd`, quoted
// one-liners and `run: |` / `run: >` block scalars (the body is every
// following line indented deeper than the `run:` key, blank lines included).
// wd is the step's `working-directory:` ('' when none).
function runSteps(text) {
  const lines = text.split('\n')
  const out = []
  for (let i = 0; i < lines.length; i++) {
    const m = lines[i].match(/^(\s*)(-\s+)?run:\s*(.*)$/)
    if (!m) continue
    const runLine = i
    const indent = m[1].length
    const key = indent + (m[2] ? m[2].length : 0) // column of the step's keys
    const value = m[3].replace(/(^|\s+)#.*$/, '').trim()
    if (value === '') continue // `defaults: run:` mapping, not a step
    let body
    if (/^[|>][-+0-9]*$/.test(value)) {
      const b = []
      for (i++; i < lines.length; i++) {
        const l = lines[i]
        if (l.trim() === '') { b.push(''); continue }
        if (l.match(/^(\s*)/)[1].length <= indent) { i--; break }
        b.push(l)
      }
      body = b.join('\n')
    } else {
      body = value.replace(/^(['"])(.*)\1$/, '$2')
    }
    out.push({ body, wd: stepWorkingDir(lines, runLine, key) || defaultWorkingDir(lines, runLine) })
  }
  return out
}

// `defaults: run: working-directory:` of the job that holds line `at`, else
// of the workflow ('' when neither sets one). Jobs sit at column 2.
function defaultWorkingDir(lines, at) {
  const ind = l => l.match(/^(\s*)/)[1].length
  const fromDefaults = (start, base) => {
    for (let j = start + 1; j < lines.length; j++) {
      const l = lines[j]
      if (l.trim() === '' || /^\s*#/.test(l)) continue
      if (ind(l) <= base) break
      const m = l.match(/^\s*working-directory:\s*['"]?([^'"#\s]+)/)
      if (m) return m[1].replace(/^\.\/?/, '').replace(/\/$/, '')
    }
    return ''
  }
  let job = -1
  for (let j = at; j >= 0; j--) if (/^ {2}[A-Za-z0-9_-]+:\s*$/.test(lines[j])) { job = j; break }
  if (job >= 0) {
    for (let j = job + 1; j < lines.length; j++) {
      const l = lines[j]
      if (l.trim() !== '' && ind(l) <= 2) break
      if (/^ {4}defaults:\s*$/.test(l)) { const wd = fromDefaults(j, 4); if (wd) return wd }
    }
  }
  const top = lines.findIndex(l => /^defaults:\s*$/.test(l))
  return top >= 0 ? fromDefaults(top, 0) : ''
}

// Repo files named as values under a step's `with:` (go-version-file: go.mod,
// cache-dependency-path: tests/web/package-lock.json, ...). An action reads
// them, so a fork that edits one changes what the step does.
function withFiles(text) {
  const lines = text.split('\n')
  const found = new Set()
  for (let i = 0; i < lines.length; i++) {
    const m = lines[i].match(/^(\s*)(?:-\s+)?with:\s*(\{.*\})?\s*$/)
    if (!m) continue
    const vals = []
    if (m[2]) for (const kv of m[2].slice(1, -1).split(',')) vals.push(kv.split(':').slice(1).join(':'))
    else {
      for (let j = i + 1; j < lines.length; j++) {
        const l = lines[j]
        if (l.trim() === '') continue
        if (l.match(/^(\s*)/)[1].length <= m[1].length) break
        const kv = l.match(/^\s*[A-Za-z0-9_-]+:\s*(.*)$/)
        if (kv) vals.push(kv[1])
      }
    }
    for (let v of vals) {
      v = v.replace(/\s+#.*$/, '').trim().replace(/^(['"])(.*)\1$/, '$2').replace(/^\.\//, '')
      if (!v || v.includes('${{') || /\s/.test(v)) continue
      if (isFile(v)) found.add(v)
      else if (v.includes('/') && isFile(v.split('/').slice(1).join('/'))) found.add(v.split('/').slice(1).join('/'))
    }
  }
  return found
}

// npm / npx / yarn / pnpm in a step installs from, and runs scripts of, the
// package.json (and lockfile) of the step's directory. `npm run <name>` and
// `npm test` also run that script's command line, read for more files.
function npmFiles(text, wd) {
  const found = new Set()
  if (!/(?:^|[\s;&|(])(npm|npx|yarn|pnpm)\s/m.test(text)) return found
  const dir = repoDir(wd)
  const at = f => (dir ? `${dir}/${f}` : f)
  for (const f of ['package.json', 'package-lock.json', 'npm-shrinkwrap.json', 'yarn.lock', 'pnpm-lock.yaml']) {
    if (isFile(at(f))) found.add(at(f))
  }
  if (!isFile(at('package.json'))) return found
  const scripts = JSON.parse(fs.readFileSync(path.join(ROOT, at('package.json')), 'utf8')).scripts || {}
  const seen = new Set()
  const follow = (name) => {
    if (seen.has(name) || !scripts[name]) return
    seen.add(name)
    for (const p of referencedFiles(scripts[name], dir)) found.add(p)
    for (const m of scripts[name].matchAll(/\bnpm\s+run\s+([A-Za-z0-9:_.-]+)/g)) follow(m[1])
  }
  for (const m of text.matchAll(/\bnpm\s+(?:run(?:-script)?\s+([A-Za-z0-9:_.-]+)|(test|t)\b)/g)) follow(m[1] || 'test')
  return found
}
function runBlocks(text) { return runSteps(text).map(s => s.body) }

// `working-directory:` of the step whose keys sit at column `key` and that
// holds line `at`: scan back to the step's `- ` line and forward to the next
// line at or left of that dash.
function stepWorkingDir(lines, at, key) {
  const ind = l => l.match(/^(\s*)/)[1].length
  let start = at
  while (start > 0 && !(new RegExp(`^\\s{${key - 2}}-\\s`).test(lines[start]))) {
    if (lines[start].trim() !== '' && ind(lines[start]) < key - 2) break
    start--
  }
  for (let j = start; j < lines.length; j++) {
    const l = lines[j]
    if (j > start && l.trim() !== '' && ind(l) <= key - 2) break
    const m = l.match(/^\s*(?:-\s+)?working-directory:\s*['"]?([^'"#\s]+)/)
    if (m && (ind(l) === key || /^\s*-\s/.test(l))) return m[1].replace(/^\.\/?/, '').replace(/\/$/, '')
  }
  return ''
}

// Recipe lines of one Makefile target (all rules for that target name).
function makeRecipe(makefile, target) {
  const out = []
  let on = false
  for (const l of makefile.split('\n')) {
    if (/^[^\t#][^=]*:/.test(l)) on = l.split(':')[0].split(/\s+/).includes(target)
    else if (on && l.startsWith('\t')) out.push(l)
    else if (on && l.trim() !== '') on = false
  }
  return out.join('\n')
}

// Path-looking tokens: at least one slash, not glued to a longer word on the
// left (so gotest.tools/gotestsum is not tools/gotestsum).
const TOKEN = /(?<![\w.\-/$])(?:\.\/)?[A-Za-z0-9_.-]+(?:\/[A-Za-z0-9_.-]+)+\/?/g

function isFile(p) { try { return fs.statSync(path.join(ROOT, p)).isFile() } catch { return false } }
function isDir(p) { try { return fs.statSync(path.join(ROOT, p)).isDirectory() } catch { return false } }
function firstFileIn(dir) {
  const e = fs.readdirSync(path.join(ROOT, dir), { withFileTypes: true }).filter(d => d.isFile()).map(d => d.name).sort()
  return e.length ? `${dir}/${e[0]}` : null
}

// Bare words (no slash) that may name a file in the working directory, such
// as `bash install.sh` or `python -m unittest test_watchdog`.
const WORD = /(?<![\w.\-/$])[A-Za-z0-9_][A-Za-z0-9_.-]*(?![\w./-])/g

// A step's working-directory as a repo path. A step may run inside a checkout
// made under a subdirectory (pr/, base/, head/, trusted/): drop that part.
function repoDir(wd) {
  if (!wd || wd === '.') return ''
  if (isDir(wd)) return wd
  const rest = wd.split('/').slice(1).join('/')
  return rest && isDir(rest) ? rest : ''
}

// Repo-local files that `text` (shell) runs or reads, from the repo root or
// the step's working directory `wd`. A directory counts only when it is the
// package a `go run` / `go build` line turns into a program.
function referencedFiles(text, wd = '') {
  const found = new Set()
  const dir = repoDir(wd)
  for (const line of text.split('\n')) {
    for (const w of line.match(WORD) || []) {
      for (const c of dir ? [`${dir}/${w}`, `${dir}/${w}.py`, w] : [w]) {
        if (isFile(c)) { found.add(c); break }
      }
    }
    for (const tok of line.match(TOKEN) || []) {
      if (dir) {
        const rel = `${dir}/${tok.replace(/^\.\//, '').replace(/\/$/, '')}`
        if (isFile(rel)) { found.add(rel); continue }
      }
      let p = tok.replace(/^\.\//, '').replace(/\/$/, '')
      if (p.endsWith('/...')) continue // go test package pattern
      // A step may check the repo out under a subdirectory (pr/, base/).
      if (!isFile(p) && !isDir(p) && isFile(p.split('/').slice(1).join('/'))) p = p.split('/').slice(1).join('/')
      if (isFile(p)) found.add(p)
      else if (isDir(p) && /\bgo\s+(run|build)\b/.test(line)) {
        const f = firstFileIn(p)
        if (f) found.add(f)
      }
    }
  }
  return found
}

function collect() {
  const makefile = isFile('Makefile') ? fs.readFileSync(path.join(ROOT, 'Makefile'), 'utf8') : ''
  const all = new Map() // path -> first workflow naming it
  const add = (p, wf) => { if (!all.has(p)) all.set(p, wf) }
  const files = fs.readdirSync(WORKFLOWS).filter(f => /\.ya?ml$/.test(f)).sort()
  for (const wf of files) {
    const text = fs.readFileSync(path.join(WORKFLOWS, wf), 'utf8')
    for (const p of withFiles(text)) add(p, `${wf} (with:)`)
    for (const { body: block, wd } of runSteps(text)) {
      for (const p of referencedFiles(block, wd)) add(p, wf)
      for (const p of npmFiles(block, wd)) add(p, `${wf} (npm)`)
      for (const m of block.matchAll(/(?:^|[\s;&|(])make((?:\s+[A-Za-z0-9_.-]+(?:=(?:"[^"]*"|'[^']*'|\S*))?)*)/gm)) {
        add('Makefile', wf)
        for (const target of m[1].trim().split(/\s+/).filter(t => t && !t.includes('='))) {
          for (const p of referencedFiles(makeRecipe(makefile, target))) add(p, `${wf} (make ${target})`)
        }
      }
    }
  }
  return { all, workflowCount: files.length }
}

function classify(paths) {
  const out = execFileSync('bash', [SCRIPT, '--check-paths'], {
    input: paths.join('\n') + '\n',
    encoding: 'utf8',
    env: { PATH: process.env.PATH, HOME: process.env.HOME || '/nonexistent' },
  })
  const cls = new Map()
  for (const line of out.split('\n')) {
    const m = line.match(/^(SENSITIVE|safe) (.+)$/)
    if (m) cls.set(m[2], m[1])
  }
  return cls
}

test('the extractor finds the CI scripts it must (sanity)', () => {
  const { all, workflowCount } = collect()
  assert.ok(workflowCount > 5, `only ${workflowCount} workflows found`)
  for (const p of ['Makefile', '.github/scripts/version-only-diff.sh', 'scripts/ci-shared-state-proof.sh',
    'tests/known-flaky.txt', 'tests/ci/reap-stale-tmux.test.sh',
    // bare names resolved in a step's working-directory
    'scripts/watchdog/test_watchdog.py', 'tests/e2e/pw-visual-regression.config.ts',
    // npm in a step (job defaults.run.working-directory included) and files
    // named under with:
    'tests/web/package.json', 'tests/web/package-lock.json', 'tests/e2e/package.json',
    'tests/e2e/package-lock.json', 'tests/web/scripts/run-e2e.mjs', 'go.mod', 'go.sum']) {
    assert.ok(all.has(p), `extractor missed ${p}; found: ${[...all.keys()].join(', ')}`)
  }
  assert.ok([...all.keys()].some(p => p.startsWith('scripts/check-fix-has-test/')),
    'extractor missed the go-built fix gate checker scripts/check-fix-has-test/')
  assert.ok(!all.has('tools/gotestsum'), 'gotest.tools/gotestsum misread as a repo path')
})

test('every repo-local file a workflow runs is SENSITIVE', (t) => {
  const { all } = collect()
  const ci = [...all.keys()].filter(p => !exempt(p)).sort()
  assert.ok(ci.length > 20, `suspiciously few CI paths: ${ci.length}`)
  const cls = classify(ci)
  t.diagnostic(`checked ${ci.length} CI paths: ${ci.join(' ')}`)
  const missed = ci.filter(p => cls.get(p) !== 'SENSITIVE').map(p => `${p} (run by ${all.get(p)}): ${cls.get(p) || 'no verdict'}`)
  assert.deepEqual(missed, [], `add these to SENSITIVE_RE in scripts/maintainer/approve-fork-runs.sh:\n${missed.join('\n')}`)
})

test('product code stays auto-approvable (the regex is not a catch-all)', () => {
  const safe = ['internal/ui/home.go', 'cmd/agent-deck/main.go', 'README.md', 'docs/architecture.md',
    'skills/agent-deck/SKILL.md', 'tests/eval/session/eval_test.go', 'internal/web/static/app.js']
  const cls = classify(safe)
  for (const p of safe) assert.equal(cls.get(p), 'safe', `${p} should be safe`)
})

test('runSteps reads each step\'s working-directory, and only that step\'s', () => {
  const y = [
    'jobs:',
    '  a:',
    '    steps:',
    '      - name: in a dir',
    '        working-directory: scripts/watchdog',
    '        run: python -m unittest test_watchdog -v',
    '      - run: bash x.sh',
    '      - working-directory: ./tests/e2e/',
    '        run: |',
    '          npx playwright test --config=pw-visual-regression.config.ts',
    '        env:',
    '          A: b',
    '      - name: dir after run',
    '        run: echo hi',
    '        working-directory: pr',
  ].join('\n')
  assert.deepEqual(runSteps(y).map(s => s.wd), ['scripts/watchdog', '', 'tests/e2e', 'pr'])
  assert.deepEqual([...referencedFiles('python -m unittest test_watchdog -v', 'scripts/watchdog')], ['scripts/watchdog/test_watchdog.py'])
  assert.deepEqual([...referencedFiles('npx playwright test --config=pw-visual-regression.config.ts', 'tests/e2e')],
    ['tests/e2e/pw-visual-regression.config.ts'])
  // A checkout under pr/ maps back to the repo root.
  assert.deepEqual([...referencedFiles('make -n ci', 'pr')], [])
  assert.ok(referencedFiles('bash install.sh', 'pr').has('install.sh'))
})

test('runBlocks reads one-liners, quoted and block-scalar run: steps', () => {
  const y = [
    'jobs:',
    '  a:',
    '    steps:',
    '      - run: bash scripts/one.sh',
    "      - run: 'node tests/two.cjs'",
    '      - name: x',
    '        run: |',
    '          echo hi',
    '',
    '          ./scripts/three.sh --flag',
    '      - run: >-',
    '          make build',
    '  b:',
    '    runs-on: ubuntu-latest',
  ].join('\n')
  assert.deepEqual(runBlocks(y), ['bash scripts/one.sh', 'node tests/two.cjs',
    '          echo hi\n\n          ./scripts/three.sh --flag', '          make build'])
})

test('job and workflow defaults.run.working-directory apply to steps without their own', () => {
  const y = [
    'defaults:',
    '  run:',
    '    working-directory: scripts/watchdog',
    'jobs:',
    '  unit:',
    '    runs-on: ubuntu-latest',
    '    defaults:',
    '      run:',
    '        working-directory: tests/web',
    '    steps:',
    '      - run: npm ci',
    '      - working-directory: tests/e2e',
    '        run: npm ci',
    '  other:',
    '    steps:',
    '      - run: python -m unittest test_watchdog',
  ].join('\n')
  assert.deepEqual(runSteps(y).map(s => s.wd), ['tests/web', 'tests/e2e', 'scripts/watchdog'])
})

test('npm steps pull in the package manifest, lockfile and the scripts they run', () => {
  const f = npmFiles('npm ci --no-audit\nnpm run test:e2e', 'tests/web')
  for (const p of ['tests/web/package.json', 'tests/web/package-lock.json', 'tests/web/scripts/run-e2e.mjs']) {
    assert.ok(f.has(p), `missing ${p}: ${[...f].join(', ')}`)
  }
  assert.deepEqual([...npmFiles('npm install -g @lhci/cli@0.15.1', '')], [])
  assert.deepEqual([...npmFiles('echo npmrc', 'tests/web')], [])
})

test('with: values that name repo files are collected', () => {
  const y = [
    '      - uses: actions/setup-go@x # v6',
    '        with:',
    '          go-version-file: head/go.mod',
    "          cache-dependency-path: 'tests/web/package-lock.json'",
    '          sarif_file: not-a-file.sarif',
    '          path: ./internal',
    "      - uses: a/b@c # v1",
    "        with: { version: v2, config: .golangci.yml }",
  ].join('\n')
  assert.deepEqual([...withFiles(y)].sort(), ['.golangci.yml', 'go.mod', 'tests/web/package-lock.json'].filter(isFile).sort())
})

test('dependency manifests are SENSITIVE even inside product directories', () => {
  const paths = ['tests/web/package.json', 'tests/web/package-lock.json', 'tests/e2e/package.json',
    'tests/e2e/package-lock.json', 'internal/web/static/package.json']
  const cls = classify(paths)
  for (const p of paths) assert.equal(cls.get(p), 'SENSITIVE', `${p} should be SENSITIVE`)
})

test('npm and node version config is SENSITIVE at any depth', () => {
  const paths = ['.npmrc', 'tests/e2e/.npmrc', 'tests/web/.npmrc', 'internal/web/static/.npmrc',
    '.nvmrc', 'tests/web/.nvmrc', 'internal/web/.nvmrc']
  const cls = classify(paths)
  for (const p of paths) assert.equal(cls.get(p), 'SENSITIVE', `${p} should be SENSITIVE`)
  for (const p of paths) assert.ok(!exempt(p), `${p} must not be exempt as product code`)
  const safe = ['docs/npmrc.md', 'internal/web/static/npmrc.js', 'docs/nvmrc.txt']
  const sc = classify(safe)
  for (const p of safe) assert.equal(sc.get(p), 'safe', `${p} should be safe`)
})

test('Go module files are SENSITIVE at any depth', () => {
  const paths = ['go.mod', 'go.sum', 'go.work', 'sub/go.mod', 'internal/web/go.sum', 'tools/x/go.mod',
    'cmd/agent-deck/go.mod', 'tests/eval/go.work.sum']
  const cls = classify(paths)
  for (const p of paths) assert.equal(cls.get(p), 'SENSITIVE', `${p} should be SENSITIVE`)
  for (const p of paths) assert.ok(!exempt(p), `${p} must not be exempt as product code`)
  const safe = ['internal/gomod.go', 'docs/go.mod.md', 'internal/web/go.summary.txt']
  const sc = classify(safe)
  for (const p of safe) assert.equal(sc.get(p), 'safe', `${p} should be safe`)
})

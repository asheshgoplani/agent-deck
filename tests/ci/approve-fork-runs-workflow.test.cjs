// tests/ci/approve-fork-runs-workflow.test.cjs -- checks for
// .github/workflows/approve-fork-runs.yml.
// Run: node --test tests/ci/approve-fork-runs-workflow.test.cjs
//
// The workflow is a scheduled DRY-RUN REPORT. Approvals run maintainer-side
// (scripts/maintainer/approve-fork-runs.sh --approve --log <file> with the
// maintainer's own gh login), never from GitHub Actions. Two halves. The
// report step's shell is pulled out of the workflow and run with a stub
// approval script, under every trigger and with every old approve switch set,
// to prove it never passes --approve (or --include) and copies the table into
// the job summary. Then the trust boundary is checked on the file itself:
// triggers, read-only token permissions (no write anywhere), the base-branch
// sparse checkout, no ${{ }} inside run:.

'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const { spawnSync } = require('node:child_process')

const ROOT = path.resolve(__dirname, '..', '..')
const WF = path.join(ROOT, '.github', 'workflows', 'approve-fork-runs.yml')

function read() { return fs.readFileSync(WF, 'utf8') }

// Lines of the block that starts at a line matching `re`, plus every deeper
// indented (or blank) line after it.
function block(text, re) {
  const lines = text.split('\n')
  const i = lines.findIndex(l => re.test(l))
  if (i < 0) return null
  const ind = lines[i].match(/^(\s*)/)[1].length
  const out = [lines[i]]
  for (let j = i + 1; j < lines.length; j++) {
    const l = lines[j]
    if (l.trim() !== '' && l.match(/^(\s*)/)[1].length <= ind) break
    out.push(l)
  }
  return out
}

// The report step: its env: map and its run: | body (dedented).
function reportStep() {
  const step = block(read(), /^\s*- name: List held fork runs/)
  assert.ok(step, 'report step not found')
  const text = step.join('\n')
  const env = {}
  const envBlock = block(text, /^\s*env:\s*$/) || []
  for (const l of envBlock.slice(1)) {
    const m = l.match(/^\s*([A-Z_]+):\s*(.*)$/)
    if (m) env[m[1]] = m[2].trim()
  }
  const run = block(text, /^\s*run:\s*\|\s*$/)
  assert.ok(run, 'report step has no run: | block')
  const body = run.slice(1)
  const ind = Math.min(...body.filter(l => l.trim()).map(l => l.match(/^(\s*)/)[1].length))
  return { env, script: body.map(l => l.slice(ind)).join('\n') }
}

// Runs the step's shell in a temp dir with a stub approval script that records
// its argv and, if it were ever asked to approve, writes an approval line.
// Every old switch that used to turn approval on is set in the environment
// too, to prove none of them reaches the script.
function runStep({ event, stubExit = 0 }) {
  const { script } = reportStep()
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'afr-wf-'))
  fs.mkdirSync(path.join(dir, 'scripts', 'maintainer'), { recursive: true })
  fs.writeFileSync(path.join(dir, 'scripts', 'maintainer', 'approve-fork-runs.sh'), `#!/usr/bin/env bash
printf '%s\\n' "$@" > "$STUB_ARGS"
echo "PR     AUTHOR           RUNS  CLASS     TITLE"
echo "#101   alice            2     safe      fix: a \`ticked\` title"
for a in "$@"; do [ "$a" != --approve ] || echo "         approval: APPROVED-BY-WORKFLOW"; done
echo "dry run: nothing approved (pass --approve)"
exit ${stubExit}
`)
  const runnerTemp = path.join(dir, 'runner-temp')
  fs.mkdirSync(runnerTemp)
  const summary = path.join(dir, 'summary.md')
  const argsFile = path.join(dir, 'args.txt')
  const r = spawnSync('bash', ['-e', '-c', script], {
    cwd: dir,
    encoding: 'utf8',
    env: {
      PATH: process.env.PATH, HOME: dir, RUNNER_TEMP: runnerTemp, GITHUB_STEP_SUMMARY: summary,
      STUB_ARGS: argsFile, GH_TOKEN: 'ghs_fake', REPO: 'example/agent-deck', GITHUB_EVENT_NAME: event,
      EVENT_NAME: event, FORK_APPROVE_MODE: 'approve', INPUT_APPROVE: 'true', APPROVE: '1', MODE: 'approve',
    },
  })
  const res = {
    status: r.status, stdout: r.stdout, stderr: r.stderr,
    args: fs.existsSync(argsFile) ? fs.readFileSync(argsFile, 'utf8').split('\n').filter(Boolean) : null,
    summary: fs.existsSync(summary) ? fs.readFileSync(summary, 'utf8') : '',
  }
  fs.rmSync(dir, { recursive: true, force: true })
  return res
}

// Text of the workflow with comment lines dropped.
function code() { return read().replace(/^\s*#.*$/gm, '') }

for (const event of ['schedule', 'workflow_dispatch', 'push', 'pull_request']) {
  test(`never approves: ${event} with every old approve switch set runs a plain dry run`, () => {
    const r = runStep({ event })
    assert.equal(r.status, 0, r.stderr + r.stdout)
    assert.ok(r.args, 'approval script was not run')
    assert.deepEqual(r.args, [], `the script must get no arguments, got: ${r.args.join(' ')}`)
    assert.doesNotMatch(r.stdout + r.summary, /APPROVED-BY-WORKFLOW/)
    assert.match(r.summary, /^## Fork CI approval report \(dry run\)$/m)
  })
}

test('the workflow can never pass --approve and has no write permission', () => {
  const { env, script } = reportStep()
  const text = code()
  // No approve flag, no argument list that could carry one, no include. The
  // only place --approve may be written is a single-quoted `echo '...'` line
  // that tells the reader the maintainer command (it executes nothing).
  const literalEcho = l => /^\s*echo '[^']*'\s*$/.test(l)
  const exec = script.split('\n').filter(l => !literalEcho(l)).join('\n')
  assert.doesNotMatch(exec, /--approve|--include|\$\{?args|"\$@"|\$\*/, 'the run step must not build or forward script arguments')
  assert.doesNotMatch(text.split('\n').filter(l => !literalEcho(l)).join('\n'), /--approve/,
    '--approve may appear only in comments and literal echo lines')
  const calls = script.split('\n').filter(l => /approve-fork-runs\.sh/.test(l))
  assert.deepEqual(calls, ['bash scripts/maintainer/approve-fork-runs.sh > "$out" 2>&1 || rc=$?'],
    'the script must be called exactly once, with no arguments')
  // No switch that could turn approval on.
  assert.doesNotMatch(text, /FORK_APPROVE_MODE|vars\.|inputs\./, 'no variable or dispatch input may reach the job')
  assert.deepEqual(Object.keys(env).sort(), ['GH_TOKEN', 'REPO'])
  // Read-only token: no write scope anywhere, and none of the write-all forms.
  assert.doesNotMatch(text, /:\s*write\b/, 'no permission may be write')
  assert.doesNotMatch(text, /write-all|read-all/, 'permissions must be listed one by one')
  assert.doesNotMatch(text, /secrets\./, 'no secret may be referenced')
})

test('summary carries the table, with fork backticks removed, and says approvals run elsewhere', () => {
  const r = runStep({ event: 'schedule' })
  assert.match(r.summary, /#101 {3}alice/)
  assert.ok(!r.summary.includes('`ticked`'), 'backticks from fork text must not reach the markdown summary')
  assert.match(r.summary, /approve-fork-runs\.sh --approve --log/)
  assert.match(r.summary, /maintainer/i)
})

test('workflow commands are off while fork text is printed', () => {
  const r = runStep({ event: 'schedule' })
  const m = r.stdout.match(/^::stop-commands::([0-9a-f]{32})$/m)
  assert.ok(m, 'no ::stop-commands:: with a random token')
  const start = r.stdout.indexOf(m[0])
  const end = r.stdout.indexOf(`::${m[1]}::`)
  const table = r.stdout.indexOf('#101')
  assert.ok(start < table && table < end, 'script output is not inside the stop-commands window')
})

test('a failing script fails the job after writing the summary', () => {
  const r = runStep({ event: 'schedule', stubExit: 1 })
  assert.equal(r.status, 1)
  assert.match(r.summary, /## Fork CI approval report \(dry run\)/)
})

test('env: token and repo come from the expected expressions', () => {
  const { env, script } = reportStep()
  assert.deepEqual(env, {
    GH_TOKEN: '${{ github.token }}',
    REPO: '${{ github.repository }}',
  })
  assert.ok(!script.includes('${{'), 'no ${{ }} expression may appear inside run:')
})

test('triggers: schedule every 30 minutes and a dispatch with no inputs only', () => {
  const text = read()
  const on = block(text, /^on:\s*$/).join('\n')
  assert.match(on, /^ {2}schedule:\s*\n {4}- cron: '7,37 \* \* \* \*'/m)
  assert.match(on, /^ {2}workflow_dispatch: \{\}$/m)
  const triggers = on.split('\n').filter(l => /^ {2}[a-z_]+:/.test(l)).map(l => l.trim().replace(/:.*/, ''))
  assert.deepEqual(triggers, ['schedule', 'workflow_dispatch'])
  assert.doesNotMatch(on, /inputs:/)
  assert.ok(!/pull_request/.test(code().replace(/event is not pull_request/g, '')),
    'pull_request / pull_request_target must not appear outside comments')
})

test('permissions: none at the top, exactly actions, PR and contents read on the job', () => {
  const text = read()
  assert.match(text, /^permissions: \{\}$/m)
  const perms = block(text, /^ {4}permissions:\s*$/).slice(1).map(l => l.replace(/\s+#.*$/, '').trim()).filter(Boolean).sort()
  assert.deepEqual(perms, ['actions: read', 'contents: read', 'pull-requests: read'])
  const jobs = block(text, /^jobs:\s*$/).filter(l => /^ {2}[A-Za-z0-9_-]+:\s*$/.test(l))
  assert.equal(jobs.length, 1, 'one job only')
})

test('checkout: default branch, sparse scripts/maintainer, no persisted credentials, SHA pinned', () => {
  const text = read()
  const uses = text.split('\n').filter(l => /^\s*(-\s+)?uses:/.test(l))
  assert.equal(uses.length, 1)
  assert.match(uses[0], /uses: actions\/checkout@[0-9a-f]{40} # v\d/)
  const step = block(text, /^\s*- name: Check out the approval script/).join('\n')
  // A schedule always runs on the default branch; its payload may have no
  // repository object, so a ref: from github.event.repository would be empty.
  // The job instead refuses a dispatch from any other branch.
  assert.doesNotMatch(step, /^\s*ref:/m, 'checkout must use the triggering ref (default branch)')
  // The full ref is compared: ref_name would also match a tag named like the
  // default branch.
  assert.match(text, /^ {4}if: github\.event_name == 'schedule' \|\| github\.ref == format\('refs\/heads\/\{0\}', github\.event\.repository\.default_branch\)$/m)
  assert.doesNotMatch(code(), /github\.ref_name/, 'compare the full ref, not ref_name')
  assert.match(step, /sparse-checkout: scripts\/maintainer\s*$/m)
  assert.match(step, /persist-credentials: false/)
})

test('one run at a time, never cancelled, 10 minute limit', () => {
  const text = read()
  const conc = block(text, /^concurrency:/).join('\n')
  assert.match(conc, /group: approve-fork-runs/)
  assert.match(conc, /cancel-in-progress: false/)
  assert.match(text, /^ {4}timeout-minutes: 10$/m)
})

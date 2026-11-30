// tests/ci/approve-fork-runs-workflow.test.cjs -- checks for
// .github/workflows/approve-fork-runs.yml.
// Run: node --test tests/ci/approve-fork-runs-workflow.test.cjs
//
// Two halves. The approve step's shell is pulled out of the workflow and run
// with a stub approval script, once per trigger and mode, to prove it approves
// only on (schedule + FORK_APPROVE_MODE=approve) or (dispatch + approve=true)
// and copies the table and every approval JSON line into the job summary.
// Then the trust boundary is checked on the file itself: triggers, token
// permissions, the base-branch sparse checkout, no ${{ }} inside run:.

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

// The approve step: its env: map and its run: | body (dedented).
function approveStep() {
  const step = block(read(), /^\s*- name: List held fork runs/)
  assert.ok(step, 'approve step not found')
  const text = step.join('\n')
  const env = {}
  const envBlock = block(text, /^\s*env:\s*$/) || []
  for (const l of envBlock.slice(1)) {
    const m = l.match(/^\s*([A-Z_]+):\s*(.*)$/)
    if (m) env[m[1]] = m[2].trim()
  }
  const run = block(text, /^\s*run:\s*\|\s*$/)
  assert.ok(run, 'approve step has no run: | block')
  const body = run.slice(1)
  const ind = Math.min(...body.filter(l => l.trim()).map(l => l.match(/^(\s*)/)[1].length))
  return { env, script: body.map(l => l.slice(ind)).join('\n') }
}

// Runs the step's shell in a temp dir with a stub approval script that records
// its argv and, when approving, writes one approval line to --log.
function runStep({ event, mode = '', approveInput = '', stubExit = 0 }) {
  const { script } = approveStep()
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'afr-wf-'))
  fs.mkdirSync(path.join(dir, 'scripts', 'maintainer'), { recursive: true })
  fs.writeFileSync(path.join(dir, 'scripts', 'maintainer', 'approve-fork-runs.sh'), `#!/usr/bin/env bash
printf '%s\\n' "$@" > "$STUB_ARGS"
echo "PR     AUTHOR           RUNS  CLASS     TITLE"
echo "#101   alice            2     safe      fix: a \`ticked\` title"
log=""; approve=0
while [ $# -gt 0 ]; do case "$1" in --log) log="$2"; shift ;; --approve) approve=1 ;; esac; shift; done
if [ "$approve" = 1 ] && [ -n "$log" ]; then
  line='{"time":"2026-11-30T10:00:00Z","pr":101,"run_id":11,"head_sha":"aaa1","head_repo":"alice/agent-deck","workflow":"CI","author":"alice"}'
  echo "$line" >> "$log"; echo "         approval: $line"
fi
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
      STUB_ARGS: argsFile, GH_TOKEN: 'ghs_fake', REPO: 'example/agent-deck',
      EVENT_NAME: event, FORK_APPROVE_MODE: mode, INPUT_APPROVE: approveInput,
    },
  })
  const res = {
    status: r.status, stdout: r.stdout, stderr: r.stderr,
    args: fs.existsSync(argsFile) ? fs.readFileSync(argsFile, 'utf8').trim().split('\n') : null,
    summary: fs.existsSync(summary) ? fs.readFileSync(summary, 'utf8') : '',
  }
  fs.rmSync(dir, { recursive: true, force: true })
  return res
}

const cases = [
  { name: 'schedule without the variable is a dry run', event: 'schedule', approve: false },
  { name: 'schedule with FORK_APPROVE_MODE=approve approves', event: 'schedule', mode: 'approve', approve: true },
  { name: 'schedule with any other variable value is a dry run', event: 'schedule', mode: 'Approve', approve: false },
  { name: 'schedule ignores a dispatch input', event: 'schedule', approveInput: 'true', approve: false },
  { name: 'dispatch with approve=false is a dry run', event: 'workflow_dispatch', approveInput: 'false', mode: 'approve', approve: false },
  { name: 'dispatch with approve=true approves', event: 'workflow_dispatch', approveInput: 'true', approve: true },
  { name: 'any other event is a dry run', event: 'push', mode: 'approve', approveInput: 'true', approve: false },
]
for (const c of cases) {
  test(`mode: ${c.name}`, () => {
    const r = runStep({ event: c.event, mode: c.mode, approveInput: c.approveInput })
    assert.equal(r.status, 0, r.stderr + r.stdout)
    assert.ok(r.args, 'approval script was not run')
    assert.equal(r.args.includes('--approve'), c.approve, `args: ${r.args.join(' ')}`)
    assert.ok(r.args.includes('--log'), 'script not given --log')
    assert.ok(!r.args.includes('--include'), 'workflow must never release SENSITIVE PRs')
    assert.match(r.summary, c.approve ? /^## Fork CI approval: approve$/m : /^## Fork CI approval: dry-run$/m)
  })
}

test('summary carries the table and every approval JSON line', () => {
  const r = runStep({ event: 'workflow_dispatch', approveInput: 'true' })
  assert.match(r.summary, /#101 {3}alice/)
  assert.match(r.summary, /^\{"time":"2026-11-30T10:00:00Z","pr":101,"run_id":11,.*\}$/m)
  assert.ok(!r.summary.includes('`ticked`'), 'backticks from fork text must not reach the markdown summary')
  const dry = runStep({ event: 'schedule' })
  assert.match(dry.summary, /### Approved runs\n\nNone\./)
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
  const r = runStep({ event: 'workflow_dispatch', approveInput: 'true', stubExit: 1 })
  assert.equal(r.status, 1)
  assert.match(r.summary, /## Fork CI approval: approve/)
})

test('env: token, repo and mode inputs come from the expected expressions', () => {
  const { env, script } = approveStep()
  assert.deepEqual(env, {
    GH_TOKEN: '${{ github.token }}',
    REPO: '${{ github.repository }}',
    EVENT_NAME: '${{ github.event_name }}',
    FORK_APPROVE_MODE: '${{ vars.FORK_APPROVE_MODE }}',
    INPUT_APPROVE: '${{ inputs.approve }}',
  })
  assert.ok(!script.includes('${{'), 'no ${{ }} expression may appear inside run:')
})

test('triggers: schedule every 30 minutes and dispatch only', () => {
  const text = read()
  const on = block(text, /^on:\s*$/).join('\n')
  assert.match(on, /^ {2}schedule:\s*\n {4}- cron: '7,37 \* \* \* \*'/m)
  assert.match(on, /^ {2}workflow_dispatch:/m)
  const triggers = on.split('\n').filter(l => /^ {2}[a-z_]+:/.test(l)).map(l => l.trim().replace(/:.*/, ''))
  assert.deepEqual(triggers, ['schedule', 'workflow_dispatch'])
  assert.ok(!/pull_request/.test(text.replace(/^\s*#.*$/gm, '').replace(/event is not pull_request/g, '')),
    'pull_request / pull_request_target must not appear outside comments')
  const input = block(on, /^ {6}approve:/).join('\n')
  assert.match(input, /type: boolean/)
  assert.match(input, /default: false/)
})

test('permissions: none at the top, exactly actions write + PR and contents read on the job', () => {
  const text = read()
  assert.match(text, /^permissions: \{\}$/m)
  const perms = block(text, /^ {4}permissions:\s*$/).slice(1).map(l => l.replace(/\s+#.*$/, '').trim()).filter(Boolean).sort()
  assert.deepEqual(perms, ['actions: write', 'contents: read', 'pull-requests: read'])
  assert.ok(!/secrets\./.test(text.replace(/^\s*#.*$/gm, '')), 'no secret may be referenced')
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
  assert.doesNotMatch(text.replace(/^\s*#.*$/gm, ''), /github\.ref_name/, 'compare the full ref, not ref_name')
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

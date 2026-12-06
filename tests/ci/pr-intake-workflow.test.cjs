// tests/ci/pr-intake-workflow.test.cjs -- behaviour tests for
// .github/workflows/pr-intake.yml.
//
// Run: node --test tests/ci/pr-intake-workflow.test.cjs
//
// The workflow is parsed with Python's YAML parser (python3 + PyYAML, present
// on ubuntu-latest). The github-script body is run as-is with stubbed github,
// context and core objects, and the job `if:` and concurrency group are
// evaluated for real events, so these tests check what the workflow does,
// not how its source text looks.

'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const { execFileSync } = require('node:child_process');

const WORKFLOW = path.join(__dirname, '..', '..', '.github', 'workflows', 'pr-intake.yml');
const MARKER = '<!-- pr-intake-gate -->';

function loadWorkflow() {
  const out = execFileSync('python3', ['-I', '-c', [
    'import json, sys, yaml',
    'wf = yaml.safe_load(open(sys.argv[1]))',
    'if True in wf: wf["on"] = wf.pop(True)',
    'print(json.dumps(wf))',
  ].join('\n'), WORKFLOW], { encoding: 'utf8' });
  return JSON.parse(out);
}

const wf = loadWorkflow();
const job = wf.jobs.intake;

// ---- A small evaluator for the GitHub expressions this workflow uses ----
// Supports property paths, 'string' literals, numbers, true/false/null,
// ==, !=, &&, || and ! with parentheses. Anything else throws, so a new
// construct in the workflow fails the test instead of being misread.
function evalExpr(src, ctx) {
  const toks = [];
  const re = /\s*(?:(\|\||&&|==|!=|!|\(|\))|'((?:[^']|'')*)'|([A-Za-z_][A-Za-z0-9_.\-[\]]*)|(\d+))/y;
  let m;
  re.lastIndex = 0;
  while (re.lastIndex < src.length) {
    if (/^\s*$/.test(src.slice(re.lastIndex))) break;
    const at = re.lastIndex;
    m = re.exec(src);
    if (!m) throw new Error('unsupported expression at ' + at + ': ' + src);
    if (m[1]) toks.push({ op: m[1] });
    else if (m[2] !== undefined) toks.push({ val: m[2].replace(/''/g, "'") });
    else if (m[3]) toks.push({ ident: m[3] });
    else toks.push({ val: Number(m[4]) });
  }
  let i = 0;
  const peek = () => toks[i];
  const take = op => (toks[i] && toks[i].op === op ? (i++, true) : false);
  const lookup = name => {
    if (name === 'true') return true;
    if (name === 'false') return false;
    if (name === 'null') return null;
    let v = ctx;
    for (const part of name.split('.')) {
      if (v === null || v === undefined) return null;
      v = v[part];
    }
    return v === undefined ? null : v;
  };
  const eq = (a, b) => (typeof a === 'string' && typeof b === 'string'
    ? a.toLowerCase() === b.toLowerCase() : a === b);
  function primary() {
    if (take('!')) return !truthy(primary());
    if (take('(')) { const v = or(); if (!take(')')) throw new Error('missing ) in ' + src); return v; }
    const t = toks[i++];
    if (!t) throw new Error('unexpected end of ' + src);
    if ('val' in t) return t.val;
    if (t.ident) return lookup(t.ident);
    throw new Error('unexpected token in ' + src);
  }
  function cmp() {
    let v = primary();
    for (;;) {
      if (take('==')) v = eq(v, primary());
      else if (take('!=')) v = !eq(v, primary());
      else return v;
    }
  }
  function and() { let v = cmp(); while (take('&&')) { const r = cmp(); v = truthy(v) ? r : v; } return v; }
  function or() { let v = and(); while (take('||')) { const r = and(); v = truthy(v) ? v : r; } return v; }
  const truthy = v => !(v === false || v === null || v === 0 || v === '');
  const v = or();
  if (peek()) throw new Error('trailing tokens in ' + src);
  return v;
}
const truthy = v => !(v === false || v === null || v === undefined || v === 0 || v === '');
// A job `if:` without ${{ }} is an expression on its own.
function jobRuns(event) {
  const cond = String(job.if).replace(/^\s*\$\{\{([\s\S]*)\}\}\s*$/, '$1');
  return truthy(evalExpr(cond, event));
}
// A string field: every ${{ expr }} is replaced by its value.
function interpolate(str, event) {
  return String(str).replace(/\$\{\{([\s\S]*?)\}\}/g, (_, e) => {
    const v = evalExpr(e, event);
    return v === null ? '' : String(v);
  });
}
function concurrencyGroup(event) {
  const c = wf.concurrency;
  return interpolate(typeof c === 'string' ? c : c.group, event);
}

function event(action, senderType, extra = {}) {
  return {
    github: {
      event: {
        action,
        sender: { login: senderType === 'Bot' ? 'coderabbitai[bot]' : 'alice', type: senderType },
        pull_request: { number: 7, draft: false, ...extra },
      },
    },
  };
}

test('bot edits of the PR body are skipped', () => {
  assert.equal(jobRuns(event('edited', 'Bot')), false);
});

test('human edits, pushes, opens and reopens still run intake', () => {
  assert.equal(jobRuns(event('edited', 'User')), true);
  assert.equal(jobRuns(event('synchronize', 'User')), true);
  assert.equal(jobRuns(event('synchronize', 'Bot')), true, 'a bot push moves the head sha and must be checked');
  assert.equal(jobRuns(event('opened', 'Bot')), true, 'a bot-opened PR still gets intake');
  assert.equal(jobRuns(event('reopened', 'User')), true);
  assert.equal(jobRuns(event('ready_for_review', 'User')), true);
});

test('drafts are still skipped', () => {
  assert.equal(jobRuns(event('opened', 'User', { draft: true })), false);
});

test('a skipped bot-edit run cannot cancel a real run on the same PR', () => {
  const real = [event('synchronize', 'User'), event('edited', 'User'), event('opened', 'User'), event('synchronize', 'Bot')]
    .map(concurrencyGroup);
  const botEdit = concurrencyGroup(event('edited', 'Bot'));
  for (const g of real) {
    assert.match(g, /^pr-intake-7/);
    assert.notEqual(g, botEdit, 'bot edits must use their own concurrency group');
  }
  assert.equal(new Set(real).size, 1, 'real events keep one shared group so a newer push still cancels an older run');
  assert.match(botEdit, /^pr-intake-7/);
  assert.notEqual(concurrencyGroup(event('edited', 'Bot')), concurrencyGroup({
    github: { event: { action: 'edited', sender: { type: 'Bot' }, pull_request: { number: 8, draft: false } } },
  }), 'the group stays per PR');
});

// ---- The github-script body, run with stubs ----
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
const scriptStep = job.steps.find(s => s.with && typeof s.with.script === 'string');
const script = new AsyncFunction('github', 'context', 'core', 'require', scriptStep.with.script);

const GOOD_BODY = [
  '## What problem does this solve?', 'A problem.',
  '## Why this change', 'A reason.',
  '## User impact', 'Some impact.',
  '## AI disclosure', '- [x] AI-authored',
  '## What actually bothered you', '"Please fix it."',
  '## Checklist', '- [x] Tests',
].join('\n');

async function runIntake(comments) {
  const calls = [];
  const github = {
    paginate: async (fn, args) => { calls.push(['paginate', args]); return comments; },
    rest: {
      issues: {
        listComments: function listComments() {},
        addLabels: async args => { calls.push(['addLabels', args]); },
        removeLabel: async args => { calls.push(['removeLabel', args]); },
        createComment: async args => { calls.push(['createComment', args]); },
        updateComment: async args => { calls.push(['updateComment', args]); },
      },
    },
  };
  const context = {
    repo: { owner: 'o', repo: 'r' },
    payload: {
      pull_request: {
        number: 7, body: GOOD_BODY, author_association: 'CONTRIBUTOR',
        user: { login: 'alice', type: 'User' }, labels: [], draft: false,
      },
    },
  };
  const core = { info() {}, notice() {}, warning() {}, setFailed(m) { throw new Error(m); } };
  await script(github, context, core, require);
  return calls;
}

test('a look-alike bot comment carrying the marker is not edited', async () => {
  const calls = await runIntake([
    { id: 11, body: 'gotcha ' + MARKER, user: { login: 'evil-app[bot]', type: 'Bot' } },
    { id: 12, body: 'gotcha ' + MARKER, user: { login: 'github-actions', type: 'User' } },
  ]);
  assert.equal(calls.filter(c => c[0] === 'updateComment').length, 0, 'must not edit someone else\'s comment');
  const created = calls.filter(c => c[0] === 'createComment');
  assert.equal(created.length, 1, 'posts its own comment instead');
  assert.ok(created[0][1].body.includes(MARKER));
});

test('its own github-actions[bot] comment is updated in place', async () => {
  const calls = await runIntake([
    { id: 11, body: 'gotcha ' + MARKER, user: { login: 'evil-app[bot]', type: 'Bot' } },
    { id: 21, body: 'old ' + MARKER, user: { login: 'github-actions[bot]', type: 'Bot' } },
  ]);
  const updated = calls.filter(c => c[0] === 'updateComment');
  assert.equal(updated.length, 1);
  assert.equal(updated[0][1].comment_id, 21);
  assert.equal(calls.filter(c => c[0] === 'createComment').length, 0);
});

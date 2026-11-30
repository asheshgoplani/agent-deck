// pr-check.mjs: the one PR check, shared by the pull_request_target workflow
// (.github/workflows/pr-check.yml) and the contributor self-check
// (skills/agent-deck/scripts/contributing/self-check.sh). "Passes locally"
// means "passes pr-check" because both run this file.
//
// No dependencies. Pure functions plus a CLI:
//   node .github/scripts/pr-check.mjs check-body <file>   exit 1 when the body would be returned
//   node .github/scripts/pr-check.mjs marker [<file>]     print the gate marker line
//   node .github/scripts/pr-check.mjs classify|write-evidence|check-evidence ...
//                                    the pr-ready kit's helpers (see the pr-ready section)
//
// Security notes:
//   - Everything read from a PR (body, file names, labels typed by outsiders)
//     is data. The comment this file renders never echoes PR text; it uses
//     only our own fixed strings, counts, PR numbers and marker values that
//     pass VALUE_RE.
//   - Marker values are informational only. No label, exemption, path or
//     verdict depends on them.
//   - makeMarker reads only the model field of the local session transcript
//     and copies nothing else (no paths, account, profile, branch or host).
//   - The pr-ready evidence line is a claim the contributor's machine writes.
//     pr-check only checks that it is present, well formed and consistent. It
//     is never used for anything security-relevant and never trusted over real
//     CI: the Go test suite, the fix-PR regression gate and review still run.

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

export const COMMENT_MARKER = '<!-- pr-check -->';
export const HOLD_MARKER = '<!-- pr-check:hold -->';
export const SELF_CHECK_CMD = 'skills/agent-deck/scripts/contributing/self-check.sh --pr-body';
export const VALUE_RE = /^[a-z0-9._-]{1,40}$/;
export const REQUIRED_HEADINGS = [
  'What problem does this solve?',
  'Why this change',
  'User impact',
  'AI disclosure',
  'What actually bothered you',
  'Checklist',
];
export const INTENT = 'What actually bothered you';
export const LABEL_ADVISORY = 'would-return';
export const LABEL_ENFORCE = 'returned';
export const LABEL_HOLD = 'maintainer-review';
export const LABEL_OVERRIDE = 'bad-gate';
export const LABEL_SIZE_OK = 'size-ok';
export const SIZE_MAX_FILES = 50;
export const SIZE_MAX_ADDED = 3000;
export const ADVISORY_CHECK_NAME = 'pr-check (advisory)';
export const BOT_LOGIN = 'github-actions[bot]';

const MARKER_ENUMS = {
  ai: ['human', 'assisted', 'authored'],
  model_src: ['session', 'env', 'reported', 'none'],
  intent: ['yes', 'no'],
};
const MARKER_KEYS = ['ai', 'model', 'model_src', 'tool', 'agent-deck', 'intent'];

// ---------------------------------------------------------------- body parser

// Ported verbatim from .github/workflows/pr-intake.yml so pr-check and intake
// agree on every body. A heading is #, ## or ### at line start; its text is
// compared lowercased with punctuation and emoji dropped. Lines inside ``` or
// ~~~ fences are never headings. A section runs to the next heading of the
// same or a higher level.
export const norm = s => s.toLowerCase().replace(/[^\p{L}\p{N} ]+/gu, ' ').replace(/\s+/g, ' ').trim();
const REQUIRED_KEYS = new Set(REQUIRED_HEADINGS.map(norm));

function parseSections(body) {
  const parsed = [];
  let fence = null;
  for (const line of body.split('\n')) {
    const f = line.match(/^\s{0,3}(`{3,}|~{3,})/);
    if (f) {
      if (!fence) fence = f[1];
      else if (f[1][0] === fence[0] && f[1].length >= fence.length) fence = null;
    }
    const h = !fence && !f && line.match(/^\s{0,3}(#{1,3})(\s*)(.+?)\s*#*\s*$/);
    const key = h ? norm(h[3]) : '';
    if (h && key && (h[2] || REQUIRED_KEYS.has(key))) {
      parsed.push({ level: h[1].length, key, lines: [] });
    } else if (parsed.length) {
      parsed[parsed.length - 1].lines.push(line);
    }
  }
  return parsed;
}

function sectionOf(parsed, heading) {
  const want = norm(heading);
  const i = parsed.findIndex(p => p.key === want);
  if (i < 0) return null;
  const out = [...parsed[i].lines];
  for (let j = i + 1; j < parsed.length && parsed[j].level > parsed[i].level; j++) {
    out.push('#'.repeat(parsed[j].level) + ' ' + parsed[j].key, ...parsed[j].lines);
  }
  const text = out.join('\n');
  return text.trim() ? text : null;
}

export function meaningful(text) {
  if (!text) return false;
  const stripped = text
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/^\s*[-*+]\s*\[[ xX]\]/gm, '')
    .replace(/^#{1,3} .*$/gm, '')
    .trim();
  return stripped.length > 0;
}

function cleanValue(v, key) {
  if (typeof v !== 'string' || !VALUE_RE.test(v)) return null;
  if (MARKER_ENUMS[key] && !MARKER_ENUMS[key].includes(v)) return null;
  return v;
}

// parseMarker returns only allowlisted keys whose values pass VALUE_RE (and
// the enum, for ai/model_src/intent). Anything else is absent. Accepts the
// old 3-field marker and the new 6-field one. Last marker in the body wins.
export function parseMarker(body) {
  const all = [...String(body || '').matchAll(/<!--[ \t]*gate:([^\n]*?)-->/gi)];
  if (!all.length) return null;
  const inner = all[all.length - 1][1];
  const out = {};
  for (const m of inner.matchAll(/(?:^|[ \t])([a-z_-]+)=([^ \t]*)/gi)) {
    const key = m[1].toLowerCase();
    if (!MARKER_KEYS.includes(key) || key in out) continue;
    const v = cleanValue(m[2], key);
    if (v !== null) out[key] = v;
  }
  return out;
}

function modelLineOf(aiSection) {
  if (!aiSection) return { found: false, value: '' };
  const lines = aiSection.split('\n');
  const i = lines.findIndex(l => /model\(s\),?\s*if ai helped/i.test(l));
  if (i < 0) return { found: false, value: '' };
  const strip = s => s.replace(/<!--[\s\S]*?-->/g, '').replace(/[*_`]/g, '').trim();
  let value = strip(lines[i].replace(/^[\s\S]*?if ai helped\s*:?/i, ''));
  if (!value) {
    // A value on the next non-blank line counts, unless that line is another
    // field, a heading or a checkbox.
    for (let j = i + 1; j < lines.length; j++) {
      if (!lines[j].trim()) continue;
      if (/^\s*(\*\*|__|#|[-*+]\s*\[)/.test(lines[j])) break;
      value = strip(lines[j]);
      break;
    }
  }
  return { found: true, value };
}

export function parseBody(rawBody) {
  const body = String(rawBody || '').replace(/\r\n?/g, '\n');
  const parsed = parseSections(body);
  const section = h => sectionOf(parsed, h);
  const missingHeadings = REQUIRED_HEADINGS.filter(h => h !== INTENT && section(h) === null);
  const aiSection = section('AI disclosure') || '';
  const aiBoxes = (aiSection.match(/^\s*[-*+]\s*\[[xX]\]/gm) || []).length;
  let aiKind = null;
  if (aiBoxes === 1) {
    const line = (aiSection.match(/^\s*[-*+]\s*\[[xX]\].*$/m) || [''])[0].toLowerCase();
    if (line.includes('authored')) aiKind = 'authored';
    else if (line.includes('assisted')) aiKind = 'assisted';
    else if (line.includes('human')) aiKind = 'human';
  }
  const intentText = section(INTENT);
  const model = modelLineOf(aiSection);
  return {
    section,
    missingHeadings,
    aiBoxes,
    aiKind,
    intentText,
    intent: meaningful(intentText),
    modelLine: model.value,
    modelLineFound: model.found,
    marker: parseMarker(body),
  };
}

// ---------------------------------------------------------------- rules

function item(id, why, fix) {
  return { id, why, fix: fix + ' Then run `' + SELF_CHECK_CMD + '` and paste the refreshed body.' };
}

// An evidence item: its fix is the pr-ready command, not self-check.
function evidenceItem(id, why) {
  return { id, why, fix: 'Run `' + PR_READY_CMD + '` and paste the refreshed body into the PR description.' };
}

// Body rules only; shared by evaluate() and the check-body CLI.
export function bodyReturns(p) {
  const out = [];
  if (p.missingHeadings.length) {
    out.push(item('headings',
      'The PR body is missing required section' + (p.missingHeadings.length > 1 ? 's' : '') + ' (or they are empty): ' +
        p.missingHeadings.map(h => '`## ' + h + '`').join(', ') + '.',
      'Add each section from .github/PULL_REQUEST_TEMPLATE.md with at least one line under it.'));
  }
  if (p.aiBoxes !== 1 || !p.aiKind) {
    const why = p.aiBoxes === 0 ? 'No AI-disclosure box is ticked.'
      : p.aiBoxes > 1 ? 'More than one AI-disclosure box is ticked.'
      : 'The ticked AI-disclosure box is not one of the template lines.';
    out.push(item('ai-box', why + ' AI PRs are welcome here with equal standing; this is a signal, not a filter.',
      'Under `## AI disclosure`, tick exactly one of Human-written / AI-assisted / AI-authored. The human decides which one.'));
  }
  if (!p.intent) {
    out.push(item('intent', '`## What actually bothered you` is missing or empty.',
      'Write one real sentence of what the human hit or asked for. If an agent opened this PR, quote the human ask.'));
  }
  if ((p.aiKind === 'assisted' || p.aiKind === 'authored') && !p.modelLine) {
    out.push(item('model', 'The AI box says AI helped, but the `Model(s), if AI helped:` line is empty.',
      'Name the model on that line (for example claude-opus-4-x). `unsure` is fine.'));
  }
  return out;
}

const JUNK = [
  [/(^|\/)__pycache__\//, '__pycache__/'],
  [/\.pyc$/, '*.pyc'],
  [/(^|\/)\.DS_Store$/, '.DS_Store'],
  [/\.o$/, '*.o'],
  [/\.exe$/i, '*.exe'],
  [/\.test$/, '*.test'],
  [/(^|\/)coverage\.out$/, 'coverage.out'],
  [/\.profraw$/, '*.profraw'],
  [/\.log$/, '*.log'],
  [/(^|\/)DerivedData\//, 'DerivedData/'],
  [/(^|\/)node_modules\//, 'node_modules/'],
];

const SENSITIVE = [
  [/^\.github\//, '.github/'],
  [/(^|\/)CODEOWNERS$/, 'CODEOWNERS'],
  [/(^|\/)install\.sh$/, 'install.sh'],
  [/^scripts\/release/, 'release scripts'],
  [/^scripts\/changelog-release\.sh$/, 'release scripts'],
  [/(^|\/)\.goreleaser/, 'release scripts'],
  // GNU make reads GNUmakefile, makefile and Makefile, in that order.
  [/(^|\/)(GNUmakefile|makefile|Makefile)$/, 'Makefile'],
];

const isTest = f => /(_test\.go$|(^|\/)tests?\/|(^|\/)__tests__\/|(^|\/)testdata\/|\.(test|spec)\.[a-z0-9]+$|(^|\/)test_[^/]*\.py$|_test\.py$)/i.test(f);
const isDoc = f => /(\.(md|mdx|rst|adoc)$|(^|\/)docs?\/)/i.test(f);

function filesOf(file) {
  return [file && file.filename, file && file.previous_filename].filter(x => typeof x === 'string');
}

export function isFork(pr) {
  const head = pr && pr.head && pr.head.repo && pr.head.repo.full_name;
  const base = pr && pr.base && pr.base.repo && pr.base.repo.full_name;
  // A deleted fork has no head repo: treat it as a fork.
  return !head || !base || head.toLowerCase() !== base.toLowerCase();
}

export function exemptReason(pr) {
  const assoc = (pr && pr.author_association) || '';
  const login = (pr && pr.user && pr.user.login) || '';
  if (['OWNER', 'MEMBER', 'COLLABORATOR'].includes(assoc)) return 'maintainer';
  if ((pr && pr.user && pr.user.type === 'Bot') || login.endsWith('[bot]')) return 'bot';
  if (((pr && pr.labels) || []).some(l => (l && l.name) === LABEL_OVERRIDE)) return LABEL_OVERRIDE;
  return null;
}

// evaluate is pure: everything it needs is passed in.
//   pr               the pull request object (REST shape)
//   files            listed files [{filename, previous_filename, additions, status}]
//   changedFiles     the PR's changed_files count (defaults to pr.changed_files)
//   authorMergedCount merged PRs by the author in this repo. null = unknown
//                    (the search failed or was rate-limited): then GitHub's own
//                    pr.author_association decides. CONTRIBUTOR (has commits
//                    here) gets a note; FIRST_TIME_CONTRIBUTOR, FIRST_TIMER,
//                    NONE or anything else is treated as no merged PR, so an
//                    exhausted search API never lets a huge first PR through.
//   linkedIssues     [{number, labels: [name]}]
//   openPrsSameIssue [{number, issue}] other open PRs linking the same issue
//   mode             'enforce' or advisory (anything else): only the pr-ready
//                    stale-head rule differs (a note in advisory, a return in enforce)
export function evaluate({ pr, files = [], changedFiles, authorMergedCount = null, linkedIssues = [], openPrsSameIssue = [], mode = 'advisory' } = {}) {
  pr = pr || {};
  const parsed = parseBody(pr.body);
  const returns = bodyReturns(parsed);
  const holds = [];
  const notes = [];
  const listed = Array.isArray(files) ? files : [];
  const count = Math.max(Number.isFinite(changedFiles) ? changedFiles : Number(pr.changed_files) || 0, listed.length);
  const truncated = count > listed.length;

  if (truncated) {
    returns.push(item('file-list-truncated',
      'GitHub reports ' + count + ' changed files but lists only ' + listed.length + ', so this check cannot see the whole PR.',
      'Split the PR into smaller PRs, each one problem, so every file can be checked.'));
  }

  const names = listed.flatMap(filesOf);
  const junkKinds = [...new Set(names.flatMap(n => JUNK.filter(([re]) => re.test(n)).map(([, k]) => k)))];
  if (junkKinds.length) {
    const n = names.filter(f => JUNK.some(([re]) => re.test(f))).length;
    returns.push(item('junk-files',
      n + ' generated or binary file' + (n > 1 ? 's are' : ' is') + ' in the diff (' + junkKinds.map(k => '`' + k + '`').join(', ') + ').',
      'Remove them from the branch (`git rm --cached <file>`) and add the pattern to .gitignore.'));
  }

  const added = listed.filter(f => !isTest(f.filename || '') && !isDoc(f.filename || ''))
    .reduce((a, f) => a + (Number(f.additions) || 0), 0);
  const big = count > SIZE_MAX_FILES || added > SIZE_MAX_ADDED;
  if (big) {
    const sizeOk = (linkedIssues || []).some(i => (i.labels || []).some(l => (typeof l === 'string' ? l : l && l.name) === LABEL_SIZE_OK));
    const unknown = authorMergedCount === null || authorMergedCount === undefined || authorMergedCount === '' ||
      !Number.isFinite(Number(authorMergedCount));
    const pastContributor = unknown && pr.author_association === 'CONTRIBUTOR';
    const merged = unknown ? 0 : Number(authorMergedCount);
    const why = 'This PR changes ' + count + ' files and adds ' + added + ' non-test, non-doc lines (limits: ' +
      SIZE_MAX_FILES + ' files, ' + SIZE_MAX_ADDED + ' lines).';
    if (merged > 0 || sizeOk || pastContributor) {
      const reason = sizeOk ? 'a linked issue carries `size-ok`.'
        : merged > 0 ? 'you have merged PRs here.'
        : 'GitHub lists you as an earlier contributor here; a maintainer will judge the size.';
      notes.push({ id: 'size', why: why + ' Not returned: ' + reason });
    } else {
      returns.push(item('size', why + ' For a first PR here that is too large to review well.',
        'Split it into smaller PRs, or open an issue to agree the shape first; a maintainer can label that issue `size-ok`, then link it with `Fixes #<n>`.'));
    }
  }

  if (isFork(pr)) {
    const kinds = [...new Set(names.flatMap(n => SENSITIVE.filter(([re]) => re.test(n)).map(([, k]) => k)))];
    if (truncated) kinds.push('files this check cannot list');
    if (kinds.length) {
      holds.push({ id: 'sensitive-paths', why: 'This PR from a fork changes ' + kinds.map(k => '`' + k + '`').join(', ') +
        '. A maintainer reads these first. Security fixes there are welcome; nothing for you to do.' });
    }
  }

  const dups = [...new Set((openPrsSameIssue || []).map(d => Number(d.number)).filter(n => Number.isInteger(n) && n > 0 && n !== pr.number))];
  if (dups.length) {
    notes.push({ id: 'duplicate-issue', why: 'Another open PR links the same issue: ' + dups.map(n => '#' + n).join(', ') +
      '. Please check you are not duplicating work.' });
  }

  // pr-ready evidence: a claim, checked for presence and consistency only
  // (see the pr-ready section). Never weakens any rule above.
  const exempt = exemptReason(pr);
  const removed = listed.filter(x => x && x.status === 'removed' && typeof x.filename === 'string').map(x => x.filename);
  const ev = evidenceCheck({ body: pr.body, title: pr.title, files: names, removed, headSha: pr.head && pr.head.sha, mode });
  returns.push(...ev.returns);
  if (!exempt) notes.push(...ev.notes);

  const result = { returns, holds, notes, marker: parsed.marker, exempt, aiKind: parsed.aiKind };
  if (exempt) {
    result.exemptReturns = returns;
    result.returns = [];
  }
  return result;
}

// ---------------------------------------------------------------- comment

const EXEMPT_TEXT = {
  maintainer: 'the author is a maintainer of this repo',
  bot: 'the author is a bot',
  [LABEL_OVERRIDE]: 'a maintainer added the `' + LABEL_OVERRIDE + '` label',
};

export function renderComment(result, mode, opts = {}) {
  const enforce = mode === 'enforce';
  const r = result || {};
  const returns = r.returns || [];
  const holds = r.holds || [];
  const notes = r.notes || [];
  const out = [];
  if (opts.exempt) {
    out.push('pr-check does not apply to this PR (' + (EXEMPT_TEXT[opts.exempt] || 'exempt') + '). Nothing for you to fix here.');
  } else if (!returns.length && !holds.length) {
    out.push('Thanks. pr-check is all clear: the PR body and file list pass. A maintainer review comes next.');
  } else if (returns.length) {
    out.push('Thanks for the PR. To the contributor and your agent: pr-check found ' + returns.length +
      ' thing' + (returns.length > 1 ? 's' : '') + ' to fix before review. Nothing is closed; fix them and this check re-runs on every push and edit.');
    if (!enforce) out.push('', '_Advisory week: this will become a required check. For now it only labels `' + LABEL_ADVISORY + '`._');
    out.push('');
    for (const x of returns) out.push('- **' + x.id + '**: ' + x.why + '\n  Fix: ' + x.fix);
    out.push('', 'One command for your agent: `' + SELF_CHECK_CMD + '` (it runs this same check locally).');
    if (returns.some(x => x.id === 'evidence' || x.id === 'evidence-stale')) {
      out.push('Before every push: `' + PR_READY_CMD + '` runs the local checks and the self-review, then writes the evidence into the body. Paste the result.');
    }
  } else {
    out.push('Thanks for the PR. pr-check found nothing for you to fix.');
  }
  if (holds.length) {
    out.push('', 'Held for a maintainer (label `' + LABEL_HOLD + '`):');
    for (const x of holds) out.push('- **' + x.id + '**: ' + x.why);
  }
  if (notes.length) {
    out.push('', 'Notes:');
    for (const x of notes) out.push('- **' + x.id + '**: ' + x.why);
  }
  const m = r.marker;
  if (m && Object.keys(m).length) {
    const vals = MARKER_KEYS.filter(k => m[k] && VALUE_RE.test(m[k])).map(k => k + '=`' + m[k] + '`');
    if (vals.length) out.push('', '<sub>gate marker read: ' + vals.join(' ') + '</sub>');
  }
  if (holds.length) out.push('', HOLD_MARKER);
  out.push('', COMMENT_MARKER);
  return out.join('\n');
}

// ---------------------------------------------------------------- marker

function clean(v) {
  const s = String(v == null ? '' : v).trim().toLowerCase();
  return VALUE_RE.test(s) ? s : null;
}

// The tool field takes only agent-deck's built-in tool names
// (internal/session/builtins.go). A custom tool name, or anything else from
// AGENTDECK_TOOL (a hostname, a path), becomes unsure.
export const KNOWN_TOOLS = ['antigravity', 'claude', 'opencode', 'gemini', 'codex', 'pi', 'omp', 'copilot', 'crush',
  'muse', 'cursor', 'hermes', 'deepseek', 'aider', 'shell', 'kimi'];
export function cleanTool(v) {
  const s = clean(v);
  return s && KNOWN_TOOLS.includes(s) ? s : null;
}

// The model field takes only a recognised model-id form: a known model
// family (optionally with its version, qwen3, gpt-4.1), then up to 8
// -segments, each one of
//   a known model word          opus, sonnet, mini, pro, flash, codex, ...
//   a short version number      4, 4o, 2.5, 3n (1-2 digits, one dot)
//   a letter+number tag         k2, r1, v3.1, a3b, e4b
//   a parameter size            70b, 8x7b
//   a 4-digit or 8-digit date   2411, 20251101
// and never more than 3 bare numbers in a row (no 10-0-0-1) or 12 digits in
// a row. Free words (a hostname, a user name, ip, dev, laptop) are not
// model words, so claude-ip-10-0-0-1, claude-dev or deckbox.local become
// unsure. The same check runs for the transcript and for ANTHROPIC_MODEL.
const MODEL_FAMILIES = ['claude', 'gpt', 'o1', 'o3', 'o4', 'codex', 'gemini', 'gemma', 'deepseek', 'kimi', 'moonshot',
  'glm', 'qwen', 'grok', 'llama', 'mistral', 'mixtral', 'codestral', 'devstral', 'magistral', 'minimax', 'sonnet', 'opus', 'haiku', 'nova', 'phi'];
const MODEL_WORDS = ['opus', 'sonnet', 'haiku', 'instant', 'mini', 'nano', 'pro', 'flash', 'lite', 'turbo', 'preview',
  'codex', 'code', 'coder', 'coding', 'max', 'latest', 'high', 'low', 'medium', 'exp', 'chat', 'instruct', 'reasoner',
  'reasoning', 'thinking', 'fast', 'large', 'small', 'plus', 'ultra', 'air', 'vision', 'vl', 'it', 'base', 'omni',
  'premier', 'micro', 'image', 'audio', 'realtime', 'search', 'oss', 'distill'];
const MODEL_HEAD_RE = new RegExp('^(?:' + MODEL_FAMILIES.join('|') + ')(?:\\d{1,2}(?:\\.\\d{1,2})?)?$');
const MODEL_NUM_RE = /^\d{1,2}(?:\.\d{1,2})?[a-z]?$/;
const MODEL_SEG_RES = [
  MODEL_NUM_RE,
  /^[a-z]\d{1,3}(?:\.\d{1,2})?[a-z]?$/,
  /^\d{1,2}x\d{1,3}b$/,
  /^\d{1,4}[bm]$/,
  /^\d{4}$/,
  /^\d{8}$/,
];
export function cleanModel(v) {
  const s = clean(v);
  if (!s || /\d{12}/.test(s)) return null;
  const [head, ...segs] = s.split('-');
  if (!MODEL_HEAD_RE.test(head) || segs.length > 8) return null;
  let run = 0;
  for (const seg of segs) {
    if (MODEL_WORDS.includes(seg)) { run = 0; continue; }
    if (!MODEL_SEG_RES.some(re => re.test(seg))) return null;
    run = /^\d{1,2}$/.test(seg) ? run + 1 : 0;
    if (run > 3) return null;
  }
  return s;
}

// reduceModelId turns ANTHROPIC_MODEL values into a bare model id:
//   arn:aws:bedrock:<region>:<account>:inference-profile/us.anthropic.claude-x-v1:0 -> claude-x
//   us.anthropic.claude-x-v1:0 -> claude-x;  claude-opus-4-6[1m] -> claude-opus-4-6
// Anything else that is not a plain allowlisted id becomes null (unsure).
export function reduceModelId(raw) {
  let s = String(raw == null ? '' : raw).trim().toLowerCase();
  if (!s || /[\s\n]/.test(s)) return null;
  if (s.startsWith('arn:')) {
    const m = s.match(/^arn:[a-z0-9-]+:bedrock:[a-z0-9-]*:[0-9]*:(inference-profile|foundation-model)\/([^/]+)$/);
    if (!m) return null;
    s = m[2];
  }
  s = s.replace(/\[[^\]]*\]$/, '');
  s = s.replace(/^(us|eu|apac|global|us-gov|jp|au|ca|ap)\./, '');
  s = s.replace(/^anthropic\./, '');
  s = s.replace(/-v\d+(:\d+)?$/, '').replace(/:\d+$/, '');
  if (/\d{12}/.test(s)) return null; // never an account-number-shaped value
  return cleanModel(s);
}

// lastModelInFile reads a JSONL transcript backwards in 64 KiB chunks and
// returns the model of the last assistant message that passes cleanModel. It
// never loads the whole file (transcripts can be hundreds of MB).
const CHUNK = 64 * 1024;
function lastModelInFile(file) {
  let fd;
  try { fd = fs.openSync(file, 'r'); } catch { return undefined; }
  try {
    let pos = fs.fstatSync(fd).size;
    let tail = Buffer.alloc(0); // bytes after the last newline seen so far
    const check = line => {
      if (!line.includes('"assistant"')) return null;
      let rec;
      try { rec = JSON.parse(line); } catch { return null; }
      if (!rec || rec.type !== 'assistant' || !rec.message || typeof rec.message.model !== 'string') return null;
      return cleanModel(rec.message.model); // skips "<synthetic>" and other non-model values
    };
    while (pos > 0) {
      const n = Math.min(CHUNK, pos);
      pos -= n;
      const buf = Buffer.alloc(n);
      fs.readSync(fd, buf, 0, n, pos);
      let data = Buffer.concat([buf, tail]);
      let nl = data.lastIndexOf(0x0a);
      while (nl >= 0) {
        const v = check(data.subarray(nl + 1).toString('utf8'));
        if (v) return v;
        data = data.subarray(0, nl);
        nl = data.lastIndexOf(0x0a);
      }
      tail = data;
    }
    return check(tail.toString('utf8')) || null;
  } catch { return null; } finally { fs.closeSync(fd); }
}

function modelFromTranscript(env, home) {
  const sid = String(env.CLAUDE_SESSION_ID || '');
  if (!/^[A-Za-z0-9_-]{1,100}$/.test(sid)) return null;
  const base = env.CLAUDE_CONFIG_DIR || path.join(home || os.homedir(), '.claude');
  const projects = path.join(base, 'projects');
  let dirs;
  try { dirs = fs.readdirSync(projects, { withFileTypes: true }); } catch { return null; }
  for (const d of dirs) {
    if (!d.isDirectory()) continue;
    const v = lastModelInFile(path.join(projects, d.name, sid + '.jsonl'));
    if (v === undefined) continue; // no transcript in this project dir
    return v;
  }
  return null;
}

export function parseAgentDeckVersion(out) {
  // x.y.z plus only a pre-release tag of a known shape; any other suffix (a
  // build host, a git describe) is dropped.
  const m = String(out == null ? '' : out).match(/\bv?(\d+\.\d+\.\d+(?:-(?:rc|alpha|beta|dev|pre)(?:\.?\d+)?(?![0-9a-z]))?)/i);
  return (m && clean(m[1])) || 'unsure';
}

// makeMarker(env, opts) builds the marker line locally.
//   opts.agentDeckVersionOutput  stdout of `agent-deck --version`
//   opts.ai                      human|assisted|authored from the body's ticked box
//   opts.intent                  boolean: the intent section has content
//   opts.home                    home dir (tests)
export function makeMarker(env = {}, opts = {}) {
  let model = modelFromTranscript(env, opts.home);
  let src = model ? 'session' : null;
  if (!model && env.ANTHROPIC_MODEL) {
    model = reduceModelId(env.ANTHROPIC_MODEL);
    if (model) src = 'env';
  }
  if (!model) { model = 'unsure'; src = 'none'; }
  const tool = cleanTool(env.AGENTDECK_TOOL) || 'unsure';
  const ad = parseAgentDeckVersion(opts.agentDeckVersionOutput);
  const intent = opts.intent ? 'yes' : 'no';
  const fields = { model, model_src: src, tool, 'agent-deck': ad, intent };
  // ai is human|assisted|authored or left out (no box ticked yet): never a
  // value outside its enum.
  if (MARKER_ENUMS.ai.includes(opts.ai)) fields.ai = opts.ai;
  for (const k of Object.keys(fields)) if (!VALUE_RE.test(fields[k])) fields[k] = 'unsure';
  return '<!-- gate:' + MARKER_KEYS.filter(k => k in fields).map(k => k + '=' + fields[k]).join(' ') + ' -->';
}

// capturedModelTool: the model and tool exactly as the gate marker captures
// them (same sources, same allowlists), for the pr-ready evidence line.
export function capturedModelTool(env = {}, opts = {}) {
  const m = parseMarker(makeMarker(env, opts)) || {};
  return { model: m.model || 'unsure', tool: m.tool || 'unsure' };
}

// ---------------------------------------------------------------- pr-ready evidence
//
// `make pr-ready PR_BODY=<file>` (skills/agent-deck/scripts/contributing/pr-ready.sh)
// runs the contributor's local checks and writes, under `## Evidence`, a visible
// `### pr-ready evidence` list plus one hidden machine line:
//
//   <!-- pr-ready:v1 head=<sha> base=<sha> steps=build:pass,vet:pass,lint:skipped,tests:pass,docs:pass,redtest:na,selfreview:ready model=<id> tool=<name> -->
//
// TRUST: this line is a claim by the contributor. pr-check checks that it is
// present, well formed and consistent with the PR (head sha, fix or not, Go or
// web changes), so a PR arrives properly made. It is never used for anything
// security-relevant, never trusted over real CI, and never skips a check: the
// Go suite, the fix-PR regression gate and review run regardless.

export const PR_READY_CMD = 'make pr-ready PR_BODY=<file>';
export const EVIDENCE_HEADING = 'pr-ready evidence';
export const EVIDENCE_STEPS = ['build', 'vet', 'lint', 'tests', 'docs', 'redtest', 'selfreview'];
const STEP_STATES = {
  build: ['pass', 'fail', 'skipped', 'na'],
  vet: ['pass', 'fail', 'skipped', 'na'],
  lint: ['pass', 'fail', 'skipped', 'na'],
  tests: ['pass', 'fail', 'skipped', 'na'],
  docs: ['pass', 'fail', 'skipped'],
  redtest: ['pass', 'fail', 'skipped', 'na'],
  selfreview: ['ready', 'not-ready', 'missing'],
};
const EVIDENCE_KEYS = ['head', 'base', 'steps', 'model', 'tool'];
export const EVIDENCE_VALUE_RE = /^[a-z0-9._:,-]{1,200}$/;
const SHA_RE = /^[0-9a-f]{40}$/;

// The fix classifier pr-ready and pr-check share: the title starts with fix,
// bugfix or hotfix (the fix-PR regression gate's title rule), or the body says
// `Fixes #N` / `Fixed #N` / `Fix #N`.
const FIX_TITLE_RE = /^\s*(bug|hot)?fix\b/i;
// Whitespace runs are bounded so a long run cannot make the match quadratic.
const FIXES_RE = /\bfix(?:e[sd])?\s{0,16}:?\s{1,16}#\d{1,7}\b/i;
export function isFixPr(title, body) {
  return FIX_TITLE_RE.test(String(title || '')) || FIXES_RE.test(String(body || ''));
}

const isGo = f => /\.go$/.test(f);
const isWeb = f => /^(internal\/web|tests\/web)\//.test(f);
// Docs or CI only: the fix-PR regression gate asks such a fix for no test.
const isDocOrCi = f => isDoc(f) || /^\.github\//.test(f) || /^LICENSE$/.test(f);

// classify says which pr-ready steps a PR must pass, from its title, body and
// changed file names. Shared by pr-ready.sh (classify CLI) and evaluate().
// removed: the names the PR deletes. A PR that only deletes Go files must still
// build, but has no Go package left to vet or test (the kit records na).
export function classify({ title = '', body = '', files = [], removed = [] } = {}) {
  const names = files.filter(x => typeof x === 'string' && x);
  const gone = new Set((removed || []).filter(x => typeof x === 'string'));
  const fix = isFixPr(title, body);
  const go = names.some(isGo);
  const goLive = names.some(x => isGo(x) && !gone.has(x));
  const web = names.some(isWeb);
  const docOnly = names.length > 0 && names.every(isDocOrCi);
  return {
    fix,
    go,
    goLive,
    web,
    tests: goLive || web ? 'required' : 'na',
    redtest: fix && !docOnly ? 'required' : 'na',
  };
}

// parseEvidence reads the LAST pr-ready line. Returns null when there is none,
// { ok: false, why } when it is malformed (why is one of our fixed strings,
// never PR text), or { ok: true, head, base, steps, model, tool }.
// Lines inside ``` or ~~~ fences are examples and never count.
export function parseEvidence(body) {
  const all = [];
  for (const l of unfencedLines(body)) {
    for (const m of l.matchAll(/<!--[ \t]*pr-ready:([^\n]*?)-->/gi)) all.push(m);
  }
  if (!all.length) return null;
  const bad = why => ({ ok: false, why });
  const tokens = all[all.length - 1][1].trim().split(/[ \t]+/);
  if (tokens.shift() !== 'v1') return bad('it is not a `pr-ready:v1` line');
  const kv = {};
  for (const t of tokens) {
    const m = t.match(/^([a-z]+)=(.*)$/);
    if (!m || !EVIDENCE_KEYS.includes(m[1]) || m[1] in kv) return bad('it has an unknown or repeated field');
    if (!EVIDENCE_VALUE_RE.test(m[2])) return bad('a field value is not allowed');
    kv[m[1]] = m[2];
  }
  for (const k of EVIDENCE_KEYS) if (!(k in kv)) return bad('a field is missing');
  if (!SHA_RE.test(kv.head) || !SHA_RE.test(kv.base)) return bad('head or base is not a full commit sha');
  const steps = {};
  for (const pair of kv.steps.split(',')) {
    const [name, state, extra] = pair.split(':');
    if (extra !== undefined || !Object.hasOwn(STEP_STATES, name) || Object.hasOwn(steps, name) || !STEP_STATES[name].includes(state)) {
      return bad('the steps list is malformed');
    }
    steps[name] = state;
  }
  if (EVIDENCE_STEPS.some(n => !Object.hasOwn(steps, n))) return bad('a step is missing');
  const model = kv.model === 'unsure' ? 'unsure' : cleanModel(kv.model);
  const tool = kv.tool === 'unsure' ? 'unsure' : cleanTool(kv.tool);
  if (!model || !tool) return bad('model or tool is not an allowed value');
  return { ok: true, head: kv.head, base: kv.base, steps, model, tool };
}

// unfencedLines: the body's lines outside ``` and ~~~ code fences (the same
// fence rule parseBody uses for headings).
function unfencedLines(body) {
  const out = [];
  let fence = null;
  for (const l of String(body || '').replace(/\r\n?/g, '\n').split('\n')) {
    const f = l.match(/^\s{0,3}(`{3,}|~{3,})/);
    if (f) {
      if (!fence) fence = f[1];
      else if (f[1][0] === fence[0] && f[1].length >= fence.length) fence = null;
      continue;
    }
    if (!fence) out.push(l);
  }
  return out;
}

// evidenceCheck: the pr-ready rules. returns go back to the contributor;
// notes are information. mode 'enforce' turns a stale head into a return.
export function evidenceCheck({ body, title, files = [], removed = [], headSha, mode = 'advisory' } = {}) {
  const returns = [];
  const notes = [];
  const ev = parseEvidence(body);
  if (!ev) {
    returns.push(evidenceItem('evidence', 'The PR body has no pr-ready evidence. `make pr-ready` runs our local checks and a self-review with your agent, then writes the evidence under `## Evidence`.'));
    return { returns, notes, evidence: ev };
  }
  if (!ev.ok) {
    returns.push(evidenceItem('evidence', 'The pr-ready evidence line is malformed: ' + ev.why + '. Do not edit it by hand.'));
    return { returns, notes, evidence: ev };
  }
  const c = classify({ title, body, files, removed });
  const s = ev.steps;
  const problems = [];
  const failed = EVIDENCE_STEPS.filter(n => s[n] === 'fail');
  if (failed.length) problems.push('these steps failed: ' + failed.join(', '));
  if (c.goLive && (s.build !== 'pass' || s.vet !== 'pass')) problems.push('the PR changes Go code, so build and vet must pass');
  else if (c.go && s.build !== 'pass') problems.push('the PR deletes Go files, so build must pass');
  if (s.docs !== 'pass') problems.push('docs did not pass');
  if (c.tests === 'required' && s.tests !== 'pass') {
    problems.push('the PR changes ' + (c.goLive ? 'Go' : 'web') + ' code, so tests must pass (Go tests run in a container: install docker and re-run)');
  }
  if (c.redtest === 'required' && s.redtest !== 'pass') problems.push('this is a fix PR, so a red test must fail on the base and pass here (redtest)');
  if (s.selfreview !== 'ready') problems.push('the self-review with your agent is ' + s.selfreview + ' (it must end `Verdict: ready`)');
  if (problems.length) {
    returns.push(evidenceItem('evidence', 'The pr-ready evidence is not complete: ' + problems.join('; ') + '.'));
  }
  const head = String(headSha || '').toLowerCase();
  if (SHA_RE.test(head) && ev.head !== head) {
    const why = 'The pr-ready evidence is from an older commit than the PR head. Re-run make pr-ready on the current head.';
    if (mode === 'enforce') returns.push(evidenceItem('evidence-stale', why));
    else notes.push({ id: 'evidence-stale', why: why + ' This becomes a return when pr-check is enforced.' });
  }
  return { returns, notes, evidence: ev };
}

// Visible text in the block. pr-ready.sh passes only our own fixed strings,
// repo-relative paths and test names here. As a second line of defence a
// value is replaced with "(not shown)" when it has a character outside a small
// set, an absolute, home, drive or scheme path (/x, ~/x, c:/x, c:\x, file:/x),
// a ../ step or an IPv4 address. A bare host name cannot be told apart from a
// file name (doc-links.test.cjs), so that rests on the kit never passing one.
const VISIBLE_RE = /^[A-Za-z0-9 ._:/=,+()'-]{0,240}$/;
function visible(v) {
  const s = String(v == null ? '' : v).replace(/\s+/g, ' ').trim();
  if (!VISIBLE_RE.test(s) || /(^|[\s(=,'])[/~]/.test(s) || /\.\.\//.test(s) ||
      /[A-Za-z]:[/\\]/.test(s) || /\b\d{1,3}(\.\d{1,3}){3}\b/.test(s)) return '(not shown)';
  return s;
}

const STATUS_WORD = { pass: 'pass', fail: 'FAIL', skipped: 'skipped', na: 'n/a', ready: 'ready', 'not-ready': 'not ready', missing: 'missing' };

// renderEvidence builds the visible block and the machine line from pr-ready's
// results ([{ name, status, secs, cmd, reason }]). Unknown step names or states
// are dropped; a missing step is recorded as fail (or missing for selfreview).
export function renderEvidence(results, { head, base, model, tool } = {}) {
  const by = {};
  for (const r of results || []) {
    if (r && Object.hasOwn(STEP_STATES, r.name) && STEP_STATES[r.name].includes(r.status) && !Object.hasOwn(by, r.name)) by[r.name] = r;
  }
  const lines = ['### ' + EVIDENCE_HEADING, ''];
  const steps = [];
  for (const n of EVIDENCE_STEPS) {
    const r = by[n] || { name: n, status: n === 'selfreview' ? 'missing' : 'fail', reason: 'not run' };
    steps.push(n + ':' + r.status);
    const secs = r.secs !== undefined && r.secs !== '' && /^\d{1,6}$/.test(String(r.secs)) ? ' (' + Number(r.secs) + 's)' : '';
    const cmd = r.cmd ? ' `' + visible(r.cmd) + '`' : '';
    const reason = r.reason ? ': ' + visible(r.reason) : '';
    lines.push('- ' + n + cmd + ': **' + STATUS_WORD[r.status] + '**' + secs + reason);
  }
  const m = model === 'unsure' ? 'unsure' : (cleanModel(model) || 'unsure');
  const t = tool === 'unsure' ? 'unsure' : (cleanTool(tool) || 'unsure');
  lines.push('- run by: model `' + m + '`, tool `' + t + '` (captured by pr-ready, not typed)');
  const h = SHA_RE.test(String(head)) ? head : '0'.repeat(40);
  const b = SHA_RE.test(String(base)) ? base : '0'.repeat(40);
  const machine = '<!-- pr-ready:v1 head=' + h + ' base=' + b + ' steps=' + steps.join(',') + ' model=' + m + ' tool=' + t + ' -->';
  lines.push('', machine);
  return { block: lines.join('\n'), machine };
}

// writeEvidence puts the block under `## Evidence`, replacing an earlier block
// and any stray pr-ready line. With no `## Evidence` section it adds one before
// `## AI disclosure` (or at the end).
export function writeEvidence(rawBody, block) {
  const lines = String(rawBody || '').replace(/\r\n?/g, '\n').split('\n');
  const out = [];
  let skipping = false;
  let fence = null;
  const blockHeading = new RegExp('^\\s{0,3}#{1,3}\\s*' + EVIDENCE_HEADING + '\\s*$', 'i');
  const machine = /^\s*<!--[ \t]*pr-ready:/i;
  for (const l of lines) {
    // Fenced code (an example) is kept as is.
    const f = !skipping && l.match(/^\s{0,3}(`{3,}|~{3,})/);
    if (f) {
      if (!fence) fence = f[1];
      else if (f[1][0] === fence[0] && f[1].length >= fence.length) fence = null;
      out.push(l);
      continue;
    }
    if (fence) { out.push(l); continue; }
    if (blockHeading.test(l)) { skipping = true; continue; }
    if (skipping) {
      if (machine.test(l)) { skipping = false; continue; }
      if (/^\s{0,3}#{1,3}\s/.test(l)) skipping = false; else continue;
    }
    if (machine.test(l)) continue;
    out.push(l);
  }
  const isH2 = l => /^\s{0,3}##?\s/.test(l);
  let ev = out.findIndex(l => /^\s{0,3}##\s*Evidence\s*$/i.test(l));
  if (ev < 0) {
    let at = out.findIndex(l => /^\s{0,3}##\s*AI disclosure\s*$/i.test(l));
    if (at < 0) at = out.length;
    out.splice(at, 0, '## Evidence', '');
    ev = at;
  }
  let end = out.findIndex((l, i) => i > ev && isH2(l));
  if (end < 0) end = out.length;
  while (end > ev + 1 && !out[end - 1].trim()) end--;
  out.splice(end, 0, '', block, '');
  return out.join('\n').replace(/\n{3,}/g, '\n\n').replace(/^\n+/, '');
}

// ---------------------------------------------------------------- workflow

const CLOSING_RE = /\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s{0,16}:?\s{1,16}#(\d{1,7})\b/gi;
export function closingRefs(body) {
  return [...new Set([...String(body || '').matchAll(CLOSING_RE)].map(m => Number(m[1])))].slice(0, 10);
}

// run is the github-script entry point of .github/workflows/pr-check.yml.
// It reads fresh PR data via the API (the event payload can be stale when
// runs overlap), never PR code.
export async function run({ github, context, core, mode: rawMode }) {
  const mode = rawMode === 'enforce' ? 'enforce' : 'advisory';
  const { owner, repo } = context.repo;
  const number = context.payload.pull_request.number;
  const { data: pr } = await github.rest.pulls.get({ owner, repo, pull_number: number });
  if (pr.draft) { core.info('draft PR: not checked'); return { skipped: 'draft' }; }

  const files = await github.paginate(github.rest.pulls.listFiles, { owner, repo, pull_number: number, per_page: 100 });
  const exempt = exemptReason(pr);

  let authorMergedCount = null;
  const linkedIssues = [];
  const openPrsSameIssue = [];
  if (!exempt) {
    const login = (pr.user && pr.user.login) || '';
    // GitHub logins, including enterprise-managed ones (name_shortcode). Any
    // other shape is never put in a query; the count stays unknown (a note).
    if (/^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$/.test(login)) {
      // Tried twice. If both fail, evaluate() falls back to the PR's
      // author_association (see its comment): never a free pass for size.
      const q = ['is:pr', 'is:merged', 'author:' + login, 'repo:' + owner + '/' + repo].join(' ');
      for (let attempt = 1; attempt <= 2 && authorMergedCount === null; attempt++) {
        try {
          const { data } = await github.rest.search.issuesAndPullRequests({ q, per_page: 1 });
          const n = Number(data && data.total_count);
          if (data && data.total_count !== null && data.total_count !== undefined && Number.isFinite(n) && n >= 0) authorMergedCount = n;
          else core.warning('merged-PR search returned no count (attempt ' + attempt + ')');
        } catch (e) { core.warning('merged-PR search failed (attempt ' + attempt + '): ' + e.message); }
      }
    }
    const nums = new Set(closingRefs(pr.body));
    try {
      const g = await github.graphql(
        'query($owner:String!,$repo:String!,$n:Int!){repository(owner:$owner,name:$repo){pullRequest(number:$n){closingIssuesReferences(first:10){nodes{number repository{nameWithOwner} labels(first:50){nodes{name}}}}}}}',
        { owner, repo, n: number });
      const self = (owner + '/' + repo).toLowerCase();
      for (const node of g.repository.pullRequest.closingIssuesReferences.nodes || []) {
        // Only issues of this repo count: a size-ok label on an issue in the
        // author's own repo (linked with Fixes other/repo#N) means nothing here.
        const where = node && node.repository && node.repository.nameWithOwner;
        if (typeof where !== 'string' || where.toLowerCase() !== self) continue;
        nums.delete(node.number);
        linkedIssues.push({ number: node.number, labels: (node.labels.nodes || []).map(l => l.name) });
      }
    } catch (e) { core.warning('closing-issue lookup failed: ' + e.message); }
    for (const n of nums) {
      try {
        const { data: issue } = await github.rest.issues.get({ owner, repo, issue_number: n });
        if (!issue.pull_request) linkedIssues.push({ number: n, labels: (issue.labels || []).map(l => (typeof l === 'string' ? l : l.name)) });
      } catch (e) { core.info('linked issue #' + n + ' not readable: ' + e.message); }
    }
    if (linkedIssues.length) {
      const want = new Set(linkedIssues.map(i => i.number));
      const open = await github.paginate(github.rest.pulls.list, { owner, repo, state: 'open', per_page: 100 });
      for (const other of open) {
        if (other.number === number) continue;
        for (const n of closingRefs(other.body)) if (want.has(n)) openPrsSameIssue.push({ number: other.number, issue: n });
      }
    }
  }

  const result = evaluate({ pr, files, changedFiles: pr.changed_files, authorMergedCount, linkedIssues, openPrsSameIssue, mode });
  const current = new Set((pr.labels || []).map(l => l.name));
  const addLabel = async name => {
    if (current.has(name)) return;
    try { await github.rest.issues.addLabels({ owner, repo, issue_number: number, labels: [name] }); }
    catch (e) { core.warning('addLabel ' + name + ': ' + e.message); }
  };
  const dropLabel = async name => {
    if (!current.has(name)) return;
    try { await github.rest.issues.removeLabel({ owner, repo, issue_number: number, name }); }
    catch (e) { core.warning('removeLabel ' + name + ': ' + e.message); }
  };

  const findComment = async () => {
    const all = await github.paginate(github.rest.issues.listComments, { owner, repo, issue_number: number, per_page: 100 });
    return all.find(c => c.user && c.user.login === BOT_LOGIN && (c.body || '').includes(COMMENT_MARKER));
  };
  const mine = await findComment();
  const upsert = async (body, createIfMissing) => {
    if (mine) {
      if (mine.body === body) { core.info('comment unchanged'); return 'unchanged'; }
      await github.rest.issues.updateComment({ owner, repo, comment_id: mine.id, body });
      return 'updated';
    }
    if (!createIfMissing) return 'none';
    await github.rest.issues.createComment({ owner, repo, issue_number: number, body });
    return 'created';
  };

  // maintainer-review: added for a hold. Removed when the hold no longer
  // applies, but only when pr-check itself put it there (its last comment
  // carries HOLD_MARKER); a label a maintainer added by hand stays.
  if (result.holds.length) await addLabel(LABEL_HOLD);
  else if (mine && (mine.body || '').includes(HOLD_MARKER)) await dropLabel(LABEL_HOLD);

  if (exempt) {
    await dropLabel(LABEL_ADVISORY);
    await dropLabel(LABEL_ENFORCE);
    const ids = (result.exemptReturns || []).map(x => x.id);
    core.notice('pr-check exempt (' + exempt + '): ' + (ids.length ? 'would return: ' + ids.join(', ') : 'clear'));
    // An earlier "things to fix" comment must not stay up: rewrite it to say
    // pr-check does not apply. A new comment is created only for a hold (a
    // fork PR with bad-gate touching sensitive paths): it carries HOLD_MARKER,
    // so the maintainer-review label can be removed when the hold goes away.
    const comment = await upsert(renderComment({ ...result, returns: [] }, mode, { exempt }), result.holds.length > 0);
    return { mode, result, exempt, comment };
  }

  const returned = result.returns.length > 0;
  const onLabel = mode === 'enforce' ? LABEL_ENFORCE : LABEL_ADVISORY;
  const offLabel = mode === 'enforce' ? LABEL_ADVISORY : LABEL_ENFORCE;
  await dropLabel(offLabel);
  if (returned) await addLabel(onLabel); else await dropLabel(onLabel);

  const body = renderComment(result, mode);
  const needsComment = returned || result.holds.length > 0 || result.notes.length > 0;
  const comment = await upsert(body, needsComment);

  const ids = result.returns.map(x => x.id);
  if (mode === 'advisory') {
    const summary = returned
      ? 'Would return this PR (advisory week, nothing enforced):\n' + result.returns.map(x => '- ' + x.id + ': ' + x.why).join('\n')
      : 'Would not return this PR.';
    try {
      await github.rest.checks.create({
        owner, repo, name: ADVISORY_CHECK_NAME, head_sha: pr.head.sha, status: 'completed', conclusion: 'neutral',
        output: { title: returned ? 'Would return: ' + ids.join(', ') : 'Would not return', summary },
      });
    } catch (e) { core.warning('advisory check run: ' + e.message); }
    core.info('pr-check advisory: ' + (returned ? 'would return: ' + ids.join(', ') : 'clear'));
  } else if (returned) {
    core.setFailed('pr-check returned this PR: ' + ids.join(', ') + '. See the pr-check comment for the fix.');
  } else {
    core.info('pr-check: clear');
  }
  return { mode, result, comment };
}

// ---------------------------------------------------------------- CLI

function agentDeckVersion() {
  try {
    return execFileSync('agent-deck', ['--version'], { encoding: 'utf8', timeout: 5000, stdio: ['ignore', 'pipe', 'ignore'] });
  } catch { return ''; }
}

export function cli(argv, { env = process.env, stdout = s => process.stdout.write(s), stderr = s => process.stderr.write(s) } = {}) {
  const [cmd, file] = argv;
  if (cmd === 'check-body') {
    if (!file) { stderr('usage: pr-check.mjs check-body <file>\n'); return 2; }
    let body;
    try { body = fs.readFileSync(file, 'utf8'); } catch (e) { stderr('cannot read ' + file + ': ' + e.code + '\n'); return 2; }
    const parsed = parseBody(body);
    const rets = bodyReturns(parsed);
    const failed = new Set(rets.map(r => r.id));
    // The ticked box kind, for self-check's marker/box agreement lint.
    if (MARKER_ENUMS.ai.includes(parsed.aiKind)) stdout('ai ' + parsed.aiKind + '\n');
    for (const id of ['headings', 'ai-box', 'intent', 'model']) if (!failed.has(id)) stdout('ok ' + id + '\n');
    for (const r of rets) stdout('return ' + r.id + ' ' + r.why + ' Fix: ' + r.fix + '\n');
    return rets.length ? 1 : 0;
  }
  if (cmd === 'marker') {
    let ai, intent = false;
    if (file) {
      try {
        const p = parseBody(fs.readFileSync(file, 'utf8'));
        ai = p.aiKind; intent = p.intent;
      } catch (e) { stderr('cannot read ' + file + ': ' + e.code + '\n'); return 2; }
    }
    stdout(makeMarker(env, { agentDeckVersionOutput: agentDeckVersion(), ai, intent }) + '\n');
    return 0;
  }
  if (cmd === 'classify' || cmd === 'write-evidence' || cmd === 'check-evidence') return prReadyCli(argv, { env, stdout, stderr });
  stderr('usage: pr-check.mjs check-body <file> | marker [<body-file>] | classify | write-evidence | check-evidence\n');
  return 2;
}

// The pr-ready helpers (skills/agent-deck/scripts/contributing/pr-ready.sh):
//   classify --title T [--body-file F] [--files-from F] [--removed-from F]
//       prints fix, go, web (yes|no) and tests, redtest (required|na)
//   write-evidence <body-file> <results.tsv> --head SHA --base SHA
//       results.tsv rows: name<TAB>status<TAB>secs<TAB>command<TAB>reason.
//       Writes the block under ## Evidence (creating the file when missing)
//       and prints the machine line. Model and tool come from the environment
//       through the gate marker's capture and allowlists.
//   check-evidence <body-file> [--head SHA] [--title T] [--files-from F] [--removed-from F] [--mode advisory|enforce]
//       --removed-from lists the deleted names (a PR that only deletes Go
//       files needs build, not vet or tests).
//       the server's evidence rules: prints `return <id> <why>` and
//       `note <id> <why>` lines, or `ok evidence`; exit 1 when returned.
function prReadyCli(argv, { env, stdout, stderr }) {
  const [cmd, ...rest] = argv;
  const pos = [];
  const opt = {};
  for (let i = 0; i < rest.length; i++) {
    const a = rest[i];
    if (/^--(title|body-file|files-from|removed-from|head|base|mode)$/.test(a)) {
      if (i + 1 >= rest.length) { stderr(a + ' needs a value\n'); return 2; }
      opt[a.slice(2)] = rest[++i];
    } else if (a.startsWith('--')) { stderr('unknown option ' + a + '\n'); return 2; } else pos.push(a);
  }
  const read = (f, missingOk) => {
    try { return fs.readFileSync(f, 'utf8'); } catch (e) {
      if (missingOk && e.code === 'ENOENT') return '';
      throw new Error('cannot read ' + f + ': ' + e.code);
    }
  };
  try {
    const list = k => (opt[k] ? read(opt[k]).split('\n').map(x => x.trim()).filter(Boolean) : []);
    const files = list('files-from');
    const removed = list('removed-from');
    if (cmd === 'classify') {
      const c = classify({ title: opt.title || '', body: opt['body-file'] ? read(opt['body-file'], true) : '', files, removed });
      const yn = b => (b ? 'yes' : 'no');
      stdout('fix ' + yn(c.fix) + '\ngo ' + yn(c.go) + '\nweb ' + yn(c.web) + '\ntests ' + c.tests + '\nredtest ' + c.redtest + '\n');
      return 0;
    }
    if (cmd === 'write-evidence') {
      const [bodyFile, tsv] = pos;
      if (!bodyFile || !tsv) { stderr('usage: pr-check.mjs write-evidence <body-file> <results.tsv> --head SHA --base SHA\n'); return 2; }
      const results = read(tsv).split('\n').filter(Boolean).map(l => {
        const [name, status, secs, cmdText, reason] = l.split('\t');
        return { name, status, secs, cmd: cmdText, reason };
      });
      const { model, tool } = capturedModelTool(env);
      const { block, machine } = renderEvidence(results, { head: opt.head, base: opt.base, model, tool });
      fs.writeFileSync(bodyFile, writeEvidence(read(bodyFile, true), block));
      stdout(machine + '\n');
      return 0;
    }
    const [bodyFile] = pos;
    if (!bodyFile) { stderr('usage: pr-check.mjs check-evidence <body-file> [--head SHA] [--title T] [--files-from F] [--mode M]\n'); return 2; }
    const r = evidenceCheck({ body: read(bodyFile), title: opt.title || '', files, removed, headSha: opt.head, mode: opt.mode });
    for (const x of r.returns) stdout('return ' + x.id + ' ' + x.why + '\n');
    for (const x of r.notes) stdout('note ' + x.id + ' ' + x.why + '\n');
    if (!r.returns.length) stdout('ok evidence\n');
    return r.returns.length ? 1 : 0;
  } catch (e) { stderr(e.message + '\n'); return 2; }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  process.exitCode = cli(process.argv.slice(2));
}

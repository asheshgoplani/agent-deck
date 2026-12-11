# Session links and error kinds (`internal/obs/links`)

Part of the observability layer. For each agent-deck session, this package
records:

- the GitHub pull requests, issues and reviews its transcript mentions, and
- how often the session hit each kind of error: API errors, rate or usage
  limits, auth failures and failed tool calls.

It stores only metadata. A link is kept as owner, repo and number, plus a
canonical URL rebuilt from those parts. An error is kept as a kind, a count
and two timestamps. Prompt text, tool input and output, error messages and
transcript lines are never stored.

## What is read

| tool | transcript | how it is read | errors detected |
|---|---|---|---|
| `claude` | `<config>/projects/<slug>/<uuid>.jsonl` | tailed from a byte offset | `tool_result` blocks with `is_error`; `system`/`api_error` records (one per retry); the synthetic assistant record with `isApiErrorMessage` (`apiErrorStatus` + `error`) |
| `codex` | `rollout-*.jsonl` | tailed from a byte offset | `event_msg` `error` and `stream_error`; tool outputs that start with `Error:`/`failed:` or report a non-zero `Exit code:` |
| `pi` | session `.jsonl` | tailed from a byte offset | `toolResult` messages with `isError`; assistant turns with `stopReason: "error"` |
| `gemini` | `tmp/<hash>/chats/session-*.json` | whole document reparsed when its size or mtime changes; error counts are totals and replace the stored ones (a kind no longer in the document is dropped); a document without a `messages` array, cut short mid-rewrite, or followed by anything but whitespace is an error and changes nothing | messages of type `error`; tool calls with status `error` |
| `opencode` | `storage/session/<project>/<id>.json` plus `message/<id>/*.json` and `part/<msg>/*.json` | the session's whole tree reparsed when any file in it changes; error counts are totals and replace the stored ones; a file over 4 MiB or with invalid JSON is skipped | tool parts with `state.status: "error"`; assistant messages with an `error` object: `ProviderAuthError` is `auth`, `APIError` by `statusCode` (else its message), `UnknownError` by its message; an abort or output-length stop is not counted |
| `hermes`, others | | not read: `Scan` returns `ErrUnsupportedTool` (Hermes keeps every session in one SQLite store, which the scan does not open) | |

Transcripts are opened read-only. Scanning never writes, renames or deletes
them.

**OpenCode tree.** The session file is checked under the containment rules
below and must be `session/<project>/<id>.json` directly under the OpenCode
root (the storage dir). The session id is the file name; a file whose `id`
names another session is refused. A tree whose files to read (each up to
4 MiB; a larger one is skipped and does not count) total over 256 MiB, or
with more than 100,000 directory entries, is not read (the listing stops at
the entry cap), and a file replaced between the listing and its read fails the pass (the next
pass repeats it). The message and part files are reached from the
root's anchored directory one component at a time with `openat` and
`O_NOFOLLOW`: a symlink anywhere in the tree is refused (`ErrOutsideRoots`)
and a FIFO or device is skipped, never opened.

## Which files may be read

`Scan` reads a transcript only from inside the allowed transcript roots
passed to it (`[]links.Root{Tool, Dir}`), and only roots of the session's own
tool count. `links.TranscriptRoots(session.RecallRoots())` builds them from
the harness homes recall already uses:

| tool | roots under each harness home |
|---|---|
| `claude` | `projects` |
| `codex` | `sessions`, `archived_sessions` |
| `gemini` | `tmp` |
| `pi` | `agent/sessions`, `agent-deck` |
| `opencode` | the storage dir itself (`<data>/opencode/storage`) |

Containment is checked in this order. Any failure returns an error before
anything is read or stored, and the error does not include the path:

1. The path must be absolute. A path that is not under a root, as written
   or as the root resolves, is refused without touching the filesystem.
2. The path is resolved through its symlinks one component at a time,
   starting at the root (`lstat`, then `readlink` for a symlink). A symlink's
   target must itself be under a root before anything below it is looked
   at, so a symlink or symlinked parent directory inside a root that leads
   outside is refused without its target being touched, and an existing
   outside path cannot be told from a missing one. The real path must be
   inside a root's real path, compared by whole path components (`/a/b`
   does not contain `/a/bc`). A symlink that stays inside the roots is
   followed (at most 40 per path), and so is a root that is itself a
   symlink (worker-scratch homes link `projects` back into a config dir).
   A root that is relative, missing, or resolves to `/` is ignored.
   A directory swapped for a symlink while step 2 runs can let one `lstat`
   pass through it; step 3 still refuses to open anything through it.
3. The real path is opened one component at a time from `/` with
   `openat` and `O_NOFOLLOW` (`O_DIRECTORY` for directories), the file
   with `O_NONBLOCK` and `O_NOCTTY` too. If the root, a parent directory
   or the file is swapped for a symlink after step 2, the open fails
   instead of following it, and a FIFO swapped in does not block.
4. Before the open, `fstatat` on the already opened parent must show a
   regular file; after it, `fstat` must show a regular file with the same
   device and inode. A file swapped between the check and the open is
   refused.
5. After the open, and again after the read but before anything is
   written, a fresh walk from `/` the same way must find that same file
   (device and inode) at the real path. A root or parent directory renamed
   out of the roots while the file was open is refused, and nothing read
   from it is stored.

A refused path returns `links.ErrOutsideRoots`; a directory, FIFO, socket
or device returns `links.ErrNotRegular`. A transcript that does not exist
returns `(0, 0, nil)` when step 2 reaches a missing component (or a file
where a directory is needed) inside a root, or when a component disappears
during the walk in step 3. A dangling symlink whose target is outside the
roots is refused. Any other failure to look at or open a component (a
permission error, say) is refused as `ErrOutsideRoots`. A root directory
that does not exist yet is ignored, so a transcript under it is refused
until the directory exists. The check in step 5 also runs on a scan that
finds nothing new, before its cursor is touched. Errors carry the session
id, never the transcript path. The cursor keeps the path as given.

A record counts as an error only when its structure marks it as one (a flag,
a record type or an HTTP status). Message text is read only to sort such a
record into `rate_limit`, `auth` or `api_error` when it has no status code.
A status code in the text (`429`, `401`, `403`) counts only as a whole
number, not inside a longer number or an identifier such as `14290` or
`req_401_id`. That text is never kept.

## Error kinds

| kind | meaning |
|---|---|
| `api_error` | API error that is not a limit or auth failure (overloaded, 5xx, stream disconnect) |
| `rate_limit` | rate limit or plan usage limit (HTTP 429, "usage limit", quota) |
| `auth` | authentication or authorization failure (HTTP 401/403, login required) |
| `tool_error` | a tool call that reported failure |

## Links

A link is accepted only if it matches this pattern:

```
https?://(www.)?github.com/<owner>/<repo>/(pull|issues)/<number>[/<subpage>][/][?<query>][#<fragment>]
```

A candidate URL starts at the start of the text, right after whitespace or a
JSON `\n`/`\t`/`\r` escape, or right after a quote that opens a JSON string
(the quote, escaped or not, follows `:`, `,`, `[`, `{`, whitespace or such an
escape, as in compact JSON printed by a tool: `{\"url\":\"https://...\"}`).
After any other quote, an opening bracket or a Markdown `>`, `|` or `*`, it
starts only when no other URL's `://` comes before it in the same word. A
word ends at whitespace, a JSON `\n`/`\t`/`\r` escape or an unescaped `"`:
the scanned text is always JSON, where a quote inside a string is escaped
(`\"`), so an unescaped quote is the edge of a JSON string. This nesting rule
only decides which links are recorded; a recorded link is always the
canonical GitHub URL that is in the text.
A candidate ends at the first whitespace, quote, bracket, `|` or backslash;
trailing `.,;:!?*` is dropped.
So a GitHub URL inside another URL (`https://evil.example/?u=https://github.com/...`,
`https://evil.example/?u=(https://github.com/...)` or
`https://evil.example/?q="https://github.com/...`) is never a candidate.
The scheme is `http` or `https` in any letter case.
Each candidate is parsed as a URL and must have the
host `github.com` or `www.github.com` (in any letter case), no user name or password, no
port and no percent-encoding in the path; the whole path must match the
pattern above (the sub-page is one lowercase word such as `files`).

The parts must follow GitHub's naming rules. The owner is letters, digits and
single dashes (at most 39 characters, no leading or trailing dash). The repo is
letters, digits, `.`, `_` and `-` (at most 100 characters, not `.` or `..`).
The number is 1 to 10 digits and greater than 0.

The stored URL is rebuilt from the parts as
`https://github.com/<owner>/<repo>/pull/<n>`, `.../issues/<n>`, or, for a
review, `.../pull/<n>#pullrequestreview-<id>`. Owner and repo are lowercased.
Query strings, sub-pages and every other fragment (`#issuecomment-...`,
`#discussion_r...`) are dropped, so no free text from the transcript is
stored.

| kind | from |
|---|---|
| `pr` | `/pull/<n>` |
| `issue` | `/issues/<n>` |
| `review` | `/pull/<n>#pullrequestreview-<id>` (`number` is the PR number) |

`first_seen` is the timestamp of the transcript record the link was first
seen in. If the record has no timestamp, or its timestamp is in the future,
the scan time is used instead.

## Incremental scanning

An OpenCode cursor differs from the file cursor below: it holds a hash of
every file's name, identity, size and mtime in the session's tree; any
change reparses the tree.

Each session has one cursor row. It holds the transcript path, the byte
offset reached, the file's device and inode, its size and mtime, and a 64-bit
FNV hash of its first 256 bytes (only the hash is stored, never the bytes).

A scan starts from 0 instead of the stored offset when any of these is true:

- the path changed;
- the inode changed (the file was rotated);
- the file is now shorter than the offset (it was truncated);
- the first bytes no longer hash the same (it was rewritten in place).

A scan stops at the last complete line. A trailing line with no newline yet
is read again on the next scan. A line over 4 MiB is skipped.

When a scan starts over from 0 on a JSONL file, the file usually repeats
history that was already counted: resume or fork copying it into a new file,
an atomic rewrite, or a copy. So the error counts from that scan raise the
stored counts to at least the file's totals but are not added to them. Links
are deduplicated by URL either way.

The rows a scan adds and its new cursor are written in one transaction. The
cursor is written first, and only if it is still the one the scan started
from. If two scans of the same session run at once, the one that commits
second writes nothing and returns `(0, 0, nil)`, so no pass is counted twice.

## Tables

The caller passes in the database, normally the per-profile `trace.db`.
`EnsureSchema` creates the tables. It is additive only (`CREATE ... IF NOT
EXISTS`), with no CHECK constraints, so adding a kind later needs no
migration.

```sql
obs_session_link  (session_id, kind, owner, repo, number, url, first_seen,
                   PRIMARY KEY (session_id, url))
obs_session_error (session_id, kind, count, first_at, last_at,
                   PRIMARY KEY (session_id, kind))
obs_scan_cursor   (session_id PRIMARY KEY, path, byte_offset, dev, ino, size,
                   mtime_ns, head_len, head_hash, scanned_at)
```

Times are unix seconds.

## Go API

```go
links.EnsureSchema(db *sql.DB) error
links.TranscriptRoots(homes []reader.Root) []links.Root
links.Scan(ctx, db, roots []links.Root, links.Session{ID, Tool, TranscriptPath}) (newLinks, newErrors int, err error)
links.AllLinks(db) (map[string][]links.Link, error)        // by session, oldest first
links.AllErrors(db) (map[string][]links.ErrorCount, error) // by session, most recent first
links.Prune(db, olderThan time.Time) (int64, error)
links.Supported(tool string) bool
```

`Scan` returns `(0, 0, nil)` when the transcript does not exist inside a
root. It returns `ErrUnsupportedTool` for a tool it does not read,
`ErrOutsideRoots` or `ErrNotRegular` for a path it refuses (see "Which files
may be read"), and an error for an empty session id.

## Retention

The plan keeps these rows for 90 days (`links.DefaultRetention`).
`Prune(db, now - DefaultRetention)` deletes:

- links first seen before the cutoff, unless their session's cursor was
  scanned since the cutoff (a scan reads only new data, so a live session's
  old links would never come back);
- error rows last seen before the cutoff;
- cursors not scanned since the cutoff. Every `Scan` updates `scanned_at`,
  also when the transcript has not changed.

A live session keeps its cursor, so a pruned row does not come back from an
unchanged transcript.

## Fuzz tests

`FuzzHandleLine` (every JSONL error handler plus link extraction on one
record), `FuzzScanJSONL` (the byte-offset scanner on whole files) and
`FuzzScanDocument` (the Gemini document reader) check that no input panics
and that only canonical rebuilt URLs and enum error kinds come out. Run one
with `go test -run '^$' -fuzz FuzzHandleLine -fuzztime 60s ./internal/obs/links/`
(inside the test container).

## Performance

A cold scan of a 10 MB Claude transcript has a budget of 200 ms, multiplied
by `PERF_BUDGET_MULTIPLIER` (`TestPerf_Scan10MBTranscript`,
`BenchmarkScan10MBTranscript`). The scan stays fast because each line is
checked with byte markers first, and only lines with a GitHub URL or an error
marker are decoded. The budget is for typical transcripts, where such lines
are rare. A worst case where every record is a failed tool result takes about
250 ms; a GitHub URL on every record takes about 100 ms.

## Limits

- **Rename during a read.** The open file stays bound to the one file that
  was confirmed inside a root right after it was opened. A process that can
  rename directories inside a root (the same user) can move that file
  outside the roots and back while it is being read; user space cannot
  block a rename. The bytes read are still that file's, never another
  file's, and if the file is outside the roots at the check after the read,
  nothing from that pass is stored. Nothing ensures the file stays inside a
  root during the read itself.
- **Swap during resolution.** If a directory is swapped for a symlink while
  step 2 runs, one `lstat` can pass through it to a path outside the roots
  (it can tell whether that path exists). Nothing is ever opened through
  it: step 3 refuses the symlink.
- **Hard links.** A hard link inside a root to a file elsewhere is read like
  any file in the root. Making one needs the same rights as copying the
  file there.
- **`..` after a symlink** in the given path is resolved as text, not as the
  kernel would. The result is always inside the roots.
- **Large Gemini messages.** One Gemini message is held in memory whole,
  with no size cap (JSONL records are capped at 4 MiB).

## Not yet

- The tables are created by `trace.db` schema v2, pruned by the startup
  retention run (`[observability] links_days`), and shown by `agent-deck
  stats errors` and in each session's `stats --json` record (read in bulk
  with `AllLinks` and `AllErrors`). `agent-deck stats collect` calls `Scan`
  for every live Claude and Codex session, with
  `TranscriptRoots(session.RecallRoots())` ([fleet reference](obs-fleet.md)),
  and for every live Gemini, Pi and OpenCode session found from its
  stored identity (`session.LinkScanSourceFor`). Remote sessions, and
  containerised Gemini and OpenCode sessions, are not scanned.
- OpenCode releases that keep sessions in a SQLite database instead of the
  JSON tree are not read; the scan reads the JSON tree recall reads.
- Hermes (rows of every session in its own SQLite `state.db`) is not read:
  links and error kinds are `n/a` for Hermes sessions.
- Gemini can write several chat files for one session id. The resolver
  scans the newest one in the session's own project dir (or, when that dir
  has none, in the one other project dir that has the id; several such
  dirs resolve to nothing). Links are kept from every file that was the
  newest at some pass; error counts are the current newest file's totals.
- Custom tools (`[tools.x]`) wrapping Gemini, Pi or OpenCode are not
  scanned: `compatible_with` covers Claude and Codex only, and agent-deck
  stores no native session identity for a custom tool.
- Claude subagent transcripts (`<uuid>/subagents/*.jsonl`) are not scanned.

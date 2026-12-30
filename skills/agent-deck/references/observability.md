# Observability: answering operational questions

## When to use this reference

Use this when someone asks how the fleet is doing: which sessions are busy or in error, tokens or estimated cost, time per status, host security signals, which harnesses report what, recent errors, account limits, open asks, review and CI health, voice health, eval trends, or whether ingestion is fresh. Answer from these numbers, not by grepping logs or reading databases.

Two layers, in this order:

1. **`agent-deck stats`**: shipped with agent-deck, works on every box, reads only the local profile.
2. **`trace-query`**: an optional operator-side query tool over a central ops database (`$TRACE_DB`). It exists only where an operator installed it on the ops box; if `command -v trace-query` finds nothing, stop at layer 1 and say so.

## Layer 1: `agent-deck stats` (every box)

```bash
agent-deck stats [sessions|costs|status|security|harnesses|errors] [--json|--markdown]
agent-deck stats --tool claude,codex --group work --account acme --status waiting,error --since 24h
agent-deck stats --all --json                                # include archived sessions
agent-deck stats collect [--print]                           # write the scrubbed <profile>/obs/snapshot.json
agent-deck stats --fleet [--from DIR] [--json|--markdown]    # every box's snapshot merged; local files only
```

| View | Answers |
|---|---|
| `sessions` (default) | One line per session, sorted by status then last activity, with a box summary |
| `costs` | Tokens, estimated cost and unpriced tokens per project, account and tool |
| `status` | Sessions per status, and time in each status today |
| `security` | Probes the host now (the only view that probes), then the UNSAFE block and what is new |
| `harnesses` | Capture coverage per harness: mode of each signal and how many sessions use it |
| `errors` | Recorded error kinds and PR/issue/review links per session |

`--json` prints the whole `agent-deck.stats/v1` record for every view. `stats errors` stays empty until `stats collect` has run. Unknown usage prints `n/a`, never `0`; report it as unknown. Everything except `stats security` and `stats collect` is read-only and makes no network call. `collect` is a subcommand with only `--print`; `--fleet` is a flag of `stats` itself, not of `collect`. Flags and schema: [cli-reference.md](cli-reference.md#stats) and [docs/reference/stats.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/reference/stats.md).

## Layer 2: central ops queries (`trace-query`, optional)

```bash
trace-query --list [--json]                       # saved queries you may run
trace-query <name> [--since 7d|30d|YYYY-MM-DD] [--harness H] [--host H] [--json|--markdown] [--limit N]
trace-query --describe <view_or_query>            # columns of a team-safe view
trace-query --sql "SELECT ..." [--json|--markdown] [--limit N]
```

`--limit` caps at 500 rows. Exit codes: `0` ok, `2` usage or refused, `3` query rejected by the safety screen, `4` database error. On `3`, rewrite the query; do not try to get around the screen.

### Saved queries (team-safe)

| Name | Answers |
|---|---|
| `overview` | 24h fleet KPIs: sessions, sessions in error, turns, billable tokens, limit alerts, errors, open asks, eval regressions |
| `harnesses` | 7d per harness: sessions, turns, average turn ms, tokens, limit blocks, capture modes |
| `tokens` | 30d tokens by host, account slot and model |
| `lane-tokens` | 30d tokens each lane used, per host and harness |
| `time-today` | Where time went today (UTC day): minutes per host, harness, lane and status |
| `limits` | Latest quota % and block/reset state per host, harness, account and window |
| `unfinished-asks` | Open asks ranked by age, with an attention bucket (metadata only, no titles) |
| `ask-cycle` | Hours from ask to start, merge, release, install and done |
| `reviews` | 30d review verdict rates (passed, rework, failed) and finding counts per reviewer family |
| `failed-reviews` | 30d non-passed reviews: PR, round, severity, category, line (no paths or titles) |
| `ci` | 7d CI and local test runs per workflow: passed, failed, unknown result, flaky reruns, durations |
| `voice` | 24h voice pipeline: utterances, replies, barge-ins, drops and latency |
| `errors` | 24h fatal/error codes grouped by host, component and route |
| `logs` | 24h structured log timeline (codes and fingerprints, no message text) |
| `evals` | 30d eval suite pass rates and regressions |
| `watch` | Current watcher status per host and metric |
| `freshness` | Per-capturer last run and age, plus the ask-intake blackout monitor |

### Safe `--sql` recipes

`--sql` runs in a read-only snapshot that holds only the team-safe `v_*` views (`--describe` lists their columns); base tables are absent from it. The screen accepts one `SELECT` and rejects `WITH`, `PRAGMA`, `ATTACH`, comments (`--`, `/*`) and `;` outside string literals. Rows stop at 500 whatever the SQL says.

```bash
trace-query --sql "SELECT harness, sessions_7d, turns_7d, tokens_7d, limit_blocks_7d FROM v_harness_activity_7d WHERE sessions_7d > 0"
trace-query --sql "SELECT lane_name, harness, input_tokens + output_tokens AS io_tokens, cache_read_tokens FROM v_lane_tokens_30d ORDER BY io_tokens DESC" --limit 20
trace-query --sql "SELECT host, account_slot, window, kind, percent_used, resets_at FROM v_account_limits_current WHERE kind IN ('blocked', 'critical_95', 'auth_401')"
trace-query --sql "SELECT capturer, last_at, age_minutes, status_code FROM v_ingest_freshness WHERE ok = 0"
trace-query --sql "SELECT workflow, source_kind, runs, failed, unknown_res, pass_pct FROM v_ci_health_7d WHERE failed > 0 OR unknown_res > 0"
trace-query --sql "SELECT attention_bucket, COUNT(*) AS asks, MAX(age_days) AS oldest_days FROM v_unfinished_asks GROUP BY attention_bucket"
trace-query --sql "SELECT pr_number, round_num, severity, category FROM v_failed_reviews_30d WHERE severity IN ('blocker', 'major')"
trace-query --sql "SELECT suite, avg_pass_pct, regressions_30d FROM v_eval_trends_30d WHERE regressions_30d > 0" --markdown
```

Prefer a saved query; write `--sql` only when no saved query answers the question.

## Rules for agents

- **Never use `--owner`.** Owner views carry redacted titles, paths and log text; the tool refuses `--owner` inside an agent-deck session or without a terminal, and an agent must not try to get around that.
- **Never open the databases directly**: not the central ops database, not the asks database, not a profile's `state.db` or `trace.db`. Go through `agent-deck stats` or `trace-query`.
- **Never paste owner-only data into team channels**, issues or PRs. Team-safe query output is numbers and identifiers only; keep it that way when you summarize.
- **Tokens only, centrally.** The central database holds tokens, never dollar figures. Report central usage in tokens; the estimated cost from `agent-deck stats costs` is local to one box and labelled an estimate.
- Unknown is not zero: `n/a`, `NULL` or an empty result means no data, not a healthy zero. Check `freshness` before calling a quiet metric good.

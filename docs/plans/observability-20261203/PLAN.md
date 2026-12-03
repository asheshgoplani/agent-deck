# Agent-Deck Observability, Unified DB & Evals Plan

## Recommendation: Boring-Tech SQLite on Top of What Exists

**Lead recommendation (Option A):** Extend what already runs — **one append-only SQLite (WAL) per box** (`obs.db`, opt-in, `0600`) merged every 15 minutes into **one central SQLite (WAL) on deckbox** (evolving existing `~/agent-deck-work/trace/trace.db`, already 46 MB with a systemd timer and `trace-lint` privacy gate), exposed through **12 plain SQL read-only views**, **one `agent-deck stats` CLI + agent skill**, and **one consolidated Observability page** inside the existing zero-npm `metrics-dashboard`. Total infra cost: **~$0/month**, zero new always-on servers, zero open network ports.

**What we will NOT build:**
- **No** Prometheus, Grafana, Loki, ClickHouse, Postgres, Kafka, or OTel Collector daemon (unnecessary RAM/ops burden; `trace.db` is 46 MB after a year).
- **No** second dashboard web server or second CRM (`crm.db` stays private CRM; `trace.db` is the single team/ops DB; we add one tab/page to `metrics-dashboard` and retire frozen `time-ledger/index.html`).
- **No** LLM-in-the-loop ingest or raw prompt/speech/email storage in any team-visible DB.
- **No** mixing with `internal/telemetry/` (PostHog EU anonymous product analytics stays strictly separate).

**Stretch goal (owner "aim higher" rule):** Turn any slow/failed session, rate-limit stall, or voice drop into both a queryable SQL timeline and an anonymized replay eval fixture in <60 s — with zero silent harness drift enforced in CI.

---

## 1. What Exists Today & Mined Unfinished Asks (Don't Duplicate)

We audited all existing stores, logs, repo packages, and historical ask lists (`task-log.md`, `tasks/todo.md`, `WORKFLOW-METRICS.md`, `time-ledger-20261026`, `metrics-dashboard-20261018`, `backlog-sweep-20261026`, `agent-tracing-plan-20261026`, `skill-evals-20261102`, `perf-metrics-20261020`, `crm.db`). Six half-finished observability asks already exist and are folded directly into this plan:

| Existing Piece / Old Ask | Current State (Verified 2026-12-03) | Unfinished Gap Folded Into This Plan |
|---|---|---|
| **Ops `trace.db` + `trace time`** (`ASK-121/134/204`) | 46 MB WAL, 21 tables, 8 ingesters on 15m timer, `trace-lint` | `bm_job`/`cycle_round` stale since Nov 22; `DOCUMENTED_FREEZES` open since Oct 25 misclassifies waits as `freeze`; `views.sql` not auto-applied; 78k row rewrites/15m; `cache/` 605 MB unpruned; only 2 of 10+ hosts; zero AI harness metrics. |
| **Product `internal/trace` + `state.db` + `events.Bus`** (`ASK-129`) | `state.db` (18 tables), `internal/trace` (`SchemaVersion=1`), durable NDJSON `events.Bus` | `state.db.cost_events` has **0 live rows** (1,233 orphaned `cost-events/*.json`!); `status_changes` keeps latest only; `session.status`/`turn` bus events gated off behind `[macapp] status_events`; `trace` only normalizes Claude/Codex, leaves token/cost NULL, no TTL. |
| **Multi-harness usage & limits** (`limit-watch` v1, `internal/recall/reader`) | `recall/reader` already extracts `Usage` for 6 harnesses; `quota` covers Claude + Z.ai | `costs sync` scans Claude only; `CostPoller` is dead code; `limit-watch` v1 scrapes 938 panes, alerts the rate-limited conductor itself, persists nothing; `telemetry` `toolBits` omits `antigravity`/`omp`/`muse`. |
| **Metrics dashboard & `crm.db`** (`metrics-dashboard-20261018`) | Zero-npm ECharts `unified_build.py`, 2m lights + 30m full, 15 `q_*` views, dual owner/team publish | `90-delivery-analyze` times out under load (180s); `crm.db` mixes private CRM with 1.75M `test_result` + 56k `delivery_check_run`; `deck-gotest` JSON log patch (`todo.md:L317`) never applied -> 12,139/17,073 local test runs have `result=NULL`; `report-to-release` metric (`task-log:L1920`) has no view. |
| **Owner asks & old backlog** (`crm.db:owner_ask`, `todo.md`, `SHIP-LEDGER.md`) | 229 asks in `crm.db` (159 open, min age 27d); `todo.md` 563 `[ ]`; `SHIP-LEDGER` 129 rows | **27-day blackout**: zero `owner_ask` rows since Nov 6 (`ASK-229`); 89/159 open asks are already `released`/`installed`/`verified` (never closed); 70/159 pre-ship have 0 linked PRs; pre-Oct-17 asks (`MACAPP-ASHESH-ASKS`, `owner-ideas`) unindexed. |
| **Evals, seals & Studio voice** (`ASK-175`, `ASK-133 #7`, `ASK-106`, `voice-live`) | 38 `eval_smoke` Go tests, 0 `eval_full`; 323 skill promises + `flows.sh`; 1,051 sealed `REVIEW-*.json`; Studio `parse-log.ts` replay + `optiming` | `flows.sh` & `check.py --binary` not in CI; `model-run.sh` parked on `CLAUDE_DEMO_TOKEN`; 4 team-skill evals sit as proposals; nightly workflows emit no failure alerts; 1,051 review seals & Studio voice (`changes.log`, `live.jsonl` 256 KB rolling, `pane-*.log`) & `tsgate.log` never ingested. *(Note: `todo.md:L242` VPS telemetry receiver is superseded by PostHog EU v3 and closed.)* |

---

## 2. Options Compared

| Dimension | Option A: SQLite WAL per Box + Central `trace.db` *(Recommended)* | Option B: SQLite per Box + DuckDB / Parquet Lake | Option C: OTel Collector + ClickHouse / Prometheus + Grafana |
|---|---|---|---|
| **Stack & ops** | Built-in `modernc.org/sqlite` + Python `sqlite3` + existing `trace-ingest.timer` & `metrics-dashboard`. Zero new daemons. | Adds DuckDB CLI/Python + Parquet export cron + SQL dialect split (SQLite vs DuckDB) for views & CLI. | 3–4 new containers/services, 2–4 GB RAM on deckbox, separate auth/CSP/sync for owner Mac. |
| **Scale fit** | 46 MB today; ~200–400 MB/yr with 30–180d TTLs + forever daily rollups. Sub-50 ms indexed queries. | Shines past ~5 GB / 50M rows. Overkill today; **clean upgrade path** from Option A via nightly `COPY TO parquet` later. | Enterprise scale; fails owner "simplest, most robust on top" rule. |
| **Agent queryability** | Native single file, `SQLITE_OPEN_READONLY` + `query_only=1`, trivial `agent-deck stats --sql`. | Needs DuckDB binary on every querying box. | Requires HTTP API tokens & PromQL/LogQL/ClickHouse SQL. |
| **Cost** | **$0/mo**, <50 µs hook overhead. | $0/mo, extra glue code & maintenance. | $0–$30/mo + high maintenance/RAM tax. |

**Decision:** Ship **Option A** now. Only add a nightly Parquet export to DuckDB (Option B) if central `trace.db` ever crosses 5 GB.

---

## 3. What to Capture — All Harnesses, Logs, Ops & Unfinished Asks

### All-Harness Coverage (Keyed off `internal/session/builtins.go` Registry + Custom Tools)
Every harness agent-deck runs maps through one collector interface rather than ad-hoc scripts:

| Harness Group | Harnesses | Status & Turns | Tokens / Cost / Model | Limits & Errors |
|---|---|---|---|---|
| **Hook + Transcript** | **Claude**, **Codex**, **Hermes**, **Pi**, Gemini | Widened `hook_handler` + `events.Bus` (`session.status`, `session.turn`) | `internal/recall/reader/` (already parses all 5!) + fixed `cost_events` watcher + Claude Stop full-turn sum | `internal/quota` (Claude/Z.ai) + structured `limit-watch v2` pane/substate events |
| **SSE + Transcript** | OpenCode | `opencode_sse.go` -> `events.Bus` | `internal/recall/reader/` (`opencode` parser) | Substate + HTTP/SSE error code |
| **Transcript / Pane** | **Antigravity (Neon / `agy`)**, Cursor, Copilot, Kimi | `hook_handler` (Cursor/Kimi) or `status_bus` transitions (`agy`, Copilot) | Local transcript/JSONL usage parser (add `agy` reader) + model tag from command/config | `limit-watch v2` + `auth_401` / `usage_limit` substates |
| **External / Custom** | **Devin**, `[tools.<name>]`, `omp`, `crush`, `muse`, `deepseek`, `aider`, `shell` | `status_bus` pane-poll transitions + `session.send` / `turn-journal` | Optional `[tools.<name>] usage_cmd` or `api_log` adapter (Devin API usage sync) | Substate + exit/API error codes |

### Full Signal Coverage (All Mapped in `SCHEMA.sql`)
1. **Sessions, transitions & spans** (`obs_session`, `obs_status_transition`, `obs_span`): full append-only transition history with `dwell_ms` & Honest-Status-v2 substates (`usage_limit`, `auth_401`, `hook_lag`, `background_work`), turns, tool calls, and `internal/optiming` op timings.
2. **Tokens, cost & limits** (`obs_token_cost`, `obs_limit_event`): per-account-slot, per-harness, per-model tokens + integer `cost_microdollars`; quota samples, `warn_80`/`critical_95`/`blocked`/`auth_401`/`cleared` transitions with `resets_at` across all boxes.
3. **CI, local tests, PR reviews & deploys** (`obs_ci_run`, `obs_pr_review`, `obs_pr_review_finding`, `obs_deploy`): GitHub Actions + `deck-test` (after applying `deck-gotest` JSON exit logging to eliminate the 12k `result=NULL` gap) + buildmac/studiobox lab runs; all 1,051+ sealed `REVIEW-*.json` files normalized by `reviewer_family` (`claude|codex|fable|neon|human`), rounds, seal validity, and finding severities; releases & installs across all fleet hosts (`deckbox`, `studiobox`, `buildmac`, `g14`, `macbook`, `buddibox`, `sbbox`, `innobox`, `agentbox`).
4. **Voice & phone/web/daemon logs** (`obs_voice_event`, `obs_error_event`): Studio `changes.log`, `live.jsonl` (tailed every 5m before its 256 KB rotation drops history!), and `pane-*.log` parsed into **scrubbed numeric/enum rows only** (barge-in `onset_to_pause_ms`, TTS `sent_to_audible_ms`, STT ms, cut/kept/held_dropped/reply_unheard/mic_drop/speaker_sim — zero speech text); structured errors from `tsgate.log`, `internal/web` error middleware, daemon logs, and opt-in phone Trail summaries.
5. **Owner asks & mining old unfinished asks** (`obs_owner_ask`):
   - **Auto-capture going forward**: conductor hook / `ask-add` wrapper logs every owner ask automatically (ending the 27-day blackout since Nov 6); `v_ingest_freshness` alerts if `max(said_at)` exceeds 7 days with active conductor turns.
   - **One-time + nightly unfinished-ask miner (`ingest/asks_mine.py`)**: scans `crm.db:owner_ask` (159 open), `tasks/todo.md` (563 `[ ]`), `SHIP-LEDGER.md` (129 rows), `task-log.md` (5,923 lines), `docs/MACAPP-ASHESH-ASKS.md` (20 items), and `tasks/owner-ideas.md`, normalizes `lane` paths, cross-matches against merged PRs / releases / `RESULTS.md` to auto-flag the 89 `shipped_not_closed` rows and surface true `unlinked_orphan` / `in_flight` unfinished asks in `v_unfinished_asks` (deduped via `dedup_parent`).

---

## 4. Ingestion, Retention, Privacy & Long-Term Consistency

- **How data gets there (near-zero cost):**
  - **Per-box (product):** Decouple `statedb.SetStatusChangeObserver` / `status_bus.go` from `[macapp] status_events` so `[observability] enabled = true` activates `internal/events.Bus` followers. One lightweight async follower drains `events.Bus` + `hook_handler` spool (<50 µs hook cost) + `cost-events/*.json` + `recall/reader` cursor into local WAL `obs.db` (`0600`).
  - **Multi-box -> deckbox (owner ops):** Extend existing `trace-ingest.timer` (15m; 5m lightweight tick for Studio `live.jsonl` + limits) using existing forced-command SSH aliases (`*-telemetry`, `studiobox`, `buildmac-direct`) to pull cursor-bounded JSONL/SQLite deltas from each box into `trace.db`. Owner MacBook pushes deltas opportunistically when awake (same receipt pattern as `/srv/deck/builds/receipts/owner-mac`); **never** violates read-only Mac SSH or Studio account-split rules.
  - **Kill write amplification:** Replace full-table `DELETE`+reinsert in `trace/ingest/*.py` with `obs_ingest_cursor` incremental upserts (cuts 78k row rewrites/15m by >95% and unblocks `90-delivery-analyze`).
- **Retention:** `obs_span` (`tool_call`/`wait`) 30d; `obs_voice_event` & `obs_error_event` 90d; `obs_status_transition`, `obs_token_cost`, `obs_limit_event`, `obs_eval_case` 180d; `obs_capture_run` 14d; `trace/cache/` 7d (reclaims ~550 MB); `obs_daily_rollup`, `obs_owner_ask`, `obs_pr_review`, `obs_deploy`, `obs_eval_run` **kept forever**. Weekly `PRAGMA wal_checkpoint(TRUNCATE); PRAGMA incremental_vacuum;`.
- **Privacy & security invariants:**
  1. **Zero raw content in team DB:** No prompt bodies, spoken text, email/CRM PII, paths, or credentials ever enter `trace.db` or `obs.db` by default. Every text column passes compiled redaction (`internal/issuereport` scrubber + `trace-lint`, extended to cover `obs_capture_run` and `source` columns).
  2. **Strict file perms & audience split:** Local `obs.db` is `0600`; team `trace.db` & `/srv/deck/monitoring/` remain redacted (`team_publish.py` + CSP assertions).
  3. **No shared auth tokens in evals:** Model-graded evals strictly require dedicated `deck-secret` `conductor/CLAUDE_DEMO_TOKEN` (enforcing the Nov 2 OAuth-race guard).
- **Stays current automatically (zero silent drift):**
  1. **Registry-driven collectors:** Collectors enumerate `internal/session/builtins.go` (`builtinTools()`) + `harness_registry` instead of hardcoded tool switches.
  2. **Schema versioning:** Forward-only `schema_migrations` + `PRAGMA user_version`; additive-only columns keep older co-resident binaries working.
  3. **CI drift gate (blocks PRs):** New Go test `TestObservabilityRegistryCoverage` + `tests/ci/observability-drift.test.sh` in `go-test.yml` / `eval-smoke.yml` fails CI if any harness added to `builtinTools()` / `internal/harness/table.go`, any `internal/events` event kind, or any `SCHEMA.sql` table lacks a collector mapping, privacy-lint classification, or `v_*` view entry (also closes `telemetry` `toolBits` drift for `antigravity`/`omp`/`muse`).

---

## 5. Agent-Explorable CLI, Saved Queries, Skill & One Dashboard Page

- **Unified `agent-deck stats` CLI** (`cmd/agent-deck/stats_cmd.go`, replaces hunting across 9 subcommands):
  - **12 saved queries** (seeded in `obs_saved_query` in `SCHEMA.sql`): `agent-deck stats [overview|harnesses|costs|limits|unfinished-asks|ask-cycle|reviews|ci|voice|errors|evals|freshness] [--since 7d] [--harness X] [--host Y] [--json]`.
  - **Safe ad-hoc SQL for agents & humans:** `agent-deck stats --sql "SELECT ..." --json` opens the DB with `mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)`, enforces single-statement `SELECT` restricted to `v_*` / `q_*` safe views (SQLite authorizer + allow-list parser blocking `ATTACH`, `PRAGMA`, writes, and base/PII tables), wraps output with a 500-row cap, and cancels via `context.WithTimeout` at 5 s.
- **Agent Skill (`skills/observability/SKILL.md`):** Installed into the agent-deck skill pool so any Claude, Codex, Antigravity/Neon, Hermes, Pi, or Devin session knows the 12 saved queries, view columns, and safe `--sql` recipes (e.g. "find why PR #N stalled", "list unfinished asks >14d", "check which account slot has quota left").
- **ONE Unified Dashboard Page:** Add one **Observability** page/tab inside existing `metrics-dashboard-20261018/dashboard/unified_build.py` (zero-npm ECharts, strict CSP, static `file://` + 5m Mac sync) reading the 12 `v_*` views via a single JSON export (`obs_data.js`), replacing frozen `time-ledger/index.html`. Six compact panels on one page: (1) Fleet & Account Limits, (2) All-Harness Turns & Cost, (3) Unfinished Asks & Cycle Time (`report-to-release`), (4) Voice & Phone/Web Errors, (5) PR Reviews & CI Health, (6) Eval Pass/Regression Trends.

---

## 6. Evals Pipeline: Real-Run Datasets, Schedule & Regression Alerts

1. **Datasets mined from real runs (anonymized, versioned by manifest SHA-256):**
   - **Voice replays:** Export Studio `pane-*.log` incidents weekly via existing `parse-log.ts` word-allowlist anonymizer (`voice-replay/v1`) into `fixtures/studio-*.json`.
   - **Status-detection corpus:** Add `agent-deck eval capture-pane <id> --anonymize` appending to `internal/tmux/testdata/status-corpus/corpus.json` across all 16 harnesses under the existing shrinking cross-tool no-false-running ratchet.
   - **Session/conductor timeline replays:** Export anonymized fault windows from `sessions-YYYYMMDD.jsonl` into `internal/health/testdata/replay/` (modeled on `voice-replay/v1`).
   - **Review calibration:** Aggregate 1,051+ `REVIEW-*.json` seals (`obs_pr_review` + `obs_pr_review_finding`) to measure rework rate, split-verdict rate, and finding yield by reviewer family & file area.
2. **Scheduled runs -> `obs_eval_run` / `obs_eval_case`:**
   - **PR CI:** `eval-smoke.yml` + `skills/agent-deck/evals/check.py static --binary` (closes CLI flag drift gap) + `TestObservabilityRegistryCoverage`.
   - **Nightly (`03:00 UTC`):** `eval_smoke`, `skills/agent-deck/evals/run.sh --binary --flows` (8 real-tmux flows), voice replay suite, and `eval_full` (`*.eval.sh`, `verify-tui-eval-seam-c.sh`, session timeline replays — finally giving `release.yml` real `eval_full` coverage).
   - **Weekly (Sun `04:00 UTC`):** `skills/agent-deck/evals/model-run.sh` (including the 4 promoted team-skill evals) using dedicated `conductor/CLAUDE_DEMO_TOKEN`, logging pass rate, flaky count, and token spend to `obs_eval_run`.
3. **Regression alerts:** Reuse `weekly-regression.yml`'s idempotent GitHub issue pattern (`regression,automated`) for all nightly suites + direct Discord/ntfy alert (same path as `limit-watch v2`, never via the conductor) if pass rate drops >5% or p95 latency regresses >25% vs 14d baseline.

---

## 7. Product (Ships in `agent-deck`) vs Owner-Only Ops

| Ships in `agent-deck` (All Users — Opt-In, Local-Only) | Owner-Only Ops (`~/agent-deck-work/` on Deckbox) |
|---|---|
| Local WAL `obs.db` (`[observability] enabled = false` default, `0600`, TTL pruning) | Central merged `~/agent-deck-work/trace/trace.db` + 15m/5m systemd pull from all fleet boxes |
| Decoupled `status_bus` + `cost_events` watcher fix + `recall/reader` 6-harness usage sync + `agy`/custom adapter hook | Studio voice (`changes.log`, `live.jsonl`, `pane-*.log`) & `tsgate.log` / phone Trail ingest |
| `agent-deck stats` (12 saved queries + safe read-only `--sql`/`--json`) + `skills/observability/SKILL.md` | `crm.db` ask/defect sync + `asks_mine.py` unfinished-ask reconciliation (`todo.md`, `SHIP-LEDGER`, `task-log`) |
| `TestObservabilityRegistryCoverage` CI drift gate + `eval capture-pane --anonymize` + `eval_full` wiring | 1,051+ sealed `REVIEW-*.json` ingest + ONE Observability page in `metrics-dashboard` + Discord/ntfy alerts |

---

## 8. Phased Rollout (3 Weeks, ~9–11 Worker-Days Total)

- **Week 1 — Fix Broken Pipes, Unify DB & Ship Agent Querying (~3.5 worker-days):** Apply `SCHEMA.sql` migrations to `trace.db`; fix `DOCUMENTED_FREEZES`, Nov-22 stale lab ingest, `views.sql` wiring, `cost_events=0` bug, and `deck-gotest` JSON exit log; switch ingesters to `obs_ingest_cursor`; add `reviews.py`, `limits.py`, `voice.py` (5m tail), and `asks_mine.py` (reconciling the 159 `crm.db` open asks + `todo.md`); ship `agent-deck stats` (saved queries + read-only `--sql`/`--json`) and `skills/observability/SKILL.md`.
- **Week 2 — All-Harness Parity, CI Drift Gate & One Dashboard Page (~3.5 worker-days):** Wire `recall/reader` 6-harness usage into `costs`/`obs_token_cost`; add Antigravity & Devin/custom adapters; decouple `status_bus` for local opt-in `obs.db`; ship `TestObservabilityRegistryCoverage` + `observability-drift.test.sh` CI gate (and fix `telemetry` `toolBits`); build the **ONE Observability page** in `metrics-dashboard` and retire frozen `time-ledger/index.html`; enable multi-box delta pull for Studio, buildmac, g14, buddibox, and owner MacBook receipts.
- **Week 3 — Closed-Loop Evals, Regression Alerts & Pruning (~2.5 worker-days):** Wire `flows.sh` + `check.py --binary` + `eval_full` into nightly/release CI; schedule weekly `model-run.sh` (dedicated `CLAUDE_DEMO_TOKEN`) + promote 4 team-skill evals; ship `eval capture-pane --anonymize` + weekly Studio voice replay ingest into `obs_eval_run`; enable idempotent GH issue + Discord regression alerts; turn on TTL pruning (reclaiming ~550 MB in `trace/cache/`).

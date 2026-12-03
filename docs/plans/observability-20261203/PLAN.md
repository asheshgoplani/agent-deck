# Agent-Deck Observability, Unified DB & Evals Plan

## Recommendation: Boring-Tech SQLite on Top of What Exists

**Lead recommendation (Option A):** Extend the two SQLite (WAL) stores that already run — **per-profile product `<profileDir>/trace.db`** (extending existing `internal/trace` `SchemaVersion 1 -> 2`, `0600`, opt-in) and **one central ops `~/agent-deck-work/trace/trace.db` on deckbox** (46 MB WAL, 15m systemd timer, `trace-lint`, tightened to `0700`/`0600`). Expose everything — all harnesses, sessions, logs, voice, phone, web, CI, accounts, reviews, asks, evals — through **16 exact-name allow-listed SQL views**, **`agent-deck stats` CLI + agent skill** (so the conductor answers any question and writes reports straight from SQL), and **one consolidated Observability page** inside existing `metrics-dashboard`. Cost: **~$0/mo**, zero new daemons, zero open ports.

**What we will NOT build:**
- **No** Prometheus, Grafana, Loki, ClickHouse, Postgres, Kafka, or OTel Collector daemon (`trace.db` is 46 MB after a year).
- **No** third product DB (`obs.db`) or duplicate ops tables: reuse per-profile `internal/trace` `trace.db` and existing ops `host`, `ingest_cursor`, `capture_run`, `install`, `item`, `test_run`.
- **No** new web server or second CRM (`crm.db` stays private CRM; one new tab/page in `metrics-dashboard` replaces frozen `time-ledger/index.html`).
- **No** LLM-in-the-loop ingest, no raw prompts/speech/logs crossing SSH, and no mixing with `internal/telemetry/` (PostHog EU anonymous analytics stays separate).

**Stretch goal (aim higher):** Turn any slow/failed session, rate-limit stall, or voice drop into both a queryable SQL timeline and an anonymized replay eval fixture in <60 s — with zero silent harness drift enforced in CI.

---

## 1. Existing Systems & Mined Unfinished Asks (Don't Duplicate)

Auditing `trace.db`, `metrics-dashboard`, `crm.db`, repo packages, `task-log.md`, `tasks/todo.md`, `WORKFLOW-METRICS.md`, `time-ledger-20261026`, `backlog-sweep-20261026`, `agent-tracing-plan-20261026`, `skill-evals-20261102`, and `perf-metrics-20261020` uncovered six half-finished asks folded into this plan:

| Existing Piece / Old Ask | Verified State (2026-12-03) | Unfinished Gap Folded In |
|---|---|---|
| **Ops `trace.db` (`ASK-121/134/204`)** | 46 MB WAL, 21 tables, 8 ingesters (15m), `trace-lint` | `bm_job`/`cycle_round` stale since Nov 22; `DOCUMENTED_FREEZES` open since Oct 25 misclassifies waits as `freeze`; `views.sql` not auto-applied; 78k rewrites/15m; `cache/` 605 MB; 2 of 10+ hosts; zero harness/log/voice rows. |
| **Product `internal/trace` + `state.db` + `events.Bus` (`ASK-129`)** | Per-profile `trace.db` (`SchemaVersion=1`, `0600`), `state.db` (18 tables), durable `events.Bus` | `state.db.cost_events` has **0 rows** (1,233 orphaned `cost-events/*.json`); `status_changes` keeps latest only; `session.status`/`turn` gated off behind `[macapp] status_events`; `trace` covers Claude/Codex only, token/cost NULL, no TTL. |
| **Usage, limits & logs (`limit-watch` v1, `recall/reader`, `optiming`)** | `recall/reader` parses `Usage` for 6 harnesses; `quota` covers Claude + Z.ai; `optiming` (`ASK-106`) logs timings | `costs sync` scans Claude only; `CostPoller` dead; `limit-watch` v1 scrapes 938 panes, alerts the blocked conductor itself, persists nothing; daemon/web/tsgate/voice logs unindexed. |
| **Dashboard & `crm.db` (`metrics-dashboard`)** | Zero-npm ECharts `unified_build.py`, 2m lights + 30m full, dual publish | `90-delivery-analyze` times out under load (180s); `deck-gotest` JSON log patch (`todo.md:L317`) unapplied -> 12,139/17,073 runs have `result=NULL`; `report-to-release` (`task-log:L1920`) has no view. |
| **Owner asks (`crm.db:owner_ask`, `todo.md`, `SHIP-LEDGER`)** | 229 asks (159 open, min age 27d); `todo.md` 563 `[ ]`; `SHIP-LEDGER` 129 rows | **27-day blackout**: zero asks recorded since Nov 6 (`ASK-229`); 89/159 open are already shipped (`released`/`installed`/`verified`); 70/159 pre-ship have 0 linked PRs; pre-Oct-17 asks unindexed. |
| **Evals, seals & voice (`ASK-175`, `ASK-133 #7`, `voice-live`)** | 38 `eval_smoke` Go tests, 0 `eval_full`; 323 skill promises + `flows.sh`; 1,051 `REVIEW-*.json`; Studio `parse-log.ts` | `flows.sh` & `check.py --binary` not in CI; `model-run.sh` parked on `CLAUDE_DEMO_TOKEN`; 4 team-skill evals unmerged; nightly suites lack failure alerts; 1,051 seals & Studio voice logs never ingested. *(Note: `todo.md:L242` VPS telemetry receiver is superseded by PostHog EU v3.)* |

---

## 2. Options Compared

| Option | Stack & Cost | Pros / Cons | Verdict |
|---|---|---|---|
| **A. SQLite WAL per box + central `trace.db`** | Built-in `modernc.org/sqlite` + Python `sqlite3` + existing timers; **$0/mo** | Zero new services; fits 46 MB -> ~300 MB/yr easily; native RO `--sql` for agents. Single-writer WAL (mitigated by batched 15m/5m upserts). | **Recommended** |
| **B. SQLite + DuckDB/Parquet lake** | Adds DuckDB + Parquet export + dialect split; $0/mo | Great past ~5 GB / 50M rows; unnecessary glue today. Easy future upgrade via nightly Parquet dump. | Defer until >5 GB |
| **C. OTel Collector + ClickHouse + Grafana** | 3–4 containers, 2–4 GB RAM, separate auth/Mac sync; $0–$30/mo | High ops/RAM tax on deckbox; duplicates `metrics-dashboard`. | Reject |

---

## 3. Complete Monitoring: All Harnesses, Logs, Ops & Unfinished Asks

### All Harnesses (Registry-Driven via `internal/session/builtins.go` + Custom Tools)
- **Hook + Transcript (`claude`, `codex`, `hermes`, `pi`, `gemini`):** widened `hook_handler` + `events.Bus` transitions/turns; `internal/recall/reader/` for tokens/cost + fixed `cost_events` watcher + Claude Stop full-turn sum; `internal/quota` + `limit-watch v2` events.
- **SSE + Transcript (`opencode`):** `opencode_sse.go` -> `events.Bus` + `recall/reader`.
- **Transcript / Pane (`antigravity`/Neon/`agy`, `cursor`, `copilot`, `kimi`):** `hook_handler` (Cursor/Kimi) or `status_bus` transitions (`agy`, Copilot) + `agy` transcript usage parser + `limit-watch v2`.
- **External / Custom (`devin`, `[tools.<name>]`, `omp`, `crush`, `muse`, `deepseek`, `aider`, `shell`):** `status_bus` pane transitions + `turn-journal` + optional `[tools.<name>] usage_cmd` / Devin API log sync. Ingesters auto-upsert unknown custom tools into `obs_harness_registry` (`managed=0`) before inserting rows.

### Unified Signals (Mapped in `SCHEMA.sql`)
1. **Sessions, transitions, spans & costs (`obs_session`, `obs_status_transition`, `obs_span`, `obs_token_cost`):** append-only transition history with `dwell_ms` & Honest-Status-v2 substates, turns/tool calls/`optiming` ops, and per-host/account/harness/model microdollar costs.
2. **Account limits (`obs_limit_event`):** quota %, `warn_80`, `critical_95`, `blocked`, `auth_401`, `payment`, `cleared` with `resets_at`, partitioned by `(host, harness, account_slot, window)`.
3. **Logs & errors across all boxes (`obs_log_entry`):** source-scrubbed structured `fatal`/`error`/`warn`/`info` lines (`<=200` chars) from `agent-deck` daemon, `transition-notifier.log`, `auto-update.log`, `tsgate.log`, `internal/web` API errors, phone Trail summaries, `limit-watch`, ingest health, and conductor milestones (raw verbose files stay rotated locally on disk).
4. **Studio voice (`obs_voice_event`):** source-scrubbed numeric/enum metrics from `changes.log`, `live.jsonl` (tailed every 5m before 256 KB rotation), and `pane-*.log` (barge-in `onset_to_pause_ms`, TTS `sent_to_audible_ms`, STT ms, cut/kept/drops/speaker_sim — zero speech text).
5. **CI, local tests, PR reviews & deploys (`test_run`, `obs_pr_review`, `obs_pr_review_finding`, `install`):** extends existing `test_run` + `install` additively (fixing 12k `result=NULL` via `deck-gotest` JSON exit log); ingests all 1,051+ sealed `REVIEW-*.json` files normalized by `reviewer_family` (`claude|codex|fable|neon|human`), rounds, and file:line findings.
6. **Owner asks & mining old unfinished asks (`item` + `ask_meta`):** conductor hook auto-logs new asks (ending the 27-day blackout; `v_ingest_freshness` alerts when `MAX(said_at) > 7d`). Nightly `ingest/asks_mine.py` scans `crm.db:owner_ask` (159 open), `tasks/todo.md` (563 `[ ]`), `SHIP-LEDGER.md`, `task-log.md`, `MACAPP-ASHESH-ASKS.md`, and `owner-ideas.md`, cross-matching merged PRs/releases to flag the 89 `shipped_not_closed` items and surface true unfinished asks in `v_unfinished_asks`.

---

## 4. Ingestion, Privacy, Retention & Zero-Drift Maintenance

- **Ingestion (near-zero cost):**
  - *Per-profile product:* decouple `status_bus.go` from `[macapp] status_events` so `[observability] enabled = true` drives one async `events.Bus` follower into `<profileDir>/trace.db` (`internal/trace/store.go`, `SchemaVersion 1 -> 2` via explicit migration, `0600`). It keeps its existing `schema_version` + `traces`/`spans`/`events` tables (populating `spans` token/cost columns) and adds **only** the 3 product-local tables (`obs_status_transition`, `obs_token_cost`, `obs_log_entry`) — ops-only tables stay in central `trace.db`. Hook spooling measured 38.6 µs median in `ASK-129`; implementation PRs must include before/after hot-path benchmarks per `AGENTS.md`.
  - *Multi-box -> deckbox ops:* extend `trace-ingest.timer` (15m; 5m lightweight tick for Studio voice + limits). **Scrubbing runs ON THE SOURCE BOX** via narrow read-only forced-command SSH aliases (`*-telemetry`, `studiobox`, `buildmac-direct`) so **only scrubbed numeric/enum NDJSON crosses SSH** — raw Studio `live.jsonl`/`pane-*.log` never land in deckbox `trace/cache/`. Owner MacBook pushes scrubbed receipts opportunistically when awake (preserving read-only Mac SSH & Studio account split).
  - *Write-amplification fix:* switch ingesters to `ingest_cursor` (`<capturer>:<host>`) incremental upserts (eliminating 78k rewrites/15m).
- **Privacy & permissions:** Central `~/agent-deck-work/trace/` is tightened from `0775`/`0644` to `0700`/`0600` (`trace.db` `0600`, `cache/` `0700`) as the first ops step before ingest expands (plan lane stays read-only on live ops dirs). Every opener sets `PRAGMA foreign_keys=ON; busy_timeout=5000;` per connection. All `obs_log_entry` and `ask_meta` text fields (`title_redacted`, normalized `source_ref` `<=64` chars, `linked_lane`) pass `tracelib.redact()` + `internal/issuereport` scrubbing; `blocker_code` is enum-constrained; `trace-lint` covers `capture_run.error` and `source` columns; `ask_meta.status` is canonical and syncs `item.state`. Default agent/team surfaces expose `v_unfinished_asks` (`team_safe`: no titles or `source_ref`); `v_unfinished_asks_owner` (`owner_redacted`, `safe_for_agents=0`) requires explicit `--owner` on deckbox and is stripped by `team_publish.py`.
- **Retention:** `obs_span` (`tool_call`/`wait`) & `obs_log_entry` 30d; `obs_voice_event` 90d; `obs_session`, `obs_status_transition`, `obs_token_cost`, `obs_limit_event`, `obs_eval_case` 180d; `capture_run` 14d; `trace/cache/` 7d (~550 MB reclaimed); `obs_daily_rollup`, `ask_meta`, `obs_pr_review`, `install`, `obs_eval_run` **forever**. Weekly `wal_checkpoint(TRUNCATE)` + `incremental_vacuum`.
- **Stays current automatically:**
  1. Collectors enumerate `internal/session/builtins.go` + `obs_harness_registry` (no hardcoded switches).
  2. Forward-only `obs_schema_migrations` + additive columns (never overwrites SQLite `user_version` on live DBs).
  3. **CI drift gate (`TestObservabilityRegistryCoverage` + `tests/ci/observability-drift.test.sh`):** fails PR CI if any harness in `builtinTools()`/`internal/harness/table.go`, any `internal/events` event kind in `obs_event_registry`, or any `obs_safe_view` entry lacks a collector, privacy class, or view. *(Separate optional follow-up: append `antigravity`/`omp`/`muse` to `internal/telemetry/buckets.go` `toolBits` at end of bitmask only.)*

---

## 5. Conductor Reports, Agent-Explorable CLI, Skill & One Dashboard Page

- **Unified `agent-deck stats` CLI (`cmd/agent-deck/stats_cmd.go`):**
  - **16 saved queries** (`obs_saved_query`), directly answering owner/conductor reports: `lane-cost` (*"what did each lane cost?"*), `time-today` (*"where did time go today?"*), `failed-reviews` (*"which reviews failed and why?"*), `logs`, `errors`, `overview`, `harnesses`, `costs`, `limits`, `unfinished-asks`, `ask-cycle`, `reviews`, `ci`, `voice`, `evals`, `freshness`. Output: table, `--json`, or `--markdown` (so the conductor pastes reports straight from SQL).
  - **Parameterized filtering:** default zero-arg runs query the 16 fixed-window `team_safe` views; `--since`, `--harness`, and `--host` run vetted, parameterized Go query handlers in `cmd/agent-deck/stats_cmd.go` (never string-splicing fixed views).
  - **Hardened ad-hoc `--sql` for agents (CTE-proof):** opens ONLY `trace.db` (never `crm.db`), reads **only** `obs_safe_view` rows with `privacy_class = 'team_safe'` (unless explicit `--owner` on deckbox), and materializes those exact views as read-only tables inside a **per-invocation in-memory SQLite snapshot** where **base tables (`event`, `ask_meta`, `obs_session`, `item`) do not exist** — closing CTE name-shadowing bypasses completely. On that snapshot connection it additionally enforces `PRAGMA query_only=ON`, rejects `WITH`/`ATTACH`/`PRAGMA` tokens, installs `RegisterAuthorizer` with a strict SQL function allow-list (includes `like`/`glob`, blocks `zeroblob`/`randomblob`/`load_extension`/`printf`), sets `sqlite.Limit` (`SQLITE_LIMIT_LENGTH=1MiB`, `SQLITE_LIMIT_SQL_LENGTH=16KiB`, `SQLITE_LIMIT_COMPOUND_SELECT=5`, `SQLITE_LIMIT_EXPR_DEPTH=50`), bounds execution via `context.WithTimeout(5s)` (which `modernc.org/sqlite`'s native progress handler converts to an interrupt), and wraps results with a 500-row cap. Saved `sql_text` runs through the exact same hardened snapshot.
- **Agent Skill (`skills/observability/SKILL.md`):** Documents the 16 saved queries, view columns, and safe `--sql` recipes so conductors and workers on any harness answer operational questions without grepping logs.
- **ONE Consolidated Dashboard Page:** One new **Observability** page/tab inside existing `metrics-dashboard-20261018/dashboard/unified_build.py` (zero-npm ECharts, strict CSP, static `file://` + 5m Mac sync) driven by a privacy-classified JSON export (team build dumps `team_safe` views only; owner build adds `v_unfinished_asks_owner`), retiring frozen `time-ledger/index.html`. Six panels on one page: Fleet & Limits, All-Harness Cost/Lane Spend, Unfinished Asks & Cycle Time (`report-to-release`), Voice & Fleet Logs/Errors, PR Reviews & CI Health, and Eval Trends.

---

## 6. Evals Pipeline: Real-Run Datasets, Schedule & Regression Alerts

1. **Real-run anonymized datasets (manifest SHA-256 versioned):** Studio `pane-*.log` -> `voice-replay/v1` via `parse-log.ts` word-allowlist; `agent-deck eval capture-pane <id> --anonymize` -> `status-corpus/corpus.json` (all 16 harnesses under shrinking cross-tool ratchet); anonymized `sessions-YYYYMMDD.jsonl` windows -> `internal/health/testdata/replay/`; 1,051+ sealed `REVIEW-*.json` -> reviewer calibration metrics.
2. **Schedule -> `obs_eval_run` / `obs_eval_case`:** PR CI runs `eval-smoke.yml` + `check.py static --binary` + `TestObservabilityRegistryCoverage`; nightly (`03:00 UTC`) runs `eval_smoke`, `run.sh --binary --flows` (8 tmux flows), voice replays, and populated `eval_full` (`*.eval.sh`, seam-C, session replays — giving `release.yml` real `eval_full` coverage); weekly (`Sun 04:00 UTC`) runs `model-run.sh` (+ 4 promoted team-skill evals) using **only** dedicated `deck-secret` `conductor/CLAUDE_DEMO_TOKEN` (never shared OAuth logins).
3. **Regression alerts:** Idempotent GitHub issue (`regression,automated`, matching `weekly-regression.yml`) for all nightly suites + direct Discord/ntfy alert (never via conductor) on >5% pass drop or >25% p95 latency regression vs 14d baseline.

---

## 7. Product (`agent-deck`) vs Owner-Only Ops & 3-Week Plan (~10–13 Worker-Days)

| Ships in `agent-deck` (Opt-In, Local-Only) | Owner-Only Ops (`~/agent-deck-work/`) |
|---|---|
| Extended per-profile `<profileDir>/trace.db` (v2, `0600`, TTL) + decoupled `status_bus` + `cost_events` fix + 6-harness `recall/reader` + `agy`/custom adapter | Central `~/agent-deck-work/trace/trace.db` (`0700`/`0600`) + source-scrubbed 15m/5m SSH delta pulls from all fleet boxes |
| `agent-deck stats` (16 saved queries, hardened `--sql`, `--json`/`--markdown`) + `skills/observability/SKILL.md` | Studio voice + `tsgate`/phone logs ingest; `crm.db` ask sync + `asks_mine.py` (`todo.md`/`SHIP-LEDGER`/`task-log`) |
| `TestObservabilityRegistryCoverage` CI drift gate + `eval capture-pane --anonymize` + `eval_full` CI wiring | 1,051+ `REVIEW-*.json` ingest + ONE Observability page in `metrics-dashboard` + Discord/ntfy regression alerts |

- **Week 1 (~4 worker-days) — Fix Pipes, Unify DB & Conductor Querying:** Apply additive migrations (`SCHEMA.sql`) to `trace.db` (`0700`/`0600`); fix `DOCUMENTED_FREEZES`, Nov-22 stale lab ingest, `views.sql`, `cost_events=0`, and `deck-gotest` JSON exit log; switch to `ingest_cursor` incremental upserts; add `reviews.py`, `limits.py`, `logs.py`, source-scrubbed `voice.py` (5m), and `asks_mine.py`; ship `agent-deck stats` (16 saved queries + hardened `--sql`) and `skills/observability/SKILL.md`.
- **Week 2 (~4.5 worker-days) — All-Harness Parity, CI Drift Gate & One Dashboard Page:** Extend per-profile `internal/trace` `trace.db` to v2 + decouple `status_bus` (with hot-path benchmarks); wire `recall/reader` 6-harness usage + `agy`/Devin adapters; ship `TestObservabilityRegistryCoverage` CI gate; build the **ONE Observability page** in `metrics-dashboard` (retiring `time-ledger/index.html`); enable source-scrubbed multi-box pulls (`studiobox`, `buildmac`, `g14`, `buddibox`, MacBook receipts).
- **Week 3 (~3.5 worker-days) — Closed-Loop Evals, Alerts & Pruning:** Wire `flows.sh` + `check.py --binary` + `eval_full` into nightly/release CI; schedule weekly `model-run.sh` (dedicated `CLAUDE_DEMO_TOKEN`) + promote 4 team-skill evals; ship `eval capture-pane --anonymize` + weekly voice replay ingest; enable idempotent GH issue + Discord alerts; activate TTL pruning (~550 MB reclaimed).

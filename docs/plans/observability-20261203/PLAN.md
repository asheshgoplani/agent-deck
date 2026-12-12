# Agent-Deck Observability, Unified DB & Evals Plan (Refreshed 2026-12-08)

## Recommendation: Finish Boring-Tech SQLite on Top of What Already Shipped

**Lead recommendation (Option A):** Keep the two-store SQLite (WAL) architecture that is now **half-shipped on `main` (`v1.16.44+` @ `dd0f2e82`)** and finish the remaining central-ops, query/skill, dashboard, and evals layers — **zero** new daemons, **zero** open ports, **~$0/mo**:
- **Already shipped (dropped from remaining scope):** Per-profile `state.db` (`0600`, fixed multi-account `cost_events`, append-only `status_history` `<2` WAL frames/change) + `trace.db` v2 (`0600`, security signals, PR/review links & error kinds, startup retention) + `agent-deck stats` (`sessions`, `costs`, `status`, `security`, `harnesses`, `errors`, `collect`, `--fleet`, `GET /api/stats`) + `internal/obs/coverage` CI drift tests (#3438, #3446–#3450, #3452–#3453, #3464–#3467) + live deckbox `obs-collect.timer` (`obs_token_daily` across `deckbox`/`buddibox`/`studiobox` + `obs_watch_*`, `trace.db` now `0600`).
- **What remains to build:** Extend central `~/agent-deck-work/trace/trace.db` (50.8 MB WAL) with `SCHEMA.sql` (tokens-only, zero dollar columns, `trace-lint`-clean) to cover **fleet logs, Studio voice, 1,051+ sealed PR reviews, account limits, evals, and mined unfinished asks**; fix the still-broken ops pipes (`bm_job` stale since Nov 22, 12,187 `test_run` rows with `result=NULL`, 32-day `owner_ask` blackout, 638 MB `cache/`); ship **central saved queries + hardened read-only `--sql` + `skills/observability/SKILL.md`**; add **ONE Observability page** in `metrics-dashboard`; and wire **scheduled real-run evals + direct regression alerts**.

**What we will NOT build:**
- **No** Prometheus, Grafana, Loki, ClickHouse, Postgres, Kafka, or OTel Collector daemon (`trace.db` is 50.8 MB after a year).
- **No** third product DB, duplicate ops tables, or dollar columns in central `trace.db` (dollars/est. USD stay local per box in `agent-deck stats costs`; central `trace.db` holds tokens, durations, and counts only — keeping `obs_token_daily` untouched for live `collect_obs.py`).
- **No** new web server, second CRM, LLM-in-the-loop ingest, raw prompts/speech/logs crossing SSH, or mixing with `internal/telemetry/` (PostHog EU stays separate).

**Stretch goal:** Turn any slow/failed session, rate-limit stall, or Studio voice drop into both a queryable SQL timeline and an anonymized replay eval fixture in `<60 s` — with zero silent harness drift enforced in CI.

---

## 1. Shipped Baseline vs Remaining Gaps (Re-verified 2026-12-08)

| Layer | Shipped on `main` / Live Ops (2026-12-08) | Remaining Gap in This Plan |
|---|---|---|
| **Product `agent-deck stats` + `state.db` + `trace.db` v2** | **DONE** (#3438, #3446–#3450, #3452–#3453, #3464–#3467): `stats` (6 views + `collect` + `--fleet` + `/api/stats`), `status_history`, `cost_events` multi-account sync, `obs_security_signal`, `obs_session_link`/`error`, `obs/coverage` CI drift test, startup retention, 7 doc pages. | Token readers for `antigravity`, `kimi`, `cursor`; link/error transcript resolvers for `gemini`/`pi` and `hermes`/`opencode`; optional web UI view on `/api/stats`; `skills/observability/SKILL.md`. |
| **Central ops `trace.db` (`~/agent-deck-work/trace/`)** | **PARTIAL**: `trace.db` is `0600` (50.8 MB); `obs-collect.timer` (15m) populates `obs_token_daily` (2,112 rows: `deckbox`, `buddibox`, `studiobox`) + `obs_watch_*` + Studio fleet snapshot. | `bm_job` still stale since Nov 22; `test_run` has **12,187/27,344 `result=NULL`** (stopped Dec 5); `host` has only 2 rows; `trace/` & `cache/` still `0775` and `cache/` grew to **638 MB**; `capture_run` at 32k rows; `views.sql` not auto-applied; `DOCUMENTED_FREEZES` open; zero review/voice/log/limit/eval rows. |
| **Owner asks (`crm.db:owner_ask`, `todo.md`, `SHIP-LEDGER`)** | `crm.db` holds 229 asks; `trace.db:item` updated via `asks.py`. | **32-day blackout** (`MAX(said_at) = 2026-11-06`); 89 open asks already `released`/`installed`/`verified`; 109 pre-ship open; `todo.md` (~563 `[ ]`) & `SHIP-LEDGER` unmined; `report-to-release` has no view. |
| **Logs, limits, sealed reviews & Studio voice** | `deck-limit-watch.timer` (15m) runs; `auto-update.log` improved (#3345); Studio forced-command `ssh studio-obs` live. | Limits not persisted (`obs_limit_event`); 1,051+ `REVIEW-*.json` seals not ingested; daemon/`tsgate`/web/mobile-Trail logs unindexed; Studio `live.jsonl`/`changes.log`/`pane-*.log` voice metrics not ingested. |
| **Dashboard & Evals** | `metrics-dashboard` `unified_build.py` live (ECharts, CSP, team/owner split); 38 `eval_smoke` Go tests; `skills/agent-deck/evals/`. | No consolidated **Observability** page in `metrics-dashboard` (frozen `time-ledger/index.html` still around); `flows.sh`, `check.py --binary`, `eval_full` (`*.eval.sh`), and weekly `model-run.sh` (dedicated `CLAUDE_DEMO_TOKEN`) not wired with `obs_eval_run` + Discord/GH regression alerts. |

---

## 2. Options Compared

| Option | Stack & Cost | Pros / Cons | Verdict |
|---|---|---|---|
| **A. Extend shipped SQLite WAL + central `trace.db`** | Built-in `modernc.org/sqlite` + Python `sqlite3` + existing timers; **$0/mo** | Builds straight on v1.16.44 `stats`/fleet + live `obs-collect.timer`; 50.8 MB -> ~300 MB/yr; native RO `--sql` snapshot. Single-writer WAL mitigated by batched 15m/5m upserts. | **Recommended** |
| **B. SQLite + DuckDB/Parquet lake** | Adds DuckDB + Parquet export + SQL dialect split; $0/mo | Useful past ~5 GB / 50M rows; unnecessary today; easy nightly Parquet export later. | Defer until >5 GB |
| **C. OTel Collector + ClickHouse + Grafana** | 3–4 containers, 2–4 GB RAM, separate auth/Mac sync; $0–$30/mo | High RAM/ops tax on deckbox; duplicates `metrics-dashboard` and shipped `stats`. | Reject |

---

## 3. Remaining Signals, All-Harness Parity & Unfinished Asks (`SCHEMA.sql`)

1. **Fleet rollups & remaining harness parity (`obs_session`, `obs_status_transition`, `obs_span`, `obs_harness_tokens`):** Sync per-box `stats collect` snapshots + `status_history` deltas into central `trace.db` (reusing live 12-col `obs_token_daily` verbatim and adding `obs_harness_tokens` for all-harness + lane-level daily tokens, zero dollar columns). Close the product coverage gaps listed in `docs/reference/obs-harness-coverage.md`: token readers for `antigravity`, `kimi`, `cursor`; path resolvers for `gemini`/`pi` links & errors; `hermes`/`opencode` link scanners; optional `[tools.<name>]` / Devin adapter.
2. **Account limits (`obs_limit_event`):** Persist `deck-limit-watch` & quota cache samples (`warn_80`, `critical_95`, `blocked`, `auth_401`, `payment`, `cleared`, `resets_at`) partitioned by `(host, harness, account_slot, window)`.
3. **Logs & errors across all boxes (`obs_log_entry`):** Source-scrubbed `fatal`/`error`/`warn`/`info` entries (`code`/`fingerprint`/`route_or_op` schema-constrained via `CHECK`; `summary_redacted <= 200` chars) from `agent-deck` daemon, `transition-notifier.log`, `auto-update.log`, `tsgate.log`, `internal/web` API errors, mobile Trail summaries, `limit-watch`, ingest health, and conductor milestones. `team_safe` `v_logs_recent_24h` and `v_errors_recent_24h` expose **only** structured metadata (no `summary_redacted`); redacted summaries live strictly in `owner_redacted` `v_logs_owner_24h`.
4. **Studio voice (`obs_voice_event`):** Extend forced-command `ssh studio-obs` (5m tick) with source-scrubbed numeric/enum metrics from `changes.log`, `live.jsonl` (tailed before 256 KB rotation), and `pane-*.log` (barge-in `onset_to_pause_ms`, TTS `sent_to_audible_ms`, STT ms, cut/kept/drops/speaker_sim — zero speech text).
5. **CI, local tests & 1,051+ sealed PR reviews (`test_run`, `obs_pr_review`, `obs_pr_review_finding`, `install`):** Apply the `deck-gotest` JSON exit-log patch (fixing 12,187 `result=NULL` rows) and fix stale Nov-22 `bm_job` ingest; ingest all 1,051+ `REVIEW-*.json` seals normalized by `reviewer_family` (`claude|codex|fable|neon|human`). Enforce repo-relative `file_path` CHECK and `tracelib.redact()` on `title_short`; omit both from `team_safe` `v_failed_reviews_30d` (owner-only `v_failed_reviews_owner_30d` carries them).
6. **Owner asks & mining old unfinished asks (`item` + `ask_meta`):** Wire conductor ask-intake hook (ending the 32-day blackout; `v_ingest_freshness` flags `MAX(said_at) > 7d`). Nightly `ingest/asks_mine.py` scans `crm.db:owner_ask`, `tasks/todo.md`, `SHIP-LEDGER.md`, `task-log.md`, `MACAPP-ASHESH-ASKS.md`, and `owner-ideas.md`, flagging the 89 `shipped_not_closed` items and surfacing true unfinished asks in `v_unfinished_asks` / `v_unfinished_asks_owner`.

---

## 4. Ingestion, Privacy, Retention & Drift Control

- **Ingestion (near-zero cost):**
  - *Product:* Already shipped (`agent-deck stats collect` + 10m systemd/launchd timer docs); roll out `stats collect` timers across `deckbox`, `buddibox`, `studiobox`, `buildmac`, `g14`, and opportunistic MacBook push; fold Studio `sec-watch.py` onto `stats security --json`.
  - *Central deckbox ops:* Extend `trace-ingest.timer` (15m) + `obs-collect.timer` (5m lightweight voice/limit tick). **Scrubbing runs ON THE SOURCE BOX** behind `restrict,command=...` forced-command SSH keys (`studio-obs` pattern already proven live) so only allow-listed numeric/enum NDJSON crosses SSH. Switch remaining ingesters to `ingest_cursor` incremental upserts.
- **Privacy, `trace-lint` & permissions:** Tighten `~/agent-deck-work/trace/` and `cache/` from `0775` to `0700` (step 1 of ops rollout; `trace.db` is already `0600`). Every opener sets `PRAGMA foreign_keys=ON; busy_timeout=5000;` per connection. Zero dollar/price/forbidden columns in central `trace.db` (enforced against `tracelib.FORBIDDEN_COLUMNS` in `validate_schema.py` and `trace-lint`). **Zero unconstrained text columns in ANY `team_safe` view:** every TEXT column projected by the 17 `team_safe` views is either a closed enum, an ISO8601 timestamp, a schema-`CHECK`ed ASCII identifier (`NOT GLOB` + `instr(col, char(0)) = 0`), or guarded at view level (`CASE WHEN ... ELSE '(other)' END` for pre-existing tables `test_run`, `obs_token_daily`, `obs_watch_status`, `capture_run`). All owner free-text columns (`title_redacted`, `source_ref`, `file_path`, `title_short`, `summary_redacted`) live strictly in the 3 `owner_redacted` views (`v_unfinished_asks_owner`, `v_failed_reviews_owner_30d`, `v_logs_owner_24h`), pass `tracelib.redact()`, and are stripped by `team_publish.py`; `ask_meta.status` syncs `item.state`.
- **Retention:** `obs_span` (`tool_call`/`wait`) & `obs_log_entry` 30d; `obs_voice_event` 90d; `obs_session`, `obs_status_transition`, `obs_harness_tokens`, `obs_limit_event`, `obs_eval_case` 180d; `capture_run` 14d; `trace/cache/` 7d (~580 MB reclaimed); `obs_daily_rollup`, `obs_token_daily`, `ask_meta`, `obs_pr_review`, `install`, `obs_eval_run` **forever**. Weekly `wal_checkpoint(TRUNCATE)` + `incremental_vacuum`.
- **Zero silent drift:** Product harness coverage is already guarded by `TestObservabilityCoverage` + `TestDocTableMatchesRegistry` + `TestLinksModeMatchesScanner` (#3447). Extend CI with a matching central-schema drift test checking `obs_harness_registry`, `obs_event_registry`, `obs_safe_view`, and `tracelib.FORBIDDEN_COLUMNS`.

---

## 5. Conductor Querying, Agent Skill & One Dashboard Page

- **Central query CLI (`trace query` / `agent-deck stats` ops extension) + Hardened `--sql`:**
  - **17 `team_safe` saved queries** (`obs_saved_query`: `overview`, `harnesses`, `tokens`, `lane-tokens`, `time-today`, `limits`, `unfinished-asks`, `ask-cycle`, `reviews`, `failed-reviews`, `ci`, `voice`, `errors`, `logs`, `evals`, `watch`, `freshness`) + **3 `--owner` queries** (`unfinished-asks-owner`, `failed-reviews-owner`, `logs-owner`), outputting table, `--json`, or `--markdown`. Parameterized `--since`/`--harness`/`--host` run vetted parameterized handlers (never string-splicing fixed views).
  - **Hardened ad-hoc `--sql` (CTE-proof & comment-proof):** Opens ONLY `trace.db` (never `crm.db`), reads only `privacy_class = 'team_safe'` views from `obs_safe_view`, and materializes them as read-only tables in a **per-invocation in-memory SQLite snapshot on ONE pinned connection (`db.SetMaxOpenConns(1)` / single `*sql.Conn`)** where base tables (`event`, `ask_meta`, `obs_session`, `obs_pr_review_finding`, `item`) **do not exist**. On that exact connection it enforces `PRAGMA query_only=ON`, rejects SQL comments (`--`, `/*`), `;`, and `WITH`/`PRAGMA`/`ATTACH`/`DETACH` outside string literals (so `LIKE '%with%'` still works), installs `RegisterAuthorizer` (allow-listed functions incl. `like`/`glob`, blocking `zeroblob`/`randomblob`/`load_extension`/`printf`), sets `sqlite.Limit` (`LENGTH=1MiB`, `SQL_LENGTH=16KiB`, `COMPOUND_SELECT=5`, `EXPR_DEPTH=50`), bounds execution via `context.WithTimeout(5s)` (`modernc.org/sqlite` progress interrupt), and **enforces the 500-row cap in the result reader loop (`for rows.Next()`), never by SQL wrapping** (preventing `) LIMIT -1 --` bypass).
  - **Threat model for `--owner`:** Guards against accidental exposure in agent skills, saved queries, and team dashboards (additionally refused when `AGENTDECK_INSTANCE_ID` is set or stdin is not a TTY); it is not an OS isolation boundary against a same-uid process on deckbox, which already owns `0600` `trace.db`.
- **Agent Skill (`skills/observability/SKILL.md`):** Documents local `agent-deck stats` + central saved queries, view columns, and safe `--sql` recipes so conductors and workers answer operational questions from SQL instead of grepping logs.
- **ONE Consolidated Dashboard Page:** One new **Observability** page/tab inside `metrics-dashboard-20261018/dashboard/unified_build.py` (zero-npm ECharts, CSP, static `file://` + 5m Mac sync) driven by privacy-classified JSON (team build = `team_safe` views only; owner build adds `v_unfinished_asks_owner`, `v_failed_reviews_owner_30d`, and `v_logs_owner_24h`), retiring frozen `time-ledger/index.html`. Six panels: Fleet & Watch/Limits, All-Harness & Lane Tokens, Unfinished Asks & Cycle Time, Voice & Fleet Logs/Errors, PR Reviews & CI Health, and Eval Trends.

---

## 6. Evals Pipeline: Real-Run Datasets, Schedule & Regression Alerts

1. **Real-run anonymized datasets (SHA-256 manifest):** Studio `pane-*.log` -> `voice-replay/v1` via `parse-log.ts` allow-list; `agent-deck eval capture-pane <id> --anonymize` -> `status-corpus/corpus.json` (all harnesses); anonymized `sessions-YYYYMMDD.jsonl` windows -> `internal/health/testdata/replay/`; 1,051+ sealed `REVIEW-*.json` -> reviewer calibration metrics.
2. **Schedule -> `obs_eval_run` / `obs_eval_case`:** PR CI runs `eval-smoke.yml` + `check.py static --binary` + coverage/schema drift gates; nightly (`03:00 UTC`) runs `eval_smoke`, `run.sh --binary --flows` (8 tmux flows), voice replays, and populated `eval_full` (`*.eval.sh`, seam-C, session replays); weekly (`Sun 04:00 UTC`) runs `model-run.sh` (+ 4 promoted team-skill evals) using **only** dedicated `deck-secret` `conductor/CLAUDE_DEMO_TOKEN` (never shared OAuth accounts).
3. **Regression alerts:** Idempotent GitHub issue (`regression,automated`, matching `weekly-regression.yml`) + direct Discord/ntfy alert (never via conductor) on `>5%` pass drop or `>25%` p95 latency regression vs 14d baseline.

---

## 7. Remaining Phased Plan (~8–9 Worker-Days; Week 1 Product Already Done!)

| Ships in `agent-deck` (Opt-In, Local-Only) | Owner-Only Ops (`~/agent-deck-work/`) |
|---|---|
| *(Shipped)* `stats`, `status_history`, `cost_events`, `trace.db` v2, `obs/coverage`, `obs/fleet`, `/api/stats` | *(Shipped)* `trace.db` `0600`, `obs-collect.timer` (`obs_token_daily` + `obs_watch_*` + Studio snapshot) |
| **Remaining:** `antigravity`/`kimi`/`cursor` token readers, `gemini`/`pi`/`hermes`/`opencode` link scanners, `skills/observability/SKILL.md`, `eval capture-pane --anonymize`, `eval_full` CI wiring, optional web `/api/stats` UI | **Remaining:** `SCHEMA.sql` central migration + `0700` dir/cache tighten + broken-pipe fixes (`bm_job`, `test_run`, `asks_mine.py`, 32d ask blackout) + `reviews`/`limits`/`logs`/`voice` ingests + hardened `--sql` CLI + ONE `metrics-dashboard` Observability page + nightly/weekly evals & Discord/GH alerts |

- **Phase 1 (~3 worker-days) — Fix Central Pipes, Unify `trace.db` & Query/Skill:** Tighten `trace/` & `cache/` to `0700` + prune 638 MB cache; apply additive `SCHEMA.sql` (preserving live `obs_token_daily`); fix stale `bm_job`, 12,187 `test_run` `result=NULL` (`deck-gotest` JSON exit log), `DOCUMENTED_FREEZES`, and `views.sql`; add `asks_mine.py` + conductor ask-intake hook (ending 32d blackout), `reviews.py` (1,051+ seals), `limits.py`, `logs.py`, and 5m source-scrubbed Studio `voice.py`; ship hardened `--sql` + 17 saved queries and `skills/observability/SKILL.md`.
- **Phase 2 (~3 worker-days) — Fleet Rollout, Remaining Harness Parity & ONE Dashboard Page:** Roll out `stats collect` timers across all fleet boxes + fold Studio `sec-watch.py` onto `stats security --json`; close remaining product coverage gaps (`antigravity`/`kimi`/`cursor` tokens, `gemini`/`pi` path resolvers, `hermes`/`opencode` links); build the **ONE Observability page** in `metrics-dashboard` (retiring `time-ledger/index.html`) + optional web `/api/stats` view.
- **Phase 3 (~2.5 worker-days) — Closed-Loop Evals, Alerts & Retention:** Wire `flows.sh` + `check.py --binary` + `eval_full` into nightly/release CI; schedule weekly `model-run.sh` (dedicated `CLAUDE_DEMO_TOKEN`) + 4 team-skill evals; ship `eval capture-pane --anonymize` + voice replay ingest; enable idempotent GH issue + Discord alerts and weekly WAL vacuum/pruning.

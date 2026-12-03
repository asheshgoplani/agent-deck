-- =============================================================================
-- agent-deck Unified Observability, Evals & Unfinished-Asks Schema (Draft v1)
-- =============================================================================
-- Target engine : SQLite 3.45+ (WAL mode, busy_timeout=5000, foreign_keys=ON)
-- Topology      :
--   1. Per-box local DB   : ~/.local/share/agent-deck/observability/obs.db (0600, opt-in)
--   2. Central merged DB  : ~/agent-deck-work/trace/trace.db (extends existing 21 tables;
--                           team-safe redacted metadata; owner-only raw text never enters)
-- Privacy rule  : Metadata, counts, durations, error codes, and SHA-256 hashes ONLY.
--                 Zero raw prompts, zero spoken transcripts, zero email/CRM bodies,
--                 zero credentials/tokens/API keys, zero raw file paths in team views.
-- Compatibility : Additive-only on top of existing trace.db tables; forward-only
--                 schema_migrations + PRAGMA user_version.
-- =============================================================================

PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;
PRAGMA user_version = 1;

-- -----------------------------------------------------------------------------
-- 1. SCHEMA VERSIONING, REGISTRY & INGEST HEALTH
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS schema_migrations (
    version      INTEGER PRIMARY KEY,
    name         TEXT    NOT NULL UNIQUE,
    applied_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    checksum_sha TEXT    NOT NULL
);

INSERT OR IGNORE INTO schema_migrations (version, name, checksum_sha)
VALUES (1, '001_unified_observability_v1', 'draft-v1');

-- Multi-box host inventory (additive alongside legacy trace.db.host)
CREATE TABLE IF NOT EXISTS obs_host (
    name         TEXT PRIMARY KEY,              -- deckbox, studiobox, buildmac, g14, macbook, buddibox, sbbox, innobox, agentbox
    os           TEXT NOT NULL,                 -- linux | darwin
    role         TEXT NOT NULL,                 -- hub | voice-studio | build-lab | owner-laptop | team-box
    sync_mode    TEXT NOT NULL DEFAULT 'pull',  -- local | pull | push | manual
    last_seen_at TEXT,
    app_version  TEXT,
    cli_version  TEXT
);

-- Single source of truth mirroring internal/session/builtins.go + custom [tools.*]
-- CI drift gate checks this list against builtinTools() & internal/harness/table.go.
CREATE TABLE IF NOT EXISTS harness_registry (
    harness         TEXT PRIMARY KEY,           -- canonical tool name
    managed         INTEGER NOT NULL DEFAULT 0, -- 1 if in internal/harness/table.go
    capture_mode    TEXT    NOT NULL CHECK (capture_mode IN ('hooks', 'sse', 'transcript', 'pane_poll', 'external')),
    usage_parser    TEXT    NOT NULL CHECK (usage_parser IN ('recall_reader', 'statusline', 'api_log', 'none')),
    quota_supported INTEGER NOT NULL DEFAULT 0,
    added_in_ver    INTEGER NOT NULL DEFAULT 1
);

INSERT OR IGNORE INTO harness_registry (harness, managed, capture_mode, usage_parser, quota_supported) VALUES
    ('claude',      1, 'hooks',      'recall_reader', 1),
    ('codex',       1, 'hooks',      'recall_reader', 0),
    ('antigravity', 1, 'transcript', 'none',          0),
    ('hermes',      1, 'hooks',      'recall_reader', 0),
    ('pi',          1, 'hooks',      'recall_reader', 0),
    ('devin',       0, 'external',   'api_log',       0),
    ('gemini',      1, 'hooks',      'recall_reader', 0),
    ('opencode',    1, 'sse',        'recall_reader', 0),
    ('kimi',        1, 'hooks',      'none',          0),
    ('cursor',      0, 'hooks',      'none',          0),
    ('copilot',     0, 'hooks',      'none',          0),
    ('omp',         0, 'pane_poll',  'none',          0),
    ('crush',       0, 'pane_poll',  'none',          0),
    ('muse',        0, 'pane_poll',  'none',          0),
    ('deepseek',    0, 'pane_poll',  'none',          0),
    ('aider',       0, 'pane_poll',  'none',          0),
    ('shell',       0, 'pane_poll',  'none',          0);

-- Incremental cursors per (capturer, host) to eliminate full-table 15m rewrites
CREATE TABLE IF NOT EXISTS obs_ingest_cursor (
    capturer   TEXT NOT NULL,
    host       TEXT NOT NULL DEFAULT 'deckbox',
    cursor     TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (capturer, host)
);

-- Capture health (TTL 14d; linted by trace-lint; error truncated & scrubbed)
CREATE TABLE IF NOT EXISTS obs_capture_run (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    capturer      TEXT    NOT NULL,
    host          TEXT    NOT NULL DEFAULT 'deckbox',
    started_at    TEXT    NOT NULL,
    ended_at      TEXT    NOT NULL,
    duration_ms   INTEGER NOT NULL,
    ok            INTEGER NOT NULL CHECK (ok IN (0, 1)),
    rows_written  INTEGER NOT NULL DEFAULT 0,
    error_code    TEXT,
    error_summary TEXT                          -- scrubbed, <=200 chars, no paths/secrets
);
CREATE INDEX IF NOT EXISTS idx_obs_capture_run_recent
    ON obs_capture_run (capturer, host, started_at DESC);

-- -----------------------------------------------------------------------------
-- 2. SESSIONS, STATUS TRANSITIONS, TURNS, SPANS & TOKENS/COST (ALL HARNESSES)
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_session (
    session_uid       TEXT PRIMARY KEY,         -- "<host>:<profile>:<session_id>"
    host              TEXT NOT NULL,
    profile           TEXT NOT NULL,
    session_id        TEXT NOT NULL,
    harness           TEXT NOT NULL REFERENCES harness_registry(harness),
    group_path        TEXT,
    account_slot      TEXT,                     -- logical slot name only (never credentials/dirs)
    model             TEXT,
    parent_session_id TEXT,
    is_conductor      INTEGER NOT NULL DEFAULT 0,
    ask_code          TEXT,                     -- optional link to owner_ask.ask_code (e.g. ASK-230)
    lane_name         TEXT,                     -- redacted/safe lane slug
    created_at        TEXT NOT NULL,
    last_status       TEXT NOT NULL,            -- running|waiting|idle|error|starting|stopped|queued
    last_substate     TEXT,                     -- Honest-Status-v2 substate
    last_seen_at      TEXT NOT NULL,
    archived_at       TEXT,
    UNIQUE (host, profile, session_id)
);
CREATE INDEX IF NOT EXISTS idx_obs_session_harness_seen
    ON obs_session (harness, last_seen_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_session_host_status
    ON obs_session (host, last_status);
CREATE INDEX IF NOT EXISTS idx_obs_session_ask
    ON obs_session (ask_code) WHERE ask_code IS NOT NULL;

-- Append-only status transition history (fills state.db.status_changes latest-only gap)
-- TTL: 180d
CREATE TABLE IF NOT EXISTS obs_status_transition (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    session_uid   TEXT    NOT NULL REFERENCES obs_session(session_uid),
    host          TEXT    NOT NULL,
    harness       TEXT    NOT NULL REFERENCES harness_registry(harness),
    at            TEXT    NOT NULL,             -- UTC RFC3339 ms
    from_status   TEXT,
    to_status     TEXT    NOT NULL,
    substate      TEXT,                         -- usage_limit|auth_401|hook_lag|background_work|...
    dwell_ms      INTEGER,                      -- time spent in from_status
    source        TEXT    NOT NULL,             -- events_bus|hook|sse|pane_poll
    UNIQUE (session_uid, at, to_status, source)
);
CREATE INDEX IF NOT EXISTS idx_obs_status_trans_at
    ON obs_status_transition (at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_status_trans_harness
    ON obs_status_transition (harness, to_status, at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_status_trans_substate
    ON obs_status_transition (substate, at DESC) WHERE substate IS NOT NULL;

-- Append-only turn & tool spans (unifies internal/trace spans + session.turn bus events)
-- TTL: 30d for tool_call/wait, 180d for turn
CREATE TABLE IF NOT EXISTS obs_span (
    span_uid          TEXT    PRIMARY KEY,      -- "<host>:<span_id>"
    session_uid       TEXT    REFERENCES obs_session(session_uid), -- nullable for host/CLI op_timing spans
    host              TEXT    NOT NULL,
    harness           TEXT    REFERENCES harness_registry(harness), -- nullable for host/CLI op_timing spans
    parent_span_uid   TEXT,
    kind              TEXT    NOT NULL CHECK (kind IN ('turn', 'tool_call', 'subagent', 'wait', 'op_timing')),
    name              TEXT    NOT NULL,         -- tool name or op name (e.g. Bash, web.menu); never prompt text
    model             TEXT,
    account_slot      TEXT,
    started_at        TEXT    NOT NULL,
    ended_at          TEXT,
    duration_ms       INTEGER,
    status            TEXT    NOT NULL DEFAULT 'unset' CHECK (status IN ('ok', 'error', 'timeout', 'cancelled', 'unset')),
    error_code        TEXT,
    tokens_in         INTEGER DEFAULT 0,
    tokens_out        INTEGER DEFAULT 0,
    tokens_cache_read INTEGER DEFAULT 0,
    tokens_cache_write INTEGER DEFAULT 0,
    cost_microdollars INTEGER DEFAULT 0,        -- integer micro-USD avoids float drift
    attrs_json        TEXT                      -- allow-listed scalar attrs only; zero prompt text
);
CREATE INDEX IF NOT EXISTS idx_obs_span_started
    ON obs_span (started_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_span_session_kind
    ON obs_span (session_uid, kind, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_span_harness_kind
    ON obs_span (harness, kind, started_at DESC);

-- Dedicated append-only token & cost ledger (fixes state.db cost_events=0 & 6-harness gap)
-- TTL: 180d (daily rollups kept forever in obs_daily_rollup)
CREATE TABLE IF NOT EXISTS obs_token_cost (
    event_uid           TEXT    PRIMARY KEY,    -- deterministic hash(host,source,session_id,turn_or_file_key)
    host                TEXT    NOT NULL,
    session_uid         TEXT,                   -- nullable for host-level/unlinked backfill
    harness             TEXT    NOT NULL REFERENCES harness_registry(harness),
    account_slot        TEXT    NOT NULL DEFAULT 'default',
    model               TEXT    NOT NULL DEFAULT 'unknown',
    at                  TEXT    NOT NULL,
    input_tokens        INTEGER NOT NULL DEFAULT 0,
    output_tokens       INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens   INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens  INTEGER NOT NULL DEFAULT 0,
    cost_microdollars   INTEGER NOT NULL DEFAULT 0,
    estimated           INTEGER NOT NULL DEFAULT 0, -- 1 if priced from local rate table vs provider total
    source              TEXT    NOT NULL            -- cost_event_json|recall_reader|statusline|api_log
);
CREATE INDEX IF NOT EXISTS idx_obs_token_cost_at
    ON obs_token_cost (at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_token_cost_acct_model
    ON obs_token_cost (account_slot, harness, model, at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_token_cost_harness_at
    ON obs_token_cost (harness, at DESC);

-- -----------------------------------------------------------------------------
-- 3. ACCOUNT QUOTA & RATE-LIMIT EVENTS (ALL BOXES, ALL HARNESSES)
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_limit_event (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    host          TEXT    NOT NULL,
    harness       TEXT    NOT NULL REFERENCES harness_registry(harness),
    account_slot  TEXT    NOT NULL,
    session_uid   TEXT,
    at            TEXT    NOT NULL,
    kind          TEXT    NOT NULL CHECK (kind IN ('quota_sample', 'warn_80', 'critical_95', 'blocked', 'auth_401', 'payment', 'cleared')),
    window        TEXT,                         -- five_hour|seven_day|daily|spend|unknown
    percent_used  REAL,                         -- 0..100 when known
    resets_at     TEXT,                         -- UTC ISO when known
    alert_sent    INTEGER NOT NULL DEFAULT 0,   -- 1 if owner Discord/ntfy alert fired
    source        TEXT    NOT NULL,             -- quota_cache|limit_watch|hook|pane_scan
    dedup_key     TEXT    NOT NULL,
    UNIQUE (dedup_key)
);
CREATE INDEX IF NOT EXISTS idx_obs_limit_acct_at
    ON obs_limit_event (account_slot, harness, at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_limit_kind_at
    ON obs_limit_event (kind, at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_limit_harness_kind_at
    ON obs_limit_event (harness, kind, at DESC);

-- -----------------------------------------------------------------------------
-- 4. CI RUNS, TEST RUNS, PR REVIEWS & DEPLOYS
-- -----------------------------------------------------------------------------

-- Unified CI + local deck-test + build-lab test runs (closes 12k NULL result gap)
CREATE TABLE IF NOT EXISTS obs_ci_run (
    run_uid       TEXT    PRIMARY KEY,          -- "gh:<run_id>" | "decktest:<host>:<id>" | "lab:<host>:<id>"
    source        TEXT    NOT NULL CHECK (source IN ('github_actions', 'deck_test', 'buildmac', 'studiobox', 'vitest')),
    host          TEXT    NOT NULL,
    repo          TEXT    NOT NULL DEFAULT 'asheshgoplani/agent-deck',
    workflow      TEXT    NOT NULL,
    pr_number     INTEGER,
    head_sha      TEXT,
    lane_name     TEXT,
    started_at    TEXT    NOT NULL,
    ended_at      TEXT,
    duration_s    REAL,
    queue_wait_s  REAL,
    passed_count  INTEGER,
    failed_count  INTEGER,
    result        TEXT    NOT NULL CHECK (result IN ('pass', 'fail', 'cancelled', 'timeout', 'running', 'unknown')),
    flaky_rerun   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_obs_ci_run_started
    ON obs_ci_run (started_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_ci_run_pr
    ON obs_ci_run (pr_number, started_at DESC) WHERE pr_number IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_obs_ci_run_workflow_result
    ON obs_ci_run (workflow, result, started_at DESC);

-- Sealed PR / lane review verdicts (ingests ~/agent-deck-work/**/REVIEW-*.json)
CREATE TABLE IF NOT EXISTS obs_pr_review (
    review_uid      TEXT    PRIMARY KEY,        -- sha256 of canonical REVIEW-<sha12>.json path + commit
    pr_number       INTEGER,
    lane_name       TEXT,
    ask_code        TEXT,
    commit_sha      TEXT    NOT NULL,
    round_num       INTEGER NOT NULL DEFAULT 1,
    reviewer_raw    TEXT    NOT NULL,           -- original reviewer field
    reviewer_family TEXT    NOT NULL CHECK (reviewer_family IN ('claude', 'codex', 'fable', 'neon', 'human', 'other')),
    verdict         TEXT    NOT NULL CHECK (verdict IN ('passed', 'rework', 'failed', 'blocked', 'not-run', 'human')),
    seal_valid      INTEGER NOT NULL CHECK (seal_valid IN (0, 1)),
    security_checked INTEGER NOT NULL DEFAULT 0,
    checks_run      INTEGER NOT NULL DEFAULT 0,
    checks_skipped  INTEGER NOT NULL DEFAULT 0,
    blockers        INTEGER NOT NULL DEFAULT 0,
    majors          INTEGER NOT NULL DEFAULT 0,
    minors          INTEGER NOT NULL DEFAULT 0,
    nits            INTEGER NOT NULL DEFAULT 0,
    reviewed_at     TEXT    NOT NULL            -- normalized UTC ISO
);
CREATE INDEX IF NOT EXISTS idx_obs_pr_review_pr
    ON obs_pr_review (pr_number, round_num) WHERE pr_number IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_obs_pr_review_reviewed
    ON obs_pr_review (reviewed_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_pr_review_family_verdict
    ON obs_pr_review (reviewer_family, verdict, reviewed_at DESC);

CREATE TABLE IF NOT EXISTS obs_pr_review_finding (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    review_uid  TEXT    NOT NULL REFERENCES obs_pr_review(review_uid) ON DELETE CASCADE,
    finding_id  TEXT    NOT NULL,
    severity    TEXT    NOT NULL CHECK (severity IN ('blocker', 'major', 'minor', 'nit')),
    file_path   TEXT    NOT NULL,               -- repo-relative path only (never absolute host path)
    line_num    INTEGER NOT NULL,
    category    TEXT,                           -- security|race|correctness|test|style|other
    title_short TEXT    NOT NULL,               -- scrubbed <=160 chars
    UNIQUE (review_uid, finding_id)
);
CREATE INDEX IF NOT EXISTS idx_obs_finding_sev_file
    ON obs_pr_review_finding (severity, file_path);

-- Releases, deploys & installs across every host & target (CLI, Mac app, voice, phone, gateway)
CREATE TABLE IF NOT EXISTS obs_deploy (
    deploy_uid    TEXT    PRIMARY KEY,          -- deterministic hash(target,host,version,deployed_at)
    target        TEXT    NOT NULL CHECK (target IN ('cli', 'macapp', 'voice_daemon', 'phone_apk', 'gateway', 'dashboard')),
    host          TEXT    NOT NULL,
    version       TEXT    NOT NULL,
    from_version  TEXT,
    commit_sha    TEXT,
    trigger       TEXT    NOT NULL,             -- auto_timer|manual|rc_preview|release|publish
    deployed_at   TEXT    NOT NULL,
    ok            INTEGER NOT NULL CHECK (ok IN (0, 1)),
    verified_at   TEXT,
    rollback_ref  TEXT
);
CREATE INDEX IF NOT EXISTS idx_obs_deploy_target_at
    ON obs_deploy (target, host, deployed_at DESC);

-- -----------------------------------------------------------------------------
-- 5. STUDIO VOICE & PHONE / WEB / DAEMON ERRORS (SCRUBBED METADATA ONLY)
-- -----------------------------------------------------------------------------

-- Scrubbed voice metrics from Studio changes.log, live.jsonl, pane-*.log
-- ZERO raw spoken/heard text stored here (word_count + timing + decision only).
-- TTL: 90d
CREATE TABLE IF NOT EXISTS obs_voice_event (
    event_uid        TEXT    PRIMARY KEY,       -- deterministic hash(host,source,at,seq,event_type)
    host             TEXT    NOT NULL DEFAULT 'studiobox',
    at               TEXT    NOT NULL,
    event_type       TEXT    NOT NULL CHECK (event_type IN (
        'utterance', 'reply', 'barge_in', 'held_dropped', 'reply_unheard',
        'mic_drop', 'link_drop', 'speaker_reject', 'setting_change', 'power', 'error'
    )),
    audio_source     TEXT,                      -- glasses|mic|phone|unknown
    decision         TEXT,                      -- cut|kept|drained|replaced|barge-in|dropped|ok
    reason           TEXT,                      -- short enum/code, never speech text
    onset_to_pause_ms INTEGER,                  -- barge-in pause latency
    sent_to_audible_ms INTEGER,                 -- TTS first-audio latency
    stt_ms           INTEGER,
    word_count       INTEGER,
    speaker_sim      REAL,                      -- speaker verification similarity score
    source           TEXT    NOT NULL           -- live_jsonl|pane_log|changes_log|phone_trail
);
CREATE INDEX IF NOT EXISTS idx_obs_voice_at
    ON obs_voice_event (at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_voice_type_at
    ON obs_voice_event (event_type, at DESC);

-- Unified scrubbed errors across phone APK, tsgate gateway, web UI, daemon, harnesses
-- TTL: 90d
CREATE TABLE IF NOT EXISTS obs_error_event (
    error_uid    TEXT    PRIMARY KEY,           -- deterministic hash(host,component,at,code,fingerprint)
    host         TEXT    NOT NULL,
    component    TEXT    NOT NULL CHECK (component IN ('web', 'phone', 'gateway', 'daemon', 'cli', 'voice', 'harness', 'ingest', 'conductor')),
    harness      TEXT,
    session_uid  TEXT,
    at           TEXT    NOT NULL,
    severity     TEXT    NOT NULL CHECK (severity IN ('fatal', 'error', 'warn')),
    error_code   TEXT    NOT NULL,              -- HTTP 500, auth_401, sse_disconnect, timeout, hook_lag, ...
    route_or_op  TEXT,                          -- normalized route template / op name (no IDs/tokens)
    fingerprint  TEXT    NOT NULL,              -- sha256[:16] of normalized message template
    summary      TEXT    NOT NULL,              -- scrubbed <=160 chars, zero secrets/paths/prompts
    count        INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_obs_error_at
    ON obs_error_event (at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_error_comp_code
    ON obs_error_event (component, error_code, at DESC);

-- -----------------------------------------------------------------------------
-- 6. OWNER ASKS & MINED UNFINISHED ASKS (UNIFIED ACROSS ALL SOURCES)
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_owner_ask (
    ask_code        TEXT    PRIMARY KEY,        -- "ASK-229" or mined "MINED-<src>-<hash8>"
    source_system   TEXT    NOT NULL CHECK (source_system IN (
        'crm_ask', 'todo_md', 'ship_ledger', 'task_log', 'macapp_asks', 'owner_ideas', 'lane_prompt', 'discord'
    )),
    source_ref      TEXT    NOT NULL,           -- e.g. "todo.md:L242", "crm.db:owner_ask#229"
    channel         TEXT,                       -- telegram|discord|terminal|voice|relay|doc
    kind            TEXT    NOT NULL DEFAULT 'other' CHECK (kind IN ('feature', 'bug', 'process', 'observability', 'evals', 'question', 'other')),
    title_redacted  TEXT    NOT NULL,           -- scrubbed <=160 chars, safe for team views
    status          TEXT    NOT NULL CHECK (status IN (
        'said', 'accepted', 'building', 'in_review', 'merged', 'released',
        'installed', 'verified', 'done', 'answered', 'dropped', 'superseded'
    )),
    said_at         TEXT    NOT NULL,
    started_at      TEXT,
    merged_at       TEXT,
    released_at     TEXT,
    installed_at    TEXT,
    done_at         TEXT,
    linked_pr       INTEGER,
    linked_lane     TEXT,
    linked_session  TEXT,
    blocker_code    TEXT,
    dedup_parent    TEXT    REFERENCES obs_owner_ask(ask_code),
    updated_at      TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_obs_ask_status_said
    ON obs_owner_ask (status, said_at);
CREATE INDEX IF NOT EXISTS idx_obs_ask_source
    ON obs_owner_ask (source_system, status);

-- -----------------------------------------------------------------------------
-- 7. EVALS: DATASETS, SCHEDULED RUNS & REGRESSION TRACKING
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_eval_run (
    eval_run_uid    TEXT    PRIMARY KEY,        -- "<suite>:<host>:<started_at>:<sha8>"
    suite           TEXT    NOT NULL,           -- eval_smoke|eval_full|skill_det|skill_flows|skill_model|status_corpus|voice_replay|review_cal
    trigger         TEXT    NOT NULL CHECK (trigger IN ('pr_ci', 'nightly', 'weekly', 'release', 'manual')),
    host            TEXT    NOT NULL,
    commit_sha      TEXT    NOT NULL,
    dataset_version TEXT    NOT NULL,           -- sha256[:16] of fixture/corpus manifest
    harness         TEXT,                       -- null for multi-harness/repo suites
    model           TEXT,                       -- populated for model-graded runs
    started_at      TEXT    NOT NULL,
    ended_at        TEXT,
    duration_s      REAL,
    total_cases     INTEGER NOT NULL,
    passed_cases    INTEGER NOT NULL,
    failed_cases    INTEGER NOT NULL,
    flaky_cases     INTEGER NOT NULL DEFAULT 0,
    pass_rate       REAL    NOT NULL,           -- 0.0 .. 1.0
    p95_ms          REAL,                       -- optional latency metric (e.g. voice barge-in)
    tokens_in       INTEGER DEFAULT 0,
    tokens_out      INTEGER DEFAULT 0,
    regressed       INTEGER NOT NULL DEFAULT 0, -- 1 if >5% pass drop or >25% p95 regression vs 14d baseline
    alert_ref       TEXT                        -- GitHub issue URL or alert ID if filed
);
CREATE INDEX IF NOT EXISTS idx_obs_eval_suite_started
    ON obs_eval_run (suite, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_eval_regressed
    ON obs_eval_run (regressed, started_at DESC) WHERE regressed = 1;

CREATE TABLE IF NOT EXISTS obs_eval_case (
    eval_run_uid TEXT    NOT NULL REFERENCES obs_eval_run(eval_run_uid) ON DELETE CASCADE,
    case_id      TEXT    NOT NULL,
    category     TEXT,                          -- e.g. barge_in, status_claude, send_reply, review_sec
    status       TEXT    NOT NULL CHECK (status IN ('pass', 'fail', 'flaky', 'skip')),
    duration_ms  INTEGER,
    metric_val   REAL,                          -- case-specific numeric metric (e.g. pause_ms)
    detail_code  TEXT,                          -- scrubbed failure reason code
    PRIMARY KEY (eval_run_uid, case_id)
);
CREATE INDEX IF NOT EXISTS idx_obs_eval_case_fail
    ON obs_eval_case (case_id, status) WHERE status IN ('fail', 'flaky');

-- -----------------------------------------------------------------------------
-- 8. DAILY ROLLUPS (KEPT FOREVER AFTER RAW 30d/90d/180d TTL PRUNING)
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_daily_rollup (
    day_utc         TEXT    NOT NULL,           -- YYYY-MM-DD
    host            TEXT    NOT NULL,
    harness         TEXT    NOT NULL,
    account_slot    TEXT    NOT NULL DEFAULT 'all',
    sessions_active INTEGER NOT NULL DEFAULT 0,
    turns_count     INTEGER NOT NULL DEFAULT 0,
    tool_calls      INTEGER NOT NULL DEFAULT 0,
    errors_count    INTEGER NOT NULL DEFAULT 0,
    limit_hits      INTEGER NOT NULL DEFAULT 0,
    tokens_in       INTEGER NOT NULL DEFAULT 0,
    tokens_out      INTEGER NOT NULL DEFAULT 0,
    cost_microdollars INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day_utc, host, harness, account_slot)
);

-- -----------------------------------------------------------------------------
-- 9. SAVED QUERY CATALOG (FOR `agent-deck stats <name>` & AGENT SKILL)
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_saved_query (
    name        TEXT PRIMARY KEY,
    view_name   TEXT NOT NULL,
    description TEXT NOT NULL,
    sql_text    TEXT NOT NULL,
    safe_for_agents INTEGER NOT NULL DEFAULT 1 CHECK (safe_for_agents IN (0, 1))
);

-- -----------------------------------------------------------------------------
-- 10. SAFE READ-ONLY VIEWS (QUERYABLE BY AGENTS, CLI & ONE DASHBOARD PAGE)
-- -----------------------------------------------------------------------------

-- 1) 24-hour fleet overview
CREATE VIEW IF NOT EXISTS v_overview_24h AS
SELECT
    (SELECT COUNT(*) FROM obs_session WHERE last_seen_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS sessions_24h,
    (SELECT COUNT(*) FROM obs_session WHERE last_status = 'error') AS sessions_in_error,
    (SELECT COUNT(*) FROM obs_span WHERE kind = 'turn' AND started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS turns_24h,
    (SELECT ROUND(COALESCE(SUM(cost_microdollars), 0) / 1000000.0, 4) FROM obs_token_cost WHERE at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS cost_usd_24h,
    (SELECT COUNT(*) FROM obs_limit_event WHERE kind IN ('warn_80', 'critical_95', 'blocked', 'auth_401') AND at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS limit_alerts_24h,
    (SELECT COUNT(*) FROM obs_error_event WHERE at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS errors_24h,
    (SELECT COUNT(*) FROM obs_owner_ask WHERE status NOT IN ('done', 'answered', 'dropped', 'superseded') AND dedup_parent IS NULL) AS open_asks_total,
    (SELECT COUNT(*) FROM obs_eval_run WHERE regressed = 1 AND started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')) AS eval_regressions_7d;

-- 2) All-harness activity & reliability (7d) — keyed off harness_registry so new harnesses always appear
CREATE VIEW IF NOT EXISTS v_harness_activity_7d AS
SELECT
    h.harness,
    h.managed,
    h.capture_mode,
    h.usage_parser,
    COUNT(DISTINCT s.session_uid) AS sessions_7d,
    COALESCE((
        SELECT COUNT(*) FROM obs_span sp
        WHERE sp.harness = h.harness AND sp.kind = 'turn'
          AND sp.started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
    ), 0) AS turns_7d,
    COALESCE((
        SELECT ROUND(AVG(sp.duration_ms), 1) FROM obs_span sp
        WHERE sp.harness = h.harness AND sp.kind = 'turn' AND sp.duration_ms IS NOT NULL
          AND sp.started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
    ), 0.0) AS avg_turn_ms_7d,
    COALESCE((
        SELECT SUM(tc.input_tokens + tc.output_tokens) FROM obs_token_cost tc
        WHERE tc.harness = h.harness AND tc.at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
    ), 0) AS tokens_7d,
    COALESCE((
        SELECT ROUND(SUM(tc.cost_microdollars) / 1000000.0, 4) FROM obs_token_cost tc
        WHERE tc.harness = h.harness AND tc.at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
    ), 0.0) AS cost_usd_7d,
    COALESCE((
        SELECT COUNT(*) FROM obs_limit_event le
        WHERE le.harness = h.harness AND le.kind IN ('blocked', 'auth_401')
          AND le.at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
    ), 0) AS limit_blocks_7d
FROM harness_registry h
LEFT JOIN obs_session s
    ON s.harness = h.harness
   AND s.last_seen_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
GROUP BY h.harness, h.managed, h.capture_mode, h.usage_parser
ORDER BY sessions_7d DESC, h.managed DESC, h.harness;

-- 3) Tokens & cost per account slot, harness, and model (30d)
CREATE VIEW IF NOT EXISTS v_cost_by_account_model_30d AS
SELECT
    account_slot,
    harness,
    model,
    COUNT(*) AS events,
    SUM(input_tokens) AS input_tokens,
    SUM(output_tokens) AS output_tokens,
    SUM(cache_read_tokens) AS cache_read_tokens,
    SUM(cache_write_tokens) AS cache_write_tokens,
    ROUND(SUM(cost_microdollars) / 1000000.0, 4) AS cost_usd,
    MAX(at) AS last_at
FROM obs_token_cost
WHERE at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-30 days')
GROUP BY account_slot, harness, model
ORDER BY cost_usd DESC, input_tokens DESC;

-- 4) Latest quota/limit state per (account_slot, harness, window)
CREATE VIEW IF NOT EXISTS v_account_limits_current AS
WITH ranked AS (
    SELECT
        host, harness, account_slot, COALESCE(window, 'unknown') AS window,
        kind, percent_used, resets_at, at, source,
        ROW_NUMBER() OVER (
            PARTITION BY harness, account_slot, COALESCE(window, 'unknown')
            ORDER BY at DESC, id DESC
        ) AS rn
    FROM obs_limit_event
)
SELECT host, harness, account_slot, window, kind, percent_used, resets_at, at, source
FROM ranked
WHERE rn = 1
ORDER BY CASE kind WHEN 'blocked' THEN 1 WHEN 'auth_401' THEN 2 WHEN 'critical_95' THEN 3 WHEN 'warn_80' THEN 4 ELSE 5 END, account_slot;

-- 5) Unfinished & mined owner asks ranked by age and risk
CREATE VIEW IF NOT EXISTS v_unfinished_asks AS
SELECT
    ask_code,
    source_system,
    source_ref,
    kind,
    status,
    title_redacted,
    linked_pr,
    linked_lane,
    blocker_code,
    said_at,
    ROUND(julianday('now') - julianday(said_at), 1) AS age_days,
    CASE
        WHEN status IN ('released', 'installed', 'verified') THEN 'shipped_not_closed'
        WHEN linked_pr IS NULL AND linked_lane IS NULL THEN 'unlinked_orphan'
        WHEN blocker_code IS NOT NULL THEN 'blocked'
        ELSE 'in_flight'
    END AS attention_bucket
FROM obs_owner_ask
WHERE status NOT IN ('done', 'answered', 'dropped', 'superseded')
  AND dedup_parent IS NULL
ORDER BY age_days DESC, ask_code;

-- 6) Owner ask -> done / release / install cycle times (hours)
CREATE VIEW IF NOT EXISTS v_ask_cycle_time AS
SELECT
    ask_code,
    kind,
    status,
    said_at,
    ROUND((julianday(started_at) - julianday(said_at)) * 24.0, 2) AS said_to_start_h,
    ROUND((julianday(merged_at) - julianday(said_at)) * 24.0, 2) AS said_to_merge_h,
    ROUND((julianday(released_at) - julianday(said_at)) * 24.0, 2) AS said_to_release_h,
    ROUND((julianday(installed_at) - julianday(said_at)) * 24.0, 2) AS said_to_install_h,
    ROUND((julianday(done_at) - julianday(said_at)) * 24.0, 2) AS said_to_done_h
FROM obs_owner_ask
WHERE dedup_parent IS NULL;

-- 7) PR review verdicts, rounds & finding density (30d)
CREATE VIEW IF NOT EXISTS v_pr_review_stats_30d AS
SELECT
    reviewer_family,
    COUNT(*) AS reviews,
    SUM(CASE WHEN verdict = 'passed' THEN 1 ELSE 0 END) AS passed,
    SUM(CASE WHEN verdict = 'rework' THEN 1 ELSE 0 END) AS rework,
    SUM(CASE WHEN verdict IN ('failed', 'blocked') THEN 1 ELSE 0 END) AS failed_or_blocked,
    ROUND(100.0 * SUM(CASE WHEN verdict = 'rework' THEN 1 ELSE 0 END) / MAX(COUNT(*), 1), 1) AS rework_pct,
    ROUND(AVG(round_num), 2) AS avg_round,
    SUM(blockers) AS blockers,
    SUM(majors) AS majors,
    SUM(minors) AS minors,
    SUM(CASE WHEN seal_valid = 0 THEN 1 ELSE 0 END) AS invalid_seals
FROM obs_pr_review
WHERE reviewed_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-30 days')
GROUP BY reviewer_family
ORDER BY reviews DESC;

-- 8) CI & local deck-test health by workflow (7d)
CREATE VIEW IF NOT EXISTS v_ci_health_7d AS
SELECT
    source,
    workflow,
    COUNT(*) AS runs,
    SUM(CASE WHEN result = 'pass' THEN 1 ELSE 0 END) AS passed,
    SUM(CASE WHEN result IN ('fail', 'timeout') THEN 1 ELSE 0 END) AS failed,
    SUM(CASE WHEN result = 'unknown' THEN 1 ELSE 0 END) AS unknown_res,
    SUM(flaky_rerun) AS flaky_reruns,
    ROUND(100.0 * SUM(CASE WHEN result = 'pass' THEN 1 ELSE 0 END) / MAX(COUNT(*), 1), 1) AS pass_pct,
    ROUND(AVG(duration_s), 1) AS avg_duration_s,
    ROUND(AVG(queue_wait_s), 1) AS avg_queue_s
FROM obs_ci_run
WHERE started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
GROUP BY source, workflow
ORDER BY failed DESC, runs DESC;

-- 9) Studio voice health & latency (24h)
CREATE VIEW IF NOT EXISTS v_voice_health_24h AS
SELECT
    COALESCE(audio_source, 'unknown') AS audio_source,
    COUNT(*) AS events,
    SUM(CASE WHEN event_type = 'utterance' THEN 1 ELSE 0 END) AS utterances,
    SUM(CASE WHEN event_type = 'reply' THEN 1 ELSE 0 END) AS replies,
    SUM(CASE WHEN event_type = 'barge_in' AND decision = 'cut' THEN 1 ELSE 0 END) AS barge_cuts,
    SUM(CASE WHEN event_type = 'barge_in' AND decision = 'kept' THEN 1 ELSE 0 END) AS barge_kept,
    SUM(CASE WHEN event_type IN ('held_dropped', 'reply_unheard', 'mic_drop', 'link_drop') THEN 1 ELSE 0 END) AS drops,
    ROUND(AVG(onset_to_pause_ms), 1) AS avg_barge_pause_ms,
    MAX(onset_to_pause_ms) AS max_barge_pause_ms,
    ROUND(AVG(sent_to_audible_ms), 1) AS avg_tts_audible_ms
FROM obs_voice_event
WHERE at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')
GROUP BY COALESCE(audio_source, 'unknown');

-- 10) Phone / web / daemon / gateway errors grouped (24h)
CREATE VIEW IF NOT EXISTS v_errors_recent_24h AS
SELECT
    host,
    component,
    error_code,
    route_or_op,
    severity,
    SUM(count) AS occurrences,
    MAX(at) AS last_seen_at,
    MIN(summary) AS sample_summary
FROM obs_error_event
WHERE at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')
GROUP BY host, component, error_code, route_or_op, severity
ORDER BY occurrences DESC, last_seen_at DESC;

-- 11) Eval trends & regressions (30d)
CREATE VIEW IF NOT EXISTS v_eval_trends_30d AS
SELECT
    suite,
    trigger,
    COUNT(*) AS runs_30d,
    ROUND(100.0 * AVG(pass_rate), 1) AS avg_pass_pct,
    ROUND(100.0 * MIN(pass_rate), 1) AS min_pass_pct,
    SUM(flaky_cases) AS total_flaky_cases,
    SUM(regressed) AS regressions_30d,
    ROUND(AVG(p95_ms), 1) AS avg_p95_ms,
    MAX(started_at) AS last_run_at
FROM obs_eval_run
WHERE started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-30 days')
GROUP BY suite, trigger
ORDER BY regressions_30d DESC, suite;

-- 12) Ingest & multi-box freshness monitor (alerts when any collector/host stalls)
CREATE VIEW IF NOT EXISTS v_ingest_freshness AS
WITH latest AS (
    SELECT
        capturer, host, started_at, ended_at, duration_ms, ok, rows_written, error_code,
        ROW_NUMBER() OVER (PARTITION BY capturer, host ORDER BY started_at DESC, id DESC) AS rn
    FROM obs_capture_run
)
SELECT
    capturer,
    host,
    ended_at AS last_run_at,
    ROUND((julianday('now') - julianday(ended_at)) * 1440.0, 1) AS age_minutes,
    duration_ms,
    ok,
    rows_written,
    error_code
FROM latest
WHERE rn = 1
ORDER BY ok ASC, age_minutes DESC;

-- Seed saved query catalog for `agent-deck stats <name>` & agent skill discovery
INSERT OR REPLACE INTO obs_saved_query (name, view_name, description, sql_text, safe_for_agents) VALUES
    ('overview',        'v_overview_24h',              '24h fleet KPIs: sessions, turns, cost, limits, errors, open asks, eval regressions', 'SELECT * FROM v_overview_24h;', 1),
    ('harnesses',       'v_harness_activity_7d',       '7d activity, turn latency, tokens, cost & limit blocks across all registered harnesses', 'SELECT * FROM v_harness_activity_7d;', 1),
    ('costs',           'v_cost_by_account_model_30d', '30d tokens and USD cost by account slot, harness, and model', 'SELECT * FROM v_cost_by_account_model_30d;', 1),
    ('limits',          'v_account_limits_current',    'Latest quota % and block/reset state per account slot and harness', 'SELECT * FROM v_account_limits_current;', 1),
    ('unfinished-asks', 'v_unfinished_asks',           'All open/mined owner asks ranked by age with attention bucket', 'SELECT * FROM v_unfinished_asks LIMIT 50;', 1),
    ('ask-cycle',       'v_ask_cycle_time',            'Owner ask -> start/merge/release/install/done hours', 'SELECT * FROM v_ask_cycle_time ORDER BY said_at DESC LIMIT 50;', 1),
    ('reviews',         'v_pr_review_stats_30d',       '30d sealed review pass/rework rates, rounds & finding severity by reviewer family', 'SELECT * FROM v_pr_review_stats_30d;', 1),
    ('ci',              'v_ci_health_7d',              '7d CI & deck-test pass rate, duration, queue wait & flaky reruns', 'SELECT * FROM v_ci_health_7d;', 1),
    ('voice',           'v_voice_health_24h',          '24h Studio voice turns, barge-in pause latency, TTS audible latency & drops', 'SELECT * FROM v_voice_health_24h;', 1),
    ('errors',          'v_errors_recent_24h',         '24h grouped scrubbed errors across phone, web, gateway, daemon & harnesses', 'SELECT * FROM v_errors_recent_24h LIMIT 50;', 1),
    ('evals',           'v_eval_trends_30d',           '30d eval suite pass rates, flakiness & regression counts', 'SELECT * FROM v_eval_trends_30d;', 1),
    ('freshness',       'v_ingest_freshness',          'Per-capturer and per-host ingest age, runtime & failure status', 'SELECT * FROM v_ingest_freshness;', 1);

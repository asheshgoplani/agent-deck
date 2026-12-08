-- =============================================================================
-- agent-deck Central Ops Observability, Logs, Evals & Asks Schema (v4 - Dec 8)
-- =============================================================================
-- Target engine : SQLite 3.45+ (WAL mode).
-- Per-connection pragmas (MUST be set by every opener, not persisted in DDL):
--   PRAGMA foreign_keys = ON;
--   PRAGMA busy_timeout = 5000;
--   PRAGMA query_only = ON;  -- mandatory on all read-only / --sql connections
--
-- Scope (two stores, reconciled with origin/main v1.16.44+ @ dd0f2e82):
--   1. Per-profile product stores (ALREADY SHIPPED in #3438, #3446-#3450,
--      #3452-#3453, #3464-#3467 — DO NOT duplicate here):
--      - <profileDir>/state.db (0600): instances, cost_events (multi-account
--        transcript sync + est. USD local only), status_changes, status_history
--        (append-only trigger, <2 WAL frames/change).
--      - <profileDir>/trace.db (SchemaVersion=2, 0600): traces, spans, events,
--        obs_security_signal, obs_security_state, obs_session_link,
--        obs_session_error, obs_scan_cursor.
--      - <profileDir>/obs/snapshot.json & fleet/<box>.json (0600).
--   2. This file = Central ops ~/agent-deck-work/trace/trace.db (file 0600 live;
--      tighten dir + cache/ to 0700). Extends existing 21 ops tables + 4 live
--      Dec 6 collector tables (obs_token_daily, obs_watch_status,
--      obs_watch_alert_count, obs_watch_tokens_daily) additively.
--      IMPORTANT: Do NOT ALTER obs_token_daily (live collect_obs.py uses
--      positional 12-column INSERTs).
--
-- Privacy rule  : Tokens, counts, durations, enum/error codes, SHA-256 hashes
--                 ONLY. Zero dollar/price columns in central trace.db (matches
--                 live collect_obs.py and trace-lint FORBIDDEN_COLUMNS; est. USD
--                 stays local per box in `agent-deck stats`). Raw speech/prompts/
--                 logs are scrubbed ON THE SOURCE BOX before SSH.
-- Threat model  : `obs_safe_view` + in-memory snapshot + authorizer prevent
--                 accidental surfacing of owner_redacted or base-table data via
--                 agent skills, saved queries, and team dashboard exports.
--                 `--owner` is an accidental-exposure guard (refused when
--                 AGENTDECK_INSTANCE_ID is set or stdin is non-TTY), NOT an OS
--                 isolation boundary against a same-uid process on deckbox.
-- Compatibility : Forward-only via obs_schema_migrations (NEVER overwrites
--                 SQLite's PRAGMA user_version on an existing DB).
--
-- UPGRADE MIGRATION (run idempotently by migrator BEFORE applying views on an
-- existing trace.db; ignore "duplicate column name" errors):
--   MIGRATE_ALTER: ALTER TABLE host ADD COLUMN sync_mode TEXT DEFAULT 'pull';
--   MIGRATE_ALTER: ALTER TABLE host ADD COLUMN last_seen_at TEXT;
--   MIGRATE_ALTER: ALTER TABLE host ADD COLUMN app_version TEXT;
--   MIGRATE_ALTER: ALTER TABLE host ADD COLUMN cli_version TEXT;
--   MIGRATE_ALTER: ALTER TABLE install ADD COLUMN target TEXT DEFAULT 'cli';
--   MIGRATE_ALTER: ALTER TABLE install ADD COLUMN commit_sha TEXT;
--   MIGRATE_ALTER: ALTER TABLE install ADD COLUMN verified_at TEXT;
--   MIGRATE_ALTER: ALTER TABLE install ADD COLUMN rollback_ref TEXT;
--   MIGRATE_ALTER: ALTER TABLE test_run ADD COLUMN host TEXT DEFAULT 'deckbox';
--   MIGRATE_ALTER: ALTER TABLE test_run ADD COLUMN workflow TEXT DEFAULT 'deck-test';
--   MIGRATE_ALTER: ALTER TABLE test_run ADD COLUMN pr_number INT;
--   MIGRATE_ALTER: ALTER TABLE test_run ADD COLUMN queue_wait_s REAL;
--   MIGRATE_ALTER: ALTER TABLE test_run ADD COLUMN flaky_rerun INT DEFAULT 0;
-- =============================================================================

PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;

-- -----------------------------------------------------------------------------
-- 1. SCHEMA VERSIONING, REGISTRIES & SAFE-VIEW ALLOW-LIST (CI DRIFT SOURCE)
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_schema_migrations (
    version      INTEGER PRIMARY KEY,
    name         TEXT    NOT NULL UNIQUE,
    applied_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    checksum_sha TEXT    NOT NULL
);

INSERT OR IGNORE INTO obs_schema_migrations (version, name, checksum_sha)
VALUES (1, '001_unified_observability_v4', 'draft-v4');

-- Canonical ops tables already in ~/agent-deck-work/trace/schema.sql are REUSED,
-- never duplicated: host, ingest_cursor (multi-box keys: "<capturer>:<host>"),
-- capture_run, install, item, item_link, event, span (delivery), pr, release,
-- test_run, test_run_extra, lane, defect, bm_job, cycle_round, cycle_step.
-- Plus 4 live tables created by ~/agent-deck-work/trace/collector/collect_obs.py
-- (Dec 6): obs_token_daily, obs_watch_status, obs_watch_alert_count,
-- obs_watch_tokens_daily (kept verbatim; NEVER altered positionally).

CREATE TABLE IF NOT EXISTS host (
    name         TEXT PRIMARY KEY,
    os           TEXT,
    role         TEXT,
    sync_mode    TEXT DEFAULT 'pull',
    last_seen_at TEXT,
    app_version  TEXT,
    cli_version  TEXT
);

CREATE TABLE IF NOT EXISTS ingest_cursor (
    capturer   TEXT PRIMARY KEY,                -- "<name>" or "<name>:<host>"
    cursor     TEXT,
    updated_at TEXT
);

CREATE TABLE IF NOT EXISTS capture_run (
    id           INTEGER PRIMARY KEY,
    capturer     TEXT,
    started_at   TEXT,
    ended_at     TEXT,
    ok           INT,
    rows_written INT,
    error        TEXT                           -- raw traceback from tracelib.capture(); NEVER projected into team_safe views (capture_run is skipped by trace-lint)
);
CREATE INDEX IF NOT EXISTS idx_capture_run_recent
    ON capture_run (capturer, started_at DESC);

CREATE TABLE IF NOT EXISTS install (
    id           INTEGER PRIMARY KEY,
    host         TEXT NOT NULL,
    version      TEXT NOT NULL,
    from_version TEXT,
    installed_at TEXT NOT NULL,
    trigger      TEXT,
    ok           INT,
    log_ref      TEXT,
    target       TEXT DEFAULT 'cli',            -- cli|macapp|voice_daemon|phone_apk|gateway|dashboard
    commit_sha   TEXT,
    verified_at  TEXT,
    rollback_ref TEXT,
    UNIQUE (host, version, installed_at)
);
CREATE INDEX IF NOT EXISTS idx_install_host_at
    ON install (host, installed_at DESC);

CREATE TABLE IF NOT EXISTS test_run (
    run_key      TEXT PRIMARY KEY,
    source       TEXT,                          -- github_actions|deck_test|buildmac|studiobox|vitest
    started_at   TEXT,
    ended_at     TEXT,
    elapsed_s    REAL,
    head_sha     TEXT,
    passed       INT,
    failed       INT,
    result       TEXT,                          -- pass|fail|cancelled|timeout|running|unknown
    host         TEXT DEFAULT 'deckbox',
    workflow     TEXT DEFAULT 'deck-test',
    pr_number    INT,
    queue_wait_s REAL,
    flaky_rerun  INT DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_test_run_started
    ON test_run (started_at DESC);

CREATE TABLE IF NOT EXISTS item (
    code       TEXT PRIMARY KEY,
    entity     TEXT NOT NULL,
    kind       TEXT,
    track      TEXT,
    title      TEXT,
    state      TEXT,
    created_at TEXT,
    updated_at TEXT,
    source     TEXT NOT NULL
);

-- Live Dec 6 collector tables (exact shape from collect_obs.py — DO NOT ALTER)
CREATE TABLE IF NOT EXISTS obs_token_daily (
    host               TEXT    NOT NULL,
    day                TEXT    NOT NULL,
    account            TEXT    NOT NULL,
    project            TEXT    NOT NULL,
    model              TEXT    NOT NULL,
    input_tokens       INTEGER NOT NULL,
    output_tokens      INTEGER NOT NULL,
    cache_read_tokens  INTEGER NOT NULL,
    cache_write_tokens INTEGER NOT NULL,
    messages           INTEGER NOT NULL,
    sessions           INTEGER NOT NULL,
    collected_at       TEXT    NOT NULL,
    PRIMARY KEY (host, day, account, project, model)
);
CREATE INDEX IF NOT EXISTS idx_obs_token_daily_day
    ON obs_token_daily (day);

CREATE TABLE IF NOT EXISTS obs_watch_status (
    host         TEXT    NOT NULL,
    watch        TEXT    NOT NULL,
    metric       TEXT    NOT NULL,
    value        INTEGER,
    last_run_at  TEXT,
    collected_at TEXT    NOT NULL,
    PRIMARY KEY (host, watch, metric)
);

CREATE TABLE IF NOT EXISTS obs_watch_alert_count (
    host         TEXT    NOT NULL,
    source       TEXT    NOT NULL,
    list         TEXT    NOT NULL,
    alert_kind   TEXT    NOT NULL,
    count        INTEGER NOT NULL,
    file_mtime   TEXT,
    collected_at TEXT    NOT NULL,
    PRIMARY KEY (host, source, list, alert_kind)
);

CREATE TABLE IF NOT EXISTS obs_watch_tokens_daily (
    host               TEXT    NOT NULL,
    day                TEXT    NOT NULL,
    purpose            TEXT    NOT NULL,
    model              TEXT    NOT NULL,
    calls              INTEGER NOT NULL,
    input_tokens       INTEGER NOT NULL,
    output_tokens      INTEGER NOT NULL,
    cache_read_tokens  INTEGER NOT NULL,
    cache_write_tokens INTEGER NOT NULL,
    collected_at       TEXT    NOT NULL,
    PRIMARY KEY (host, day, purpose, model)
);

-- Authoritative harness registry mirroring shipped internal/obs/coverage/coverage.go
-- (origin/main @ dd0f2e82) + external/custom tools. Ingesters auto-upsert unknown
-- custom tools with managed=0 before writing session rows.
CREATE TABLE IF NOT EXISTS obs_harness_registry (
    harness         TEXT PRIMARY KEY CHECK (length(harness) BETWEEN 1 AND 48 AND harness NOT GLOB '*[^a-z0-9._-]*' AND instr(harness, char(0)) = 0),
    managed         INTEGER NOT NULL DEFAULT 0 CHECK (managed IN (0, 1)),
    status_mode     TEXT    NOT NULL CHECK (status_mode IN ('exact', 'sse', 'pane', 'external')),
    tokens_mode     TEXT    NOT NULL CHECK (tokens_mode IN ('transcript', 'api_log', 'none')),
    links_mode      TEXT    NOT NULL CHECK (links_mode IN ('transcript', 'none')),
    quota_supported INTEGER NOT NULL DEFAULT 0 CHECK (quota_supported IN (0, 1)),
    added_in_ver    INTEGER NOT NULL DEFAULT 1
);

INSERT OR IGNORE INTO obs_harness_registry (harness, managed, status_mode, tokens_mode, links_mode, quota_supported) VALUES
    ('claude',      1, 'exact',    'transcript', 'transcript', 1),
    ('codex',       1, 'exact',    'transcript', 'transcript', 0),
    ('gemini',      1, 'exact',    'transcript', 'transcript', 0),
    ('hermes',      1, 'exact',    'transcript', 'none',       0),
    ('pi',          1, 'exact',    'transcript', 'transcript', 0),
    ('opencode',    1, 'sse',      'transcript', 'none',       0),
    ('antigravity', 1, 'exact',    'none',       'none',       0),
    ('kimi',        1, 'exact',    'none',       'none',       0),
    ('cursor',      0, 'exact',    'none',       'none',       0),
    ('copilot',     0, 'pane',     'none',       'none',       0),
    ('omp',         0, 'pane',     'none',       'none',       0),
    ('crush',       0, 'pane',     'none',       'none',       0),
    ('muse',        0, 'pane',     'none',       'none',       0),
    ('deepseek',    0, 'pane',     'none',       'none',       0),
    ('aider',       0, 'pane',     'none',       'none',       0),
    ('shell',       0, 'pane',     'none',       'none',       0),
    ('custom',      0, 'pane',     'none',       'none',       0),
    ('devin',       0, 'external', 'api_log',    'none',       0);

-- Event-kind -> collector -> privacy classification registry (checked by CI drift gate)
CREATE TABLE IF NOT EXISTS obs_event_registry (
    event_kind     TEXT PRIMARY KEY,            -- matches internal/events + ops sources
    domain         TEXT NOT NULL,               -- session|tokens|limit|ci|review|voice|log|watch|ask|eval
    target_table   TEXT NOT NULL,
    privacy_class  TEXT NOT NULL CHECK (privacy_class IN ('metadata', 'scrubbed_enum', 'owner_redacted')),
    collector_view TEXT NOT NULL
);

INSERT OR IGNORE INTO obs_event_registry (event_kind, domain, target_table, privacy_class, collector_view) VALUES
    ('session.status',     'session', 'obs_status_transition', 'metadata',       'v_time_today'),
    ('session.turn',       'session', 'obs_span',              'metadata',       'v_harness_activity_7d'),
    ('session.send',       'session', 'obs_log_entry',         'scrubbed_enum',  'v_logs_recent_24h'),
    ('session.link',       'session', 'obs_session',           'metadata',       'v_harness_activity_7d'),
    ('tokens.daily',       'tokens',  'obs_token_daily',       'metadata',       'v_tokens_by_account_model_30d'),
    ('tokens.harness',     'tokens',  'obs_harness_tokens',    'metadata',       'v_lane_tokens_30d'),
    ('usage.statusline',   'limit',   'obs_limit_event',       'metadata',       'v_account_limits_current'),
    ('watch.summary',      'watch',   'obs_watch_status',      'metadata',       'v_watch_health_current'),
    ('watcher.event',      'log',     'obs_log_entry',         'scrubbed_enum',  'v_logs_recent_24h'),
    ('watcher.health',     'log',     'obs_log_entry',         'scrubbed_enum',  'v_logs_recent_24h'),
    ('trigger.fire',       'log',     'obs_log_entry',         'scrubbed_enum',  'v_logs_recent_24h'),
    ('log.summary',        'log',     'obs_log_entry',         'owner_redacted', 'v_logs_owner_24h'),
    ('voice.state',        'voice',   'obs_voice_event',       'scrubbed_enum',  'v_voice_health_24h'),
    ('voice.result',       'voice',   'obs_voice_event',       'scrubbed_enum',  'v_voice_health_24h'),
    ('review.verdict',     'review',  'obs_pr_review',         'metadata',       'v_pr_review_stats_30d'),
    ('review.finding',     'review',  'obs_pr_review_finding', 'owner_redacted', 'v_failed_reviews_owner_30d'),
    ('ask.lifecycle',      'ask',     'ask_meta',              'owner_redacted', 'v_unfinished_asks_owner'),
    ('eval.run',           'eval',    'obs_eval_run',          'metadata',       'v_eval_trends_30d');

-- Exact-name safe-view allow-list for central read-only `--sql` & dashboard export.
-- Default agent `--sql` materializes ONLY `privacy_class = 'team_safe'` views into a
-- per-invocation read-only in-memory SQLite snapshot on ONE pinned connection
-- (`SetMaxOpenConns(1)`): base tables are ABSENT (closing CTE-shadowing in depth),
-- SQL comments (`--`, `/*`), `;`, and non-SELECT keywords outside string literals
-- are rejected, RegisterAuthorizer + SQLITE_LIMIT_* are applied on that conn, and
-- the 500-row cap is enforced in the Go/Python row loop (never by SQL wrapping).
-- `owner_redacted` views require explicit `--owner` on deckbox (interactive TTY,
-- non-agent session) and are stripped from team_publish.py.
CREATE TABLE IF NOT EXISTS obs_safe_view (
    view_name     TEXT PRIMARY KEY,
    privacy_class TEXT NOT NULL CHECK (privacy_class IN ('team_safe', 'owner_redacted')),
    description   TEXT NOT NULL
);

-- -----------------------------------------------------------------------------
-- 2. CENTRAL FLEET ROLLUPS: SESSIONS, TRANSITIONS, SPANS & ALL-HARNESS TOKENS
-- -----------------------------------------------------------------------------

-- Aggregated from per-box `agent-deck stats collect` snapshots + fleet pulls.
-- No rigid FK on harness or cross-box session_uid so out-of-order multi-box pulls
-- and custom [tools.<name>] never drop rows; ingesters upsert obs_harness_registry.
CREATE TABLE IF NOT EXISTS obs_session (
    session_uid       TEXT PRIMARY KEY,         -- "<host>:<profile>:<session_id>"
    host              TEXT NOT NULL,
    profile           TEXT NOT NULL,
    session_id        TEXT NOT NULL,
    harness           TEXT NOT NULL,
    group_path        TEXT,
    account_slot      TEXT,                     -- logical slot name only (never creds/paths)
    model             TEXT,
    parent_session_id TEXT,
    is_conductor      INTEGER NOT NULL DEFAULT 0,
    ask_code          TEXT,
    lane_name         TEXT,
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
CREATE INDEX IF NOT EXISTS idx_obs_session_lane
    ON obs_session (lane_name) WHERE lane_name IS NOT NULL;

-- Fleet-merged status transitions synced from per-box state.db:status_history (TTL 180d)
CREATE TABLE IF NOT EXISTS obs_status_transition (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    session_uid TEXT    NOT NULL,
    host        TEXT    NOT NULL CHECK (length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0),
    harness     TEXT    NOT NULL CHECK (length(harness) BETWEEN 1 AND 48 AND harness NOT GLOB '*[^a-z0-9._-]*' AND instr(harness, char(0)) = 0),
    lane_name   TEXT    CHECK (lane_name IS NULL OR (length(lane_name) BETWEEN 1 AND 80 AND lane_name NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(lane_name, char(0)) = 0)),
    at          TEXT    NOT NULL CHECK (((length(at) = 20 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(at) BETWEEN 22 AND 30 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(at, 21, length(at) - 21) NOT GLOB '*[^0-9]*')) AND instr(at, char(0)) = 0),
    from_status TEXT    CHECK (from_status IS NULL OR from_status IN ('running', 'waiting', 'idle', 'error', 'starting', 'stopped', 'queued')),
    to_status   TEXT    NOT NULL CHECK (to_status IN ('running', 'waiting', 'idle', 'error', 'starting', 'stopped', 'queued')),
    substate    TEXT    CHECK (substate IS NULL OR (length(substate) BETWEEN 1 AND 48 AND substate NOT GLOB '*[^a-z0-9_.-]*' AND instr(substate, char(0)) = 0)),
    dwell_ms    INTEGER,
    source      TEXT    NOT NULL CHECK (source IN ('status_history', 'hook', 'sse', 'pane_poll')),
    UNIQUE (session_uid, at, to_status, source)
);
CREATE INDEX IF NOT EXISTS idx_obs_status_trans_at
    ON obs_status_transition (at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_status_trans_harness
    ON obs_status_transition (harness, to_status, at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_status_trans_substate
    ON obs_status_transition (substate, at DESC) WHERE substate IS NOT NULL;

-- Execution spans: turns, tool calls, waits, op timings (TTL 30d tool/wait, 180d turn)
-- Distinct from legacy delivery `span` table in trace.db (PR/item stage bars).
-- Tokens-only (zero dollar columns; est. USD stays local in `agent-deck stats`).
CREATE TABLE IF NOT EXISTS obs_span (
    span_uid           TEXT PRIMARY KEY,        -- "<host>:<span_id>"
    session_uid        TEXT,                    -- nullable for host/CLI op_timing spans
    host               TEXT NOT NULL,
    harness            TEXT,                    -- nullable for host/CLI op_timing spans
    lane_name          TEXT,
    parent_span_uid    TEXT,
    kind               TEXT NOT NULL CHECK (kind IN ('turn', 'tool_call', 'subagent', 'wait', 'op_timing')),
    name               TEXT NOT NULL CHECK (length(name) <= 120),
    model              TEXT,
    account_slot       TEXT,
    started_at         TEXT NOT NULL,
    ended_at           TEXT,
    duration_ms        INTEGER,
    status             TEXT NOT NULL DEFAULT 'unset' CHECK (status IN ('ok', 'error', 'timeout', 'cancelled', 'unset')),
    error_code         TEXT,
    tokens_in          INTEGER DEFAULT 0,
    tokens_out         INTEGER DEFAULT 0,
    tokens_cache_read  INTEGER DEFAULT 0,
    tokens_cache_write INTEGER DEFAULT 0,
    attrs_json         TEXT CHECK (attrs_json IS NULL OR length(attrs_json) <= 1024)
);
CREATE INDEX IF NOT EXISTS idx_obs_span_started
    ON obs_span (started_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_span_harness_kind
    ON obs_span (harness, kind, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_span_lane
    ON obs_span (lane_name, started_at DESC) WHERE lane_name IS NOT NULL;

-- All-harness daily token rollups with lane attribution (complements live 12-col
-- obs_token_daily without altering it; tokens-only, zero dollar columns; TTL 180d,
-- rolled up into obs_daily_rollup forever).
CREATE TABLE IF NOT EXISTS obs_harness_tokens (
    day_utc            TEXT    NOT NULL CHECK (length(day_utc) = 10 AND day_utc GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]' AND instr(day_utc, char(0)) = 0),
    host               TEXT    NOT NULL CHECK (length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0),
    harness            TEXT    NOT NULL CHECK (length(harness) BETWEEN 1 AND 48 AND harness NOT GLOB '*[^a-z0-9._-]*' AND instr(harness, char(0)) = 0),
    account_slot       TEXT    NOT NULL DEFAULT 'default' CHECK (length(account_slot) BETWEEN 1 AND 64 AND account_slot NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(account_slot, char(0)) = 0),
    lane_name          TEXT    NOT NULL DEFAULT 'unassigned' CHECK (length(lane_name) BETWEEN 1 AND 80 AND lane_name NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(lane_name, char(0)) = 0),
    model              TEXT    NOT NULL DEFAULT 'unknown' CHECK (length(model) BETWEEN 1 AND 80 AND model NOT GLOB '*[^A-Za-z0-9_.:/-]*' AND model NOT LIKE '%..%' AND instr(model, char(0)) = 0),
    sessions           INTEGER NOT NULL DEFAULT 0,
    messages           INTEGER NOT NULL DEFAULT 0,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    source             TEXT    NOT NULL CHECK (source IN ('fleet_snapshot', 'tokens_source', 'api_log')),
    collected_at       TEXT    NOT NULL CHECK (((length(collected_at) = 20 AND collected_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(collected_at) BETWEEN 22 AND 30 AND collected_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(collected_at, 21, length(collected_at) - 21) NOT GLOB '*[^0-9]*')) AND instr(collected_at, char(0)) = 0),
    PRIMARY KEY (day_utc, host, harness, account_slot, lane_name, model)
);
CREATE INDEX IF NOT EXISTS idx_obs_harness_tokens_day
    ON obs_harness_tokens (day_utc DESC);
CREATE INDEX IF NOT EXISTS idx_obs_harness_tokens_harness_day
    ON obs_harness_tokens (harness, day_utc DESC);
CREATE INDEX IF NOT EXISTS idx_obs_harness_tokens_lane_day
    ON obs_harness_tokens (lane_name, day_utc DESC);

-- -----------------------------------------------------------------------------
-- 3. ACCOUNT QUOTA & RATE-LIMIT EVENTS (ALL BOXES, ALL HARNESSES)
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_limit_event (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    host         TEXT    NOT NULL CHECK (length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0),
    harness      TEXT    NOT NULL CHECK (length(harness) BETWEEN 1 AND 48 AND harness NOT GLOB '*[^a-z0-9._-]*' AND instr(harness, char(0)) = 0),
    account_slot TEXT    NOT NULL CHECK (length(account_slot) BETWEEN 1 AND 64 AND account_slot NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(account_slot, char(0)) = 0),
    session_uid  TEXT,
    at           TEXT    NOT NULL CHECK (((length(at) = 20 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(at) BETWEEN 22 AND 30 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(at, 21, length(at) - 21) NOT GLOB '*[^0-9]*')) AND instr(at, char(0)) = 0),
    kind         TEXT    NOT NULL CHECK (kind IN ('quota_sample', 'warn_80', 'critical_95', 'blocked', 'auth_401', 'payment', 'cleared')),
    window       TEXT    CHECK (window IS NULL OR window IN ('five_hour', 'seven_day', 'daily', 'spend', 'unknown')),
    percent_used REAL,
    resets_at    TEXT    CHECK (resets_at IS NULL OR (((length(resets_at) = 20 AND resets_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(resets_at) BETWEEN 22 AND 30 AND resets_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(resets_at, 21, length(resets_at) - 21) NOT GLOB '*[^0-9]*')) AND instr(resets_at, char(0)) = 0)),
    alert_sent   INTEGER NOT NULL DEFAULT 0 CHECK (alert_sent IN (0, 1)),
    source       TEXT    NOT NULL CHECK (source IN ('quota_cache', 'limit_watch', 'hook', 'pane_scan')),
    dedup_key    TEXT    NOT NULL UNIQUE
);
CREATE INDEX IF NOT EXISTS idx_obs_limit_host_acct_at
    ON obs_limit_event (host, harness, account_slot, at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_limit_harness_kind_at
    ON obs_limit_event (harness, kind, at DESC);

-- -----------------------------------------------------------------------------
-- 4. PR REVIEWS & FINDINGS (INGESTS 1,051+ SEALED REVIEW-*.json)
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_pr_review (
    review_uid       TEXT    PRIMARY KEY,
    pr_number        INTEGER,
    lane_name        TEXT    CHECK (lane_name IS NULL OR (length(lane_name) BETWEEN 1 AND 80 AND lane_name NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(lane_name, char(0)) = 0)),
    ask_code         TEXT    CHECK (ask_code IS NULL OR (length(ask_code) BETWEEN 1 AND 48 AND ask_code NOT GLOB '*[^A-Za-z0-9_-]*' AND instr(ask_code, char(0)) = 0)),
    commit_sha       TEXT    NOT NULL CHECK (length(commit_sha) BETWEEN 7 AND 40 AND commit_sha NOT GLOB '*[^0-9a-fA-F]*' AND instr(commit_sha, char(0)) = 0),
    round_num        INTEGER NOT NULL DEFAULT 1,
    reviewer_raw     TEXT    NOT NULL,
    reviewer_family  TEXT    NOT NULL CHECK (reviewer_family IN ('claude', 'codex', 'fable', 'neon', 'human', 'other')),
    verdict          TEXT    NOT NULL CHECK (verdict IN ('passed', 'rework', 'failed', 'blocked', 'not-run', 'human')),
    seal_valid       INTEGER NOT NULL CHECK (seal_valid IN (0, 1)),
    security_checked INTEGER NOT NULL DEFAULT 0 CHECK (security_checked IN (0, 1)),
    checks_run       INTEGER NOT NULL DEFAULT 0,
    checks_skipped   INTEGER NOT NULL DEFAULT 0,
    blockers         INTEGER NOT NULL DEFAULT 0,
    majors           INTEGER NOT NULL DEFAULT 0,
    minors           INTEGER NOT NULL DEFAULT 0,
    nits             INTEGER NOT NULL DEFAULT 0,
    reviewed_at      TEXT    NOT NULL CHECK (((length(reviewed_at) = 20 AND reviewed_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(reviewed_at) BETWEEN 22 AND 30 AND reviewed_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(reviewed_at, 21, length(reviewed_at) - 21) NOT GLOB '*[^0-9]*')) AND instr(reviewed_at, char(0)) = 0)
);
CREATE INDEX IF NOT EXISTS idx_obs_pr_review_reviewed
    ON obs_pr_review (reviewed_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_pr_review_verdict
    ON obs_pr_review (verdict, reviewed_at DESC);

-- Repo-relative path constraint + redacted title_short (passed through tracelib.redact()).
-- Team-safe v_failed_reviews_30d OMITS file_path and title_short completely (SEC-1 fix);
-- owner-only v_failed_reviews_owner_30d exposes them behind explicit --owner.
CREATE TABLE IF NOT EXISTS obs_pr_review_finding (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    review_uid  TEXT    NOT NULL REFERENCES obs_pr_review(review_uid) ON DELETE CASCADE,
    finding_id  TEXT    NOT NULL CHECK (length(finding_id) BETWEEN 1 AND 32 AND finding_id NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(finding_id, char(0)) = 0),
    severity    TEXT    NOT NULL CHECK (severity IN ('blocker', 'major', 'minor', 'nit')),
    file_path   TEXT    NOT NULL CHECK (
        length(file_path) BETWEEN 1 AND 200
        AND file_path NOT GLOB '*[^A-Za-z0-9_./-]*'
        AND file_path NOT LIKE '/%'
        AND file_path NOT LIKE '%..%'
        AND file_path NOT LIKE '%//%'
        AND instr(file_path, char(0)) = 0
    ),
    line_num    INTEGER NOT NULL,
    category    TEXT    CHECK (category IS NULL OR category IN ('security', 'race', 'correctness', 'test', 'privacy', 'perf', 'docs', 'other')),
    title_short TEXT    NOT NULL CHECK (length(title_short) <= 160),
    UNIQUE (review_uid, finding_id)
);
CREATE INDEX IF NOT EXISTS idx_obs_finding_review
    ON obs_pr_review_finding (review_uid, severity);

-- -----------------------------------------------------------------------------
-- 5. STUDIO VOICE & UNIFIED SCRUBBED LOGS / ERRORS (SOURCE-SCRUBBED BEFORE SSH)
-- -----------------------------------------------------------------------------

-- Source-scrubbed Studio voice metrics (TTL 90d; ZERO raw speech text)
CREATE TABLE IF NOT EXISTS obs_voice_event (
    event_uid          TEXT PRIMARY KEY,
    host               TEXT NOT NULL DEFAULT 'studiobox' CHECK (length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0),
    at                 TEXT NOT NULL CHECK (((length(at) = 20 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(at) BETWEEN 22 AND 30 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(at, 21, length(at) - 21) NOT GLOB '*[^0-9]*')) AND instr(at, char(0)) = 0),
    event_type         TEXT NOT NULL CHECK (event_type IN (
        'utterance', 'reply', 'barge_in', 'held_dropped', 'reply_unheard',
        'mic_drop', 'link_drop', 'speaker_reject', 'setting_change', 'power', 'error'
    )),
    audio_source       TEXT CHECK (audio_source IS NULL OR audio_source IN ('glasses', 'mic', 'mobile', 'unknown')),
    decision           TEXT CHECK (decision IS NULL OR decision IN ('cut', 'kept', 'drained', 'replaced', 'barge-in', 'dropped', 'ok')),
    reason             TEXT CHECK (reason IS NULL OR length(reason) <= 80),
    onset_to_pause_ms  INTEGER,
    sent_to_audible_ms INTEGER,
    stt_ms             INTEGER,
    word_count         INTEGER,
    speaker_sim        REAL,
    source             TEXT NOT NULL CHECK (source IN ('live_jsonl', 'pane_log', 'changes_log', 'mobile_trail'))
);
CREATE INDEX IF NOT EXISTS idx_obs_voice_at
    ON obs_voice_event (at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_voice_type_at
    ON obs_voice_event (event_type, at DESC);

-- Unified source-scrubbed structured logs & errors across all boxes/components (TTL 30d)
-- Covers daemon, notifier, autoupdate, tsgate, web, mobile Trail, voice, limits, conductor.
-- Team-safe views (v_logs_recent_24h, v_errors_recent_24h) expose ONLY constrained enum/
-- code/template/fingerprint metadata — NEVER summary_redacted (SEC-2 fix). Redacted text
-- is exposed ONLY in owner_redacted v_logs_owner_24h behind explicit --owner.
CREATE TABLE IF NOT EXISTS obs_log_entry (
    log_uid          TEXT    PRIMARY KEY,
    host             TEXT    NOT NULL CHECK (length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0),
    component        TEXT    NOT NULL CHECK (component IN (
        'web', 'mobile', 'gateway', 'daemon', 'notifier', 'autoupdate',
        'cli', 'voice', 'harness', 'ingest', 'conductor', 'limit_watch'
    )),
    level            TEXT    NOT NULL CHECK (level IN ('fatal', 'error', 'warn', 'info')),
    at               TEXT    NOT NULL CHECK (((length(at) = 20 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(at) BETWEEN 22 AND 30 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(at, 21, length(at) - 21) NOT GLOB '*[^0-9]*')) AND instr(at, char(0)) = 0),
    harness          TEXT    CHECK (harness IS NULL OR (length(harness) BETWEEN 1 AND 48 AND harness NOT GLOB '*[^a-z0-9._-]*' AND instr(harness, char(0)) = 0)),
    session_uid      TEXT,
    lane_name        TEXT    CHECK (lane_name IS NULL OR (length(lane_name) BETWEEN 1 AND 80 AND lane_name NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(lane_name, char(0)) = 0)),
    code             TEXT    NOT NULL CHECK (
        length(code) BETWEEN 1 AND 64
        AND code NOT GLOB '*[^A-Za-z0-9_.:-]*'
        AND instr(code, char(0)) = 0
    ),
    route_or_op      TEXT    CHECK (
        route_or_op IS NULL OR (
            length(route_or_op) BETWEEN 1 AND 120
            AND route_or_op NOT GLOB '*[^A-Za-z0-9_./:{}-]*'
            AND route_or_op NOT LIKE '%..%'
            AND instr(route_or_op, char(0)) = 0
        )
    ),
    fingerprint      TEXT    NOT NULL CHECK (
        length(fingerprint) BETWEEN 1 AND 32
        AND fingerprint NOT GLOB '*[^A-Za-z0-9_-]*'
        AND instr(fingerprint, char(0)) = 0
    ),
    summary_redacted TEXT    NOT NULL CHECK (length(summary_redacted) <= 200),
    count            INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_obs_log_at
    ON obs_log_entry (at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_log_level_comp_at
    ON obs_log_entry (level, component, at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_log_host_at
    ON obs_log_entry (host, at DESC);

-- -----------------------------------------------------------------------------
-- 6. OWNER ASKS EXTENSION (1:1 WITH CANONICAL `item` + MINED BACKLOG)
-- -----------------------------------------------------------------------------

-- Canonical ask lifecycle table (1:1 with `item.code`; ask_meta.status is authoritative
-- and synced back to `item.state`). All text fields pass tracelib.redact() + trace-lint.
-- Default agent/team view (v_unfinished_asks) omits title_redacted and source_ref;
-- owner-only view (v_unfinished_asks_owner) requires explicit `--owner` on deckbox.
CREATE TABLE IF NOT EXISTS ask_meta (
    ask_code       TEXT PRIMARY KEY CHECK (length(ask_code) BETWEEN 1 AND 48 AND ask_code NOT GLOB '*[^A-Za-z0-9_-]*' AND instr(ask_code, char(0)) = 0),
    source_system  TEXT NOT NULL CHECK (source_system IN (
        'crm_ask', 'todo_md', 'ship_ledger', 'task_log', 'macapp_asks', 'owner_ideas', 'lane_prompt', 'discord'
    )),
    source_ref     TEXT NOT NULL CHECK (length(source_ref) <= 64), -- normalized ref only (e.g. 'crm#229', 'todo#L242')
    channel        TEXT,
    kind           TEXT NOT NULL DEFAULT 'other' CHECK (kind IN ('feature', 'bug', 'process', 'observability', 'evals', 'question', 'other')),
    title_redacted TEXT NOT NULL CHECK (length(title_redacted) <= 160),
    status         TEXT NOT NULL CHECK (status IN (
        'said', 'accepted', 'building', 'in_review', 'merged', 'released',
        'installed', 'verified', 'done', 'answered', 'dropped', 'superseded'
    )),
    said_at        TEXT NOT NULL CHECK (((length(said_at) = 20 AND said_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(said_at) BETWEEN 22 AND 30 AND said_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(said_at, 21, length(said_at) - 21) NOT GLOB '*[^0-9]*')) AND instr(said_at, char(0)) = 0),
    started_at     TEXT,
    merged_at      TEXT,
    released_at    TEXT,
    installed_at   TEXT,
    done_at        TEXT,
    linked_pr      INTEGER,
    linked_lane    TEXT CHECK (linked_lane IS NULL OR (length(linked_lane) BETWEEN 1 AND 80 AND linked_lane NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(linked_lane, char(0)) = 0)),
    linked_session TEXT,
    blocker_code   TEXT CHECK (blocker_code IS NULL OR blocker_code IN (
        'usage_limit', 'owner_decision', 'external_dep', 'ci_red', 'review_rework', 'auth', 'other'
    )),
    dedup_parent   TEXT,
    updated_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_ask_meta_status_said
    ON ask_meta (status, said_at);

-- -----------------------------------------------------------------------------
-- 7. EVALS & FOREVER DAILY ROLLUPS
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS obs_eval_run (
    eval_run_uid    TEXT    PRIMARY KEY,
    suite           TEXT    NOT NULL CHECK (length(suite) BETWEEN 1 AND 64 AND suite NOT GLOB '*[^A-Za-z0-9_.:-]*' AND instr(suite, char(0)) = 0),
    trigger         TEXT    NOT NULL CHECK (trigger IN ('pr_ci', 'nightly', 'weekly', 'release', 'manual')),
    host            TEXT    NOT NULL CHECK (length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0),
    commit_sha      TEXT    NOT NULL CHECK (length(commit_sha) BETWEEN 7 AND 40 AND commit_sha NOT GLOB '*[^0-9a-fA-F]*' AND instr(commit_sha, char(0)) = 0),
    dataset_version TEXT    NOT NULL,
    harness         TEXT,
    model           TEXT,
    started_at      TEXT    NOT NULL CHECK (((length(started_at) = 20 AND started_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(started_at) BETWEEN 22 AND 30 AND started_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(started_at, 21, length(started_at) - 21) NOT GLOB '*[^0-9]*')) AND instr(started_at, char(0)) = 0),
    ended_at        TEXT,
    duration_s      REAL,
    total_cases     INTEGER NOT NULL,
    passed_cases    INTEGER NOT NULL,
    failed_cases    INTEGER NOT NULL,
    flaky_cases     INTEGER NOT NULL DEFAULT 0,
    pass_rate       REAL    NOT NULL,
    p95_ms          REAL,
    tokens_in       INTEGER DEFAULT 0,
    tokens_out      INTEGER DEFAULT 0,
    regressed       INTEGER NOT NULL DEFAULT 0 CHECK (regressed IN (0, 1)),
    alert_ref       TEXT
);
CREATE INDEX IF NOT EXISTS idx_obs_eval_suite_started
    ON obs_eval_run (suite, started_at DESC);

CREATE TABLE IF NOT EXISTS obs_eval_case (
    eval_run_uid TEXT    NOT NULL REFERENCES obs_eval_run(eval_run_uid) ON DELETE CASCADE,
    case_id      TEXT    NOT NULL,
    category     TEXT,
    status       TEXT    NOT NULL CHECK (status IN ('pass', 'fail', 'flaky', 'skip')),
    duration_ms  INTEGER,
    metric_val   REAL,
    detail_code  TEXT CHECK (detail_code IS NULL OR length(detail_code) <= 80),
    PRIMARY KEY (eval_run_uid, case_id)
);

-- Forever daily rollup (tokens-only, zero dollar columns)
CREATE TABLE IF NOT EXISTS obs_daily_rollup (
    day_utc            TEXT    NOT NULL,
    host               TEXT    NOT NULL,
    harness            TEXT    NOT NULL,
    account_slot       TEXT    NOT NULL DEFAULT 'all',
    sessions_active    INTEGER NOT NULL DEFAULT 0,
    turns_count        INTEGER NOT NULL DEFAULT 0,
    tool_calls         INTEGER NOT NULL DEFAULT 0,
    errors_count       INTEGER NOT NULL DEFAULT 0,
    limit_hits         INTEGER NOT NULL DEFAULT 0,
    tokens_in          INTEGER NOT NULL DEFAULT 0,
    tokens_out         INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day_utc, host, harness, account_slot)
);

CREATE TABLE IF NOT EXISTS obs_saved_query (
    name            TEXT PRIMARY KEY,
    view_name       TEXT NOT NULL REFERENCES obs_safe_view(view_name),
    description     TEXT NOT NULL,
    sql_text        TEXT NOT NULL,
    safe_for_agents INTEGER NOT NULL DEFAULT 1 CHECK (safe_for_agents IN (0, 1))
);

-- -----------------------------------------------------------------------------
-- 8. SAFE READ-ONLY VIEWS (EXACT-NAME ALLOW-LISTED IN obs_safe_view)
-- -----------------------------------------------------------------------------

-- 1) 24h fleet overview (tokens-only centrally)
CREATE VIEW IF NOT EXISTS v_overview_24h AS
SELECT
    (SELECT COUNT(*) FROM obs_session WHERE last_seen_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS sessions_24h,
    (SELECT COUNT(*) FROM obs_session WHERE last_status = 'error') AS sessions_in_error,
    (SELECT COUNT(*) FROM obs_span WHERE kind = 'turn' AND started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS turns_24h,
    (SELECT COALESCE(SUM(input_tokens + output_tokens + cache_write_tokens), 0) FROM obs_harness_tokens WHERE day_utc >= date('now', '-1 day')) AS billable_tokens_24h,
    (SELECT COUNT(*) FROM obs_limit_event WHERE kind IN ('warn_80', 'critical_95', 'blocked', 'auth_401') AND at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS limit_alerts_24h,
    (SELECT COUNT(*) FROM obs_log_entry WHERE level IN ('fatal', 'error') AND at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')) AS errors_24h,
    (SELECT COUNT(*) FROM ask_meta WHERE status NOT IN ('done', 'answered', 'dropped', 'superseded') AND dedup_parent IS NULL) AS open_asks_total,
    (SELECT COUNT(*) FROM obs_eval_run WHERE regressed = 1 AND started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')) AS eval_regressions_7d;

-- 2) All-harness activity & reliability (7d)
CREATE VIEW IF NOT EXISTS v_harness_activity_7d AS
SELECT
    h.harness, h.managed, h.status_mode, h.tokens_mode, h.links_mode,
    COUNT(DISTINCT s.session_uid) AS sessions_7d,
    COALESCE((SELECT COUNT(*) FROM obs_span sp WHERE sp.harness = h.harness AND sp.kind = 'turn' AND sp.started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')), 0) AS turns_7d,
    COALESCE((SELECT ROUND(AVG(sp.duration_ms), 1) FROM obs_span sp WHERE sp.harness = h.harness AND sp.kind = 'turn' AND sp.duration_ms IS NOT NULL AND sp.started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')), 0.0) AS avg_turn_ms_7d,
    COALESCE((SELECT SUM(ht.input_tokens + ht.output_tokens) FROM obs_harness_tokens ht WHERE ht.harness = h.harness AND ht.day_utc >= date('now', '-7 days')), 0) AS tokens_7d,
    COALESCE((SELECT COUNT(*) FROM obs_limit_event le WHERE le.harness = h.harness AND le.kind IN ('blocked', 'auth_401') AND le.at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')), 0) AS limit_blocks_7d
FROM obs_harness_registry h
LEFT JOIN obs_session s ON s.harness = h.harness AND s.last_seen_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
GROUP BY h.harness, h.managed, h.status_mode, h.tokens_mode, h.links_mode
ORDER BY sessions_7d DESC, h.managed DESC, h.harness;

-- 3) Tokens per host, account slot & model (30d, backed directly by live obs_token_daily;
--    no project path exposed; view-level identifier allow-list guards pre-existing table)
CREATE VIEW IF NOT EXISTS v_tokens_by_account_model_30d AS
SELECT
    host_safe AS host,
    account_safe AS account_slot,
    model_safe AS model,
    SUM(sessions) AS sessions,
    SUM(messages) AS messages,
    SUM(input_tokens) AS input_tokens,
    SUM(output_tokens) AS output_tokens,
    SUM(cache_read_tokens) AS cache_read_tokens,
    SUM(cache_write_tokens) AS cache_write_tokens,
    MAX(day_safe) AS last_day
FROM (
    SELECT
        CASE WHEN length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0 THEN host ELSE '(other)' END AS host_safe,
        CASE WHEN length(account) BETWEEN 1 AND 64 AND account NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(account, char(0)) = 0 THEN account ELSE '(other)' END AS account_safe,
        CASE WHEN length(model) BETWEEN 1 AND 80 AND model NOT GLOB '*[^A-Za-z0-9_.:/-]*' AND model NOT LIKE '%..%' AND instr(model, char(0)) = 0 THEN model ELSE '(other)' END AS model_safe,
        CASE WHEN length(day) = 10 AND day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]' AND instr(day, char(0)) = 0 THEN day ELSE NULL END AS day_safe,
        sessions, messages, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens
    FROM obs_token_daily
    WHERE day >= date('now', '-30 days')
)
GROUP BY host_safe, account_safe, model_safe
ORDER BY (SUM(input_tokens) + SUM(output_tokens) + SUM(cache_write_tokens)) DESC;

-- 4) Conductor report: "what tokens did each lane use?" (30d)
CREATE VIEW IF NOT EXISTS v_lane_tokens_30d AS
SELECT
    lane_name,
    host,
    harness,
    SUM(sessions) AS sessions,
    SUM(messages) AS messages,
    SUM(input_tokens) AS input_tokens,
    SUM(output_tokens) AS output_tokens,
    SUM(cache_read_tokens) AS cache_read_tokens,
    SUM(cache_write_tokens) AS cache_write_tokens,
    MIN(day_utc) AS first_day,
    MAX(day_utc) AS last_day
FROM obs_harness_tokens
WHERE day_utc >= date('now', '-30 days')
GROUP BY lane_name, host, harness
ORDER BY (SUM(input_tokens) + SUM(output_tokens) + SUM(cache_write_tokens)) DESC;

-- 5) Conductor report: "where did time go today?" (UTC day)
CREATE VIEW IF NOT EXISTS v_time_today AS
SELECT
    host,
    harness,
    COALESCE(lane_name, 'unassigned') AS lane_name,
    COALESCE(substate, to_status) AS bucket,
    COUNT(*) AS transitions,
    ROUND(COALESCE(SUM(dwell_ms), 0) / 60000.0, 2) AS minutes
FROM obs_status_transition
WHERE at >= strftime('%Y-%m-%dT00:00:00Z', 'now')
GROUP BY host, harness, COALESCE(lane_name, 'unassigned'), COALESCE(substate, to_status)
ORDER BY minutes DESC;

-- 6) Latest quota/limit state per (host, harness, account_slot, window)
CREATE VIEW IF NOT EXISTS v_account_limits_current AS
SELECT host, harness, account_slot, window, kind, percent_used, resets_at, at, source
FROM (
    SELECT
        host, harness, account_slot, COALESCE(window, 'unknown') AS window,
        kind, percent_used, resets_at, at, source,
        ROW_NUMBER() OVER (
            PARTITION BY host, harness, account_slot, COALESCE(window, 'unknown')
            ORDER BY at DESC, id DESC
        ) AS rn
    FROM obs_limit_event
)
WHERE rn = 1
ORDER BY CASE kind WHEN 'blocked' THEN 1 WHEN 'auth_401' THEN 2 WHEN 'critical_95' THEN 3 WHEN 'warn_80' THEN 4 ELSE 5 END, host, account_slot;

-- 7) Unfinished & mined owner asks ranked by age (team/agent-safe: NO title, NO source_ref)
CREATE VIEW IF NOT EXISTS v_unfinished_asks AS
SELECT
    ask_code, source_system, kind, status,
    linked_pr, linked_lane, blocker_code, said_at,
    ROUND(julianday('now') - julianday(said_at), 1) AS age_days,
    CASE
        WHEN status IN ('released', 'installed', 'verified') THEN 'shipped_not_closed'
        WHEN linked_pr IS NULL AND linked_lane IS NULL THEN 'unlinked_orphan'
        WHEN blocker_code IS NOT NULL THEN 'blocked'
        ELSE 'in_flight'
    END AS attention_bucket
FROM ask_meta
WHERE status NOT IN ('done', 'answered', 'dropped', 'superseded')
  AND dedup_parent IS NULL
ORDER BY age_days DESC, ask_code;

-- 7b) Owner-only unfinished asks view (adds redacted title & normalized source_ref; NOT agent-default)
CREATE VIEW IF NOT EXISTS v_unfinished_asks_owner AS
SELECT
    ask_code, source_system, source_ref, kind, status, title_redacted,
    linked_pr, linked_lane, blocker_code, said_at,
    ROUND(julianday('now') - julianday(said_at), 1) AS age_days,
    CASE
        WHEN status IN ('released', 'installed', 'verified') THEN 'shipped_not_closed'
        WHEN linked_pr IS NULL AND linked_lane IS NULL THEN 'unlinked_orphan'
        WHEN blocker_code IS NOT NULL THEN 'blocked'
        ELSE 'in_flight'
    END AS attention_bucket
FROM ask_meta
WHERE status NOT IN ('done', 'answered', 'dropped', 'superseded')
  AND dedup_parent IS NULL
ORDER BY age_days DESC, ask_code;

-- 8) Owner ask -> release/install/done cycle times (hours)
CREATE VIEW IF NOT EXISTS v_ask_cycle_time AS
SELECT
    ask_code, kind, status, said_at,
    ROUND((julianday(started_at) - julianday(said_at)) * 24.0, 2) AS said_to_start_h,
    ROUND((julianday(merged_at) - julianday(said_at)) * 24.0, 2) AS said_to_merge_h,
    ROUND((julianday(released_at) - julianday(said_at)) * 24.0, 2) AS said_to_release_h,
    ROUND((julianday(installed_at) - julianday(said_at)) * 24.0, 2) AS said_to_install_h,
    ROUND((julianday(done_at) - julianday(said_at)) * 24.0, 2) AS said_to_done_h
FROM ask_meta
WHERE dedup_parent IS NULL;

-- 9) PR review verdict rates & finding density (30d)
CREATE VIEW IF NOT EXISTS v_pr_review_stats_30d AS
SELECT
    reviewer_family,
    COUNT(*) AS reviews,
    SUM(CASE WHEN verdict = 'passed' THEN 1 ELSE 0 END) AS passed,
    SUM(CASE WHEN verdict = 'rework' THEN 1 ELSE 0 END) AS rework,
    SUM(CASE WHEN verdict IN ('failed', 'blocked') THEN 1 ELSE 0 END) AS failed_or_blocked,
    ROUND(100.0 * SUM(CASE WHEN verdict = 'rework' THEN 1 ELSE 0 END) / MAX(COUNT(*), 1), 1) AS rework_pct,
    ROUND(AVG(round_num), 2) AS avg_round,
    SUM(blockers) AS blockers, SUM(majors) AS majors, SUM(minors) AS minors,
    SUM(CASE WHEN seal_valid = 0 THEN 1 ELSE 0 END) AS invalid_seals
FROM obs_pr_review
WHERE reviewed_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-30 days')
GROUP BY reviewer_family
ORDER BY reviews DESC;

-- 10) Conductor report: "which reviews failed and why?" (30d, team_safe: NO file_path, NO title_short)
CREATE VIEW IF NOT EXISTS v_failed_reviews_30d AS
SELECT
    r.pr_number, r.lane_name, r.commit_sha, r.round_num, r.reviewer_family,
    r.verdict, r.reviewed_at,
    f.finding_id, f.severity, f.category, f.line_num
FROM obs_pr_review r
LEFT JOIN obs_pr_review_finding f ON f.review_uid = r.review_uid
WHERE r.verdict != 'passed'
  AND r.reviewed_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-30 days')
ORDER BY r.reviewed_at DESC, CASE f.severity WHEN 'blocker' THEN 1 WHEN 'major' THEN 2 WHEN 'minor' THEN 3 ELSE 4 END;

-- 10b) Owner-only failed reviews view (adds repo-relative file_path & redacted title_short)
CREATE VIEW IF NOT EXISTS v_failed_reviews_owner_30d AS
SELECT
    r.pr_number, r.lane_name, r.commit_sha, r.round_num, r.reviewer_family,
    r.verdict, r.reviewed_at,
    f.finding_id, f.severity, f.file_path, f.line_num, f.category, f.title_short
FROM obs_pr_review r
LEFT JOIN obs_pr_review_finding f ON f.review_uid = r.review_uid
WHERE r.verdict != 'passed'
  AND r.reviewed_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-30 days')
ORDER BY r.reviewed_at DESC, CASE f.severity WHEN 'blocker' THEN 1 WHEN 'major' THEN 2 WHEN 'minor' THEN 3 ELSE 4 END;

-- 11) CI & local deck-test health by workflow (7d; classifies raw test_run.source into closed
--     source_kind enum and applies view-level identifier allow-lists to host & workflow)
CREATE VIEW IF NOT EXISTS v_ci_health_7d AS
SELECT
    host_safe AS host,
    source_kind,
    workflow_safe AS workflow,
    COUNT(*) AS runs,
    SUM(CASE WHEN result = 'pass' THEN 1 ELSE 0 END) AS passed,
    SUM(CASE WHEN result IN ('fail', 'timeout') THEN 1 ELSE 0 END) AS failed,
    SUM(CASE WHEN result IS NULL OR result = 'unknown' THEN 1 ELSE 0 END) AS unknown_res,
    SUM(COALESCE(flaky_rerun, 0)) AS flaky_reruns,
    ROUND(100.0 * SUM(CASE WHEN result = 'pass' THEN 1 ELSE 0 END) / MAX(COUNT(*), 1), 1) AS pass_pct,
    ROUND(AVG(elapsed_s), 1) AS avg_duration_s,
    ROUND(AVG(queue_wait_s), 1) AS avg_queue_s
FROM (
    SELECT
        CASE WHEN host IS NOT NULL AND length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0 THEN host ELSE 'deckbox' END AS host_safe,
        CASE
            WHEN source LIKE 'github%' THEN 'github_actions'
            WHEN source LIKE '%buildmac%' THEN 'buildmac'
            WHEN source LIKE '%studio%' THEN 'studiobox'
            WHEN source LIKE '%vitest%' THEN 'vitest'
            ELSE 'deck_test'
        END AS source_kind,
        CASE
            WHEN workflow IS NOT NULL AND length(workflow) BETWEEN 1 AND 64 AND workflow NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(workflow, char(0)) = 0 THEN workflow
            WHEN source LIKE 'github%' THEN 'github_actions'
            WHEN source LIKE '%buildmac%' THEN 'buildmac'
            WHEN source LIKE '%studio%' THEN 'studiobox'
            WHEN source LIKE '%vitest%' THEN 'vitest'
            ELSE 'deck_test'
        END AS workflow_safe,
        result, flaky_rerun, elapsed_s, queue_wait_s
    FROM test_run
    WHERE started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days')
)
GROUP BY host_safe, source_kind, workflow_safe
ORDER BY failed DESC, runs DESC;

-- 12) Studio voice health & latency (24h)
CREATE VIEW IF NOT EXISTS v_voice_health_24h AS
SELECT
    host, COALESCE(audio_source, 'unknown') AS audio_source,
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
GROUP BY host, COALESCE(audio_source, 'unknown');

-- 13) Structured errors grouped (24h, fatal/error; team_safe: NO free-text summary)
CREATE VIEW IF NOT EXISTS v_errors_recent_24h AS
SELECT
    host, component, code AS error_code, route_or_op, level AS severity,
    SUM(count) AS occurrences, MAX(at) AS last_seen_at
FROM obs_log_entry
WHERE level IN ('fatal', 'error')
  AND at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')
GROUP BY host, component, code, route_or_op, level
ORDER BY occurrences DESC, last_seen_at DESC;

-- 14) Structured fleet logs timeline (24h, all levels; team_safe: NO free-text summary)
CREATE VIEW IF NOT EXISTS v_logs_recent_24h AS
SELECT
    at, host, component, level, harness, lane_name, code, route_or_op, fingerprint, count
FROM obs_log_entry
WHERE at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')
ORDER BY at DESC;

-- 14b) Owner-only logs timeline (adds scrubbed summary_redacted; NOT agent-default)
CREATE VIEW IF NOT EXISTS v_logs_owner_24h AS
SELECT
    at, host, component, level, harness, lane_name, code, route_or_op, fingerprint, summary_redacted, count
FROM obs_log_entry
WHERE at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-24 hours')
ORDER BY at DESC;

-- 15) Eval trends & regressions (30d)
CREATE VIEW IF NOT EXISTS v_eval_trends_30d AS
SELECT
    host, suite, trigger,
    COUNT(*) AS runs_30d,
    ROUND(100.0 * AVG(pass_rate), 1) AS avg_pass_pct,
    ROUND(100.0 * MIN(pass_rate), 1) AS min_pass_pct,
    SUM(flaky_cases) AS total_flaky_cases,
    SUM(regressed) AS regressions_30d,
    ROUND(AVG(p95_ms), 1) AS avg_p95_ms,
    MAX(started_at) AS last_run_at
FROM obs_eval_run
WHERE started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-30 days')
GROUP BY host, suite, trigger
ORDER BY regressions_30d DESC, suite;

-- 16) Studio/fleet watch health (backed by live Dec 6 obs_watch_status table;
--     view-level closed enum on watch + strict identifier allow-lists on host & metric)
CREATE VIEW IF NOT EXISTS v_watch_health_current AS
SELECT
    CASE WHEN length(host) BETWEEN 1 AND 64 AND host NOT GLOB '*[^A-Za-z0-9_.-]*' AND instr(host, char(0)) = 0 THEN host ELSE '(other)' END AS host,
    CASE WHEN watch IN ('hermes', 'sec', 'health') THEN watch ELSE '(other)' END AS watch,
    CASE WHEN length(metric) BETWEEN 1 AND 48 AND metric NOT GLOB '*[^a-z0-9_]*' AND instr(metric, char(0)) = 0 THEN metric ELSE '(other)' END AS metric,
    value,
    CASE WHEN last_run_at IS NOT NULL AND ((length(last_run_at) = 20 AND last_run_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(last_run_at) BETWEEN 22 AND 30 AND last_run_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(last_run_at, 21, length(last_run_at) - 21) NOT GLOB '*[^0-9]*')) AND instr(last_run_at, char(0)) = 0 THEN last_run_at ELSE NULL END AS last_run_at,
    CASE WHEN ((length(collected_at) = 20 AND collected_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(collected_at) BETWEEN 22 AND 30 AND collected_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(collected_at, 21, length(collected_at) - 21) NOT GLOB '*[^0-9]*')) AND instr(collected_at, char(0)) = 0 THEN collected_at ELSE NULL END AS collected_at
FROM obs_watch_status
ORDER BY host, watch, metric;

-- 17) Ingest & ask-intake freshness monitor (detects stalled capturers AND ask blackouts;
--     team_safe: view-level allow-list on capturer/timestamps + closed status_code enum ONLY)
CREATE VIEW IF NOT EXISTS v_ingest_freshness AS
SELECT capturer, last_at, age_minutes, ok, rows_written, status_code
FROM (
    SELECT
        CASE WHEN capturer IS NOT NULL AND length(capturer) BETWEEN 1 AND 64 AND capturer NOT GLOB '*[^A-Za-z0-9_.:-]*' AND instr(capturer, char(0)) = 0 THEN capturer ELSE '(other)' END AS capturer,
        CASE WHEN ended_at IS NOT NULL AND ((length(ended_at) = 20 AND ended_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z') OR (length(ended_at) BETWEEN 22 AND 30 AND ended_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9]*Z' AND substr(ended_at, 21, length(ended_at) - 21) NOT GLOB '*[^0-9]*')) AND instr(ended_at, char(0)) = 0 THEN ended_at ELSE NULL END AS last_at,
        ROUND((julianday('now') - julianday(ended_at)) * 1440.0, 1) AS age_minutes,
        ok,
        rows_written,
        CASE WHEN ok = 1 THEN 'ok' ELSE 'capture_failed' END AS status_code,
        ROW_NUMBER() OVER (PARTITION BY capturer ORDER BY started_at DESC, id DESC) AS rn
    FROM capture_run
)
WHERE rn = 1
UNION ALL
SELECT
    'owner_ask_intake' AS capturer,
    MAX(said_at) AS last_at,
    ROUND((julianday('now') - julianday(MAX(said_at))) * 1440.0, 1) AS age_minutes,
    CASE WHEN MAX(said_at) >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days') THEN 1 ELSE 0 END AS ok,
    COUNT(*) AS rows_written,
    CASE WHEN MAX(said_at) < strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-7 days') THEN 'ask_intake_stale_gt_7d' ELSE 'ok' END AS status_code
FROM ask_meta
HAVING COUNT(*) > 0
ORDER BY ok ASC, age_minutes DESC;

-- Populate exact-name safe-view allow-list (17 team_safe views with ZERO free-text columns
-- for default agent --sql, plus 3 owner_redacted views gated behind explicit --owner on deckbox)
INSERT OR REPLACE INTO obs_safe_view (view_name, privacy_class, description) VALUES
    ('v_overview_24h',                'team_safe',      '24h fleet KPIs (tokens-only centrally)'),
    ('v_harness_activity_7d',         'team_safe',      '7d all-harness sessions, turns, tokens & limits'),
    ('v_tokens_by_account_model_30d', 'team_safe',      '30d tokens by host, account slot & model (live obs_token_daily, no paths)'),
    ('v_lane_tokens_30d',             'team_safe',      '30d token usage per lane, host & harness'),
    ('v_time_today',                  'team_safe',      'Today dwell minutes by host, harness, lane & status/substate'),
    ('v_account_limits_current',      'team_safe',      'Current quota/limit state per host, harness, account & window'),
    ('v_unfinished_asks',             'team_safe',      'Open & mined unfinished asks metadata ranked by age (no titles/source_ref)'),
    ('v_unfinished_asks_owner',       'owner_redacted', 'Owner-only unfinished asks with redacted title & source_ref (--owner only)'),
    ('v_ask_cycle_time',              'team_safe',      'Owner ask -> start/merge/release/install/done hours'),
    ('v_pr_review_stats_30d',         'team_safe',      '30d review pass/rework rates & finding counts by reviewer family'),
    ('v_failed_reviews_30d',          'team_safe',      '30d non-passed reviews with severity/category/line metadata (no paths/titles)'),
    ('v_failed_reviews_owner_30d',    'owner_redacted', 'Owner-only non-passed reviews with repo-relative file_path & redacted title (--owner only)'),
    ('v_ci_health_7d',                'team_safe',      '7d CI & deck-test pass rates by closed source_kind & workflow'),
    ('v_voice_health_24h',            'team_safe',      '24h Studio voice turns, barge-in latency & drops'),
    ('v_errors_recent_24h',           'team_safe',      '24h grouped fatal/error codes & routes (metadata only, no free text)'),
    ('v_logs_recent_24h',             'team_safe',      '24h structured log timeline across all boxes (metadata only, no free text)'),
    ('v_logs_owner_24h',              'owner_redacted', 'Owner-only 24h logs timeline with scrubbed summary_redacted (--owner only)'),
    ('v_eval_trends_30d',             'team_safe',      '30d eval suite pass rates & regression counts'),
    ('v_watch_health_current',        'team_safe',      'Current Studio/fleet watch status from live obs_watch_status'),
    ('v_ingest_freshness',            'team_safe',      'Per-capturer freshness & ask-intake blackout monitor (closed status_code enum)');

-- Seed 17 agent-safe saved queries + 3 owner-only saved queries
INSERT OR REPLACE INTO obs_saved_query (name, view_name, description, sql_text, safe_for_agents) VALUES
    ('overview',              'v_overview_24h',                '24h fleet KPIs', 'SELECT * FROM v_overview_24h;', 1),
    ('harnesses',             'v_harness_activity_7d',         '7d all-harness activity, latency, tokens & limits', 'SELECT * FROM v_harness_activity_7d;', 1),
    ('tokens',                'v_tokens_by_account_model_30d', '30d tokens by host, account & model', 'SELECT * FROM v_tokens_by_account_model_30d;', 1),
    ('lane-tokens',           'v_lane_tokens_30d',             'What tokens did each lane use (30d)', 'SELECT * FROM v_lane_tokens_30d LIMIT 50;', 1),
    ('time-today',            'v_time_today',                  'Where did time go today (UTC day)', 'SELECT * FROM v_time_today LIMIT 50;', 1),
    ('limits',                'v_account_limits_current',      'Latest quota % & block/reset state per host & account', 'SELECT * FROM v_account_limits_current;', 1),
    ('unfinished-asks',       'v_unfinished_asks',             'Open & mined unfinished asks metadata ranked by age (team-safe)', 'SELECT * FROM v_unfinished_asks LIMIT 50;', 1),
    ('unfinished-asks-owner', 'v_unfinished_asks_owner',       'Owner-only unfinished asks with redacted title & source_ref', 'SELECT * FROM v_unfinished_asks_owner LIMIT 50;', 0),
    ('ask-cycle',             'v_ask_cycle_time',              'Owner ask -> release/install/done hours', 'SELECT * FROM v_ask_cycle_time ORDER BY said_at DESC LIMIT 50;', 1),
    ('reviews',               'v_pr_review_stats_30d',         '30d sealed review pass/rework rates & findings', 'SELECT * FROM v_pr_review_stats_30d;', 1),
    ('failed-reviews',        'v_failed_reviews_30d',          'Which reviews failed and why (metadata only, team-safe)', 'SELECT * FROM v_failed_reviews_30d LIMIT 50;', 1),
    ('failed-reviews-owner',  'v_failed_reviews_owner_30d',    'Owner-only failed reviews with repo-relative path & redacted title', 'SELECT * FROM v_failed_reviews_owner_30d LIMIT 50;', 0),
    ('ci',                    'v_ci_health_7d',                '7d CI & deck-test health by workflow', 'SELECT * FROM v_ci_health_7d;', 1),
    ('voice',                 'v_voice_health_24h',            '24h Studio voice latency & drops', 'SELECT * FROM v_voice_health_24h;', 1),
    ('errors',                'v_errors_recent_24h',           '24h grouped error codes & routes (team-safe)', 'SELECT * FROM v_errors_recent_24h LIMIT 50;', 1),
    ('logs',                  'v_logs_recent_24h',             '24h structured log timeline (team-safe)', 'SELECT * FROM v_logs_recent_24h LIMIT 100;', 1),
    ('logs-owner',            'v_logs_owner_24h',              'Owner-only 24h log timeline with scrubbed summary_redacted', 'SELECT * FROM v_logs_owner_24h LIMIT 100;', 0),
    ('evals',                 'v_eval_trends_30d',             '30d eval suite pass rates & regressions', 'SELECT * FROM v_eval_trends_30d;', 1),
    ('watch',                 'v_watch_health_current',        'Current Studio/fleet watch status', 'SELECT * FROM v_watch_health_current;', 1),
    ('freshness',             'v_ingest_freshness',            'Capturer & ask-intake freshness monitor', 'SELECT * FROM v_ingest_freshness;', 1);

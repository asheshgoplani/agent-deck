# Runtime health

The TUI, `web --no-tui`, and `notify-daemon` sample their own runtime once a minute and on startup/shutdown. Samples stay on the machine in the selected profile's `logs/health` directory. They contain resource counts and timings, never session transcripts. Ordinary CLI commands do not start a sampler.

```toml
[health]
enabled = false        # default: true; restart long-lived processes after changing
session_events = false # default: true; the per-session event journal `session metrics` reads
```

```sh
agent-deck health
agent-deck -p work health --json --since 30m
agent-deck doctor --json
agent-deck remote exec office health --json --since 1h
```

Remote exec runs the same command on the configured owner host, using that remote's profile and returning the same JSON schema. It requires a remote binary with the health command.

Each process is identified by role, PID and start time, so PID reuse does not merge unrelated history. Reports include latest observations, min/p50/max within the requested window, and warnings. Missing observations are `null`, never zero. Samples older than two minutes are marked stale; recent samples alone do not prove that a process remains alive.

Each sample carries `binary_version`, the running binary's version string, alongside the record schema `version`, so a mixed deck (e.g. a partially updated remote) is visible in `health --json` and `doctor` rather than silently mixed into one series. Samples written before this field existed simply omit it; it decodes as empty, never a fabricated value.

Default budgets are status pass under 250 ms, fewer than 512 open descriptors, at most twice as many tmux subprocess starts as sessions, and remote poll under two seconds. CPU percent uses one core as 100%, so a multithreaded process can exceed 100%. Tmux counts measure process-wide starts during the status-pass interval and can include overlapping background work. The footer does not warn on one over-budget sample: the tmux-call warning needs three consecutive breaches, and detach reconciliation plus the per-client status-bar refresh (one command per attached viewer, including a web terminal) are not charged to that budget. Hook counts cover the shared hooks directory; more than 4096 entries is reported as unknown to bound sampler work. Timing observations refer to operations measured during the sampling interval; missing operations remain unknown.

Files rotate at 1 MiB with one backup and age out after seven days while a sampler runs. Cleanup retains the newest 128 files plus files modified in the last two minutes, so active writers are not removed. Health collection errors do not interrupt the application; missing data remains visible as unknown in the report. Disabling collection leaves existing history available.

The tagged headless regression runs the status path against 100 fake sessions in both disconnected and active Codex fleets. The Codex fixture primes discovery caches as a running TUI would, then asserts that the measured pass still synchronizes metadata and retains every session identity:

```sh
go test -tags runtimehealthperf ./internal/ui -run TestPerf_RuntimeHealth -count=1 -v
```

Run tests inside Docker as required by the repository development workflow. `PERF_BUDGET_MULTIPLIER` scales timing budgets for shared runners. Synthetic sessions exercise the local status path, not live SSH latency or production-scale filesystem histories.

## Stale config overrides

Run `agent-deck doctor` after renaming or removing a conductor or group. For example, splitting `ops` into two conductors can leave an unused section in `config.toml`.

```text
WARNING config: [conductors.ops] names no conductor (have: ops-default, ops-personal)
```

Doctor checks metadata in the configured conductor directory, including linked homes. Each warning lists up to five names and counts any others. For groups, Doctor checks both the legacy and XDG data roots. It follows linked profile directories, checks each resolved directory once and includes pre-profile and pending `sessions.json` migrations. Every existing profile has a `my-sessions` group, even when empty. A parent path matches its descendants.

Use the exact, case-sensitive stored path for overrides. For example, `create = true` under `[groups."Lab Team"]` creates `Lab-Team`. Put model settings under `[groups.Lab-Team.claude]`. Only `create` and `default_path` normalize the key.

Doctor uses the normal store selection rule. While a daemon is running, the session counts, untracked tmux check and group scan can see committed changes in the write-ahead log (WAL). Each query sees its own snapshot. An uncommitted change is invisible. The group scan covers both roots independently of which one is active. The tmux check uses the selected profile.

Doctor opens existing databases read-only, without running migrations or requesting checkpoints. When a WAL exists, even an empty one, SQLite coordinates with other connections and may rebuild the shared-memory index (`-shm`). When the WAL is absent, the existing no-create reader reads the main file alone to avoid creating a WAL. A writer starting during that fallback can make the result stale or cause the read to fail. If the group scan cannot read all stores or times out, Doctor reports an incomplete check and omits missing-group warnings.

Move unused settings to the intended section or remove them. Warnings leave the exit code unchanged. In `doctor --json`, each entry in `config_warnings` has `state` set to `"warning"` and a `message`. The field is absent when there are no such warnings. It also names sandbox containers made by an older version that need one stop and start of their session.

## Descriptor budget

The descriptor budget is 512 plus 16 per session, capped at 80% of the process's soft open-file limit (`ulimit -n`). The footer warns after two consecutive samples over budget, and `agent-deck health` flags the process with `descriptor count exceeds budget` followed by a hint. The warning is advisory: nothing fails until the count reaches the open-file limit, and past it opening files, sockets and tmux pipes fails. A count that stays over budget and keeps rising while the session count stays flat is a descriptor leak in that process, not a limit to raise; the hint says so when the count rose during the report window, and says the breach is historical when only earlier samples were over budget (a breakdown taken then cannot show what held them). To act on it:

1. Rerun `agent-deck health` after a while. A count that stays flat while the session count is unchanged is the steady state of a busy deck; a count that keeps growing points to a leak.
2. See what the process holds, using the PID from the report: `lsof -p <pid> | awk 'NR>1 {print $5}' | sort | uniq -c | sort -rn`. Attach that breakdown when reporting a leak.
3. Restarting the TUI (or `web --no-tui`, `notify-daemon`) resets the count. Raising `ulimit -n` before starting raises the cap, not the 512 + 16 per session part.

## Session metrics

Next to the process samples, the transition daemon, the CLI send/restart/stop paths and the task-worker wrapper append per-session events to `logs/health/sessions-YYYYMMDD.jsonl` in the same directory (one file per UTC day, the same 1 MiB cap, backup and seven-day retention). `agent-deck session metrics <id> --json` derives turns, turn duration, waiting time, send outcomes and ack times, restarts, dead letters and worker completion time from it; `agent-deck health --json` carries the profile roll-up under `sessions`. `[health] session_events = false` stops the writers; readers then report `journal: disabled`. See the CLI reference for the field table and how to read the numbers.

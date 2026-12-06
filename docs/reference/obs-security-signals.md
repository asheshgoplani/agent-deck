# Security signals (observability layer)

[Back to the guide index](../guide/README.md)

The `internal/obs/security` package collects host security signals for the
observability layer: who logged in over SSH, which keys can log in, which TCP
ports listen, and which secret files are readable by other users. It records
**metadata only**: classes, counts, fingerprints, file modes. It never records
file contents, key material, env values, raw source addresses or absolute paths
outside your home directory.

Status: the collector and its table ship first. Wiring it into the per-profile
`trace.db`, the stats collect run and the security view of the planned stats
command comes in later slices of the observability plan.

## Signals

Each signal is a row in `obs_security_signal`, keyed by `(kind, key)`.

| kind | key | metadata | severity when new |
|---|---|---|---|
| `login` | `user\|class\|unix-time` | user, source class, login time | `high` from a public IP; `warn` from a hostname that is not an IP literal; `info` from loopback, Tailscale or a private network |
| `login_failures` | UTC hour, `2026-12-06T10` | hour, count of failed-auth sshd log lines | `warn` at 20 or more in the hour, else `info` |
| `authorized_key` | `SHA256:...` fingerprint | fingerprint, key type, comment (scrubbed, at most 64 columns), forced command yes/no (`no` when any line for the key has none), file (`~/.ssh/authorized_keys` or `~/.ssh/authorized_keys2`) | `high` |
| `listen_port` | `family/bind-class/port`, e.g. `tcp4/any/22` | port, family (`tcp4`/`tcp6`), bind class, owning process name when readable | `high` when bound to any address or a public IP; `warn` on a private IP; `info` on loopback or Tailscale |
| `secret_file_mode` | `path@mode`, e.g. `~/.ssh/id_ed25519@0644` | path class, path (`~/...` or `<agent-deck>/...`), mode | `high` when group or world readable; `warn` when only group/world writable or executable |

Address classes: `loopback` (127.0.0.0/8, ::1), `tailscale` (100.64.0.0/10,
fd7a:115c:a1e0::/48), `private` (RFC 1918, IPv6 ULA, link-local), `any`
(0.0.0.0, ::), `public` (everything else), `unknown` (a login source that is a
hostname, not an IP).

The fingerprint is the SHA256 of the decoded key blob in unpadded base64, the
same string `ssh-keygen -l` prints. A changed file mode is a new key, so a file
going from `0600` to `0644` alerts even if it alerted before at another mode.

## Sources per OS

| probe | Linux | macOS |
|---|---|---|
| logins | `last -F -w` (wtmp) | `last` (year inferred: the current year unless that is in the future) |
| failed logins | `journalctl _COMM=sshd _COMM=sshd-session --since @<last run> -o short-iso` (last 24 h on the first run); `unknown` when the journal is not readable | not collected: reported as `unknown` (`log show` is not scanned, by design) |
| authorized keys | `~/.ssh/authorized_keys` and `~/.ssh/authorized_keys2` (sshd's default `AuthorizedKeysFile`), read the way sshd reads them (options, `\"` escapes, `rsa-sha2-*` type names, NUL ends a line, non-regular files skipped); when unsure it lists a key rather than hide one, so a line sshd would reject may still appear | same |
| listening ports | `/proc/net/tcp` and `/proc/net/tcp6` LISTEN rows; socket inode to process name through `/proc/<pid>/fd` and `/proc/<pid>/comm`, where readable | `lsof -nP -iTCP -sTCP:LISTEN -Fpctn` |
| secret files | `~/.ssh/id_*` (not `.pub`), `~/.ssh/*.pem`, `~/.ssh/*.key`, `~/.claude*/.credentials.json`, `~/.codex/auth.json`, top-level files of each agent-deck config dir, `profiles/*/state.db` and `profiles/*/trace.db` under it | same |

Every probe reads through injectable roots (`/proc` root, home, agent-deck
config dirs and a command runner), so tests run on fixtures. Probe commands run
with a minimal environment (`PATH`, `TZ`, `LC_ALL=C`), a 5 s timeout, and their
stderr is discarded.

Each run also reports one status per probe: `ok`, `unavailable` (with a fixed
reason such as "sshd journal not readable", never the command's error text) or
`skipped` (not collected on this OS, or no home directory). A missing source is
never reported as "nothing found". A source that exists but cannot be read in
full (an authorized_keys file over 1 MiB, a secret-file directory or file that
cannot be listed or stat'ed) marks the probe `unavailable` while keeping the
signals it could check.

## Storage and diffing

`EnsureSchema(db)` creates the table in a caller-provided database (the
per-profile `trace.db`):

```sql
CREATE TABLE IF NOT EXISTS obs_security_signal (
	kind       TEXT NOT NULL,
	key        TEXT NOT NULL,
	meta_json  TEXT NOT NULL DEFAULT '{}',
	severity   TEXT NOT NULL CHECK (severity IN ('info','warn','high')),
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	PRIMARY KEY (kind, key)
);
```

- `Upsert` records a run and returns only the signals that were not in the
  table before, so only changes alert. A known signal keeps its `first_seen`
  and severity and gets a fresh `last_seen` and metadata. On an empty table
  every signal is new; a caller that wants a quiet first run (a baseline)
  checks the table before the first upsert.
- `Prune(olderThan)` deletes rows whose `last_seen` is older than the cutoff.
  The retention in the observability plan is 90 days after `last_seen`.
- `List` reads every row back, newest `last_seen` first.

Times are unix seconds. The schema is additive (`IF NOT EXISTS`) and safe to
run on every open.

## Privacy

- Metadata is a closed Go struct (no free-form map), so every new field is a
  reviewed change.
- Logins keep the source **class**, never the IP or hostname. Listening ports
  keep the bind class, never the bind address.
- authorized_keys: the key blob, options and forced command text are never
  kept, only "forced command: yes/no". Comments go through the trace scrubber
  (`internal/trace/scrub.go`, which strips token-shaped strings), have control
  characters replaced and the key blob removed, and are cut to 64 columns. The
  comment is free text written by whoever added the key: the scrubber removes
  secret-shaped strings but cannot guarantee that every private word is gone,
  so do not put anything private in a key comment.
- Login usernames and process names come from command output and `/proc`: control
  characters are replaced and they are cut to 64 columns.
- Secret files are checked with `stat` only; they are never opened. Paths are
  shown as `~/...` (under home), `<agent-deck>/...` (under a config dir outside
  home) or `<other>/<name>`; control characters in file names are replaced and
  the path is cut to 96 columns.
- Failed logins are counted per hour; the log lines (usernames tried, source
  addresses) are not kept.
- A test plants a private key and provider tokens in every file the collector
  touches and asserts none of it, the key blobs, the public IPs or the fixture
  root path appear in the returned structs, their JSON or the database rows.

## Mapping from Studio sec-watch.py

Studio's `sec-watch.py` (owner-run, outside this repo) checks the same four
areas. Once the collector ships there, sec-watch can read this layer's JSON
instead of probing on its own:

| sec-watch check | signal kind | note |
|---|---|---|
| new SSH login | `login` | public source = `high`; Tailscale and LAN = `info` |
| failed SSH logins / brute force | `login_failures` | per-hour count; `unknown` on macOS |
| new authorized key | `authorized_key` | any new fingerprint = `high` |
| new listening port | `listen_port` | any/public bind = `high` |
| secret file permissions | `secret_file_mode` | group/world readable = `high` |

Not covered yet (follow-ups): `.env` files under configured project roots,
login method (password or public key) per login, and a macOS failed-login
source.

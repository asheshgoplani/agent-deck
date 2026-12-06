# Security signals (observability layer)

[Back to the guide index](../guide/README.md)

The `internal/obs/security` package collects host security signals for the
observability layer: who logged in over SSH, which keys can log in, which TCP
ports listen, and which secret files are readable by other users. It records
**metadata only**: classes, counts, fingerprints, file modes. It never records
file contents, key material, env values, raw source addresses or absolute paths
outside your home directory.

The table lives in the per-profile `trace.db` (schema v2 creates it).
`agent-deck stats security` runs the probes and stores their result
(`StoreRun`); every other `stats` view and `GET /api/stats` read it without
probing (`ReadSnapshot`), and the default view shows an UNSAFE block for new
high signals. Retention: `[observability] security_days` (90 days after a
run last saw a signal). How to read it:
[observability guide](../guide/observability.md#security-signals).

## Signals

Each signal is a row in `obs_security_signal`, keyed by `(kind, key)`.

| kind | key | metadata | severity when new |
|---|---|---|---|
| `login` | `user\|class\|unix-time` | user, source class, login time | `high` from a public IP; `warn` from a hostname that is not an IP literal; `info` from loopback, Tailscale or a private network |
| `login_failures` | UTC hour, `2026-12-06T10` | hour, count of failed-auth sshd log lines | `warn` at 20 or more in the hour, else `info` |
| `authorized_key` | `SHA256:...` fingerprint | fingerprint, key type, comment (`[redacted]` when the line has one; the text is never kept), forced command yes/no, failing safe (`no` when any line for the key has no `command=`; `yes` only when every line has one and at least one has options sshd accepts and a key that parses; left out, meaning unknown, when every line has `command=` but options sshd rejects, or when any line of the key is uncertain, see the fail-safe rule below), options class (see below), file (`~/.ssh/authorized_keys` or `~/.ssh/authorized_keys2`) | `high`; again `high` when its access widens, `info` when it narrows |
| `authorized_keys_link` | the file's own path, `~/.ssh/authorized_keys` or `~/.ssh/authorized_keys2` | path, note `symlink outside home` | `high`: the file is a symlink that resolves out of home, so it was not read and the keys behind it are unknown. The target path is never recorded. Returned again as `high` with `change` = `unchecked` on every run while it stays |
| `authorized_keys_oversize` | the file's own path | path, note `larger than 1 MiB, keys past it not checked` | `high`: only the first 1 MiB of whole lines is read, so keys past it are not listed; the file itself alerts, and is returned again as `high` with `change` = `unchecked` on every run while it stays |
| `listen_port` | `family/bind-class/port`, e.g. `tcp4/any/22` | port, family (`tcp4`/`tcp6`), bind class, owning process name when readable | `high` when bound to any address or a public IP; `warn` on a private IP; `info` on loopback or Tailscale |
| `secret_file_mode` | `path@mode`, e.g. `~/.ssh/id_ed25519@0644` | path class, path (`~/...` or `<agent-deck>/...`), mode | `high` when group or world readable; `warn` when only group/world writable or executable |
| `secret_file_link` | the link's own path, e.g. `~/.ssh/id_ed25519` | path class, path of the link (`~/...` or `<agent-deck>/...`), note `symlink outside home` | `warn`: the file is a symlink that resolves out of home and the config dirs, so its mode was not checked. The target path and mode are never recorded |
| `secret_dir_oversize` | the directory's displayed path: `~/.ssh`, `~`, `<agent-deck>` or `<agent-deck>/profiles` | path, note `more than 4096 entries, entries past it not checked` | `warn`: a secret-file directory is listed only up to 4096 entries (by directory order, then sorted), so secret files past the cap are not checked; the secret files probe is then `unavailable` (partial: the entries within the cap were checked) |

Address classes: `loopback` (127.0.0.0/8, ::1), `tailscale` (100.64.0.0/10,
fd7a:115c:a1e0::/48), `private` (RFC 1918, IPv6 ULA, link-local), `any`
(0.0.0.0, ::), `public` (everything else), `unknown` (a login source that is a
hostname, not an IP).

The fingerprint is the SHA256 of the key's canonical encoding (the blob
parsed and encoded again) in unpadded base64, the same string `ssh-keygen -l`
prints. sshd compares key values, so one key spelled two ways (an RSA number
padded with zero bytes) is one key with one fingerprint. An `ssh-rsa` key the
Go SSH library refuses but sshd accepts (exponent over 24 bits, under 3, or
even) is re-encoded by hand the way sshd reads it (leading zero bytes of `e`
and `n` stripped, one `0x00` kept when the high bit is set) and fingerprinted
in that form; its lines are uncertain. A blob of any other type the parser
cannot parse (a key type it does not know) is fingerprinted as written; two
spellings of such a key cannot be joined, but every line of it is uncertain.

### authorized_key options class and re-alerts

**Fail-safe rule.** The collector does not try to predict exactly which line
sshd picks when it cannot be sure how sshd reads a line. The parser models
OpenSSH 7.8 and later; where older sshd read a line differently (fields split
only at a space, short type names such as `RSA` or `ED25519`), the line is
handled fail safe as uncertain. A line is *uncertain* when it has:

- any byte, anywhere in the line, other than printable ASCII (0x21-0x7E),
  space or tab: a control byte (`\r`, `\v`, `\f`, NUL, escape and the rest),
  DEL, or any non-ASCII byte (UTF-8 white space such as U+00A0, U+0085,
  U+2028, U+3000, or an accented letter in a comment). This covers leading and
  trailing white space other than space and tab. Fields are split only on
  space and tab and no Unicode-aware trimming is done; such a line is still
  parsed leniently (ASCII white space trimmed from its ends, `\r`, `\v`, `\f`
  skipped inside the blob, nothing after a NUL) so its key is listed, not hidden;
- options the parser cannot parse or validate (an unknown option, a bad
  value, a doubled `command=`/`from=`/`principals=`, more than one `tunnel=`, the same
  `environment=` name twice, a service-name or 0 port; sshd keeps the first or
  the last of a doubled value depending on version, so neither is assumed);
- an sshd limit exceeded: more than 1024 `environment=`, more than 4096
  `permitopen=` or `permitlisten=` entries, a permit host of 1025 bytes or more;
- a `permitopen=`/`permitlisten=` value with `/`, `[` or `]` (sshd splits it
  with `hpdelim2`, at the first `:` or `/` with the brackets kept, which is not
  copied here; an IPv6 `[::1]:22` entry is therefore uncertain too, so the
  1025-byte host limit above is only checked on hosts without brackets);
- a key blob that only a lenient base64 decoder reads (non-zero trailing bits,
  missing padding): sshd's decoder refuses it, but the key is still listed;
- a key blob that is not already in canonical form (it is listed under the
  canonical fingerprint) or that does not parse as a key;
- an `expiry-time=` before 1970-01-02 (sshd refuses a time at or before the
  epoch, and the local time zone moves that edge);
- a type field that is not exactly the blob's own type or one of sshd's
  aliases for it (`rsa-sha2-256`/`512` and their `-cert-v01@openssh.com`
  forms, `webauthn-sk-ecdsa-sha2-nistp256@openssh.com`); there is no prefix
  rule, so `webauthn-ssh-ed25519` is uncertain, not a line of the real key.
  Any type-like token (letters of either case, digits, `-._@+`) followed by a
  blob that parses is listed under the blob's key this way, so a short name
  (`RSA`, `DSA`, `ED25519`, `ECDSA`, any case) or an unknown name never hides
  a key;
- a tab anywhere inside the line (between fields, or in an option or the
  comment): sshd before 7.8 split fields only at a space. Leading and
  trailing tabs are skipped by every sshd and do not count;
- any line of an authorized_keys file that sshd with `StrictModes` may skip:
  the file, or a directory from its own up to home, is group or world
  writable or owned by someone other than the user and root (sshd then goes
  on to the next file, so its lines must not shadow `authorized_keys2`).

An uncertain line makes the key's forced state unknown (`forced_command` left
out), makes any change to that key a widening (`high`, never `info`), and never
hides later lines: it is treated as a line that may or may not match, so the
lines after it are always compared. A false `high` is acceptable; a missed
widening is not.

`key_options` is the key's options class: a sorted comma list of
`cert-authority`, `expiry`, `forced`, `from`, `no-port-forwarding`, or `none`.
It is computed over every line for the key, toward the widest access: a
restriction (`expiry` for `expiry-time=`, `forced` for a forced command that is
`yes`, `from` for `from=`, `no-port-forwarding` for `restrict` or
`no-port-forwarding` not re-enabled by a later `port-forwarding`) counts only
when every line has it; the grant `cert-authority` counts when any line has it.
Option names match in any case, as in sshd; option values are never kept.

`key_lines` holds the key's distinct lines, in file order (`authorized_keys`
then `authorized_keys2`), each as sorted option tokens: `r:<name>`
for a restriction, `g:<name>` for a grant. Restrictions: `command`, `from`,
`expiry-time`, `principals`, `tunnel`, `permitopen` and `permitlisten` (allow
lists: `r:<name>` marks that the line has one and each entry is a
`p:<name>=<digest>` token; a line whose entries are a subset of another line's
is no wider), `verify-required`, `restrict` (it also sets sshd's restricted
flag, which refuses tunnel forwarding and covers future restrictions, and no
per-flag option turns it back on), and `uncertain` for a line the fail-safe rule
below covers (its digest covers the whole raw line, so any edit to it changes
the token). Ports in `permitopen=`/`permitlisten=` and `tunnel=` are
read as sshd's `a2port`/`a2tun` read them (leading `+` or white space allowed;
port 0 is refused). A service-name port is not resolved (the services database
is not read), so such a line is uncertain. Grants: each `environment=`,
`cert-authority`, `no-touch-required`, and each on-by-default permission left on
after `restrict`, `no-<flag>` and `<flag>` in order (`agent-forwarding`,
`port-forwarding`, `pty`, `user-rc`, `x11-forwarding`). An option value appears
only as `=<16 hex>`, an HMAC-SHA256 digest keyed by a local secret (`Env.DigestKey`),
never as text.

The digest key is 32 random bytes in a 0600 file that
`LoadOrCreateDigestKey(path)` creates once (written to a temporary file and
linked into place, so the file only ever holds a whole key; two first runs end
up with the same key) and reads back (a symlink, a wider
mode or a wrong size is refused). It must stay out of `trace.db` and any
snapshot: with it, a short value such as a forced command could be guessed from
its digest. Without a key the tokens carry no values and value changes cannot be
seen: the `authorized_keys` probe is `unavailable` with the reason "option
values not compared: no digest key" (its keys are still listed and a new key
still alerts), and every key with option values is returned as `high` with
`change` = `unverified` on every run until a key is configured, also in a run
where it otherwise looks narrowed.

The signal is keyed by fingerprint, so its row stays the same when the options
change, but `Upsert` compares the class and the lines with the stored ones.
sshd uses the first line, in file order, whose condition lets the login
through: `from=`, `expiry-time=` and `principals=` (a non-matching one makes
sshd move on to the next line), an uncertain line (it may be skipped), and
`cert-authority` (the line matches certificates, not the key). The conditions
are only digests, so the comparison takes each distinct condition as true or
false independently (more combinations than a real login can meet) and checks
every combination: the change is a widening when, for some combination, the
line a login gets now is wider than the line it got before (it lacks a
restriction the old line had, including one whose value changed, or has a grant
the old line lacked), or a login gets a line now and got none before. Lines
with the same condition hold or fail together in both lists. So reordering
lines, removing an earlier restricted line, adding `from=` or `expiry-time=` to
a line that shadowed a wider one, or adding a line a login can reach first, is a
widening and returns the key again as `high` with `change` = `widened`, as is a
class that lost a restriction or gained `cert-authority`, as is any change to a
key with an uncertain line (fail-safe rule), as is any change to a key that has
a `cert-authority` line before or after (such a line trusts certificates, whose
reach the collector does not see). Any other change is a
narrowing, returned as `info` with `change` = `narrowed`. A key with more than
about a million line pairs to compare counts as widened. The comparison is
against the last run, so widening again after a narrowing alerts again. A
stored row that cannot be decoded, or one without `key_lines`, counts as
widened.

### secret_file_mode keys

The `secret_file_mode` key is the displayed path plus the mode. Only files wider
than `0600` are signals, so a file that is fixed to `0600` stops producing one
(its row ages out). A file whose mode changes between two wide modes (`0640` to
`0644`) gets a new key and alerts again. Two candidates that display the same
path (a `~/...` file also listed through a config dir) are one signal.

## Sources per OS

| probe | Linux | macOS |
|---|---|---|
| logins | `last -F -w` (wtmp). Local ttys, X displays (`:0`) and tmux windows in their exact shape (`tmux(<pid>).%<pane>`) and screen windows opened locally (`:pts/1:S.0`, starting with `:`) are skipped; any other host is a remote source, including one whose name starts with `screen` or `tmux(` and a screen window opened from a remote session (`<host>:S.<n>`, listed again under that host). The system records (`reboot system boot`, `shutdown system down`, `runlevel (to lvl N)`, `wtmp begins`) are skipped by their shape, so a real account named `shutdown` or `reboot` still counts. wtmp holds only sessions with a pty: SSH sessions without one (`ssh host cmd`, `ssh -T`, `scp`, `sftp`, forward-only) are not listed | `last` (year inferred: the current year unless that is in the future; times have minute precision, so a login is kept when its minute is not before the minute of the last run, and the key dedupes it); same rules (`reboot ~` / `shutdown ~` are system records) |
| failed logins | `journalctl _COMM=sshd _COMM=sshd-session --since @<last run> -o short-iso` (journalctl ORs matches on the same field; last 24 h on the first run). `<last run>` is moved back to the start of its UTC hour, so each hour's count covers the whole hour and an hour split over several runs still reaches the warn threshold (the row's count is replaced with the whole-hour count). Counted lines are sshd's own messages that start with `Failed <method> for ` (any method: password, publickey, keyboard-interactive, hostbased, gssapi-with-mic, none) or `Invalid user ` right after `sshd[pid]: ` (or `sshd-session[pid]: `); the phrase elsewhere in a line does not count. `unknown` when no system journal file under `/var/log/journal` or `/run/log/journal` can be opened as a regular file (opened without blocking, so a FIFO cannot stall the probe) (journalctl exits 0 with no entries for a user outside `adm`/`systemd-journal`), or when journalctl fails | not collected: reported as `unknown` (`log show` is not scanned, by design) |
| authorized keys | `~/.ssh/authorized_keys` and `~/.ssh/authorized_keys2` (sshd's default `AuthorizedKeysFile`), read the way sshd reads them (options, `\"` escapes, `expiry-time=` with an optional `Z` or `UTC` suffix in any case and fields range-checked as strptime reads them (a day past the month end is accepted, as in sshd), the type field certain only when it is exactly the blob's own type or one of sshd's aliases for it: `rsa-sha2-256`, `rsa-sha2-512`, their `-cert-v01@openssh.com` forms for an RSA key or certificate, and `webauthn-sk-ecdsa-sha2-nistp256@openssh.com` for an `sk-ecdsa-sha2-nistp256@openssh.com` key; any other type name, such as `webauthn-ssh-ed25519` or the type of another key, lists the blob's key with an uncertain line, NUL ends a line, non-regular files skipped). A symlink is followed only while it stays inside home; one that resolves out of home is not read, is an `authorized_keys_link` signal (`high`) and marks the probe `unavailable`. The file is opened without following a final symlink and without blocking on a FIFO, checked on the open file, and the path is resolved again after the open: it must still lead inside home to the same file, else the file is not read and the probe is `unavailable`; when unsure it lists a key rather than hide one, so a line sshd would reject may still appear | same |
| listening ports | `/proc/net/tcp` and `/proc/net/tcp6` LISTEN rows (a missing `tcp6` is fine; an unreadable one keeps the IPv4 rows and marks the probe `unavailable`); socket inode to process name through `/proc/<pid>/fd` and `/proc/<pid>/comm`, where readable; the `/proc` listing and each `fd` listing stop at 32768 entries (past that some ports show no process name). Each `/proc` file is read without following a final symlink, without blocking, and up to 64 MiB (more fails the probe) | `lsof -nP -iTCP -sTCP:LISTEN -Fpctn`. Run as a normal user, `lsof` lists only that user's own listeners, so other users' and root's ports are missing while the probe still reports `ok` |
| secret files | `~/.ssh/id_*` (not `.pub`), `~/.ssh/*.pem`, `~/.ssh/*.key`, `~/.claude*/.credentials.json`, `~/.codex/auth.json`, top-level files of each agent-deck config dir, `profiles/*/state.db` and `profiles/*/trace.db` under it. Symlinks are resolved (top-level symlinks of a config dir are candidates too); a file that resolves outside home and the config dirs is not checked and is reported as a `secret_file_link` signal (`warn`, note `symlink outside home`) instead of being skipped silently. A link to a directory is not a file and is skipped. Directories are opened without blocking and only if they are directories, so a FIFO put where `~/.ssh` or a config dir's `profiles` is expected cannot stall the probe. Each directory listing stops at 4096 entries: a directory with more is a `secret_dir_oversize` signal and the probe is `unavailable` with reason `some secret files not readable or a directory too large, the rest was checked`. The mode is taken with `lstat` on the resolved path, and the path is resolved and `lstat`ed again: it must give the same path, file and mode, else the probe is not complete. A process of the same user that swaps a directory on the path for a symlink and back between those steps could still have the mode of a file outside home reported under the in-root name; only that mode leaves the probe, never the target path or content. Relative config dirs are ignored | same |

The probes take their roots from an `Env`: the `/proc` root, home, the
agent-deck config dirs, the journal dirs and a command runner. The command
probes go through the runner; the file probes (authorized keys, secret files,
`/proc`) read the real filesystem under the given roots, so tests point the
roots at fixture directories. Probe commands run
with a minimal environment (`PATH`, `TZ=UTC`, `LC_ALL=C`) and a 5 s timeout. `TZ` is always UTC, never the caller's: `last` prints wall-clock times with no zone, and reading them back in a local zone loses logins in a DST fall-back hour (or everywhere, with a `TZ` string Go cannot load). A probe name is looked up only in `/usr/bin`, `/bin`,
`/usr/sbin` and `/sbin`, never through the caller's `PATH` (a shadow `last`,
`journalctl` or `lsof` earlier in it is never run), a name with a `/` is
refused, and the command runs with that fixed `PATH`; a tool installed
elsewhere makes its probe `unavailable`. Stdout is limited to 32 MiB (past
it the probe is `unavailable`, never a cut list), and stderr is discarded.

Each run also reports one status per probe: `ok`, `unavailable` (with a fixed
reason such as "sshd journal not readable", never the command's error text) or
`skipped` (not collected on this OS, or no home directory). A missing source is
never reported as "nothing found". A source that exists but cannot be read in
full (an authorized_keys file over 1 MiB, a secret-file directory or file that
cannot be listed or stat'ed, an unreadable `/proc/net/tcp6`) marks the probe
`unavailable` while keeping the signals it could check. Command output with a
line too long to scan is an error, not a short list.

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
	last_run   INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (kind, key)
);
CREATE TABLE IF NOT EXISTS obs_security_state (
	name  TEXT PRIMARY KEY,
	value INTEGER NOT NULL
);
```

- `Upsert` records a run and returns only the signals that were not in the
  table before, so only changes alert. Each returned signal has `change` set:
  `new`, `raised` (higher severity), `widened` or `narrowed` (authorized_key
  options, see above), `unverified` (no digest key, see above), `unchecked` (an
  `authorized_keys_link` or `authorized_keys_oversize` row seen again: keys in
  that file are not checked, so it alerts `high` every run) or `reappeared`; the stored row keeps its `first_seen`
  and its highest severity. `reappeared` is an `authorized_key`,
  `authorized_keys_link`, `authorized_keys_oversize`, `secret_file_mode`, `secret_file_link` or `secret_dir_oversize` row that
  the previous upsert did not see (a key removed and added back, a file mode
  fixed and widened again): it alerts again at its own severity, within the
  retention window too. Upserts are counted (`run_seq` in
  `obs_security_state`, `last_run` per row), so this holds for runs within the
  same second too. `UpsertReport(rep)` takes a whole `Collect` report: when
  the `authorized_keys`, `secret_files` or `listen_ports` probe did not run in
  full (`unavailable` or `skipped`, except the no-digest-key case, which still
  lists every key), rows of its kinds seen by the previous run are carried into
  this run: what the probe could not read is unknown, not cleared, so the rows
  stay in the latest run (and in `UNSAFE` while inside the alert window), and
  a later good run does not call them reappeared. With plain `Upsert`, which does not know the probe
  statuses, a run in which a probe failed leaves its rows unseen, so they alert
  as reappeared in the next run (on the safe side).
  Logins, failed-login hours and listening ports do not reappear. A known signal keeps its `first_seen`
  and gets a fresh `last_seen` and metadata. Its severity only rises: a
  signal seen again at a higher severity (a failed-login hour that crosses 20
  in a later run) is stored at that severity and returned again, so the rise
  alerts; a lower severity keeps the stored one. On an empty table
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
  kept, only "forced command: yes/no", the options class and the option
  tokens (fixed names; values only as digests keyed by a secret that is not in
  the table). The comment is free text written by
  whoever added the key, and no shape check can tell a label from a private
  word or a token the scrubber does not know, so its text is never kept: a key
  with a comment shows `[redacted]`, one without shows nothing. Keys are told
  apart by fingerprint.
- Login usernames and process names come from command output and `/proc`: control
  characters are replaced and they are cut to 64 columns.
- Secret files are checked with `stat` only; they are never opened. Symlinks
  are not followed out of home and the config dirs: such a link is reported
  under its own name with a fixed note; only whether its target is a directory
  is looked at, and the target path and mode are never recorded. Paths are shown as `~/...`
  (under home) or `<agent-deck>/...` (under a config dir outside home); control
  and bidi characters in file names are replaced and the path is cut to 96
  columns.
- Failed logins are counted per hour; the log lines (usernames tried, source
  addresses) are not kept.
- A test plants a private key, provider tokens, free-text and label-shaped key comments and a
  key-named symlink to a file outside home in its fixture files and command
  output, and asserts none of it, the key blobs, the public IPs or the fixture
  root path appear in the returned structs, their JSON or the database rows.
  The package writes no log lines and discards probe stderr.

## Mapping from Studio sec-watch.py

Studio's `sec-watch.py` (owner-run, outside this repo) checks the same four
areas. Once the collector ships there, sec-watch can read this layer's JSON
instead of probing on its own:

| sec-watch check | signal kind | note |
|---|---|---|
| new SSH login | `login` | public source = `high`; Tailscale and LAN = `info` |
| failed SSH logins / brute force | `login_failures` | per-hour count; `unknown` on macOS |
| new authorized key | `authorized_key`, `authorized_keys_link`, `authorized_keys_oversize` | any new fingerprint = `high`; access widened = `high` again; authorized_keys linked out of home or over 1 MiB = `high` |
| new listening port | `listen_port` | any/public bind = `high` |
| secret file permissions | `secret_file_mode`, `secret_file_link`, `secret_dir_oversize` | group/world readable = `high`; symlink out of home = `warn`; directory over 4096 entries = `warn` |

Not covered yet (follow-ups): `.env` files under configured project roots,
login method (password or public key) per login, a macOS failed-login
source, and SSH sessions without a pty (they never reach wtmp; counting sshd's
`Accepted` journal lines would cover them).

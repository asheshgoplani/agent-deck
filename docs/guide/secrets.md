# Passing secrets to sessions

[Back to the guide](README.md)

Give your sessions API keys and tokens without writing them into
`config.toml`, your shell history or a command line.

## Quick start

```bash
agent-deck secret set openai          # asks for the value twice, input hidden
```

```toml
# ~/.config/agent-deck/config.toml
[tools.codex]
env = { OPENAI_API_KEY = "secret:openai" }
```

Start or restart the session. The `codex` process sees `OPENAI_API_KEY`; the
config file only says `secret:openai`.

Other ways to put a value in:

```bash
pbpaste | agent-deck secret set anthropic        # from stdin (one trailing newline is dropped)
agent-deck secret set gh --from-env GH_TOKEN     # from a variable already in your shell
```

`agent-deck secret set openai sk-...` is refused on purpose: a value on the
command line stays in your shell history and is visible in `ps`.

## Where you can use `secret:NAME`

Any env map agent-deck applies when it starts a session:

| Where | Example |
|-------|---------|
| A tool | `[tools.codex]` `env = { OPENAI_API_KEY = "secret:openai" }` |
| A group | `[groups."work".claude]` `env = { ANTHROPIC_API_KEY = "secret:work-key" }` |
| A conductor | `[conductors.ops.claude]` `env = { GH_TOKEN = "secret:gh" }`, or `agent-deck conductor setup ops --env GH_TOKEN=secret:gh` |
| One restart | `agent-deck session restart my-session --env OPENAI_API_KEY=secret:openai` |

The value must be exactly `secret:NAME`. Names use letters, digits, `_`, `-`
and `.`, up to 64 characters.

If an existing config already has a value that starts with `secret:` and
should be passed literally, move it to an `env_file`: in the env maps above,
`secret:` now always means a stored secret.

Not yet: `[mcps.X].env` (it is written into the project's `.mcp.json`, so a
value there would end up in a project file), `[docker] environment_values`,
and the contents of `env_file` files. A `secret:` value in those is passed on
as the literal text.

## Commands

```bash
agent-deck secret set NAME [--from-env VAR] [--quiet]
agent-deck secret list [--json]      # names, backend and date; never values
agent-deck secret rm NAME
agent-deck secret push NAME REMOTE [--as NAME]
```

There is no command that prints a value.

Secrets belong to a profile (`-p`), like sessions: `agent-deck -p work secret
set openai` stores it for the `work` profile.

## Where values are stored

| Machine | Store |
|---------|-------|
| macOS | the login Keychain (item `agent-deck:<profile>` / `NAME`) |
| Linux desktop with a Secret Service (GNOME Keyring, KWallet) | the Secret Service, through `secret-tool` |
| Headless servers, containers, everything else | `<profile dir>/secrets/values.json`, mode 0600, in a 0700 dir |

`[secrets] backend = "file"` (or `keychain`, `libsecret`) picks one
explicitly; the default `auto` chooses as in the table. The list of names is
always kept in `<profile dir>/secrets/index.json` (no values in it).
agent-deck refuses to read a store file that other users can read or that is
a symlink.

The file is not encrypted. An encryption key would have to sit on the same
disk under the same user, which stops nobody who can already read a 0600
file, or ask for a passphrase at every session start, which breaks conductors
and sessions restored after a reboot.

## What happens at session start

agent-deck looks up each `secret:NAME`, writes the exports into a private
file (`<data dir>/runtime/launch-env/`, mode 0600) and the pane's shell
sources it and deletes it right away. The tmux and shell command lines only
carry the file path. After the session has started, the store is the only
copy of the value on disk. A file written for a start that never ran (the
start failed or was refused) stays, still 0600 in a 0700 dir, until the
session starts again (older files are pruned 10 minutes after a newer one is
written), the session is deleted, or agent-deck's startup sweep removes files
of sessions that no longer exist.

Because the file is used once, a re-run of the same pane command outside
agent-deck (a tmux `respawn-pane`, a systemd `Restart=`) starts without the
secrets and says so in the pane. Start or restart the session from
agent-deck (`agent-deck session restart`, the TUI, the web UI) and it writes
a fresh file from the store.

If a secret is missing, the variable stays unset (also when a lower-priority
env map set the same variable) and the pane says which one and how to add it:

```
agent-deck: warning: OPENAI_API_KEY: secret "openai" not found in profile "default"; not set (add it: agent-deck -p default secret set openai)
```

`secret rm` and `secret set` take effect at the next start or restart.

## Remotes

Secrets do not sync. A session runs with the secrets of the machine it runs
on:

- On a remote agent-deck (`agent-deck remote add`), store the secret on that
  machine (`ssh box agent-deck secret set openai`), or copy one from here:
  `agent-deck secret push openai box`. The value goes over ssh's stdin; the
  remote command line only carries the name. If the push fails, the remote's
  error text is not shown (it could echo the value); agent-deck prints a short
  hint instead.
- An ssh session (`--ssh host`) or a Docker-sandboxed session runs its
  command somewhere a local file cannot reach. agent-deck does not apply
  `secret:` values there (they would have to go on a command line). It shows
  `secrets not applied (...)` in the pane and starts the session with those
  variables unset.

## What this protects, and what it cannot

Protected:

- Keys no longer sit in `config.toml`, conductor `meta.json`, dotfile repos,
  screenshots of your config or pasted bug reports.
- Values never appear in a command line (`ps`, `/proc/*/cmdline` of tmux and
  the pane's shell), tmux's `pane_start_command`, agent-deck's logs,
  `--json` output, the web API or error messages. Tests check each of these.
- Other users on the machine cannot read the store or the launch file (0600
  in 0700 dirs).

Not protected:

- Any program running as your user can read the store file, the launch file,
  and `/proc/<pid>/environ` of the session. The keychain helps only while it
  is locked.
- The agent itself sees its environment. Claude, Codex and the others can
  print an env var into the pane or a transcript if asked. Give a session only
  the keys it needs.
- root.

For a key an agent asks you for while it runs, see `agent-deck ask secret`
([docs/ask.md](../ask.md)).

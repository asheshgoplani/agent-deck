# Owner cards

Use `agent-deck card` to ask the owner to approve, choose or save a new secret on a paired Android phone. The existing [ask dialog](ask.md) has different delivery options. Cards have no terminal fallback. A decision is a signal to the requester. It cannot by itself enforce what a program does after receiving the answer.

## Set up one desk

1. Run the card service in its own unix account, separate from the account that runs tmux and the agents. [Separate account](#separate-account) has the exact commands. On a shared-uid desk the service still serves approve and pick-one cards but refuses secret cards (see [Shared-uid desks](#shared-uid-desks)). Keep the service's configuration, executable search path, vault, home and process environment inaccessible to agent accounts. Pair the app with your existing HTTPS web address and owner token. In **Cards**, copy the public key from the phone and set `AGENTDECK_CARD_OWNER_KEY` in the web service environment. Verify the key on the phone before trusting it. There is no enrollment API.
2. Provision each session with a distinct random capability. Generate it in the trusted launcher with `openssl rand -hex 32`. Put only its lowercase SHA-256 digest (hash the text without a trailing newline) under the actual session ID in `cards.toml` in the agent-deck configuration directory, normally `~/.config/agent-deck`. Give the corresponding agent only its own capability as `AGENTDECK_CARD_TOKEN`. Use a separate capability set for each web server and profile. Rotate by changing the file and restarting.
3. Restart the `agent-deck web --no-tui` service with its owner token, web mutations enabled, and the environment above. For Bitwarden, write an unlocked session to an owner-only file and name it in `bitwarden_session_file` (see [Bitwarden session](#bitwarden-session)). Never put `BW_SESSION` in the service environment: the service ignores it and warns. Select the same computer in **Cards**. Run the CLI on the desk. It uses loopback port 8420 by default. For a card service on another port, set `AGENTDECK_CARD_PORT` in the asking session.

The existing HTTPS endpoint must route GET and POST on `/api/cards`, preserve the Origin and Host, supply the backend owner bearer and pass the signature and body unchanged. Disable body capture, caching, disk buffering and redirects. A gateway with a fixed route list needs explicit support. Keep the loopback request route private: the server refuses `/api/card-requests` when the request carries proxy headers (`X-Forwarded-For`, `Forwarded`, `X-Real-IP`, `X-Forwarded-Host` or `X-Forwarded-Proto`), so a same-host reverse proxy such as Tailscale Serve or Caddy cannot relay agent requests. An unauthenticated web server, read-only mode or disabled mutations cannot serve cards. Without a phone key the feature is off.

## Templates

Replace the example digest before starting. The server validates the entire file at startup. Fields are required plain text substitutions in the title. No template expressions execute. Only listed sessions can use a template. The phone shows whether a card is a built-in kind ("Built-in card: approve") or a named template ("Template: approve-bitwarden-write") and which session asked. By default a session can also ask for every built-in card, so treat all message text as an agent request, never proof of authority. To narrow that, list the built-in kinds a session may use under `[builtin_kinds]`. A session that is not listed may use all of them. An empty list limits the session to the templates it is allowed.

Top-level keys go before the first table:

| Key | Default | Meaning |
| --- | --- | --- |
| `bitwarden_session_file` | none | Absolute path of an owner-only file with an unlocked Bitwarden session. Read at each save. Without it the Bitwarden sink fails closed. |
| `i_understand_agents_can_read_secrets_on_this_desk` | `false` | Allow secret cards on a shared-uid desk. Unsafe; see [Shared-uid desks](#shared-uid-desks). |

```toml
bitwarden_session_file = "/var/lib/agentdeck-cards/.config/agent-deck/bw-session"

[sessions]
example-session = "replace-with-the-64-character-hex-digest"

[[templates]]
id = "approve-bitwarden-write"
kind = "approve"
title = "Approve a Bitwarden write for {item}?"
fields = ["item"]
allowed_sessions = ["example-session"]

[[templates]]
id = "enter-bitwarden-secret"
kind = "secret"
title = "Enter a new secret for {item}"
fields = ["item"]
sink = "bitwarden"
allowed_sessions = ["example-session"]

[[templates]]
id = "region"
kind = "pick-one"
title = "Where should {project} run?"
fields = ["project"]
options = ["East", "West"]
allowed_sessions = ["example-session"]

# Optional: built-in kinds per session. Unlisted sessions may use all of them.
[builtin_kinds]
example-session = ["approve", "pick-one"]
```

## Ask from a session

```sh
agent-deck card ask --type approve --title "Continue?" --detail "Deploy the reviewed build" --timeout 10m --json
agent-deck card ask --type pick-one --title "Select a region" --option East --option West
agent-deck card ask --type secret --title "New login" --sink keychain
agent-deck card ask --type approve-bitwarden-write --field item=Example
agent-deck card open --type enter-bitwarden-secret --field item=Example
agent-deck card list
agent-deck card wait ID
agent-deck card cancel ID
```

All commands print JSON. `open` returns an ID with state `pending`. `ask` and `wait` block until `approved`, `denied`, `expired` or `cancelled` and exit with:

| Exit code | Meaning |
| --- | --- |
| 0 | approved |
| 2 | denied |
| 3 | expired or cancelled |
| 1 | error: the card was refused, the server could not be reached, or the secret save failed |

`open`, `list` and `cancel` exit 0 on success and 1 on error. Approvals may carry a public `reason`, choices a `choice` and successful saves a `secret_ref` such as `bitwarden:card-ID`. A failed save cancels the request with a fixed error. The save runs to the end even if the phone loses its connection, with its own 30 second limit, so a phone that gives up does not stop `bw` halfway. A lost connection can still leave the phone unsure of the result. Check the destination before retrying.

A plain approval never writes a secret. The separate secret card requires the owner to enter the value and tap Save for the destination shown. Bitwarden creates a new login item through `bw`. The user must unlock the CLI in advance and refresh an expired session by restarting the service. Linux uses `secret-tool` and macOS uses `security` with service `agent-deck.cards` and account `card-ID`. The Bitwarden item name and the keychain label are readable: `agent-deck card-ID: ` followed by the card title, cut to 100 characters. The `secret_ref` stays `sink:card-ID`. The helpers `bw`, `secret-tool` and `security` are looked up once when the service starts, and that absolute path is used for every save. Install them where agents cannot write. No master password is requested or stored. Register additional write-only sinks in the Go sink table and add a trusted phone display for each. Arbitrary executable paths are unsupported.

Cards live for one second to one hour, ten minutes by default. The phone polls while active. Background delivery depends on Android scheduling and notification settings. Open Cards for time-sensitive requests. Restarting the web process drops outstanding requests and results. Completed entries are removed on access one hour after the original deadline.

## Shared-uid desks

On a shared-uid desk the card service runs as the same unix user as tmux and the agents. This is how agent-deck runs by default. Any agent can then read the service's process environment, the environment of `bw` while it runs, the Bitwarden session file and the user's keychain. A card that asks the owner for a password would hand it back to the agent in two steps. So the service refuses secret cards there, at open and again just before the save:

```text
secret cards refused: this card service runs as the same unix user (uid 1000) as agent sessions (the process that asked for this card runs as this same user), so any agent could read the vault session or the keychain entry back. Run the card service in its own account: see docs/cards.md#separate-account
```

Approve and pick-one cards keep working. Templates of kind `secret` still load, so the same `cards.toml` works after you move the service to its own account. At startup the service prints `cards: shared-uid desk: secret cards are refused; approve and pick-one only` and the reason.

The service counts the desk as shared if any of these is true:

- it runs inside tmux, or was started from an agent session (`TMUX`, `TMUX_PANE`, `AGENTDECK_INSTANCE_ID` or `AGENTDECK_CARD_TOKEN` set);
- a tmux server of the same uid accepts connections (`$TMUX_TMPDIR` or `/tmp`, `tmux-UID/*`);
- the process that asked for the secret card runs as the service's uid. The service looks up the owner of the asking loopback connection in `/proc/net/tcp` and `/proc/net/tcp6`. It is a safety net, not proof. If the owner cannot be found, or the row has no owner (a client that closed its connection at once leaves an ownerless row), the card is refused. Only a row owned by a different uid passes. A same-host relay run by another user hides the real asker;
- on Linux, another process of the same uid is a tmux server or client, or has `AGENTDECK_CARD_TOKEN`, `AGENTDECK_INSTANCE_ID` or `TMUX_PANE` in `/proc/PID/environ`. The check uses the uid only, never the group;
- on Linux (a login to the service account, with processes such as `sshd` or `systemd --user` that cannot be inspected, also counts), another process of the same uid cannot be inspected (for example it runs with another group, or is not dumpable). It might be an agent, so the desk counts as shared;
- `/proc` shows no other process at all and the service is not in the host PID namespace (for example systemd `PrivatePIDs=`). The agents would be invisible, so the desk counts as shared. Do not give the unit a private PID namespace;
- the platform is not Linux, so other processes cannot be inspected. The check fails closed.

These checks are a safety net, not the boundary. They look at the desk when a secret card opens and again just before the save. An agent that starts later under the same uid can still read a keychain entry or session file saved earlier. The boundary is the [separate account](#separate-account).

`i_understand_agents_can_read_secrets_on_this_desk = true` at the top of `cards.toml` turns the refusal off. The key must be spelled exactly in lower case; any other spelling makes the service refuse to start. Every start then prints a `WARNING` line. Use it only with a throwaway vault or a keychain that holds nothing else, because every agent on the desk can read what you save.

## Bitwarden session

`bitwarden_session_file` names a file that holds the output of `bw unlock --raw`. The service reads it only when the owner taps Save. The file must be a regular file (a symlink is refused), owned by the service user, with no group or other permissions (`chmod 600`), and at most 4 KiB. A trailing newline is removed. The value goes to `bw` as `BW_SESSION` in the environment of that one child process. It is never read from the service's own environment: a value there stays readable in `/proc/PID/environ` for the life of the process even after it is removed. If the file is missing or wrong, the save fails closed and the card is cancelled. The service also checks the file at start and prints a `WARNING` if it is missing or unsafe, so you can fix it before anyone types a secret. When the session expires, unlock again and rewrite the file; no restart is needed. `bw` itself only accepts the session through its environment, so it is readable in `/proc/PID/environ` of `bw` by the same uid while `bw` runs. That is one more reason for the separate account.

## Separate account

Run these steps once on Linux as the owner. They create a system user `agentdeck-cards` that runs only the card service, on its own port, with its own home, vault login and session file. Agents keep running as your normal user and reach the service over loopback.

1. Create the account and a private home:

   ```sh
   sudo useradd --system --create-home --home-dir /var/lib/agentdeck-cards --shell /usr/sbin/nologin agentdeck-cards
   sudo chmod 0700 /var/lib/agentdeck-cards
   ```

2. Install the binary where only root can write. Install the Bitwarden CLI the same way, for example as `/usr/local/bin/bw` owned by root:

   ```sh
   sudo install -D -m 0755 -o root -g root ./agent-deck /usr/local/lib/agentdeck-cards/agent-deck
   ls -l /usr/local/bin/bw   # must be owned by root and not writable by your user
   ```

3. Create the configuration directory, an owner token for the web service and `cards.toml`. Put the digests of the session capabilities from [Set up one desk](#set-up-one-desk) in `[sessions]`:

   ```sh
   sudo -u agentdeck-cards -H sh -c 'umask 077; mkdir -p ~/.config/agent-deck; openssl rand -hex 32 > ~/.config/agent-deck/web-token'
   sudo -u agentdeck-cards -H sh -c 'umask 077; cat > ~/.config/agent-deck/cards.toml' <<'EOF'
   bitwarden_session_file = "/var/lib/agentdeck-cards/.config/agent-deck/bw-session"

   [sessions]
   example-session = "replace-with-the-64-character-hex-digest"
   EOF
   ```

4. Log in to Bitwarden as that user and write the session file. `bw unlock --raw` prints only the session key:

   ```sh
   sudo -u agentdeck-cards -H bw login
   sudo -u agentdeck-cards -H sh -c 'umask 077; bw unlock --raw > ~/.config/agent-deck/bw-session'
   sudo -u agentdeck-cards -H ls -l /var/lib/agentdeck-cards/.config/agent-deck/bw-session   # -rw------- agentdeck-cards
   ```

5. Create a system unit. Replace the key with the public key from **Cards** on the phone, and the host with the address the phone uses:

   ```sh
   sudo tee /etc/systemd/system/agentdeck-cards.service >/dev/null <<'EOF'
   [Unit]
   Description=Card service in its own account
   After=network-online.target

   [Service]
   User=agentdeck-cards
   Group=agentdeck-cards
   Environment=HOME=/var/lib/agentdeck-cards
   Environment=PATH=/usr/local/bin:/usr/bin:/bin
   Environment=AGENTDECK_CARD_OWNER_KEY=REPLACE-WITH-THE-PHONE-PUBLIC-KEY
   ExecStart=/usr/local/lib/agentdeck-cards/agent-deck web --no-tui --listen 127.0.0.1:8421 --token-file /var/lib/agentdeck-cards/.config/agent-deck/web-token --allowed-host REPLACE-WITH-PHONE-HOST:8443
   Restart=always
   UMask=0077
   NoNewPrivileges=yes
   PrivateTmp=yes
   ProtectSystem=strict
   ProtectHome=yes
   ReadWritePaths=/var/lib/agentdeck-cards

   [Install]
   WantedBy=multi-user.target
   EOF
   sudo systemctl daemon-reload
   sudo systemctl enable --now agentdeck-cards
   sudo journalctl -u agentdeck-cards -n 20   # expect "cards: on" and no "shared-uid desk" line
   ```

6. Let the phone reach the service, for example with `sudo tailscale serve --bg --https=8443 http://127.0.0.1:8421`. In the app add this address as a computer with the token from `sudo cat /var/lib/agentdeck-cards/.config/agent-deck/web-token`, and pick it in **Cards**.

7. In each agent session set `AGENTDECK_CARD_PORT=8421` and its own `AGENTDECK_CARD_TOKEN`. Then try `agent-deck card ask --type approve --title "Continue?"` from a session.

Keep the unit running: while it is stopped, a process of your normal user could listen on port 8421 and give agents fake results. It still cannot answer a card on the real service, which needs the phone's signature. On macOS the shared-uid check always fails closed, so secret cards need the opt-out key there; use it only if the service really runs in an account agents cannot reach.

## Threat model and security review

**Could this open a security hole?** Yes, if the service shares the agent's security context or an untrusted proxy can observe answers. An agent with control of the service account could replace the helper or read its environment. The service detects the common shared-uid setup and refuses secret cards there unless the owner opts out (see [Shared-uid desks](#shared-uid-desks)). Even then, on a shared-uid desk an agent can read another session's capability from its environment and open, list or cancel cards as that session, and it can replace the web process. It still cannot answer a card without the phone's key. Approve and pick-one cards on such a desk protect against mistakes, not against a hostile agent. A compromised phone, keyboard, accessibility service, TLS terminator, operating system or vault is outside the trust boundary. Run helpers from a trusted path, disable process dumps and request recording, and keep agent processes isolated. Trust only a desk you control. The local HTTP phone exception is for an isolated loopback development tunnel.

- The session capability determines identity. A caller cannot supply a different session ID. It can open, check, list and withdraw only its own requests. The server permits a burst of six opens and replenishes one every ten seconds per session. The store is bounded at 1,024 entries and the pending inbox at 1 MiB. Each session may hold at most 64 entries (its oldest finished result is dropped first) and 256 KiB of pending cards, so one session cannot block the others. Wrong capabilities share a budget of ten, refilled one per second; after that they get HTTP 429.
- The owner route requires an authenticated bearer. Cookie, query and assistant credentials alone cannot answer. The phone signs the exact JSON bytes with its Android Keystore P-256 key using SHA-256. A fresh random ID and nonce designate one immutable card. Under one lock the server checks expiry, decision shape and option membership and claims the card before any external write. Replays, concurrent answers and late cancellations cannot repeat that write. Restart invalidates all nonces. `GET /api/cards` lists every session's pending cards with their nonces to the owner bearer. That is intended: a nonce alone cannot answer a card without the phone's signature.
- Title and options are limited to 200 characters, detail to 4,096, reason to 256 and secret to 2,048 UTF-8 bytes. The macOS interactive command must fit 4,095 bytes after encoding. Controls and direction overrides are refused except tabs and line breaks in detail. Android renders plain text. The JSON API escapes HTML characters. The browser has no card renderer or answer control.
- The native masked dialog disables autofill, suggestions, screen capture and state saving. The app clears its owned secret buffers. Only a signed POST carries the value. The daemon passes it through stdin to a helper resolved at startup, discards diagnostics and constructs the reference from public metadata. The Bitwarden session comes from an owner-only file at save time, never from the service environment. No value enters the result, request store or session. Runtime, network and helper buffers can hold transient copies. Clearing application buffers cannot guarantee physical memory erasure.
- A malicious request can still mislead a human. Verify the desk, session, action and destination. Never enter a secret as a reason or put one in CLI arguments, fields or details. Deny unexpected requests.

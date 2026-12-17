# Owner cards

Use `agent-deck card` to ask the owner to approve, choose or save a new secret on a paired Android phone. The existing [ask dialog](ask.md) has different delivery options. Cards have no terminal fallback. A decision is a signal to the requester. It cannot by itself enforce what a program does after receiving the answer.

## Set up one desk

1. Use a trusted, isolated owner account for the web process. Keep its configuration, executable search path, vault, home, tmux server and process environment inaccessible to agent accounts. Pair the app with your existing HTTPS web address and owner token. In **Cards**, copy the public key from the phone and set `AGENTDECK_CARD_OWNER_KEY` in the web service environment. Verify the key on the phone before trusting it. There is no enrollment API.
2. Provision each session with a distinct random capability. Generate it in the trusted launcher with `openssl rand -hex 32`. Put only its lowercase SHA-256 digest (hash the text without a trailing newline) under the actual session ID in `cards.toml` in the agent-deck configuration directory, normally `~/.config/agent-deck`. Give the corresponding agent only its own capability as `AGENTDECK_CARD_TOKEN`. Use a separate capability set for each web server and profile. Rotate by changing the file and restarting.
3. Restart the existing `agent-deck web --no-tui` service with its owner token, web mutations enabled, and the environment above. For Bitwarden, supply an unlocked user's `BW_SESSION` only to that process. Select the same computer in **Cards**. Run the CLI on the desk. It uses loopback port 8420 by default. For an existing listener on another port, set `AGENTDECK_CARD_PORT` in the asking session.

The existing HTTPS endpoint must route GET and POST on `/api/cards`, preserve the Origin and Host, supply the backend owner bearer and pass the signature and body unchanged. Disable body capture, caching, disk buffering and redirects. A gateway with a fixed route list needs explicit support. Keep the loopback request route private. An unauthenticated web server, read-only mode or disabled mutations cannot serve cards. Without a phone key the feature is off.

## Templates

Replace the example digest before starting. The server validates the entire file at startup. Fields are required plain text substitutions in the title. No template expressions execute. Only listed sessions can use a template. A session can also ask for a built-in card, so treat all message text as an agent request, never proof of authority.

```toml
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

All commands print JSON. `open` returns an ID with state `pending`. `ask` and `wait` block until `approved`, `denied`, `expired` or `cancelled`. Check the state even on exit code zero. Approvals may carry a public `reason`, choices a `choice` and successful saves a `secret_ref` such as `bitwarden:card-ID`. A failed save cancels the request with a fixed error and makes the waiting CLI exit nonzero. A lost connection may leave the external effect uncertain. Check the destination before retrying.

A plain approval never writes a secret. The separate secret card requires the owner to enter the value and tap Save for the destination shown. Bitwarden creates a new login item through `bw`. The user must unlock the CLI in advance and refresh an expired session by restarting the service. Linux uses `secret-tool` and macOS uses `security` with service `agent-deck.cards`. The random item name identifies the entry. No master password is requested or stored. Register additional write-only sinks in the Go sink table and add a trusted phone display for each. Arbitrary executable paths are unsupported.

Cards live for one second to one hour, ten minutes by default. The phone polls while active. Background delivery depends on Android scheduling and notification settings. Open Cards for time-sensitive requests. Restarting the web process drops outstanding requests and results. Completed entries are removed on access one hour after the original deadline.

## Threat model and security review

**Could this open a security hole?** Yes, if the service shares the agent's security context or an untrusted proxy can observe answers. An agent with control of the service account could replace the helper or read its environment. A compromised phone, keyboard, accessibility service, TLS terminator, operating system or vault is outside the trust boundary. Run helpers from a trusted path, disable process dumps and request recording, and keep agent processes isolated. Trust only a desk you control. The local HTTP phone exception is for an isolated loopback development tunnel.

- The session capability determines identity. A caller cannot supply a different session ID. It can open, check, list and withdraw only its own requests. The server permits a burst of six opens and replenishes one every ten seconds per session. The store is bounded at 1,024 entries and the pending inbox at 1 MiB.
- The owner route requires an authenticated bearer. Cookie, query and assistant credentials alone cannot answer. The phone signs the exact JSON bytes with its Android Keystore P-256 key using SHA-256. A fresh random ID and nonce designate one immutable card. Under one lock the server checks expiry, decision shape and option membership and claims the card before any external write. Replays, concurrent answers and late cancellations cannot repeat that write. Restart invalidates all nonces.
- Title and options are limited to 200 characters, detail to 4,096, reason to 256 and secret to 2,048 UTF-8 bytes. The macOS interactive command must fit 4,095 bytes after encoding. Controls and direction overrides are refused except tabs and line breaks in detail. Android renders plain text. The JSON API escapes HTML characters. The browser has no card renderer or answer control.
- The native masked dialog disables autofill, suggestions, screen capture and state saving. The app clears its owned secret buffers. Only a signed POST carries the value. The daemon passes it through stdin, discards diagnostics and constructs the reference from public metadata. No value enters the result, request store or session. Runtime, network and helper buffers can hold transient copies. Clearing application buffers cannot guarantee physical memory erasure.
- A malicious request can still mislead a human. Verify the desk, session, action and destination. Never enter a secret as a reason or put one in CLI arguments, fields or details. Deny unexpected requests.

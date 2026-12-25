# Changelog

All notable changes to Agent Deck will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.16.48] - 2026-12-25

### Highlights

- **This release contains security fixes. Please update.**


### Fixes

- Oh My Pi: messages arrive again in windows of about 60 to 80 columns with a long folder path, and messages of more than one line are sent again. This was broken in 1.16.47 (#3794).
- Gemini: messages now reach the current Gemini CLI (0.74.1). Version 1.16.47 could not send to it (#3794).
- Kimi Code 2.11: fixed a case where messages from agent-deck stayed unsent in the input box. Long messages also arrive in a narrow window. If text is already waiting in the input box, agent-deck types nothing and asks you to send or clear it in the session first (#3794).
- Kimi Code: `--no-wait` types nothing while Kimi is working and says so; the default send waits (#3794).
- Hermes: a message you send to a session that is working now waits in the queue and is typed once the program is ready for input. `session send` reports it as queued (#3794).
- Hermes: long messages now arrive instead of staying in Hermes' input box while agent-deck reported them as sent (seen in 1.16.47 with messages of 500 to 900 characters) (#3794).
- Hermes: a short message sent right after Hermes starts is no longer left unsent in its input box. A message that stays in Hermes' input box is reported as typed but not submitted, not as sent (#3794).
- Copilot CLI and Antigravity: messages you send with agent-deck reach a session that is waiting for input again, as before 1.16.47 (#3794).
- OpenCode: messages you send with agent-deck reach a session that is waiting for input (#3794).
- Conductors: after a restart, the recovery message now goes in reliably, also on a slow machine (#3794).
- Claude: a message that ends in a backslash now arrives complete (#3794).
- `launch -m` and `session start -m` now warn when the first message may not have been taken by the agent (#3794).
- Closing one session or one of agent-deck's own tmux connections could, rarely, crash the tmux server and end every session on it. agent-deck now detaches its own tmux connections before it closes them, and the web server no longer closes and reopens one every few seconds for each attached session (#3788, thanks @koenzhao, fixes #3783) (#3794).
- `session attach` marks a waiting session as seen (#3755, thanks @kjellander-unity, fixes #3754) (#3794).
- The watcher writes IPv6 bind addresses correctly (#3662, thanks @junwen-lu) (#3794).
- The daemon resets its idle timer before it writes an event (#3763) (#3794).
- Trace scrubbing skips patterns that cannot match, and the stats allocation check is stricter (#3762) (#3794).
- Claude 2.1.355's `/model` switches are confirmed, and `/model` commands reach remote sessions (#3766) (#3794).
- The update check validates and escapes a release tag before using it (#3715, thanks @junwen-lu) (#3794).
- OpenClaw no longer waits forever on a pending response, and its client state is kept in sync (#3709, thanks @junwen-lu) (#3794).
- Starting and stopping the MCP pool's HTTP server at the same time no longer races (#3713, thanks @junwen-lu) (#3794).
- The plugin install copies only `skills/`, not the whole repository (#3757, thanks @MauriceDHanisch) (#3794).
- Antigravity sessions take the current conversation ID from the running agy (#3771, thanks @weswes0) (#3794).
- Long Codex developer instructions stay out of tmux commands (#3764, thanks @eugenest, fixes #3759) (#3794).
- `init_script` exec lines are kept when `exit_to_shell` strips the launcher (#3772, thanks @njagan04, fixes #3767) (#3794).
- Tests: flaky CI tests in tmux, stats, fork output and session are stable (#3761), and the CI regression gate counts race detector failures on the base too (#3727, fixes #3726) (#3794).

### Upgrade notes

- For each message it sends to an agent, agent-deck presses Enter at most once. If it cannot confirm that the agent took the message, it reports the message as not confirmed (in `--json` output, `delivery` of `session send` and `message_delivery` of `launch` are `unverified`). Look at the session before you send it again.
- Claude: if Claude is busy, a message can now wait in Claude's own queue until a person presses Enter in the session. If `session send` reports that Enter was pressed but the message is not confirmed, look at the session before you send it again.
- If you have switched off Hermes' status row, long messages to it are refused; switch it on or send shorter ones.
- Oh My Pi: a long message to an Oh My Pi session that is working is refused before anything is typed. Send it again when Oh My Pi is done.
- Hermes: if Hermes starts a turn of its own after agent-deck has typed your message but before it is sent, `session send` (also with `--no-wait`) waits up to 60 seconds for that turn to end before it sends the message.
- Hermes with a theme you wrote yourself, whose prompt sign is not one of Hermes' built-in ones: agent-deck no longer sends messages to such a session and says why. Use one of Hermes' built-in themes to send to it. 1.16.47 sent to it.
- Hermes: while a /bg task runs in Hermes, messages wait until it is done, for up to 30 minutes; after that they are reported as not sent.
- Hermes: scripts that send to a working session get "queued" instead of an immediate delivery. A heartbeat skips that round; wake lines, standing orders and the watchdog nudge are tried again later.
- Antigravity: a message that stayed in an Antigravity session's input box on 1.16.47 is still there after you update. Until you send or clear it, agent-deck doesn't deliver new messages to that session. It leaves the text alone, because it could be your own draft.

### Known issues

- Gemini: a message with a question mark is not sent. agent-deck reports it and leaves the text in the input box without the question mark. Clear the box, then leave question marks out, or type or paste the message into the session yourself.
- Hermes and Crush: a message that ends in a backslash is refused before anything is typed. Add another character after the backslash.
- Hermes: a long message to Hermes with a pasted prompt line in it can stay in the input box, also when it was queued; agent-deck then says it was not submitted.
- Crush: in a window of about 20 rows, a long message may be typed without being sent; agent-deck says so. Press Enter in the session to send it, or use a taller window.
- Cursor, DeepSeek Harness, and Codex when agent-deck types the first message (resuming a session, a command with extra options, or a wrapper): agent-deck does not check whether the first message of a session was taken. Look at the session after you start it.
- `session send` can exit 0 for a message that is not confirmed (seen with Codex and `--no-wait`, and with short messages to Hermes and Oh My Pi); look at `delivery` in the `--json` output, not only at the exit code.
- Claude: in a very small window a long message can stay in the input box; `session send` reports it as not sent.
- Crush: in a window of 60x20, long messages (seen from about 650 characters) can stay unsent; agent-deck says so. Make the window larger.
- Codex: a message queued while Codex's start questions are open is given up after about 15 seconds. Send it again after answering them.
- Crush: a message that starts with "/" is not sent; `session send` says why. Put a word in front, or type the command in the session yourself.
- `launch -m` into a folder the program hasn't trusted yet: the first message isn't sent. Send it again after answering the program's question.
- Programs added as custom tools (without a built-in entry): agent-deck can't tell whether they are ready for a message. Answer their start questions before you send to them.
- DeepSeek Harness: sessions with a custom profile or a passthrough command are not sent messages by agent-deck. No profile shipped with DeepSeek Harness has an input box in the terminal.
- Crush started with `--yolo` in a terminal without colours (for example with `NO_COLOR` set or `TERM=dumb`): agent-deck now refuses to send a message to it, without typing anything, because it cannot see whether the input box is ready for a message. Start Crush with colours or without `--yolo` to send to it.
- Claude Code: a healthy session may show `error` when its last answer mentions an outage or a model being unavailable, or, rarely, after a turn of less than a second. It clears with the next turn. Until then a plain `session send` waits and then reports the agent as not ready; sending with `--no-wait` works.
- Muse: a message sent to a Muse session may stay in its input box without being sent. If it does, open the session, check the text in the box, then press Enter there.
- Crush, Copilot CLI, OpenCode and Gemini: `session send --no-wait` to a session that is working sends nothing and says so. Without `--no-wait` the message waits its turn.
- **Codex** shows text from `identity_append_file` and per-session instruction files in the process list. Other users on a multi-user host can see it. Keep secrets out of those files. A fix is planned (#3687).
- **Recall** can return the first 200 bytes of a prompt without redaction in previews sent to your controller over your own SSH connection. If the prompt contained a secret, remote `recall list`, `recall search` or `recall show` may reveal it. A fix is planned (#3693).
- Detaching from an embedded session with Ctrl+Q can show "embedded session ended: signal: killed". The session keeps running; reattaching and typing work.
- `conductor teardown --remove` can also remove, and sometimes stop, a session of yours that has the conductor's title. This can't be undone; rename your session first.

## [1.16.47] - 2026-12-24

### Highlights

- **This release contains security fixes. Please update.**

### Fixes

- Sessions no longer pick up values that other sessions left in the shared tmux server; for conductors, see the upgrade notes (#3786).
- Project config files are written only inside the project (#3786).
- Sandboxed sessions handle their shared folder more safely (#3786).
- When Agent Deck sees that an agent isn't running, it no longer types a text message into its window; the chat or command says that the message failed. Start the agent and send it again (#3786).
- Conductor sessions no longer keep a shell open after the agent ends. Restart running conductors after updating (#3786).
- If you started an agent by hand in a leftover shell through a container or remote command that Agent Deck can't read, such as `docker compose exec`, messages to it are refused: restart the session (#3786).
- If you start an agent by hand at a shell prompt under a name Agent Deck doesn't know, such as a wrapper script, messages to it are refused. Start it by its own name, or add a `[tools.NAME]` entry with that command and `compatible_with` (#3786).

### Upgrade notes

- Restart running sessions to apply the first fix. A running agent keeps the environment it was started with.
- Stop and start each sandboxed session once after updating, so it picks up the new sandbox setup (a restart keeps a running container). `agent-deck doctor` lists the ones that still need it.
- Don't mount your whole home folder into a sandbox.
- On macOS with colima or Docker Desktop, agent-deck's data folder must be shared with the VM; a normal setup already is.
- Conductors now use their own chat channel settings where agent-deck can see them, and warn otherwise. A conductor without its own setting keeps a value it inherits from the shared tmux server in this version; a later version will stop this inheritance. If `agent-deck doctor` or `agent-deck conductor status` names a channel variable, put it in that conductor's own settings, restart the conductor and send it a test message.
- Launch settings from `config.toml`, env files and `restart --env` apply the same way in every launch shell and still win over anything inherited.
- Plain `shell` sessions are not changed.
- If you think a credential may have reached a session that should not have it, replace it with its provider.

### Also in this release

The 26 changes that reached `main` after v1.16.46 and ship with this version.

- A restart's SessionStart no longer clears the seen mark on reload (#3604, thanks @pedro-lb).
- Cache idle status polling across TUI and web (#3707, thanks @PHLIH, fixes #3657).
- Search keyboard shortcuts with / from either help view (#3702, thanks @ryan-saffer).
- Recognize timed Claude ASCII spinners without reparsing Markdown (#3738).
- Distinguish Claude Linux turn lines from agent roster rows (#3736, thanks @Andy-Zi, fixes #3735).
- Scrub Windows drive paths and enforce module boundary in frameFile (#3710, thanks @junwen-lu).
- Guard non-finite estimator floats and skip non-regular instruction files (#3724, thanks @junwen-lu).
- Preserve touch coordinates when forwarding wheel events to xterm (#3732, thanks @Andy-Zi, fixes #3731).
- Bump the actions-minor-patch group across 1 directory with 4 updates (#3692, thanks Dependabot).
- Synchronize concurrent log writes in MirrorIn and handle nil log (#3723, thanks @junwen-lu).
- Synchronize Ledger.Store and Ledger.Reader access to store identity (#3718, thanks @junwen-lu).
- Avoid writing drops on read-only Close and return early in Flush on failed bus (#3719, thanks @junwen-lu).
- Frame sections in Pending.binding and reject all whitespace in MarkRestarted (#3720, thanks @junwen-lu).
- Keep private SSH details out of issue reports (#3703, fixes #3695).
- Validate record id on Save and use unique temp files (#3716, thanks @junwen-lu).
- Render stored session notes as plain text (#3725, fixes #3704).
- Bump the go-minor-patch group across 1 directory with 4 updates (#3688, thanks Dependabot).
- Skip empty plugin installPath and strip only matching frontmatter quotes (#3714, thanks @junwen-lu).
- Gate pull requests on new high and critical CodeQL alerts (#3589).
- Measure the path cell tail by grapheme cluster (#3615).
- Recheck the pane at the paste and the Enter (#3619).
- Recognize the Codex input box drawn between two lines (#3778, thanks @m-deg, fixes #3784).
- Skip non-regular source files in ProcessWorktreeInclude (#3712, thanks @junwen-lu).
- Escape SQL LIKE wildcards in Store.Traces match filter (#3711, thanks @junwen-lu).
- Reject conflicting Docker sandbox mount destinations (#3706, fixes #3696).
- Validate provider SSH host keys before writing sandbox files (#3705, fixes #3697).

### Known issues

- **Codex** shows text from `identity_append_file` and per-session instruction files in the process list. Other users on a multi-user host can see it. Keep secrets out of those files. A fix is planned (#3687).
- **Recall** can return the first 200 bytes of a prompt without redaction in previews sent to your controller over your own SSH connection. If the prompt contained a secret, remote `recall list`, `recall search` or `recall show` may reveal it. A fix is planned (#3693).
- Detaching from an embedded session with Ctrl+Q can show "embedded session ended: signal: killed". The session keeps running; reattaching and typing work.
- `conductor teardown --remove` can also remove, and sometimes stop, a session of yours that has the conductor's title. This can't be undone; rename your session first.

## [1.16.46] - 2026-12-19

### Highlights

- Sort local and remote sessions by how long they've waited with `Alt+S`. Select a fork to see its origin.
- Reply from web Chat, including on a phone, and deny Codex requests from push notifications.
- Switch one terminal at a time, pause offline remotes and use less CPU for quiet sessions.

### Upgrade notes

- `session focus <target> --attach` now moves one terminal. Add `--all-clients` for the previous behavior.
- Run `agent-deck pi-hooks install` to keep Pi marked `running` during long tool calls (#3539, thanks @seanfreiburg).
- `session children` hides archived rows and includes `archived` in JSON. Use `--all` to include archived children, except with `--follow` (#3578, thanks @tarekrached).
- Session lookups report unknown `-p` or `AGENTDECK_PROFILE` values instead of creating empty profiles. Rerun `agent-deck conductor setup <name>` to stop prompts for writes to `state.json` and `task-log.md` (#3585, #3608, thanks @greenclaw).
- Use `agent-deck remote exec <name> ...` for remotes named `pause` or `resume`.
- Import existing Recall cards again to apply preview redaction. See Known issues for remote queries and Codex instructions.

### New features

- `Alt+S` cycles through manual order, longest waiting, newest started, name and status within groups. Pinned sessions stay first. The TUI saves the choice locally. Return to manual order for `K` and `J` (#3488, thanks @barjatiyasaurabh, @mglmnz and @djs959).
- New forks show `⑂`, the original title in the preview and `forked_from` in JSON. Selecting either session highlights its counterpart. The embedded sidebar dims when the terminal has focus (#3642, #3640, thanks @koenzhao).
- Click a session or window preview to attach. Closing the phone keyboard preserves terminal scroll position (#3555).
- `agent-deck switch <target> --viewer` moves the most recent terminal viewing the caller. `--viewer-of <source>` names the source. With no viewer it exits 4 (#3678, thanks Tarek @tarekrached).
- `remote pause <name>` and `remote resume <name>` work offline. Pausing skips automatic polling, updates and scheduled talkback on this controller. Explicit commands still work (#3576, thanks @tarekrached).
- Under `[web]`, enable `chat_send` and `mutations_enabled` to queue local Chat replies. Sending is off by default. Delivery checks avoid duplicate worker starts (#3385, #3559, thanks @ckjeter).
- Web push offers **Deny** and **Review** for Codex approvals. Claude requests and read-only servers get **Review** only (#3398).
- Desktop notifications support sounds, `skip_attached`, a `command` receiving JSON that can include the latest reply, and Linux `app_name` and `category` settings (#3630, thanks @mglmnz).
- `[launch]` accepts `identity_append_file` for up to 8 KiB of shared instructions, including on remote and sandbox launches. Use an absolute path or `~/` (#3557, thanks @dpalic).
- Antigravity supports account-specific `data_dir` for restart and fork (#3524, thanks @philippedev101). Devin conversations appear in the web timeline, `recall timeline` and `recall follow` (#3538, thanks @ckjeter).
- `launch --color` sets a hex or ANSI color before startup. `session show --json` includes it (#3582, #3577, thanks @tarekrached).
- `list --json` identifies the unique microphone target with `voice_target` (#3560). `doctor` warns about config entries for missing groups and conductors (#3601, thanks @greenclaw).

### Fixes

- Press `Enter` to resume a stopped remote session. On updated hosts, `Shift+T` replaces a saved conversation with a fresh one. OpenCode 2 stays busy during turns and shell jobs. Local OpenCode services listening on all interfaces work over local connections without HTTP proxies (#3383, #3400, #3633, thanks David @dtvillafana).
- The embedded sidebar indents sessions under remote groups, honors `hide_default_tool_badge` and explains fixed host order (#3598, #3599, #3600, thanks @koenzhao).
- Linux system themes follow the desktop portal. `group show --resolved` includes skills in text output (#3376, #3374, thanks @c2keesey).
- The TUI avoids a redundant startup reload and repeated tmux setup when you rename another session (#3558, #3567, thanks @jcw024).
- Update notices wait until restart is possible. SSH paste hints clear on detach, failed starts restore archive state and daemon restarts avoid duplicate Codex alerts (#3556, thanks @kickinrad).
- Claude `/exit` leaves a stopped session. Nested `claude -p` processes leave the parent's inbox alone (#3607, #3618, thanks @greenclaw).
- Long Codex prompts survive tmux and systemd launch. Failed launches free the session title for retry (#3377, #3581, thanks @c2keesey and @tarekrached).
- Single absolute wrapper paths containing `claude` in the filename get resume and fork options. Claude sends to Codex identify the sender so a reply can wake it with notifications enabled (#3575, #3580, thanks @tarekrached).
- Claude sends use the bottom input box even when a session name fills the border (#3659, #3660, thanks @andrewschreiber).
- Sends recognize wrapped text and report unconfirmed Codex delivery. Antigravity stays busy with a queued follow-up, and `open` shows the responding client and host when available (#3532).
- Separate Codex homes keep separate thread caches. Older Claude sessions opened from search resume, queues skip archived sessions, renamed hook binaries work and invisible replies no longer wake parents (#3530, #3531).
- Phone Chat stays above the browser toolbar (#3636, thanks @ostkrok).
- Web file links open matching PDFs, PNG, JPEG, GIF, WebP and plain text (`.txt`, `.md`, `.log`) in the tab and download other files. Text detection handles partial UTF-8 (#3650, #3671, thanks @bautrey).
- Markdown handles empty list items and matching code fences. Recall ignores directory exclusions above the search root. Costs prefer exact dated prices (#3664, #3663, #3646, #3676).
- Go dependencies include an emoji width update that agrees with the TUI (#3612, thanks @maxfi).
- Docker mount names stay unique. Tool detection handles attached option values under `env` and `nice`. The web server accepts IPv6 hosts ending in `::`, and issue reports read tab-separated SSH settings (#3675, #3661, #3666, #3667).
- Conductors read forwarded Discord messages and reject empty order names. Release checks find earlier test attempts (#3544, #3670).
- Update retries handle unexpected reset times, logs include ignored theme colors, and microphone badges match remote names regardless of case. Consecutive Linux process scans release their slots in time (#3534, #3550).

Thanks to Steven (@751836594) for 14 merged PRs.

### Performance

- The notification daemon shares tmux lookups and skips repeated scans of quiet panes and unchanged transcripts (#3561).
- macOS reuses process start times. Idle TUIs, the notification daemon and short commands launch fewer tmux clients. Web polling continues (#3679, #3680, thanks @tarekrached for the reports and measurements).
- Remote Chat reserves less memory when merging large histories (#3588).

### Security

- Recall limits database, queue and lock files to their owner. Card export and import redact recognized secrets, including fragments at the preview limit. Local text is unchanged (#3563, #3564, #3684).
- Shared pages block automatic redirects and hidden resource loads in CSS, SVG and MathML. Ambiguous markup can display as source (#3669, #3672, #3673, #3682, #3681).
- Web push rechecks stored subscriptions and blocks more private addresses. Add custom NAT64 prefixes to `push_deny_prefixes` under `[web]`. Remote timelines validate cursors and IDs before SSH calls (#3665, #3668, #3590).
- Links reject control and direction-changing characters. The TUI filters terminal controls and handles multibyte text correctly. Session and tmux log entries stay on one line (#3533, #3655, #3644, #3591).
- File writes check destinations after resolving directory links. Remote providers reject empty or multiline SSH host keys (#3645, #3648, #3674).
- CI updates CodeQL and stops saving checkout credentials in Git configuration (#3611, #3614).

### Docs and site

- The remote guide explains shared group ordering with `Shift+Up` and `Shift+Down` and alphabetical host order (#3597, thanks @koenzhao).
- Guides explain who can see Codex instructions and why Recall keeps cards for missing transcripts. Design notes cover observability, shared storage and evaluations (#3685, #3565, #3546).
- CI handles package mirror outages, tracks intermittent failures and tests inbox delivery. Telemetry and fork tests are more reliable (#3548, #3545, #3553, #3551, #3689, #3690, thanks @asheshgoplani).
- Dependabot updated Vite and the Node setup action. Lighthouse and workflow checks also received updates (#3637, #3536, #3554, #3549).

### Known issues

- **Codex** shows text from `identity_append_file` and per-session instruction files in the process list. Other users on a multi-user host can see it. Keep secrets out of those files. A fix is planned (#3687).
- **Recall** can return the first 200 bytes of a prompt without redaction in previews sent to your controller over your own SSH connection. If the prompt contained a secret, remote `recall list`, `recall search` or `recall show` may reveal it. A fix is coming in the next release (#3693).

<!-- QA-DISCLOSED -->

## [1.16.45] - 2026-12-11

### Highlights

- `agent-deck web` on loopback now needs an owner token by default. It makes one, keeps it and prints the `/?token=` link to open; `--no-auth` keeps the old open server, with a warning (see Upgrade notes) (#3459, #3460).
- Security hardening: control bytes are escaped when agent-deck sends keys through tmux control mode, and in the web UI a pane can write your browser clipboard only right after you type or click in that terminal (#3522, #3454).
- Go 1.26.12 and `golang.org/x/net` v0.64.0 fix GO-2026-7037, GO-2026-7039, GO-2026-7049, GO-2026-7051 and GO-2026-7052. CI actions are pinned to commit SHAs and releases are cut only from main (#3527, #3366, #3379).
- Chat for remote sessions: `alt+c` on a remote row opens a Chat view that keeps your draft and unsent messages locally and sends them when the link is back, without sending a message twice (#3499, #3504, #3508, #3512, #3519).
- Devin CLI is a built-in tool: `launch -c devin`, the pickers, status detection and resume of the same conversation after a restart (#3346, thanks @ckjeter).
- A new, shorter README (#3349).
- `agent-deck list --json` and `status --json` are faster on large fleets: about half the time at 500 mostly idle sessions (#3502, #3503, #3506, #3510, #3513, #3516).

### Upgrade notes

- `agent-deck web` and `agent-deck web --no-tui` on a loopback address with no `--token` or `--token-file` now create an owner token, keep it in a 0600 `web-default-token` file in the agent-deck data dir (reused on restart) and print `http://127.0.0.1:8420/?token=...`. Open that link once; the browser stays signed in. Scripts, bookmarks and voice or app clients that call the loopback web server without a token now get 401 and need that token. A client that changes something (POST, PUT, PATCH, DELETE) must also send a matching `Origin` or `Referer` header. Assistant tokens made on the `/connect` page while the server had no owner token are refused; make them again. `--no-auth` keeps the old behaviour and warns on every start; it cannot be combined with `--token`, `--token-file` or a non-loopback `--listen` (#3459, #3460).
- Web terminal clipboard: by default a pane's OSC 52 write reaches the browser clipboard only within 2 seconds of a key press or click in that terminal. Set `[web] osc52_clipboard = "on"` for the old behaviour or `"off"` to block it (#3454).
- The `status_history` table added in v1.16.44 is rebuilt once, with every row kept, the first time v1.16.45 opens `state.db`. v1.16.43 and v1.16.44 can still share the file (#3464).
- `state.db` is created with mode 0600, and an existing 0644 one becomes 0600 the next time agent-deck writes to it (#3465).
- A remote named `clear-chat-cache` must now be reached with `agent-deck remote exec clear-chat-cache ...`, like the other management verbs (#3519).
- Feedback from `ctrl+e` and `agent-deck feedback` now opens its own discussion thread instead of a comment on the shared Feedback Hub, so other people who left feedback are no longer notified of yours (#3493).

### New features

- Remote Chat, in five parts: `session send --queue --idempotency-key KEY` makes a queued send safe to retry, and `--message-sha256` refuses a message that was cut in transit (#3499, #3508); a local store per chat for the draft, the outbox and seen messages (#3504); a sync engine that sends, follows replies and marks each message pending, sent or uncertain (#3508); the TUI Chat view on `alt+c`, rebindable as `[hotkeys] remote_chat` (#3512); and `agent-deck remote clear-chat-cache <name> [session-id]` with `[remote] chat_cache_rows` and `chat_retain_days`, described in `docs/guide/remote-and-web.md` (#3519).
- Devin CLI built in: tool pickers, setup wizard, web and remote session creation, status read from Devin's screen, and the conversation id read from Devin's own session store so a restart resumes it (#3346, thanks @ckjeter).
- `agent-deck discover [--json]` lists, without changing anything, tmux sessions no profile tracks and Claude, Codex, Gemini, Hermes, OpenCode and Pi conversations you could import (#3505).
- `/` search can find remote sessions: set `[ui] search_remote_sessions = true`. Remote results end in `@<remote>`, are ranked with local ones by match, update while the search is open and keep the selected row (#3501, #3507, #3511, #3515, thanks @ckjeter).
- Theme: `[theme_colors.<theme>]` overrides single palette colors, and now reaches the colors that stayed fixed before (new-session inputs, pager bars, Plugin Manager, remote badges, brand dots). Open dialogs pick up a live theme switch (#3333, #3478, #3480, thanks @alexideo and @ckjeter).
- Web phone list: search, status filters, remote sessions and a New session button (#3334, thanks @ckjeter).
- Web Chat tab: answer a Codex approval prompt with a button instead of switching to Terminal (#3386, thanks @ckjeter).
- Opening a session in the web UI acknowledges it, as attaching in the TUI does, so a finished session no longer stays yellow when you only use the web UI (#3473, thanks @marttasch for the idea).
- Codex sessions that finished their turn get the `idle-at-empty-prompt` substate, read from the rollout's `task_complete`, so they can be closed like Claude sessions (#3521, thanks @tarekrached for the design).
- `agent-deck stats` reads Kimi Code CLI token usage, and scans Gemini, Pi and OpenCode sessions for PR, issue and review links and error kinds (#3509, #3523).

### Fixes

- Follow-ups from the release check: opening a waiting session acknowledges it again even while `state.db` still says running; a data race when `session output` looks up sibling sessions is fixed; the `/` search and Edit Paths fields keep fitting after a resize; open `/` search results for remote sessions follow a move or a rename that was reverted; the `[Esc] Cancel` hint stays right-aligned in the Gemini model picker and Settings on wide terminals; text areas no longer show a black active line in the light theme; README, observability guide and web sign-in text match this release (#3540).
- `session output <child>` no longer returns another session's reply when the child has not written assistant text yet and shares its folder (#3525, thanks @tarekrached for the report).
- `session focus --remote <name> <id> --attach` (and local `session focus --attach`) no longer fails with `exit status 1`: the TUI client is detached with the right tmux flag (#3528, thanks @vandiumventures for the report).
- Codex sessions stuck on a startup dialog (hooks review, folder trust, update, sign-in) show as `interactive-menu` instead of plain `waiting` (#3469, thanks @tarekrached for the report).
- Web terminal: plain-text `https://` and `file://` URLs are clickable, not only OSC 8 links, and follow `[web] file_link_roots` (#3476, thanks @bautrey).
- A notify-daemon wake is never typed into a Claude conductor that shows a permission dialog (#3487).
- After a send, the next status poll captures the pane, so a busy session no longer keeps showing `waiting` or `idle` for a second (#3458, thanks @3rwww1).
- A dead tmux control pipe is reconnected instead of only being logged as reconnected (#3477, thanks @bautrey for the report).
- The reviver no longer revives healthy sessions that do not need a control pipe over and over, and no longer drops a real error or trusts an old tmux listing (#3456, #3486, thanks @3rwww1).
- The status sweep keeps running when tmux is slow to answer on a busy host (#3423, thanks @3rwww1).
- Control-mode errors log tmux's own message instead of a number (#3422, thanks @3rwww1).
- `session remove`, `stop` and `restart` no longer hang on a host with processes stuck in the kernel: the `/proc` and `ps` probes have a deadline, and an unanswered probe never sends a signal (#3351, #3500, thanks @barjatiyasaurabh).
- Remote sessions: a slow delete, close or restart is no longer reported as failed while the remote is still doing it; deleting through the CLI records the session in the recently-deleted list, so it can be created again from the new-session dialog; removing a remote session from the registry shows a notice, not an error (#3409, #3410, #3411, thanks @barjatiyasaurabh).
- Restarting a Claude session in a folder whose name contains `..` (for example `release..backup`) resumes the conversation instead of starting a blank one (#3401, thanks @jaideeppyne).
- TUI: Shift hotkeys keep working after you detach while a reload is running (#3396).
- TUI: pop-up dialogs grow with the terminal width, so group paths no longer wrap mid-word (#3494, thanks @schperplata for the report).
- TUI: Ctrl+Left/Right, Alt+Backspace and the other word keys work the same in every text field, and the Settings config directory field has a cursor (#3495, thanks @schperplata for the report).
- TUI: in insert mode, a multi-line paste into a local session types every line, not only the first (#3522).
- Web UI: the latest-prompt preview updates within a second instead of up to 16 seconds later (#3468).
- `stats`, `stats --fleet` and `/api/stats` show the live status, as `status` does; the fleet UNSAFE table fills its change column (#3466).
- `stats security` no longer raises alarms for agent-deck's own files and shows the real key fingerprint instead of `SHA256:[redacted]` (#3465).
- Costs: no `$0.00` for a model with no price, account slots are named as in `stats`, and long project paths stay distinct (#3467).
- The group name in a remote queued-session notice is cleaned of control characters like every other remote field (#3517).

### Performance

- `list --json` and `status --json`: per-session checks run on a worker pool, pane captures of large fleets overlap, panes tmux reports as unchanged are not captured again, each socket's inventory comes from one tmux client, the session and pane caches warm together, and each row's tool data is decoded once. At 500 mostly idle sessions both take about half the time (#3502, #3503, #3506, #3510, #3513, #3516).
- A headless `agent-deck web` lists tmux once per refresh instead of once per poller (#3479, thanks @bautrey for the report and @3rwww1).
- Each status change writes about as much to the database WAL as in v1.16.43 again, down from 2.3 times that in v1.16.44 (#3464).
- Repeated per-session status lines in `debug.log` are counted and written as one summary line, so the log keeps more history before it rotates (#3424, thanks @3rwww1).

### Security

- `agent-deck web` requires an owner token on loopback by default; `--no-auth` opts out; see Upgrade notes (#3459, #3460).
- Control bytes (line breaks, ESC and others) are escaped when keys are sent through a tmux control-mode client, so text cannot end the command early (#3522).
- In the web UI a pane can write the browser clipboard only right after you touch that terminal, set by `[web] osc52_clipboard` (#3454).
- Go 1.26.12 and `golang.org/x/net` v0.64.0 for GO-2026-7037, GO-2026-7039, GO-2026-7049, GO-2026-7051 and GO-2026-7052 (#3527).
- CI: workflow actions are pinned to commit SHAs with read-only token permissions, the pin check covers every action file, and the release workflow runs only for commits on main (#3366, #3379).
- Dependencies: bubbles 1.0.1, bubbletea 1.3.11, lipgloss 1.1.1, x/vt 0.1.2, x/sys 0.51.0, modernc.org/sqlite 1.64.0 (#3537).

### Docs and site

- New README: what agent-deck is, why not plain tmux, install and first steps, with new screenshots (#3349).
- The security guide describes the default web token and `--no-auth` (#3460).
- The agent-deck skill has an observability reference for `stats` questions (#3498).
- Remote Chat is documented in `docs/guide/remote-and-web.md` and the config, CLI and TUI references (#3519).

### Known issues

- The web phone list can show "No sessions yet." above remote sessions when there are no local ones (#3334).
- Word delete keys (Ctrl+W, Alt+Backspace) still delete to the last space in a few fields: the group dialog path, the fork dialog, the setup wizard and the worktree finish dialog. The Settings panel stays 64 columns wide (#3495, #3494).
- `[theme_colors]` does not reach the `/` and global search boxes, and after a live theme switch an open remote Chat view keeps the old colors on messages until it next updates (#3478, #3512).
- Fork, rename, move and group actions on a slow remote can still report a failure on a timeout while the remote finishes the action; delete, close and restart are fixed (#3409).
- A Claude session whose home or config folder name contains `..` no longer follows a conversation that continued in another folder (#3401).

## [1.16.44] - 2026-12-06

### Highlights

- See every session in one place: `agent-deck stats` shows what each session is doing, how long it has been in its state, what it cost today and this week, and how close each account is to its limits. Read-only, local data only, never prompt text (see New features).
- One view across all your machines: `agent-deck stats collect` writes a small scrubbed snapshot on each box, and `agent-deck stats --fleet` merges the snapshots you copy over into one table, with risky security signals on top (see New features).
- Costs are recorded again: tokens from every Claude account's transcripts are counted, and `costs projects` and `costs accounts` show where they went (see Fixes).
- Machines update themselves even when GitHub's limit for anonymous checks is used up: a refused check is retried after the limit resets instead of an hour later (see Fixes).
- The web server starts far fewer tmux processes on a large quiet fleet (about 1 per second at 57 sessions, was 7 to 13) (thanks @bautrey for the report) (see Performance).

### Upgrade notes

- The state database gets a new `status_history` table the first time v1.16.44 opens it; nothing else changes and v1.16.43 still reads the file. History older than 30 days is pruned when agent-deck starts. Set `[observability] status_history_days` (a negative value keeps everything).
- The TUI and `agent-deck web` now sync costs every 30 minutes. Set `[costs] sync_interval_minutes = 0` to turn this off.
- `agent-deck stats security` and `agent-deck stats collect` read host security metadata (logins, failed ssh logins per hour, authorized key fingerprints, listening ports, file modes of secret files). They never store addresses, file contents or key material. Nothing runs them unless you do, or set up a timer for `stats collect`.

### New features

- `agent-deck stats`: one read-only view of every session: status and time in it, what it works on (title, description, substate, branch; never prompt text), tokens and estimated cost today and over 7 days, plan limit % per account. Views: `sessions`, `costs`, `status`, `security`, `harnesses`, `errors`; filters `--tool`, `--group`, `--account`, `--status`, `--all`, `--since`; `--json` and `--markdown` (#3449, #3452).
- Status history: every status change is recorded, so `stats status` shows the time each session spent in each state today (#3450).
- PR, issue and review links and error kinds (API error, rate limit, auth, tool error) per session, read from Claude, Codex and Pi transcripts without storing any transcript text (#3446).
- Security signals: `stats security` probes the host and lists what is new since the first run; a new high-severity signal shows as UNSAFE at the top of `stats` (#3448, #3452).
- Capture coverage: `stats harnesses` shows what each agent can report, and unknown values print n/a instead of 0 (#3447).
- Fleet view: `stats collect [--print]` writes `<profile>/obs/snapshot.json` (0600, scrubbed); `stats --fleet [--from DIR]` merges the snapshots of every box, flags boxes older than 30 minutes and sums tokens and cost. agent-deck never uses ssh or the network for this; you copy the files (#3453). Guide: `docs/reference/obs-fleet.md`.
- `GET /api/stats` on the web server returns the same scrubbed record as `stats --json`, with the same sign-in as the costs API (#3452).
- Retention for the new data, with `[observability]` keys `status_history_days`, `security_days`, `links_days`, `trace_days` and `security_alert_hours` (#3452).

### Fixes

- Costs: `costs sync` reads every Claude config folder (account slots too), workflow agent transcripts and Stop-hook files written while no TUI ran, so `costs summary` no longer shows $0. New `costs projects` and `costs accounts`. Current models are priced; `costs projects`, `costs accounts` and `stats` mark tokens of an unpriced model as unpriced (#3438).
- Updates: a check refused by GitHub's rate limit is retried briefly in place, and a missed release nudge is retried after the limit resets, so a machine updates within minutes instead of up to an hour later. The release list is revalidated instead of downloaded again. The GitHub token is only sent to api.github.com, and a token saved with `agent-deck secret set GITHUB_TOKEN` is used by background services (#3444).
- TUI: storage changes that only update a status are applied in place instead of reloading every session, and overlapping reloads are merged, so the list no longer misses a change (#3425).
- OpenCode: `mcp attached` lists OpenCode's servers, `mcp attach --global` keeps servers already attached, and the MCP manager (`m`) reads and writes OpenCode's own config files instead of Claude's (#3461, thanks @ryan-saffer for the report).
- Custom tools from `[tools.*]` start with `AGENTDECK_INSTANCE_ID`, `AGENTDECK_TITLE`, `AGENTDECK_TOOL` and `AGENTDECK_PROFILE` in their environment, also after a restart (#3455, thanks @JonathanTorresHerrera for the report).
- The latest-prompt preview of a hook-driven Claude session (and Gemini's) stays current instead of showing an old prompt (#3445, thanks @ckjeter for the report).
- macOS: the TUI no longer fills with "MallocStackLogging: can't turn off malloc stack logging" lines (#3443, thanks @nullifyr for the report).
- TUI: in the group dialog, path suggestions open below the Default Path row instead of covering it (#3442, thanks @AleBles for the report and the approach).
- MCP pool: a process exit is logged before the server counts as stopped, which removes a data race (#3439).

### Performance

- `agent-deck web` reads tmux with one batched call per tick and backs off rechecks of quiet sessions, while status changes still show on the next tick: about 1 tmux launch per second at 57 quiet sessions, down from 7 to 13 (#3421, thanks @bautrey for the report).

### Docs and site

- The README, install guide, FAQ and agent-deck.com tell Windows users to run the installer inside WSL, not in PowerShell or Command Prompt (#3441, thanks @yashvatsdev for the report).
- New observability guide and references: `docs/guide/observability.md`, `docs/reference/stats.md`, `docs/reference/obs-fleet.md` (#3449, #3452, #3453).

### Known issues

- `agent-deck stats` shows the status stored in the database. When only `agent-deck web --no-tui` runs, that can lag behind the live status in the web UI (for example "starting" instead of "waiting").
- `stats security` can flag agent-deck's own state files, created with mode 0644, as a new risky file mode, and it shows authorized key fingerprints as `SHA256:[redacted]`.
- `costs summary` still shows $0.00 for a model that has no price yet; `costs projects` and `costs accounts` mark it as unpriced.
- `stats costs` cuts long project paths in the text view; `--json` has the full path.

## [1.16.43] - 2026-12-06

### Highlights

- Give your sessions API keys safely: `agent-deck secret set NAME` stores a key in the system keychain (or a private file on headless servers), and an env value of `secret:NAME` passes it only to the session's process, never on a command line or in config (see New features).
- See which version you run and what changed: the TUI header, the web UI and the API show the version, an update mark, and a What's new view (see New features).
- Web sign-in is harder to attack: weak owner tokens are refused on network binds, and repeated wrong tokens are slowed down without locking you out behind Tailscale Serve or Funnel (see Security and Upgrade notes).
- `[updates] check_enabled = false` now really turns off every automatic update path (see Fixes).
- notify-daemon no longer writes to disk all day when nothing changes (thanks @nullifyr for the report) (see Fixes).

### Upgrade notes

- `agent-deck web` on a non-loopback address (for example `--listen 0.0.0.0`) no longer starts with an owner token shorter than 32 characters or with fewer than 8 distinct characters. The error shows the fix: `--token-file` with a token from `openssl rand -hex 32`. On a loopback bind a weak token only gives a warning.
- Assistant tokens made by v1.16.42 or earlier keep working. They show a "Re-issue this token" notice on `/connect`, in `agent-deck connect list` and in the TUI footer; re-issue them when convenient, because a later release will stop accepting them. Tokens that were minted through the open web API while the server had no owner token stop working once an owner token is set.
- Behind a plain TCP forwarder that adds no `X-Forwarded-For` header (for example `ssh -L` or `socat`), every client counts as this machine. 20 wrong tokens in a minute from any of them then lock this machine's web sign-in for 1 to 15 minutes, the right token included. Tailscale Serve, Funnel and normal HTTP proxies add the header and are not affected (#3344).
- Web push now only sends to `https` endpoints on public hosts. Saved subscriptions to other endpoints are dropped.
- If you set `[updates] check_enabled = false`, the daily timer, the notify daemon, a controller's nudge and the remote sweep now all respect it. `agent-deck update` still works by hand. If you turned updates off under a custom config folder (`XDG_CONFIG_HOME`), run `agent-deck conductor setup` once and restart the notify daemon so it picks up the new environment.
- config.toml keys that have no effect (for example the deprecated `mcp_pool` keys) now log one `config_key_ignored` warning each. They still load and are kept on save (#3427).

### New features

- Secrets: `agent-deck secret set|list|rm|push NAME`. `set` reads the value from a hidden prompt or stdin, never from the command line; there is no command that prints a value. An env value of exactly `secret:NAME` in a custom tool's `[tools.X].env`, group or conductor env, conductor `meta.json` or `session restart --env` is resolved when the session starts. ssh and sandboxed sessions drop secret entries with a pane warning instead of sending them over (#3360). Guide: `docs/guide/secrets.md`.
- Version and What's new: the TUI header shows the version and `update X.Y.Z` when a newer release is known; the web UI shows the version under the brand, in the footer and in Settings, with a What's new view; remote cards in Fleet show each remote's version (#3328).
- `agent-deck session wait` and new `session show` fields (`wait`, `done`) read a session's result from the ledger instead of the pane (#3356, thanks @tarekrached for the proposal).
- `list --all --json` rows carry the same fields and live status as `list --json` (status, substate, archived, last activity, profile) (#3435).
- Web: the footer shows each Claude account's usage window when account slots are configured (#3392).
- Web: Fleet group cards with more than six sessions show "+N more", and every session can be opened from the card (#3341).
- auto-update.log records the installed binary's path and the time of every self-update (#3345).

### Fixes

- Updates: `[updates] check_enabled = false` now turns off every automatic update check and install: the TUI, `web --no-tui`, the notify daemon, the daily timer, a controller's nudge, the timer heal and the remote sweep. A config.toml that cannot be read keeps them off too. The daily timer and the notify daemon, conductor and standing-orders units now carry a custom `XDG_CONFIG_HOME`, so they read the same config.toml as the run that set them up (#3382).
- notify-daemon: no more no-op SQLite writes (about 8.6 GB a day of disk writes on a busy machine) (#3417, reported by @nullifyr).
- Antigravity: the hook status is now used by every status reader, so Antigravity sessions no longer always show idle (#3418, reported by @greenclaw).
- Fork: a forked session starts with the same env as a normal launch (env files, inline env), so token-only setups fork signed in (#3370, reported by @tsblack).
- Env: a missing optional env file no longer skips the later env layers; the pane names the missing file (#3375).
- Done lines: a coordinator that quotes its worker's done line no longer counts as done itself; only a done line on the session's own line counts (#3355, reported by @tarekrached).
- Inbox: with `send_transport = "auto"`, a wake to a Claude parent goes over the socket instead of being typed into its input box (#3390, reported by @tarekrached). Silent Claude idle settles no longer cause blank urgent parent wakes (#3399, @c2keesey). `notify-daemon --once` waits for a typed wake before it exits (#3336).
- Theme: running sessions pick up a removed or changed `theme` the next time you attach, with no restart, and a user `status-style` / `status-right` is no longer overwritten (#3348).
- Remote: an offline remote is marked offline at once; opening one of its sessions answers immediately instead of hanging and printing ssh errors (#3368). Synced remote rows keep the same order as the plain listing (#3339).
- TUI: jump mode stays open across a background refresh that changes no rows (#3373, @c2keesey), and an automatic restart into a new build waits for an open ask dialog (#3372, @c2keesey).
- Workers: a start that waited on the spawn lock while its worker was archived is refused instead of running an archived worker (#3335).
- Send: a send into a custom Codex-compatible tool with a draft in its input box waits, and is refused if the draft stays (#3342); Codex approval options are read only from the real menu (#3387).
- Conductor bridge: output with a non-UTF-8 byte no longer crashes the bridge (#3397).
- Resume: a worktree transcript that fails to read further down gives the "could not read" notice instead of a resume from a damaged file (#3343).

### Security

- Web auth, part 1: owner token strength on non-loopback binds, provenance for assistant tokens, a re-issue notice for older tokens, and stricter push endpoints (https, public hosts, no credentials, 16 KiB bodies) (#3337).
- Web auth, part 2: a failed-auth throttle. A device that sends 20 wrong tokens in a minute waits 1 to 15 minutes. During an attack, this machine and devices that signed in within the last 30 days keep working, also behind Tailscale Serve or Funnel (#3344). Details: `docs/guide/remote-and-web.md`.
- Web pages carry a script Content Security Policy, and the service worker cache follows the build, so new web code arrives after an update without a manual cache bump (#3361).
- Agent config files and their backups are written 0600 (#3347).
- Credentials in MCP and push URLs are redacted in logs, and push send errors are logged as fixed text only (#3365, #3378).
- The session prompt is kept out of spawn diagnostics (#3381).
- Command lines end options before user text for agents, ssh, mosh and git; `add --ssh` and `remote add` refuse a destination that starts with `-` (#3364).
- tmux: agent-deck re-checks a process's identity before SIGKILL, so a process that took over a dying agent's pid is not killed (#3367).
- `.worktreeinclude` copies stay inside the new worktree; a symlink at an included path is skipped with a warning (#3363).
- New guide for securing your setup: `docs/guide/security.md` (#3362, #3380, #3436).

### Performance

- config.toml is checked once per bulk pass instead of once per session, and each session's tool data is encoded once per row: faster `list`, `status` and web menu loads (#3394, #3395).
- The voice desk builds its tables once, so every command starts a little faster (#3393).

### Docs and site

- agent-deck.com is built from the repo, with a full CLI reference, a config key index and the changelog, and a new home page that shows the current release (#3350, #3429). Reference docs regenerated (#3428, #3432, #3437).
- One contributor checklist and a pre-PR kit (`pr-ready`) for contributors' agents (#3354, #3357, #3353).

### Tests and CI

- CI security fixes for the PR pipeline and fork-run approval (#3352, #3358, #3428, #3369).
- Regression tests for fixed bugs, three flaky tests made deterministic, and the nightly comms matrix green (#3433, #3434, #3391, #3371). `make verify-docker` test user fix (#3388, @3rwww1).
- The release workflow can finish a half-done release on re-run (#3340).
- Unused Go code, web CSS and scripts removed (#3426, #3430, #3431). Go dependency updates (#3384).

## [1.16.42] - 2026-11-29

### Highlights

- Remotes with thousands of sessions poll fast again: the TUI and `remote sessions --json` now fetch only what changed since the last poll, and a live remote no longer shows as offline while a slow poll runs (see New features).
- Get your dashboard back after a dropped connection: agent-deck offers to take over the old dashboard, and opt-in `[instances] dashboard_in_tmux` lets you reattach to it from any terminal (thanks @pochenai for the report) (see New features).
- Voice: the voice desk (`agent-deck voice do`) turns a spoken sentence into a deck action, with safety rules, and the voice state is streamed live (see New features).
- Security hardening for the conductor bridge, tmux input and remote output (see Security).

### New features

- Remote sync: `list --json --sync` sends only the changes since a saved cursor, and the remote client uses it with saved cursors and a bare channel feed. A remote on an older version falls back to the full list (#3297, #3302).
- TUI: remotes are polled by scope with the focused one first, changes are pushed, and a remote that is still updating says so instead of showing its sessions as unknown (#3303).
- Dashboard: the "already running for this profile" exit names the running dashboard (pid, start time, terminal) and offers to stop it and open the dashboard here. Opt-in `[instances] dashboard_in_tmux = true` runs the dashboard in its own tmux server, so typing `agent-deck` again reattaches to it, and the newest terminal takes it over (#3317, reported by @pochenai).
- `agent-deck list --cached --json` is a status feed for tools that watch many sessions: existence, archive state, title, status and last substate, read without calling tmux (#3311).
- Workers: a parent can archive its own workers that are definitely gone (crashed, exited or lost their pane) through the guarded archive (#3319).
- Inbox: an idle Codex parent that opted in with `[inbox] wake_parents` is woken when its workers report (#3323, reported by @tarekrached).
- Web: opt-in phone layout behind `[web] phone_view` (#3310, @ckjeter), with toasts in the phone shell and the Phone layout button under dialogs (#3325). With the key off, the web UI is unchanged.
- Voice: `agent-deck voice do "<sentence>"` maps a heard sentence to a deck action (who is waiting, read, tell, find, status) with safety rules (#3171). Desk actions add launch, stop, restart, archive, search, workers, next, to-dos, open page and voice home (#3176).
- Voice: the voice state is a live stream (`voice.state`, `voice.result`), relayed to stream hosts and served at `GET /events/state` (#3172).
- Web: `agent-deck web --stream-remotes <remote>` (or `[web] stream_remotes`) adds the remotes' session status to `/events/state` (#3174).
- Claude: opt-in `[claude] keep_history = true` keeps Claude Code transcripts forever by setting `cleanupPeriodDays` to at least 36500. Off by default (#3304).
- First-run Welcome finds Antigravity CLI (`agy`) (#3320, reported by @Scott123180).

### Fixes

- Send: the state store is closed after every status poll, so a send worker waiting on a busy session no longer piles up open files and memory; a send that left no result is reported as uncertain, not typed (#3305, reported by @filip-ad).
- Restart: a healthy idle session no longer turns into error after a restart (#3321, reported by @ckeller42).
- Restart: a conversation that Claude Code's `EnterWorktree` moved into a worktree is resumed after a restart or reboot, instead of a blank start; when agent-deck cannot be sure which copy to resume, the pane says so before Claude starts (#3331, reported by @schperplata).
- Idle timeouts: notify-daemon now stops sessions past their idle timeout while no TUI runs (#3315, reported by @AndreIntelas).
- Remote: a session queued behind a group's `max_concurrent` cap explains the queue instead of failing to attach (#3318, reported by @dtvillafana, building on their fix).
- tmux: with no `theme` key, no window background is set, so the terminal keeps its own background. `light`, `dark` and `system` are unchanged (#3307).
- Workers: a worker's reports go to the sub-session that launched it, not to nobody or to the root (#3166, reported by @tarekrached).
- Web: quiet sessions are no longer probed again on every menu reload, which cut tmux processes and CPU with many sessions (#3299, reported by @bautrey); a remote session removed while the link is up leaves the stream's remote list (#3301).
- Web chat: a new session shows "No messages yet", and a failed older page no longer slows the regular polls (#3309, @ckjeter).
- tmux: after a reboot or a dead tmux server, `list` answers session checks from one probe instead of hundreds of tmux calls (#3296).
- Status: `config.toml` is read once per status pass, not once per session (#3300).
- Voice: the final stop frame is offered for up to 2 s, and a refusal is logged (#3298).

### Security

- Conductor bridge: an image is uploaded only when it is a regular PNG, JPEG, GIF or WebP file of at most 10 MB inside the conductor's own folder, opened without following symlinks; log files get private permissions (#3312).
- tmux: session folders are passed literally, and text sent into a pane drops escape sequences and control characters except tab and newline (#3314).
- Remote: output from remote machines is cleaned of terminal control codes before it is shown, and malformed remote records are refused (#3322).

### Tests and CI

- Weekly visual baselines accepted for the reviewed web changes (#3324).

Thanks to everyone who contributed to this release: @ckjeter for the code, and @pochenai, @filip-ad, @bautrey, @tarekrached, @AndreIntelas, @ckeller42, @dtvillafana, @Scott123180 and @schperplata for reports and fixes.

## [1.16.41] - 2026-11-28

### Highlights

- Kimi Code is a built-in tool (thanks @astepanov83), and the web UI has a read-only Chat view next to Terminal (thanks @ckjeter) (see New features).
- `agent-deck needs-me` lists every session waiting for you, across profiles and remotes; Antigravity sessions are bound to their conversation and can be forked (thanks @dtvillafana) (see New features).
- Self-update installs are now serialized with a lock and replace the binary atomically, so two updates at once can no longer fail or leave the binary missing (see Fixes).
- Security: gorilla/websocket is bumped for GO-2026-6278 (see Security).

### New features

- Kimi Code (`kimi`) is a built-in tool, with hook-based status and resume by its own session id (#3156, @astepanov83).
- Web: a read-only Chat view next to Terminal, fed by the recall timeline (#3250, @ckjeter).
- `agent-deck worktree checkpoint` saves a task's tracked edits and a note, and restores them into a new worktree (#3222, @ntmspavan).
- TUI: Shift+H opens a shell in a remote session's worktree too (#3275, @dtvillafana).
- `agent-deck needs-me [--json]` lists the sessions waiting for you, longest first, across every local profile and configured remote; `agent-deck voice state [--json]` reports the voice daemon's phase and which session the mic is on. Both are read-only (#3170).
- Antigravity: conversation binding and session forking (#3234, @dtvillafana); `--model` for agy, and other profiles are checked before binding (#3290).
- `add` and `launch` accept `--install-codex-hooks` to set up the Codex notify hook while creating the session (#3126, @ntmspavan).

### Fixes

- Status: a session stays running while a background agent waits for its own background work (#3280, @c2keesey); the waiting footer counter is bounded and interim wording is matched only in Claude Code's own text (#3291).
- Update: self-update installs take a lock and replace the binary atomically; a second install waits or says an update is already in progress (#3248).
- Send: `send --wait` stays inside one `--timeout`, and a bridge send that was killed is reported as unconfirmed, not failed (#3254).
- `session show --json` caps the inlined send queue at the newest 100 entries (`queue_count`, `queue_truncated`, `--queue-full`) (#3260).
- Notify: a headless `web --no-tui` no longer counts as a live TUI, so child status changes reach the parent (#3269, @AndreIntelas).
- Remote: the poll ssh transport is compressed (much faster on slow links); a remote's error and exit code pass through for read commands (#3287, #3261).
- Children: child rows use one read-only status pass, so a parent with many children no longer waits seconds per prompt (#3283, @c2keesey).
- Worktrees: the default-branch fetch is bounded, so a dead transport cannot hang worktree creation (#3284, @c2keesey); a quick worktree fork keeps the `[claude]` launch options (#3281, @c2keesey).
- TUI: the cursor stays on its row when remote rows change above it (#3282, @c2keesey); remote session titles keep their emphasis (#3267, @XSY-28).
- Keys: Cyrillic input is preserved with extended keys off, and modifyOtherKeys is reset only when extended keys are off (#3286, @astepanov83; #3293).
- Profiles: importing tmux sessions keeps their profile owner; restart, the duplicate sweep and old created_at values follow the same rule (#3285, @Oscar-Williams; #3292).
- tmux: dead panes are probed without assuming base-index 0 (#3277, @3rwww1).
- OpenCode 2.x sessions are looked up and resumed by id (#3276, @3rwww1).
- CLI: `status` counts with the read-only update path (#3278, @3rwww1).
- Pi: small follow-ups from earlier reviews (#3263, @fpmx3bp).
- Web: fenced code inside list items stays in the list, ordered lists keep their start number, and fences opened four or more spaces deep are closed (#3249, @ckjeter; #3289).
- Recall: the rows timeline is served with `[recall]` off (#3259).

### Security

- gorilla/websocket bumped to d67f41855da4 for GO-2026-6278 (mask keys from crypto/rand). Only the opt-in OpenClaw gateway client was affected (#3288).

### Dependencies

- Go minor and patch group bump (#3265).

### Tests and CI

- Flaky tests fixed: tmux pane cwd poll, web lazy-load race, TempDir cleanup in settle tests, kill probe uses tmux, control-mode attach through a pipe (#3257, #3251, #3256, #3279 and #3272 by @3rwww1); visualcheck goldens no longer depend on toast timing or the host (#3258).
- CI: the red-on-base / green-on-head test check for fix PRs is fixed (#3214); ci-stalled-notify skips same-repo runs and serializes per PR (#3255).

Thanks to everyone who contributed to this release: @astepanov83, @ckjeter, @ntmspavan, @dtvillafana, @c2keesey, @3rwww1, @AndreIntelas, @Oscar-Williams, @XSY-28, @fpmx3bp.

## [1.16.40] - 2026-11-22

### Highlights

- Antigravity CLI is a built-in tool, and an owner to-do list arrives in the CLI (`agent-deck todo`), the web API and the TUI (alt+o) (see New features).
- The recall timeline filters rows by kind, follows new frames live in the web UI and serves a remote session's timeline (see New features).
- Status, remove, groups, remote sessions, the TUI and the web UI got a long list of fixes so every surface tells the same, true story (see Fixes).
- Behaviour change: `agent-deck remove` on a running session now needs `--force` (see Changed).

### New features

- Antigravity CLI is a built-in tool.
- Per-session instruction files are added to the session's identity block (`--instructions-file`).
- An owner to-do list: CLI `agent-deck todo`, web API, TUI panel (alt+o).
- `agent-deck open` reaches the phone.
- Recall timeline: filter rows by kind; follow frames stream over SSE in the web UI; a remote session's timeline is served at `/api/remotes/{name}/sessions/{id}/timeline`; Pi sessions are read directly; Pi messages carry source session ids.
- Web: tables, nested lists and fenced code render in Markdown; xterm loads on demand (lighter first page).

### Changed

- `agent-deck remove` and `session remove` share one running-session guard: `--force` is now needed to remove a running session, and a worktree another session still uses is not removed.

### Fixes

- Status: never-started sessions read idle everywhere; remove, restart and switch use live status; every status summary counts the same buckets.
- Groups: one delete rule on every surface; CLI-started sessions keep their group slot; cross-group child rows are drawn correctly; profile and group delete check first and say what they will do.
- CLI: one naming rule on every command; inbox, conductor status, hooks status and send errors tell the truth; unknown remote names are an error.
- Remote: Stop/Esc reach remote sessions; X removes a stopped remote session; remote titles use the list width; remote parents fold their children.
- TUI: documented keys match behaviour; keys that do not apply say why; success messages are no longer shown as warnings; undo after delete restores the session's state; rename refuses a duplicate title at the same path.
- Web: acts only on the selected session; the Create session dialog no longer closes on click; filter chips fit at laptop and tablet widths; says when a token is needed; terminal targets are resolved from storage; system stats probes are bounded and shared.
- Sessions: never open the Claude first-run screen on an unauthenticated default config dir; send does not wait the readiness floor on an idle shell; launch `--no-wait` skips the composer check for tools without one.
- OpenCode 2: fresh sessions are forkable; clipboard images attach over SSH.
- Conductor: the bridge skips pip when its dependencies import; never posts an empty reply; answers top-level Slack DMs top-level.
- Other: clipboard forces a UTF-8 locale for pbcopy; feedback dry run shows the gh-only route; ownership pane probe failures are told apart.
- Dependencies: Go minor and patch group bump.
- A standing-order or heartbeat wake that Claude Code hands over as a paste (inside a `<pasted_content>` wrapper) still counts as an unattended turn: its permission prompts are denied with a `NEED:`, and an order wake still cannot change orders. Inbox and heartbeat wakes in a paste are also tiered as wakes, not as human prompts.
- Worktree session creation no longer walks the whole checkout when `.worktreeinclude` names a path: the walk starts at that path and skips `.git`, nested worktrees and symlinks. On a checkout with 7.9M ignored entries, creation drops from 82 seconds to 13 seconds. Every pattern with a slash in the middle is now anchored at the repository root, as gitignore does it, so a nested match such as `pkg/.claude/rules/personal/` is no longer copied (#3167).

### Documentation

- The assistant docs and the config reference now say that `[web].mutations_enabled = false` makes assistant tokens read-only only on `agent-deck web`; `agent-deck connect serve` (stdio) is limited by the token's scopes.

## [1.16.39] - 2026-11-15

### Highlights

- Connect any assistant bot (Hermes, OpenClaw, Claude, Codex, a Slack or Telegram bot) to agent-deck with `agent-deck connect` and a scoped token that is read-only by default (see New features).
- Standing orders: tell a conductor "check X every N minutes and wake me only when it changes", and permission prompts in unattended turns are denied with a `NEED:` instead of hanging (see New features).
- `session send` to Codex submits on the first try and no longer gets stuck during a long Codex turn, and a failed send tells you what it left typed (see Fixes; thanks @barjatiyasaurabh).
- Archived sessions are left out of status counts and heartbeats, a logged-out Claude session is held as auth-401, and builds use Go 1.26.11 for a `net/http` fix (see Changed, Fixes and Security; thanks @wallacms).

### New features

- Standing orders for conductors: `agent-deck orders` and an `ORDERS.md` file per conductor. Each order has a `check:` command that runs on a timer (`every:`, default 15m) with no AI, and the conductor is woken once only when its output changes, with the old and new output and the order's `do:` text. Orders can have active hours, a daily wake cap and an expiry. `conductor setup` installs one host-wide one-minute timer for them (`--no-orders` skips it; `orders install|uninstall` manage it). Nothing changes for a conductor without `ORDERS.md`. An order turn cannot add, pause or remove orders. See `docs/orders.md` and `examples/standing-orders/ORDERS.md` (#3095).
- In a Claude conductor turn started by a heartbeat or a standing order, a permission prompt is now denied at once and one urgent `NEED:` naming the command reaches you, instead of the conductor waiting forever for an answer nobody gives. Turns you start yourself are unchanged (#3095).
- `agent-deck list --no-archived` leaves archived sessions out, a cheaper poll when you only want live ones (#3092).
- pi: the agent-deck extension v5 can be woken through a local socket instead of typed input, and `pi-hooks status` shows your pi version and whether the socket is on (#3078; thanks @fpmx3bp).
- The session row that holds the voice mic now shows a mic badge with its state (listening, speaking, muted and so on), for local sessions and sessions under a remote. A collapsed group holding it shows the mic too (#3102).
- `agent-deck remote <name> session ownership inspect <id> --json` now works, so you can ask a remote whether a session is still owned. It only reads, and `reconcile` and `abandon` are still not forwarded (#3111; thanks @jordanhubbard).
- Connect any assistant bot (Hermes, OpenClaw, Claude, Codex, a Slack or Telegram bot, your own orchestrator) with `agent-deck connect`, which prints one copy-paste block for the assistant's config. The assistant gets a scoped token (`read`, `send`, `approve`, `launch`; read-only by default) and talks to agent-deck over MCP (on this machine or over HTTP at `/mcp`) or a plain HTTP API under `/api/assistant/v1/`. You can also paste one line into the assistant and let it set itself up from `docs/assistants/SETUP-PROMPT.md`, or use the new `/connect` page in `agent-deck web`. Tokens are stored hashed, each has a rate limit, and every call is written to an audit log without message text. With `[web].mutations_enabled = false`, assistant tokens can read but not send, approve or launch. A call with an argument a tool does not list is refused with `invalid_arguments` (#3137; the feature is Sharjeel's work from #3082, with thanks).
- `[inbox] wake_parents = true` also wakes an idle Claude parent that is not a conductor when a child's result is in your `wake_on` list. Off by default. A wake never types over text someone left in the input box, and is skipped while the parent shows a menu or a permission dialog (#3138).
- `launch --no-tag` starts a child without the `[agent-deck from:<parent id>]` envelope on its first message, so its result does not wake the parent (#3138).
- A much shorter README: what agent-deck is, a 30-second install, three commands to a first session, and how to connect your assistant. The long sections moved unchanged into `docs/guide/` (#3141; the README is Sharjeel's work from #3083, with thanks).

### Security

- Builds use Go 1.26.11, which fixes GO-2026-6859 (an HTTP/1 server crash in the Go standard library's `net/http`, a `MaxBytesReader` header race) (#3128).

### Changed

- The TUI header, splash screens, help footer and welcome box show the agent-deck mark `●●○` (running, waiting, idle), in your light or dark theme, and the README and site use the same mark (#3096).
- An idle Claude session that launched a child is now woken by that child's result (a done line, a question or an error), also when it is not a conductor. Turn it off with `[send] tag_sends = false` or `launch --no-tag`. Conductors see no change (#3138; thanks @tarekrached for the report in #3131).
- Owner routes of `agent-deck web` now accept a lowercase `bearer` scheme, as RFC 9110 allows, and a request with more than one Authorization header is refused with 401 on every authenticated route (#3137).
- `agent-deck status`, the TUI status counts, both conductor heartbeats and `group list` leave archived sessions out. `session_count` and `total_sessions` in `group list` count active sessions only, so they can be lower than the rows `list --json` still prints. `session show --json` now reports `archived` and `archived_at` (#3127, #3140; thanks @wallacms for #3127).

### Fixes

- A Claude session that shows "Not logged in · Please run /login" after `/logout` is now held as an auth failure (auth-401) instead of showing as idle or model-unavailable (#3115; thanks Sharjeel for the report).
- `session send` now sees the Codex 0.167 approval picker as a menu, so a send can no longer confirm it by accident (#3088).
- A session on an account slot no longer picks up the newest conversation of the default Claude dir when its own session id is empty at start or restart. It looks only in its own config dir (#3122).
- A Claude session with two or more channels (for example telegram and discord) gets its messages again, and a commented-out `TELEGRAM_STATE_DIR` line no longer turns telegram on (#3091).
- `list` stays fast on a busy machine: when reading the panes times out it no longer starts dozens of extra tmux calls (#3092).
- `session archive` with an expected content version checks only this session's own Claude transcript, never a same-id file from another project (#3076; thanks @arnzchen).
- With `[updates] check_enabled = false`, the TUI no longer checks for updates once at startup (#3077; thanks @ruiheng).
- A restart that fails partway keeps the session attached to its running tmux session instead of a dead one (#3079; thanks @ruiheng).
- `session output` now reads the reply of a session started on an account slot (`--account`) from the slot's own transcript, instead of falling back to the pane (#3116; thanks Sharjeel for the report).
- `session send` that holds back Enter now tells you what it left typed in the target's input box. Before, that leftover text made every later send to the session fail until someone cleared it (#3123; thanks Sharjeel for the report).
- `mcp attach --global` for a Claude session now writes `~/.claude.json` when no config dir is set, the file Claude Code reads, so the server loads. `mcp attached` shows the right path too (#3110; thanks @zach-marto).
- `mcp attach --global` and detach for an OpenCode session keep the servers you set up by hand and the headers of an attached HTTP server, instead of replacing the whole `mcp` list (#3109; thanks @zach-marto).
- `agent-deck remote sessions` now prints the error and exits 1 when a remote cannot be reached, so "host down" no longer looks like "no sessions" (#3112; thanks @jordanhubbard, and @aron-intframe for a patch sketch).
- `session attach` and other commands outside the TUI no longer wait about 5 seconds on a terminal that does not answer the background colour query, and keys typed in that time are kept (#3113; thanks @jordanhubbard).
- A pi session with a footer extension (such as `pi-powerline-footer`) is no longer killed by the startup timeout while it sits idle at its prompt (#3100; thanks @tessneau for the report).
- `doctor`, `session show` and the startup timeout message now say when a pi session has no agent-deck pi extension, which is what prevents that timeout (#3099; thanks @tessneau).
- Your `[tools.pi]`, `[tools.claude]` and other built-in tool settings for `busy_patterns`, `prompt_patterns` and `spinner_chars` (and the `_extra` forms) now take effect. Before, they were ignored (#3114; thanks @ckjeter).
- The footer error and notice lines in the TUI, such as "closed 'x'. R to restart", now show on a full screen instead of being cut off (#3120; thanks @tessneau).
- A pi session started inside a standing order or heartbeat turn no longer clears that turn's origin, so permission prompts in it are still denied and an order turn cannot change orders (#3118; thanks @fpmx3bp).
- A failed pi wake now names the pi wake socket, and the pi wake peer check is stricter. Review follow-ups to the pi wake work (#3117; thanks @fpmx3bp).
- A tagged `session send` that reaches Claude Code as a pasted prompt is now recognised, so the reply goes back to the sender. `inbox stats` counts only wakeups that were really sent (#3132; thanks @tarekrached for the report).
- `session archive` on a session whose pane was already gone (after a reboot, say) is now stored as `stopped` instead of keeping the `error` the dead pane left behind. The TUI header pill, the Error filter and `agent-deck status` now agree, and archived sessions no longer show up as crashes on every conductor heartbeat (#3127, #3140; thanks @wallacms for #3127).
- `session send` to a Codex session now submits on the first attempt instead of leaving the message typed in the composer (`typed_not_submitted`), and a send during a long Codex turn is no longer refused with "cannot reconcile Codex submission marker" when the marker is intact (#3125; thanks @barjatiyasaurabh).
- A Codex session with a long-running turn no longer gets stuck refusing sends after an earlier send's input was taken into that turn: the check now reads as far back as the rest of the send path does. A `--wait` send to such a session also re-reads its rollout less while it waits for the receipt (#3142, follow-up to #3125).
- A restarted idle child is judged by the hook turn count, so the parent gets one "Restarted while idle; conversation resumed, no new turn." line instead of the old reply again when the daemon reads a different transcript path than the restart did (for example `CLAUDE_CONFIG_DIR` set only in the shell that ran the restart). A turn the resolved transcript does not show is now news instead of being taken for the boot. Claude children with hooks installed only (#3139; step 3 of #3012, thanks @tarekrached for the plan).
- An OpenCode V2 config with an MCP server named `type` is read again, and `mcp attach` keeps it under `mcp.servers` instead of moving the whole servers map one level down (#3143; thanks @Bowen-Xue-ac2 for the report in #3104).
- A pi session whose command clears an inherited `PI_CODING_AGENT_DIR` (`PI_CODING_AGENT_DIR= pi`) now gets an install hint that spells out `PI_CODING_AGENT_DIR= agent-deck pi-hooks install`, so the extension lands where that pi loads it (#3136, refs #3098).
- pi: a pi parent that is listed in the Comms Ledger now reads its children's results as a full ledger consumer. Its doorbell goes through the extension's socket, a listed pi is never typed into, and a pi parent that is busy when an urgent result lands is rung once when it settles idle. A pi started inside the parent's pane no longer takes the parent's records (#3024; thanks @fpmx3bp).
- A child turn that runs longer than the transcript tail window is now attributed to the session that sent the prompt instead of `unknown`, so the asker gets its reply and wake. A wake into a session that is not a conductor is skipped while it shows a menu or a permission dialog. `inbox stats` counts wakeups dispatched, not confirmed (#3138).
- Conductor heartbeat: a heartbeat that `session send` skipped or muted is no longer recorded as delivered, so it is sent again later. A conductor that is in error, stopped or gone now gets one `heartbeat.log` line and one urgent notice per outage instead of going quiet. Heartbeat runs no longer overlap (a lock where `flock` exists), and two ticks can no longer break each other's heartbeat file (#3094).
- A `[tools.<built-in>]` entry that sets only detection patterns no longer logs "ignored custom tool: name shadows a built-in" in `debug.log`; the patterns were already applied (#3145; thanks @ckjeter).

### Under the hood

- The "has this child had a turn since it started" check now reads the hook turn count, which is simpler and more reliable (#3084; thanks @tarekrached).
- The weekly screenshot test has a new settings drawer baseline (#3087).
- CI: the native macOS job runs on macos-15 because GitHub retired macos-14, the nightly runtime health check builds again, and a Go dependency group is updated (#3121, #3129, #3101).
- The MCP proxy backpressure tests now fill the buffers until the kernel blocks, so they pass on hosts with large socket buffers (#3130).
- CHANGELOG: changes now get their line under Unreleased when they land, `make changelog-release VERSION=X.Y.Z` moves them to the release heading, and the release check fails when the version being tagged has no CHANGELOG heading (#3093).

## [1.16.38] - 2026-11-07

### Highlights

- After a restart, a conductor whose recovery prompt was left typed in its composer now gets Enter again, so it picks up its work and `session send` to it no longer stalls (see Fixes; thanks @tsblack).
- Parents on the comms ledger are woken more reliably by their children, pi children included (see Fixes; thanks @fpmx3bp).

### Fixes

- Conductor restart: the recovery prompt was submitted with one Enter. When Claude Code did not act on it, the prompt sat in the composer as a draft until someone pressed Enter, and `session send` to the conductor was blocked meanwhile. If the composer still holds exactly the recovery prompt, agent-deck now presses Enter up to 2 more times (after 0.5 s, then 1 s). It looks at the pane again right before each Enter and never touches anything else typed there (#3062, #3074; thanks @tsblack for the report, the timings and the proposal).
- `session send` could hang for good when `ps` or `pgrep` hung while it read a session's process tree. Both now run under a time limit, and the send treats the process tree as incomplete instead of waiting (#3072; thanks @fpmx3bp for the report).
- pi children: when a pi run continues inside one prompt (an auto-retry, a compaction or a continue before it settles), it keeps one run id, so the parent is no longer woken an extra time for that run (#3071; thanks @fpmx3bp for the report).
- Comms ledger: after the ledger log is restored to an earlier point, a new record no longer inherits an old record's failed wake attempts, which could silence its urgent wake (#3069). A record whose pending flag could not be written to disk, such as an urgent record that needs a wake, is no longer skipped by the delivery pass until a later write succeeds (#3070). After a restore, a parent left with an old pending flag is scanned once instead of on every idle poll (#3075) (thanks @fpmx3bp for the reports).

### Under the hood

- Hook files now keep a per-session turn count (`turn_seq`) that survives `/clear`, compaction and restarts, also with `[health]` off, and the restart and fresh-start tokens record it. Every hook write takes the status lock so no count is lost. Nothing reads the count yet; it is the first step toward simpler checks of whether a child has had a turn since it started (#3080; thanks @tarekrached for the plan in #3012).
- Comms test matrix: a new scenario checks that a parent on the comms ledger sees each run of a pi child exactly once (#3073; thanks @fpmx3bp for the report).

## [1.16.37] - 2026-11-07

### Highlights

- New users get a quick check page, a welcome screen and a first Claude session (or their first installed agent) in two Enters, with a short hint bar and a 5-key help (see New features).
- Your bug reports now come back to you: after an update the TUI shows "What's new", with your fixed reports first and a "Is it fixed for you?" question; `agent-deck feedback mine` and `whats-new` do the same from the CLI (see New features).
- Sandboxes are ready to use: `agent-deck provider connect azure` connects your own Azure in one step, the docker example gives a Claude session at its prompt in the project, and the TUI can destroy a sandbox and shows who owns it (see New features).
- Much less CPU on busy machines: the usage status line, the notifier and `remote-agent` stop re-reading every profile on every refresh (see Under the hood).
- Fixes: a multi-repo launch with `~/.claude` no longer overwrites your global `CLAUDE.md`, older Claude sessions can be forked again, an installed web app stays signed in, and copy in the TUI reaches your clipboard from tmux and over SSH (see Fixes; thanks @hohounk, @tsblack and @tiantianLl).

### New features

- First-run onboarding in the TUI. A fresh install opens a quick check page for tmux, agent-deck and each agent CLI, with an install line for anything missing (`r` checks again, `l` signs in). With no sessions, the main screen is the welcome: `n` new session, `i` import tmux sessions, `?` the keys. New Session defaults to the first installed agent instead of a shell (a set `default_tool` still wins), lists installed tools first, and puts worktree, Docker and multi-repo under "More options". The Claude hooks question is one ticked line in the form. After the first session a one-line hint bar teaches Enter, Ctrl+Q, `n` and `?`, once per machine. `?` now opens "5 keys to start", and Tab shows every key. An install that already had config or sessions sees no onboarding screens (#3055, #3056; thanks @sharjeelajmalsemantic786 for the plan and prototype).
- What's new in the TUI: on the first start after an update, a short dialog lists your fixed reports ("Your report #N: fixed in vX") and the release highlights. `y` or `n` answers "Is it fixed for you?" after a preview of the exact public text; only `y` posts, and Enter never does. `Alt+N` opens it again, Esc closes it (#3052).
- Report loop in the CLI: agent-deck keeps a list of the reports you filed with `agent-deck feedback bug|idea`. `feedback mine` lists them with the version that fixed each one, read from this changelog. `whats-new [--json] [--since] [--mark-seen]` shows your fixed reports first, then each release's highlights, and `agent-deck update` prints it after a manual install. `feedback fixed N --fixed|--not-fixed [--comment]` answers "Is it fixed for you?" on the issue, after showing you exactly what will be posted (#3050, #3051).
- Agent reports (opt-in): `feedback bug --from-agent` lets an agent session file a bug without prompts or a browser. It is labelled as found by an agent, and a repeat of an open report adds a "Seen again" comment instead of a new issue. Nothing is posted until a person runs `agent-deck feedback agent-consent` once on that machine (`--off` turns it off again) (#3051).
- `agent-deck provider connect azure` connects your own Azure to sandboxes in one step. It checks for `az` (and prints the install line if it is missing), logs in with a one-time code that works over ssh, lets you pick a subscription, creates one resource group and a service principal with Contributor on that group only, keeps the secret in a 0600 file, writes the provider config, and checks the result. Running it again keeps what works. `--disconnect` (or `provider disconnect azure`) asks first, removes the service principal it created and the local files, and keeps the resource group. Clear messages cover the usual Azure stumbling blocks, and `--json` prints one event per line. The secret is never printed, logged or put in argv (#3049).
- Azure VM example provider (`examples/providers/azure-vm`): one small ready Linux VM per sandbox, using the `az` CLI. It works inside one resource group, tags everything it creates, and destroys only resources that carry its tags (#3018).
- Ready docker sandboxes: the example docker provider now installs Claude Code, puts your project in the sandbox (a git clone, a copy of a folder, or a small demo) and skips Claude's first-run screens, so a new sandbox gives a Claude session at its prompt. An optional `claude_token_file` signs Claude in; the token is never put in argv, the image or a log (#3017).
- TUI sandboxes: `d` on a sandbox's host row opens "Destroy Sandbox?", which says how many sessions will be stopped and follows the same rules as `remote destroy`. Create and destroy show the current step and elapsed time above the list, and a failed create says where it stopped and whether anything was left behind (#3017).
- Sandbox owner: each new sandbox records whose it is (`[sandbox] owner`, or your login name by default), and `remote list`, the TUI and the web fleet view show it. `remote list --json` adds `owner` and the sandbox's `ssh_config` path. A start prompt typed in the New Session dialog now reaches a session on a new sandbox or a remote picked in the Where row (#3019).
- `agent-deck switch <query> [--json] [--no-attach] [--wait 2s]` finds a session by id, id prefix, title or group words and shows it in the AgentDeck Mac app, from the Mac or from a box the app follows. If no app answers, it attaches in the terminal instead (#3048).
- `recall timeline --json [--tail N] --sessions <id1>,<id2>,...` reads the first screens of up to 50 sessions in one call, also through `remote <name> recall timeline`. Each id gets its own result or error, in input order, and one failing id never fails the call. `agent-deck version --json` lists `recall_timeline_batch` in its `features`, so a client can tell the batch is there (#3061).
- Newer tmux per socket (opt-in): `[tmux.binaries]` maps a tmux socket name to the tmux binary agent-deck runs on it, and `agent-deck session set <id> tmux-socket <name>` moves a stopped session to another socket. This lets you move sessions one at a time to a newer tmux (for example 3.6 for `indic_zero_width_marks`) while others stay on the distro's tmux. `list --json` and `session show --json` show `tmux_socket_name` and `tmux_binary` when they apply (#3045).

### Fixes

- Multi-repo launch with `-additional-path ~/.claude` (or any folder named `.claude`) replaced your global `~/.claude/CLAUDE.md`, and could replace `settings.json` the same way. Such a folder is now linked as `dot-claude/` and its files are left alone, and agent-deck only replaces a `CLAUDE.md` it wrote itself (#3041, #3042; thanks @hohounk for the report).
- `session fork` no longer refuses a Claude session whose id was detected more than 5 minutes ago when its transcript is still on disk. `session show` and the TUI's Fork hint agree (#3032, #3034; thanks @tsblack for the report and the diagnosis).
- Web: with `--token-file`, a web app installed to the home screen stays signed in. The token cookie now lasts 30 days and is renewed on use, gets `Secure` behind an HTTPS proxy, and is no longer set for a token it cannot hold (#3031, #3033; thanks @tiantianLl for the report).
- A Codex session on its home screen shows `waiting` instead of `running`; a row of its braille logo was read as a spinner (#3037, #3038; thanks @Clarity-89 for the report and the fix).
- Settings (`S`): the focused row is marked with `▶`, and on a choice row the selected option is underlined, so you can see where the cursor is (#3039, #3043; thanks @godlen4332 for the report).
- Claude sessions no longer label ordinary inbox replies and progress updates delivered at Stop as "Child session(s) completed"; they get a neutral inbox heading. The outer "Stop hook error" label comes from Claude Code itself (#3053, #3057; thanks @c2keesey for the report and @mvanhorn for the fix).
- Copy in the TUI (copy output, copy pane, code blocks, session info, `session output --copy`) now reaches your clipboard when the TUI runs inside tmux without `allow-passthrough`, and over SSH on a host that has its own clipboard tool (#3047).
- `remote attach`: Ctrl+V image paste works again when Claude Code lists background agents under its composer, when tmux 3.5+ changes how Ctrl+V is encoded, and in windows opened with Shift+Enter. Cmd+V with only an image on the clipboard pastes the image too (#3046).
- Restarting a Claude session that was started as a fork through `--extra-arg --resume <id> --fork-session` no longer forks its parent again on every restart; it resumes its own conversation. Forking such a session no longer copies the parent's selectors (#3067).
- Sends to Devin sessions (the `devin` tool or a tool with `compatible_with = "devin"`) wait a little longer before Enter, so the message is submitted instead of left typed in the composer (#3064; thanks @ruiheng).
- `session send` to a Codex session in the middle of a long turn no longer makes every other send to it fail after 5 s with "Codex acceptance lock timed out". They wait for the turn to end and are delivered as separate turns (#3054; thanks @c2keesey).
- A `session send --no-wait` into an idle Claude session that got stuck in Claude's queued-messages list is now submitted. If it still cannot be, the send exits non-zero with `typed_not_submitted` instead of reporting delivered (#3044).
- A child muted with `--no-transition-notify` (or `transition_events = false`) still has its DONE recorded, so `session children` and the agents view show it as done, and one `done_suppressed` log line says it was not delivered (#3029; thanks @tarekrached).
- pi parents and children on the comms ledger: an urgent record that arrives while the parent is busy wakes it once it settles, each pi run is shown to the parent once instead of twice, and a second idle restart of a pi child gives the parent its "Restarted while idle" line (#3021, #3022, #3023; thanks @fpmx3bp).
- The watcher-creator skill no longer teaches commands that do not exist (#3027).

### Under the hood

- Less CPU on busy machines: `usage statusline-wrap` keeps a small index instead of opening every profile store on each status line refresh, and short CLI commands skip a repeat hook cleanup sweep (#3060). The notifier skips empty profiles that have not changed and closes their stores (#3059). `remote-agent` stops full re-scans after state writes that do not change the listings, and `group list --json` checks each session's status once (#3058).
- pi wake socket client, the first part of waking a pi parent over a private socket instead of typing into its pane. Nothing uses it yet (#3035; thanks @fpmx3bp).
- Skill evals: watcher-creator gets its own evals, and `model-run.sh` runs both repo skills' evals against a real model (#3027).
- CI: the Playwright jobs run on Ubuntu 24.04 because Playwright does not support 26.04 yet, and the eval smoke tests get more time (#3066).
- Dependency updates: sentry-go 0.50.0, google.golang.org/api 0.310.0 and grpc 1.85.0 (#3028).

## [1.16.36] - 2026-11-02

### Highlights

- A freshly launched Claude child no longer wakes its parent with an urgent "idle" before its first message lands (see Fixes; thanks @tarekrached).
- `agent-deck usage statusline-wrap` no longer wraps an already-wrapped status line again, and repairs a `settings.json` that grew from nested wraps (see Fixes).
- On a phone, a tap on the web terminal opens the keyboard, and a "‹ Sessions" button takes you back to the list (see Fixes).
- Auto-update notices a new release within one check interval (90 s by default) instead of up to two.

### Fixes

- Fresh starts: about a second after `agent-deck launch`, a Claude child sat at its empty prompt before its kickoff was typed, and that reached the parent as an urgent "idle". It is now one info line, and the start's token lasts until the child's first real turn, so a child that boots slowly does not page the parent either. A concurrent-restart race on the same session is fixed too (#2954, #2989, #3010, #3014; thanks @tarekrached for the report and the fixes).
- Usage status line: installing the wrapper is idempotent. A correct wrap writes nothing, a renamed binary or a profile flag is recognised, and a nested wrap collapses to one after a backup of `settings.json`, with a warning (#3011, #3016; thanks @ofhtech for the report).
- Codex: every real turn end now gives the parent a `running -> waiting` record. Some turn ends were dropped as duplicates, so the parent was not woken for up to two hours (#2900, #2998; thanks @sakost for the report).
- TUI: Shift+Up/Down (and Ctrl+Up, `K`, `J`, `+`, `-`) now move a sub-session whose parent is in another group or was deleted. Such a row is drawn in its place among the top-level rows instead of always last, and the parent link is kept (#2995, #3005; thanks @godlen4332 for the report).
- Global search: sessions started from it no longer exit with 127; they use your configured Claude command (#3008; thanks @imkarrer).
- Web on phones: a one-finger tap focuses the terminal and opens the keyboard; scrolling works as before. With a session open, a "‹ Sessions" button (720 px wide or less) goes back to the list and keeps the terminal attached (#2680, #2997; thanks @bautrey for the report and @Totopo27 for the tap idea).
- Seen state: the web view no longer shows a Claude session as seen when it stopped after your last visit; a save from another process keeps the seen mark; "mark unread" from elsewhere reaches a Codex session; the older conductor templates skip archived rows (#2986, #2988).
- Starting or restarting an archived session from the CLI, web or a queued start now unarchives it first, and puts the archive time back if the start fails. The web Fleet pane and `/api/remotes` counts leave out archived remote sessions (#2988).
- `agent-deck open <page.html>`: when the page's folder is over the 20 MiB bundle cap, the bundle keeps the page and the files it loads instead of failing. If even that is too big, the error names the archive size and the five biggest files (#2987).
- Auto-update: the notify daemon and `web --no-tui` poll on every `check_interval` tick; every second tick was served from the cache (#3006).

### Under the hood

- Faster CI and releases: a release that only bumps the version reuses the green tests of its pull request instead of running the suite again, the test shards are rebalanced and use a warm `-race` build cache, and advisory suites run on a pull request only when their own files change (#2929, #2977, #2993, #2994, #3003, #3004, #3013; thanks @kickinrad for #2929).
- `go test -short` passes in distro build sandboxes with no tmux, a read-only HOME or slow cores, which fixes the nix build (#2937, #2996; thanks @jmikedupont2 for the report). Local whole-suite runs use CI's 20 minute package timeout (#2990).
- Test speed and flake fixes (#2991, #2992, #3015), and a doc comment on where a fork resolves the `claude` command (#3007; thanks @imkarrer).

### Upgrading

- Restart every open TUI after upgrading. While an older TUI is still running next to the new version, it can save a session as seen with an old visit time, so that session may show as unseen once for no reason (#2986).

## [1.16.35] - 2026-10-31

### Highlights

- A fresh install opens a Welcome: it shows which coding agents are installed and signed in, offers each tool's own login, and gets you to a first session in two keys. `Alt+W` ("Show me around") brings the tour back any time (see New features).
- Opt-in tool-call tracing for Claude and Codex sessions, with an `agent-deck trace` command to read it. Off by default (see New features).
- Company installs: an org-managed config file can cap telemetry and set an org id, and crash reports stay off unless a crash-report address is configured. A company-set crash-report address waits for your own yes before anything is sent (see New features and Security).
- A session you have opened stays seen: it no longer goes back to waiting after a reload or a detach. Restart every open agent-deck TUI once after upgrading (see Fixes and Upgrading).
- Pooled MCP servers are no longer shared between config homes that run the same name with a different command, args or env (see Fixes and Upgrading).
- Conductor fixes: archived sessions no longer show in the chat bridge's session list or wake the conductor, the OS heartbeat saves its state again, and `bridge.log` no longer has every line twice. Run `agent-deck conductor setup <name>` again to get the bridge fixes (see Fixes and Upgrading).
- Many fixes from community contributors: status that stuck at running or flipped to error, typing an em dash freezing an attached session, forks that ignored a Claude wrapper command, and more (see Fixes).

### New features

- First-run Welcome in the TUI. It appears only on a fresh install (no `config.toml`, no sessions, never shown before); an install that already has sessions keeps the setup wizard as before. It lists Claude Code, Codex, Gemini CLI and Pi, shows the install command for any that are missing, and offers a plain shell if none is found. For Claude and Codex it runs the tool's own status command (`claude auth status`, `codex login status`) and reads only the exit code; no credentials file or token is read. `l` runs the tool's own login (`claude auth login`, `codex login`) and re-checks when you come back. `Enter` opens the New Session dialog filled in with the highlighted agent and folder, and the next `Enter` creates the session. "What you can do" explains sessions, switching, send, conductors and remotes; it opens once after your first session and any time with `Alt+W` (rebindable as `[hotkeys] show_around`), and it is listed in the help overlay. `Esc` skips at every step (#2959).
- Tool-call tracing (opt-in): with `[trace] level = "metadata"` or `"summaries"` (or `AGENTDECK_TRACE`), Claude and Codex hooks record turns and tool calls into a per-profile `trace.db`. Arguments and results are never stored; summaries only describe the shape of a call (command word and length, file name and size, key names) and pass a secret scrubber. New commands: `agent-deck trace [session-id]`, `trace stats`, `trace ingest` and `trace hook`. The default, `off`, writes nothing (#2955).
- Managed installs: agent-deck reads an org-managed `managed.json` (`/Library/Application Support/AgentDeck/managed.json` on macOS, `/etc/agent-deck/managed.json` on Linux, or `AGENTDECK_MANAGED_CONFIG`) with `org_id`, `telemetry_level`, `crash_dsn` and `update_channel`. The managed telemetry level is a ceiling: it can lower or turn off telemetry, never turn it on or raise your own level. A file that does not validate turns telemetry and crash reports off. An org id (from the managed file or `[telemetry] org_id`) is sent with detailed usage events only when set (#2958).
- Crash reports (opt-in): off unless a crash-report DSN is configured. Each report is rebuilt from an allow-list before it is sent: no free text, user info, headers, request data or environment; error messages are replaced by a short hash. Declining usage data (`agent-deck telemetry off`, or no at the prompt) turns crash reports off too. `agent-deck telemetry status` shows the org id, the managed file and whether crash reports are on and why not (#2958).
- When a Codex notify payload is dropped (a turn end with no rollout, or a subagent thread), agent-deck writes one `codex_notify_dropped` line to `debug.log` with the reason, when `AGENTDECK_DEBUG` is set. The message text is never logged. Which payloads are dropped is unchanged (#2900, #2924; thanks @sakost for the report).
- "Active on top" (`t`) now also applies inside each remote's section: groups with a live session come first, then an "idle / done" (or "stopped / done") divider and the rest. Fold state, parent and child rows, and `[ui] active_includes_idle` are honoured, and archived rows never count as live. Only the controller's TUI list changes (#2947, #2980; thanks @mglmnz for the report).
- Codex sends (opt-in): with `AGENTDECK_CODEX_SUBMIT_RETRY=1`, a message left typed in the Codex composer but never submitted gets one more Enter. It retries only when two captures one check apart both still show this send's own unsent text and the turn has not started, at most once per send, and it never clears or retypes input. Unset, nothing changes (#2833, #2978; thanks @xinlei55555).
- Notification bar order (opt-in): `[notifications] sort = "last_accessed"` puts the session you used most recently at `[1]`, like Alt+Tab, so the `Ctrl+b` number for a session you use often stops changing. Sessions never used come last, and with more sessions than `max_shown` the most recently used ones stay on the bar. A visit is an attach from the TUI list or a jump with the bar's `Ctrl+b` number keys; attaching with the CLI or web UI does not count. The default, `"waiting"`, keeps today's order, and `minimal = true` ignores the key (#2949, #2981; thanks @llogen for the report).

### Security

- Crash reports from a company-managed `crash_dsn` (in `managed.json` or `AGENTDECK_MANAGED_CONFIG`) no longer turn on for someone who has not answered the usage-data question. They start only after your own yes (`agent-deck telemetry on`, or yes at the CLI or TUI question); until then `agent-deck telemetry status` shows `Crash reports: off (waiting for your yes: agent-deck telemetry on)`. A no, and every existing off switch, still turns them off. A `crash_dsn` you put in your own `config.toml` behaves as before (#2975).
- Pooled MCP sockets are now named by the MCP's definition (`mcp-<name>-<12 hex>.sock`, covering command, args and env), not by name only. Before, two config homes that pooled the same name with different settings silently used one process, including its env such as a different access token. Identical definitions still share one process (#2966, #2982).
- `golang.org/x/net` is updated to v0.62.0, which fixes GO-2026-6860 and GO-2026-6866 in its `html` package. govulncheck reports that agent-deck does not call the affected code (#2965).
- A dev-only test dependency, vitest, is updated to 4.1.12 for two `@vitest/mocker` advisories (GHSA-xp26-3454-mjgp, GHSA-qxg6-89mg-rqv8) (#2971).

### Fixes

- Conductor bridge: Telegram `/sessions`, Slack and Discord `/ad-sessions` and Mattermost `!sessions` list only active sessions; archived ones showed with a live-looking status (#2945, #2956; thanks @mineralinis for the report and @sharjeelajmalsemantic786).
- Conductor heartbeat: archived children are left out of the counts and no longer wake the conductor, in both the bridge and the OS heartbeat. Completion records from archived children still reach the conductor's inbox (#2957; thanks @sharjeelajmalsemantic786).
- The OS heartbeat saves its state again for a tick that carried inbox records; before, the heartbeat's own send drained the inbox and the save never matched (#2944, #2969; thanks @mineralinis for the report).
- Under launchd and systemd, each line of the conductor's `bridge.log` is written once instead of twice (#2946, #2968; thanks @mineralinis for the report).
- A quiet pi session sitting at its prompt stays at `waiting` instead of going back to `running` for days (#2896, #2967; thanks @koenzhao for the report).
- After `session restart`, an old "Session startup timed out" message left in the pane's scrollback no longer flips a healthy session to `error` about two minutes later (#2938, #2970; thanks @koenzhao for the report).
- A stale "Waiting for N background agents" line no longer keeps a Claude session at `running` once its transcript shows the work is done (#2927; thanks @kickinrad).
- pi, Codex and Gemini sessions are detected as their own tool again instead of as Claude, so the right status patterns apply (#2828; thanks @jwiegley).
- Typing an em dash (Option+Shift+-) with Option-as-Meta in an attached session no longer freezes all input and Ctrl+Q (#2931, #2932; thanks @eugenest for the report and the fix).
- Forking a Claude session uses the configured `[claude] command` when it is a real executable (for example a wrapper script), instead of a bare `claude`. Aliases and remote or sandboxed forks still use `claude` (#2939, #2940; thanks @imkarrer for the report and the fix).
- `agent-deck launch -mcp` and `mcp attach` respect `pool_mcps` and `exclude_mcps`, so a config no longer attaches to another config's pooled MCP server (#2952, #2953; thanks @jwr456 for the report and the fix).
- `session restart --all` run from inside one of its sessions hands the batch to a detached process instead of ending partway (#2934; thanks @Oscar-Williams). `session switch` run on its own session does the same (#2897, #2925; thanks @Oscar-Williams for the idea and @bautrey for the original report).
- "Restart fresh" no longer refuses with "this session still owns processes from an earlier spawn" when the old process is slow to exit (#2921, #2963).
- `agent-deck codex-hooks install` and `uninstall` keep your `config.toml` intact: an unreadable file is never overwritten, the agent-deck block is replaced in place with your line endings, comments and blank lines are kept, and writes are atomic. A block placed below a `[table]` is refused with a clear message (#2930; thanks @kickinrad).
- In the web UI, the live stream recovers on its own when it closes during a recovery check, instead of waiting for a reload (#2926; thanks @kickinrad).
- Session rows with an attached viewer line up with their neighbours on every terminal; the viewer badge is now `◉` (#2943; thanks @Canonical111).
- A scroll region left set on the terminal by another program no longer makes the deck scroll inside a band and leave stale rows on screen. Every full repaint and every detach resets it (#2964).
- New Session dialog: the empty Name field previews exactly the name that will be created (with `~`, `.` and the `-2` suffix resolved); two quick creates in one folder get two names; Cancel on "Directory Not Found" goes back to the dialog with what you typed; with a worktree on, Branch is filled from the derived name (#2913, #2962).
- With `group_sort = "creation"`, a session created or forked while the TUI is reloading goes last in its group instead of near the top (#2933, #2973; thanks @eugenechabanov for the report and the code reading).
- Sandbox providers: an interrupted or timed-out create cleans up the sandbox it may have made, Ctrl-C waits for a rollback or destroy to finish, a second provisioning with the same name is refused, `remote remove` on a sandbox remote warns that the sandbox keeps running and points to `remote destroy`, and the New Session "Where" row says which settings it cannot carry instead of dropping them silently (#2918, #2961).
- `remote list --json` and `remote sessions --json` print `[]` when no remotes are configured, instead of plain text (#2920, #2923).
- A session you have already opened no longer goes back to ◐ (waiting) after a storage reload or a detach, and its detail label no longer blinks away. The "seen" mark and the time of your visit are now kept, and a hook is compared with that visit the same way in the TUI, CLI and web (#2950, #2951, #2985; thanks @pedro-lb for the report and the fix).
- A pi session that finished its turn no longer stays `running` for hours because pi left its old "Working" banner in the chat area. A live banner on the composer still counts as busy (#2948, #2979; thanks @koenzhao for the report).
- Typing an em dash (Option+Shift+-) with Option-as-Meta on the dashboard itself no longer freezes it; the held keys are released after 100 ms, the same rule attached sessions got in #2932 (#2974, #2983).
- `agent-deck remote sessions` text output leaves out the remote's archived sessions and says how many were hidden; `--json` still lists them with `"archived": true`. Long or multi-byte titles are cut by display width, so they are never split and the columns stay aligned. The conductor template's `/sessions` guidance now says to skip archived rows (#2972, #2984).

### Under the hood

- Agent-flow evals: `skills/agent-deck/evals/flows.sh` drives a real agent-deck and tmux with a fake Claude to check send, child completion and inbox routing end to end, in an isolated HOME and tmux socket (#2960).
- CI path filters in four workflows now point at the files the `home.go` / `instance.go` split created, so changes there run those checks again (#2908).
- The pi hook ordering test drops a fixed 1.5 s wait, saving about a minute of CI (#2928; thanks @kickinrad).
- Dependency updates: google.golang.org/api 0.308.0 and modernc.org/sqlite 1.61.0 (SQLite 3.54.1) (#2936). New dependency: `github.com/getsentry/sentry-go` v0.49.0, used only when crash reports are configured (#2958).

### Upgrading

- Conductor bridge fixes (archived sessions in the session list and heartbeat, `bridge.log` lines written twice) are in the bridge script. The shared conductor template's `/sessions` row (skip archived rows) changed too. An existing conductor picks these up when you run `agent-deck conductor setup <name>` again; a template file written by the previous release is recognised and updated in place.
- The viewer badge in the session list changes from an eye emoji to `◉`.
- Restart every open agent-deck TUI once after upgrading. The state database gets a new `acknowledged_at` column, and while old and new TUIs share it, one session can flip back to unseen once.
- MCP pool: sessions started before the upgrade keep working on the old `mcp-<name>.sock` path without a restart. New sessions and the CLI use the new definition-keyed socket; restarting an old session moves it there. The per-MCP log is now `<name>-<id>_socket.log`.

### Known issues

- In the New Session dialog, Enter with a path suggestion list shown still creates with the typed path, and the web create dialog still needs a name.
- Follow-ups to the "seen" and archived-row fixes are tracked in #2986: the web view can show a Claude session as seen when a newer Stop arrived, a full save from another process can reset the seen mark, "mark unread" from elsewhere reaches a Codex session only after the next reload, and the older `conductor-claude.md` / `conductor-hermes.md` templates still lack the archived-row skip.
- A dashboard escape string that never ends (for example a very large clipboard reply, or one split by more than 100 ms over a slow SSH link) is now released as keys instead of dropped, and can trigger single-letter hotkeys. This is the same tradeoff attached sessions have had since #2932.

## [1.16.34] - 2026-10-25

### Highlights

- Safer defaults on new installs: Claude asks before running tools, tools ask before trusting a folder agent-deck did not create, and a project's relative `env_file` is not run unless the folder is trusted. Existing installs keep their current values (see Changes and Upgrading).
- In the New Session dialog, Enter now creates the session from any row, and an empty name becomes the folder name (see Changes).
- Sandbox providers v1: plug in any machine. agent-deck asks your own command for a fresh sandbox, uses it as a remote and destroys it afterwards (see New features).
- An opt-in wait timer takes the recommended option when a session has waited on you for too long (see New features).
- A default Claude account for new sessions, and `agent-deck ask` for handing a secret to an agent without pasting it into chat (see New features).
- Built with Go 1.26.10, which fixes GO-2026-6809 (see Security).

### New features

- Sandbox providers v1: a provider is any command. agent-deck runs `<command> create|list|status|destroy` with one JSON request on stdin and reads one JSON reply on stdout. A created sandbox becomes a normal remote with its own ssh config, known hosts and control socket under the agent-deck data dir; your `~/.ssh/config` is never edited. Provider output is checked before anything is written or run. New commands: `agent-deck provider list|test`, `remote add --provider`, `launch --provider` (a new session on a fresh sandbox in one step) and `remote destroy`. With a remote or provider configured, the New Session dialog shows a "Where" row (default: this machine). Nothing changes without a `[providers.<name>]` block. Examples are in `examples/providers/` and the guide is `docs/PLUG-IN-ANY-MACHINE.md` (#2917).
- Opt-in wait timer: with `[sessions] wait_timeout = "5m"` (at least 1m), or per session with `agent-deck session set <id> wait-timeout 5m` or the "Wait timer" row in Edit Session, a session that has shown the same question for the whole timeout, with nobody attached, gets one Enter on the `(Recommended)` option. It only answers a plain single-choice Claude question with exactly one recommended row. It never answers a permission, approval or folder-trust prompt, a login screen, or a question about deleting, pushing, deploying or other outward actions. Every choice is logged. Off by default (#2914).
- A default Claude account for new sessions: `[claude] default_account = "<slot>"`, or Settings (`S`) → Claude → "Default account". The New Session dialog starts on it, and `add` and `launch` without `--account` use it too. Changing the default never moves an existing session (#2895, #2912; thanks @godlen4332 for the suggestion).
- `agent-deck ask secret|choice|text` lets a session ask you through a dialog (the TUI, or a hidden prompt in your terminal). A secret goes straight to the host's secret store; the asking agent only sees that it was stored, cancelled or timed out. The value never reaches the transcript, logs, pane or command line. See docs/ask.md (#2909).

### Security

- Builds use Go 1.26.10, which fixes GO-2026-6809 (crypto/x509 in the Go standard library did not refuse certain intermediate certificates that are no longer trusted) (#2906).
- On new installs, three defaults are now safe: `[claude] dangerous_mode` is off, so Claude asks before running tools; folder trust is granted only for folders agent-deck made (worktrees, its own data folders, conductors) and folders in `[security] trusted_folders` or started with `--trust-folder`; and a relative `env_file` in an untrusted project is skipped with a warning instead of being run. Existing installs keep their current behaviour (see Upgrading) (#2915).

### Changes

- New Session dialog: Enter creates the session from any row, with the defaults filled in. This reverses the earlier default, where Enter walked to the next field. An empty name becomes the folder name, made unique (`billing-api`, `billing-api-2`, ...). If a required field is wrong, Enter moves to it and says why. Set `[ui] new_session_enter_advances = true` to keep the old walk. Ctrl+S creates in both modes, and remote creates still need a name (#2910).
- On a new install, `launch` into a folder that is not trusted prints a note on stderr, and `--json` adds a `FOLDER_NOT_TRUSTED` warning. `--trust-folder` edits config.toml in place and keeps your comments and layout (#2915).

### Fixes

- `session switch-account` and `session restart` run from inside the session they target no longer kill themselves partway. The command hands the work to a detached copy of itself, prints where it logs, and exits (#2897, #2907; thanks @bautrey for the report).
- A Codex child that ends its turn with the done line now sends its parent a "finished" record, as a Claude child does (#2899, #2905; thanks @sakost for the report).
- A parent supervising a pi child is told after every run, not only the first (#2827; thanks @fpmx3bp).
- Under load, account-switch settle waits up to 3 seconds for a half-drawn folder-trust prompt to finish drawing instead of stopping. Nothing is pressed until the whole dialog is on screen (#2893, #2904).

### Under the hood

- One agent-deck skill: the fleet, session-share, retro, repro, recall and contributor skills are folded into `skills/agent-deck` (#2889). The skill gets deterministic evals that need no model, plus a check that every command and flag it names exists (#2916).
- Skill reference fixes: a `web --open` flag that does not exist, unclosed code blocks in the config reference, and other stale claims, now pinned by tests (#2902; thanks @kickinrad).
- Stale `.claude` plans and slash commands are removed from the repo (#2901; thanks @jonnocraig). Unreachable internal helpers are removed (#2903; thanks @jennings).
- The comms matrix test driver's pause read has a deadline, so a silent driver can no longer hang a run (#2824; thanks @fpmx3bp).
- The website counts pageviews with a cookieless snippet that is skipped when Do Not Track or Global Privacy Control is set; TELEMETRY.md has a "Website" section (#2911).
- Dependency updates: charmbracelet/x/vt, klauspost/compress, golang.org/x/net, google.golang.org/api and goreleaser-action (#2820, #2821).

### Upgrading

- Existing installs keep their values. The first terminal or TUI start after the update writes `dangerous_mode = true` under `[claude]` and `auto_trust_folders = true` under `[security]` into config.toml once, only for keys you have not set, keeps the old file as `config.toml.bak`, and prints a one-time notice that says how to turn them off. Daemons, hooks and scripts never edit config.toml. The safe defaults apply to new installs only.
- On a new install, Claude asks before running tools unless you set `dangerous_mode = true`, and tools ask before trusting a folder unless you add it to `[security] trusted_folders` or pass `--trust-folder`.
- If you are used to Enter moving through the New Session dialog, set `[ui] new_session_enter_advances = true`.

### Known issues

- govulncheck still lists GO-2026-5932 as informational: it is in x/crypto/openpgp, which agent-deck does not import.
- `remote list --json` prints plain text when no remotes are configured (#2920).
- Optional follow-ups: New Session name preview and mistyped-path hints after the Enter change (#2913), and sandbox provider follow-ups (#2918).

## [1.16.33] - 2026-10-24

### Highlights

- Report a problem without leaving agent-deck: `agent-deck feedback bug|idea`, or `Z` in the TUI. You see the full scrubbed issue before anything is sent (see New features).
- Hand one session to another as a reference: `agent-deck session ref <source> <target>`, or `alt+l` in the TUI (see New features).
- Idle Claude and Codex sessions move onto a newly installed CLI build by themselves and keep their conversation (see New features).
- Switching a session's Claude account no longer needs a person afterwards (see New features).
- Security hardening for shared machines and chat bridges: the Slack bridge needs an allow-list, webhook watchers use signed requests, and state files, sockets and env secrets are private to your user. Read Upgrading before you update (see Security).
- Many fixes for false parent alerts around restarts and stops, the TUI attach leak, mouse and keyboard input, and remotes; thanks to the community contributors named below (see Fixes).

### New features

- `agent-deck feedback bug|idea` and the TUI key `Z` (rebindable as `report_problem`) build a GitHub issue from the same sections as the bug and feature forms. They add the version, OS, terminal and tool, and for a bug the last 40 lines of `debug.log`. The home directory, tokens, emails, IP and MAC addresses, and remote and ssh host names and logins are scrubbed before you see the text. Nothing is filed until you say yes. With `gh` logged in the issue is filed with `gh issue create`; otherwise a prefilled issue page opens and you press Submit. Plain `agent-deck feedback` keeps the rating flow (#2887).
- `agent-deck session ref <source> <target>` and `alt+l` in the TUI type one line into the target session's composer. The line names the source session, the command to read its output and its transcript path when known. It is never sent: you read it and press Enter. It is refused for the same session, sessions in different profiles, remote sessions, or a target that is not running or shows a menu. `--print` only prints the line (#2882).
- Opt-in local timings: with `AGENTDECK_TIMINGS=1` or `[logs] timings = true`, agent-deck appends one JSON line per finished operation to `timings.jsonl` in the cache directory (name, duration, failed, no content; rotated at 8 MB). `agent-deck perf [--json] [--since]` prints count, p50, p95 and max per operation. Off by default. Telemetry is not touched (#2883).
- Every session now gets the identity block. SSH remote and Docker sandbox sessions carry it in the launch command (the remote needs bash). opencode gets it through `OPENCODE_CONFIG_CONTENT` and copilot through `COPILOT_CUSTOM_INSTRUCTIONS_DIRS`, without overwriting your own values. `--no-identity`, `[launch] inject_identity = false` and `context_level = "none"` still win. `session primer --json` gains a `delivery` field (#2875).
- Idle sessions restart onto a newer Claude Code or Codex build once it is installed. Only a local session idle at an empty prompt for 5 minutes is restarted, and it resumes its conversation. Busy, attached, drafting and waiting-on-a-timer sessions are never touched, and conductors only when they opt in. The parent gets one info line, not a false "finished" alert; a resume that crashes or does not reach its prompt within 2 minutes is reported. Turn it off with `[sessions] auto_refresh_idle_builds = false` (#2787, #2793, #2802).
- Switching a session's Claude account settles on its own: after the restart agent-deck answers the folder-trust prompt for the session's own project (and the first-start screens), checks plugins and MCP servers, sends the continue message and verifies the account. Any other prompt or menu stops it with no key sent. `--no-settle` skips this and `agent-deck session switch-settle` runs it by itself. A switch whose session did come up on the new account despite a start error is kept with a warning, and every failed switch prints a one-line reason on stderr (#2778, #2816).
- In a remote attach, Ctrl+V with an image on your local clipboard uploads it and types its path into the remote Claude or Gemini composer. Anywhere else Ctrl+V works as before. Turn it off with `[remote] paste_images = false` (#2775, #2870).
- A TUI attached to a session now says when an update is installed (`detach to restart`) and restarts on the next detach. `[updates] auto_restart` turns this off too (#2857).
- Over plain ssh, a Ctrl+V with no image on that host shows one hint: attach from agent-deck on your own machine to paste an image (#2857).
- `[remotes.<name>] require_same_profile = true` keeps remote talkback inside the remote's profile, so on a host shared by several tenants one tenant's events cannot reach another tenant's conductor. Off by default (#2831, #2886; thanks @jwr456 for the report and @Myasir92 for the fix).

### Security

- Slack bridge: an empty or missing `allowed_user_ids` now refuses every Slack user, unless `allow_all_users = true`. Other workspaces, bot and integration mentions, and events without a user ID are ignored. A refused user gets one reply with their member ID and the config line to add, the bridge warns at start, and `conductor setup` asks for member IDs (#2884).
- Webhook watchers: `watcher create webhook` generates a shared secret. Signed requests carry `X-Webhook-Timestamp` and an HMAC-SHA256 of the timestamp, sender and body (5-minute window; a replay is refused). The plain token is accepted only on loopback. Browser requests with an `Origin` header get 403. A `watcher.toml` that does not parse now stops that watcher instead of running it with defaults (#2884).
- `agent-deck openclaw` no longer sends the gateway password over plain `ws://` to a host that is not loopback or tailnet, unless you pass `--insecure` or set `allow_insecure = true` (#2884).
- ntfy and slack watchers can use an access token, take `--server` and `--random-topic`, and warn on a public topic that is easy to guess. Chat messages starting with "-" are delivered as text, not read as flags. The Gemini key goes in a header instead of the URL. `conductor setup` installs the bridge's Python packages at pinned versions (#2884).
- On machines several people log in to: project MCP configs are written 0600 and untracked ones are added to `.git/info/exclude`; SSH ControlMaster sockets live in a per-user `/tmp/agent-deck-ssh-<uid>`; the MCP pool uses only your own sockets; inline env values for local sessions go through a private file instead of the command line, and restart logs show `KEY=***`; state directories are 0700 and files 0600 (#2885).
- Launch commands shell-quote paths, session ids, model and agent names, instance ids and env_file paths, so a value with quotes, `;` or `$(...)` can no longer run extra commands. Each folder-trust grant agent-deck makes for you is logged as `folder_trust_granted`. Ordinary values give the same commands as before (#2876).
- A state database records the profile it belongs to. agent-deck refuses to open another profile's store for writing (for example a `state.db` copied into another profile's directory) instead of mixing two profiles' sessions; read-only views only warn. Hook bindings, last-access times, session links and `session set <id> tool-session-id` now write to the profile the session came from (#2786).
- The events log directory is 0700 and its files 0600, and older logs are tightened (#2761).
- Code scanning fixes: spawn-guard file paths are validated, and logged ids and errors go through the log sanitizer (#2891, #2892). A dev-only test dependency (vite) is updated for three advisories (#2829).

### Fixes

- The TUI no longer leaks one kqueue or epoll descriptor each time you attach and come back, which could end in "too many open files" after days of use (#2692, #2815).
- Keys typed right after Enter reach the attached session instead of the TUI, and Ctrl+Q works from the first byte of an attach (#2856).
- Scrolling with the mouse wheel on the classic dashboard no longer moves the sessions/preview divider by itself (#2826, #2858; thanks @cherninely for the report, root cause and regression test).
- New plain shell sessions no longer show a long typed `export AGENTDECK_*=...` line; the variables are set when the shell starts (tmux 3.2 or later) (#2817, #2842).
- A send to a busy Claude session that already has queued input is queued instead of refused (#2847).
- A send to a Codex session that the running turn took in no longer blocks every later send (#2836, #2877; thanks @jwiegley for the report, the diagnosis and the fix this follows).
- `session stop` no longer fails with `stale concurrent Status conflict` and leaves the row at error when another process samples the dead pane during the stop. The TUI close and archive and the web stop had the same fix (#2850, #2874).
- Stopping a child that was stopped and started before no longer sends its parent an urgent error (#2853, #2888; thanks @kickinrad for the precise repro).
- A parent is told when an idle child's process dies, and an idle restart sends its "refreshed" line even when the boot was not seen (#2806, #2813, #2846).
- An idle restart or build refresh no longer sends the parent a false urgent error, a false "finished" record or a repeat of the child's last reply; a mid-turn restart and real errors after a restart are still reported (#2792, #2793, #2802, #2866, #2869). An idle auto-compaction no longer sends the parent an empty urgent record (#2857).
- A session queued at its group's `max_concurrent` cap now gets the Claude folder-trust seed when it starts, and its `-m` message is delivered once (#2879; thanks @Myasir92).
- Archived sessions are left out of `agent-deck status`, the TUI header counts and desktop alerts (#2878).
- `inbox drain` and the fleet line say when no notify daemon is running, instead of looking like nothing finished (#2834, #2863; thanks @tarekrached for the report).
- Remote commands to a long `user@host` no longer fail with exit 255: the ssh ControlPath uses a fixed-length `%C` name (#2837, #2849; thanks @tarekrached for the report and the fix).
- Remotes: timed-out or interrupted ssh commands no longer leave processes behind (#2764). The TUI backs off a slow or failing remote host; Ctrl+R and `session focus --remote` clear the wait (#2763, #2771, #2773). A remote session's preview shows the bottom of the pane again (#2766). `remote attach` and `rename` look up only the one session (#2768).
- Transcripts are found under the session's own Claude config directory (#2769, #2772), and after an account switch the readers follow the copy the live Claude writes, so limit-guard no longer reports a conductor as spinning (#2840).
- Undoing a TUI or web delete keeps the session and its inbox entries; the web server no longer hangs on exit finishing pending deletes (#2761, #2776).
- After an update the notify daemon restarts onto the new build on Linux too, and every install writes one line to `auto-update.log` (#2777).
- opencode2 sessions created in the TUI are recognised as OpenCode and keep the opencode2 label in the list and previews (#2830, #2838; thanks @dtvillafana).
- `inbox drain self`, auto-parent and no-argument session commands find the calling session by its whole tmux name (#2844, #2871).
- The conductor bridge finds a renamed conductor's inbox; `list --json` gains an additive `conductor_name` field (#2867).
- Comms spool entries written in the same millisecond are read in write order (#2823, #2859; thanks @fpmx3bp for the report and @Myasir92 for the fix).
- Data races on tmux session names during a restart are fixed (#2805, #2807, #2808, #2843).
- Costs: "this week" starts on the current Monday (#2810, #2812); events on a boundary date are counted correctly (#2809, #2811); quitting the TUI can no longer panic in the cost watcher (#2851). Thanks @Myasir92.
- Groups: `group create` and `group update` take space-separated flags after the name (#2854). `launch -g`, `session fork -g` and `session move --group` resolve a group like `add -g`, and `add -g` fails on a name shared by several groups instead of picking one (#2839, #2845).
- With `allow_multiple = false`, a second TUI can no longer start next to an idle primary (#2839, #2845).
- Profiles: `profile migrate` can no longer lose a session from both profiles, the registration lock uses the resolved profile, `run-task` resolves the profile like other commands, and `inbox stats --all` stays in your profile (#2851, #2854).
- Your config is kept: Gemini, Cursor and OpenCode MCP configs survive bad or null JSON, and your own Gemini and Cursor hook fields survive hooks install and uninstall (#2851, #2852, #2854).
- Loadout and conductor sessions on their own Claude config root get folder trust there, so they no longer stall on the trust prompt (#2854).
- Non-ASCII text: table cells, path shortening and the settings editor cut on whole characters, and `~` only replaces your real home directory (#2839, #2844, #2851, #2852).
- `--help` and `-h` after any subcommand never run it; `plugin <sub> --help` created the state database (#2779).
- Smaller fixes, many from @Myasir92: macOS network rate with a VPN up, watcher senders matched case-insensitively, `jj` prune keeps live workspaces, the branch picker skips `origin/HEAD`, ntfy and slack watchers reset their backoff, watcher subjects keep valid UTF-8, a stopped HTTP MCP server can start again, web push sends time out after 10 s, the releases-behind count is recounted after an upgrade, POSIX backslash rules in shellwords, unset recall hints disappear, Codex queued inputs that wrap are counted, booting sessions show as `starting`, `POST /api/groups` with an unknown parent returns 404, `plugin attach/detach` follow the CLI JSON contract, statuslines of Claude-compatible custom tools link to their session, global search index writes are serialized, and the edit-paths dialog no longer restarts an agent for unchanged paths (#2839, #2844, #2848, #2851, #2852, #2854).
- A watcher's undelivered events are capped per conductor (1000 or 64 MiB) and refusals are counted in `watcher status`; a failed worktree setup script logs only the tail of its output (#2881).

### Performance

- `agent-deck events publish`, `open` and `browser` take about 13 ms instead of about 1 s. The web menu status pass at 100 sessions drops from 948 ms to 171 ms (#2861).
- Codex discovery reads one `ps` snapshot per status pass, and rows whose tmux session is gone are proven absent from one listing: the web menu at 100 sessions drops from 177 ms to 93 ms (#2880).
- With no tmux server running, the status pass no longer starts a tmux client per stopped session (#2835; thanks @borng).
- The notify daemon reads only new event-log lines and starts about one tmux process per session per pass instead of five (#2770, #2774).
- `list --json` captures all panes with one tmux call per socket (#2762).

### Under the hood

- `session_cmd.go`, `tmux.go`, `instance.go` and `home.go` are split into topic files with no code change; the menu snapshot types move to `internal/menudata`, so the TUI no longer imports the web package (#2864, #2865, #2872).
- Unreachable functions, unbuilt `*_windows.go` files and the unused `internal/profile` package are removed (#2855).
- README checked against the code; new `AGENTS.md` and `docs/architecture.md`; Browser panel docs (#2799, #2873).
- `make release-ready` checks a release candidate before a tag, including the update path end to end (#2785). `scripts/check-fix-has-test.sh` flags fix PRs without a regression test (#2788). The send budget gate moves into `internal/session` (#2825; thanks @fpmx3bp).
- Tests: a guard fails any test that reaches the real home or the host's service managers, many slow tests now take seconds, flaky tests are fixed, and new end-to-end tests cover sends, restarts and status detection (#2780, #2781, #2782, #2783, #2784, #2789, #2790, #2791, #2794, #2795, #2796, #2797, #2798, #2800, #2801, #2803, #2804, #2822, #2841, #2860, #2862, #2868, #2890, #2894; thanks @3rwww1 and @Myasir92).

### Upgrading

- Slack bridge: if your bot stops answering, add `allowed_user_ids = ["<your member ID>"]` under `[conductor.slack]` in config.toml and restart the bridge, or set `allow_all_users = true` to keep it open. There is no automatic fallback to the old open behaviour.
- Webhook watchers: one without a secret keeps working on `127.0.0.1` with a startup warning. One bound to another address without a secret no longer starts: add `secret = "<openssl rand -hex 32>"` under `[source]` in its `watcher.toml` (chmod 600) or bind it to `127.0.0.1`, then sign requests as documented in documentation/WATCHERS.md. A `watcher.toml` that does not parse now stops that watcher; fix it and run `agent-deck watcher reload`.
- openclaw over plain `ws://` to a non-loopback, non-tailnet host needs `--insecure` or `allow_insecure = true`; existing bridge sessions need `allow_insecure = true`.
- `conductor setup` replaces a bridge Python package you upgraded yourself with its pinned version.
- SSH: control sockets move to `/tmp/agent-deck-ssh-<uid>`, so the first remote command after the upgrade opens one new ssh connection per host; old ones expire on their own.
- The MCP pool ignores old `/tmp/agentdeck-mcp-*.sock` files. A directory-local `.agent-deck/config.toml` owned by another user or writable by others is ignored with a warning. Your state root is tightened to 0700 once, with a notice.
- Each `state.db` is stamped with its profile on first open. If you renamed or copied a profile directory on purpose, the error prints the command that clears the stamp.
- `agent-deck events publish` refuses kind names with capital letters (exit 2); rename a kind such as `macapp.myPlugin` to `macapp.myplugin`.
- Idle build refresh is on by default; set `[sessions] auto_refresh_idle_builds = false` to keep sessions on the build they started with.
- A TUI, web or MCP restart now counts as a fresh start, so a plain `session restart` within 60 seconds of one is skipped unless you pass `--force`.
- `status --json` leaves archived sessions out, so its total can be lower than the row count of `list --json`.

### Known issues

- Security: this release is built with Go 1.26.9, which is affected by GO-2026-6809 (the Go standard library's crypto/x509 does not yet refuse certain intermediate certificates that are no longer trusted; agent-deck reaches the affected code when it verifies TLS certificates). Systems with up-to-date root stores are not affected in practice. A follow-up release built with Go 1.26.10 fixes it.
- Under heavy load, the account-switch settle can stop at a half-drawn folder-trust prompt. It fails safe: no key is sent, and you answer the prompt yourself (#2893).

## [1.16.30] - 2026-10-18

### Highlights

- Run Claude slash commands such as `/model` or `/compact` on a Claude session safely with `agent-deck session command`, or from a conductor chat with `/cmd <session> <command>` (see Sessions).
- Opt-in browser for agents: sessions can open and read pages in the Mac app's Browser panel with `agent-deck browser`. It is off by default; turn it on with `agent-deck config set browser.enabled true` and `agent-deck config set macapp.plugins true --yes` (see macOS app).
- `agent-deck session focus --remote <name> <id>` jumps the running TUI to a session on a remote (see Sessions).
- New Triggers view: `agent-deck triggers` and `alt+t` in the TUI show what wakes each session and whether it is healthy, with mute and run now (see Triggers).
- Web terminal: Cmd-click (Ctrl-click) opens links in sessions that capture the mouse, and `file://` links under `[web] file_link_roots` open the file through the deck, also from a phone (see Web and Fixes).
- OpenCode 2.x sessions show running while their sub-agents work (see Status).
- Model pickers stay current: OpenCode's list comes from the installed CLI, and `[models.<tool>]` pins or extends the list for Claude, Codex, Gemini and OpenCode (see Models).
- Watchers pick up changes live without a restart and use the same profile as every other command, and a remote's TUI link follows the profile the remote serves; thanks @AndreIntelas (see Watchers and Remotes).
- Cost budgets can now be enforced: `[costs.budgets] enforce = true` stops agent sends once a limit is spent (see Costs).
- Security: project MCP config links that leave the project are refused, text from gateways and session titles is cleaned of terminal escapes, and code scanning and Dependabot show no open alerts at release (see Security and toolchain).

### Security and toolchain

- agent-deck no longer writes your MCP definitions through a project's MCP config symlink that points outside the project. A cloned repository could ship `.mcp.json` (or `.cursor/mcp.json`, a `.cursor` directory link, or `opencode.json`) as a link to a file elsewhere, such as `~/.claude.json`, and the next session start or MCP change replaced that file with your MCP definitions, env values included; a dangling link created a file outside the project. Such a link is now refused, also when the outside file already holds the same content, and a dangling link (such as a `.cursor` directory link) is refused before anything is created. The error names the link and its target and says that `manage_mcp_json = false` in config.toml stops agent-deck writing project MCP config files. Links that stay inside the project still work. The plugin pin refresh no longer writes through a fixed `<file>.tmp` name, and the `.mcp.json` lock file is checked too. Config files in your home directory (`~/.claude.json`, `~/.cursor/mcp.json`) still follow links as before (#2737, #2742, #2749, #2757).
- `openclaw` commands drop control characters from text the gateway sends before printing it: rejection codes and messages, close reasons and other connect, list and send errors, and the channel and agent names shown by `openclaw status` and `openclaw list`. A hostile gateway can no longer send terminal escape sequences (such as a clipboard write) through them (#2735).
- Session titles drop control characters and Unicode bidi formatting characters wherever they are set or loaded: agent names stored by `openclaw sync`, CLI, web and TUI renames, Claude title sync, titles and groups from a remote's session list, and titles already stored by an earlier sync. Two titles that differ only in such characters now count as the same title. The tmux status line escapes `#` in the title and the project folder name, so a title or a cloned folder named like `#(cmd)` no longer runs that command on every status refresh. The bridge TUI cleans chat and history text, errors, agent names and the server version before showing them. JSON output is unchanged (#2741).
- A stored Claude session ID that contains a path separator, `..` or a glob character (`*`, `?`, `[`) no longer finds a transcript outside the Claude projects directory or another session's transcript; such an ID finds nothing. Plain IDs set by hand with `session set <id> claude-session-id` still work (#2730).

### Updates

- A local build (`<version>+local...`) is now offered the published release of the same version, so `update --check`, the auto-install and the releases-behind count move a machine running `1.16.29+local.<date>.<sha>` onto v1.16.29 or later instead of keeping the local build. Other build metadata (such as `+build.5`) still counts as the same version, and release candidate ordering is unchanged (#2710, #2711).
- `update`, `update --check`, `doctor` and the TUI's "restarted into" notice warn when an older `agent-deck` earlier on PATH (for example a `/usr/local/bin/agent-deck` link to an old build in front of `~/.local/bin`) keeps your shells, hooks and scripts on the old release. The warning names the copy, both versions and the fix: the `rm` command (with `sudo` when needed) or an `export PATH=...` line, or the package manager for a Homebrew, Nix, asdf, mise, snap or `/usr/bin` copy. agent-deck never removes the copy itself. `update --check --json` and `doctor --json` list such copies under `shadowed_by` (empty when PATH is clean). `update --unattended` does not check (#2725).

### Models

- OpenCode's model list comes from the installed CLI (`opencode models`, no prompt, about 3s timeout, cached per binary for up to a day and probed again after a CLI upgrade), merged in front of the built-in list, so new models show up in the TUI and web pickers and `launch -capabilities --json` without an Agent Deck release. A failure keeps the built-in list. `[models.<tool>] list = [...]` pins a tool's suggestions and `[models.<tool>] extra = [...]` adds IDs in front, for `claude`, `codex`, `gemini` and `opencode` (#2664, #2714, reported by @koenzhao).

### Sessions

- Restarting a Hermes entry resumes that entry's own conversation more reliably. The hook handler now records the conversation each entry's own turns report, so restart no longer depends on the TUI having sampled the right moment of a turn. `session start` and the web Start button resume the same conversation a restart would. A delegated subagent's conversation is never recorded, and neither is one from a nested `hermes` running outside the entry's directories. A fresh restart forgets the record, and a late hook from the old process can no longer bring it back. After `/new`, every later restart keeps the new conversation, and sandboxed entries resume the same way. Entries with nothing recorded behave as in 1.16.29 (#2582, #2722, #2745, #2760, reported by @renky).
- `agent-deck session focus --remote <name> <id> [--attach]` moves the running TUI to a session on a remote: the cursor lands on its row under Remotes, folded headers and filters that hide it open, and `--attach` opens it the way Enter does. Nothing local is created. An unknown remote exits 2 and changes nothing (#2704, #2715).
- `agent-deck session command <session> "/<command> [args]"` runs a Claude Code slash command (`/model`, `/compact`, `/clear`, `/exit`, or any other command or skill) in a Claude session and checks that it ran. Use it instead of `session send`, which presses Enter without looking at Claude's autocomplete picker and can run a different entry. It types nothing unless the composer is empty and the agent idle (`--wait-idle 60s` waits for that), never accepts a ghost suggestion or another picker entry, leaves a dialog it did not open alone, and reads the outcome from the pane: `/model` checks the model Claude reports, `/compact` the Compacted notice, `/exit` stops the session. `/model <id>` switches that session only: it picks the model in Claude's picker with "use this session only" and never changes the default model for new sessions, and it fails with `default_changed` if the saved default changes to the requested model anyway. It takes aliases (`haiku`, `sonnet`, `opus`, `default`, with or without `[1m]`) and full ids; a model that is not in the picker fails with `unknown_model` and lists the entries, and a bare `/model` is an argument error. A switched model is kept as the session's model, so restart and fork use it; `/model default` clears it. `/login` and `/logout` are refused, and only Claude sessions are supported for now. `--json` prints the result, with a `code` on failure (an unknown session exits 2); `--dry-run` types nothing; `--background` runs it detached, which a session needs when it targets itself. `agent-deck session commands [session]` lists the built-in, user, project and plugin commands and skills a session can run, without typing anything. Conductors get a `/cmd <session> <slash command>` quick command (and `/cmd <session> what can I run`) that uses it and replies with one line, so you can switch a session's model or compact it from Telegram or Slack; on those channels send it as `cmd ...` without the leading slash (#2734, #2736).
- Claude-family sessions (`claude` and custom tools that wrap it) that agent-deck launches get one more line in their identity block, telling them to fan out independent steps instead of doing them one by one. Other tools do not get it. `[launch] fanout_hint = false` (also `config set launch.fanout_hint false`) leaves it out, and `--no-identity` or `context_level = "none"` still write no block. It applies on the next start or restart (#2719).

### Remotes

- A remote set up without a profile (or with `default`) whose host selects another profile through `default_profile` or `AGENTDECK_PROFILE` pushes session changes to the TUI within a few seconds again, instead of only at the next 15-second fetch: `remote-agent` now watches the state DB of the profile it serves. If the host's `default_profile` changes while the TUI is connected, the link reconnects within about 5 seconds and follows the new profile. Remotes with an explicit profile are unchanged (#2755, #2756, thanks @AndreIntelas).

### Costs

- `[costs.budgets] enforce = true` (also `config set costs.budgets.enforce true`) turns the existing budget limits into a gate; without it they stay display-only. With it on, once a session's, its exact group's or the global daily, weekly or monthly limit is spent, agent sends and wakes are refused before anything is typed or queued: `session send` (and so goal nudges, conductor heartbeats and inbox wakes), `--queue` and queued sends, `launch -m` (nothing is created), `session start -m`, the "continue" after an MCP restart, and the TUI's heartbeat and watcher health alerts. A refusal exits 1 with `budget exceeded`, or `code: "BUDGET_EXCEEDED"` and `resets_at` under `--json`; at 80% there is a note on stderr. Messages people send through the chat bridges and the web Command Center are never blocked, and `--ignore-budget` on `session send`, `session start -m` and `launch -m` sends anyway. A group limit counts only sessions in exactly that group (#2727).
- Cost totals no longer count a Claude reply more than once. Claude writes one reply as several transcript records with the same usage, and the transcript import stored a cost row for each, while the Stop hook stored another copy of the last one. Both now record one row per reply. On first start, agent-deck removes the Stop hook copies stored next to an import row for the same turn (same session, model and token counts, within minutes); rows stored per record by earlier versions are folded the next time a transcript is imported, and `agent-deck costs sync` folds them for existing Claude sessions now. The TUI's clear-on-compact heartbeat, when a budget refuses it, is tried again once the budget allows (#2727, #2758).

### Goals

- The goal skill has opt-in progress controls; goals that do not set them run exactly as before. `no_progress_cap: N` waits twice as long before each wake of a worker that makes no progress, and after N such wakes runs `done_cmd` once more; if it still fails, the goal escalates with the worker left running (or stops the worker with `no_progress_action: "stop"`). `worktree_progress: true` counts changes in the worktree as progress, so a worker that edits files without writing receipts is not woken. `worktree_gate: true` skips rerunning `done_cmd` while the worktree is unchanged since it last failed. `goal.sh` takes them as `NO_PROGRESS_CAP`, `NO_PROGRESS_ACTION`, `NO_PROGRESS_BACKOFF_BASE_SECONDS`, `WORKTREE_PROGRESS` and `WORKTREE_GATE`, all off by default. See `skills/agent-deck/references/goal.md` (#2718).
- Goals take run budgets: `goal.sh --max-tokens`, `--max-turns` and `--max-minutes`, with defaults from `[costs.run_budget]` (`0` is no cap). Token counts leave out cache reads. When an enforced daily, weekly or monthly budget refuses a goal's nudge, the goal pauses until the budget resets, with the worker left running and only `done_cmd` checked meanwhile; a spent session budget ends the goal as failed and stops the worker. `max_cycles: 0` now means no cap (#2727).

### Conductors and inbox

- Conductors and launched children are told that a message needing nothing (a plain "ok", "thanks" or a status ping that changes nothing) gets no reply; a `[HEARTBEAT]` still does. Unedited conductor instruction files from v1.16.25 through v1.16.29 are updated in place, including the new `/cmd` row (see Sessions); edited ones are left alone (#2721, #2734, #2754).
- An inbox notice about a child's finished turn is withdrawn once the parent has read that turn's final reply with a plain `agent-deck session output <child>` after the turn ended: it no longer wakes the parent, blocks its Stop, or shows in a digest or the heartbeat count, and `inbox drain` says on stderr what it withdrew. Reads with `-q`, `--json`, `--copy`, `--pane` or a `--max-tokens` cut, reads during the turn, questions, errors and replies that were still in progress are never withdrawn. `inbox stats` counts `wakeups_withdrawn` and `records_withdrawn`. The conductor's own result reads now use plain `session output`, so they count (#2721, #2754).

### Status

- A finished Claude session with a leftover `run_in_background` shell (a dev server, a `tail -f`) no longer shows as running for hours. The shell counter in Claude's footer keeps a session running only while the transcript shows a recent background Bash launch, within `[status] background_shell_hold` (default `"3m"`); after that the session reads as waiting. A mixed counter with a monitor still reads as watching. `"0"` restores the old rule. A build started in the background that runs longer than the hold shows as waiting while it still runs, so raise the hold if that matters (#2733).
- An OpenCode 2.x session shows running while any of its sub-agents (and their sub-agents) is still working, and waiting once all of them are idle, as OpenCode 1.x sessions already did (#2511, #2716, reported by @3rwww1).

### Watchers

- Without `-p`, the `watcher` commands now use the same profile as every other command: `AGENTDECK_PROFILE`, then the profile inferred from `CLAUDE_CONFIG_DIR`, then `default_profile`. Before, they always used the `default` profile, so with any of those set a watcher was written to `default` and the selected profile's engine never ran it. Such a watcher now shows only with `-p default`. To move one: `agent-deck -p default watcher list` to find it, `agent-deck -p default watcher stop <name>`, move its `watcher.toml` aside, run the same `watcher create` again without `-p`, copy any hand edits back into the new `watcher.toml`, then `watcher start <name>`. The stopped row stays in `default`. `watcher help`, `install-skill`, `import` and `routes` touch no profile state and do not resolve the profile (#2740, #2746, #2753, thanks @AndreIntelas).
- A running watcher engine picks up changes within about 5 seconds without a restart: a watcher started, stopped or deleted from the CLI or TUI gains or loses its adapter (a stopped webhook frees its port), a changed `[source]` table in `watcher.toml` restarts only that watcher, and a changed `clients.json` swaps the routes. Other watchers are not touched. A file that does not parse leaves things as they were and is reported. `agent-deck watcher reload [--json] [--timeout 15s]` asks for a pass now, prints what changed and also retries watchers that failed to start; it exits 1 when something failed or the engine did not answer. The `[watcher]` table in config.toml is still read only at engine start (#2739, #2744, reported by @AndreIntelas).

### Triggers

- `agent-deck triggers` lists what wakes each session: launchd jobs and systemd user units that call agent-deck, heartbeats, chat bridges, watchers and other sessions, grouped by host, with what each one wakes, how often, its last fire, its health (`ok`, `failing`, `dead-target` when the target names no session, `never-fired`, or `unknown` for a remote that cannot answer) and how often it repeats itself. Filter with `--session`, `--host <remote>|all`, `--kind`, `--health problems` and `--all`; `--json` for scripts. `triggers mute <id> [--for 24h]` and `unmute` stop a trigger's sends reaching the pane without touching the host job (agent-deck never pauses launchd or systemd jobs), `triggers run <id>` starts a scanned unit once, `triggers fires <id>` shows recent fires and `triggers scan` rescans. In the TUI, `alt+t` opens the Triggers panel, or "What wakes <session>" on a session row, and rows show a `⚡N` badge, red when a trigger is failing. `session send --source <name>` (or `AGENTDECK_SOURCE`) tags a send; without it the sender is inferred from launchd, systemd, cron or ssh, and agent-deck's own heartbeats, chat bridges and command center tag themselves. Fires are kept for 7 days and store only a cleaned, redacted first line of the message (#2702, #2738).

### macOS app

- When `[macapp] plugins` is off, `limits` and `events publish` (and `events publish --help`) name the exact command that turns it on (`agent-deck config set macapp.plugins true --yes`), and `--json` errors carry a `hint` the app can show as a consent prompt. For `remote <name> limits` the hint says to run it on that remote, and its JSON carries `remote`, `remote_host` and `remote_argv` instead of `argv`. `config set macapp.plugins true` now asks `[y/N]` in a terminal; declining, or running without a terminal or with `--json` and no `--yes`, exits 2 (`CONSENT_REQUIRED` in JSON) and leaves config.toml unchanged. No consent is needed when plugins is already on, or to turn it off (#2732, #2748).
- The Mac app's own reply frames (`macapp.browser.response` and `macapp.app.focus`, besides `macapp.open` and `macapp.open.ack` as before) can be published without `[macapp] plugins`; `macapp.browser.request` still needs it. `events follow` and `events publish` take `--profile <name>` to use another existing profile's log; an unknown name or a path is refused. `remote <name> events publish` sends one of those reply kinds to a remote with the payload on stdin, capped at 2 MiB, and the remote accepts it only for one of its own sessions; a remote on an older release reports `unsupported remote command "events publish"`. `events publish --data-file` refuses payloads over 2 MiB. Every way a session is deleted (`remove`, `session remove`, `worktree finish`, `conductor teardown`, TUI and web delete) now publishes `macapp.session.closed`, and moving a session to another profile publishes it on the old profile with `reason: "moved"` (#2726).
- `agent-deck open` takes `--wait <duration>` to bound the wait for the app's answer (default 3s as before, at most 2m; `--wait 0` reports Queued at once) and `--browser-profile <name>` to pick a Browser panel profile in the app (a plain name of up to 64 characters). Each request carries a random `request_id` the app can use to drop a repeat (#2728).
- Agents can drive their own tabs in the Mac app's Browser panel with `agent-deck browser open|tabs|close|click|type|read|shot`, for local sessions and sessions on a remote, through the session's events log (no new socket). It is off by default and needs two settings: `agent-deck config set browser.enabled true` (or `agent-deck config set profiles.<name>.browser.enabled true` for one profile, which overrides the global value either way) and `[macapp] plugins = true` (`agent-deck config set macapp.plugins true --yes`). While `browser.enabled` is off, `browser` and any `events publish --kind macapp.browser.request` exit 2 (`BROWSER_DISABLED` with `--json`) and name the setting. Other exit codes: 0 ok, 1 error, 3 app not connected, 4 the owner is driving the browser. Page text, titles and URLs are cleaned of control and bidi characters before printing, and large results (page text, screenshots) pass through a private file instead of the log. On a host the app reaches as a remote, `browser open` and `open` refuse loopback, private, link-local, tailnet and other internal addresses before sending anything; the Mac app enforces its own address policy. Neither setting protects against an agent on the same host, which controls its own config; see `docs/macapp-browser.md`. `open` and `browser` find the calling session from its tmux session when `--session` and `$AGENTDECK_INSTANCE_ID` are unset (#2729).

### Web

- With `[web] file_link_roots = ["~/projects", ...]`, a `file://` link in the web terminal under one of those directories opens the file in a new tab through the deck, with the usual token login, so it works from a phone too. Images are shown, other text (HTML and SVG included) is shown as plain text, and anything else downloads; only regular files up to 32 MiB inside a root can be read, symlinks that lead out are refused, and `/` or your home directory is not accepted as a root. Without roots (the default), outside them, or for a link naming another host, the click still copies the path. `agent-deck file read <path>` and `agent-deck file roots` (also through `remote <name>`) apply the same rules, and the Settings drawer lists the roots (#2676, #2717, reported by @bautrey).

### Fixes

- Web: Cmd-click (Ctrl-click on Linux and Windows) opens a terminal link in a session that captures the mouse, such as tmux with `mouse on` or a fullscreen agent, where a plain click went to the app. The link opens on release through the usual confirm and trusted domains check, and dragging off cancels. A `file://` link no longer opens a blank tab: it copies the path and shows a toast, unless it is under `[web] file_link_roots` (see Web). Other non-web links (`javascript:`, `data:`, `vscode:`, `mailto:`) open nothing and show a toast. Plain clicks, Option-drag selection and touch scrolling are unchanged (#2675, #2676, #2713, reported by @bautrey).
- A sub-session row no longer shows a `▾N` fold badge or takes `Tab`, `l`, `→` and `h` for a fold that hid nothing, so those keys work on it again. Parent rows are unchanged (#2723).
- The TUI no longer crashes on a very narrow preview pane (9 to 12 columns, such as a remote group row). Dialog hints, paths, cost dashboard titles, MCP names, badges and remote titles are cut by display width, so non-ASCII text is no longer split mid-character. A TUI that crashes or is killed by a signal now turns mouse reporting and the other terminal modes off, so the shell is usable afterwards (#2720).
- On macOS an idle TUI no longer uses most of a CPU core rereading every file in the shared hooks directory four times a second; it skips directories that have not changed. Linux is unaffected (#2731).
- Text sent to a session that ends in `;` keeps the `;`; tmux took it as a command separator and dropped it (#2734).

### Upgrading

- On a host the Mac app reaches as a remote, `agent-deck open` now refuses loopback, private, link-local, tailnet and other internal addresses.
- Cost totals for Claude sessions can go down after the upgrade, as duplicate rows are removed; run `agent-deck costs sync` to fold older rows at once.
- Project MCP configs: a project `.mcp.json`, `.cursor/mcp.json` or `opencode.json` that is a symlink to a file outside the project (for example a monorepo `pkg/.mcp.json -> ../.mcp.json`, or a dotfiles link) is now refused instead of written. `add --mcp` and `launch` fail with the error, the TUI and web MCP dialogs show it, and a restart starts the session without the MCP change. Replace the link with a real file or a link inside the project, or set `manage_mcp_json = false`.
- Scripts that run `config set macapp.plugins true` without a terminal must add `--yes`. A declined prompt now exits 2.
- Local builds: a machine on a `+local` build of a version now auto-updates to the published release of that same version when auto-install is on.
- Watchers created without `-p` while `AGENTDECK_PROFILE`, `CLAUDE_CONFIG_DIR` or `default_profile` selected another profile were stored in `default` and now show only with `-p default`; see Watchers for how to move one.
- Claude-family sessions get the fan-out line in their identity block on their next start or restart; set `[launch] fanout_hint = false` to keep the old block.
- Goal files with `max_cycles: 0` now run with no cycle cap instead of failing at once.
- `events publish --data-file` refuses payloads over 2 MiB.

Thanks to @AndreIntelas for the watcher and remote-agent profile fixes, to @Totopo27 (Luis Araya), whose #2759 was a correct fix for the same remote-agent profile issue (#2755) written in parallel and closed only because the reporter's own PR (#2756) landed first, and to @koenzhao, @bautrey, @renky, @3rwww1 and @AndreIntelas for their reports.

## [1.16.29] - 2026-10-18

### Security and toolchain

- Dependency updates: `golang.org/x/crypto` v0.58.0, `golang.org/x/sys` v0.49.0, `golang.org/x/term` v0.47.0, `golang.org/x/sync` v0.24.0, `google.golang.org/api` v0.301.0, `charmbracelet/x/ansi` v0.11.9 and `go-runewidth` v0.0.31 (#2672, thanks @dependabot).

### Sending

- A Claude prompt suggestion (the dim predicted next message Claude can show in an empty input box) now counts as an empty input box. Automated sends, queued sends, watcher dispatches and the conductor recovery turn reach an idle Claude session that shows one, instead of failing with `composer_blocked`. agent-deck never presses a bare Enter, Tab or Right at a suggestion, so it can no longer submit or accept text nobody wrote; when the suggestion is still painted after typing, Enter waits until the typed message has replaced it. A send whose own message is still sitting unsent in the input box still gets the recovery Enter (#2651).
- Sessions launched with a parent (workers, a conductor's children) start Claude with prompt suggestions off (`CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false`), on start, restart, resume, the first start of a TUI fork with a parent, and a cross-harness switch into Claude. Root sessions are unchanged. Set it with `[launch] prompt_suggestions = "children-off" | "on" | "off"` (default `children-off`, also `config set launch.prompt_suggestions`), per profile with `[profiles.<name>.claude] prompt_suggestions`, or per session with `session set <id> prompt-suggestions`. Changes apply on the next start or restart (#2651).
- `session send-keys --enter`, `--named-key Enter|Tab|Right` (any spelling tmux accepts, such as `enter`, `C-m` or `^I`) and a `--text` that is only a CR, TAB or cursor-right check a Claude session's input box first. At a prompt suggestion they press Escape once, wait a second, and then refuse with exit 1, `delivery: "composer_blocked"` and `reason: "prompt_suggestion"`; while a turn runs they refuse without pressing Escape. Without a suggestion nothing changes. `--stream` (TUI insert mode) stays unguarded (#2651).
- `session send --require-input-prompt` (the guarded send the macOS app uses) delivers to a busy Claude session whose input box is empty, as a message Claude queues for after the current turn, instead of refusing with `composer_blocked`. A draft or paste marker in the busy input box still refuses with `composer_blocked`, and a menu, picker or permission dialog with `menu_open` (a menu under a running spinner used to report `composer_blocked`). Busy Codex, pi and shell sessions are still refused. `launch -m ... --no-wait` now runs the same pre-send check as a waited launch (#2652).
- `session send --wait --json` to a Claude session over the socket transport no longer times out with "turn identity not established" when the reply has arrived. An idle socket wait returns the next fresh completed reply with `wait_outcome: "observed_not_correlated"` and `verified`, `submitted` and `acknowledged` all false, because a socket message cannot be matched to the turn it caused. Observing the turn and waiting for its reply share the `--timeout` budget. A busy socket wait now prints its one unverified JSON result instead of nothing (#2653, thanks @jaideeppyne, reported by @godlen4332).
- `o` on the session list now opens a message composer above the footer for any running local session, not only Claude sessions, and `Shift+Q` opens it to queue the message for after the current turn. Enter sends, Ctrl+J adds a newline, Esc cancels, and Ctrl+X then E opens the draft in `$VISUAL`/`$EDITOR`. OpenCode 2.x queues through its session API once its session id is detected. Delivery errors are shown instead of only being logged. Remote rows do not open the composer (#2517, thanks @dtvillafana).

### Sessions and accounts

- `session switch-account` works when both accounts' `projects` directories point to the same transcript store: the conversation is already there, so nothing is copied, staged or archived, and the switch fails safely if the store is rebound while it runs. `session set ... account` no longer prints a needless migration warning in that setup. Accounts with separate stores keep the existing checks (#2648, thanks @jaideeppyne, reported by @bautrey).
- A launch with `-p <profile>` from inside a session of another profile no longer runs on the caller's Claude account: the inherited `AGENTDECK_ACCOUNT`, `CLAUDE_CONFIG_DIR` and `CLAUDE_SECURESTORAGE_CONFIG_DIR` are dropped when `-p` differs from the caller's profile, so the new session uses the target profile's Claude directory. `--account` still wins, same-profile launches are unchanged, and status line wrappers keep the original environment and account attribution (#2650, thanks @jaideeppyne, reported by @godlen4332).
- A Codex session that shows Working with collapsed queued questions above the input box (`? 1 question`) reads as running instead of idle, and sends treat it as busy. Queued questions without a live turn still read as idle (#2666, #2667, thanks @007hacky007).
- `session archive <id> --expected-parent <parent-id> --expected-content-version <version>` archives a worker only when it is still the same finished turn: the session must have that parent, be waiting, and its transcript must still have the `content_version` from `session output --json`. A Codex worker's latest turn must be the completed reply with no unsent submission left over, and a Claude worker's last reply must end with a done sentinel. Otherwise it refuses with exit 1 and stops nothing, so automatic cleanup no longer kills a turn that started after the check. Both flags are needed together, and other tools are refused. `session archive` without them is unchanged (#2643, thanks @arnzchen).
- OpenCode 2.x sessions get live status again (running or waiting within about a second of the turn changing) once their OpenCode session id is bound. 2.x has no per-session `--port` server, so agent-deck reads the shared service's URL from `opencode service status`, follows its event stream and counts only the bound session's events; each reconnect re-seeds from the service's list of active sessions, so a turn that ended while the stream was down does not stay running. The service password is read from its own registration file (`$XDG_STATE_HOME/opencode/service.json`) only when that file names the same URL, and only for a loopback URL. OpenCode 1.x, sessions with no bound id, sandboxed and SSH sessions keep their current status path, and `[opencode].disable_sse_status = true` turns the shared stream off too (#2515, thanks @3rwww1).
- `limits`, `list --json` and `status -v` now tell a blocked account (`oauth_org_not_allowed`), a per-model cap and a plain usage limit apart, and they show the wait reason (for example `weekly limit · resets 12pm`). An expired 5h or 7d window is marked `"expired": true` and no longer counts as limit reached, and `limits --json` marks a blocked account and lists the sessions to move, each with a `fix` command. `session set <id> account|model <v> --intended "<reason>"` marks a switch as deliberate (`--intended-for`, default 24h, at most 168h), and `session set <id> intended-switch "<reason>"` marks the current account and model. The mark shows as `intended_switch` in `list --json` and `session show --json` until it expires (#2701).
- OpenCode: `opencode2` is a launcher option in the new, edit and setup dialogs, kept across reload, restart and fork, while the session stays an `opencode` session. 2.x launches set model and agent through the session API, forks can move to a worktree, and MCPs are written to OpenCode's native `mcp.servers` config without touching other settings (#2516, thanks @dtvillafana).
- Forking an OpenCode 2.x session works again. Before, the fork pane died at once because 2.x has no `--fork` flag. The fork goes through the shared service, the new session is bound to the child at once so a restart resumes it, and model and agent overrides (or the `[opencode]` defaults) are applied to the child. A failed fork shows an error and leaves no orphan session (#2513, thanks @3rwww1).
- Restarting a Hermes entry resumes that entry's own conversation, even when several entries share one working directory. Before, it could resume another entry's newest conversation. An entry with no recorded conversation in a shared directory starts a new one and shows a warning; a lone entry in its directory still resumes the newest conversation there (#2582, #2696, reported by @renky).
- Claude agent view: hooks from a background supervisor or worker (a `bg` entry in Claude's `sessions/<pid>.json`, or `CLAUDE_JOB_DIR` when there is no entry) are ignored, so they no longer rebind another pane's session. A restart follows a `continued-in` record to the conversation's new session id instead of reopening the stalled copy. `add --resume-session`, `launch --resume-session` and `session set <id> claude-session-id` refuse an id that an archived session holds and name that session, instead of starting a new conversation or reverting silently (#2683, #2697, reported by @emcodeio).
- A cross-harness switch into Claude pre-trusts the target folder, so the new session no longer waits on Claude's "Do you trust the contents of this directory?" prompt (#2677, #2687, reported by @koenzhao).
- `launch -account <slot>` (and any launch whose Claude config dir comes from an account, conductor, group, profile or env) also seeds folder trust in that dir's `.claude.json`, so the session no longer dies on the trust prompt in a folder the slot never opened (#2673, #2688, reported by @bautrey).
- A shell or editor session is no longer relabelled as an agent because an agent's name appears on screen (in a Neovim buffer, shell output or a conversation). The configured tool is never overwritten by what agent-deck observes, and restart keeps using the configured tool (#2456, thanks @dtvillafana).

### Comms

- pi sessions are text producers in the Comms Ledger: each finished pi run adds one `turn` record with the reply text (the last 16 KiB), tiered urgent when the reply carries a done sentinel or a question and info otherwise. A tool-only, aborted or failed run adds one `status` record and no text. Status display for pi sessions is unchanged. Needs the v3 pi extension: run `agent-deck pi-hooks install` (#2671, thanks @fpmx3bp).
- A pi child that was revived (`session restart` after an error) wakes its parent again when a turn ends: pi's `turn_end` hook now counts as a transition, like Claude's `Stop` (#2665, #2689, reported by @koenzhao).

### Conductors and watchers

- A conductor keeps its `[conductors.<name>]` settings (env_file, config_dir, command, model, meta.json env) when its title changes. The conductor name is now stored on the session: `conductor setup` writes it, and an older conductor row adopts it on its next save. So a renamed conductor or a decorated title such as `🎙 conductor-x` still sources its env_file and keeps its TELEGRAM_* variables. Only rows flagged as conductors keep a stored name: a worker that briefly carries a conductor title still resolves by its current title, so renaming it back ends the match. `session send conductor-<name>`, the heartbeat and the bridges keep reaching a renamed conductor, and `conductor status` warns when the title no longer matches (`session_title` and `title_mismatch` in `--json`). `conductor teardown --remove` removes the row it stopped. A prefix wrapper such as `env TELEGRAM_STATE_DIR=<dir> {command}` now works with the env prelude: the command is passed as one `bash -c` argument, a `{command}` inside quotes is escaped for that quote, and a pane warning is shown when a wrapper's TELEGRAM_STATE_DIR is unset for a session that does not own the Telegram channel (#2694, #2708, #2709).
- A conductor keeps its settings and its Telegram bot across an account switch (`session switch-account`, the TUI switch, or `session set <id> account <slot>` and a restart). A conductor with no stored name is now found by the conductor folder it runs in (`conductor/<name>` with a `meta.json`, using the name `meta.json` records) before its title, so a title such as `conductor-team-ops` for conductor `ops` no longer loses its `[conductors.ops.claude]` settings; a worker launched inside the conductor folder is not the conductor. On a switch, the Telegram state from the old config dir is linked at `conductor/<name>/telegram` (never copied, and an existing entry is never replaced), and a conductor with no configured `TELEGRAM_STATE_DIR` is pointed at it on every start. Nothing is linked into the new account's shared config dir, so other sessions on that account never see the token. Discord and other channel plugins are not pointed automatically; the switch result says what to set (for Discord, `DISCORD_STATE_DIR` under `[conductors.<name>.claude.env]`). `session show` and `conductor status` warn when a conductor's channel plugin has no state and will not start (`channel_warnings` in `--json`), and `conductor status` warns when more than one session resolves as the same conductor, which means two pollers on one bot (`duplicate_session_ids`) (#2703).
- Mattermost is a fourth conductor bridge, next to Telegram, Slack and Discord (experimental). Set it up with `conductor setup` or `[conductor.mattermost]`. It obeys one configured user in a DM or a channel, supports `!status`, `!sessions`, `!restart` and `!help`, sends NEED alerts and heartbeats, and catches up on missed posts after a reconnect. A plain-http server URL is refused unless it is localhost or `allow_insecure_http` is set. See `docs/conductor/mattermost.md` (#2542, #2545, thanks @wallacms).
- `agent-deck web --no-tui` now runs the profile's watchers: webhook and GitHub ports listen, ntfy and Slack subscribe, and routed events reach the conductor. Each profile runs its watcher engine in one process. Other TUI or web processes stand by and take over within about 5 seconds when the owner exits, so `[instances] allow_multiple = true` no longer binds a port twice (#2530, #2638, thanks @AndreIntelas).
- Watcher events routed to a conductor go through the durable send queue and are typed into the conductor at most once. They are no longer lost when the TUI or web process quits or is signalled, when the composer is busy, or when the conductor is stopped: the event waits until the conductor runs again. `[watcher] delivery_deadline` (a duration such as `"72h"`, no deadline by default) fails an event that is still undelivered after that long, and `watcher status <name>` shows per conductor how many events still wait and since when (`undelivered` in `--json`). An event for a conductor that switched harness follows it to the new session (#2537, #2641, thanks @AndreIntelas).
- A queued Slack, Telegram or Discord message to a Claude conductor no longer reports `[Failed to send message to conductor]` when the conductor accepted it and its turn ran past the synchronous wait. The reply is still delivered, and an accepted message is not sent again (#2509, thanks @kaneda-fr).

### Fixes

- The status filters `%` (open), `&` (errors) and `^` (archived) now apply to remote session rows as they do to local rows, so a remote with many stopped or failed sessions no longer floods a filtered view. A remote that sends no status keeps showing under `%` (#2627, #2645, thanks @koenzhao).
- `/` search and Enter on a session hidden by a status or time filter now jumps to it: the filters are cleared the same way the empty-view fallback clears them and collapsed groups are expanded. A session that is gone shows a notice instead of doing nothing (#2655, #2656, thanks @koenzhao).
- The New Session, Edit Session and account selector option pills no longer show black gaps between them on terminals with a black background (seen on Kitty): the separators use the dialog's surface colour. The three dialogs share one pill renderer (#2647, thanks @siraben).
- MCP proxy clients (`mcp-proxy`) exit when their stdin closes or their parent process exits, instead of reconnecting in a loop and staying behind as orphans. A backend disconnect with a live client still reconnects, and a request already partly sent is not replayed. The shared pool is unchanged (#2662, thanks @jaideeppyne, reported by @godlen4332).
- `conductor setup` on Linux creates the notifier and bridge log directories (owner-only for new ones) before it enables the systemd units, so the transition notifier no longer crash-loops with `209/STDOUT` on a fresh account. A log path that cannot be created fails setup before any service starts (#2646, #2654, thanks @jaideeppyne, reported by @tsblack).
- Web: opening a `/s/<id>` link after using Fleet shows that session's terminal instead of leaving Fleet on top. Skills and MCPs stay open if you were on them, and this also works with browser back and forward (#2679, #2684, thanks @littleKitchen, reported by @bautrey).
- Web: the New Session dialog offers to create a working directory that does not exist yet, instead of failing with an error. It lists the folders it would create, and creates them only when you tick "Create this folder". Editing the path clears the tick, and if the list of missing folders changes before you submit, the dialog asks again. No git repository is set up (#2658, #2660, thanks @007hacky007).
- `/` search opens with an empty query and the full session list, instead of the last query or a group-only list. Session titles, project paths and tools now match with small typos: exact text for 1 to 3 characters, one typo (a missing, extra or wrong letter) for 4 or 5, and two for 6 or more. Exact matches are listed first, so Enter on a fully typed name picks that session. The status words (`waiting`, `running`, `idle`, `error`, `stopped`) still filter exactly, and Recall is unchanged (#2681, thanks @dtvillafana).
- Title sync no longer renames a deck row to the name of a Claude session running in another project: the name is used only when the Claude session record's working directory is inside one of the session's own paths (subdirectories and symlinks count). A record with no working directory, or a session with no path, syncs as before (#2678, #2685, reported by @scottyallen).
- The TUI no longer freezes for up to about 5 seconds (keys ignored, `status pass exceeds 250 ms budget`) while agent-deck looks for the transcript of a Codex session that is not bound yet. The search of `$CODEX_HOME/sessions` now runs without holding the session lock, and its result is dropped if the session was stopped, restarted or bound in the meantime (#2674, #2686, reported by @alx-sik).
- A local parent session's child list (for example a conductor's children) can be folded: `Tab`, `l` or `→` on the parent row toggles it, `h` or `←` folds it, and a `▾N`/`▸N` badge shows the count. Folds are remembered across restarts (#2631, #2636, thanks @koenzhao).
- Web: the New Session dialog suggests existing folders as you type the working directory. Pick one with the arrow keys and Enter or Tab, or click it. This also works above a phone keyboard (#2657, #2659, thanks @007hacky007).
- Web: opening a session's terminal no longer waits 5 to 7 seconds behind a session list refresh when many sessions are live (#2663, #2693, reported by @bautrey).
- `session stop` from the CLI is no longer recorded as `error` while `agent-deck web` or the TUI is running. The running process now keeps the committed `stopped` status (#2669, #2690, reported by @bautrey).
- When `.agent-deck/worktree-setup.sh` fails, the TUI warning shows the last lines of the script's output instead of only `exit status 1`. This applies to create, fork and the `b` re-run (#2637, #2691, reported by @godlen4332).
- After a TUI restart that skipped cleanup (crash, kill, auto-update), the leftover notification bar is no longer saved as your original `status-left` and shown again, so `Ctrl+b N` no longer fails with `Can't find window` (#2705, #2706, reported by @nezakoo).
- The open-descriptor budget warning explains itself. The footer marks it `(advisory)`, and `agent-deck health` prints how the budget is computed, when the warning matters, and an `lsof` command for that process, with a pointer to `docs/runtime-health.md#descriptor-budget` (#2668, #2692, reported by @netllama).
- `list --json` is faster with a long history of failed or stopped sessions: missing panes are checked with one tmux inventory per socket instead of one probe per row (#2644, thanks @arnzchen).

### Upgrading

- Prompt suggestions: workers and conductor children start Claude with prompt suggestions off from their next start or restart. Set `[launch] prompt_suggestions = "on"` to keep the old behaviour. A worker launched with `--no-parent` is a root session and keeps suggestions on; set `off` if you want those off too.
- Raw keys: a script that sends `session send-keys --enter` or `--named-key Tab|Right` to a Claude session can now get exit 1 with `composer_blocked` and `reason: "prompt_suggestion"` when a suggestion is shown. Type the text first with `--text`, then send `--enter`.
- Guarded send: `--require-input-prompt` to a busy Claude session now delivers a queued message where it used to refuse. A menu drawn under a running spinner reports `menu_open` instead of `composer_blocked`.
- Socket waits: a caller of `session send --wait --json` over the socket transport should read `wait_outcome`; `observed_not_correlated` means the output is the next reply observed, not a reply proven to answer this message.
- Cross-profile launches: `agent-deck -p <other> launch` from inside a session now uses the other profile's Claude account. Pass `--account` to pick an account on purpose.
- pi: run `agent-deck pi-hooks install` on each host (remotes included) to get the v3 extension; `pi-hooks status` reports v2 installs as outdated, and a v2 extension adds no pi records to the Comms Ledger.
- OpenCode 2.x: live status needs the shared OpenCode service running on the same host (`opencode service status` prints a loopback URL) and the session's OpenCode id bound. Without either, status keeps reading the terminal screen as in 1.16.28.
- Watchers: only one process per profile runs the watcher engine now. `watcher start` says whether the watcher runs within seconds or once the engine's process restarts. Routed conductor events wait for a stopped conductor with no time limit. Set `[watcher] delivery_deadline` to put a limit on that.
- Wrappers: a session wrapper with a prefix (`env X=Y {command}`) now gets a compound command as one `bash -c '<cmd>'` argument. Suffix flags still reach the agent. For remote use, pass `--ssh` or quote `{command}`.
- Conductors: a conductor created before conductors were flagged (very old setups) is found by its exact `conductor-<name>` title only, as before. To make it rename-proof, run `agent-deck conductor setup <name>` again; this flags it and stores its name.
- Agent detection: agent names on screen no longer turn a shell into an agent, so an agent started inside Neovim, a shim or an unrecognized wrapper is not detected. Sessions that were wrongly saved as an agent are not repaired automatically. In both cases, configure the tool explicitly, or recreate the session.

Thanks to @jaideeppyne, @koenzhao, @siraben, @007hacky007, @littleKitchen, @fpmx3bp, @arnzchen, @3rwww1, @dtvillafana, @AndreIntelas, @wallacms and @kaneda-fr for their pull requests, to @godlen4332, @bautrey, @tsblack, @scottyallen, @alx-sik, @renky, @emcodeio, @nezakoo and @netllama for their reports, and to @dependabot for the dependency updates.

## [1.16.28] - 2026-10-10

### Security and toolchain

- Release binaries are built with Go 1.26.9 and `golang.org/x/net` v0.60.0. This clears the 13 advisories govulncheck reported against 1.16.27: GO-2026-6617 (HTTP/2 server crash from an HPACK encoder race), GO-2026-6612, GO-2026-6611, GO-2026-6610 and GO-2026-6603 (HTTP/2, fixed in x/net v0.60.0 and Go 1.26.9), and GO-2026-6613, GO-2026-6609, GO-2026-6605, GO-2026-6608, GO-2026-6607, GO-2026-6604, GO-2026-6600 and GO-2026-6599 (net/http, net/textproto, crypto/tls, os and html/template, fixed in Go 1.26.9). agent-deck serves no HTTP/2, so GO-2026-6617 was not reachable in practice; 1.16.27 listed it as a known issue. The dependency updates from #2428 (thanks @dependabot) are included.

### Fixes

- The embedded terminal holds an incomplete key sequence until the rest of it arrives, so held arrow keys in application cursor mode and modified keys such as Ctrl+Right reach the pane as one key instead of a stray `ESC O` or a partial CSI. A lone Escape is still sent after the short quiet period (#2551, thanks @yalp).
- The web terminal attaches with `TERM=xterm-256color` and `COLORTERM=truecolor` instead of the launching terminal's TERM, so tmux no longer sends colon-form RGB (for example under Ghostty) that the browser terminal draws in the wrong colours, and the terminal background matches its frame. Exact RGB needs tmux 3.6 or newer; older tmux sends the nearest 256-colour shade (#2553, thanks @dtvillafana).
- The footer's tmux budget warning no longer flashes after Ctrl+Q: status bar refreshes for attached clients and the cache refreshes after an attach are not charged to the status pass, the warning needs three consecutive breaches like the duration warning, and `health` and `doctor` no longer flag samples taken with zero sessions (#2554, thanks @dtvillafana).
- The web sidebar can rename a group again: press `r` on a selected group or use the new rename button on the group header. A rename that moves the group to a new path keeps it selected, and on a read-only server the button is hidden and `r` shows the usual notice (#2555, reported by @bautrey).
- `[shell] exit_to_shell` now applies to pi and Oh My Pi (`omp`) sessions: `/exit` leaves the pane in your shell, and pi forks keep working with the setting on (#2556, reported by @Djeeteg007).
- `update --check` and `update --check --json` tell a TUI that is attached to a session apart from a hung one: each TUI reports `attached` and `attached_since`, and the line reads "attached to a session since HH:MM: auto-update resumes on detach". After an unattended update by the notify daemon, its own launch agent no longer stays listed as pending once the daemon runs the new build.
- Every explicit help request (`--help`, `-h`, `-help`, and `file help`) prints the whole usage on stdout with exit 0. About 50 older commands used to split their help across stdout and stderr or print all of it on stderr, and `file help` exited 1. This also covers the commands added in this release, such as `session image-upload --help`, locally and through `remote <name>`. Usage printed for a usage error stays on stderr with a non-zero exit.
- A session restart no longer fails with a `tool_data.last_activity_at` conflict when a status write lands at the same moment: the later of the two timestamps is kept. A cleared or malformed value still conflicts (#2550, thanks @arnzchen).
- Recall ingest of large Gemini transcripts uses less memory: the reader reuses one scan buffer instead of growing a new one for every long value.

### Features

- `[mcps.NAME.oauth]` gives Claude a pre-registered OAuth client for an HTTP or SSE MCP: `client_id`, `callback_port`, `auth_server_metadata_url` and `scopes` map onto Claude Code's `oauth` settings in every MCP scope agent-deck writes. The client secret stays in Claude's keychain; complete the login once with `/mcp`. Codex, Cursor and OpenCode configs are unchanged (#2552, reported by @BenjaminTanguay).
- `events follow --read-only` and `events stats --read-only` watch a profile's event bus without side effects (no writer, no log repair, no demand lease, no queued send recovery); `remote <name> events follow` forwards the flag. `[performance] status_interval_seconds` (1 to 10, default 2) sets how often the TUI refreshes session status. `session show --json` includes `opencode_session_id` for OpenCode sessions (#2550, thanks @arnzchen).

### Status line and usage

- `usage statusline --session <id|title> --json` returns the last status-line record of a Claude session: model, working directory, context use and tokens, the 5h and 7d limits, and `account` and `permission_mode` when known. Each update is also published as a `usage.statusline` event. Only these fields are stored; prompt text and transcript content never are.
- `limits --json` and `remote <name> limits --json` list the default Claude login (`~/.claude` or the resolved `CLAUDE_CONFIG_DIR`) when no `[profiles.<name>.claude]` slot owns it, named `default` and marked `"default": true`, with the 5h and 7d windows its statusLine feed caches. Without a feed it is listed with the `no feed: run agent-deck hooks install` error. A login that a slot owns is listed once, under the slot, and no slot is created.
- `hooks install` wraps the statusLine of the active Claude config and of every configured account slot with `usage statusline-wrap`, which records the payload and then runs your previous command with the same output. Without a previous statusLine, a short default line (model, context, 5h, 7d) is shown. `hooks uninstall` restores the original from a backup next to `settings.json`. Opt out with `[claude] statusline_feed = false`.

### Sending

- `session send --require-input-prompt` types only into a ready input prompt. An open menu or picker is refused with `menu_open` and a missing prompt with `composer_blocked`, both before any key is typed; a menu that withholds Enter after typing is reported as `typed_not_submitted`. Queued sends keep the guard, and `remote <name> session send` refuses the flag against a remote that does not support it.
- Menu detection needs real picker evidence (two or more selectable choices, or a picker instruction), so menu words in the input box or in a delivered message no longer read as an open menu. Plain sends see fewer false `interactive-menu` substates and `menu_open` refusals too.
- `session queue list <session>`, `session queue release <id>` and `session queue cancel <id>` show, send now or drop a durable queued send. Release is a guarded send that skips only the wait; a busy Codex, Pi, shell or unknown target is still refused without typing. Every answer carries an `outcome`, `session show --json` lists the session's `queue`, and `remote <name> session queue ...` works on the remote's own queue.

### Sessions

- `session image-upload <id> --name <file> [--json]` stages an attachment read from stdin (png, jpg, gif, webp or pdf, up to 20 MiB) in an owner-only folder on the host that owns the session, never overwrites an existing file, and prints its absolute path. Staged files are removed with the session and pruned after 7 days. `remote <name> session image-upload` forwards stdin, and `session send --image` accepts pdf.
- A tracked command started with `add -cmd` or `launch -cmd` reports the `process-exited` substate and its `exit_code` when it ends, in `list --json`, `status -v --json`, `session show --json`, remote rows and status events. Exit 0 reads idle, any other code reads error.
- A Claude session running a tool in a turn it started itself shows running instead of waiting: `hooks install` adds a synchronous PreToolUse hook, one short handler run per tool call.
- `agent-deck open <file|url> [--session <id|title>]` asks the macOS app to show a report or page in its Browser panel for that session, local or remote (`macapp.open` event, answered with `macapp.open.ack`). `agent-deck file bundle <dir|file> --session <id>` streams a folder as an uncompressed tar for the app to fetch.

### Remotes

- `remote <name> recall timeline`, `recall follow`, `events follow` and `session send-status` run on the remote host in one ssh round trip each, on their own channel. A remote without them answers `unsupported remote command` with its version.
- A forwarded follow (`remote <name> events follow`, `remote <name> recall follow`) runs while its stdin stays open and ends with exit 0 when stdin closes; started with stdin from `/dev/null` it ends within seconds with no output. This was always the design; `remote --help` and the docs now say so. Long-lived consumers should hold a pipe on stdin and close it to stop. Local follows ignore stdin.
- `remote <name> limits [--json]` returns the remote's own `limits` output.
- `recall timeline --before <cursor> --limit N` pages back through older entries, and snapshots carry `before_cursor`. `events follow` accepts `--jsonl` and `--since` as aliases of `--json` and `--after`.
- `list --json`, `list --all --json` and `remote sessions --json` rows carry `transcript_path` and `claude_session_id`, plus `codex_session_id` in all-profile and remote rows. Remote rows carry `"favorite": true` for favourite sessions.

### Costs

- `costs daily`, `costs sessions`, `costs models`, `costs groups` and `costs budgets` (with `--json`) return the data behind the costs dashboard. `sessions`, `models` and `groups` take `--period today|7d|30d|all|week|month`, and the web costs endpoints accept `?period=`. `[costs] enabled = false`, globally or under `[profiles.<name>.costs]`, turns cost tracking off.

### Maintenance

- Dead code and repo hygiene: unused helpers, wrappers, widgets, test helpers and fixtures are removed, stray files at the repo root and stale diagram copies are gone, broken conductor doc links are fixed, and `install-user` and `uninstall` are declared phony in the Makefile. Two removals are hardening: an unused self-update path that installed a downloaded binary without checksum verification, and an unused entry point that ran the worktree destruction hook without the consent check. Neither had a caller.
- CI and contributor tooling: a guard keeps every Go toolchain pin in step with go.mod (and the golangci-lint and gotestsum versions in step across files); superseded PR runs are cancelled and every job has a timeout; govulncheck reports one annotation and summary row per advisory and uploads SARIF; the comms matrix and native SSH jobs run only for Go-relevant changes; the stalled-CI notifier fires on runs that wait for approval; the PR and issue notifiers are hardened and documented as disabled; the PR intake check parses headings tolerantly and exempts maintainers and bots (still observe-only); a maintainer script approves held fork runs on live heads (dry run by default); `testutil.SkipIfRoot` skips permission tests that cannot hold as root; `scripts/verify-docker.sh` and `make verify-docker` reproduce the CI Go checks in Docker; and the contributor docs match the self-check container guard and the intake gate.

### Upgrading

- Building from source needs Go 1.26.9; with the default `GOTOOLCHAIN=auto`, Go downloads it on first use. Locally built `agentdeck-funccheck` and `agentdeck-bench` images get new tags and are rebuilt on first use.
- Status line: if agent-deck's Claude hooks are installed, the next `hooks install` (or the automatic hook repair at start) wraps the statusLine of the active Claude config, or adds the default line when there is none. Your existing status line prints exactly what it printed before. Opt out with `[claude] statusline_feed = false`, which also stops wiring named account slots. Run `agent-deck hooks uninstall` before downgrading, so the original statusLine is restored. If 1.16.27 and 1.16.28 are installed side by side (for example a local build next to the released one), run `hooks install` from one of them only: switching back and forth can wrap the statusLine twice. `hooks uninstall` from the version that installed it restores the original.
- Hooks: `hooks install` adds a synchronous PreToolUse entry. Upgrade each host, remotes included, and run `agent-deck hooks install` there; run `agent-deck hooks uninstall` before downgrading. An AskUserQuestion picker in a turn Claude started itself now reads as running, as it already did in typed turns.
- Tracked commands: an `add -cmd` or `launch -cmd` command now runs as the pane's first process under non-interactive `bash -c`, so interactive rc files are not loaded; an alias or an rc-only PATH entry can make it exit 127 (use a full path or a script). When the command exits or is interrupted, the pane stays closed instead of returning to a shell, and `session restart` runs it again. Shell sessions with a command created from the TUI are not tracked yet.
- Sending: `--require-input-prompt` is opt-in, but the stricter menu detection applies to every send, and a queue release is always a guarded send.
- Costs: with `[costs] enabled = false`, `costs summary` now exits 1 with `cost tracking is off in this profile` instead of printing stored totals, and a remote with tracking off shows no costs.
- File bundle: a file argument exports its whole folder (up to 20 MiB; symlinks and special files are refused). Keep reports for `agent-deck open` in a folder of their own.
- Help output: `<command> --help` now prints on stdout. A script that read help from stderr should read stdout (`2>&1` covers both).
- Limits: on installs with account slots, `limits --json` gains one entry for the default login when it exists and no slot owns it. Treat entries with `"default": true` as the default account.
- Known issue: `harness list --json` can report `limit_reached: false` for Claude while every configured account slot is at 100%, when the default login (no slot owns it) has a stale status-line record. Its stale windows count as not reached and mask the slots. A fix is planned for the next release; until then, read the per account windows in `limits --json`.
- Update status: fleet watches that alert on `ticking: false` in `update --check --json` can skip TUIs with `attached: true`.
- Web: the service worker cache version moves to v23, so installed web clients load the new assets once.
- Remote reads and actions: forwarded `recall`, `events follow`, `session send-status`, `session queue`, `limits`, `session image-upload` and the guarded send need the remote to run 1.16.28 as well. Update it with `agent-deck remote update <name>`; until then the remote answers with an update hint.

Thanks to @yalp, @dtvillafana and @arnzchen for their pull requests, to @BenjaminTanguay, @bautrey and @Djeeteg007 for their reports, and to @dependabot for the dependency updates.

## [1.16.27] - 2026-10-09

### Fixes

- `inbox export` and `remote drain` stay inside one profile. The export returns only the invoking profile's records (never a record without a profile), including on the `--after` cursor path, and a drain always names the remote's configured profile and drops any other profile's record before it is written (#2539, reported by @jwr456).
- `session send --wait` and `--stream` return the reply when Claude writes its final message as separate thinking and text records, instead of an earlier sentence from the same turn (#2543, fixes #2540, thanks @wallacms).
- A Codex Guardian review thread no longer replaces a session's saved Codex id, and restart resumes the user's own thread (#2546, fixes #2529, thanks @seanfreiburg, and @tomasaschan for the report).
- `session send` to Codex adopts the live user thread when the stored id has gone stale, so sends are no longer refused forever. Ambiguous, sub-agent, Guardian and peer-owned threads are never adopted. A refused send reports `acceptance_unavailable`, and a queued send fails after 5 consecutive refusals (about 15 seconds) with the reason (#2549, reported by @Abeansits).
- Codex sends respect an unsent draft in the composer: the send waits, then is refused with `composer_blocked` without typing anything, and the queue retries it later (#2536, reported by @cherninely).
- Capacity-queued sessions stay `queued` instead of being reported and persisted as `error`, so stopping a running session drains the queue again (#2528, fixes #2526, thanks @jtymas-preiss).
- Session metrics and `health --json` ignore substate-only journal changes, so turn counts are no longer inflated and turn durations no longer reset (#2527, fixes #2525, thanks @jtymas-preiss).
- `agent-deck attach` forwards OSC 10/11 color replies, so tmux can answer a pane's foreground and background color queries (#2522, fixes #2520, thanks @AKarbas).
- A fresh OpenCode session reads as waiting instead of running forever (the home-screen logo no longer matches the spinner rule), so gated sends are delivered; live pulses still read as busy while the composer is visible (#2523, fixes #2519, thanks @Skadoge, and @tedmellors for the report and macOS testing).
- pi 1.0.x panes are recognised: the context-usage footer counts as ready and the escape-interrupt bar as busy, so `launch --message-file` delivers and the startup watchdog no longer kills a healthy pi session (#2521, reported by @koenzhao).
- The open-descriptor budget grows with the fleet (512 plus 16 per managed session, capped at four fifths of the soft open-file limit). The footer warns only after two consecutive over-budget samples and names the count, the budget and `agent-deck health` (#2535, reported by @netllama).

### Features

- A Claude session idle at its prompt with an armed Monitor shows as waiting with a `watching` substate and a watcher count, instead of running. A finite Workflow, background agent or shell still keeps the session running.
- `inbox export --profile <name>` selects the profile to export. It defaults to the invoking profile and refuses a value that disagrees with `-p` (#2539).

### Conductor

- A conductor start or restart sends one recovery turn, so the conductor resumes its durable work instead of sitting idle. On by default; set `[conductor] recovery_turn = false` to turn it off (#2518, reported by @kaneda-fr).
- Slack routing gains `default_conductor` for unprefixed messages and thread affinity, so replies in a conductor's thread (including NEED alert threads) reach that conductor. `conductor setup` keeps existing Slack keys when it adds tokens (#2548, fixes #2547, thanks @koenzhao).
- `[conductor] permission_ask = false` drops the managed ask list from the conductor's Claude settings on the next `agent-deck conductor setup <name>`, so auto mode decides on mutating commands. The default stays `true` (#2544, fixes #2541, thanks @wallacms).

### OpenCode 2.x

- Sessions are discovered through the shared service API: listing follows the pagination cursor, sub-agent roots are skipped, an unbound session adopts only a conversation created after it started, and a bound session keeps its id instead of switching to a newer sibling (#2512, thanks @3rwww1).
- The shared `opencode serve --service` process is never owned or reaped by a deck session, while 1.x per-session servers are still cleaned up (#2514, thanks @3rwww1). Forks and status over the service event stream (#2513, #2515) follow in a later release; tracking issue: #2511.

### Watchers

- Routed watcher events and health alerts reach the conductor while the TUI is attached to a session. Delivery to each conductor pane is one event at a time and in order, the backlog is bounded and kept across a quit, and quit reports what is still undelivered (#2534, fixes #2524, thanks @AndreIntelas).
- `watcher create webhook --port N` writes the port into the watcher config, so the engine listens on it, and create refuses to overwrite an existing watcher config (#2532, reported by @AndreIntelas).
- ntfy and Slack watchers keep their resume position across restarts and catch up on messages published while agent-deck was down. Replay is bounded to 24 hours by default (`[source] resume_max_age`, `"0"` turns the bound off), and bursts over 64 messages are no longer dropped (#2538, reported by @AndreIntelas).
- Watcher health alerts go to the conductor the watcher routes to, once per change into warning or error, followed by one recovery notice (#2531, reported by @AndreIntelas).

### Internal

- Opt-in telemetry only (nothing changes while telemetry is off):
  - Saying yes again after the schema 3 re-prompt keeps the existing install id and sends data recorded before the yes instead of deleting it; the prompt says so. A lowered level never sends events recorded earlier at `full`.
  - CLI features are counted after the command finishes, with failures as errors and without first-use milestones; `fleet status` and `fleet recover` are no longer reported as fleet launches, mistyped flags are still counted, and `uninstall` no longer recreates the telemetry directory. See "How CLI commands are counted" in TELEMETRY.md for the effect on trends.
  - `activity.hourly` is sent once per local hour across TUI runs; `install.tick` carries the coarse `os` and `arch` (schema stays 3, no new prompt); daily rollups carry the release that recorded the day and a neutral actor and surface.
  - TUI sends, rename, group create and move to group are counted; plain `add` records its session create and a CLI fork is labelled `cli_fork`; the default CLI `session stop` and web stop and restart record session end; every update install path records its outcome; real failures (session start, send, MCP config, worktree, web 5xx, TUI exit) are recorded as error events. 13 events that no release emits are listed as planned.
  - An upload no longer holds the telemetry state lock during the network send, so the TUI start that uploads keeps its own start events.
- A UI test no longer leaks XDG directories into later tests (#2533, reported by @AndreIntelas).
- Regression tests for #2529, #2541, #2543 and the OpenCode shared service (#2514) are part of the repository.
- The contributor self-check runs Go tests only inside a container and otherwise prints the Docker command.

### Upgrading

- #2539: a drain from an upgraded host against a remote that is still on 1.16.26 or older now fails with `flag provided but not defined: -profile` instead of receiving every profile's records. Update the remote (`agent-deck remote update <name>`) first. `inbox export` run by hand returns only the invoking profile's records; export each profile separately if you relied on the host-wide output.
- #2518: the recovery turn is on by default and costs one turn per conductor start or restart. Opt out with `[conductor] recovery_turn = false`.
- #2544: `[conductor] permission_ask` defaults to `true` (unchanged behavior). Setting it to `false` takes effect when you run `agent-deck conductor setup <name>` again, and it also removes a user ask rule that is identical to a managed entry.
- #2548: `default_conductor` and thread affinity are Slack only; Telegram, Discord and `/ad-restart` still route an unprefixed message to the first conductor.
- #2536: a Codex send into a pane showing an approval menu or the transcript overlay is now held and then refused instead of typed into it.

### Known issues

- govulncheck reports GO-2026-6617 (HTTP/2 server crash in golang.org/x/net and net/http); agent-deck serves no HTTP/2 (plain http.Server, no TLS, no h2c), so it is not reachable; the Go 1.26.9 and x/net 0.60.0 move ships in the next release.

Thanks to @wallacms, @jtymas-preiss, @AndreIntelas, @3rwww1, @koenzhao, @seanfreiburg, @Skadoge and @AKarbas for their pull requests, and to @jwr456, @tomasaschan, @Abeansits, @cherninely, @tedmellors, @netllama and @kaneda-fr for their reports.

## [1.16.26] - 2026-10-04

- Write terminal-output event ticks only while a follower needs them, reducing background disk writes (#2490).
- Record senders and private text hashes for sends, slow retries to busy sessions, and notify senders when queued delivery fails (#2491).
- Report unconfirmed delivery on stderr even for quiet sends (#2491).
- Avoid opening an unused persistent SSH channel for one-shot remote commands (#2492).
- Keep one journal entry per agent turn and count committed journal records accurately (#2493).
- Count repeated completion sentinels without repeatedly waking the parent (#2494).
- Let output pollers skip unchanged transcript reads with `content_version` and `--if-version` (#2495).
- Preserve notifier logs through maintenance, rotate them, and retain inbox counters across mixed versions (#2496).
- Fold inbox overflow into a digest instead of repeatedly failing the same delivery (#2496).
- Skip unnecessary processing of conductor self turns and prevent consumed turns from being delivered again (#2497).
- Add `deck-retro` and `deck-repro` skills for private local issue discovery and test-first fix verification (#2501).
- Add opt-in `msg read`, `peek`, `ack`, `export` and `stats` commands with durable per-consumer positions (#2489).
- Let selected Claude consumers receive full ledger text at the prompt while keeping existing inbox delivery active (#2498).
- Record sends and final delivery states in the opt-in ledger, exchange records during remote talkback, and report cross-host latency only when clock uncertainty permits (#2499).
- Add an opt-in daily active-install tick with a fresh daily random identifier, durable retry identity and updated consent disclosure (#2503).
- Reduce repeated transcript-directory searches while preserving exact-path discovery and invalidating moved files (#2504).
- Keep Claude sessions marked running when a live spinner appears above the input composer (#2507).
- Restore the Open filter, including its hide-stopped choice, after restarting and keep it selected when no sessions match (#2508).

Upgrading: restart older `events follow` processes that need terminal-output ticks so they register demand with the new binary (#2490).

Telemetry schema 3 requires fresh consent before sharing resumes; nothing is sent on the consent day. The daily tick measures eligible reporting TUI installs, not people. The communications ledger stays off by default; its delivery canary requires explicit consumer enrollment.

Thanks to @asheshgoplani for this release's changes, including the advisory communications test matrix (#2488) and updated visual baselines (#2506).

## [1.16.25] - 2026-10-04

- **Upgrading:** re-run `agent-deck conductor setup <name>` once per conductor to install the updated Telegram/Slack/Discord bridge (outbox polling and the tier filter, #2474). Remotes install or migrate their own update timer on their next update; nothing to do by hand (#2483).

### Changed

- An `urgent` inbox record is now exactly a completion sentinel, an error status, or an explicit question to the parent; a plain reply to something the parent or a human sent is `info` and no longer wakes the parent (four progress notes and acknowledgements cost a conductor wake each on 2026-10-03). The parent reads info at its next turn or in the digest; a sender that used `--wait` already has the reply. The conductor template's tier sentence is updated and registered as a template generation (#2469).
- A child launched with the identity block (claude at context level `full`, the default) no longer gets the completion-sentinel instruction appended to its launch message as well; the identity block already carries it, and now says what the parent actually receives (one urgent record with the status and summary) instead of a `[DONE]` event. With `--no-identity`, a `primer`/`none` context level or another tool, `--assert-done` still appends it (#2469).

### Added

- Comms Ledger, opt-in and off by default: with `[comms] ledger` on, the notify daemon commits one durable record per finished agent turn (Claude and Codex producers) to a private, fsynced ledger with idempotent ids and a remote export/import path; `events follow` and `events stats` take `--bus comms`. With it off nothing changes: no spool, no ledger directory. See docs/comms.md (#2476).
- Replies route back to the session that asked (comms redesign PR5). A `session send` from inside an agent-deck session to a Claude target now starts with one `[agent-deck from:<sender-id>]` line (`[send] tag_sends`, default `true`; `--no-tag` per send; never on a human shell, a sender that is not a Claude-compatible session, `--draft`, a bare slash command, a heartbeat or a send to oneself), and `--json` reports `tagged`. The receiver's reply turn is classified as a send instead of a human prompt, and when the sender is not the receiver's parent (a sibling, a peer, or a child asking its top-level conductor) the record is also committed to the sender's inbox as an urgent `reply` record, whether or not the receiver has a parent, and wakes the sender even when it is not a conductor (only a Claude-compatible sender is ever woken or given a reply record); its next turn receives the reply through the prompt-time drain (`- [urgent] reply from=<child id> ...`). The sender's copy does not wait on the receiver's parent: a stopped parent whose inbox is full of this child's records no longer holds a sibling's answer, and the retried turn neither duplicates the reply nor wakes the sender twice. The parent keeps its own copy, and an idle Claude parent that asked its own child is woken for the answer even when it is not a conductor; an unknown or removed sender gets nothing. The session identity block explains the envelope.
- `agent-deck remote drain` is now incremental and wakes the conductor (#2469). Each (remote, conductor) pair keeps a cursor (newest turn-journal seq per remote child, the ledger entry received per child, and the read position in the remote's `_unowned` ledger, so a record stamped earlier than one already received is never skipped) and sends it on stdin as `inbox export --json --after - --with-writer` (no argv size limit), so a drain ships only what is new instead of the remote's whole ledger and every inbox, and export plus writer status take one SSH round trip (retried on a dedicated connection when the shared ControlMaster refuses a session, as other remote reads are, #2355). The cursor names only children active in the last 14 days (the receiver's dedup horizon) whose journal still exists, so it tracks the live fleet rather than history. A turn the journal trimmed before the conductor drained it, or never journaled, still crosses from the remote's `_unowned` ledger, and a repeated turn with an unchanged transcript (#2184) crosses as its own record, while a repeat the producer dropped as a duplicate (the snapshot edge of a turn the daemon already emitted) never crosses, so each turn arrives once and a background turn never wakes a conductor on another host. A remote's own top-level conductor (no parent and a `conductor-` title) is never shipped, as its producer suppresses it and the full export never carried it, and neither is a remote child whose parent is a session on that same remote (its turns and completions belong to that parent); children of the conductor on the other host, and parentless workers that are not conductors, still cross. The cursor advances only when every record of the batch landed; a failed or unconfirmed write pins it and the next drain refetches. A remote too old for `--after` gets the full export as before and stays enrolled for scheduled talkback. Ingested records keep their tier, and an urgent one wakes an idle conductor like a local record. `--json` gains `cursor_before`, `cursor_after`, `legacy_export` and `woke`; `agent-deck inbox cursor [--json] [<remote>]` lists the cursors. Removing a session now also removes its turn journal, dead letters and consumed-turn entries on a host that has no inbox directory yet. New `[remotes.<name>] talkback_interval_secs` (default 0 = off) makes the notify-daemon run the drain on its own for every enrolled conductor, with backoff from 1 to 10 min and ONE urgent record after 3 consecutive failures so a dead link is news, not silence.
- Conductor to human tiering (#2469). A conductor can now reach you from any turn, not only a bridge heartbeat: `agent-deck conductor notify --tier urgent|info "<text>"` writes a durable per-conductor outbox (`runtime/human-outbox/<conductor>.jsonl`, same text within 24 h deduplicated) that the Telegram/Slack/Discord bridge polls every 5 s, forwarding `urgent` items at once as `[<name>] <text>` and acking them only after a channel accepted the message, so a stale token or a failed send keeps them queued. `info` items leave as one digest at most every `[conductor] human_digest_minutes` (default 30) or with the next urgent message. Heartbeat replies now go through `agent-deck conductor tier-filter --json`: `NEED:` / `[urgent]` / `URGENT:` lines are sent, `[info]` lines are queued for the digest, a `[STATUS]`-only reply sends nothing, and the NEED retire counters (#971, `[conductor] need_retire_cycles`, default 3) live on disk instead of in bridge memory, so a bridge restart no longer re-alerts; an older binary without the command falls back to the in-process filter. A retire cycle counts only once the bridge delivered that reply (`tier-filter --reply-id`, then `tier-filter --ack <reply-id>` after a channel accepted it), so a stale token or an outage spanning several heartbeats never retires a NEED line, or first shows it as STILL BLOCKED, before it reached you; the outbox and its retire ledger are owner-only (`0700` directory, `0600` files); the outbox loop and the heartbeat/scan alerts send a conductor's queued items one at a time, so a digest goes out once; each urgent item, the heartbeat alert and each digest (at most 20 items) are separate messages, and a chunk Telegram cannot parse as HTML is resent as plain text, so one message a platform refuses never holds back a NEED alert or the rest of the queue; undelivered items expire after 72 h and an outbox keeps at most 200 items (acked first, then info, then urgent are dropped), so a conductor without a bridge cannot grow it without bound; and an `urgent` notify whose text is already queued as `info` upgrades that item instead of waiting for the digest. `agent-deck conductor outbox [--json] [--all] [--ack <id>...]` lists and acks the queue. Replies to your own messages are still forwarded whole. Run `agent-deck conductor setup <name>` to install the updated bridge.

### Fixed

- `events.Bus.Close` now stops every subscription it started and waits for it to exit before it closes the bus's lock and active files (#2484). Before, a subscription kept polling after Close and could read the lock file's descriptor while Close destroyed it: a data race that failed CI on main since the comms ledger (#2476) opens and closes buses with live subscriptions, and outside tests a flock on a closed or reused descriptor. A subscription whose consumer stopped reading is released too, so Close never hangs on it; `Subscribe` on a closed bus returns a subscription whose channel is already closed; Close stays idempotent and is safe to call from a goroutine consuming a subscription.
- Remotes keep their own update timer instead of relying on the controller's SSH nudge alone (#2472). `update --check --json` and `update --timer-status` recognise a hand-made `agentdeck-autoupdate.timer` (no hyphen) as kind `systemd-legacy` with `legacy_unit`, `last_run` and `next_run` instead of reporting a working daily timer as not installed (`--timer-status --json` prints the state as JSON). `update --install-timer` migrates it in one line (`migrated legacy timer agentdeck-autoupdate.timer -> agent-deck-autoupdate.timer`): the canonical timer is installed and verified first, then the legacy timer is disabled and both legacy unit files are moved to `<file>.bak-agentdeck-<timestamp>` beside them, never deleted; an active, current timer is left alone, so re-running it is a no-op. `update --unattended` (the timer, the TUI's install run and a controller's nudge), the TUI's periodic check (once per process) and the notify daemon at start (once, off the start path) now install or heal the timer where none is active, and `remote update` runs the remote's new `update --ensure-timer` after each remote it updates or finds current; never on a host without a systemd user session or launchd GUI domain, never pinning a dev build, never from a test, CI or script-driven process, the automatic path never rewrites an active timer (an owner's edit survives; a pin to a binary that is gone is repaired, and any replaced unit file is backed up first), a legacy unit in a directory the user cannot write is stopped and left in place with a note instead of failing every run, a lone legacy `.service` is backed up too, and on macOS a loaded plist is never replaced from the automatic path. `[updates] manage_timer = false` turns the automatic install and heal off. `remote list --check [--json]` shows each remote's timer (`timer: {installed, kind, active, last_run, next_run}`, from the remote's `update --timer-status --json`; a remote too old to say shows `kind: unknown` and the command still succeeds), the TUI's remote preview shows it under the version line, and `remote update --install-timer [name | --all] [--json]` installs or migrates it over SSH. The controller's `auto_update_remotes` nudge records each remote's outcome (`remote`, `asked_version`, `ok`, `outcome`, `error`, `at`) in `runtime/remote-nudges.json`, and `update --check --json` reports it as `remote_nudges`, so a nudge that died on `ssh ... Operation timed out` is visible without reading `auto-update.log`. Update verbs sent to a remote (timer read, timer heal, nudge fallback) now go over a plain SSH exec, since the remote agent refuses them over the persistent channel; before, a connected channel made the nudge fallback fail.
- A Claude session running a background Workflow, background agents, `run_in_background` shells or a Monitor at an empty prompt is now `running` with substate `background-work`, instead of `idle` / `waiting` (a running workflow means a running session). The detector reads the current footers (the workflow row `○ name ▰▰▱ 3/5 · 18m32s` drawn under the footer, `Waiting for N dynamic workflows / background agents to finish`, the live `· 2 shells, 1 monitor ·` counter) from the frame before the roster trim, and the transcript (pending Workflow / Agent / Bash / Monitor launches and Claude Code's `pendingWorkflowCount` / `pendingBackgroundAgentCount`) holds the verdict through a redraw for up to 3 minutes and vetoes a workflow row whose task already reported back. The Stop hook's `waiting` no longer overrides that evidence, so no `running -> waiting` inbox record is written while the work runs; when it ends the session settles to `waiting` (then `idle` once acknowledged) with one record, trigger `task`. A tagged `session send` whose turn hands off to background work still answers its sender: the sender id of the held send is remembered (from the Stop hook or, for a hook-less session or a Stop the notify daemon missed, from the poll while the work runs; on disk, so a notify-daemon restart keeps it) and stamped on that `task` record, so the session that asked gets one urgent `reply` record carrying the actual result when the work ends. A send turn that was already answered on its own (a permission menu opened while the work ran, or its hold lapsed) is not remembered again when the work resumes, so its sender is answered once. Known limit: a tagged send whose turn starts a long-lived `run_in_background` shell or Monitor (a dev server, a log tail) gets its reply only when that work reports back, or once the held sender expires after 24 h. `session show --json`, `list --json`, `status --json -v` and `session children --json` carry a `background_work` object (`kind`, `task`, `step`, `steps`, `elapsed`, `source`) and a human `substate_detail`; the TUI preview shows `background: <task> n/m · elapsed`. This reverses the 2026-09-23 audit ruling that shells left at the prompt are waiting, and a stale `Waiting for 1 background agent` line further up a finished pane no longer keeps it green. Background work never outranks an open menu or an error: a child blocked on a permission prompt or a question while its workflow runs reads `waiting` / `interactive-menu` (and its parent is told), and an auth-401 banner reads `error` (tmux path) or `waiting` (Stop hook), never `running`. A reply that ends in a prose question ("Would you like me to ...?") is not an open menu: the menu check now needs menu chrome or a selected numbered option, so such a session stays `running` while its workflow runs, and a prose question at an idle prompt reads `idle-at-empty-prompt` instead of `interactive-menu`. A permission or question hook holds `waiting` on its own only for 5 s; after that the pane decides, so a dialog dismissed with Esc no longer holds a running workflow at `waiting` for 2 minutes (#2473).

## [1.16.24] - 2026-10-03

- **Upgrading:** the agent-deck skill is now split into a short `SKILL.md` plus `references/` files. If you installed it with the README's curl loop rather than the plugin, re-run the loop so the new reference files are present (#2429).

### Added

- `agent-deck inbox peek [--json] [<session-id>|self]` shows pending records without consuming them, rendered exactly as the prompt-time drain injects them (#2469).
- `agent-deck inbox stats [--json] [--all] [<session-id>|self]` reports a parent's communication counters: records by tier, turns suppressed as noise or duplicates, wakeups fired and withheld, records delivered, bytes injected and the last urgent latency (#2469).
- `[inbox]` config section (`wake_on`, `max_text_bytes`, `info_digest_minutes`, `question_wakes`, `journal_keep`) with a per-conductor override under `[conductors.<name>.inbox]` (#2469).
- `[launch] nest_under_parent = true` links a session started from inside a sub-session under that sub-session's parent (one hop, with a note on stderr and a `launched-by` hint naming the caller); a parent that no longer exists gives a top-level session plus a note. Off by default: a sub-session caller gets a top-level session as before. `launch`, `add` and the startup pre-check now share one parent selector, and a plain `launch` from inside a sub-session no longer exits 1 at the capacity pre-check (#2440, thanks @AdamiecRadek).
- The `*` time filter gains a "Last 30 days" step between 7 days and All, with the same rolling window as the 3- and 7-day modes (#2448, thanks @borng).
- `group_sort = "alphabetical"` orders the sessions in a group A to Z by title, case-insensitively, with a stable tie-break on creation order; `creation` and `actionable` are unchanged and remain the default (#2459, fixes #2451).
- Remote sessions nest under their parent in the controller's TUI: when a remote session's `parent_session_id` names another session on the same remote, the parent row comes first and its children are indented one level, as local sub-sessions are; a parent that is missing from the fetched set (archived, filtered out, or an older remote build that does not report the field) leaves the child flat as before. Shift moves among nested remote rows stay among siblings (#2463, fixes #2450).
- `[ui] active_includes_idle = true` keeps idle sessions that still have a live pane in the active section of the active-on-top view, so only stopped, errored and never-started sessions sink to the bottom and the top list stops reshuffling whenever a juggled session goes idle. Off by default (#2468, fixes #2452).
- `[display] hide_default_tool_badge = true` drops the tool badge from rows whose tool is the deck's default tool (an unset `default_tool` counts as claude), so only the outliers are labelled; applies to local and classic remote rows (#2445, thanks @borng).
- Web UI: session cards and the Overview rail show recall annotation hints. `/api/menu`, `/api/session/{id}`, `/api/sessions` and the menu event stream carry optional `hints` and `tags` per session, read in one bulk query from the profile's `state.db` (read-only, re-opened if the file is replaced), so a `session annotate` shows up within about two seconds. Sidebar cards show the headline, a coloured status chip and the ticket, behind a default-on "Goal / status hints" toggle; the rail lists every hint and the tags; the sidebar filter matches them. An opt-in Status view (Status | Groups toggle) groups sessions by their `status` hint and pins a conductor's markdown summary on top; the default Groups view and the runtime Running/Waiting/Error/Idle tiles are unchanged (#2447, fixes #2446, thanks @bryant-numeric).
- `agent-deck health` reports `open_fds_support` (`sampled` or `unsupported`) next to `open_fds`, and the budget line says `descriptors unsupported on this platform` instead of advertising a check that can never run (#2462, fixes #2427).

### Fixed

- `conductor setup <name>` re-run without `--agent` keeps the conductor's stored agent instead of resetting it to claude (an explicit `--agent` still switches; a corrupt `meta.json` now refuses the bare re-run instead of silently becoming claude), and the stale-instruction cleanup no longer deletes a hand-edited `CLAUDE.md`, `AGENTS.md` or `HERMES.md`: a file that still matches the rendered template is removed as before, a diverged one is moved to `<file>.bak-<timestamp>` with one notice line. `--claude-md` / `--shared-claude-md` without `--agent` on a non-claude conductor now errors instead of switching it (#2465, fixes #2434, #2435).
- Attaching to and detaching from a pi, gemini, cursor or hermes session no longer wipes its hook-driven status. The attach-return wipe exists for Claude and Codex, which can exit via `/q` without a final hook; it is now gated to those tools (and tools declared compatible with them), so the other tools' status dot no longer falls back to pane heuristics after every attach (#2458, fixes #2436).
- `session send` to a Codex session no longer reports "never confirmed submitted" for a message Codex is already working on. The confirmation check now reads Codex's own pane evidence, measured against a capture taken before the send: a new copy of the body in the transcript above an empty composer, or the live `Working (…)` row with the body out of the composer and not in the queued-input list. A body still sitting in the composer with no processing is still reported as typed, not submitted (#2460, fixes #2424).
- Light theme: the preview pane now remaps only dark backgrounds to the surface colour and passes light ones through, so a tool that already renders light highlights (OpenCode on Solarized Light, for example) no longer turns into grey stripes while the Codex dark bars stay fixed; the New Session dialog re-applies its surface fill after every inner reset, so the box is uniform on any terminal background. Dark theme is unchanged (#2461, fixes #2449).
- On macOS, `agent-deck health` samples the process's own descriptor count again. The previous `/dev/fd` read failed once the Go runtime's kqueue netpoller existed, so every sample stored null and the `descriptors <512` budget could never fire; the count now comes from `proc_pidinfo`, with no `lsof` and no filesystem events (#2462, fixes #2427).
- `agent-deck update` leaves a launch agent that is disabled in launchd alone instead of retrying its bootstrap after every update: the hygiene step consults `launchctl print-disabled` once per run, prints one line naming the `launchctl enable` command, drops the label from the pending marker, and `update --check` reports it as `disabled` rather than `bootstrap failed`. Enabled agents behave exactly as before (#2464, fixes #2457).
- Conductor `NEED:` alerts reach Telegram, Slack and Discord again when the OS heartbeat daemon is installed (the default). The bridge used to disable its own loop in that mode, and that loop was the only reader of heartbeat replies; it now runs a read-only scan each half interval, forwards fresh `NEED:` lines with the existing escalate/retire policy, keeps per-conductor counts under the conductor directory, and skips unchanged replies by hash (#2437, fixes #2426, thanks @koenzhao).
- Web UI: a stopped session's terminal can be brought back in place. The "Restart session" button on the tmux-not-found banner is clickable again (it sat under xterm's link layer), and the terminal reattaches whenever a start or restart for the open session succeeds from the header, the sidebar, the banner or the CLI, or its status goes live over the event stream; switching sessions is no longer the only way out (#2467, fixes #2432).

### Changed

- A child's finished turn is now classified from its transcript before anything reaches the parent (#2469). The notify-daemon used to key a turn on the transcript file size, so every background sub-agent or background Bash completion inside a child (a `<task-notification>` turn) looked like a new turn and woke the parent with a text-less record: one conductor was woken 161 times in 160 minutes with nothing to act on. Each turn now gets exactly one record, tiered `urgent` (completion sentinel, error, a question, or new text in a turn a human or a `session send` started) or `info` (new text in a turn a background task, a system injection or the child's own inbox/heartbeat prompt started); a turn whose text and state did not change is counted as noise and never recorded. Records carry the child's new text (`text`, capped by `[inbox] max_text_bytes`, default 600 B), its hash, the trigger and the turn uuid, so the parent acts on the record instead of re-reading the child; `inbox drain` prints the text in both modes and the Stop-hook block includes it. Only `urgent` records wake an idle parent (`[inbox] wake_on`, default `["urgent"]`); `info` records stay durably queued and ride the parent's next turn. A sentinel turn is one `finished` record instead of a transition record plus a finished record. Every recorded turn is also appended to a per-child journal under `runtime/turn-journal/` (bounded by `[inbox] journal_keep`, default 256 lines). Records from older producers carry no tier and keep today's behaviour.
- A parent now receives its pending inbox records at the START of a turn: the `UserPromptSubmit` hook (installed synchronous from this release, healed on the daemon's next start) drains the durable inbox and injects the records, text included, as `[agent-deck inbox]` context, so the turn a wake, a heartbeat or a human started already carries every pending record and the model acts with zero tool calls. The wake line itself now names its record (`[INBOX] urgent · <title> (<id>): done (ok) — <summary>`) instead of a fixed sentence. The Stop-hook block at a turn boundary fires only for urgent records (info waits for the next turn or the digest), and when it fires it carries the queued info too. An idle parent with info waiting longer than `[inbox] info_digest_minutes` (default 15) is woken once with a digest line. The `[agent-deck fleet]` snapshot is injected only when it changed since the last prompt (always on SessionStart) and no longer lists a child as completed while it is running again (#2469).
- The agent-deck skill loads a short core first and the detail on demand from `references/`; the description keeps its trigger terms (session, sub-agent, MCP attach, git worktree) and the `#974` alias rows are corrected (#2429, thanks @kickinrad).

## [1.16.23] - 2026-10-02

- **Upgrading:** `session switch-account` now keeps a target conversation copy that is newer than the source instead of refusing; pass `--archive-destination` to insist on the source copy as before.

### Added

- The TUI `%` filter gains a third step when `[display] active_filter_excludes` keeps stopped sessions visible: All, Open, Open with stopped also hidden. Configurations that already exclude stopped keep the two-step cycle (#2444, thanks @borng).
- A collapsed, unselected group takes the colour of a tinted session inside it (`session set <id> color`), so a coloured session can be spotted without expanding the group; nested groups propagate the tint and untinted groups render exactly as before (#2439, thanks @AdamiecRadek).

### Fixed

- `session switch-account` (and the TUI account row) no longer resumes a stale conversation. Claude Code keys one working directory under up to three project directories (the path as typed, its macOS `/private` form and its realpath), and the switch used to look at one of them in one account: a copy under another key was invisible, so the switch could report "no conversation to migrate", fail its source preflight, or leave a day-old copy in the target for `claude --resume` to pick up. Every copy under every key in both accounts is now considered; the newest by last event wins (tie: longest), it is installed under every key the target could resume from, each copy it replaces is backed up next to it, and a newer target copy is kept rather than overwritten (`--archive-destination` still forces the source copy). The receipt names the chosen copy, and `--json` lists every candidate with its newest event, size and line count under `transcript`. Context export and handoff resolve the same set of keys (#2454).
- A deliberate `session stop` stays `stopped`. On Linux hosts running the notify daemon the session flipped to `error` about half a second after a successful stop: the status refresh classified the missing tmux session as an exit and the daemon persisted its pre-stop sample over the saved stop. The stop is now preserved across status probes, the startup grace window and daemon polls, the daemon writes status with an atomic conditional update and adopts the committed status when it loses the race, a stopped session is only revived after tmux confirms the exact session is alive, and starting an interactive shell from `stopped` clears the stopped state (#2453).
- OpenCode 2.x sessions start again. OpenCode 2.x removed `--port`, `-m` and `--agent` from its root command, so every `opencode` session died about 260 ms after launch. The launch now asks the OpenCode binary for its version (1 s timeout, cached per binary) and omits those flags for 2.x; 1.x, SSH and sandbox launches are unchanged. A configured model or agent cannot be passed to 2.x and is reported in the log (#2433, thanks @kevtae).
- With `send_transport = "auto"`, `session send` to a Claude session on Linux now uses the messaging socket instead of always falling back to tmux with `proc_start_mismatch`: Claude Code records `procStart` as the `/proc/<pid>/stat` start time on Linux and as `ps lstart` on macOS, and the resolver only compared against the latter (#2441, fixes #2438, thanks @imkarrer).
- Archived sessions that still claimed a live status are re-polled until they settle, so the header and filter counts no longer report sessions as running that `list --json` reports as error (#2443, thanks @borng).
- Errors from closing files after writing (send queue records, logs, lock files, update plans, watcher event logs) are now reported instead of ignored, so a failed flush is no longer silent (#2420).

## [1.16.22] - 2026-09-28

- **Upgrading:** if you reach `agent-deck web` through a reverse proxy or Tailscale Serve, add its host name to `[web] allowed_hosts` before upgrading (or pass `--allowed-host`); otherwise the web UI answers it with 421.
- **Upgrading:** approvals recorded by 1.16.21 and earlier did not include the interpreter or resolved path, so each hook you approved before is asked about once more on its next run. Hooks that ran under `"always"` are unaffected.

### Changed

- The web server now only answers requests addressed to its own host names: localhost, loopback addresses, its listen address, its machine name when bound to a network interface, and on a wildcard bind the machine's current interface addresses. Add other names with `[web] allowed_hosts` or `--allowed-host` (repeatable; an entry with a port permits only that port). Any other host gets 421 with a hint naming both settings. A visit with `?token=` now stores an HttpOnly, SameSite=Strict cookie, so reloads keep working with `--token-file`. Thanks to @bautrey for the report.
- Repository worktree hooks (`.agent-deck/worktree-setup.sh`, `.agent-deck/worktree-destruction.sh`) now need an approval that is bound to the whole script identity: its sha256, its resolved path (symlinks followed) and how it runs (directly via its `#!` line, or `sh -e`). The first run and every change now ask: the TUI shows a dialog with the repository, the hook, the command, the sha256 and the first 20 lines (Run once / Always trust this version / Skip); a terminal CLI shows the same and asks `[o]nce / [a]lways / [N]o`; with no terminal (scripts, CI, remote, web UI requests) the hook is skipped with a one-line notice naming `agent-deck worktree trust-hooks <repo> --hook setup|destruction`. `trust-hooks` (formerly `trust-scripts`, which still works) prints each hook before approving it, asks y/N on a terminal and needs `--yes` otherwise. `--run-hooks` (formerly `--allow-repo-scripts`, which still works) runs unapproved hooks once after printing their sha256; add `--trust` to record that version. `[worktree] run_repo_scripts = "always"` keeps the old run-without-asking behavior and is only safe if you own every repository you open. The README now says plainly that creating or removing a worktree does not approve its hooks. Thanks to @glmgbj233 for the report.
- Web test tooling: vitest bumped to 4.1.11.

### Fixed

- Hardened a few input edges: CLI JSON errors no longer preallocate from caller-supplied field counts, the tmux argument builder checks its size limit before copying either argument form, OpenClaw gateway details are printed without control characters, and conductor names are checked to be a single directory name before they are used as paths.

### Internal

- Two CI test flakes are gone. The daemon now waits for a subscription's stream goroutine before `Serve` returns, and its idle timeout is a per-server option instead of a package variable, so a test's cleanup no longer races a stream still running. `TestSessionStartQueuesWhenGroupAtCap` no longer depends on a tmux probe finishing within 2s on a loaded runner, and it uses a fresh profile per run.

## [1.16.21] - 2026-09-27

### Added

- Model and reasoning-effort lists come from the installed CLI where it can list them, so new models show up without waiting for an Agent Deck release. Codex is asked with `codex debug models` (no prompt, about 1s timeout, cached per Codex binary for up to a day, a failure retried after a minute); its models lead the TUI and web pickers and `launch -capabilities --json`, its efforts are accepted by `--effort`, and an effort the chosen model lacks is rejected at launch. Claude Code and Gemini keep the built-in list, which stays the fallback when a probe fails or you are offline. A `[claude] default_model` missing from the list is now prefilled with a warning instead of dropped. Turn the probe off with `[models] probe = false` (#2388, thanks @na-bal).

### Removed

- The `creds-refresh` command and its keep-warm daemon are gone. It exchanged Claude Code refresh tokens with Anthropic's OAuth endpoint from a program other than Claude Code, which Anthropic's Claude Code terms do not permit. The credential symlink fix from the same change stays, so worker sessions still share one login through Claude Code's own lock. If you enabled the systemd unit, disable it with `systemctl --user disable --now agent-deck-creds-refresh`; until you do, `agent-deck creds-refresh` only prints that message and exits 0. For long-lived logins use `claude setup-token` and pass `CLAUDE_CODE_OAUTH_TOKEN` through `env_file` (README, "Vendor terms and logins").

### Fixed

- Status filter shortcuts keep the cursor on the selected session when it remains visible (#2412, thanks @cherninely).
- `agent-deck web --push` works again: the web UI's Tweaks panel has a Notifications switch that asks for permission, subscribes the browser with the server's VAPID key, posts the subscription and keeps focus presence updated, so notifications arrive while the tab is in the background. The rewritten front end had dropped this flow. The switch is hidden when push is off or the browser lacks the Push API, and a denied permission is shown as blocked (#2413, thanks @jonmather).
- A remote whose poll failed SSH authentication is no longer paused until someone runs `agent-deck remote list --retry`: the hold, which survived restarts, now lasts 2 minutes, after which the next poll tries once more. A transient failure, such as an ssh-agent that had not loaded its key yet at login, heals on its own, while a broken credential is tried at most once per 2 minutes. Latency and preview probes stay paused until a poll succeeds (#2410, thanks @barjatiyasaurabh).

### Internal

- CI and `make lint` pin golangci-lint to v2.14.0 instead of `latest`, and the send worker rejects a session id read from storage or an on-disk queue record that fails the instance id check before it spawns (#2411).

## [1.16.20] - 2026-09-27

### Added

- `agent-deck session send --json` receipts and `session send-status --json` for Claude sessions carry `claude_session_id`, and `--json --wait` also carries `claude_turn_uuid`, the bound user record, so a send can be correlated without a separate output query (#2397, reported by @Abarsit).

### Fixed

- Recall indexes profile-scoped Codex configuration directories, including Codex-only profiles without a Claude account slot (#2398, reported by @Abarsit).
- A Codex child launched without a message no longer binds a sibling's rollout from the same project: while Codex runs in the pane, only the thread it holds open is bound, so `session output` returns the requested session's conversation (#2394, reported by @Abarsit).
- The live Codex identity is persisted at launch, output, stop and archive, so first-turn output is bound and an archived session keeps its `codex_session_id` and `transcript_path` (#2396, #2400, reported by @Abarsit).
- `session send --wait` on a Codex session honours the caller's `--timeout` instead of an internal 5 s flush limit that reported a long turn as `completion=timeout` minutes early (#2395, reported by @Abarsit).
- Long or multi-line follow-ups to Claude, stored by Claude Code 2.1.277+ as pasted-content rows, are now bound by `--wait` and confirmed by `session send-status`, so the waiter returns after completion instead of holding the full timeout (#2399, #2401, reported by @Abarsit).

## [1.16.19] - 2026-09-26

### Added

- **Remote attaches over mosh (opt-in).** Interactive attaches to a remote (Enter in the TUI, the embedded terminal, Shift+Enter and `agent-deck remote attach`) can run over [mosh](https://mosh.org) instead of `ssh -tt`, so typing echoes locally on a high-latency link and the attach survives sleep and network changes. To enable it, set `transport = "mosh"` on the remote in `config.toml` (`[remotes.<name>]`), plus `mosh_server = "/path/to/mosh-server"` when `mosh-server` is not on the remote's non-login SSH PATH. Install `mosh` locally and `mosh-server` on the remote, and allow UDP 60000-61000 to reach it (Tailscale already does). When the remote cannot start `mosh-server`, the attach falls back to `ssh -tt`; listing, previews, sends and every other command stay on SSH. Details: docs/REMOTE-COMMANDS.md (#2375, thanks @c2keesey).
- Claude Opus 5.5 (`claude-opus-5-5`, and `anthropic/claude-opus-5-5` for opencode) and GPT-6 (`gpt-6-astra`, `gpt-6-sol`, `gpt-6-luna` for Codex) are in the model pickers (TUI and web) and `launch -capabilities`. `[claude] default_model = "claude-opus-5-5"` is now honored instead of silently dropped, and Codex sessions accept `--effort max` and `--effort ultra` instead of rejecting them at launch (#2387, thanks @na-bal).

### Fixed

- The web sidebar nests subgroups under their parent group in the same order as the TUI, nests sub-sessions under their parent session, and shares group collapse state with the TUI (#2347, thanks @dbeaudoin).
- Moving a running session to another account slot from the Edit Session dialog no longer silently does nothing on the first try: a background status poll landing while the confirmation was open used to cancel the switch (#2344, thanks @scottyallen).
- A Codex session whose pane still shows earlier text quoting "esc to interrupt" is no longer held busy over a live prompt; only a current Codex status or interrupt line counts as work in progress (#2351, thanks @p4p3r).
- A remote with a large session fleet is no longer reported unreachable when its SSH ControlMaster runs out of channels: a read-only command refused a channel is retried once over a dedicated connection (#2355, thanks @barjatiyasaurabh).

### Internal

- `go.opentelemetry.io/otel/sdk` 1.44.0 -> 1.45.0 (#2376). Dependabot holds `golang.org/x` minor bumps until the Go 1.26 toolchain move (#2390).

## [1.16.18] - 2026-09-26

### Added

- **Anonymous usage data (opt-in).** On the first TUI start you will see one question asking whether to share anonymous usage data (tools and features used, session counts and lengths, active hours, error types, version and OS; numbers are rounded into ranges; never prompts, output, paths, titles, repo, host or user names). Nothing is recorded or sent unless you accept. It goes to PostHog's EU region a few times a day, never on the day you say yes, with IP addresses discarded. See exactly what would be sent with `agent-deck telemetry preview`; turn it off any time with `agent-deck telemetry off` or `DO_NOT_TRACK=1`. Details: TELEMETRY.md.
- `agent-deck telemetry` gains `on`, `off`, `schema` (the full published allow-list, `--markdown` or `--json`) and `level full|basic`; `status` shows the level, local spool, upload schedule and daily cap; `preview` prints the exact PostHog request bodies. `AGENTDECK_TELEMETRY=log` writes would-be uploads locally and never sends. Settings gains a Privacy row and `agent-deck doctor` prints the telemetry state.
- New config keys `[telemetry] level` and `[telemetry] posthog_key` (the latter only for builds without a compiled-in key); `[telemetry] endpoint` now defaults to `https://eu.i.posthog.com`. Builds without a project key record locally (with consent) and never upload.
- `[telemetry] endpoint` changed meaning: v1 stored the full receiver URL, v2 treats it as a base URL and POSTs to `<endpoint>/batch/`. A v1 self-hosted value is asked about again (consent is bound to the endpoint), but update it to the base URL.
- Release builds carry the project's PostHog key, compiled in from a repository secret; builds from source have none and never upload unless `[telemetry] posthog_key` or `AGENTDECK_POSTHOG_KEY` is set. `agent-deck telemetry status` shows where the key comes from (`Project key: compiled-in`, `environment`, `config` or `none`) without printing it.
- `[worktree] checkout_git_config` passes `key=value` entries as `git -c` to the commands that create and check out a new worktree, for example `core.hooksPath=/dev/null` to skip a Git LFS post-checkout hook or `checkout.workers=8`. Nothing is written to the new worktree's config; global config only (#2366).
- The web UI can move a session to another group: the Edit dialog has a group field, backed by `POST /api/sessions/{id}/move`, and resolves the target group the same way as `agent-deck group move`. A toast says when the new group's Claude config dir needs a restart to apply (#2368).

### Changed

- The consent question now has two buttons with **Share anonymous data** highlighted: Enter confirms the highlighted button, `y` shares, `n` or Esc declines (remembered), Ctrl-C asks again next time, and other keys are ignored. Everyone who answered the earlier schema 1 question is asked once more, because the schema changed (schema 1 counted every key, even Enter, as no).

### Fixed

- Copies made inside a session pane with OSC 52 (tmux copy mode with `set-clipboard on`, Claude Code's selection) now reach the browser clipboard in the web UI on any device, not only on the host. Only writes are honoured; a pane can never read the viewer's clipboard (#2370).
- In the web terminal, Option-drag selects text even while the program in the pane captures the mouse, and a finished selection is copied to the clipboard (#2372, thanks @bautrey for #2373).
- A global `~/.agent-deck/config.toml` reached through a symlink (the file or the whole directory, as a dotfiles checkout does) is no longer mistaken for a directory-local config, which made every worktree session fail with "invalid directory-local config" (#2367).
- Hook events from a Codex sub-agent thread no longer drive the session's status when it is loaded at startup or read from cache (a rollout that gains its sub-agent metadata later is rechecked), and tmux teardown treats a failed kill as success only when tmux reports that exact session or server missing (#2374, thanks @jwiegley).

## [1.16.17] - 2026-09-25

### Fixed (status lights)

- A Codex sub-agent finishing its turn no longer flips a working session to waiting or raises a false inbox event for its parent.
- A deck started inside a private tmux server no longer reports live sessions on the default server as errors. When the current server cannot establish that a session exited, its last known status is kept.
- The startup watchdog no longer respawns a healthy Claude pane: accepted hook events end the startup phase, and an overdue pane is checked for a live prompt or busy indicator before it expires (#2361, thanks @tarekrached for #2362 and #2364).
- Session status lights across Claude, Codex and pi: Claude sessions sitting at the prompt with only background shells left are waiting (substate `background-work`) instead of running; Codex's `• Working (… • esc to interrupt)` line above the composer counts as running, but the same text inside Codex's own transcript does not; unsent drafts and pi's status line count as a prompt; an idle pi session whose last answer names `delegate_task` no longer reads running; stale remote rows, headers and the running pill no longer show a full-colour green (status-detection audit 2026-09-23).
- **Remotes need this update too.** A remote row is the remote's own verdict, so a remote still on 1.16.16 or older keeps showing idle Claude sessions with background shells as running, whatever version the controller runs. Update the remotes (`agent-deck remote update --all`) to clear it.

### Fixed

- `session list --json` and remote listings no longer probe tmux once per stopped session. Stopped rows report `status_source: cached`; refreshed rows report `status_source: live`. A 300-session list improved from 3.2 s to 0.1 s on g14.
- One-shot harness panes keep their output when the process exits immediately, so headless replies are not lost.
- Dialogs for Edit, Settings, MCP, Skills, Local Search, Recall, Fork and first-run setup fit at 80x24 and 60x15. Tall dialog bodies scroll around the focused field while the title and wrapped key hints remain visible.
- Narrow rows preserve complete session names, put generated names before task descriptions, fit fork badges and mark the selected group in the gutter.
- The active filter, time range and view remain visible; selected rows keep the help footer; an empty filter says "No sessions match"; a stopped preview says "Process Exited".
- Jump hints use the gutter, overlays are centred, the session switcher stays out of the preview, unreachable remotes show their reason first, and search and group numbers match the list. Local Search keeps its top border at every size.
- The header tally, group preview and filter pills count every row the list draws, including starting and queued rows.
- Tree connectors are computed from the final visible list, including nested sessions and window rows (#2363, thanks @AdamiecRadek).
- Groups reorder among their siblings, so a root group can move past one that has subgroups (#2346, thanks @scottyallen).
- Large session lists remain responsive: status readers do not block behind tmux probes, Codex ownership uses one tmux query, and periodic status work is bounded per tick while visible rows and fresh hook evidence refresh first.
- The update banner no longer offers Ctrl+T while the background update is still running and would refuse the key. It now says what the run is doing (finishing the update, nudging remotes to update, or the remote sweep), and pressing Ctrl+T during the run queues the restart for when it ends (#2336).
- The preview of a remote session now shows the account that session runs on, with its usage and when it was polled. When that is not known it says so plainly ("accounts not polled yet", or that the remote runs an older agent-deck). Pressing the context inspector key on a remote session shows a notice instead of doing nothing.
- A shared session with two people attached no longer stays frozen at the size of someone who already left, which showed everyone a small box of dots. agent-deck's own background tmux client used to take the place the window follows; it now hands that place back to a person. Nobody's terminal is ever resized.
- The deck now checks every rebuild for a duplicate group or session row and logs `duplicate_list_row` (throttled) when one appears. Set `AGENTDECK_DUMP_ROWS=<file>` to write every list row to that file for a bug report.
- Devanagari and other complex-script text in the preview can no longer wrap a row and corrupt the deck (repeated header blocks, text spilling into the session list). The new opt-in `[tmux] indic_zero_width_marks = true` (tmux 3.6 or newer, off by default) makes tmux measure Indic vowel signs the way Claude Code does; turning it off removes exactly the entries agent-deck added (#2334).
- `agent-deck update` no longer gives up on a slow connection after two minutes. The download now times out only when it stalls, resumes where it stopped on retry, shows progress in a terminal, and refuses an oversized download.
- `install.sh` reads the latest version from `tag_name` again instead of picking up `eyes` from the release reactions, and the asset list in its failure message is correct (#2359).
- Opening the MCP Manager on a tool that does not support it now shows a footer notice instead of doing nothing (#2358, thanks @karaaslanz).
- The conductor bridge recreates a missing conductor with the agent from its `meta.json` (for example Codex) instead of Claude, and refuses to recreate it when that metadata is unusable (#2352, #2354, thanks @p4p3r). An unknown agent or a stray invalid byte in `meta.json` no longer hides the conductor from the rest of agent-deck; it is still listed and a warning goes to the log.
- Terminal replies such as `?61;4;6;7c` no longer leak into the session prompt when you switch sessions quickly. Only one reply of each kind reaches tmux per attach (#2356).

### Core (for the upcoming Mac app)

- `recall timeline` / `recall follow` answer with typed rows read straight from the native Claude Code or Codex transcript, whatever the index or its deferral state: queued and absorbed mid-turn messages, hook and inbox injections, slash commands, turn footers, compaction, sub-agent sidechains, Codex `item_completed` and task lifecycle, stable native ids, `--since/--limit/--tail`, and a `--status` frame from a read-only pane capture. `--v1` keeps the previous shape. Still behind `[recall] enabled` (docs/recall-timeline.md).
- `events follow` carries `session.status` (from/to/tmux_session/changed_at) and `session.turn` frames from every status owner behind `[macapp] status_events`, one frame per edge, filters with `--kind`/`--session`, and never prints `"data": null`; `events publish` accepts the `macapp.*` namespace behind `[macapp] plugins`; `events stats` counts per kind (docs/events.md).
- `session send --queue` returns a `send_id` at once and a background worker delivers when the target is idle, at most once (a restarted worker never retypes), never silently: every send ends landed, failed or settled with a reason; `session send-status <id>` reports queued/typing/typed/submitted/landed/failed, `landed` only on transcript evidence, `failed` only when nothing was typed. `session send --image <path>` attaches images for Claude Code and Gemini (docs/macapp-core.md).
- `session send` to a busy Claude Code session no longer waits for the turn to end and then reports a false "no evidence of delivery": Claude queues typed input, so the message is typed at once and verified within about a second (`delivered`, `queued` or `unknown`, never `failed` without positive evidence). Codex, Pi, shell and unknown harnesses keep the guarded path. A plain `session send --json` now returns in tens of milliseconds with a durable `send_id` and `verdict`, keeping the documented `success`/`delivery`/`submitted`/`confirmation` keys; queued sends get one transcript watcher each so a stuck first message never holds the rest (docs/macapp-core.md).
- Codex sessions track their live rollout after the trust prompt, bound only to the session's own thread; `session show --json` gains `transcript_path` and `transcript_ids`. The double-send refusal stays on every Codex send; `--codex-composer-fallback` opts into the composer path only when the identity is provably unavailable.
- New `harness list/status --json`, `limits --json` (behind `[macapp] plugins`) and `config get/set/schema --json`, and a favourites flag (`session set <id> favorite true`) (docs/macapp-core.md).
- Recall timeline and follow commands expose ordered, typed native conversation events with a resumable cursor for local chat clients. Both remain behind `[recall] enabled`.
- `session start`, `session stop`, `session restart`, `list` and `group list` now run through a typed command registry (`internal/core`). Their output is unchanged; `--json=envelope` prints a response envelope with a stable error code instead of the legacy JSON. See docs/core-registry.md. `AGENT_DECK_CORE_REGISTRY=0` switches back to the previous handlers.
- Conductor heartbeats now wake only when a local child's waiting or error state or the conductor inbox changes, and unchanged ticks send nothing. Teardown and `heartbeat_enabled = false` stop the timer cleanly, also for a conductor whose `meta.json` names an agent this build does not know. Heartbeat tick and send failures are logged once until recovery, and a failed send is retried on the next tick (#2348).
- `agent-deck update --check --json` now reports `auto_update_remotes` (the effective `[updates]` setting, on by default) next to `auto_install` and `auto_restart`, so a release gate can verify all three hands-off update settings from one command.

### Added

- **`agent-deck events follow --json [--after <cursor>]` streams a new durable event bus.** A new `internal/events` package taps `session.transition`/`session.finished`, `tmux.output`, and `watcher.event`/`watcher.health` into a profile-specific append log at `<data-dir>/bus/<profile>/` (see `docs/events.md`). Existing event, inbox, outbox and database writes remain in place. A bounded queue keeps producer calls asynchronous, while batched appends under a file lock give simultaneous processes unique cursors without syncing every tmux output line. `events stats --json` reads persisted drop counts across processes. A normal process shutdown drains accepted taps for up to two seconds; followers can resume from a retained cursor across restart and rotation.
- `agent-deck daemon serve|status|stop` serves the command registry and the event bus on a 0600 unix socket in the profile runtime dir: framed JSON with a per-connection token, owner-uid peer check, single-owner lock with stale-socket takeover, and `subscribe` streaming `events follow` frames resumable after a cursor. Direct mode stays the default; `[core] daemon = true` sends `--json=envelope` requests to a live daemon and runs them in process when none answers. See docs/daemon-protocol.md.

### Fixed

- `session send` to a Codex session works again after its first turn and at a fresh composer. Codex 0.155's ephemeral title-generation thread fires the same turn-complete notify but never writes a rollout, and when it landed last it took over the session's identity, so every send failed with "current rollout generation is unavailable". A turn-end that names a thread without a rollout is now ignored: it no longer replaces the session's hook status or anchor, so a title completion that arrives mid-turn cannot release `session send --defer-if-busy` into the running turn. A fresh composer, whose rollout does not exist yet, is identified by the thread writer lock its live Codex process holds, so the first send no longer fails with "Codex session identity is unavailable". A Codex send now counts a new turn in its rollout as the submission, so `--json --wait` returns the exact accepted-turn receipt instead of "delivered, confirmation unknown".

## [1.16.16] - 2026-09-20

### Fixed

- Remotes now receive a new release through a temp file that is checksum-verified and started once before it replaces the old binary, so an interrupted transfer can no longer leave a broken agent-deck behind. The old binary stays in place and the transfer is retried instead (#2340).
- Restarting the web daemon can no longer kill a remote sweep in flight, and only one updater runs at a time (#2340).

## [1.16.15] - 2026-09-20

### Fixed

- Recall's background first indexing no longer reports "done" after a few sessions; it keeps going, slice by slice, until every folder of every user on the machine is indexed, and `recall status` shows real progress (#2337).
- Remote session rows show how old their status is and the health line names the slow step when a remote polls slowly; the new stats request is only sent to remotes that understand it, older remotes keep polling as before (#2333).
- Refreshed web visual baselines (#2338).

## [1.16.14] - 2026-09-20

### Added

- Recall phase 4 (behind `[recall] enabled = false`): enrichment and classifiers run on the index rows, search across remotes (`recall search --remote <host>` / `--all-remotes`) with opt-in card sync, `recall context <session> --into current` hands a session's brief to the one you are in, and `agent-deck recall mcp` exposes search/show/context over MCP (#2320). When Recall is switched on, old sessions are indexed in the background on their own, slowed down under load instead of refusing (#2331).

### Fixed

- The deck no longer shows duplicate group or session rows or repeated preview blocks while a remote refreshes (#2330).
- The profile store root is chosen by an explicit, stable rule, never by a bare directory stat: an empty `~/.local/share/agent-deck/profiles/<profile>/state.db` beside a populated legacy `~/.agent-deck` store no longer hijacks every new CLI, hook and daemon process (twice on 2026-09-19/20 the fleet looked wiped from the CLI while the TUI kept running on the legacy store). When both roots hold profiles, the marker `profiles/.active-root` that `agent-deck migrate-paths` now writes pins the XDG root (the legacy copy it leaves behind is ignored, however many rows it keeps); without a marker the legacy root stays active and a WARNING names the remedy. The only automatic protection is an empty store beside a populated one, which is a stray: the populated root is used. An unreadable store counts as unknown, never as empty. `migrate-paths` sets an empty stray XDG `profiles/` aside (`profiles.stray-<timestamp>`) before copying, so the remedy the WARNING names works on the incident layout. A second store for a profile is never created implicitly, the TUI's startup reviver no longer opens a store before the outer-tmux guard, the TUI and notify daemon log `store_selected` (plus a WARN naming a stray or unreadable store) once per process, every other CLI process prints the WARNING once on stderr (hook and completion handlers stay silent), and `agent-deck doctor`/`health` report both roots with real session counts, the marker, unreadable stores and the active root. Already-migrated users get the marker by rerunning `agent-deck migrate-paths --force` once; older binaries keep resolving the XDG root by the bare `profiles/` stat (#2323).
- Configured tool status detection is restored when sessions are reloaded (#2322, thanks @tignear).
- The embedded preview fits again after a session restart (#2327, thanks @karaaslanz).
- The archive confirmation reads as archiving, not deleting (#2328, thanks @dbeaudoin).

## [1.16.13] - 2026-09-19

### Added

- Recall (behind `[recall] enabled = false`): a local index of every session's conversation across Claude Code, Codex, Pi, Gemini, OpenCode and Hermes. New commands `recall backfill|sweep|status|sessions|search|show|open|gc|rebuild`; new sessions land automatically through the stop hook, and `G` opens Recall search in the deck. The agent-deck skill gained a Recall section. Measured: 3.4 GB of transcripts indexed in under 40s into ~125 MB, with searches under 100ms; see the PR bodies for details (#2314, #2318).

### Fixed

- The self-update no longer boots out its own launchd service: the headless web daemon's own updater used to take `com.agentdeck.web` down with it and leave it unloaded, so that agent is now deferred and re-registered by the next update run outside it (timer, TUI), with bounded bootstrap retries and a second-miss failure. Every unattended update run also keeps an append-only update audit log. The startup remote sweep is throttled per controller version and reports the reason for every skipped or deferred sweep. Control-pipe reconnects are budgeted per session instead of storming. A TUI that has had a newer build on disk for two hours without restarting reports it through a heartbeat that `agent-deck update --check` surfaces (#2312).
- Width-aware footers and dialog wraps at 80/120 columns (#2313).
- The Go telemetry `TempDir` test race (#2315).

## [1.16.12] - 2026-09-19

### Added

- Recall phase 1: session hints, tags and links, `add`/`launch --hint/--tag/--ticket/--why`, `session annotate`, remote `session annotate`, behind `[recall] enabled = false` (#2310).

### Fixed

- Auto-update restart no longer kills the remote sweep, zombie lock holders count as dead, and the reviver waits two samples after a deck restart (#2308).
- Letter hotkeys work on a non-Latin (ЙЦУКЕН) layout, explicit bindings win (#2307 by @na-bal, via #2309).

### CI

- Release eval gate and non-required checks repaired (#2305).

## [1.16.11] - 2026-09-18

### Added

- Account and harness switching now works for sessions a remote deck owns, the same way it does locally. `Shift+P` on a remote row opens the Edit Session dialog bound to that remote: the account row lists the remote's own slots, saving a changed harness or account previews the switch on the remote (`session switch-preview --json`) and shows the same "Switch Account?" / "Transfer Context?" confirmation fed by that answer (its losses, warnings and refusals verbatim), and confirming runs the remote's own `session switch` with the same guards it has locally (ownership revalidation, managed-source refusal, journal). Results are reported as verified, pending or failed with the remote's status and `recovery_required` flag; the row updates through the pushed remote events. The CLI forwards `remote <name> session switch|switch-preview|switch-account` with a closed option set, so no local path or credential can reach the remote's switch engine. `accounts --harness codex` lists Codex slots. A cross-harness preview now refuses (`target-harness-missing`) when the target harness is not on the host's `PATH`, before anything is staged, journaled or archived. `session switch --json` reports `source_archived` / `source_superseded_by` in every cross-harness shape (success, pending and the recovery-required failure after the source was already superseded), and the TUI states exactly what happened to the source (#2274, refs #2170).
- Remote session creation uses the owning host's versioned capability catalog for account, model, MCP and worktree options, validates requests before creation, and rolls back failed startup queries (#2275).
- Web UI: select a group in the sidebar for stats and group-aware new-session creation (working directory, tool, model prefilled from the group), including archived sessions and a stopped-status filter chip (@dbeaudoin, #2047).
- Added `agent-deck completion bash|zsh|fish` — shell completion for commands, subcommands, and live resource names (sessions, remotes, profiles, groups, agents) (@boyvinall, #2085).
- Add Muse Code CLI as a builtin agent tool with launch, status detection, and restart-resume support (@MauriceDHanisch, #2095).
- `session send` to a live Claude Code session can now deliver over Claude's own messaging socket instead of typing into the tmux pane (opt-in via `send_transport = "auto"`), cutting no-wait send latency roughly 5x with automatic fallback to the tmux path whenever the socket isn't verifiably safe to use (@tarekrached, #2100).
- Add `agent-deck inbox dead-letter list|show [--json]` to inspect physical dead-letter and unowned-ledger records, raw bytes preserved (#2111).
- Add opt-in `[ui].embedded_terminal` layout: a persistent session sidebar with an interactive embedded tmux pane (Enter to focus, Alt+Enter for full-screen attach, Ctrl+Alt+B to toggle sidebar, Ctrl+Q to return), off by default (#2118).
- Add CI stalled-notify workflow: labels fork PRs `needs-ci` and pings ntfy when a gating workflow sits at action_required awaiting maintainer approval (#2142).
- Add advisory-only structural delta check (sentrux) to PRs touching source files; never blocks merge (#2149).
- Ship the GitHub event watcher as an opt-in conductor daemon (`conductor/gh-watcher/`) — polls repo events with ETag dedup, paces/coalesces/bursts delivery, and forwards lean `[github:...]` triggers to the conductor; off by default (#2150, closes #2134).
- Added `agent-deck usage` to show remaining Claude subscription quota (5h/7d windows) from statusLine-ingested rate_limits data, with a new `internal/quota` cache — no network calls, no token estimation (@FreakySurgeon, #2192).
- CLI: `list --json`, `list --all --json`, and `session show --json` now include `codex_session_id` and `resolved_codex_home` for Codex-compatible sessions, so external tools can locate a session's rollout JSONL without reimplementing `CODEX_HOME` resolution (@efenex, #2256).
- Add local runtime health metrics and performance budgets, surfaced via `agent-deck health` (#2289).
- Add `agent-deck remote update --from-build <dir>` to install verified local three-platform builds (darwin/arm64, linux/amd64, linux/arm64) onto remotes without publishing a release, with downgrade guard, checksum/version-verified atomic install, and correct local-build-vs-release precedence for restart watchers (#2291).
- The remote preview panel now shows the remote agent-deck's live version and stats, with the panel and header content configurable (#2274 groundwork).
- Added a durable accepted-turn receipt so `session send --json --wait` on Codex correlates late replies to the exact accepted turn instead of delivering stale output (@p4p3r, #2279).
- Add an opt-in `accounts` field to the shared preview-field vocabulary (`[ui.remote_preview].fields` / `[ui.header].fields`): named Claude account slots with live 5h/7d usage read from each slot's on-disk quota cache, gathered remote-side so the controller never fetches usage itself (#2274 groundwork).
- Add a context inspector: `agent-deck session context [--json]` and a TUI `C` key render what a Claude or Codex session's transcript, memory and instructions currently hold, with a verified-parity harness against the live host (#2011).
- Add `agent-deck session metrics <id|title> [--all] [--json] [--since 24h]` (also `remote exec <name> session metrics`): per-session turn, waiting-time, send-outcome, restart and dead-letter numbers derived from the local session event journal for evals, with nothing probed live.
- Add an alternate-session toggle (`` ` ``, swaps with the previous session vim `Ctrl-^` style) and an MRU walk (`Alt+←`/`Alt+→`, steps back/forward through recently used sessions) to the TUI, both crossing group boundaries and backed by the persisted `last_accessed` column so the order survives a restart; `agent-deck session recent [--json]` is the CLI counterpart (#2058).
- `session output` (and `--pane`) default text is now safe to feed back into an agent: ANSI escapes are stripped UTF-8-safely (multi-byte and combining characters survive byte-exact) and the output is capped at `--max-tokens` (default 25000). Long output keeps its beginning and end around an explicit "output omitted" seam and ends with the path of the full output retained on disk; every read is recorded in `logs/session-output-reads.jsonl` (rotated at 4 MB). `--json`, `-q`/`--quiet` and `--copy` still carry the complete, unstripped source, so remote pane previews and clipboard copies are unchanged (#2050).
- The `accounts` preview field scales: a summary line (`accounts  7 slots · 5h lowest 8% · 1 stale · 2 unknown`) followed by one aligned row per slot (name, 5h, 7d, age or reason), most-loaded first, capped to the pane height.
- Opt-in `ssh` field for `[ui.remote_preview].fields` and `[ui.header].fields`: who is connected to the host over SSH right now, per user (`ssh  carol ×2 since 09:10 · alice ×3 since 08:54`), gathered by the host's own `system stats --json` (new `ssh_sessions` list from `who`; Linux and macOS, no root) and shown as `ssh  unknown (remote older than 1.16.11)` when the remote does not send it. The default field lists are unchanged.
- Add `pi` as a supported conductor agent runtime (`conductor setup <name> --agent pi`): AGENTS.md instructions, no clear-on-compact (pi has no auto-compaction to block), and identity injection via pi's own `--append-system-prompt`. Registry-driven — heartbeat, bridge send/read, and `conductor list` already work tool-agnostically (closes #2297).
- pi (`pi-coding-agent`) sessions now get event-driven status like claude/codex/gemini/hermes/cursor do, instead of status guessed from the pane. `agent-deck pi-hooks install` writes a small agent-deck extension into pi's global extension directory; it forwards pi's `session_start`, `turn_start`, `turn_end` and `session_shutdown` events, and agent-deck prefers that signal whenever it is fresh, falling back to pane detection when it is not. `pi-hooks status` and `pi-hooks uninstall` round it out (#2222).
- Harness context-level controls (`none`/`primer`/`full`) with global < group < session precedence (`[launch].context_level`, `[groups."<path>"].context_level`, `session set <id> context-level`), on top of the rc.6 identity injection. `agent-deck session primer [id] [--json]` inspects the resolved level, its source, and the exact primer/identity text a session receives (#2260).
- Directory-local `.agent-deck/config.toml` overrides for `[worktree]` settings (`default_location`, `path_template`, `sparse_checkout`): a file placed in a repo, or in a workspace-parent folder that holds sibling worktree checkouts, is discovered by walking up from the session's target directory (to `$HOME` or the filesystem root) and merged over the global config, nearest file wins per key. An explicit `--location` flag still overrides an inherited `path_template`. Unknown keys/sections in a dir-local file are refused with a clear error (fail closed). New `agent-deck config show --effective [path] [--json]` prints the merged settings and which file supplied each one (#2093).
- Oh My Pi (`omp`) is a first-class harness: it appears in New Session, the setup wizard and settings, gets its own options panel, readiness detection, model support, identity injection through `--append-system-prompt`, and native fork from both the TUI and `session fork`. Documented in `docs/tools/omp.md` (#2054, requested in #1977 by @khiladisngh).
- Windows opened by hand inside an agent-deck session (`prefix c`, an agent's own `tmux new-window`) get the same `window-size`/`aggressive-resize` policy as the first window, through one server hook in a reserved slot (`after-new-window[2259]`) that never shadows your own hooks; invalid `[tmux.options]` values are logged, not applied. New `agent-deck tmux-hooks install|uninstall|status` (#2259).
- `agent-deck usage` gains the Z.ai/GLM Coding Plan provider and `--refresh` (@FreakySurgeon, #2193).
- `session window close <id> <window> --yes [--json]` is the CLI counterpart of the window-row `d` action, with structured JSON on refusals.
- `docs/ROADMAP.md` lists the items parked for the next cycle, and the README gains a contributor front door (how to file, what gets merged, what the review bar is).

### Changed

- Group and session-path dialogs now offer fzf-style fuzzy path suggestions with live filesystem completions, instead of plain substring filtering (@ArgusGuardian, #2072).
- `ci`: Dependabot patch/minor bumps auto-merge once required review + CI are green (no gate change) (#2141).
- `ci`: the go-test workflow names failing tests (known flake vs new failure) with an exact repro line in the job summary (#2145).
- Tool icons and colors now come from the tool registry (built-ins plus `[tools.<name>]` config), so a custom tool's icon/color show consistently everywhere and adding a tool needs one line instead of two switch statements (#2146).
- `fix(ui)`: `GetToolStyle`, the function every row-render call site actually uses, now resolves a custom tool's registry-declared color the same way `ToolColor` already did, instead of silently falling back to the hardcoded style cache (#2136).
- `docs(tui)`: copy/text-selection keys get their own help section, YOLO toggle documented, TUI reference reconciled with `help.go` (@borng, #2229).
- `perf(conductor)`: drop already-drained polling turns instead of re-emitting them (#2051).
- `test(web)`: refresh the settings drawer visual-regression baseline (#2103, #2056).
- `docs(skills)`: describe Codex project support (#2225).
- Add a Docker-based functional check suite (`make check-functional`, `tools/funccheck`) that drives a built binary through the TUI's real screens and asserts against golden output, plus a CI workflow that runs it (#2292).
- Add an isolated synthetic fleet performance suite (`make bench-fleet`, `tools/bench`) with a committed baseline and a CI workflow that distinguishes measurement failures from advisory regressions (#2293).
- `perf`: group activity is now aggregated once before walking ancestors instead of re-walking per session, cutting large-fleet group-status cost (#2294).
- `launch -m/--message-file` now reports "pane exited before delivery" (with the recorded reason and elapsed time) instead of a misleading "paste-buffer failed, delivery is indeterminate" when the pane died before the send was attempted (#2217, fixes #2215).
- Status lights and substates for the six defects the 2026-09-17 read-only audit of 92 live sessions found: the idle Claude footer ("… +N lines" + "/clear to save Nk tokens") no longer reads as `running`; the codex `■ You've hit your usage limit …` banner is `error` / `usage-limit` (with the retry time in the new `substate_detail`), a codex login-required banner is `error` / `auth-401`, and both clear once a later turn is submitted; a Claude auth/model banner clears once a LATER prompt is submitted (the failed turn's own banner stays current); the feedback survey, the trust-folder dialog and the codex model picker are `interactive-menu`; and a Claude session whose hook file still says `running` while its pane shows a finished turn no longer holds the light green — two pane samples of the finished turn (≥3 s apart) flip it to `waiting` with substate `hook-lag`, taken from the pane reads the CLI already makes (`list --json`, `session children --json`/`--follow`, `status`, `session show`, `fleet verify`; the running hook fast path itself reads no pane, and neither does the children summary the parent's UserPromptSubmit/SessionStart hook injects) and persisted on the instance record so the CLI, the daemon and the TUI agree; a busy pane seen in the same pass wins over the record, and samples are ordered at millisecond resolution so a busy capture in the same second as another process's idle sample still clears the evidence. This is a disclosed tie-break: why the Stop hook arrives late in that situation is not known.
- The hook handler keeps an append-only per-instance hook event history at `~/.agent-deck/hooks/<id>.events.jsonl` (last 200 events: time to the millisecond, event, status, session id, pid) so a late or missing Stop can be traced after the fact. Nothing reads it on any status path; `[health] enabled = false` in config.toml turns it off together with the health sampler.
- `substate_detail` (free text for the substate, today the codex usage-limit retry time) is emitted beside `substate` by `list --json`, `session show --json`, `status --json --verbose`, `status --stale --json`, the web `/api/menu` (`substateDetail`) and the remote sessions feed. Omitted when empty, so existing consumers are unaffected.
- `refactor(web)`: web panes and feature routes now register through one table each instead of scattered per-handler wiring, closing #2137 (#2147).
- `docs(skills)`: refreshed the agent-deck, fleet and session-share skills against v1.16.11-rc.2, plus added evals for them.

### Fixed

- A shell session started with a `--wrapper` (or a tool wrapper) and no command no longer gets agent-deck's environment export line typed into the wrapper's program on start: the wrapper owns the pane and already carries the account export, so the typed line (and its Enter) reached whatever the wrapper ran as input. Seen as an empty submitted line before anything was typed (`TestNativeSSHAttachLifecycle`).
- `agent-deck notify-daemon`, `remote add`, and `creds-refresh` no longer mutate state on a bare trailing `--help`/`-h` (closes #2025).
- The context bar no longer presents a window inferred from the model id as a fact, and never reads above 100%. A percentage from the model-id table is marked `≈` and "inferred" (`session context --json` carries `window.inferred`); a reading above the window is shown as over-limit with the disproved figure named, and the window is reported unknown from then on, because a turn the transcript held is a lower bound the id cannot argue with. The conductor's proactive `/clear` now fails closed: it arms only on an established window (`AGENTDECK_CONTEXT_WINDOW`, or a size the harness reported), never on an inferred, unknown or disproved one, and logs why once per session. Unrecognised model ids get no 200k default any more. Deriving the window purely from observed usage is a follow-up (#2026).
- `fix(tmux)`: bound stalled startup handover — a pane stuck mid-handoff no longer holds the startup-timeout watcher past its own generation (#2052).
- Codex turn dedup now uses persisted hook generation/sequence instead of collapsing to running→waiting, so back-to-back Codex completions aren't merged into one notification (@benbergg, #2057).
- Open Shell Here windows now inherit the session's configured tmux sizing policy (window-size/aggressive-resize) instead of tmux's global latest/off defaults (#2120).
- Detect pi's "Working" banner (horizontal-rule spinner frame, whole-pane scan) as busy in headless status probes, fixing false "waiting" status for pi sessions on remote/headless hosts (@barjatiyasaurabh, #2154).
- Open `AskUserQuestion`/permission menus are now classified as their own interactive-menu substate instead of being read as idle-at-empty-prompt (closes #2185).
- Shared attach: two people on one session (the maintainer through the remote deck at 200x60, a teammate from a terminal at 120x40) each see it full-size while they use it. The window now follows the client that most recently attached, typed or resized (`window-size=latest`; `largest` + `aggressive-resize` on a tmux without it) instead of being pinned to the smallest client, which boxed every larger terminal into a corner with dots (#2186's `smallest`) or to a synthetic size no client could show (the earlier `largest`). Because window-size is a per-window option that `resize-window` flips to `manual`, the policy is applied to every window at creation (the initial window, Open Shell Here windows, and windows opened by hand through the `after-new-window[2259]` server hook from #2259, all from one policy table) and again before every attach (TUI Enter, `session attach` on a remote, the web and embedded clients, Shift+Enter windows), which also corrects sessions an rc.6 build created with `smallest`. One window still has one size, so the terminal that is not being used shows the other person's size: clipped if it is smaller, the pane in the top-left corner with dots around it if it is larger, until you type or resize (that is tmux; no policy gives two differently sized terminals a full window at once, and nothing resizes anyone else's client). An attach whose window still comes out smaller than the terminal logs the other clients and their sizes; nobody is ever detached (@siraben's #2186 kept for crossed dimensions: `latest` never produces a size no client has). The web, embedded and Shift+Enter attaches honour `[tmux.options]` (`window-size = "smallest"` opts out) like every other path.
- Viewers indicator: who else has a session open. `👁️ N` on the session row and `viewers: ashesh (200x60, active 5s ago) · yasir (120x40, 3m ago)` in the preview, from `tmux list-clients` (agent-deck's own control pipes excluded; the tty owner names a viewer on tmux < 3.2); `session show --json` gains `viewers` and `list --json` carries it to remote decks (an older remote shows `viewers unknown (remote older than 1.16.11)`); `session viewers <session> [--json]` prints it (also over `remote <name> session viewers`); and the terminal that attaches gets a one-line `also viewing: yasir (120x40, …); the window follows whoever types` on its tmux status line. A stopped session has no viewers (`none` / `[]`) on every path; `unknown` only means tmux could not be asked. The row badge reads a per-socket cache that asks tmux at most once per two seconds and backs off (up to 30 s) while a socket's server is down, so a deck of stopped sessions never forks tmux per frame. Remote viewers refresh with the listing, up to 15 s behind.
- Codex session cards no longer stick on stale yellow "waiting" after a turn completes; the web dashboard now reflects live running/error state without needing a restart (@florentbo, #2190, closes #2189).
- `session start`/`session restart` now detect a sandbox (remain-on-exit) session whose initial command exited immediately instead of reporting a false success; `add --json` now reports `started: false` explicitly (closes #2202).
- Restart bookkeeping now writes to the profile that owns the instance instead of the process-global database, fixing lost tmux-name updates for non-default profiles (@jwiegley, #2206).
- `remote sessions --json` now returns a stable `{sessions, errors}` envelope, accepts `--json` after a positional remote name, and exits nonzero when any remote fails (@jwiegley, #2207).
- A queued remote-agent request cancelled just as capacity freed could still start and mutate state (@jwiegley, #2208).
- Web event streams recover automatically after network or service outages (@kickinrad, #2227).
- Six remote-command defects fixed together: honest version/stats labels when builds differ but the release matches, `remote sessions --json` prints `[]` instead of `null` for zero sessions (including the forwarded `remote <name> list --json` path), the TUI no longer opens on a non-TTY for an unrecognized command, `shell` is accepted as an alias for a plain shell session, and a legacy remote's New Session dialog offers the full built-in tool list instead of collapsing to a single shell pill.
- `session send` never reports "NOT delivered" without evidence: delivery now has three outcomes (confirmed, delivered-unconfirmed, failed) so a delivered message on a target with no queue placeholder, or a shell send with no capture signal, is no longer misreported as failed (closes #1793).
- `list --json` prints `[]` instead of `null` when there are no sessions (@efenex, #2277).
- Restart now imports the transcript from another config dir instead of silently starting a blank conversation when a session resumes under a different account/config dir (@scottyallen, #2280, closes #2269).
- Prune orphan hook artifacts and bound kqueue descriptors (#2287).
- Remote polling and SSH client cleanup are now nonblocking, with auth-pause/retry (`remote list --retry`, TUI `R`); restored session snapshots no longer report stale live status (#2288, fixes #2285).
- Share Codex status scans and skip list metadata discovery instead of duplicating both per session (#2290).
- Quick-create (Ctrl+N and zoxide quick-create) now preserves custom tool identity and configured command instead of reverting to the raw binary (@muffadal53, #2298, closes #2199).
- `session switch` now persists the account atomically, archives stale destinations, and unblocks retries after a failed journal write.
- Wrapped session process trees are tracked with a spawn-time ownership receipt for verified descendant cleanup (#2272).
- Session sends report queued delivery truthfully and bind `--wait` and `--stream` replies to the submitted turn (#2273).
- Panes now assert their own working directory with `cd --` instead of trusting the tmux server's `-c`, fixing spawns landing in a dead directory once the server's own cwd was unlinked (#2214).
- `session output` no longer leaks an unrelated, older session's transcript for a freshly spawned session that shares a Claude projects directory but has no transcript of its own yet (#2299).
- `session output` for a session record whose start time is unknown no longer falls back to a sibling session's transcript; recovering a session's own transcript after a `/clear` rollover still works (@samratashoka007, #2303, refs #2299).
- `launch -c claude` into a directory Claude Code has never opened interactively no longer dies silently on the folder-trust dialog; the trust dialog is now pre-accepted before launch like the conductor and worktree-parent paths already do (#2102, closes #1892).
- A vanished pane now consults the last hook-recorded completion before classifying it as a crash, so a pane lost right after a Stop hook fired reports stopped instead of a false error (#2091).
- `launch --message-file` (and any other multi-line send to a Claude-compatible target) no longer reports success when a slow-mounting composer swallows the leading bytes of a paste. The framed-paste transport collapses whatever landed behind a `[Pasted text #N +M lines]` marker whether the paste arrived whole or was cut short, so the declared `M` is now checked against the message's real physical line count before Enter is pressed; a shorter count withholds the Enter and fails the send with the declared-vs-expected line counts instead of silently submitting a truncated fragment. `launch --no-wait`'s post-send verifier applies the same declared-line-count check against its paste marker: a marker that declares fewer lines than the message is reported as "prompt truncated in transit" instead of a consumed prompt, and a consumed-looking composer with no marker at all for a message that expects one is reported as unknown — neither is ever reported as success (closes #2079).
- Every `launch -m` to a Claude-compatible target reported "prompt truncated in transit" on an intact multi-line paste: the #2079 guard compared the composer's `[Pasted text #N +M lines]` marker against the message's physical line count, but Claude Code prints `M` as the count of hard line breaks in the paste, one less than a message's line count when it ends without a trailing break. The guard now compares against hard line breaks (post CRLF/CR normalization), fixing every intact rc.3 multi-line launch send without weakening the truncation and unknown-marker protections (rc.3 P1, refs #2079, #2071).
- Fixed the transcript check for `session context`/verify paths to look across all account slots instead of only the default one, so a session running under a non-default account slot is no longer misdiagnosed as having no transcript (closes #2301).
- The header's badge/status area no longer overflows or clips when the base-stats content next to it is wide; header layout tests cover the width-aware cases.
- `agent-deck inbox dead-letter --help` (and the parent `inbox --help`) now list `dead-letter` instead of pinning stale examples (closes #2062).
- Added regression coverage for the startup-timeout substate (#1892), the session-layer substate transitions (#2185), and the Codex short-window daemon poll (#2223).
- Kill-window confirm now re-verifies the tmux window's stable id at confirm time instead of trusting the index captured when the dialog opened, so a window that closed and let tmux slide another window into the same index is no longer killed by mistake (#2070).
- The conductor heartbeat's busy/interactive guard now gates on the hook-driven status (`session show --json`'s `hook_status`/`hook_status_fresh`) when it is known, instead of inferring an open picker from pane text alone, closing a gap where the heartbeat could fire into a live `AskUserQuestion` picker (#2080, closes #1981).
- The startup-window prompt bypass now requires an unbroken run of sightings: a poll that could not read the pane, or a session that flaps out of and back into the starting state, resets the count instead of carrying it across the gap (#2078).
- Mark-unread (`u`) no longer reverts to gray on the next reload; the acknowledged flag is persisted (#2211).
- A session created with `--replace` now takes the replaced row's own group slot instead of appending to the end of the group; `session show --json`'s `order` field is also correct for a session auto-detected in a different profile (#2300).
- Add `--primary` to `session output --pane` and `session send-keys`, addressing the session's first tmux window instead of whatever window is currently active there, so redirecting an auxiliary window doesn't also redirect captures and keystrokes meant for the agent (#2257).
- Web UI: the app shell now sizes itself from the measured viewport (`--app-height`/`--keyboard-inset`), so on iOS Safari the tab bar and the on-screen keyboard no longer cover the composer (#2248).
- Conductor pipelines now emit a stage-timestamps JSONL (`conductor/scripts/stage-event.sh`, reported by `stage-report.py`), giving each stage a durable start/end record instead of only log-scraped timing (#2144).
- Remote-created sessions no longer fail with a pane-evidence "tool not found" when the remote host's non-interactive `$PATH` is missing the agent's directory: spawn now safely prepends it. Remote-created sessions also get the same identity block and `AGENTDECK_*` environment as local ones, and the TUI's remote create flow persists an error record instead of dropping a failed create silently.
- The runtime-health footer warning now fires only on a sustained condition instead of a single bad sample; `inbox drain --help` wording is clarified; health reports include `binary_version`; the identity block gains a skills hint and a host line.
- `agent-deck inbox dead-letter retry|purge` and the TUI dead-letter panel now operate on one unified `DeadLetterRecord` shape, gained `--json`, and `purge` skips `_unowned` records instead of deleting them; #2148 workflow revisions; the framed-paste transport's tail-loss guard and `session send`'s guard checks were extended to cover more of the truncation surface.
- Hooks are pinned to stable install paths with lossless self-heal instead of overwriting a hand-edited `settings.json`; the `[DONE]` scanner now also walks account and conductor directories; the inbox consumer takes an flock instead of racing on the same file; a dead-letter record no longer gates a session's liveness check; the hook handler gained an async-hook drift guard; `session send` now takes a per-target lock; and the dead-letter TTL sweep excludes `_unowned` records.
- The remote preview's stats block no longer shifts and cuts itself when one field is wider than the pane: the block was centred against its own longest line (a 7-slot `accounts` line) and then truncated from the right, pushing Host/Sessions/Harnesses off the edge. Body lines now render as one left-aligned block that fits the pane; a long line wraps at its `·` clauses and a list caps itself with `+N more`, so no field can widen the block or hide another.
- The `accounts` field's usage was "unknown" on every host because nothing wrote the quota cache: no account slot's Claude `statusLine` ran `agent-deck usage ingest claude`. `agent-deck hooks install` (and the notify daemon's start-up heal) now wraps every configured slot's `statusLine` as `<agent-deck> -p <slot> usage ingest claude -- <existing command>` (verbatim pass-through, never double-wrapped, pinned to the same absolute binary as the hooks) or installs the plain ingester when there is none; `hooks uninstall` restores the original command (and only removes what install wrote: a `statusLine` object install merely added a command to comes back as it was). `hooks status` reports the feed per slot (wired / not wired / cannot wire / cache age). The wrapper never fails closed: a cache it cannot open (an unusable slot name, no `$HOME`) is a stderr warning and the wrapped command still runs with its bytes and exit status forwarded; the wrapped command sees `AGENTDECK_PROFILE` as inherited, not the wrapper's `-p`. A slot whose config dir does not exist, or whose name the quota cache cannot store (`team.a`), is skipped and reported rather than wired or created. An unknown slot now names the reason — `no feed`, `no data yet`, `unreadable` — instead of "usage unknown".
- The `ssh` field's `who` runs under `LC_ALL=C`: macOS `who` prints the login time in the caller's locale, which an SSH client forwards by default, so a German or French controller polling a Mac read `ssh  unknown` forever.
- A Codex session without `codex-hooks` installed in its CODEX_HOME (every session made through `add` or `remote add`) no longer sticks at running in fresh processes (`list --json`, `session show --json`, the remote agent, each daemon pass) once anything persisted running for it: the tmux pane is the ground truth again for hook-less Codex sessions.
- The Discord/Slack heartbeat no longer presses Enter into a live "choose an option" picker in a Claude session just because an older, already answered picker is still in the scrollback. Only the picker at the bottom of the screen counts (follow-up to @jwr456's #2080).
- Nine visual defects from the rc.6 live audit: the search box no longer splits its border onto a second line, the help overlay drops the unreachable "gg" chord, key rows and startup flags keep their columns and spacing when they wrap, the 80-column footer never glues a key onto its label or leaves a bare key behind, "more below" clears at the real end of the help text, New Session from a remote's root row no longer files the session into a phantom "my-sessions" group, the Account/Command pills in New Session wrap between pills instead of mid-word, and remote-group header rows get a width budget with an ellipsis.
- A long session title on a narrow list keeps a minimum width and the account badge is what shrinks or drops (#2201, reported by @jwiegley).
- `session move` migrates Claude conversation history for sessions on a per-account or per-group config dir instead of silently moving nothing, and reports how many files it moved (#2086, reported by @bautrey).
- `status --json`, the header pill, the group preview, `health --json` and `doctor --json` count the same tracked set that `list --json` shows (archived cross-harness sources are no longer double counted); `doctor --json` lists live `agentdeck_` tmux sessions that are not tracked, read-only; the remote New Session dialog no longer pre-fills the remote host's default model; `outdated` in remote version JSON always agrees with `version_state`.
- The Discord bridge treats a failed typing indicator as best effort instead of dropping the reply (@jwiegley, #2205).
- The window-row `d` (kill window) action asks for confirmation, is bound to the window id of the row you were looking at (a window list that changed underneath you is refused, not killed) and refreshes the whole window list afterwards. The conductor migration check also recognises v1.10.x generation templates.
- The bare `usage ingest` wrapper form (no `-p`) passes an inherited `AGENTDECK_PROFILE` through to the wrapped command exactly as the shell set it.

## [1.16.10] - 2026-09-13

An open deck now attempts to install a new release on its own and, when `auto_restart` allows, restarts in place; `session start` no longer reports success for a pane that is not there; `launch` survives a concurrent session detector; and a new child completion that passed the duplicate gate but whose transcript signal is stale is delivered instead of dropped.

### Fixed

- A deck that is already open when a release lands now sees it: the TUI runs a cache-backed periodic update check (due every minute, answered from the shared on-disk cache until it is older than `check_interval_hours`, five-minute backoff after a failed check, one check at a time), so an eligible `auto_install` attempt happens within about one check interval of a release instead of never. With `[updates] auto_restart` on, the deck then restarts itself in place at the next idle opportunity, after the installed binary passes the existing target checks, keeping the same executable path and selection. `web --no-tui` runs the same check-and-install cadence instead of waiting for a TUI or the daily timer. For the TUI's automatic install and restart only, an executable that is gone or sits in a Trash folder shows a banner asking for a manual restart and is refused as the install or re-exec target; a binary replaced in place keeps working; the manual install key and the headless installer do not carry this guard. The reason an automatic install was skipped is now logged once per change of reason. Periodic checking stops with `check_enabled = false`; automatic installation stops with `auto_install = false` (checking and an independently enabled restart continue); a truthy `AGENTDECK_SKIP_UPDATE_CHECK`, CI and test markers, and no TTY suppress the automatic paths as before; a Homebrew-managed binary is excluded from automatic installation in the TUI (periodic checking and an independently enabled restart stay available there) and from both the installer loop and self-restart in `web --no-tui` ([#2271](https://github.com/asheshgoplani/agent-deck/pull/2271), fixes #2270).
- `session start` and `session restart` verify after the spawn that the tmux session exists (an exact, uncached `has-session` probe on the session's own socket, polled up to a two-second deadline; a slow probe can extend the elapsed time). A recorded fast death is reported as `failed to start session: tmux session "…" is gone: spawn_died_fast (…)` with the dying output when one was captured; a missing session with no record as `tmux_session_missing`; a probe that stays indeterminate as `spawn_unverified`. The command exits 1, the session is saved as `error` on a best-effort basis, and `--json` carries `success:false` and `reason`, `tmux` except for `spawn_unverified`, plus `spawn_failure` when a record exists; the restart path uses `failed to restart session`. `session restart --all` also verifies each spawn but reports bulk failures in its existing per-session form (success, error and, when recorded, `spawn_failure`) without separate `reason` and `tmux` fields. A live session pays one extra probe; headless DeepSeek sessions, which are expected to exit at once, are exempt ([#2265](https://github.com/asheshgoplani/agent-deck/pull/2265), closes #2099).
- `agent-deck launch` no longer aborts its post-start save with `stale concurrent tool_data.claude_detected_at conflict` (or the `Status` variant) when another process detects the same Claude session during the launch. Pane-derived status merges committed-wins, `LastAccessed` keeps the later timestamp, and a detection stamp merges committed-wins only when both sides carry a stamp and the committed paired session id equals the one being stamped. Intent (`stopped`, `queued`), session ids, a stamp whose paired id diverges, an explicit clear racing a stamp, and every other column still conflict as before. `launch --json` now reports `status` from the committed row, plus `tmux_session` and `claude_session_id` when they are set. Merge shape, liveness table and failing reproduction from @jwr456's proposal in #2209 ([#2267](https://github.com/asheshgoplani/agent-deck/pull/2267), closes #2209).
- `inbox drain` no longer answers `No pending events.` for a new child completion that passed the duplicate gate but whose transcript signal had not advanced since the last notified turn. Such a record is flagged `output_hash_stale`, keyed on the status flip and emit instant instead of the stale hash, and enqueued with its wake nudge on the same terms as any other new record; a retry of the same stamped record still collapses into one, and the existing 90-second and two-hour suppression windows are unchanged. The same fix applies to recurring unowned transitions ([#2266](https://github.com/asheshgoplani/agent-deck/pull/2266), fixes #2184).
- Embedded remote attach no longer shows tmux's config-error `[tmux]` view-mode banner over a live pane on first attach: `Session.AttachWithOptions` watches the pane for up to 2s after the client starts and sends `send-keys -X cancel` when it is in view-mode, so a broken `~/.tmux.conf` on the remote host no longer swallows keys into the copy/view key table on every later attach.
- `remote <name> skill detach` and `remote <name> skill attached` are now forwarded instead of refused as unsupported, so an attach made over a remote can be undone or inspected from the controller; the skill verb now forwards its whole per-session lifecycle (list, attached, attach, detach).
- Added `tests/ci/dependabot-automerge-workflow.test.sh`, a static-grep lint test for the Dependabot auto-merge workflow (actor gate, patch/minor-only update-type matching, the `.github/` path exclusion, no self-approval), wired alongside the existing structure-advisory lint test into `eval-smoke.yml` as advisory-free plain-bash jobs (#2131).

## [1.16.9] - 2026-09-13

Stability release: sending to a Claude pane never interrupts it, a future-dated spawn stamp no longer blocks Start, and the macOS sandbox owns its own Claude credential.

### Fixed

- `session send` no longer emits interrupt sequences (Ctrl-C) into a Claude composer when concurrent sends race; drafts are preserved and a send that cannot capture the pane state is refused with a reason instead of interrupting. Two racing sends could previously exit the Claude session. Carries the fix from #2108 rebased onto main with a concurrent regression test ([#2263](https://github.com/asheshgoplani/agent-deck/pull/2263), fixes #2104).
- Sibling spawn detection is gated on a stamp generation counter instead of wall-clock order, so a spawn stamp dated in the future after a backwards clock correction no longer blocks or loops `session start`; a genuine concurrent sibling across a clock step is still recognised, and a stamp more than two seconds ahead of the clock is logged once per stamp per process ([#2261](https://github.com/asheshgoplani/agent-deck/pull/2261), closes #2220).
- macOS Docker sandboxes no longer copy the host's Claude OAuth token out of the Keychain. Every copy of the single-use refresh token forked the host's refresh chain, so the host was logged out (`/login` prompt) after a sandbox refreshed. The sandbox now keeps a login of its own: run `/login` once inside the first sandbox session (or pass `CLAUDE_CODE_OAUTH_TOKEN` via `[docker] environment`); `~/.claude/sandbox/.credentials.json` is then canonical, never overwritten on session start and no longer deleted on teardown. The old behaviour is available as `[docker] seed_credentials_from_keychain = true`, which seeds a new sandbox exactly once and warns that this forks the host chain ([#2262](https://github.com/asheshgoplani/agent-deck/pull/2262), closes #2153).

## [1.16.8] - 2026-09-13

Sessions are told they run inside agent-deck, unattended updates stay out of tests and CI, and a verified remote deploy off the non-interactive `$PATH` is a warning rather than a failure.

### Added

- Session identity: every locally launched or restarted session gets `AGENTDECK_IDENTITY_FILE` pointing at a generated file with its identity (session id, title, group, profile, account, parent, project path), the key `agent-deck` commands, `session current --json` for the full record, and the completion sentinel. The block is also injected into the model's instructions for Claude (append-system-prompt file), Pi (append-system-prompt), Codex (a developer-instructions override that preserves the effective configured developer instructions and appends the identity), and Gemini (an included context directory, only when folder trust permits; otherwise the environment variable and a pane hint). The block includes an explicit instruction to defer to project, operator and conductor instructions, and no file in the project directory is created or edited. Not injected into the prompt (environment variable only): custom `--cmd` commands, opencode, cursor, copilot, crush, hermes, deepseek, and custom Claude or Codex wrappers and subcommands; SSH-attached and Docker-sandboxed sessions are skipped entirely. `[launch] inject_identity` (default true) and `--no-identity` on `add` and `launch` opt out; `session current --json` now carries `tool`, `account`, `parent_session_id` and `identity_file` ([#2243](https://github.com/asheshgoplani/agent-deck/pull/2243)).

### Fixed

- The automatic update paths (unattended auto-install and restart in place) are suppressed under `go test`, when `CI` or `AGENTDECK_SKIP_UPDATE_CHECK` is set to a truthy value (empty, `0`, `false`, `no` and `off` do not suppress), when an `AGENTDECK_TEST_*` marker is set, and, for the TUI, when stdin or stdout is not a terminal; `web --no-tui` and `remote-agent` honour the same conditions. Explicit `agent-deck update` commands, including `update --unattended`, still work. The CI workflows and the eval harness set `AGENTDECK_SKIP_UPDATE_CHECK` once per job, so a release landing mid-run no longer triggers an automatic update of the binary under test ([#2252](https://github.com/asheshgoplani/agent-deck/pull/2252), closes #2251).
- A controller-driven remote deploy whose configured `agent_deck_path` reports the expected version and passes post-deploy inode verification, but is not on the remote's non-interactive `$PATH`, reports a warning with exit status 0 and records the verified version in the per-remote cache; a deploy that fails verification still fails ([#2250](https://github.com/asheshgoplani/agent-deck/pull/2250), closes #2249).

## [1.16.7] - 2026-09-12

The controller keeps itself current and restarts the TUI in place, deploys behind symlinked install paths work, the notify daemon restarts without re-notifying parked children, and the New Session dialog walks with Enter.

### Added

- Unattended self-update on the controller: `[updates] auto_install` (on by default, `false` to opt out) installs an available release from the TUI's periodic check and from a daily timer that `agent-deck update --install-timer` sets up (launchd on macOS, systemd user timer on Linux; `--uninstall-timer` removes it). `[updates] auto_restart` (on by default) re-execs the TUI in place once a newer binary is on disk and the TUI is idle (no dialog open, no attach in progress) and the new binary passes an executable probe; `web --no-tui` re-execs the same way, `remote-agent` drains and exits so the controller reconnects, and `notify-daemon` leaves the restart to its supervisor. With `auto_restart` off, the TUI shows the installed version and `ctrl+t` restarts in place; `ctrl+y` installs from the banner. On macOS, after an unattended install, agent-deck re-bootstraps its own launchd agents (`com.agentdeck.*` whose program is the replaced binary, except the update timer itself); if that step fails the new binary stays installed and the exact repair commands are printed. Unattended installs never replace a Homebrew-managed binary (the `brew` command is printed instead); an interactive `agent-deck update` can still run a confirmed Homebrew upgrade ([#2165](https://github.com/asheshgoplani/agent-deck/pull/2165)).
- The New Session dialog walks with Enter from field to field down to a Create button (`[ui] new_session_enter_advances`, on by default; `false` keeps Enter-to-create), the Model ID row no longer loops, Tab reaches every Claude option, and every dialog row has an `add`/`launch` flag (including `--effort`) with `--help` text. The account switch in the Edit Session dialog asks for confirmation before it saves and switches ([#2239](https://github.com/asheshgoplani/agent-deck/pull/2239)).

### Fixed

- Controller-driven remote deploys resolve a symlinked install path and update the file behind the link, preserving owner and group. Before writing, the deploy probes the remote's `$PATH` binary; a failed probe skips with a report. When the `$PATH` binary is a different file that is older, it is updated too; one already at the target version or newer is left alone and only the configured binary is verified. After writing, the installed binary is verified and a verification failure is reported as such. An explicit `remote update --all` during a startup sweep waits up to two minutes instead of failing, and `remote list --check` refreshes after a deploy ([#2245](https://github.com/asheshgoplani/agent-deck/pull/2245), closes #2244).
- The notify daemon seeds its last-notified state from the live session list on start, so a restart (the systemd `RuntimeMaxSec` recycle or an update) no longer re-emits a transition for every parked child; children whose status changed while the daemon was down are still notified once. The `[INBOX]` nudge is skipped when the turn was already consumed (the ledger record still commits). Known gap: a child that was never notified before and finishes its first turn inside the daemon's own restart window is seeded rather than notified ([#2242](https://github.com/asheshgoplani/agent-deck/pull/2242), closes #2240).

## [1.16.6] - 2026-09-12

Remotes now follow the controller's version on their own, a session can switch its Claude account or move to another harness with its conversation carried over, and the account badge only appears when it means something.

### Added

- Connected remotes follow the controller's version automatically: `[updates] auto_update_remotes` is on by default (set it to `false` to opt out). Remotes are swept after a successful local `agent-deck update`, and on TUI startup at most once per `check_interval_hours`, without prompting; `agent-deck remote update --all` does it on demand, `remote list` shows a VERSION column with a drift marker, and `u` on a drifted remote header updates it from the TUI. Unattended sweeps never install onto a remote they could not version and never downgrade; every deploy stages uniquely under a lock, reports an unwritable install path by name with the remedy, and uses passwordless `sudo -n` only when the path needs it ([#2166](https://github.com/asheshgoplani/agent-deck/pull/2166), closes #2164).
- Account switching: a Claude or Codex session can move to another configured account of the same harness from the edit dialog or `agent-deck session switch`, resuming natively under the new account. Harness switching: a session can move between Claude, Codex and Pi; its conversation is carried over as a bounded readable-text projection (not a native resume), the target is brought up first, and the source is archived (reversible) only after the switch finalizes, so one visible row remains. Cross-harness moves refuse conductors, watcher targets and sessions with dependent children; remote-owned sessions refuse any switch. Ownership is revalidated against a fresh snapshot and parent routing moves with compare-and-swap; an external watcher routing race remains documented in `docs/specs/HARNESS-SWITCH-SAFETY-LIMITS.md`. `switch-preview` and `--json` are available ([#2237](https://github.com/asheshgoplani/agent-deck/pull/2237)).

### Fixed

- An inherited account badge is shown only when account slots are configured (explicit account assignments still render), and cached inherited badges refresh when the configuration crosses the configured/unconfigured boundary instead of rendering a stale snapshot ([#2238](https://github.com/asheshgoplani/agent-deck/pull/2238), supersedes #2198 by @mineralinis, whose contribution is retained).
- Version comparison treats a pre-release as older than the release it previews and orders numeric identifiers numerically, so a release is never mistaken for older than its own preview ([#2166](https://github.com/asheshgoplani/agent-deck/pull/2166)).

## [1.16.5] - 2026-09-12

Fleet-safety release: units Agent Deck creates from now on can be stopped without taking down the shared tmux server, spawn diagnostics redact recognized credential-bearing values, and the vulnerability scan runs again in CI.

### Fixed

- New per-session systemd units are created with `KillMode=none`, so Agent Deck can tear one down without killing the shared tmux server that other sessions live in, and Agent Deck refuses unsafe cleanup; a real user-manager acceptance job now guards this in CI. Units created by earlier versions are not migrated, so stopping one of those from outside Agent Deck (for example `systemctl --user stop`) can still kill the shared server ([#2233](https://github.com/asheshgoplani/agent-deck/pull/2233), closes #2219).
- Spawn failure diagnostics redact recognized credential-bearing values (sensitive environment names and bearer, basic and quoted Authorization forms) before they are persisted, logged or displayed ([#2232](https://github.com/asheshgoplani/agent-deck/pull/2232), closes #2216).
- Pi's line-leading "→" is no longer treated as a busy marker, so Pi sessions stop showing as running when they are waiting ([#2221](https://github.com/asheshgoplani/agent-deck/pull/2221), by @barjatiyasaurabh).
- The release test gate is portable on macOS and preserves the global state database around home fixtures ([#2204](https://github.com/asheshgoplani/agent-deck/pull/2204), by @jwiegley).

### CI

- `govulncheck` is pinned to a scanner compatible with the project's Go toolchain instead of `@latest`, so the security job runs again ([#2231](https://github.com/asheshgoplani/agent-deck/pull/2231)).

## [1.16.4] - 2026-09-07

The persistent remote channel is production-grade: bounded, self-healing and honest at fleet scale, with faster pushes and a live preview pane.

### Added

- The remote agent's change probe lists in-process instead of spawning the CLI twice, cutting the time from a change on the remote to the local screen by roughly two thirds; events carry `probe_ms` ([#2182](https://github.com/asheshgoplani/agent-deck/pull/2182)).
- Each remote's poll result is delivered as it lands, so a slow host never delays a fast one; the header latency figure now measures the transport round trip, not a remote process start ([#2181](https://github.com/asheshgoplani/agent-deck/pull/2181)).
- The focused remote session's pane is pushed over the channel instead of polled ([#2183](https://github.com/asheshgoplani/agent-deck/pull/2183)).
- A remote session you just created is drawn the moment you detach from it ([#2179](https://github.com/asheshgoplani/agent-deck/pull/2179)).

### Fixed

- Channel hardening for large fleets ([#2187](https://github.com/asheshgoplani/agent-deck/pull/2187), closes #2180): the agent debounces probes, never writes to the remote DB, caps concurrent requests, honours cancels, keeps itself alive with pings and an idle deadline, pushes only well-formed compact listings capped at 4 MB, and stamps every event and reply; the client never re-runs a mutating command after a lost reply, detects half-open links, backs off on transient failures instead of disabling itself, reconciles channels against config, closes them on quit, caps frames, and keeps only the latest push per remote; the TUI never lets pushes starve the poll, saves the remote cache at most every 30 s, computes group counts once per rebuild, keeps empty remotes, and refuses stale pushes that would resurrect a row you just removed.

## [1.16.3] - 2026-09-06

Changes on a remote deck reach the local TUI within about a second instead of at the next poll, and the PR gate runs in a third of the time.

### Added

- One persistent channel per remote: the TUI opens a single ssh session to the new `agent-deck remote-agent` and sends every remote command over it as JSON lines; the agent pushes the fresh listings whenever the remote's state changes (content-gated, so the TUI's own reads never feed back), and the TUI applies them at once. A remote running an older build keeps working over per-command ssh; `AGENT_DECK_REMOTE_CHANNEL=0` disables the channel ([#2177](https://github.com/asheshgoplani/agent-deck/pull/2177), part of #2174).

### Changed

- CI: the `Full test suite (PR gate)` runs as seven shards (cmd split three ways by test name, session, ui+web+tests, the rest, and the shared-state proof) with an aggregating gate under the same required name; wall clock about 6.5 minutes instead of 12 ([#2175](https://github.com/asheshgoplani/agent-deck/pull/2175), part of #2169).

## [1.16.2] - 2026-09-06

A remote deck no longer waits on the network to update the screen, and every remote action reports how long it took.

### Added

- Remote actions show their keypress-to-confirmation time in the footer ("moved to 'work' on agentbox in 0.4s") and log it as `remote_action`; move and rename now confirm with a footer line ([#2173](https://github.com/asheshgoplani/agent-deck/pull/2173)).
- Rows with a remote action underway carry a marker ("· deleting…", "· archiving…", "· restarting…") until the remote answers, and the remote host header shows "· refreshing…" while a fleet fetch is in flight, including for `ctrl+r` ([#2173](https://github.com/asheshgoplani/agent-deck/pull/2173)).
- `session start --no-wait` returns as soon as the process is spawned; the TUI uses it when creating a remote session so the attach begins about 3s sooner for Claude, with a fallback for remotes that predate the flag ([#2171](https://github.com/asheshgoplani/agent-deck/pull/2171), closes #2167).
- `ctrl+r` refreshes remote decks together with the local reload ([#2171](https://github.com/asheshgoplani/agent-deck/pull/2171)).

### Fixed

- A fleet poll that started before an action can no longer land after it and resurrect a deleted, archived or moved row; fetches carry a sequence number ([#2172](https://github.com/asheshgoplani/agent-deck/pull/2172)).
- An unreadable `config.toml` no longer wipes every remote from the tree and the on-disk cache; the error is reported instead ([#2172](https://github.com/asheshgoplani/agent-deck/pull/2172)).
- A refused or unreachable remote rename reverts the title with a message instead of snapping back silently on the next poll ([#2172](https://github.com/asheshgoplani/agent-deck/pull/2172)).
- Creating a session in a remote group at `max_concurrent` shows "created ... queued" and refreshes, instead of a red failure that invited a duplicate ([#2172](https://github.com/asheshgoplani/agent-deck/pull/2172)).
- Create and attach failures on a remote name the remote, run the terminal cleanup after `tea.Exec`, and are never silent; Enter on a stopped remote session restarts it like a dead local one ([#2172](https://github.com/asheshgoplani/agent-deck/pull/2172)).
- Confirmed remote actions apply to the cached row at once (dropped, archived, running) instead of waiting for the next poll ([#2173](https://github.com/asheshgoplani/agent-deck/pull/2173)).
- The fleet poll runs `costs summary` and `group list` concurrently with `list`, one round trip per poll instead of three ([#2171](https://github.com/asheshgoplani/agent-deck/pull/2171)).

## [1.16.1] - 2026-09-06

Remote decks are fully manageable from the local TUI: every key that works on a local row now works on a remote row and lands on the remote's own state.

### Added

- Remote session management from the TUI ([#2163](https://github.com/asheshgoplani/agent-deck/pull/2163), closes #2156): `A` / `Shift+U` archive and unarchive a remote session and the `^` view lists archived remote sessions; `f` forks a remote session on the remote; the new-session dialog offers the remote's MCPs to attach at creation; `Shift+Up/Down` reorders remote group headers in the remote's own order; `session set` is forwarded through the CLI passthrough.

### Fixed

- Empty remote groups are shown as `name (0)` like empty local groups, so a group created with `g` (or emptied by moves) no longer vanishes from the TUI ([#2163](https://github.com/asheshgoplani/agent-deck/pull/2163)).
- `n` on a remote group header creates the session in that group instead of the remote's my-sessions; `d` on a remote group header deletes the group on the remote after confirmation ([#2163](https://github.com/asheshgoplani/agent-deck/pull/2163)).
- A remote with no active session keeps its host header and its empty groups in the active view, so a fresh remote or one whose last session was archived stays a target for `n`, `N` and `g`; a group created with `g` gets its row immediately instead of after the next poll.
- `group list --json` emits the full group tree, so empty groups below the second level reach the move dialog and the TUI ([#2163](https://github.com/asheshgoplani/agent-deck/pull/2163)).

## [1.16.0] - 2026-09-06

Remote sessions with the full configuration, account switching from the TUI, and a community wave: 38 merged PRs since v1.15.0, twelve of them from contributors. The maintainer-pipeline batch tracked in [#2138](https://github.com/asheshgoplani/agent-deck/issues/2138) started landing in this release and continues on main.

### Added

- Remote sessions created from the TUI carry the full configuration: account slot (offered from the remote's own slots), model, Claude toggles and extra args, session mode, worktree, Docker sandbox and yolo. Unsafe values are refused with a clear error; local credentials are never copied ([#2155](https://github.com/asheshgoplani/agent-deck/pull/2155), building on [#2127](https://github.com/asheshgoplani/agent-deck/pull/2127) by @Djeeteg007).
- Remote group management from the TUI: `M` moves a remote session between groups and offers empty groups, `g` creates a group on the remote, and a missing remote directory can be created on confirmation with the new opt-in `add --create-dir` ([#2157](https://github.com/asheshgoplani/agent-deck/pull/2157), by @barjatiyasaurabh, adopted from [#2081](https://github.com/asheshgoplani/agent-deck/pull/2081)).
- Pick and switch the Claude account from the TUI ([#2152](https://github.com/asheshgoplani/agent-deck/pull/2152), closes #924).
- Opt-in, consent-first usage telemetry, off by default ([#2106](https://github.com/asheshgoplani/agent-deck/pull/2106)).
- `agent-deck remote drain` pulls cross-machine completions ([#1952](https://github.com/asheshgoplani/agent-deck/pull/1952)).
- Scoped CLI commands are forwarded over SSH ([#2116](https://github.com/asheshgoplani/agent-deck/pull/2116)).
- Configurable terminal title with group and tree context via `title_format` ([#2074](https://github.com/asheshgoplani/agent-deck/pull/2074), by @efenex).
- Window mode for the open-shell-here hotkey ([#2068](https://github.com/asheshgoplani/agent-deck/pull/2068), by @AlanRezende).
- Sessions can be filtered by recency, and expired windows refresh ([#2098](https://github.com/asheshgoplani/agent-deck/pull/2098)).
- Fable 5.1 is offered in both model pickers ([#2109](https://github.com/asheshgoplani/agent-deck/pull/2109)).
- Exact Deck titles are used at Claude startup ([#2075](https://github.com/asheshgoplani/agent-deck/pull/2075)).
- `doctor` warns about shared named Claude account directories ([#2124](https://github.com/asheshgoplani/agent-deck/pull/2124)).
- Stored account slots are shown in session rows and in `list` and `show` ([#2122](https://github.com/asheshgoplani/agent-deck/pull/2122), [#2121](https://github.com/asheshgoplani/agent-deck/pull/2121)).

### Fixed

- Rapid SSH input is preserved, verified by native macOS acceptance ([#2125](https://github.com/asheshgoplani/agent-deck/pull/2125)).
- Native attach input, detach and terminal behavior over SSH are preserved ([#2117](https://github.com/asheshgoplani/agent-deck/pull/2117)).
- Shared session state refreshes without losing concurrent updates ([#2123](https://github.com/asheshgoplani/agent-deck/pull/2123)); account slots survive concurrent storage changes ([#2114](https://github.com/asheshgoplani/agent-deck/pull/2114)).
- Pi: output is read from the persisted conversation branch, and sends are confirmed before being reported ([#2119](https://github.com/asheshgoplani/agent-deck/pull/2119), [#2083](https://github.com/asheshgoplani/agent-deck/pull/2083), by @jwiegley).
- tmux: terminal-feature growth across concurrent clients is prevented ([#2063](https://github.com/asheshgoplani/agent-deck/pull/2063)); vanished-pane captures degrade cleanly with an `ErrCaptureGone` sentinel ([#2090](https://github.com/asheshgoplani/agent-deck/pull/2090), by @ttunguz).
- Help requests are read-only ([#2055](https://github.com/asheshgoplani/agent-deck/pull/2055)).
- Update checks scope the gh token lookup to github.com ([#2105](https://github.com/asheshgoplani/agent-deck/pull/2105)).
- Web: the menu refreshes after external session changes ([#2092](https://github.com/asheshgoplani/agent-deck/pull/2092), by @lpage-positron).
- Path completion is case-insensitive with a visible match list ([#2027](https://github.com/asheshgoplani/agent-deck/pull/2027), by @AlanRezende).
- Captured lines with tabs no longer overflow the frame ([#2073](https://github.com/asheshgoplani/agent-deck/pull/2073), by @efenex).
- Conductor: the PEP 668 remediation works ([#2076](https://github.com/asheshgoplani/agent-deck/pull/2076), by @efenex).
- Live client identity test fixtures are stable ([#2113](https://github.com/asheshgoplani/agent-deck/pull/2113)).

### Changed

- Web: the api, state and Toast modules no longer form an import cycle ([#2151](https://github.com/asheshgoplani/agent-deck/pull/2151)).
- Workers are taught to narrow source reads ([#2049](https://github.com/asheshgoplani/agent-deck/pull/2049)).
- Grouped Go dependency updates ([#2087](https://github.com/asheshgoplani/agent-deck/pull/2087)).

### Repository automation

- Silent `needs-info` PRs get one comment-only nudge after ten days ([#2140](https://github.com/asheshgoplani/agent-deck/pull/2140)).
- New issues get a `triage` label and a type hint automatically ([#2139](https://github.com/asheshgoplani/agent-deck/pull/2139)).
- The workflows README lists the four checks the branch ruleset actually requires ([#2143](https://github.com/asheshgoplani/agent-deck/pull/2143)).

## [1.15.0] - 2026-08-23

Fail-closed inbox delivery, safer session navigation, and CLI parity across ten commits merged after v1.14.0.

### Added

- Existing agent configurations can be adopted and rendered read-only in the first phase of the agents workflow ([#2037](https://github.com/asheshgoplani/agent-deck/pull/2037)).
- `launch --account` now has the same named-slot behavior as other session creation paths, and `accounts` lists configured slots ([#2053](https://github.com/asheshgoplani/agent-deck/pull/2053)).

### Fixed

- Inbox drain fails closed on ambiguous title/id targets and corrupt-profile ordering, so unsafe targets are not silently selected ([#2038](https://github.com/asheshgoplani/agent-deck/pull/2038)).
- Error transitions are delivered again without weakening the replay guarantee ([#2039](https://github.com/asheshgoplani/agent-deck/pull/2039)).
- The TUI uses operation state for restart guards, derives header boundaries consistently, and keeps scrolling anchored to row identity ([#2041](https://github.com/asheshgoplani/agent-deck/pull/2041)).
- The model picker shows an explicit back path instead of trapping navigation ([#2048](https://github.com/asheshgoplani/agent-deck/pull/2048)).
- Tool detection recognizes token-matched executables invoked by path by comparing their basename ([#2040](https://github.com/asheshgoplani/agent-deck/pull/2040)).
- Update settings load from `main` rather than package initialization, preserving startup ordering ([#2042](https://github.com/asheshgoplani/agent-deck/pull/2042)).

### Changed

- Operational capture artifacts accidentally shipped in the repository were removed ([#2044](https://github.com/asheshgoplani/agent-deck/pull/2044)).

## [1.14.0] - 2026-08-22

Delivery honesty, TUI gauntlet fixes, and a same-day community wave: 25 merged PRs including 11 community contributions.

### Added

- **First-class DeepSeek Harness (dsh) tool support**: launch, resume, status, and session management for dsh sessions across the CLI and TUI ([#1942](https://github.com/asheshgoplani/agent-deck/pull/1942)).
- Auth-401 recovery holds aggregate by credential identity, so one dead credential halts its own sessions with one message instead of a storm ([#1963](https://github.com/asheshgoplani/agent-deck/pull/1963)).

### Fixed

- **A failed read can never rebuild the user's Claude config**: MCP catalog writes are refused when the prior read failed or parsed empty, closing the data-loss path behind #1956 ([#1958](https://github.com/asheshgoplani/agent-deck/pull/1958)).
- **`worktree cleanup` cannot destroy work**: unpushed, dirty, live-process, and inspection-failure worktrees are never proposed for removal, `--force` cannot override any exclusion, facts are re-verified at deletion time, and every guard is mutation-pinned ([#2023](https://github.com/asheshgoplani/agent-deck/pull/2023), fixes [#1995](https://github.com/asheshgoplani/agent-deck/issues/1995)).
- **CLI answers match stored truth**: `inbox drain` rejects unresolvable targets loudly with a documented exit-code contract; `list --json` carries both parent-linkage fields; JSON surfaces return raw stored model values ([#2022](https://github.com/asheshgoplani/agent-deck/pull/2022), fixes [#1991](https://github.com/asheshgoplani/agent-deck/issues/1991), [#1992](https://github.com/asheshgoplani/agent-deck/issues/1992), [#1994](https://github.com/asheshgoplani/agent-deck/issues/1994), [#2000](https://github.com/asheshgoplani/agent-deck/issues/2000)). Drain targets resolve across profiles for full ids, ambiguity is surfaced on its own exit code, and a duplicate id across profiles refuses rather than draining either ([#2030](https://github.com/asheshgoplani/agent-deck/pull/2030)).
- **Help never mutates**: `--help`/`-h`/bare `help` at any argument position prints usage on every hook dispatcher — install and uninstall alike — instead of performing the action ([#2010](https://github.com/asheshgoplani/agent-deck/pull/2010), community, fixes [#1993](https://github.com/asheshgoplani/agent-deck/issues/1993)).
- **TUI gauntlet blockers**: session dialogs stay usable at 100x30 with the title, focused field, and primary action always visible ([#2031](https://github.com/asheshgoplani/agent-deck/pull/2031)); `$` has one meaning (Cost Dashboard, with an explanatory line when the cost store is absent), `&` is the labeled error filter, errored sessions show `R Restart` at the state line with one name everywhere, Ctrl+Q detach is in Quick Start, and a keymap invariant test walks the dispatcher so duplicate bindings cannot return ([#2032](https://github.com/asheshgoplani/agent-deck/pull/2032)).
- Claude 5-family models resolve their 1M context window in Session Analytics ([#1989](https://github.com/asheshgoplani/agent-deck/pull/1989), with thanks to the parallel report and tests in [#2008](https://github.com/asheshgoplani/agent-deck/pull/2008)).
- Web terminal pasting keeps line breaks ([#1964](https://github.com/asheshgoplani/agent-deck/pull/1964), community). Hermes hook install asks consent first ([#1965](https://github.com/asheshgoplani/agent-deck/pull/1965), community). Worktree branch names are sanitized from session names ([#1966](https://github.com/asheshgoplani/agent-deck/pull/1966), community). `CODEX_HOME` is quoted on launch ([#1983](https://github.com/asheshgoplani/agent-deck/pull/1983), community, fixes [#1946](https://github.com/asheshgoplani/agent-deck/issues/1946)). Per-session custom commands survive resume with fork targets guarded ([#1984](https://github.com/asheshgoplani/agent-deck/pull/1984), community). Archived sessions are skipped correctly in the TUI ([#1986](https://github.com/asheshgoplani/agent-deck/pull/1986), community). `session send` no longer Ctrl+C-resends while the message body is on screen ([#1980](https://github.com/asheshgoplani/agent-deck/pull/1980), community, fixes [#1979](https://github.com/asheshgoplani/agent-deck/issues/1979)). Session handoff CLI paths gained test coverage ([#1982](https://github.com/asheshgoplani/agent-deck/pull/1982), community).
- Remote and local group headers count exactly the partition they head ([#2013](https://github.com/asheshgoplani/agent-deck/pull/2013), fixes [#1945](https://github.com/asheshgoplani/agent-deck/issues/1945); [#2014](https://github.com/asheshgoplani/agent-deck/pull/2014), fixes [#1987](https://github.com/asheshgoplani/agent-deck/issues/1987)). `web --token` gets the same validation as `--token-file` ([#2017](https://github.com/asheshgoplani/agent-deck/pull/2017)). macOS process probing uses libproc instead of lsof, with the fast-death watcher accounting restored ([#2021](https://github.com/asheshgoplani/agent-deck/pull/2021), credit @jwiegley). A stale scope comment that misdescribed the MCP grouping is corrected ([#2015](https://github.com/asheshgoplani/agent-deck/pull/2015)). Orphaned poll clients are reaped safely ([#1941](https://github.com/asheshgoplani/agent-deck/pull/1941), community). The hotkeys invariant test moved off deprecated parser APIs ([#2034](https://github.com/asheshgoplani/agent-deck/pull/2034)).

### Changed

- Dependency bumps for the go-minor-patch group ([#1967](https://github.com/asheshgoplani/agent-deck/pull/1967)).
- The changelog's trusted-domains entry now points at the implementing PR ([#2019](https://github.com/asheshgoplani/agent-deck/pull/2019)).

## [1.13.0] - 2026-08-16

Remote visibility, restart persistence, and a large correctness wave: ~40 merged PRs including 13 community contributions.

### Added

- **Remote fleets are first-class in the TUI**: per-remote `command_timeout_seconds` so large fleets stop timing out ([#1912](https://github.com/asheshgoplani/agent-deck/pull/1912)); remote group headers show running/waiting status counts like local groups ([#1913](https://github.com/asheshgoplani/agent-deck/pull/1913)); remotes render instantly on startup from a per-remote-aged cache labeled "cached, refreshing…" ([#1914](https://github.com/asheshgoplani/agent-deck/pull/1914)); the cost fetch gets its own timeout budget ([#1916](https://github.com/asheshgoplani/agent-deck/pull/1916)).
- The web Fleet shows configured remotes with a hardened shared scanner ([#1915](https://github.com/asheshgoplani/agent-deck/pull/1915), builds on [#1869](https://github.com/asheshgoplani/agent-deck/pull/1869)); scanner lifecycle gaps closed ([#1920](https://github.com/asheshgoplani/agent-deck/pull/1920)).
- OS notifications when a session needs attention, macOS backend ([#1893](https://github.com/asheshgoplani/agent-deck/pull/1893)); Linux backend via notify-send ([#1951](https://github.com/asheshgoplani/agent-deck/pull/1951)); custom-tool conversation ids persist across reboot ([#1949](https://github.com/asheshgoplani/agent-deck/pull/1949), builds on [#1885](https://github.com/asheshgoplani/agent-deck/pull/1885)).
- Sessions resume with the agent leading the pane via exec ([#1786](https://github.com/asheshgoplani/agent-deck/pull/1786)).
- `profile list` separates internal test profiles ([#1932](https://github.com/asheshgoplani/agent-deck/pull/1932)).

### Fixed

- **Restart persistence made coherent**: restarted sessions no longer show a permanent false error, the tmux name persists after `--restart`, and a restart save can never clobber concurrent CLI changes ([#1868](https://github.com/asheshgoplani/agent-deck/pull/1868), [#1871](https://github.com/asheshgoplani/agent-deck/pull/1871) family); start/restart failures always record a reason ([#1931](https://github.com/asheshgoplani/agent-deck/pull/1931), [#1933](https://github.com/asheshgoplani/agent-deck/pull/1933)); Hermes restarts show a starting state instead of stale errors ([#1911](https://github.com/asheshgoplani/agent-deck/pull/1911), [#1918](https://github.com/asheshgoplani/agent-deck/pull/1918)).
- **Codex sessions**: account-scoped codex homes are honoured at launch and on the resume gate — restarts no longer silently fork a fresh conversation ([#1929](https://github.com/asheshgoplani/agent-deck/pull/1929), [#1939](https://github.com/asheshgoplani/agent-deck/pull/1939)); completion evidence converges across CLI polls without stale or sandbox-lockable state ([#1908](https://github.com/asheshgoplani/agent-deck/pull/1908), [#1919](https://github.com/asheshgoplani/agent-deck/pull/1919), [#1921](https://github.com/asheshgoplani/agent-deck/pull/1921)).
- **Web MCP manager**: authenticated requests send the token, scopes are modeled honestly per tool, moves are transactional, and a corrupt config can never be rewritten as empty ([#1954](https://github.com/asheshgoplani/agent-deck/pull/1954), [#1955](https://github.com/asheshgoplani/agent-deck/pull/1955), [#1957](https://github.com/asheshgoplani/agent-deck/pull/1957) chain).
- CLI: `add` flag values can no longer swallow a following flag, with valid pass-through shapes preserved ([#1928](https://github.com/asheshgoplani/agent-deck/pull/1928), [#1935](https://github.com/asheshgoplani/agent-deck/pull/1935)); `session show --json` reports wrappers ([#1930](https://github.com/asheshgoplani/agent-deck/pull/1930)); tmux resolves before tmux-dependent commands ([#1943](https://github.com/asheshgoplani/agent-deck/pull/1943), builds on [#1841](https://github.com/asheshgoplani/agent-deck/pull/1841)).
- Watchers: ntfy/slack topics persist ([#1888](https://github.com/asheshgoplani/agent-deck/pull/1888)); failed-Setup adapters are skipped with per-attempt cleanup ([#1887](https://github.com/asheshgoplani/agent-deck/pull/1887)); a live control pipe with no socket returns an error instead of panicking ([#1940](https://github.com/asheshgoplani/agent-deck/pull/1940)).
- TUI: remote sessions use the same status indicators as local ones ([#1944](https://github.com/asheshgoplani/agent-deck/pull/1944), builds on [#1865](https://github.com/asheshgoplani/agent-deck/pull/1865)); mouse-wheel routes to the preview in stacked layout ([#1782](https://github.com/asheshgoplani/agent-deck/pull/1782)); cursor sessions prefer the standalone agent CLI ([#1890](https://github.com/asheshgoplani/agent-deck/pull/1890)).

### Security

- **Spawn-failure sidecars never persist env credential values**, are written 0600, and pre-existing world-readable records are hardened on upgrade ([#1934](https://github.com/asheshgoplani/agent-deck/pull/1934)).
- Headless MCP web access hardened with fail-closed auth ([#1953](https://github.com/asheshgoplani/agent-deck/pull/1953), builds on [#1840](https://github.com/asheshgoplani/agent-deck/pull/1840)); log-injection and unchecked-close CodeQL findings resolved ([#1909](https://github.com/asheshgoplani/agent-deck/pull/1909)).

### Fixed

- **A restarted session no longer shows a permanent false error while its tmux process runs fine.** A restart recreates the tmux session under a newly minted name, and nothing recorded that name: the TUI polled a session that no longer existed, reported `error` for a healthy process, and `Enter`/`R` could not clear it because every retry aborted the same way and leaked another orphaned tmux session. The name and the status a restart ends in are now written where they are produced, by a targeted two-column update, so they survive whether or not the save that follows succeeds — and the TUI no longer mistakes its own restart write for another process's change ([#1868](https://github.com/asheshgoplani/agent-deck/pull/1868), [#1871](https://github.com/asheshgoplani/agent-deck/pull/1871)).
- **`mcp`, `skill` and `plugin` `--restart` record the restarted session's tmux name.** These paths recreated the tmux session and never wrote its new name, so the stored one kept pointing at the killed session: agent-deck showed the session as errored while its process ran, and the live tmux session was orphaned. Recording happens at the restart chokepoint, which covers `session move --restart`, `session start`/`restart`, fleet recovery and the web mutator too, and a restart whose bookkeeping fails now says so instead of reporting plain success ([#1870](https://github.com/asheshgoplani/agent-deck/issues/1870), [#1871](https://github.com/asheshgoplani/agent-deck/pull/1871)).

### Added

- **Custom `[tools.*]` conversation ids survive a reboot.** A tool with `resume_flag` set now stores its conversation id in SQLite the way built-ins do, so a restart rebuilds `<command> <resume_flag> <id>` instead of leaving every custom seat to be re-bound by hand. The id is recorded with the tool, the command and the execution location it was captured under, and changing any of those invalidates it rather than replaying someone else's conversation. Ids are kept out of the logs ([#1885](https://github.com/asheshgoplani/agent-deck/pull/1885), [#1949](https://github.com/asheshgoplani/agent-deck/pull/1949)).

## [1.12.0] - 2026-08-14

Stability and correctness release: 30 commits, 21 pull requests and 19 closed issues, with major community contributions.

### Fixed

- **Multiline sends preserve line structure end-to-end**, verified via scoped paste-marker evidence ([#1855](https://github.com/asheshgoplani/agent-deck/issues/1855), [#1897](https://github.com/asheshgoplani/agent-deck/pull/1897)).
- **Remote session identity is location-aware** — the same directory on different hosts no longer collides ([#1850](https://github.com/asheshgoplani/agent-deck/issues/1850)–[#1854](https://github.com/asheshgoplani/agent-deck/issues/1854), [#1858](https://github.com/asheshgoplani/agent-deck/issues/1858), [#1901](https://github.com/asheshgoplani/agent-deck/pull/1901)).
- Codex completion converges across CLI polls ([#1792](https://github.com/asheshgoplani/agent-deck/issues/1792), [#1896](https://github.com/asheshgoplani/agent-deck/pull/1896)); hook status binds to spawn generations ([#1825](https://github.com/asheshgoplani/agent-deck/issues/1825), [#1903](https://github.com/asheshgoplani/agent-deck/pull/1903)).
- Durable last-activity records keep timestamps consistent across restarts ([#1846](https://github.com/asheshgoplani/agent-deck/issues/1846), [#1847](https://github.com/asheshgoplani/agent-deck/pull/1847)).
- OpenCode sessions preserve launch options on restart ([#1843](https://github.com/asheshgoplani/agent-deck/pull/1843)) and no longer leak CLI session polls ([#1848](https://github.com/asheshgoplani/agent-deck/issues/1848), [#1849](https://github.com/asheshgoplani/agent-deck/pull/1849)).
- Watcher adapter recovery failures are contained instead of crashing the engine ([#1886](https://github.com/asheshgoplani/agent-deck/issues/1886), [#1900](https://github.com/asheshgoplani/agent-deck/pull/1900)); interval hooks get bounded output capture and reliable shutdown ([#1829](https://github.com/asheshgoplani/agent-deck/issues/1829), [#1845](https://github.com/asheshgoplani/agent-deck/pull/1845)).
- tmux client/server protocol version mismatch is treated as alive ([#1723](https://github.com/asheshgoplani/agent-deck/pull/1723)); non-numeric telegram/discord IDs no longer hard-fail config load ([#1726](https://github.com/asheshgoplani/agent-deck/pull/1726)).
- Unicode output is preserved for locale-free tmux clients ([#1867](https://github.com/asheshgoplani/agent-deck/issues/1867), [#1902](https://github.com/asheshgoplani/agent-deck/pull/1902)).
- Attach no longer eats a keypress after session exit, on local and SSH paths ([#1783](https://github.com/asheshgoplani/agent-deck/issues/1783), [#1835](https://github.com/asheshgoplani/agent-deck/pull/1835)).
- Archived sessions no longer leak into the web sidebar ([#1844](https://github.com/asheshgoplani/agent-deck/pull/1844)); isolated-tree paths honor the IsolateHome marker ([#1861](https://github.com/asheshgoplani/agent-deck/pull/1861)); stale-session output routes by transcript cwd ([#1727](https://github.com/asheshgoplani/agent-deck/issues/1727)); claude flags are no longer injected before subcommands ([#1821](https://github.com/asheshgoplani/agent-deck/issues/1821)).

### Added

- Remote sessions reorder with shift+up/down ([#1875](https://github.com/asheshgoplani/agent-deck/issues/1875), [#1898](https://github.com/asheshgoplani/agent-deck/pull/1898)); remote group headers collapse ([#1874](https://github.com/asheshgoplani/agent-deck/pull/1874)) and descendants of collapsed ancestors stay hidden ([#1878](https://github.com/asheshgoplani/agent-deck/issues/1878), [#1899](https://github.com/asheshgoplani/agent-deck/pull/1899)).
- The composer never submits content not attributable to the operator ([#1777](https://github.com/asheshgoplani/agent-deck/issues/1777), [#1778](https://github.com/asheshgoplani/agent-deck/pull/1778)).
- Web link-opening honors a trusted-domains allowlist, with an explicit `confirm_link_open` toggle ([#1758](https://github.com/asheshgoplani/agent-deck/pull/1758), closes [#1682](https://github.com/asheshgoplani/agent-deck/issues/1682)).

### Changed

- MiniMax model pricing refreshed: M3 added, M2.7 rates reduced — affects cost estimates shown during upgrade ([#1839](https://github.com/asheshgoplani/agent-deck/pull/1839)).

### Security

- Go toolchain bumped to 1.25.13 across the repo, clearing four stdlib vulnerabilities flagged by govulncheck ([#1895](https://github.com/asheshgoplani/agent-deck/pull/1895)).

## [1.11.0] - 2026-08-01

Security and correctness release. Repo-supplied worktree scripts now require explicit consent, path handling around the skills catalog and logs is hardened, `session send` tells the truth about delivery, restarted sessions can no longer resume the wrong conversation, and Ctrl+Q detach works on every session sharing a tmux socket.

### Changed

- **BREAKING (exit codes): `agent-deck session send` now exits non-zero when a message reached the pane but was never confirmed submitted.** Previously `typed`, `typed_not_submitted`, `line_too_long`, `no_evidence` and `send_failed` all exited 0 and reported success, so automation that treated exit 0 as "delivered" could silently drop work at an agent's composer. Only `delivery: submitted` exits 0 now; every other delivery state exits 1 with `code: delivery_failed`. `--json` gains a machine-checkable `submitted` boolean so callers never have to know which delivery strings imply an accepted turn. Retry on `typed` / `typed_not_submitted`; treat `line_too_long` as non-retryable. ([#1793](https://github.com/asheshgoplani/agent-deck/issues/1793), [#1831](https://github.com/asheshgoplani/agent-deck/pull/1831))

### Security

- **Worktree lifecycle scripts (`.agent-deck/worktree-setup.sh`, `worktree-destruction.sh`) now require explicit consent before running.** These scripts execute with the caller's full environment (SSH agent, tokens) whenever a worktree is created or removed — including from the remote worktree-mutation API, which has no terminal to confirm on. `[worktree] run_repo_scripts` (default `"prompt"`) gates execution per repo root + SHA-256 of the script's exact content, re-asking if the content changes; `"always"` restores the previous unconditional behavior and `"never"` blocks these scripts outright. A non-interactive caller under `"prompt"` fails closed with a remediation message instead of hanging or silently executing — approve ahead of time with `agent-deck worktree trust-scripts <path>`, or pass `--allow-repo-scripts` / set `AGENT_DECK_ALLOW_REPO_SCRIPTS=1` for a one-shot, non-persisted bypass (CI). The gate lives at the single choke point both scripts already funnel through (`RunWorktreeSetupAfterCreate`, and `RunWorktreeDestructionBeforeRemove` inside `RemoveWorktree`), so every caller — TUI, CLI, and the remote API — is covered without a per-call-site change. ([#1810](https://github.com/asheshgoplani/agent-deck/pull/1810))
- **Skills-catalog path containment.** Managed skill targets are resolved through descriptor-pinned `os.Root` walks and re-verified by inode identity (`os.SameFile`), so a path component that changes between check and use is refused rather than followed. Symlinked ancestors, cross-filesystem violations, and mount points planted under a managed directory are refused; removal walks the tree itself instead of `RemoveAll`, unlinking symlinks without following them. The legitimate pool-attach pattern (final component is a symlink into the skills pool) is unchanged and pinned by a regression test. ([#1809](https://github.com/asheshgoplani/agent-deck/pull/1809), [#1811](https://github.com/asheshgoplani/agent-deck/pull/1811))
- **Log sanitizer barrier.** `logging.SanitizeValue` now rebuilds the string on every path; the old "nothing to escape" fast path returned its input unchanged, which made the function invisible to dataflow analysis. Non-UTF-8 input now becomes U+FFFD rather than surviving intact — deliberate, and pinned by a test. ([#1809](https://github.com/asheshgoplani/agent-deck/pull/1809), [#1812](https://github.com/asheshgoplani/agent-deck/pull/1812))
- **The Ctrl+Q detach binding no longer builds a shell command from tmux-supplied values.** The socket-wide binding is now a pure tmux-native `if-shell -F "#{m:...}" detach-client`, evaluated entirely inside tmux's format engine with no `/bin/sh` in the path. The same change is applied to `BindMouseStatusRightDetach`. ([#1820](https://github.com/asheshgoplani/agent-deck/pull/1820))
- **Remote worktree creation is refused instead of half-performed.** `add --ssh <host> -w -b` no longer creates a local worktree for a remote session; it refuses with instructions. A bare positional path alongside `--ssh` now routes to `--remote-path` (and must be absolute) instead of being silently misused as a local project path. Thanks [@kewtyboi](https://github.com/kewtyboi). ([#1712](https://github.com/asheshgoplani/agent-deck/pull/1712))

### Added

- **`[interval_hooks]` — run shell commands on a wall-clock cadence** while the TUI is running, independent of session activity: a periodic sync, a health probe, or a poll that dispatches work to sessions. Configured only in your own `~/.agent-deck/config.toml`. Thanks [@jdidion](https://github.com/jdidion). ([#1628](https://github.com/asheshgoplani/agent-deck/pull/1628))
- **Opt-in sparse-checkout inheritance for new worktrees.** `[worktree] sparse_checkout = "inherit"` captures the source worktree's mode and patterns and creates with `--no-checkout`, so a sparse monorepo never materializes the full tree first. ([#1708](https://github.com/asheshgoplani/agent-deck/issues/1708), [#1757](https://github.com/asheshgoplani/agent-deck/pull/1757))
- **Read-only `status --stale` candidate view.** Thanks [@kewtyboi](https://github.com/kewtyboi) for the request. ([#1704](https://github.com/asheshgoplani/agent-deck/issues/1704))

### Fixed

- **A restarted session can no longer resume a different session's conversation.** agent-deck now proves the transcript it is about to resume belongs to that session before passing `--resume`, and declines to resume rather than attaching to someone else's conversation. This was observed live: a restarted child session picked up its parent conductor's transcript. ([#1815](https://github.com/asheshgoplani/agent-deck/issues/1815), [#1830](https://github.com/asheshgoplani/agent-deck/pull/1830))
- **Unknown `CLAUDE_CONFIG_DIR`-inferred profiles warn and fall back** instead of silently selecting a wrong profile, and `CLAUDE_CONFIG_DIR` is exported host-side so the value the session runs with matches the one agent-deck resolved. ([#1790](https://github.com/asheshgoplani/agent-deck/issues/1790), [#1791](https://github.com/asheshgoplani/agent-deck/issues/1791), [#1822](https://github.com/asheshgoplani/agent-deck/pull/1822))
- **Usage-limit bounces are detected from the transcript, not pane text**, with a new usage-limit substate; pane-scraping false positives are gone. Thanks [@AndreIntelas](https://github.com/AndreIntelas). ([#1802](https://github.com/asheshgoplani/agent-deck/issues/1802), [#1806](https://github.com/asheshgoplani/agent-deck/pull/1806))
- **Ctrl+Q detach is scoped per session, not per socket.** Key bindings live on the tmux *server*, and the old guard baked in whichever session started most recently — so on a shared socket every other session silently swallowed Ctrl+Q. Now matched against the invoking client's own session at keypress time. ([#1808](https://github.com/asheshgoplani/agent-deck/issues/1808), [#1820](https://github.com/asheshgoplani/agent-deck/pull/1820))
- **No more black screen on the first frame after detach**, and the redraw no longer costs O(visible rows). ([#1753](https://github.com/asheshgoplani/agent-deck/issues/1753), [#1774](https://github.com/asheshgoplani/agent-deck/pull/1774))
- **A start whose pane cannot reach its working directory is refused.** tmux silently starts the pane in `$HOME` when the directory is gone, so the agent would otherwise run against the wrong tree. ([#1713](https://github.com/asheshgoplani/agent-deck/issues/1713), [#1769](https://github.com/asheshgoplani/agent-deck/pull/1769))
- **The watchdog confirms liveness before restarting a session** — no more restarting a session that was merely quiet. ([#1705](https://github.com/asheshgoplani/agent-deck/issues/1705), [#1768](https://github.com/asheshgoplani/agent-deck/pull/1768))
- **Auth-hold sidecar plus a staleness check on death adoption**, so auth-dead sessions are held rather than flapped. ([#1746](https://github.com/asheshgoplani/agent-deck/issues/1746), [#1751](https://github.com/asheshgoplani/agent-deck/pull/1751))
- **Hermes session status reporting works** — env injection, turn-level hooks, and corrected turn-end mapping. Thanks [@drmzperx](https://github.com/drmzperx). ([#1807](https://github.com/asheshgoplani/agent-deck/pull/1807))
- **`-u` is passed on the remaining attach paths.** Thanks [@Jonesxq](https://github.com/Jonesxq). ([#1789](https://github.com/asheshgoplani/agent-deck/pull/1789))
- **UTF-8 is forced on the terminal-bridge tmux attach**, and **`inject_status_line = false` is honored** on the watcher/reconnect path. Thanks [@hfreire](https://github.com/hfreire). ([#1779](https://github.com/asheshgoplani/agent-deck/pull/1779), [#1780](https://github.com/asheshgoplani/agent-deck/pull/1780))
- **Absolute `project_path` on every local session write path.** ([#1766](https://github.com/asheshgoplani/agent-deck/pull/1766), [#1770](https://github.com/asheshgoplani/agent-deck/pull/1770))
- **An explicit `launch -t` title is locked** against agent name sync. ([#1715](https://github.com/asheshgoplani/agent-deck/issues/1715), [#1750](https://github.com/asheshgoplani/agent-deck/pull/1750))
- **Detached sessions are born at the real terminal size.** ([#1694](https://github.com/asheshgoplani/agent-deck/issues/1694), [#1752](https://github.com/asheshgoplani/agent-deck/pull/1752))
- **Per-session ownership is proven before stopping a service-mode unit.** ([#1754](https://github.com/asheshgoplani/agent-deck/pull/1754))
- **Detach/switch returns instantly at large fleet sizes** ([#1764](https://github.com/asheshgoplani/agent-deck/pull/1764)), and frames are only rebuilt for width when they actually overflow ([#1756](https://github.com/asheshgoplani/agent-deck/pull/1756)).
- **Releases carry SLSA build provenance again, and the Homebrew tap can no longer fail a release.** GoReleaser pushed the brew formula from inside `goreleaser release`, so when the tap token started returning `401 Bad credentials` the whole GoReleaser step failed and every step after it was skipped — including artifact attestation. v1.10.9, v1.10.10 and v1.10.11 therefore shipped with no provenance while `SECURITY.md` told users to run `gh attestation verify`. GoReleaser now only generates the formula (`brews.skip_upload`), provenance is signed *before* the release is published (so an unsigned release is never made visible), and the tap push is a separate best-effort step that runs afterwards and cannot fail the job. The tap push refuses to publish a formula whose version or SHA-256s do not match the verified release assets, and reports failures as a warning annotation plus a job summary instead of silently skipping. ([#1760](https://github.com/asheshgoplani/agent-deck/issues/1760), [#1763](https://github.com/asheshgoplani/agent-deck/issues/1763))

### Documentation

- README session naming — title-lock, `sync_title`, groups. ([#1703](https://github.com/asheshgoplani/agent-deck/issues/1703), [#1823](https://github.com/asheshgoplani/agent-deck/pull/1823), [#1828](https://github.com/asheshgoplani/agent-deck/pull/1828))
- Skill docs: `agent-deck try` scratch sessions ([#1798](https://github.com/asheshgoplani/agent-deck/pull/1798)), fleet cross-reference and `session children` ([#1796](https://github.com/asheshgoplani/agent-deck/pull/1796)), the session-manager vs process-supervisor boundary ([#1797](https://github.com/asheshgoplani/agent-deck/pull/1797)), and the claude-subcommand flag-injection gotcha ([#1801](https://github.com/asheshgoplani/agent-deck/pull/1801)) — all thanks [@tarekrached](https://github.com/tarekrached).
- Substate guidance in the shared conductor CLAUDE.md template. ([#1814](https://github.com/asheshgoplani/agent-deck/pull/1814))

### Internal

- Stale-tmux reaper covers eval binaries and wider socket families, with a DRY_RUN smoke test and a fixed launchd deployment. ([#1749](https://github.com/asheshgoplani/agent-deck/pull/1749))
- Deflaked control-pipe, cgroup-decision and persistence-discovery tests ([#1812](https://github.com/asheshgoplani/agent-deck/pull/1812)); made three `internal/session` tests host-independent on macOS ([#1720](https://github.com/asheshgoplani/agent-deck/issues/1720), [#1755](https://github.com/asheshgoplani/agent-deck/pull/1755)); `TestCanRestartCursor` no longer requires the cursor CLI — thanks [@AndreIntelas](https://github.com/AndreIntelas) ([#1805](https://github.com/asheshgoplani/agent-deck/pull/1805)); strengthened attach return guards — thanks [@terminalchai](https://github.com/terminalchai) ([#1787](https://github.com/asheshgoplani/agent-deck/pull/1787)).
- Dependency bumps. ([#1785](https://github.com/asheshgoplani/agent-deck/pull/1785))

## [1.10.11] - 2026-07-26

Reliability release. Session identity is now immutable after creation, the tmux
paths that could take down a whole fleet are closed, and three separate CPU/fork
storms are gone. Also: a security-clean dependency tree and a large batch of
community fixes and features.

### Added

- **`agent-deck fleet recover` — sequential, verified, brake-equipped fleet recovery.** After a fleet-wide session death (see the tmux entries below), restarting dozens of sessions at once used to be a manual, error-prone sweep that could also trip the OAuth rotation race. `fleet recover` restarts eligible sessions one at a time with spacing, verifies each one actually came back before moving to the next, and stops on a configurable failure threshold instead of grinding through a broken fleet. ([#1742](https://github.com/asheshgoplani/agent-deck/pull/1742))
- **Claude 5 models in the session pickers.** The model picker now offers the Claude 5 family, so new sessions can select them without hand-editing config. Thanks [@scottyallen](https://github.com/scottyallen). ([#1730](https://github.com/asheshgoplani/agent-deck/pull/1730))
- **GPT-5.6 models in the Codex session pickers.** Thanks [@mdrzn](https://github.com/mdrzn). ([#1697](https://github.com/asheshgoplani/agent-deck/pull/1697))
- **Reasoning-effort pickers for Claude and Codex.** Pick the reasoning effort for a session at creation time instead of relying on the tool default. Thanks [@mdrzn](https://github.com/mdrzn). ([#1699](https://github.com/asheshgoplani/agent-deck/pull/1699))
- **hermes: `R`/restart resumes the hermes session instead of silently doing nothing.** Restart was a no-op for hermes sessions, which looked like a hang. Thanks [@xcompass](https://github.com/xcompass). ([#1693](https://github.com/asheshgoplani/agent-deck/pull/1693))
- **Worktree setup-script failures are surfaced in the TUI.** A failing worktree setup script used to fail quietly, leaving a half-prepared worktree with no visible cause. Thanks [@Clarity-89](https://github.com/Clarity-89). ([#1696](https://github.com/asheshgoplani/agent-deck/pull/1696))
- **`agent-deck session handoff` — read-only handoff prompt builder.** Generates a handoff prompt summarizing a session's working context, without mutating the session. Phase 1 of runtime switching. ([#1669](https://github.com/asheshgoplani/agent-deck/pull/1669))
- **`[cursor] hooks_enabled` — durable opt-out for Cursor hooks.** Uninstalling Cursor hooks no longer gets undone by the next TUI auto-install pass; the opt-out persists in `config.toml`. ([#1673](https://github.com/asheshgoplani/agent-deck/pull/1673), closes [#1672](https://github.com/asheshgoplani/agent-deck/issues/1672))
- **Opt-in claim-based polling to dedupe work across concurrent `-g` instances.** New `[performance] claim_polling = true` in `config.toml` makes multiple `agent-deck -g <scope>` instances against the same profile coordinate via a `session_claims` table in `state.db` instead of each redundantly polling every session. Each session is claimed by exactly one instance (30s staleness, longer-scope-wins on overlapping `-g` scopes); ownership is tracked by a per-process token (`<pid>-<started-unix>-<random>`) rather than the raw PID, so a claim can't be mistaken for a different process after PID reuse. Only the owning instance runs the status sweep, idle-timeout watcher, reviver, and control-mode pipe pinning for that session; non-owning instances render statuses from the shared DB state instead of polling tmux themselves. Whichever instance wins a periodic heartbeat-based primary election additionally slow-polls and persists statuses for any orphaned sessions — those claimed by no live instance — on a 30s cadence, without ever claiming them itself. Degradation is fail-open: if `state.db` or the claim table is unavailable, the instance falls back to polling every session itself, exactly as with the flag off. The flag defaults to off, and with it off, behavior is byte-for-byte unchanged: `session_claims` stays empty and every instance polls independently as before.
- **Copy visible terminal text directly from the TUI.** Select a local session and press `V` to copy its current visible pane as plain text, including links. ANSI and terminal control sequences are removed, while the existing native clipboard and OSC 52 fallback chain remains unchanged. The troubleshooting guide also documents Option-drag in iTerm2 and Shift-drag in Linux and Windows terminals. ([#1595](https://github.com/asheshgoplani/agent-deck/issues/1595))
- **Prompt-aware Codex approval command.** `agent-deck session approve <id> [once|always|session|N]` resolves a currently visible Codex approval menu with one digit keypress and no trailing Enter. It requires a live numbered approval overlay, revalidates the same prompt immediately before dispatch, and verifies that the original prompt clears without blindly retrying. This prevents `session send <id> "1"` from racing the approval overlay and submitting `1` as composer text or interrupting the resumed turn.

### Fixed

- **A session's project path is now immutable after creation, so sessions can no longer be re-bound to the wrong directory.** `project_path` was writable post-creation and the session-binding candidate search accepted foreign working directories, so a session could be silently re-pointed at another project's path — corrupting the identity that conversation resume, worktree bookkeeping and group placement all key on. `project_path` is now fixed at creation, and candidates whose cwd does not belong to the session are excluded from binding outright. ([#1731](https://github.com/asheshgoplani/agent-deck/pull/1731), closes [#1729](https://github.com/asheshgoplani/agent-deck/issues/1729))
- **An auth-dead session is held instead of flapping the entire fleet.** When a session's credentials went bad, the status/revive machinery kept retrying it, and each retry churned tmux and the token — turning one broken login into fleet-wide restart flapping (and feeding the multi-session OAuth rotation race). Auth-dead sessions are now parked in an explicit hold state until the credential problem is resolved, so one bad login stays one bad login. ([#1743](https://github.com/asheshgoplani/agent-deck/pull/1743))
- **tmux `show-environment` misses are cached, ending a per-sweep fork storm.** Every status sweep re-ran `show-environment` for sessions that provably had no such variable, forking a tmux client per session per sweep. Misses are now cached, so steady-state CPU no longer scales with the size of a fleet that has nothing to look up. ([#1735](https://github.com/asheshgoplani/agent-deck/pull/1735), closes [#1728](https://github.com/asheshgoplani/agent-deck/issues/1728))
- **codex: the process-file probe backs off to 30s once the session ID is known.** The probe kept polling at its startup cadence forever, so long-lived Codex sessions burned CPU rediscovering something already known. It now backs off after the ID is resolved. Thanks [@jwiegley](https://github.com/jwiegley). ([#1686](https://github.com/asheshgoplani/agent-deck/pull/1686), [#1552](https://github.com/asheshgoplani/agent-deck/issues/1552))
- **Every cadence tmux command is bounded by a deadline.** An unresponsive tmux server could block a cadence command indefinitely, stalling the sweep that owns it. All cadence commands now carry a deadline so a wedged server degrades instead of freezing the poller. Thanks [@drmzperx](https://github.com/drmzperx). ([#1700](https://github.com/asheshgoplani/agent-deck/pull/1700))
- **The tmux terminal bridge is reaped when its websocket peer dies.** A browser terminal whose websocket dropped left its bridge process alive, leaking one per dead peer. Thanks [@hfreire](https://github.com/hfreire). ([#1695](https://github.com/asheshgoplani/agent-deck/pull/1695))
- **Runtime tool detection prefers the pane command.** Detection could misidentify which agent a session is running; reading the pane command first makes it match reality. Thanks [@mdrzn](https://github.com/mdrzn). ([#1719](https://github.com/asheshgoplani/agent-deck/pull/1719), closes [#1718](https://github.com/asheshgoplani/agent-deck/issues/1718))
- **A clean one-shot exit is no longer reported as an error.** Status now reads the pane's exit code, so a command that finished successfully and exited shows as finished rather than red. Thanks [@p4p3r](https://github.com/p4p3r). ([#1725](https://github.com/asheshgoplani/agent-deck/pull/1725))
- **`session send` detects an unsent multi-line initial prompt whose first line is short.** The heuristic that decides whether an initial prompt was already submitted misread short first lines of a multi-line prompt, so the prompt could be left sitting in the composer. Thanks [@p4p3r](https://github.com/p4p3r). ([#1724](https://github.com/asheshgoplani/agent-deck/pull/1724))
- **A dim prompt autosuggestion is never mistaken for an operator draft.** The composer's greyed-out autosuggestion text was read as text a human had typed, so `send` would refuse to overwrite it. Thanks [@thelastguardian](https://github.com/thelastguardian). ([#1677](https://github.com/asheshgoplani/agent-deck/pull/1677))
- **SGR state is isolated across incremental row repaints.** Colour and attribute state bled between rows when only part of the list was repainted. Thanks [@mdrzn](https://github.com/mdrzn). ([#1716](https://github.com/asheshgoplani/agent-deck/pull/1716))
- **The last visible row of a group renders its `└─` connector correctly.** `IsLastInGroup` is recomputed against what is actually visible, so filtering no longer leaves a dangling tree connector. Thanks [@xcompass](https://github.com/xcompass). ([#1667](https://github.com/asheshgoplani/agent-deck/pull/1667))
- **Remote host headers align flush with local root groups.** Thanks [@xcompass](https://github.com/xcompass). ([#1665](https://github.com/asheshgoplani/agent-deck/pull/1665))
- **The browser terminal translates native terminal keystrokes.** Keys that work in a real terminal (control sequences, navigation) now reach the session from the web terminal instead of being dropped or mistranslated. Thanks [@dbeaudoin](https://github.com/dbeaudoin). ([#1662](https://github.com/asheshgoplani/agent-deck/pull/1662))
- **The New Session path cursor parks at the end of the path on reopen.** Reopening the dialog put the cursor at the start, so typing spliced text into the middle of an existing path. ([#1737](https://github.com/asheshgoplani/agent-deck/pull/1737), closes [#1702](https://github.com/asheshgoplani/agent-deck/issues/1702))
- **Handoff resolution reuses the transcript UUID fallback.** Handoff could fail to resolve a session whose ID was only recoverable from the transcript, which the rest of the codebase already knew how to handle. Thanks [@vigneshakaviki](https://github.com/vigneshakaviki). ([#1740](https://github.com/asheshgoplani/agent-deck/pull/1740), closes [#1671](https://github.com/asheshgoplani/agent-deck/issues/1671))
- **Insert mode no longer creates a throwaway tmux session on every entry, and its client can never be mistaken for your main tmux server.** `OpenKeySender` spawned a bare `tmux -C`. A control-mode client with no command falls back to `new-session`, so each insert-mode entry minted an extra session with a live shell pane — one pty apiece — that `Close()` never killed. It now attaches explicitly (`tmux -C attach-session -t <target>`), creates nothing, verifies the attach handshake so a vanished target degrades to the per-call `send-keys` path instead of holding a dead client, and tears down its whole process group on `Close()`. The explicit argv matters independently: on macOS a process keeps the argv it was exec'd with, so the default socket's server — auto-started by one of these bare clients — was itself named exactly `tmux -C`, and a maintenance job matching `pgrep -fx "tmux -C"` killed it along with every live session on it. Pinned by `TestOpenKeySender_CreatesNoImplicitSession` and `TestOpenKeySender_ArgvIsNeverBareControlMode`.
- **Test tmux servers are now killed before their socket dir is removed, instead of being stranded alive.** `testutil.IsolateTmuxSocket` and `ShortTmuxSocket` went straight to `RemoveAll` under a comment claiming the kernel cleaned up after the server. Unlinking a Unix socket does not signal its listener: the server kept running, kept its panes and their ptys, and was left unreachable by every socket path in existence, so nothing could ever reap it again. Both helpers now kill every server under the dir first, addressing each by absolute `-S <path>` with a TMUX-scrubbed environment so the kill cannot resolve somewhere other than the spawn did. Pinned by `TestIsolateTmuxSocket_CleanupKillsServersBeforeRemovingDir` and `TestShortTmuxSocket_CleanupKillsServer`.
- **The #1031 launch-race teardown now actually reaps its server.** The test's launch subprocesses run with `TMUX*` stripped, so their `-L <socket>` resolved under tmux's default base — while the teardown, inheriting the package `TestMain`'s isolated `TMUX_TMPDIR`, looked for the same name somewhere else entirely. `kill-server` found nothing, said so, and the error was discarded with `_ =`; every run left its servers behind. Teardown now shares the subprocesses' exact socket resolution, checks the error, and fails the test if a server outlives it.
- **tmux test isolation is now sticky, so goroutines that outlive a test suite can't reach your real tmux server.** `testutil.IsolateTmuxSocket`'s cleanup restored `TMUX` / `TMUX_PANE` / `TMUX_TMPDIR`, on the reasoning that `go test` should not leave the developer's shell env altered. It never could — a child process cannot change its parent shell's environment — so the only reader of the restored values was the dying test binary, where agent-deck leaves background goroutines running (status pollers, `Instance.watchForFastDeath`) that outlive the test that started them. Restoring re-pointed their late tmux calls at the **real default server**; the new guard below caught one in the act, running `tmux has-session` against `/tmp/tmux-<uid>/default` after its suite had already printed `PASS`. Cleanup now leaves the process isolated: `TMUX`/`TMUX_PANE` stay unset and `TMUX_TMPDIR` is parked on a path that can never be a directory, so a late tmux call fails instantly instead of reaching the live fleet — and cannot start a fresh server that no teardown would ever reap. A nested call still hands back an outer *isolated* dir, so per-test isolation on top of a package `TestMain` keeps working.
- **A test run can no longer reach your live tmux server by accident: the argv factory now refuses spawns that would land on the default socket.** Isolation used to be judged entirely by `$TMUX`, and the guard treated "`$TMUX` is unset" as safe — "there's no inherited socket to leak onto". tmux does not need `$TMUX`: with no `-S`, no `-L` and no `TMUX_TMPDIR` it resolves to `<tmpdir>/tmux-<uid>/default` on its own. So a package whose `TestMain` forgot to isolate, or a test that scrubbed `TMUX*` from an env to simulate a detached child, reached the real server while every existing check reported success — and one `kill-server` on that path ends every live session on the machine. `tmuxExec`/`tmuxExecContext` now mirror tmux's own socket resolution and panic, before the subprocess exists, when a test binary's spawn would target the user's default server; the panic names the offending argv and the fix. Name-keyed servers in the same directory are still allowed (a distinct server, wasting a pty at worst). `testutil.IsolateTmuxSocket` additionally refuses to hand back a `TMUX_TMPDIR` that is itself tmux's default base — an "isolation" that would make cleanup's own `kill-server` the thing that kills the fleet. Production is unaffected: the guard is inert outside `go test` binaries, where the default socket is the correct target.
- **`scripts/reap-stale-tmux.sh` identifies servers by socket path only.** The maintenance reaper for leaked test servers is now shipped in the repo. It probes candidates with `tmux -S <socket> list-sessions` and kills through that same path — never `pgrep`, `pkill`, or any process-name match, because argv is not identity (see the keysender entry above). It reaps only the two test-only socket conventions (`ad1031-*`, and the `ad-tmux-*` / `ad-sock-*` per-run dirs), explicitly excludes the default socket, keeps the high-pty-usage warning, and supports `DRY_RUN=1`.

- **A manual session rename no longer reverts to the folder default after a reload race.** When a rename's save was skipped (`isReloading=true`), the title was queued in `pendingTitleChanges` and re-applied after the storage-watcher reload — but only the title *string* was queued, not its `TitleLocked` intent. The reapplied title therefore came back **unlocked**, so the very next `#572` Claude-name sync overwrote it with Claude Code 2.1.19x's auto-derived cwd-folder name (e.g. `myproject` → `myproject-3a`). The queue now carries the lock state alongside the title: a user rename is restored **locked** (survives the sync), while a sync-sourced title stays unlocked (keeps tracking Claude). Pinned by `TestHomeRenamePendingChangeRestoresTitleLock`. (related to [#697](https://github.com/asheshgoplani/agent-deck/issues/697))

- **tmux: orphaned `tmux -C` control clients no longer accumulate until they exhaust the pty table.** `killStaleControlClients` only sweeps clients attached to a single named session and only fires inside `PipeManager.Connect()`, so orphaned control clients (left by any TUI that crashed / was SIGKILL'd / OOM-killed, reparenting their `tmux -C attach-session` child to init/launchd) were only reaped for sessions the next TUI actively reconnected to. Orphans belonging to every other live session accumulated indefinitely — observed in the wild as **176 orphaned `tmux -C` clients** against the macOS `kern.tty.ptmx_max=511` pty cap, after which no new tmux session or terminal could be allocated at all. A new server-wide `SweepStaleControlClients(socketName)` runs `list-clients` without `-t` and reaps orphans across *every* session in one pass; it is invoked once at TUI startup so each launch clears the entire backlog left by prior dead TUIs. Live sibling TUIs (`instances.allow_multiple=true`) are preserved via the existing `isControlClientOrphan` check (#927). The per-session `Connect()` sweep is unchanged; both now share a `reapStaleControlClients` helper, preserving the `stale_control_clients_swept` observability contract.
- **eval harness: TUI-launching invocations no longer leak the agent-deck process past the test.** `runBinStderrShort` drove bare-flag invocations (`-g/--select` with no subcommand) through `cmd.CombinedOutput()`, but those fall through to TUI startup which never exits on its own in a non-PTY harness. The call blocked until the Go test timeout, after which the reparented `agent-deck` process (and any tmux sessions it spawned) outlived the test — observed as orphaned `agent-deck -g work --select beta` processes lingering from `agent-deck-eval-bin-*` temp dirs. A new `harness.RunBounded(cmd, timeout)` runs the binary in its own process group and SIGKILLs the whole group at the deadline. The shared build binary's temp dir is now also removed via a `TestMain` hook (`harness.RemoveBuildArtifacts`) instead of leaking ~15 MB per `go test` run.
- **eval/launch-race tests: leaked `tmux -L ad1031-*` servers no longer pile up across crashed runs.** The isolated tmux server used by the #1031 launch-race tests was reaped only via `t.Cleanup`, which never runs on test timeout, hard panic, or test-binary SIGKILL — and because the socket name was timestamp-derived, every such run leaked a brand-new, uniquely-named server no later run could reach or reap. The socket name is now deterministic per test (FNV hash of `t.Name()`), and the new `isolatedTmuxSocket1031` helper kills any server on it at *setup* as well as cleanup, so the next run of the same test reclaims a leftover instead of stacking a new one.

### Security

- **Go dependencies: every open advisory closed, including `golang.org/x/text` GO-2026-5970.** The `go-minor-patch` group bump also carries `golang.org/x/crypto` and `golang.org/x/net`. `govulncheck` is clean at this tag. ([#1689](https://github.com/asheshgoplani/agent-deck/pull/1689))
- **JS test/web dependencies: all six open advisories resolved.** The `tests/web` dependency tree (Playwright harness and web assets) had six outstanding advisories; all are fixed. ([#1734](https://github.com/asheshgoplani/agent-deck/pull/1734))
- **All remaining third-party GitHub Actions are pinned to commit SHAs.** No workflow in this repo now resolves a third-party action by mutable tag. ([#1668](https://github.com/asheshgoplani/agent-deck/pull/1668))

### CI

- **The Playwright reporter writes a clean JSON report.** The report file was polluted with non-JSON output, so downstream parsing of web-test results silently produced nothing — a run could look reported when it was not. Thanks [@vigneshakaviki](https://github.com/vigneshakaviki). ([#1741](https://github.com/asheshgoplani/agent-deck/pull/1741))
- **The weekly-regression report walks nested suites**, instead of stopping at the top level and under-reporting; the settings-drawer visual baseline is refreshed. ([#1678](https://github.com/asheshgoplani/agent-deck/pull/1678), closes [#1674](https://github.com/asheshgoplani/agent-deck/issues/1674))
- **Lighthouse `total-byte-weight` budget recalibrated** to match the current shipped bundle. ([#1666](https://github.com/asheshgoplani/agent-deck/pull/1666))
- Action bumps: `actions/setup-go` 6 → 7 ([#1690](https://github.com/asheshgoplani/agent-deck/pull/1690)), `actions/setup-node` 6 → 7 ([#1691](https://github.com/asheshgoplani/agent-deck/pull/1691)), `actions/setup-python` 6 → 7 ([#1692](https://github.com/asheshgoplani/agent-deck/pull/1692)), `goreleaser/goreleaser-action` 7.2.2 → 7.2.3 ([#1688](https://github.com/asheshgoplani/agent-deck/pull/1688)).

### Tests

- **`session restart --all` JSON output, exit code, and skip reporting are pinned by tests.** Thanks [@c436zhan](https://github.com/c436zhan). ([#1748](https://github.com/asheshgoplani/agent-deck/pull/1748), closes [#1745](https://github.com/asheshgoplani/agent-deck/issues/1745))
- **The status lock is no longer allowed to be held across a slow tmux probe.** A regression test pins the drop. Thanks [@vigneshakaviki](https://github.com/vigneshakaviki). ([#1739](https://github.com/asheshgoplani/agent-deck/pull/1739), closes [#1732](https://github.com/asheshgoplani/agent-deck/issues/1732))
- **Cursor-hooks CLI wiring and the TUI auto-install gate are covered.** Thanks [@AnayGarodia](https://github.com/AnayGarodia). ([#1680](https://github.com/asheshgoplani/agent-deck/pull/1680))

### Docs

- **Naming/identity standard and proactive session-lifecycle design proposals.** ([#1738](https://github.com/asheshgoplani/agent-deck/pull/1738), [#1703](https://github.com/asheshgoplani/agent-deck/issues/1703), [#1704](https://github.com/asheshgoplani/agent-deck/issues/1704))
- The 2026-07-26 fleet-wide session death is written up in full inside the [#1736](https://github.com/asheshgoplani/agent-deck/pull/1736) entry above: a maintenance job matching tmux servers by process name (`pgrep -fx "tmux -C"`) killed the default-socket server, and with it roughly 65 live sessions, because insert mode's bare `tmux -C` client had given that server its argv. The standing rule that came out of it: never identify a tmux server by name or argv, only by socket path.

## [1.10.10] - 2026-07-18

### Added

- **New-session path picker.** Creating a session now offers path autocompletion (`PathSuggest`) plus a create picker, with placeholder and title guards, so you no longer have to type full working-directory paths by hand. ([#1658](https://github.com/asheshgoplani/agent-deck/pull/1658))
- **opencode: SSE-based status tracking via `--port`.** opencode sessions now report live status by consuming the opencode event stream over the configured `--port`, instead of relying solely on pane heuristics. ([#1614](https://github.com/asheshgoplani/agent-deck/issues/1614), [#1655](https://github.com/asheshgoplani/agent-deck/pull/1655))

### Fixed

- **Settings tail is reachable and the resolved config path is surfaced.** The settings view no longer cuts off its final rows, and it now shows the actually-resolved `config.toml` path so you can tell which file is in effect. ([#1661](https://github.com/asheshgoplani/agent-deck/pull/1661), closes [#1659](https://github.com/asheshgoplani/agent-deck/issues/1659))
- **Fresh restart now unarchives the session first.** Restarting an archived session from the TUI unarchives it before the fresh restart, so the restart takes effect instead of silently no-op'ing on an archived row. ([#1654](https://github.com/asheshgoplani/agent-deck/pull/1654))

### Docs

- **"Maintainers & contributors wanted" invitation** added to the project docs, alongside a contributor-side skill mirroring the PR intake gate and a contributor signpost embedded in the main agent-deck skill. ([#1664](https://github.com/asheshgoplani/agent-deck/pull/1664), [#1656](https://github.com/asheshgoplani/agent-deck/pull/1656), [#1657](https://github.com/asheshgoplani/agent-deck/pull/1657))
- **Config-file location docs aligned with `XDG_CONFIG_HOME`.** ([#1663](https://github.com/asheshgoplani/agent-deck/pull/1663))

### CI

- **Observe-only PR intake gate + catch-all CODEOWNERS** added so incoming community PRs are triaged consistently without blocking. ([#1653](https://github.com/asheshgoplani/agent-deck/pull/1653))

## [1.10.9] - 2026-07-02

### Fixed

- **TUI session status now accurately reflects background work and connection state.** Adds background-work detection via pane-content regex, a dedicated connection-status line, and properly skips archived sessions from the status polling loop. ([#1544](https://github.com/asheshgoplani/agent-deck/pull/1544))
- **Grouped child sessions now correctly use their group's configured `config_dir` instead of the ambient `CLAUDE_CONFIG_DIR`.** The group resolver chain now ranks `[groups.X.claude].config_dir` above ambient env (mirrors the instance chain), preventing a grouped child from silently running on the wrong Claude account when launched from a session whose `CLAUDE_CONFIG_DIR` points elsewhere. ([#1532](https://github.com/asheshgoplani/agent-deck/pull/1532))

## [1.10.8] - 2026-07-01

### Fixed

- **TUI startup no longer blocks on a wedged `netstat` (macOS).** `Collector.Start()` previously ran the initial GPU probe and stat collection synchronously inside `Home.Init()`, before Bubble Tea's first paint. A `netstat -ib` call that wedged in the kernel (observed with VPN/utun interface churn) froze the TUI on a blank, input-dead screen for up to ~30 s. `Start()` now spawns all work into the background goroutine immediately and adds a 2-second context timeout to the `netstat -ib` call so a hanging invocation is bounded rather than infinite. ([#1548](https://github.com/asheshgoplani/agent-deck/pull/1548))
- **Title sync no longer clobbers session names with Claude's auto-derived folder names.** Claude Code 2.1.19x began auto-deriving a session name from the cwd folder and stamping it with `nameSource="derived"`. The `#572` title-sync reconciler read `name` without checking `nameSource`, so the derived folder name overwrote agent-deck's `auto_name` handle. `ClaudeSessionNameIn` now treats `nameSource="derived"` as "no user rename", preserving the existing agent-deck name. Names without a `nameSource` (older Claude) are honored unchanged. ([#1545](https://github.com/asheshgoplani/agent-deck/pull/1545))

## [1.10.7] - 2026-06-30

### Added

- **Configurable default `max_concurrent` for new groups via `[group_defaults]`.** New `[group_defaults]` section with a `max_concurrent` key sets the `max_concurrent` value stamped onto newly-created groups, replacing the hardcoded serial default (`1`) introduced in v1.9.1. Precedence: explicit `group create --max-concurrent N` > `[group_defaults].max_concurrent` > built-in `1`. When the key is unset, behavior is byte-for-byte unchanged (new groups stay serial); `0` means unlimited; existing groups loaded from `state.db` are never touched. Covered by `TestGroup_NewGroupDefault_*` (internal/session/group_concurrency_test.go), `TestUserConfig_GroupDefaults_*` (internal/session/userconfig_test.go), and `TestGroupCreate_*` (cmd/agent-deck/group_cmd_test.go). ([#1541](https://github.com/asheshgoplani/agent-deck/pull/1541))

## [1.10.6] - 2026-06-28

### Fixed

- **CLI: global `-p`/`--profile` no longer shadows a subcommand's own `-p`.** `extractProfileFlag` previously scanned the entire arg list before subcommand dispatch, so `agent-deck launch . -p <parent>` had its `-p` swallowed as a phantom profile name and the child was never linked to its parent. The extractor now stops honoring the global flag once a subcommand token is reached, matching the convention that global flags precede the subcommand. Subcommands that define their own `-p` (`launch`/`add` `--parent`, `group move` `--position`) now receive it unmodified. ([#1529](https://github.com/asheshgoplani/agent-deck/pull/1529))

### Docs

- **Fleet skill: document `--parent` (long form) for explicit child parenting and warn against `-p`.** Added a "Need a specific parent?" note, `--parent` in the Useful flags list, and a `-p` pitfall note explaining how the short flag was mis-parsed as `--profile` on older builds, with recovery steps. ([#1531](https://github.com/asheshgoplani/agent-deck/pull/1531))

## [1.10.5] - 2026-06-27

### Fixed

- **Conductor: default HeartbeatInterval to 15 for fresh conductors.** Fresh conductors with heartbeat enabled were created with `HeartbeatInterval` at its zero value, causing them to never send heartbeats until explicitly configured. New conductors now initialize `HeartbeatInterval` to `15` (seconds) when heartbeat is enabled. ([#1511](https://github.com/asheshgoplani/agent-deck/pull/1511))

## [1.10.4] - 2026-06-26

### Added

- **Fleet fan-out CLI: launch parented children and track completions.** `agent-deck launch` gains `--inherit-group` (child inherits parent's group instead of cwd-derived), `--assert-done` / `--no-assert-done` (appends a done-signal instruction to the initial `-m` message for claude children, opt-out), and a new `agent-deck session children` subcommand listing direct children of a session with their status and completion time. A new file-based completion ledger (`completion-ledger/`) records when children finish so `session children` can report outcomes without touching the SQLite schema. The `fleet` skill is now included in the marketplace plugin. ([#1518](https://github.com/asheshgoplani/agent-deck/pull/1518))

## [1.9.77] - 2026-06-25

### Added

- **Per-group and per-conductor Claude configuration.** `[groups."X".claude]` and `[conductors."X".claude]` blocks in `config.toml` now accept `command`, `model`, `env` (inline map), and `config_dir`/`env_file` keys. Resolution order: conductor > group (ancestor-walking) > global `[claude]` > built-in default. `[launch]` now honors `default_path` the same way `add` does. Config parse errors are now cached (not swallowed on repeat loads). New `group show [--resolved]` CLI command shows the effective config at any group path. ([#1483](https://github.com/asheshgoplani/agent-deck/pull/1483))

## [1.9.76] - 2026-06-24

### Added

- **Pin protects sessions from auto/bulk stops.** Pinned sessions are now skipped by the idle-timeout watcher, the bulk "remove all errored" TUI action, and the `session rm --all-errored` CLI command. Unpinning re-arms the idle clock cleanly from the next tick. The `--force` flag overrides the pin guard on the CLI. ([#1521](https://github.com/asheshgoplani/agent-deck/pull/1521))

## [1.9.75] - 2026-06-23

### Fixed

- **TUI: empty and archived-only groups now sink below the view-mode divider.** Groups with no active sessions were appearing above the divider in non-archive view, cluttering the list. The `GroupActivityMap` helper now respects the `viewArchived` flag so placement is consistent with the current view mode. ([#1522](https://github.com/asheshgoplani/agent-deck/pull/1522))
- **tmux: idempotent kill + socket-complete existence cache.** `Kill()` and `KillAndWait()` now return nil when the session is already gone, preventing spurious errors on double-kill. The `Exists()` cache now only trusts positive hits, avoiding false "session dead" conclusions from stale negative cache entries. ([#1517](https://github.com/asheshgoplani/agent-deck/pull/1517))

### Changed

- **Go minor/patch dependency update.** `google.golang.org/api` v0.284→v0.286, `modernc.org/sqlite` v1.52→v1.53, plus transitive `golang.org/x/*` patch bumps. ([#1516](https://github.com/asheshgoplani/agent-deck/pull/1516))

## [1.9.74] - 2026-06-22

### Fixed

- **Visual regression baselines re-synced for Command Center nav tab.** The weekly regression run failed after #1462 added the Command Center tab as the first item in the desktop topbar and mobile bottom bar, shifting every subsequent tab's x-position and producing a nav-row pixel diff in 16 of 17 baselines. The baselines were re-generated on the CI runner (canonical environment) and the `mobile fleet with bottom tabs` test assertion was updated from 4 to 5 tabs. ([#1507](https://github.com/asheshgoplani/agent-deck/pull/1507))

## [1.9.73] - 2026-06-21

### Added

- **Conductors work without remote channels (local-first).** The `conductor setup` wizard now defaults to local-only (no Telegram/Slack/Discord required). A gateway question ("Add remote channels? [y/N]") gates all channel prompts. Heartbeat is always-on by default for all conductors (local included). Re-running `conductor setup` on an existing conductor is now safe and credential-wipe-safe: tokens are only overwritten when a new non-empty value is entered. Conductor templates updated to local-first framing. ([#1474](https://github.com/asheshgoplani/agent-deck/pull/1474))

### Fixed

- **`group create --parent` and `group delete` now work with uppercase group names.** `normalizeGroupPath` no longer lowercases its argument, so groups stored with uppercase letters are reachable by direct lookup. `group delete <name>` now collects all case-insensitive matches and errors on ambiguity (with sorted full-path suggestions) instead of silently deleting a random duplicate. ([#1501](https://github.com/asheshgoplani/agent-deck/pull/1501))

## [1.9.72] - 2026-06-19

### Added

- **`group_sort` config option to choose within-group session ordering.** Sessions inside a group now display in **creation order by default** (honoring the `K`/`J` manual reorder), instead of the status/recency "actionable" sort. Set `group_sort = "actionable"` in `config.toml` to restore the most-recently-actionable-first behavior. Pin-top/pin-bottom and the Maestro supervisor still surface as before in both modes. ([#1443](https://github.com/asheshgoplani/agent-deck/pull/1443))

- **Session-switcher hotkey is now opt-in (disabled by default).** The `switch_session` hotkey is no longer bound by default to avoid conflicts. Add `switch_session = "<key>"` under `[hotkeys]` in `config.toml` to enable it. ([#1478](https://github.com/asheshgoplani/agent-deck/pull/1478))

- **Session-switcher dialog shows title/subtitle and auto-expands width.** Named sessions display a distinct title and subtitle; the dialog automatically widens to fit the longest row so labels are never truncated. ([#1475](https://github.com/asheshgoplani/agent-deck/pull/1475))

- **Worktree-destruction hook before linked worktree removal.** If `agent-deck-worktree-destroy.sh` (or `.agent-deck-worktree-destroy.sh`) exists in the repo root, it runs with a 60 s timeout before `git worktree remove`, enabling pre-cleanup steps (saving state, notifying services, etc.). ([#1487](https://github.com/asheshgoplani/agent-deck/pull/1487))

### Fixed

- **Orphaned sub-sessions no longer shuffle position between renders.** Sub-sessions whose parent session lives in a different group were emitted in Go's randomized map-iteration order, so they jumped around on each redraw. They now render in a stable order (by persisted `Order`). ([#1443](https://github.com/asheshgoplani/agent-deck/pull/1443))

- **Forked sessions inherit tool identity for Claude-compatible tools.** When forking a session that uses a Claude-compatible tool (gemini, codex, opencode, etc.), the fork now preserves the parent's tool instead of resetting it to `"claude"`. ([#1479](https://github.com/asheshgoplani/agent-deck/pull/1479))

- **Headless web menu no longer serves stale content after session changes.** The in-memory `MemoryMenuData` snapshot cache is now invalidated on every `notifyMenuChanged` call, so menu state reflects the current session list immediately. ([#1477](https://github.com/asheshgoplani/agent-deck/pull/1477))

- **Dialog boxes respect terminal width.** Help, search, group, MCP, session-picker, skill, and zoxide dialogs use a new `fitDialogWidth` helper that caps dialog width to `termWidth - 10`, preventing overflow and border clipping on narrow terminals. ([#1476](https://github.com/asheshgoplani/agent-deck/pull/1476))

- **Docker sandbox pre-trusts `/workspace` at first launch.** The Claude home seed written into sandbox containers now includes `/workspace` in the projects trust map, so workspace-trust dialogs no longer block headless sessions on first run. ([#1490](https://github.com/asheshgoplani/agent-deck/pull/1490))

- **Status & daemon reliability hardening** ([#1481](https://github.com/asheshgoplani/agent-deck/pull/1481)):
  - A foreign `claude -p` child that inherits `AGENTDECK_INSTANCE_ID` and fires hooks under the parent's ID no longer flips the parent session's status (bind rejection now also restores the pre-event hook fields).
  - A transient tmux-inferred flip away from `running` (long tool-call past hook freshness window, or `CapturePane` failure) is held for one confirming sample before firing a completion event to the conductor.
  - `conductor setup` detects the macOS launchd Background domain and skips the unload/reload cycle, preventing cross-domain eviction of the live notify-daemon.
  - Notify-daemon status probes are now bounded (6 s per instance, 30 s per pass) so a hung tmux call can't mute the entire delivery loop; a timed-out instance retries next pass and logs a rate-limited stall breadcrumb.

## [1.9.71] - 2026-06-17

### Fixed

- **tmux: keep live control pipes only for active sessions.** Each agent-deck instance now maintains live `tmux -C` control pipes only for the cursor-focused, attached, and recently-viewed sessions (small LRU, capacity 3) instead of connecting every session at startup. This drops per-instance pipe count from ×(all sessions) to ≤4 and eliminates the attach-storm freezes and tmux-server backpressure that occurred when running multiple deck instances against a shared session set. A 500 ms reconciler goroutine replaces the old eager-connect startup burst; background sessions ride the existing 2 s status poll. Backward-compatible: a nil predicate retains the legacy "want everything" behavior.

## [1.9.70] - 2026-06-16

### Fixed

- **SSE streams accept query token so headless `--token` deployments load over Tailscale (menu + command center).** EventSource cannot set an `Authorization` header, so the menu and Command Center live streams (`/events/menu`, `/events/command-center`) returned 401 in headless `--token` mode (v1.9.68/69) and never loaded over Tailscale. A new `authorizeStreamRequest` accepts the token via query param in addition to the header, mirroring the existing WebSocket exception; JSON API endpoints stay header-only, and a bad or missing token still 401s (loopback/no-token behavior unchanged).

## [1.9.69] - 2026-06-16

### Added

- **Cursor Agent CLI: hook-based running→waiting status transitions for conductor notifications.** Wire Cursor Agent CLI lifecycle hooks (`sessionStart`, `beforeSubmitPrompt`, `preToolUse`, `postToolUse`, `stop`, `sessionEnd`) into agent-deck's hook handler so conductors receive inbox events reliably. New `cursor-hooks install/uninstall/status` subcommand; hooks are auto-injected silently on TUI startup when the cursor binary is present. Hook event names from all tools (Claude, Gemini, Hermes, Codex, Cursor) are now normalized case-insensitively so camelCase (Cursor), snake_case (Hermes), and PascalCase (Claude) all resolve correctly.

- **Cursor sessions can be restarted (`R` key / `session restart`).** `CanRestart()` now returns true for Cursor sessions, and `Restart()` has a dedicated respawn-pane path with `--continue` to resume the workspace-scoped chat, matching the pattern used by other agent tools.

### Fixed

- **Cursor launch with `-m` no longer times out when the pane is already showing the prompt.** `sendMessageWhenReady` and `session send` shared a readiness loop that ignored tmux's `"starting"` window-state: if `GetStatus()` returned `"starting"`, the loop kept waiting even when the Cursor prompt was already visible. The loop now probes the pane directly via `CapturePaneFresh` in that state and returns ready immediately. Readiness polling is factored into a shared `internal/send.WaitForAgentReady` helper used by both paths. The default readiness budget for `StartWithMessage` is raised from 60 s to 10 min to accommodate slow-starting agents (Cursor + many MCPs).

### Security

- **esbuild updated to 0.28.1 (CVE fix: path traversal in local dev server on Windows via `\` in HTTP request paths).** Routine dep bumps also include fuzzy 0.1.3 and google.golang.org/api 0.284.0.

## [1.9.68] - 2026-06-15

### Added

- **Command Center — a live, two-way fleet god-view tab in the web UI.** A new first tab in `agent-deck web` that renders cross-project status live and lets you act on it, productizing the hand-made conductor status pages into a real feature. It composes the existing web-server plumbing (the SSE feed, the WebMutator security model, the profile model, and the supported `session send` inbound path) — no new server, no new daemon, no new auth surface.
  - **Live, no polling.** A new `GET /events/command-center` SSE stream (fingerprint-diffed + heartbeat, subscribed to the same change channel as the menu feed) pushes a synthesized snapshot the instant fleet state changes; the panel re-renders off a signal with no reload.
  - **Completion notifications.** The stream diffs each session's status between snapshots server-side and fires a "✅ X just finished" toast when a session transitions out of `running`.
  - **See-everything, noise filtered.** Per-conductor rows show health plus active child sessions and what each is working on; error/stopped sessions are filtered out by construction, and Honest Status v2 substates (`model-unavailable` / `auth-401`) are surfaced distinctly instead of hidden as "running".
  - **Decisions waiting on you.** Parsed live from the agent-deck conductor's open-items list, each with a comment affordance that prefills the input.
  - **Two-way input.** An input box with a Maestro/conductor target picker routes a typed instruction to `POST /api/command-center/ask`, which delivers via the supported `session send` path (argv-safe, target-allowlisted against live conductors, mutation-gated, CSRF fail-closed, and journaled by correlation id without the raw text). Replies reflect back through the live feed.
  - Private by construction: inherits the web server's loopback-default / token / CSRF / mutation gates. Reachable on desktop, tablet, and phone. No secret-shaped field is ever in the payload.

## [1.9.67] - 2026-06-15

### Added

- **Self-heal supervision Stage 1: observe-only detection, no recovery actions.** A deterministic policy module (`internal/selfheal`) that consumes the Honest Status v2 substate layer and, for every session each poll cycle, evaluates a conservative "truly stuck" predicate and **logs what it would do — taking zero action**. A session is a candidate only when ALL hold: its substate is a known-stuck class (`model-unavailable` / `auth-401` / `idle-at-empty-prompt`), it is not actively busy, not mid-turn, has dwelled past a cause-specific threshold, is not stopped, and is not opted out — confirmed across two independent reads. The safety state-machine (per-session and global rate caps, backoff, circuit breaker, and flicker-detector subscription) is fully exercised and logged, but in observe mode it never executes a recovery: the observe engine holds no action executor at all, so "no recovery primitive is ever called" is a structural guarantee. Modes `single_action` / `full` are defined but guarded (they refuse to act) until the next stages are re-approved. Every detection emits one structured NDJSON audit record (substate, dwell, the two confirming read signatures, decision, caps state, and the `would_have` action) to a durable per-profile sink under `runtime/selfheal/`, for review over the observe window. Configured via `[selfheal]` (`enabled` kill-switch, `mode`, per-session/group opt-out, cap dials); disabled by default. Runs inside the existing transition/state daemon — no new watchdog process.
- **`instances.last_sent_at` column (schema v13).** The keysender send path now stamps a durable "we last sent it something" timestamp on every delivered send, via a targeted single-column write (never a whole-row rewrite). The self-heal predicate measures the `idle-at-empty-prompt` dwell from this clock, so a session is only ever considered stuck at an empty prompt if we actually sent it something and nothing happened — a long-deliberately-idle session (no send) is never a candidate. Additive migration; legacy rows default to "never sent".

## [1.9.66] - 2026-06-15

### Added

- **Honest Status v2: distinct session substates** (follow-up to the [#1400](https://github.com/asheshgoplani/agent-deck/issues/1400) error-banner detection). The coarse `running`/`waiting`/`idle`/`error`/`stopped` status now carries an additive `substate` refinement so a supervisor (human or Maestro) can tell *why* a session is in its state. Three conditions that previously all looked like a live "running" session are now distinguished: **model-unavailable** (the Fable-down no-op loop — "X is currently unavailable" / "Crunched for 0s"), **auth-401** (a "Please run /login" / "API Error: 401" / "socket connection closed" banner the session cannot recover from), and **idle-at-empty-prompt** (genuinely sitting at the prompt) versus a session actively working. The substate is surfaced in the TUI (distinct glyph for the model-unavailable and auth-login error cases) and in `status --json` / `list --json` / `session show --json` via a new `substate` field — existing fields are byte-stable, the field is only added. Each status-transition event now carries the substate as a structured field, so fleet telemetry can later flow to an operational knowledge graph without changing the event path.
- **`internal/safeio`: a shared "never lose a user artifact" primitive.** The bespoke data-safety guards that grew at three sites after the 2026-06-04-class data-loss incidents (the [#1383](https://github.com/asheshgoplani/agent-deck/issues/1383) empty-payload / section-drop guards, the [#1429](https://github.com/asheshgoplani/agent-deck/issues/1429) copy-verify-before-remove relocation, the [#1449](https://github.com/asheshgoplani/agent-deck/issues/1449) sibling-use worktree guard) are distilled into two composable helpers: `SafeOverwrite` (backup → atomic durable write, refusing destructive empty/guard-vetoed writes *before* any mutation) and `SafeRemove` (refuses to delete a still-referenced or only-copy path, and an empty path). The `state.db` and `config.toml` pre-write backups and the conductor-relocation source removal now go through `safeio`, replacing the duplicated copy/rename/refusal logic with one tested primitive — making this whole class of data loss structurally hard rather than guarded case-by-case.

### Fixed

- **Headless `web --no-tui` daemon now works under a process supervisor** ([#1455](https://github.com/asheshgoplani/agent-deck/pull/1455), fixes [#1452](https://github.com/asheshgoplani/agent-deck/issues/1452)). Two bugs made `agent-deck web --no-tui` unusable when running under launchd/systemd: (1) The single-instance guard (`ElectPrimary`) was missing the same `!webHeadless` exemption already present on the three adjacent TUI-only guards, so a supervised headless daemon crash-looped when a TUI held the profile primary. (2) A tmux attach client with no `TERM` (common under supervisors) aborted with "open terminal failed: terminal does not support clear" leaving the browser terminal blank. A new `ensureTERM()` helper guarantees a usable `TERM` on the attach environment; the daemon now coexists correctly with an interactive TUI.

## [1.9.65] - 2026-06-14

### Fixed

- **Worktree finish on a shared worktree no longer strands sibling sessions** ([#1449](https://github.com/asheshgoplani/agent-deck/issues/1449)). Finishing (or deleting) one of several sessions that share a single git worktree used to remove the shared worktree directory and delete the branch, leaving the remaining sessions pointing at a missing worktree. Both teardown paths now count other live sessions whose worktree path resolves (via `EvalSymlinks`) to the same directory; while any sibling remains, the destructive `git worktree remove` + branch delete are skipped and only the finished session's record is dropped. The last sharer cleans up as before, and the existing "never delete the original repo" guard is preserved.
- **Help overlay documents the archive shortcuts.** The `?` help overlay now lists the archive family — `A` (archive), `Shift+U` (unarchive), and `^` (toggle archived view) — which were reachable in the TUI and shown in the top filter bar but missing from help.
- **A session that was added but never started shows idle, not error.** A freshly added session with no running tmux is now classified as idle (`○`) instead of error (`✕`); a session that was started and then lost its tmux still surfaces as error.

## [1.9.64] - 2026-06-14

### Changed

- **Conductor enabled-state is derived from filesystem presence; the `[conductor].enabled` flag is removed** ([#1448](https://github.com/asheshgoplani/agent-deck/pull/1448), closes [#1361](https://github.com/asheshgoplani/agent-deck/issues/1361)). The flag was redundant and a footgun: write-once-true, never legitimately set false, and its only reachable "off" value silently broke the heartbeat (`heartbeat.sh` exits 0 with no log) and killed the bridge daemon. The conductor system is now active exactly when a conductor exists on disk, via a new `ConductorSystemActive()` helper (`len(ListConductors()) > 0`). All four former gate sites were converted: the setup wizard (runs first-time channel setup when no conductors exist), `conductor status` (the `--json` `enabled` field stays byte-stable — true exactly when conductors exist — so the generated `heartbeat.sh` is unchanged), and the Python bridge daemon (gates on conductor presence). Graceful migration: pre-existing configs carrying `enabled = true/false` still load without error (the field is retained but ignored), and a stale `enabled = false` no longer disables a conductor that exists on disk.

### Added

- **Conductors auto-allow read-only and safe CLI commands in their `.claude/settings.json`** ([#1450](https://github.com/asheshgoplani/agent-deck/pull/1450), closes [#1358](https://github.com/asheshgoplani/agent-deck/issues/1358)). A Claude conductor's heartbeat read loop (status → list → session output) no longer drowns the user in permission prompts under `dangerous_mode = false`. `conductor setup` now writes (or merges into) the conductor's `.claude/settings.json` with a scoped policy: read-only commands plus `session restart` are auto-allowed; lifecycle/mutating commands (`session start`/`stop`/`send`, `launch`, `add`, `mcp attach`/`detach`, `session set`/`move`/`switch-account`/`fork`/`remove`) still prompt — `start` because it replays the stored command and accepts `-m` prompt injection, `send` because it types raw keystrokes into the target pane, `launch`/`add` because they accept arbitrary permission-skipping tool commands. File writes are scoped to the conductor's own data files (`*.md`, `state.json`, `task-log.md`), and the conductor's executable/config paths (`.claude/**`, `.mcp.json`, `.envrc`, `*.sh`) are explicitly denied to prevent self-escalation. Shell rules are `Bash(...)`-wrapped, and the merge preserves all unmanaged top-level and nested `permissions` keys (`defaultMode`, `additionalDirectories`, `disableBypassPermissionsMode`, user-added entries) idempotently. Claude-only; codex/hermes conductors are unaffected.

## [1.9.63] - 2026-06-14

### Added

- **Configurable `[conductor].dir` with safe relocation** ([#1429](https://github.com/asheshgoplani/agent-deck/pull/1429), closes [#1427](https://github.com/asheshgoplani/agent-deck/issues/1427)). The conductor base directory can be overridden via `[conductor].dir` (empty = default `<data-dir>/conductor` with legacy fallback; tilde/`$VAR` expanded), routed through every in-process and out-of-process surface (meta/heartbeat/templates, `agent-deck update` bridge refresh, and the Python bridge daemon via an injected `AGENT_DECK_CONDUCTOR_DIR`). A new `conductor migrate-dir` subcommand relocates an existing fleet in one transactional, dry-run-by-default move (copy → verify → commit-config → remove-source), with split-brain detection in `list`/`status` and setup clobber-hardening that preserves in-place-edited `CLAUDE.md`/`POLICY.md` and `meta.json` fields.

### Fixed

- **`conductor migrate-dir`: close the per-entry symlink-alias data-loss path** ([#1429](https://github.com/asheshgoplani/agent-deck/pull/1429)). A conductor's `meta.json` is its only durable record. Under `migrate-dir --apply --force`, a destination home that was a symlink pointing into the source home (or whose `meta.json` aliased the source's) survived the base-level overlap check, the merge-conflict check, and the byte-equal verify — then source removal deleted the alias's backing and left a dangling `meta.json`. Now rejected at three layers: the plan refuses a `--force` destination that aliases the source (`os.SameFile` at any symlink layer, or `EvalSymlinks`-resolves into the source tree); verify additionally requires the target record to be an independent copy under the target base (not a same-inode alias, and resolving within the base); and source removal skips any source whose destination still resolves back into it. Each migrated home and the target base are fsync'd after verify and before the config commit so a crash cannot persist the source deletion while losing a still-dirty target directory entry. Regression tests assert the source's only `meta.json` survives.

## [1.9.62] - 2026-06-14

### Added

- **Prompt the highlighted session from the main list without attaching, with `o`** ([#1446](https://github.com/asheshgoplani/agent-deck/pull/1446), closes [#1410](https://github.com/asheshgoplani/agent-deck/issues/1410)). From Feedback Hub (Lawrence-Dawson): "I wish I could prompt the session from the initial agent deck screen" without entering it. Pressing `o` on a highlighted, running, Claude-compatible session row opens a one-line prompt input at the bottom of the list; submitting routes the text to that session via the existing prompt-state-aware send path — the [#1409](https://github.com/asheshgoplani/agent-deck/issues/1409)/[#1432](https://github.com/asheshgoplani/agent-deck/issues/1432) composer-draft guard plus verified delivery — so the prompt never merges with a half-typed operator draft and a dropped Enter is re-pressed. No attach. Esc cancels, an empty submit is a no-op, and a stopped session is rejected up front with a clear message.

### Fixed

- **An operator's per-session model choice now survives `session restart`** ([#1445](https://github.com/asheshgoplani/agent-deck/pull/1445), closes [#1436](https://github.com/asheshgoplani/agent-deck/issues/1436)). Follow-up to [#1431](https://github.com/asheshgoplani/agent-deck/issues/1431), which made `[claude].default_model` honored at spawn and restart. A new tool-agnostic `model` field — `agent-deck session set <id> model <m>` — persists the selected model into the per-session store each command builder already reads on start/restart (Claude/Gemini/OpenCode/Codex), so a model switched after launch is relaunched on the operator's selection instead of reverting to the baked/default model; an empty value clears the override. The field is restart-required. Note: agent-deck cannot observe an in-pane `/model` switch typed into a running Claude session (Claude exposes no clean model readback), so the documented path is `session set <id> model <m>`.
## [1.9.61] - 2026-06-14

### Fixed

- **`SaveUserConfig` no longer bloats `config.toml` with zero-value fields, and default-true settings survive an explicit `false`** ([#1383](https://github.com/asheshgoplani/agent-deck/pull/1383)). Saving the config previously rewrote every struct field, including unset zero values, so a minimal hand-written `config.toml` ballooned with defaulted keys on the first save. The serializer now omits zero-value scalars (`omitzero`) and empty collections (`omitempty`), and `stripEmptyTOMLSections` removes the orphan section headers the encoder leaves behind, keeping the on-disk file minimal. Critically, the six default-`true` booleans (e.g. global-search enabled, update checks, MCP-pool stdio fallback) were converted to `*bool` so an explicit `false` is encoded and round-trips losslessly instead of being silently dropped and reverting to its `true` default; the heartbeat interval default (15) is likewise preserved across save/reload. The populated `[mcps]`/`[groups]` sections remain protected by the existing section-drop guard and the `config.toml.bak` backup taken before every save.
## [1.9.60] - 2026-06-14

### Added

- **Copy a code block from a session's output with `Y`** ([#1440](https://github.com/asheshgoplani/agent-deck/pull/1440), closes [#1412](https://github.com/asheshgoplani/agent-deck/issues/1412)). Agents constantly emit runnable snippets ("Run this SQL...", "run this in a terminal: ..."), and getting them out of a tmux-hosted pane into the clipboard has been high-friction. Pressing `Y` on a highlighted session extracts the fenced code blocks from its recent output and copies one via the existing OSC52-aware path (works over SSH): a single block copies directly, multiple blocks open a picker. The fenced-block parser follows CommonMark closing-fence rules (a closer must be a bare fence of at least the opening backtick length), so nested fences and `` ```lang `` lines inside a block are treated as content; unterminated streaming fences are closed at EOF so a half-finished command is still copyable. The picker windows its list around the cursor and cell-truncates every row so it never overflows the terminal. `y` (lowercase) remains the YOLO toggle.

### Fixed

- **`worktree finish` on the last remaining session no longer orphans its row** ([#1439](https://github.com/asheshgoplani/agent-deck/pull/1439), closes [#1396](https://github.com/asheshgoplani/agent-deck/issues/1396)). When the finished worktree was the only session in the registry, the command performed all the irreversible git steps (merge → remove worktree → delete branch) and then failed at persistence: the empty remaining list flowed into `SaveWithGroups` → `SaveInstances([])`, tripping the S1 empty-sweep data-loss guard. The command exited 1 while leaving an orphaned session row pointing at a deleted worktree. The row removal now routes through the targeted `RemoveSessionAndVerify` path (a single-row `DELETE` + `SaveGroupsOnly`, the same one `session remove` uses), which removes the last session cleanly without calling `SaveInstances([])`. Both the CLI handler and the headless `WebMutator.FinishWorktree`, which shared the bug, are fixed.
- **Headless `web --no-tui` can now mutate pre-existing sessions and groups** ([#1441](https://github.com/asheshgoplani/agent-deck/pull/1441), closes [#1397](https://github.com/asheshgoplani/agent-deck/issues/1397)). In headless server mode the web UI/REST API could read state but not mutate pre-existing state: deleting an existing session returned 500 `session not found`, and creating a group returned 500 from the empty-`SaveInstances` guard, because the `WebMutator` read the TUI's in-memory instance list which is never populated when no bubbletea loop runs. The mutator now hydrates the in-memory registry from storage on each mutation in headless mode, serialized as a single hydrate → mutate → persist transaction per mutator so concurrent HTTP handlers can't lose updates. In live-TUI mode this is a no-op, leaving the Tea loop sole owner of that state.
- **Stale SSH ControlMaster sockets no longer hang remote-session fetches** ([#1442](https://github.com/asheshgoplani/agent-deck/pull/1442), closes [#1421](https://github.com/asheshgoplani/agent-deck/issues/1421)). When an SSH master process dies unexpectedly (a remote update restarts sshd, a network drop, a remote reboot), its ControlPath socket is left on disk with no listener; because agent-deck uses `ControlMaster=auto`, the next ssh reused that stale socket and hung indefinitely (`ConnectTimeout` only bounds the TCP dial, not the Unix-socket connect to the mux), making every remote session vanish from the TUI until restart. A new sweep probes each socket with a short dial before the periodic remote fetch and the `remote sessions` CLI: a live master is kept, and a socket whose probe returns a confirmed-dead signal (`ECONNREFUSED`/`ENOENT`) is removed so the next connection opens a fresh master. Inconclusive errors (timeout, `EMFILE`/`ENOMEM`/`EACCES`) deliberately keep the socket so a live master is never torn down.

### Security

- **Transcript-path containment is now boundary-aware and fail-closed** ([#1435](https://github.com/asheshgoplani/agent-deck/pull/1435), closes [#1434](https://github.com/asheshgoplani/agent-deck/issues/1434)). `ValidateTranscriptPath` previously used a raw `strings.HasPrefix` against `~/.claude`, which wrongly accepted sibling directories (e.g. `~/.claude-spoof/transcript.jsonl`) whose string prefix matches but which live outside the transcript root. The check now requires the cleaned path to equal the root exactly or begin with `root + os.PathSeparator`, so siblings are rejected. If `os.UserHomeDir()` errors, the path is now rejected (fail-closed) rather than falling through to acceptance. `writeCostEvent` in the hook handler is also unified to use the same shared validator, closing a second reader that had its own weaker inline `HasPrefix` guard.

## [1.9.59] - 2026-06-14

### Fixed

- **Conductor-spawned children honor `[claude].default_model` at spawn and restart** ([#1437](https://github.com/asheshgoplani/agent-deck/pull/1437), closes [#1431](https://github.com/asheshgoplani/agent-deck/issues/1431)). A session carrying any persisted Claude option (skip-permissions, chrome, teammate-mode) but no explicit model has a non-nil `ClaudeOptions` with an empty `Model`, which short-circuited the `NewClaudeOptions` `default_model` fallback — so the launch command dropped `--model` entirely and the child silently booted on Claude's built-in default (Fable, unavailable account-wide) while the registry still showed it `running`. `buildClaudeExtraFlags`, the single chokepoint every start/restart/resume command delegates flag assembly to, now resolves the launch model (explicit `opts.Model` wins, else `[claude].default_model`); because restart routes through the same point, this also fixes the "restart re-bakes the original model" symptom. A `--model` supplied via `--extra-arg` is respected and suppresses the default to avoid a duplicate flag. Persisting an operator's in-pane `/model` switch across restart is split to follow-up [#1436](https://github.com/asheshgoplani/agent-deck/issues/1436).
- **`agent-deck add`/`launch --extra-arg "--model opus"` fails fast instead of silently killing tmux bringup** ([#1437](https://github.com/asheshgoplani/agent-deck/pull/1437), closes [#1431](https://github.com/asheshgoplani/agent-deck/issues/1431)). Each `--extra-arg` is shell-quoted as one argument, so a flag mashed with its value reached `claude` as the single bogus arg `'--model opus'` and `claude` exited on startup, leaving a dead pane the registry still reported as running. `ValidateClaudeExtraArgToken` now rejects a token that starts with `-` and contains whitespace at spawn time, pointing the operator at separate tokens or the first-class `--model` flag.

### Added

- **`opencode` MCP attach/detach support** ([#1420](https://github.com/asheshgoplani/agent-deck/pull/1420), closes [#1288](https://github.com/asheshgoplani/agent-deck/issues/1288)). Catalog MCPs can now be written to opencode's local (`<project>/opencode.json`) and global (`~/.config/opencode/opencode.json`) config in opencode's `{"mcp": {...}}` format, preserving sibling keys. The writers fail closed when an existing config file is unparseable — returning an error and leaving the file untouched rather than resetting it to an empty map — so a transient/partial write or a hand-edited-with-comments (JSONC) file can never wipe the user's `model`/`theme`/`keybinds`.

## [1.9.58] - 2026-06-14

### Added

- **Session switcher: hop between sessions without detaching (`Ctrl+S`)** ([#1411](https://github.com/asheshgoplani/agent-deck/pull/1411)). Press `Ctrl+S` while attached to open an MRU-ordered picker pre-highlighted on the current session. `Ctrl+S`/`Ctrl+A` cycle forward/backward; arrow keys browse without auto-committing; `Enter` attaches immediately; after cycling, the switcher auto-attaches ~1s after the last keypress. `Esc` re-attaches to the originating session when opened while attached, or just closes from the overview. Configurable via `[hotkeys].switch_session`; detach key always wins on conflict. No storage paths touched.
- **Cycle group view modes with `t`** ([#1417](https://github.com/asheshgoplani/agent-deck/pull/1417), closes [#1415](https://github.com/asheshgoplani/agent-deck/issues/1415)). Cycles the session list through Normal / Active-on-Top / Populated-on-Top. Active-on-top surfaces running/waiting sessions above a dim divider within each group; populated-on-top floats non-empty groups above empty ones. Pin positions (#1336) are respected across modes. Mode persists to UI state. Pure partition layer — sorting, collapse, and manual K/J order are unchanged within each section.
- **Shell sessions show a running indicator when a non-interactive foreground process is active** ([#1308](https://github.com/asheshgoplani/agent-deck/pull/1308)). Opt-in via `[status] shell_running_indicator = true` (default false to preserve existing shell→idle default). When enabled, a shell session running `yarn dev` (→ `node`), `mvn spring-boot:run` (→ `java`), etc., shows the running indicator instead of idle; interactive programs (editors, pagers, `ssh`, multiplexers) stay idle. Uses the existing pane-info cache — no new tmux queries per tick. Staleness guards prevent a cache snapshot predating the session's last start from promoting a freshly started session.
- **Auto-named quick sessions show Claude's live task description** ([#1418](https://github.com/asheshgoplani/agent-deck/pull/1418), closes [#1416](https://github.com/asheshgoplani/agent-deck/issues/1416)). A quick session created with an auto-generated name now displays Claude's live task description from the pane (falling back to the saved description, then the generated handle) instead of a generic placeholder, so auto-named sessions are identifiable at a glance. Only applies to auto-named sessions; explicitly titled sessions are unchanged.
- **Conductor spawns inject `AGENTDECK_PROFILE` into the child session env** ([#1430](https://github.com/asheshgoplani/agent-deck/pull/1430), fixes [#1428](https://github.com/asheshgoplani/agent-deck/issues/1428)). A bare `agent-deck` command run inside a non-default-profile session previously had no `AGENTDECK_PROFILE` in its shell, so profile resolution fell through to `default` — silently orphaning auto-parent routing (the caller's instance was looked up against the wrong profile's session list). The effective profile is now injected explicitly at each spawn site (alongside `AGENTDECK_INSTANCE_ID`), so a child spawned from a child carries its own profile rather than a stale inherited one.

### Fixed

- **`session output` (-q / --json / default / --copy) refuses a colliding transcript instead of returning another session's reply** (fixes [#1400](https://github.com/asheshgoplani/agent-deck/issues/1400)). When multiple live instances share one `claude_session_id` they all resolve to the SAME JSONL transcript, so the parsed "last response" was byte-identical for every colliding session — a conductor reading child A could be handed child B's output. The collision-checked resolver `GetJSONLPathChecked` (the guard `session output --stream` already got in #1352) now also gates the `-q`/`--json`/default/`--copy` read path and the `session send --wait` fresh-output wait, failing fast rather than polling/returning a colliding transcript.
- **Sessions showing a tool-rendered error banner are classified as `error`, not `waiting`** (fixes [#1400](https://github.com/asheshgoplani/agent-deck/issues/1400)). After an auth failure (`API Error: 401` / `Please run /login`) or a dead connection (`socket connection closed`), Claude Code redraws its input prompt below the banner, so prompt detection alone reported the session as `waiting` even though it could make no progress. The pane status detector now matches banner-shaped error lines (anchored on the rendered banner text, not bare tokens; quoted/typed lines excluded) and, when not busy, classifies the session as `error` — with error taking precedence over prompt detection and persisting stickily across polls until new activity or user acknowledgment clears it.
- **`session send` no longer merges automated messages into a half-typed operator draft** (fixes [#1409](https://github.com/asheshgoplani/agent-deck/issues/1409)). Automated sends (inbox wake-nudges, heartbeats, bridge messages, watcher events) typed straight into the composer via tmux send-keys regardless of what was already sitting there, submitting merged prompts like `instruct deploy ag[EVENT] …`. The send path now treats a non-empty composer as busy: it holds (bounded) for the draft to clear on its own, then saves the draft, clears the composer (Ctrl+C) and restores the draft — typed back without Enter — after the automated delivery is confirmed. A failed restore is surfaced (stderr warning + `draft_restore_failed` in `--json`) so a cleared draft is never silently lost. Shared `internal/send.ComposerDraft`/`ComposerHasDraft`/`GuardComposerDraft` helpers also guard the TUI's native watcher-event and health-alert dispatch. Claude's idle `Try "…"` suggestion placeholder is not mistaken for a draft. `--no-wait` skips the readiness wait, not the guard (small 2s hold bound).
- **`session send` verifies submission and exposes a machine-checkable delivery status** (fixes [#1413](https://github.com/asheshgoplani/agent-deck/issues/1413)). The Enter race with prompt readiness could leave the payload typed-but-unsubmitted at the composer while the CLI exited 0 — callers (watchers, conductors, Maestro) believed it delivered. After send + Enter the verification loop already re-pressed Enter on an unsent composer (bounded); now a message still unsent after the whole budget exits nonzero with `"delivery": "typed_not_submitted"` (code `DELIVERY_FAILED`) in `--json`, instead of silently succeeding. Successful sends report `"delivery": "submitted"` (or `"unverified"` for non-Claude tools without introspectable composers), plus `held_for_composer_ms` / `saved_draft` / `draft_restored` when the #1409 guard engaged. Applies to the default and `--no-wait` paths.
- **`creds-refresh` keep-warm defaults are derived from `config.toml` profiles** ([#1419](https://github.com/asheshgoplani/agent-deck/pull/1419), fixes [#1414](https://github.com/asheshgoplani/agent-deck/issues/1414)). The default keep-warm set was hardcoded to `~/.claude` + `~/.claude-work`, so hosts with extra account profiles declared in `config.toml` (e.g. `~/.claude-seminno`) silently left those un-warmed — their concurrent sessions kept racing the single-use rotating refresh token into a mid-turn 401 / `/login`. The default set now also covers the global `[claude].config_dir` plus every `[profiles.*]` / `[groups.*]` / `[conductors.*]` config_dir override (legacy pair still included; symlink-aliased dirs deduplicated; only dirs holding a `.credentials.json` survive). Explicit `--config-dir` flags still pin the set.
- **A stale DB row no longer vetoes a fresh terminal hook status** ([#1425](https://github.com/asheshgoplani/agent-deck/pull/1425), fixes [#1424](https://github.com/asheshgoplani/agent-deck/issues/1424)). The notify daemon could let a session row frozen at `running` (from a missed update, or a session created after the daemon loaded its list) override a fresh terminal status from the child's own Stop/done hook — dropping the completion entirely (no transition event, no log line). A non-terminal row now never vetoes a fresh terminal hook; the row only wins when it is itself notify-terminal (where it may be more final, e.g. `error`).
- **Done-sentinel detection works on current Claude Code transcript formats** ([#1423](https://github.com/asheshgoplani/agent-deck/pull/1423), fixes [#1422](https://github.com/asheshgoplani/agent-deck/issues/1422)). The Stop-edge tail scan that detects a worker-printed completion sentinel had drifted from Claude Code's current transcript shape, so real completions were missed. Detection now matches the current formats, with guards that avoid reporting a PREVIOUS turn's sentinel as the current one.
- **Session switcher review-feedback fixes** ([#1426](https://github.com/asheshgoplani/agent-deck/pull/1426), follow-up to [#1411](https://github.com/asheshgoplani/agent-deck/pull/1411)). Restores `SIGINT` handling on the attach raw-mode setup failure paths — a failure there could otherwise leave the process permanently ignoring `Ctrl+C`. Opens the in-attach switcher on the session actually in view after a notification-bar switch (`Ctrl+b 1-6`) rather than the original attach target, fixing pre-highlight / `Esc`-reattach / follow-CWD. The attached status-bar hint now reflects the configured `[hotkeys]` detach/switch bindings instead of hardcoded `ctrl+q`/`ctrl+s` (and is omitted when the switch key is unbound or collides with detach). The switcher resizes with the window; `Show` clears stale picker state when fewer than two sessions remain; and the footer `Esc` hint is context-sensitive ("back" while attached vs "close" from the overview). Documents the switcher as local-only (remote/SSH sessions use a separate attach path).
## [1.9.57] - 2026-06-12

### Fixed

- **Conductor bridge no longer reports a false "Failed to send" when an idle conductor's turn outruns the response timeout** ([#1404](https://github.com/asheshgoplani/agent-deck/pull/1404)). When the conductor is idle on arrival, the bridge delivers the message with a blocking `--wait`; a single turn longer than `RESPONSE_TIMEOUT` (300s) made the CLI exit non-zero and the user was told the send failed even though the conductor kept working. The bridge now classifies the "agent still running" timeout, tells the user "Still working — will reply here when done", and a reply-only watcher delivers the captured output asynchronously once the turn finishes — without re-sending the message (no double-processing). Applied to the Telegram, Slack, and Discord idle paths; complements the #452 busy-path queue.
- **`remote update` can actually update a remote that advertises an available update** ([#1405](https://github.com/asheshgoplani/agent-deck/pull/1405)). `parseRemoteVersion` grabbed the LAST `v` in `agent-deck version` output, so a remote printing `Agent Deck v1.9.49 (update available: v1.9.55)` was mis-read as already being on `1.9.55)` and the update was skipped — a catch-22 where a remote could never be updated while it advertised one. The parser now anchors on the first semver token (the real current version).
- **Forked sessions keep inherited `extra_args` across restarts and further forks** ([#1408](https://github.com/asheshgoplani/agent-deck/pull/1408), fixes [#1407](https://github.com/asheshgoplani/agent-deck/issues/1407)). A fork inherited the parent's extra claude CLI tokens only inside the baked one-shot fork command; the fork's record never persisted them, so the flags silently dropped on the fork's first restart and a fork-of-a-fork never got them at all. `CreateForkedInstanceWithOptions` now persists an independent copy of the parent's `ExtraArgs` onto the fork, matching how `ClaudeOptions` already survive.

### Changed

- **One canonical conductor bridge script, embedded via `go:embed`** ([#1406](https://github.com/asheshgoplani/agent-deck/pull/1406)). The repo carried two hand-maintained, silently drifted copies of `bridge.py` — the standalone `conductor/bridge.py` the tests ran against (had #452 queue/async, hooks, #971) and a ~2,100-line Go raw-string const that actually deployed (had #1386 secret resolution, Discord, #926 reply parsing). They are unified into a single canonical `internal/session/conductor_bridge.py` carrying the per-function union of both lineages (no fix dropped from either side), embedded directly into the binary; `conductor/tests/` and the python-compat CI gate now exercise the exact bytes that deploy. Drift between tested and shipped bridge code is structurally impossible again.
- **Release gate excludes integration-heavy test packages from the blocking run** ([#1331](https://github.com/asheshgoplani/agent-deck/pull/1331)). `internal/tmux`, `internal/integration` and `internal/tuitest` no longer block the release tag (their tmux/systemd/socket dependencies caused recurring flaky release failures unrelated to the code being released); systemd/socket-dependent `mcppool` tests moved behind a `go:build integration` tag with their pure unit tests kept in the gate. A continue-on-error informational step still runs the full integration set on every release.

## [1.9.56] - 2026-06-12

### Added

- **Pin sessions to a fixed top/bottom slot in their group** ([#1336](https://github.com/asheshgoplani/agent-deck/pull/1336), closes [#1335](https://github.com/asheshgoplani/agent-deck/issues/1335)). A new per-session `pin` field (`top` / `bottom` / unset, settable via `agent-deck session set <s> pin top` or the TUI edit dialog's "Pin position" pills) anchors a session outside the status/recency actionable sort — a pinned-bottom session in error no longer jumps to the top of its group, and pinned rows keep manual K/J ordering within their band. Pinned rows carry a 📌 marker and pin edits take effect live, without a restart. Additive schema v11 migration (`pin` column, default empty) — existing rows are untouched.
- **Maestro is presented as the fleet supervisor in the TUI** ([#1401](https://github.com/asheshgoplani/agent-deck/pull/1401)). The `conductor-maestro` session renders with a gold ⬢ glyph, gold title (an explicit per-session color still wins, #391 semantics), and a `[SUPERVISOR]` badge; it surfaces first in its group regardless of status, and its group pins above everything — including the legacy `conductor` group pin.
- **Capability verification checklist** ([#1395](https://github.com/asheshgoplani/agent-deck/pull/1395)). New `docs/verification/` with a user-level capability checklist (markdown + machine-readable JSON) and the results of the first full verification run — groundwork for gating releases on verified capabilities.
- **Conductor setup pre-accepts Claude's workspace-trust dialog** ([#1393](https://github.com/asheshgoplani/agent-deck/pull/1393), closes [#1359](https://github.com/asheshgoplani/agent-deck/issues/1359)). `conductor setup` seeds `hasTrustDialogAccepted` for the just-created conductor directory in the root `~/.claude.json` (the same mechanism #1149 added for multi-repo worktree parents), so a freshly set-up conductor no longer stalls on "do you trust the files in this folder?" at first boot or heartbeat. Claude-only; a failure is logged and never breaks setup.

### Fixed

- **Quick-approve (`a`) targets the highlighted window, not the session's active window** ([#1403](https://github.com/asheshgoplani/agent-deck/pull/1403), fixes [#1369](https://github.com/asheshgoplani/agent-deck/issues/1369)). On a window sub-row, `1`+Enter is now delivered to that exact tmux window (`<session>:<index>`), gated on the window's *detected* tool rather than the session's stored tool — so a Claude permission prompt sitting in a non-active window of a shell-created session is finally approvable. Session rows keep the existing active-window behavior.
- **Restart no longer requires a manual pkill after an unclean exit** ([#1394](https://github.com/asheshgoplani/agent-deck/pull/1394), closes [#1391](https://github.com/asheshgoplani/agent-deck/issues/1391)). `ElectPrimary` now verifies the recorded primary's PID is actually alive (kill -0) instead of trusting heartbeat freshness alone, so a primary killed by SIGKILL/OOM/terminal force-close is reclaimed immediately rather than blocking startup with "already running" until the heartbeat window expired.
- **Default-group delete block shows in a modal instead of a clampable banner** ([#1402](https://github.com/asheshgoplani/agent-deck/pull/1402), follow-up to [#1334](https://github.com/asheshgoplani/agent-deck/pull/1334)). Pressing `d` on the protected "My Sessions" group now opens an acknowledge-only centered modal; the previous bottom-of-screen error banner could be sliced off by the viewport clamp when the panel filled the terminal, leaving the no-op silent in practice.
- **Web profile selector is now static text** ([#1392](https://github.com/asheshgoplani/agent-deck/pull/1392), fixes [#1365](https://github.com/asheshgoplani/agent-deck/issues/1365)). The topbar profile `<select>` looked switchable, but the web server binds one profile at startup and has no switch endpoint — choosing another profile silently did nothing. It now renders as read-only text with an explanatory tooltip.
- **Worktree include-walk no longer recurses into nested worktrees** ([#1398](https://github.com/asheshgoplani/agent-deck/pull/1398)). The `.worktreeinclude` candidate search now stops at any directory carrying its own `.git` entry (linked worktrees, submodules — the same boundaries git itself refuses to cross). Previously each new worktree copied a skeleton of every sibling worktree's gitignored files, growing a `.worktrees/A/.worktrees/B/…` forest one level deeper per spawn (multiple GB observed) and making every worktree creation progressively slower.

## [1.9.55] - 2026-06-11

> This release consolidates the previously unreleased (untagged) `1.9.55`/`1.9.56` changelog sections plus the v1.9.55 merge train — everything since v1.9.54.

### Added

- **Archive/unarchive sessions, with web and TUI parity** ([#1325](https://github.com/asheshgoplani/agent-deck/pull/1325)). Sessions can be archived (schema v10 `archived_at`, additive migration) to stop and hide them without deleting anything: a dedicated **Archived** tab in the web UI and a TUI filter, `A` to archive, `Shift+U` to unarchive, sidebar Archive action, search/filter over archived sessions, and restore without auto-starting tmux. Archiving only sets a flag — conversations, metadata, and rows are untouched.
- **`session switch-account` — move a session to another Claude account, conversation included** ([#1377](https://github.com/asheshgoplani/agent-deck/pull/1377), #924 follow-up). New `agent-deck session switch-account <session> <account>` stops the session, migrates the Claude conversation file into the target account's config dir (copy-only, with destination backup + size verification), sets the account, and restarts with `--resume`. `session set <s> account <name>` now auto-migrates too. Also fixes two worker-scratch bugs that made account switches silently not apply (stale symlinks kept pointing at the old account's profile; `.claude.json` rename-on-write clobbered the mirror symlink).
- **Re-run a worktree's setup script with the `b` hotkey** ([#1379](https://github.com/asheshgoplani/agent-deck/pull/1379)). Re-runs `.agent-deck/worktree-setup.sh` for the selected worktree session (after a rebase, dependency change, or transient failure) without destroying and recreating the session — and without losing the agent's conversation. Spinner + elapsed timer in the preview pane, completion/failure toast, re-entrancy guard, rebindable as `worktree_setup`.
- **`n` on a remote group/session opens a full remote-aware new-session dialog** ([#1388](https://github.com/asheshgoplani/agent-deck/pull/1388), building on [#1364](https://github.com/asheshgoplani/agent-deck/pull/1364)). The dialog pre-fills remote path suggestions and the remote session's group, and the create routes to the remote over SSH with the chosen tool — sessions are never created on localhost (#743 invariant). Previously pressing `n` on a remote row quick-created a shell with no tool selection.
- **PRs now run the full `go test -race` suite** ([#1389](https://github.com/asheshgoplani/agent-deck/pull/1389), closes [#1363](https://github.com/asheshgoplani/agent-deck/issues/1363)). A new `go-test.yml` PR gate mirrors the release gate (gotestsum with known-flaky retry), so stale tests surface at PR time instead of at the release tag.
- **Complete web-UI test loop + weekly visual suite rebuild** ([#1385](https://github.com/asheshgoplani/agent-deck/pull/1385), closes [#1298](https://github.com/asheshgoplani/agent-deck/issues/1298)). Fills web coverage gaps and rebuilds the weekly visual-regression suite for the redesigned app shell. Visual baselines are now **CI-generated only** (`gh workflow run weekly-regression.yml -f update_baselines=true`, then commit the artifact); the stale Docker-generated baselines that failed 18/18 weekly are gone.
- **Per-CLI capability map in the agent-deck skill** ([#1381](https://github.com/asheshgoplani/agent-deck/pull/1381)). Launched sessions now know what each tool can do: a claude/codex/gemini capability matrix (in-session fan-out, skills, MCPs, review, sandbox modes, resume/fork, …) plus a rule of thumb for choosing the `-c` tool for a child session.
- **Session-create flow is now diagnosable from debug.log** ([#1378](https://github.com/asheshgoplani/agent-deck/pull/1378)). `setError` logs footer errors at ERROR level; `sessionCreatedMsg` and `createSessionInGroupWithWorktreeAndOptions` log INFO breadcrumbs that bracket the create flow, so silent session-creation failures leave a trace.

### Changed

- **⚠️ Enter now advances between fields in the new-session dialog by default** ([#1390](https://github.com/asheshgoplani/agent-deck/pull/1390)). On the free-text **Name** and **Branch** fields, Enter moves to the next field instead of submitting — typing a name and pressing Enter no longer silently creates a session with all defaults. **Ctrl+S** is the explicit "create now" shortcut from any field. Restore the old behavior with `[ui].new_session_enter_advances = false`. The same PR makes the dialog remember the last-used tool (persisted in the profile StateDB, never `config.toml`; explicit `[default_tool]` wins), reorders the hot path to **Name → Tool → Path**, and fixes `[claude].default_model` not being applied at spawn for sessions launched without per-session options.
- **TUI lag at scale: cut tmux subprocess load** ([#1372](https://github.com/asheshgoplani/agent-deck/pull/1372), part of [#1366](https://github.com/asheshgoplani/agent-deck/issues/1366)). Navigation no longer fires `capture-pane` for a preview pane that isn't rendered (single-column layout), and the 2 s status sweep backs off adaptively (up to 10 s) when a sweep overruns, instead of piling up and pinning the tmux server.
- **gofmt is enforced in CI** ([#1387](https://github.com/asheshgoplani/agent-deck/pull/1387)). golangci-lint now runs the gofmt linter; existing formatting drift fixed.

### Fixed

- **Nested-scratch credential chaining — 401s persisting across restarts** ([#1384](https://github.com/asheshgoplani/agent-deck/pull/1384)). Successor to #1222/#1224: when agent-deck runs inside a scratch-pinned worker that spawns children, the parent's worker-scratch `CLAUDE_CONFIG_DIR` leaked into config resolution, chaining the child's `.credentials.json` to another worker's (possibly forked) token copy — re-asserted on every restart. Two layers: a resolver guard ignores a `CLAUDE_CONFIG_DIR` that points inside the worker-scratch root, and the credential re-assert collapses nested-scratch chains to the true profile canonical (or refuses to link into the scratch tree at all).
- **Conductor telegram channel self-heals when the persisted `Channels` field is lost** ([#1382](https://github.com/asheshgoplani/agent-deck/pull/1382)). Losing `Channels` (e.g. via an index wipe + manual record rebuild) silently disarmed every channel defense and left bots deaf while sessions kept running. Conductor config (`env_file` exporting `TELEGRAM_STATE_DIR`) is now the durable source of truth: the channel entry is restored at both spawn chokepoints, so `--channels` re-emits on every start/restart/resume. Explicit opt-out (`PluginChannelLinkDisabled`, or removing the env line) wins.
- **bridge.py resolves XDG paths with legacy fallback** ([#1356](https://github.com/asheshgoplani/agent-deck/pull/1356), fixes [#1350](https://github.com/asheshgoplani/agent-deck/issues/1350)). The conductor bridge now resolves config/conductor paths under XDG base dirs with fallback to legacy `~/.agent-deck`, matching the Go side's path resolution.
- **Conductor bridge restart no longer registers a duplicate phantom conductor instance** ([#1380](https://github.com/asheshgoplani/agent-deck/pull/1380), fixes [#1351](https://github.com/asheshgoplani/agent-deck/issues/1351)). The bridge reuses the existing conductor session record instead of adding a new one on every restart.
- **`[conductor.telegram].user_id` (and discord) resolve `$VAR` env references like the bot token** ([#1386](https://github.com/asheshgoplani/agent-deck/pull/1386)). `user_id = "$TELEGRAM_USER_ID"` now resolves through the same path as the token; literal integers unchanged.
- **Badge-update watcher no longer leaks a goroutine and fsnotify watcher on every attach** ([#1375](https://github.com/asheshgoplani/agent-deck/pull/1375)). `WatchBadgeUpdates` was launched before `context.WithCancel` in `Attach()`, so it captured `context.Background()` on the TUI path and was never stopped. After a day of deck hopping this accumulated ~400 leaked goroutines (250 ms poll tickers each) and hundreds of inotify file descriptors consuming ~70% of one CPU core. Fix: move the goroutine launch after the `WithCancel` call.
- **Worktree creation no longer fails when `branch.<name>.remote` holds a fork URL** ([#1376](https://github.com/asheshgoplani/agent-deck/pull/1376)). `getDefaultRemote` now only accepts the `branch.<name>.remote` value when it matches a configured remote name; otherwise resolution falls through to the origin/single-remote logic. Fixes "fatal: invalid reference: git@github.com:/.git/main: exit status 128" when checking out PR branches from fork URLs.
- **`agent-deck add -g work/bar` no longer creates a spurious flat `work-bar` group** ([#1367](https://github.com/asheshgoplani/agent-deck/pull/1367)). `CreateGroup`'s `sanitizeGroupName` replaced `/` with `-` before splitting on it, so a nested group path created the correct nested hierarchy AND a phantom flat group at the root. New `CreateGroupPath` helper splits on `/` and chains `CreateGroup`/`CreateSubgroup` for each level.
- **Codex session detector no longer polls full history after a session ID is bound** ([#1324](https://github.com/asheshgoplani/agent-deck/pull/1324)). Once `CodexSessionID` is populated, `updateCodexSession` returns early instead of walking the entire `$CODEX_HOME/sessions` tree on every poll tick. The disk scan is preserved as a bootstrap fallback for sessions that have not yet acquired a binding. Fixes unnecessary CPU burn on large Codex session histories (reported in v1.9.47).

## [1.9.54] - 2026-06-10

### Added

- **Configurable agent tool-visibility denylist** ([#1346](https://github.com/asheshgoplani/agent-deck/pull/1346)). A new `[ui].hidden_tools` config option lets you hide selected agent tools from the picker (TUI + web), with a picker UI for managing the list. The `shell` tool is always available regardless of the denylist.

### Fixed

- **Quick fork no longer hangs on heavy repos** ([#1354](https://github.com/asheshgoplani/agent-deck/pull/1354)). Copying gitignored files during a fork is now opt-in via `[fork].with_ignored` (default off), fixing quick-fork hanging indefinitely on repos with large gitignored trees (regression since v1.9.49, [#1299](https://github.com/asheshgoplani/agent-deck/pull/1299)).
- **Claude name-sync no longer clobbers user renames or fork titles** ([#1355](https://github.com/asheshgoplani/agent-deck/pull/1355)). Syncing a session's name from Claude no longer overwrites a title the user set manually or a fork's title. Renames now set `TitleLocked` consistently across the TUI, web, and CLI.

### Changed

- **Hardened the cross-platform persistence-verification harness** ([#1309](https://github.com/asheshgoplani/agent-deck/pull/1309)). `verify-session-persistence.sh` now degrades truthfully on macOS/non-systemd hosts: scenarios 3/4 `[SKIP]` when claude argv is unobservable on non-stub hosts — but `[FAIL]` in stub mode (`AGENT_DECK_VERIFY_USE_STUB=1`, i.e. CI), where the stub must record args and a `[SKIP]` would be a false-green on the mandatory gate. Scenario 5 resolves its tmux name via `session show --json`, and a malformed-JSON payload from a successful `session show --json` is surfaced (loud error) rather than masked as an empty name; likewise any non-not-found error from `session show --json` (exit 1 = DB/load/permission) now surfaces instead of degrading to a false-green `[SKIP]` — including down the argv-capture path, where scenarios 3/4 now `[FAIL]` on a real resolver error regardless of stub mode (vs flattening it to empty→`[SKIP]`). Cleanup removes ONLY the exact session titles this invocation created (tracked as each is created) — never a `verify-persist-${PID}` prefix match on `agent-deck list` output, which collided with foreign runs and fired even on a failed preflight (data-loss risks). `RUN_ID` is now per-invocation unique (PID + epoch seconds + `${RANDOM}`) rather than a bare reusable PID, so two runs can never generate identical titles and cleanup can only match its own sessions even across a reused PID. The harness cleans up its own tempdir, requires `jq` explicitly, and the fake Claude stub no longer relies on GNU-only `sleep infinity`. Gated by new macOS + Linux unit tests.

## [1.9.53] - 2026-06-09

### Fixed

- **Notify-daemon no longer rebinds stopped/removed sessions from a stale SessionEnd hook** ([#1352](https://github.com/asheshgoplani/agent-deck/pull/1352)). A late-arriving `SessionEnd` hook could re-bind a session that had already been stopped or removed, causing session-id collisions that led to `session output` reading the wrong pane, dropped child-completion notifications, and mis-delivered input. The daemon now ignores stale rebind requests for sessions that are no longer active. Closes [#1349](https://github.com/asheshgoplani/agent-deck/issues/1349).
- **Create the notifier/bridge systemd log dir before start** ([#1347](https://github.com/asheshgoplani/agent-deck/pull/1347)). The conductor now creates the notifier/bridge log directory before launching the unit, avoiding a 209/STDOUT systemd crash-loop when the directory did not yet exist.
- **Only inject `/opt/homebrew/bin` into generated systemd unit PATH on macOS** ([#1348](https://github.com/asheshgoplani/agent-deck/pull/1348)). The generated conductor systemd unit now adds `/opt/homebrew/bin` to `PATH` only on macOS, instead of unconditionally.

## [1.9.52] - 2026-06-09

### Fixed

- **Shift+Enter and other modified keys work under the kitty keyboard protocol** ([#1333](https://github.com/asheshgoplani/agent-deck/pull/1333)). Modified keys are now delivered in CSI-u form so that Shift+Enter (and other modifier combinations) reach the underlying agent correctly in kitty.
- **Deleting the default group reports an error instead of a silent no-op** ([#1334](https://github.com/asheshgoplani/agent-deck/pull/1334)). The TUI now surfaces an error when a user attempts to delete the default group, rather than silently doing nothing.

### Changed

- **Bump go-minor-patch dependency group** ([#1340](https://github.com/asheshgoplani/agent-deck/pull/1340)). Bumps `golang.org/x/sync` (0.20 → 0.21), `golang.org/x/sys` (0.45 → 0.46), `golang.org/x/term` (0.43 → 0.44), and `modernc.org/sqlite` (1.51 → 1.52).

## [1.9.51] - 2026-06-09

### Added

- **Global `default_path` config key for `agent-deck add`** ([#1303](https://github.com/asheshgoplani/agent-deck/pull/1303)). A new top-level `default_path` key in `~/.config/agent-deck/config.toml` (or `~/.agent-deck/config.toml`) provides a persistent fallback directory for `agent-deck add` when no explicit path or group `default_path` is specified. Tilde, `$VAR`, and `${VAR}` expansion are applied; if the resolved path does not exist the tool falls through to `cwd`.
- **`show_pane_titles` display toggle** ([#1343](https://github.com/asheshgoplani/agent-deck/pull/1343)). A new `[display] show_pane_titles = true` config key (and matching Settings panel toggle) shows the dim tmux pane-title (task description) suffix on every session row instead of only the selected one.
- **Session ID in preview copy** ([#1339](https://github.com/asheshgoplani/agent-deck/pull/1339)). The `C` / `Shift+C` preview copy now includes a `Session: <id>` line matching the ID shown in the preview pane, so users can yank the session ID along with the other session info.
- **Jujutsu quick-fork with-state materialization** ([#1311](https://github.com/asheshgoplani/agent-deck/pull/1311)). `f` (quick fork) and `Shift+F` on a jj repo now materialise the parent's uncommitted and gitignored working state into the new jj workspace — matching the existing git with-state path. Lifts the interim `gateForkStateForBackend` gate for jj; the ForkDialog no longer pre-checks with-state and fails on submit for jj repos.

### Fixed

- **OpenClaw bridge protocol version bump 3 → 4** ([#1342](https://github.com/asheshgoplani/agent-deck/pull/1342)). Aligns the client's `ProtocolVersion` constant with the gateway's current version 4.
- **Serialize mcppool stdin writes to prevent JSON-RPC framing corruption** ([#1329](https://github.com/asheshgoplani/agent-deck/pull/1329)). Concurrent `handleClient` goroutines could interleave their writes to the MCP process stdin, corrupting JSON-RPC framing. A `stdinMu sync.Mutex` now serialises each complete `payload + newline` write atomically.
- **Close tmux control pipes on signal exit to prevent orphaned clients** ([#1332](https://github.com/asheshgoplani/agent-deck/pull/1332)). `SIGHUP` (terminal window close) is now caught alongside `SIGINT`/`SIGTERM`, and `PipeManager.Close()` is called before the DB resignation so control-mode clients detach cleanly instead of reparenting and piling up against the tmux server.

## [1.9.50] - 2026-06-08

### Fixed

- **Data-loss: preserve dotfiles-managed symlinks on config writes**. A new `internal/atomicfile` helper performs symlink-preserving atomic writes: when a config path is a symlink it resolves the real target and writes there (handling dangling chains and symlink loops), so a dotfiles-managed config file stays a symlink instead of being clobbered by a regular file. Applied to the Claude config files ([#1314](https://github.com/asheshgoplani/agent-deck/pull/1314)), Gemini config files ([#1316](https://github.com/asheshgoplani/agent-deck/pull/1316)), Hermes config file ([#1318](https://github.com/asheshgoplani/agent-deck/pull/1318)), Cursor `mcp.json` ([#1320](https://github.com/asheshgoplani/agent-deck/pull/1320)), and `config.toml` ([#1322](https://github.com/asheshgoplani/agent-deck/pull/1322)). Strengthened remove-hooks symlink regression assertion ([#1323](https://github.com/asheshgoplani/agent-deck/pull/1323)).
- **tmux quick-switch now works on the XDG layout** ([#1328](https://github.com/asheshgoplani/agent-deck/pull/1328), [#1327](https://github.com/asheshgoplani/agent-deck/pull/1327)). The ack-signal directory is now created before use so `ctrl+b <n>` quick-switch works under the XDG path layout, and the bind script is shell-escaped to harden against injection.
- **Quick-create shell sessions no longer send a literal "shell" command** ([#1307](https://github.com/asheshgoplani/agent-deck/pull/1307)). The TUI quick-create path stopped injecting the literal `shell` string into shell sessions.
- **gg-detection timer reset when group dialog closes** ([#1312](https://github.com/asheshgoplani/agent-deck/pull/1312)).
- **PTY exhaustion from test cleanup: TestMain defer leak plugged** ([#1310](https://github.com/asheshgoplani/agent-deck/pull/1310)). All 11 package `TestMain` functions that ended with `os.Exit(code)` while holding `defer cleanup()` registrations now route through a `runTestMain` helper so the defers actually run. This prevented tmux bootstrap servers and isolated TMUX_TMPDIR sockets from being killed on test binary exit, silently accumulating pty handles until the OS pty pool (`kern.tty.ptmx_max=511`) was exhausted. Adds an AST-level audit test and a behavioral sentinel test (drives the real `TestMain` exit path in a child process) to prevent regression.

### Added

- **Comprehensive quick fork + cross-tool fork parity (Claude / OpenCode / Pi / Codex / jj)** ([#1299](https://github.com/asheshgoplani/agent-deck/pull/1299)). The TUI quick fork (`f`) now creates a new git worktree + branch, carries the parent's uncommitted working-tree state (including gitignored files), matches the parent's Docker isolation, and inherits the parent's Claude launch options — instead of a conversation-only fork. A new `[fork]` config section (`worktree`, `with_state`, `with_ignored`, `docker = "auto"|"on"|"off"`, `branch_prefix`, `inherit_from_parent`) makes these defaults configurable; unset keys default to the comprehensive behavior. Forking now works consistently across Claude, OpenCode, Pi, and Codex (and Codex-compatible custom tools) from the TUI, CLI (`agent-deck session fork <id>`), and Web UI, routed through one shared tool-specific dispatcher; adds Codex session forking (`codex fork <session-id>`), OpenCode CLI fork + worktree support, and Web fork affordances driven by backend forkability. `Shift+F` honors `[fork].branch_prefix`; session-id mutators validate IDs and generated fork shell commands are shell-quoted; settings preserve `[fork]` on save. **Behavior change:** the `Shift+F` fork dialog now opens pre-seeded from `[fork]` defaults (comprehensive, "tweak down") rather than honoring `[worktree].default_enabled` / `[docker].default_enabled`.
- **Reproducible Flox dev environment** ([#1302](https://github.com/asheshgoplani/agent-deck/pull/1302)). Adds `.flox/env/manifest.toml` and `manifest.lock` pinning the full dev/test toolchain (Go, golangci-lint, tmux, jq, gh, Node.js 20, goreleaser, and the three agent CLIs) across macOS and Linux on both arm64 and x86_64. Activate with `flox activate` in any checkout.

### Changed

- **Pin GitHub Actions to commit SHAs in the release workflow** ([#1326](https://github.com/asheshgoplani/agent-deck/pull/1326)). Supply-chain hardening: third-party actions in `release.yml` are pinned to immutable commit SHAs.
- **Reconcile XDG test isolation after rebase** ([#1304](https://github.com/asheshgoplani/agent-deck/pull/1304)).

## [1.9.49] - 2026-06-07

### Added

- **XDG base directory support, hardened** ([#1294](https://github.com/asheshgoplani/agent-deck/pull/1294), supersedes [#1281](https://github.com/asheshgoplani/agent-deck/pull/1281)). Agent Deck now honours the XDG base directory specification: configuration under `$XDG_CONFIG_HOME`, data under `$XDG_DATA_HOME`, and cache under `$XDG_CACHE_HOME`, with backward-compatible fallback to the legacy `~/.agent-deck` location. Includes a safe migration command, atomic copy, and uninstall backups.
- **Smoother new-session keyboard navigation** ([#1295](https://github.com/asheshgoplani/agent-deck/pull/1295)). The new-session dialog gains smoother keyboard navigation, with an opt-in `[ui].new_session_enter_advances` config flag that lets Enter advance between fields.
- **Lighter curated TUI footer** ([#1300](https://github.com/asheshgoplani/agent-deck/pull/1300), supersedes [#1289](https://github.com/asheshgoplani/agent-deck/pull/1289), credit [@JMBattista](https://github.com/JMBattista)). An opt-in `[ui] footer` setting renders a lighter, curated TUI footer.

## [1.9.48] - 2026-06-07

### Fixed

- **Sessions disappearing from the TUI: `revive` is now concurrency-safe** ([#1296](https://github.com/asheshgoplani/agent-deck/pull/1296)). The session `revive` path could clobber sessions added concurrently; it now reconciles safely so concurrently-added sessions are preserved.
- **Data-loss safeguards S1–S4**. Hardening the storage layer after the recurring "tests wiped the live profile" class of incidents:
  - **S1 — refuse empty-payload `SaveInstances` sweep on a populated table** ([#1283](https://github.com/asheshgoplani/agent-deck/pull/1283)). `SaveInstances` no longer issues a destructive `DELETE FROM instances` when handed an empty slice against a populated table.
  - **S2 + S3 — backup-before-destructive-write and refuse config section-drop** ([#1286](https://github.com/asheshgoplani/agent-deck/pull/1286)). State DB and `config.toml` are snapshotted before destructive rewrites, and `SaveUserConfig` refuses to silently drop whole top-level config sections.
  - **S4 — warn/refuse on silent legacy `~/.agent-deck` fallback** ([#1285](https://github.com/asheshgoplani/agent-deck/pull/1285)). Path resolution no longer silently falls back to the real legacy `~/.agent-deck` location.
- **Reconcile session title/badge on attach** ([#1282](https://github.com/asheshgoplani/agent-deck/pull/1282)). Session title and badge are reconciled when attaching.
- **Bridge HTTP proxy support for Telegram** ([#1280](https://github.com/asheshgoplani/agent-deck/pull/1280)). The bridge supports an HTTP proxy for the Telegram bot via environment variables.
- **Fork-state cleanup uses `RemoveWorktree`** ([#1279](https://github.com/asheshgoplani/agent-deck/pull/1279)). Fork-state cleanup now goes through `RemoveWorktree`.
- **Materialize fork state from repo root** ([#1277](https://github.com/asheshgoplani/agent-deck/pull/1277)). Fork state is materialized relative to the repository root.

### Added

- **Pi session forking** ([#1287](https://github.com/asheshgoplani/agent-deck/pull/1287)). `agent-deck session fork` and the TUI `f`/`F` fork shortcuts now support built-in Pi sessions by launching `pi --fork <source-jsonl> --session-dir <child-dir>` from Agent Deck's per-instance Pi session directories.
- **Fork-with-state controls in the ForkDialog** ([#1291](https://github.com/asheshgoplani/agent-deck/pull/1291), [#1292](https://github.com/asheshgoplani/agent-deck/pull/1292), [#1293](https://github.com/asheshgoplani/agent-deck/pull/1293)). The ForkDialog gains fork-with-state controls, with PR-review follow-ups and behavioral coverage for the fork rollback paths.
- **Mandatory HOME+XDG test isolation + guard test (S5)** ([#1284](https://github.com/asheshgoplani/agent-deck/pull/1284)). All path-touching `TestMain` functions now sandbox HOME and all `XDG_*` vars, with a guard test that fails if any path resolves under the real home directory.
- **`show_only_installed_tools` config flag** ([#1276](https://github.com/asheshgoplani/agent-deck/pull/1276)). New session config flag to show only installed tools.
- **Optional last-update timestamp badge on session rows** ([#1273](https://github.com/asheshgoplani/agent-deck/pull/1273)). Session rows can optionally display a last-update timestamp badge.

### Changed

- New installs now use the XDG Base Directory layout: config under `$XDG_CONFIG_HOME/agent-deck` (default `~/.config/agent-deck`), durable state under `$XDG_DATA_HOME/agent-deck` (default `~/.local/share/agent-deck`), and cache/debug files under `$XDG_CACHE_HOME/agent-deck` (default `~/.cache/agent-deck`). Existing `~/.agent-deck` installs continue to work through category-specific legacy fallback.
- Added `agent-deck migrate-paths [--dry-run] [--force]` to copy known legacy `~/.agent-deck` files into the split XDG layout without deleting or renaming the legacy directory.
- Runtime and watcher durable state paths now use `$XDG_DATA_HOME/agent-deck` for new installs, with category-specific legacy fallback for existing `~/.agent-deck` state. Hooks, events, inboxes, runtime ledgers, logs, locks, conductor state, watcher state, triage output, and worker scratch no longer fall back to legacy just because an unrelated legacy marker exists.

## [1.9.47] - 2026-06-03

### Fixed

- **The recurring "Please run /login" / 401 outage** ([#1266](https://github.com/asheshgoplani/agent-deck/pull/1266)). The keep-warm OAuth refresh daemon was sending its refresh request as `application/x-www-form-urlencoded`, which Anthropic rejects with a 400 — so the warm-keeping silently failed and tokens still expired. The refresh is now sent as a JSON body with a `client_id` fallback, plus a contract test to lock the request shape. Combined with the v1.9.46 clean-symlink reassert and keep-warm daemon, **one login per profile now persists** across multi-session use — no API key required.
- **Skills-pane web regression: attached skills list never loaded on deep-link** ([#1270](https://github.com/asheshgoplani/agent-deck/pull/1270)). The web skills pane failed to render / lost row-click selection when opened directly; rendering and selection are restored.
- **`session send` silently failing in Claude Code vim normal mode** ([#1264](https://github.com/asheshgoplani/agent-deck/issues/1264) / [#1271](https://github.com/asheshgoplani/agent-deck/pull/1271)). When Claude Code's prompt was in vim NORMAL mode (the default state after a turn finishes with `"editorMode": "vim"`), the trailing Enter was interpreted as a navigation keystroke instead of submit, so messages were typed but never sent — and the send-verify retry loop's bare Enter nudges all no-op'd for the same reason. A new opt-in `[claude].vim_mode` knob gates an Escape + `i` insert-mode guarantee at the keysender layer, so every `SendEnter` / `SendKeysAndEnter` against a vim-mode target submits reliably. Off by default; non-vim Claude sessions and other tools are unaffected.
- **`fork --with-state` correctness on the vcs backend** ([#1029](https://github.com/asheshgoplani/agent-deck/issues/1029) / [#1051](https://github.com/asheshgoplani/agent-deck/issues/1051) / [#1263](https://github.com/asheshgoplani/agent-deck/pull/1263)). The #1029 fork-with-state correctness batch is reconciled onto the vcs backend abstraction so forking with state behaves correctly on the vcs backend.
- **Remote deploy `ETXTBSY` on self-replacing binary** ([#1171](https://github.com/asheshgoplani/agent-deck/issues/1171) / [#1265](https://github.com/asheshgoplani/agent-deck/pull/1265)). Remote deploy now writes to a temp file and uses an atomic rename, avoiding the `ETXTBSY` error when replacing a running binary.
- **Conductor stale `CLAUDE_SESSION_ID` recovery** ([#1237](https://github.com/asheshgoplani/agent-deck/pull/1237)). The conductor recovers from a stale `CLAUDE_SESSION_ID` via a disk scan, stopping raw JSON from leaking into chat.
- **PEP 668 detection in Python dependency install** ([#1169](https://github.com/asheshgoplani/agent-deck/pull/1169)). `installPythonDeps` detects an externally-managed environment (PEP 668) and surfaces an actionable error instead of failing opaquely.
- **SHA-256 verification on local self-update binary** ([#1219](https://github.com/asheshgoplani/agent-deck/pull/1219)). The self-update flow verifies the SHA-256 checksum of the downloaded binary before applying it.
- **Full Slack message body delivered to conductor** ([#1223](https://github.com/asheshgoplani/agent-deck/pull/1223)). The watcher now delivers the full Slack message body to the conductor instead of a truncated subject.
- **`launch-subagent` inherits parent session group** ([#1213](https://github.com/asheshgoplani/agent-deck/pull/1213)). Sub-agents launched via `launch-subagent` inherit the parent session's group by default.
- **tmux transient-stall false-death** ([#1216](https://github.com/asheshgoplani/agent-deck/pull/1216)). Live sessions are no longer marked dead on transient tmux stalls.
- **Dropdowns obscuring content in short terminals** ([#1244](https://github.com/asheshgoplani/agent-deck/pull/1244)). Dropdowns no longer overflow and obscure content in short terminal windows.
- **Resume built-in Pi sessions** ([#1197](https://github.com/asheshgoplani/agent-deck/pull/1197)). Built-in Pi sessions resume correctly in Agent Deck.
- **Hook-handler / test-isolation fixes** ([#1196](https://github.com/asheshgoplani/agent-deck/pull/1196) / [#1050](https://github.com/asheshgoplani/agent-deck/pull/1050) / [#1220](https://github.com/asheshgoplani/agent-deck/pull/1220)). User-config cache is cleared in plugin-catalog test helpers, isolated `TMUX_TMPDIR` uses a `/tmp` base on darwin, and skills e2e specs no longer fail on a collapsed sidebar in headless viewports.

### Added

- **First-class session support for Hermes Agent CLI** ([#1257](https://github.com/asheshgoplani/agent-deck/pull/1257)). Hermes Agent CLI is supported as a first-class session tool.
- **Cursor Agent CLI MCP management** ([#1135](https://github.com/asheshgoplani/agent-deck/pull/1135)). Agent Deck can manage the Cursor Agent CLI `mcp.json` (both project and global scope).
- **Web Edit session dialog** ([#1132](https://github.com/asheshgoplani/agent-deck/pull/1132)). The web UI gains `PATCH /sessions/{id}` and an Edit dialog, closing the "Edit session settings" gap in the parity matrix.
- **Tool registry migration** ([#1258](https://github.com/asheshgoplani/agent-deck/issues/1258) / [#1261](https://github.com/asheshgoplani/agent-deck/pull/1261)). A tool registry migration prototype lays groundwork for unified tool definitions.
- **Global `sync_title` toggle** ([#1255](https://github.com/asheshgoplani/agent-deck/pull/1255)). A global `sync_title` config disables session-name sync when not wanted.

### Changed

- **Bumped Go 1.25.10 → 1.25.11** ([#1262](https://github.com/asheshgoplani/agent-deck/issues/1262) / [#1267](https://github.com/asheshgoplani/agent-deck/pull/1267)). Go is bumped to 1.25.11 to clear reachable stdlib vulnerabilities GO-2026-5039 and GO-2026-5037. Also pulls in the go-minor-patch dependency group (3 updates) and bumps `actions/attest-build-provenance` from 2 to 4 ([#1268](https://github.com/asheshgoplani/agent-deck/pull/1268) / [#1269](https://github.com/asheshgoplani/agent-deck/pull/1269)).
- **`launch_shell` env inheritance** ([#1218](https://github.com/asheshgoplani/agent-deck/issues/1218) / [#1231](https://github.com/asheshgoplani/agent-deck/pull/1231)). A new opt-in `[shell].launch_shell` option starts shell sessions through the user's login shell so they inherit the shell environment variables.
- **Durable per-parent outbox-drain perf gate** ([#1235](https://github.com/asheshgoplani/agent-deck/pull/1235)). The durable per-parent outbox drain gains a performance gate (WARM walltime + Tier-2 fsync count) to guard against regression.

## [1.9.46] - 2026-06-02

### Added

- **`include_cwd_prefix` display toggle** ([#1221](https://github.com/asheshgoplani/agent-deck/issues/1221) / [#1229](https://github.com/asheshgoplani/agent-deck/pull/1229)). A configurable toggle controls whether the working-directory prefix is shown in session display, letting users opt out of the cwd prefix where it adds noise.
- **Claude Opus 4.8 in the model catalog** ([#1241](https://github.com/asheshgoplani/agent-deck/issues/1241) / [#1242](https://github.com/asheshgoplani/agent-deck/pull/1242)). `claude-opus-4-8` is added to `MODEL_ID_CATALOG` so the latest Opus model is selectable and resolves correctly throughout the UI.
- **SLSA build-provenance attestation with fail-closed verification** ([#1159](https://github.com/asheshgoplani/agent-deck/issues/1159) / [#1250](https://github.com/asheshgoplani/agent-deck/pull/1250)). Release artifacts now carry SLSA build provenance, and artifact verification is fail-closed — an unattested or tampered artifact is rejected rather than silently accepted.
- **Tier-1 WARM performance suite** ([#1234](https://github.com/asheshgoplani/agent-deck/issues/1234) / [#1251](https://github.com/asheshgoplani/agent-deck/pull/1251)). A warm-path performance test suite with corrected warm measurement, guarding the hot code paths against regression.

### Changed

- **Single-instance per profile is now the default** ([#1246](https://github.com/asheshgoplani/agent-deck/issues/1246) / [#1247](https://github.com/asheshgoplani/agent-deck/pull/1247)). `allow_multiple` now defaults to `false`, so a profile runs a single instance by default. This stops concurrent instances from tearing each other down.
- **Bumped all deprecated GitHub Actions** ([#991](https://github.com/asheshgoplani/agent-deck/issues/991) / [#1249](https://github.com/asheshgoplani/agent-deck/pull/1249)). Every deprecated Action across the CI workflows (including perf-smoke and lighthouse-ci) is upgraded to a supported version, keeping the pipelines from breaking on runner deprecations.
- **Stabilized the Playwright e2e suite** ([#1236](https://github.com/asheshgoplani/agent-deck/pull/1236) / [#1248](https://github.com/asheshgoplani/agent-deck/pull/1248)). Broken Playwright specs on main are repaired and desktop-coupled specs gain phone-viewport applicability guards, so the e2e suite runs green across viewports.

### Fixed

- **Durable, subscription-safe credentials (clean-symlink + keep-warm daemon)** ([#1222](https://github.com/asheshgoplani/agent-deck/issues/1222) / [#1253](https://github.com/asheshgoplani/agent-deck/pull/1253)). Credentials are managed via a clean symlink (dropping the fragile mtime-promote step) and a keep-warm refresh daemon, making multi-session use subscription-safe without an API key and eliminating the credential loss that drove the work-profile re-login loop.
- **Tool-aware post-send verification** ([#1238](https://github.com/asheshgoplani/agent-deck/issues/1238) / [#1205](https://github.com/asheshgoplani/agent-deck/issues/1205) / [#876](https://github.com/asheshgoplani/agent-deck/issues/876) / [#1245](https://github.com/asheshgoplani/agent-deck/pull/1245)). Post-send verification is now tool-aware, so sends to non-Claude tools are no longer reported as false-negative drops.
- **Hook-handler graceful degradation on missing `PROJECT_DIR`** ([#1233](https://github.com/asheshgoplani/agent-deck/issues/1233) / [#1243](https://github.com/asheshgoplani/agent-deck/pull/1243)). A missing `PROJECT_DIR` now degrades gracefully instead of emitting a FATAL on every call.
- **iTerm2 ghost-lines** ([#1240](https://github.com/asheshgoplani/agent-deck/issues/1240) / [#1252](https://github.com/asheshgoplani/agent-deck/pull/1252)). Ghost-lines under iTerm2 are prevented without regressing panel width-measurement.

## [1.9.45] - 2026-05-30

### Added

- **Near-instant idle-conductor completion delivery (wake-nudge wired)** ([#1225](https://github.com/asheshgoplani/agent-deck/issues/1225) / [#1226](https://github.com/asheshgoplani/agent-deck/pull/1226)). The durable outbox shipped in v1.9.44 is correct (no loss, exactly-once) but an **idle** conductor only drained on its next heartbeat — up to ~14 min of latency. The `WakeNudger` (built but previously unwired) is now triggered from the single producer commit chokepoint (`commitEventToInbox`), which both producers funnel through: the interactive `running→waiting` path and the one-shot `run-task` kernel-exit path. The moment a completion durably lands in a parent's inbox, an **idle** conductor is woken to drain it — collapsing the idle worst case from ~14 min to **sub-second**. The nudge is event-driven (fired on commit, not polled), conductor-scoped, idle-gated (never sends into a busy pane — a send-keys there only queues, the exact failure the pull model avoids), debounced per-parent (~500ms, coalesces a burst of simultaneous completions into one wake without delaying the first), and **best-effort/fire-and-forget**: a dropped or failed nudge is harmless because the same durable record is still drained on the parent's next Stop/heartbeat (wake ≠ deliver). A busy parent is intentionally left to drain at its next turn boundary — the physical floor for a busy Claude pane — so the nudge adds no noise there. Zero billed inference.

## [1.9.44] - 2026-05-29

### Added

- **Durable per-parent outbox for inter-agent completions** ([#1225](https://github.com/asheshgoplani/agent-deck/issues/1225) / [#1226](https://github.com/asheshgoplani/agent-deck/pull/1226)). Child completions are committed to a durable, per-parent outbox (`~/.agent-deck/inboxes/<parent>.jsonl`) and drained by the parent on its own schedule, replacing the push-into-tmux model that silently lost completions to an always-busy conductor. At-least-once delivery with exactly-once effects (last-wins per child, consumed-turn dedup ledger); survives parent busy-ness, restart, and compaction.

### Changed

- **Activated the durable-outbox comms engine** ([#1225](https://github.com/asheshgoplani/agent-deck/issues/1225) / [#1226](https://github.com/asheshgoplani/agent-deck/pull/1226)). The conductor Stop hook is now **synchronous** so Claude Code reads the `{decision:"block"}` the hook emits and injects busy-parent completions at the next turn boundary, and `agent-deck inbox drain self` is the first step of every conductor heartbeat (the idle-conductor fallback). The Stop-sync flip is **conductor-scoped at runtime**, not globally: a session with an empty inbox (every leaf/non-conductor session) fast-returns with no block and zero ledger writes, so the flip is inert for them. The loop guard is crash-safe and fails safe on an absent `stop_hook_active` flag. Roll out canary-first to one conductor. Zero billed inference — the hook is a Go handler, no `claude -p`.

### Fixed

- **Work-profile 401 `/login` loop on session spawn/restart** ([#1222](https://github.com/asheshgoplani/agent-deck/issues/1222) / [#1224](https://github.com/asheshgoplani/agent-deck/pull/1224)). The scratch `.credentials.json` symlink is re-asserted on spawn and on start/restart, stopping the work-profile credential loss that forced a re-login loop.

## [1.9.43] - 2026-05-28

### Added

- **Opt-in kernel-exact task-worker completion** ([#1215](https://github.com/asheshgoplani/agent-deck/issues/1215)). A one-shot task worker's exit is caught exactly-once and wakes the launching session reliably, replacing poll-inference for that path. Interactive sessions are unchanged.

### Fixed

- **notify-daemon can no longer run stale code** ([#1215](https://github.com/asheshgoplani/agent-deck/issues/1215)). A `RuntimeMaxSec` recycle plus a version self-check stop the daemon from silently running old code — the cause of notification fixes not taking effect.

## [1.9.42] - 2026-05-28

### Fixed

- **Attached-skills API now emits camelCase JSON** so the web UI can read attached-skill fields ([#1211](https://github.com/asheshgoplani/agent-deck/issues/1211)). `ProjectSkillAttachment` previously lacked `json:` tags, so the API emitted PascalCase while the frontend reads camelCase, and attached skills wouldn't display.

### Internal

- Web parity guards re-baselined and the skills-service wired into the test fixture.

## [1.9.41] - 2026-05-27

### Security

- **Web: unauthenticated non-loopback bind is now refused** ([#1209](https://github.com/asheshgoplani/agent-deck/issues/1209)). Binding a non-loopback address now requires a token (closes the unauthenticated-RCE gap); use `--insecure-bind` to override explicitly. The terminal bridge is token-gated and query-string tokens are rejected.
- **Remote: `remote update` verifies the release asset's SHA-256 before deploying** ([#1207](https://github.com/asheshgoplani/agent-deck/issues/1207)). Adds a safe SSH host-key stance with no insecure host-key bypass.
- **install.sh verifies the downloaded binary's SHA-256 before install** ([#1210](https://github.com/asheshgoplani/agent-deck/issues/1210)). Adds a skill-migration `RemoveAll` path-containment guard, passes the webhook secret via env instead of a CLI flag, and shell-quotes spawn args (no injection via session/dir names).

## [1.9.40] - 2026-05-27

### Added

- **Opt-in `[shell] exit_to_shell` — exit your agent, drop to a shell, then resume the same session** ([#1161](https://github.com/asheshgoplani/agent-deck/issues/1161), thanks @Djeeteg007). When enabled, exiting your agent (e.g. `/exit`) drops you to an interactive shell at the same cwd so you can run `aws-vault`/`direnv`/etc., then resume the same session with full context preserved (default off).

## [1.9.39] - 2026-05-27

### Fixed

- **Typing into a session now echoes in ~60ms instead of lagging up to ~2s** ([#1131](https://github.com/asheshgoplani/agent-deck/issues/1131), thanks @ddorman-dn). The insert-mode preview pane refreshes immediately after each keystroke instead of only on the 2s background tick.

## [1.9.38] - 2026-05-27

### Fixed (CRITICAL / data loss)

- **Dismissing a session created via `worktree_reuse` no longer deletes the user's original repository** ([#1200](https://github.com/asheshgoplani/agent-deck/issues/1200), thanks @mic-web). The dismiss path could run `os.RemoveAll` on the user's original repo; worktree removal is now guarded to only delete agent-deck-created worktrees under the managed dir.

## [1.9.37] - 2026-05-27

### Fixed

- **`worktree.default_enabled` now falls back to a normal session on non-git directories instead of failing** ([#1185](https://github.com/asheshgoplani/agent-deck/issues/1185), thanks @marekaf). When the default-worktree setting was on and you created a session in a directory that isn't a git repo, creation errored; it now degrades gracefully to a plain session.
- **New-session dialog "Type custom path/model" inputs now accept typed input** ([#1190](https://github.com/asheshgoplani/agent-deck/issues/1190), thanks @marekaf). Selecting the custom path or model option kept focus on the list instead of the text field, so keystrokes were swallowed (root cause [#1023](https://github.com/asheshgoplani/agent-deck/issues/1023)).

### Added

- **Capability-level E2E test suite** — lifecycle (launch/stop/fork) and echo-agent round-trip coverage with a snapshot dashboard ([#1191](https://github.com/asheshgoplani/agent-deck/issues/1191), [#1193](https://github.com/asheshgoplani/agent-deck/issues/1193), [#1194](https://github.com/asheshgoplani/agent-deck/issues/1194)).

### Changed

- Go dependency bumps (go-minor-patch group, [#1180](https://github.com/asheshgoplani/agent-deck/issues/1180)).
- Release workflow gained a `workflow_dispatch` escape hatch for publishing a tag manually.

## [1.9.36] - 2026-05-26

Two inter-agent comms backbone fixes that make conductor↔worker signalling trustworthy. As always the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Fixed

- **Conductors now get a trustworthy worker-"finished" signal** ([#1186](https://github.com/asheshgoplani/agent-deck/issues/1186)). The worker prints a completion sentinel (`===AGENTDECK_DONE=== status=… summary=…`) and agent-deck emits a real `[DONE] Child finished` event on the Stop hook edge instead of the ambiguous "waiting" status, so conductors no longer have to poll artifacts to know a task finished.
- **EVENT notifications no longer re-fire 10-40× for an idle session** ([#1187](https://github.com/asheshgoplani/agent-deck/issues/1187)). The dedup key is now derived from append-only transcript content instead of the clock (which was re-stamped on every pane redraw), so an idle-but-animating Claude pane emits its `[EVENT]` once.

## [1.9.35] - 2026-05-26

Two community contributions: a configurable default model for new Claude sessions ([#1172](https://github.com/asheshgoplani/agent-deck/issues/1172), credit [@marekaf](https://github.com/marekaf)) and a tmux pane that now fills the full terminal width when a Claude session opens ([#1167](https://github.com/asheshgoplani/agent-deck/issues/1167), credit [@OrNatanAxon](https://github.com/OrNatanAxon)). As always the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Added

- **Configurable `default_model` for new Claude sessions** ([#1172](https://github.com/asheshgoplani/agent-deck/issues/1172), credit [@marekaf](https://github.com/marekaf)). The `[claude]` config block now accepts a `default_model` key so new Claude sessions preselect your chosen model instead of always defaulting to Sonnet.

### Fixed

- **Claude session pane now fills the full terminal width on open** ([#1167](https://github.com/asheshgoplani/agent-deck/issues/1167), credit [@OrNatanAxon](https://github.com/OrNatanAxon)). The attach PTY is now pre-sized to the terminal before attach, so the pane no longer opens at a narrow default width.
- **Hardened the #1167 attach-width tests against CI load races** ([#1178](https://github.com/asheshgoplani/agent-deck/issues/1178)). The tests now poll until the expected width is reached instead of relying on a fixed sleep, so they no longer flake under release-runner load.

## [1.9.32] - 2026-05-25

Three community-reported bug fixes: a remote-update false-success loop ([#1171](https://github.com/asheshgoplani/agent-deck/issues/1171), credit [@javierciccarelli](https://github.com/javierciccarelli)), the new-session model picker hiding typed input and swallowing Esc ([#1162](https://github.com/asheshgoplani/agent-deck/issues/1162), credit [@wbonnefond](https://github.com/wbonnefond)), and federated remote sessions flickering out on transient SSH errors ([#1170](https://github.com/asheshgoplani/agent-deck/issues/1170), credit [@devtechwebsource](https://github.com/devtechwebsource)). As always the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Fixed

- **`remote update` no longer reports a false success while leaving the remote on the old version** ([#1171](https://github.com/asheshgoplani/agent-deck/issues/1171), credit [@javierciccarelli](https://github.com/javierciccarelli)). Root cause: `DeployBinary` SCP'd the new binary to the bare relative path `agent-deck` (→ `~/agent-deck` in the SSH user's home), while `CheckBinary` ran `agent-deck version` through the remote `$PATH` (→ `~/.local/bin/agent-deck` from `install.sh`). Deploy and check targeted *different files*, so the command printed `✓ Installed vX` while the remote kept running the old binary; a second `remote update` again reported "outdated", looping forever. Two-part fix: (1) `ResolveRemotePath` now deploys to the binary the remote actually executes — `command -v agent-deck`, falling back to the `install.sh` default `$HOME/.local/bin/agent-deck` — and creates the parent directory unconditionally; (2) `InstallBinary` verifies the remote's `$PATH` binary reports the new version *before* claiming success, surfacing an actionable error (e.g. "deployed to X but remote runs vY from $PATH") instead of a false ✓. Pinned by `internal/session/issue1171_remote_update_path_test.go`. **Upgrade note:** hosts left with a stray `~/agent-deck` from earlier broken runs can delete it (`rm ~/agent-deck`); it is harmless and never executed.
- **New-session model picker now echoes typed input and scopes Esc to the picker** ([#1162](https://github.com/asheshgoplani/agent-deck/issues/1162), credit [@wbonnefond](https://github.com/wbonnefond)). Two UX bugs: (1) the suggestions dropdown overlay was positioned by counting raw content newlines, but the command-button row above the model field wraps to extra visual lines at narrow widths, so the undercount dropped the dropdown on top of the model input and hid whatever the user typed — now positioned from the visual (width-wrapped) line count via `lipgloss.Height`; (2) `Esc` killed the entire new-session flow because `home.go` called `newDialog.Hide()` before the dialog could treat it as close-self for the picker — now the parent forwards `Esc` to the dialog when `IsModelPickerOpen()` is true, dismissing only the picker (form stays alive, typed value preserved) while a second `Esc`, or `Esc` on any other field, cancels the flow as before. Pinned by `internal/ui/issue1162_model_picker_test.go`.
- **Federated remote sessions no longer flicker out on a transient SSH error** ([#1170](https://github.com/asheshgoplani/agent-deck/issues/1170), credit [@devtechwebsource](https://github.com/devtechwebsource)). The 30s poll shared a single 15s context across all remotes fetched sequentially (one slow/offline remote starved the others) and the handler did a wholesale `h.remoteSessions = msg.sessions`, wiping last-good data for any remote missing from a partial fetch. Fix: each remote is now fetched in parallel with its own 15s timeout, and the new pure `mergeRemoteSessions` keeps last-good sessions for errored remotes while successful fetches replace wholesale (new sessions appear, removed sessions drop, deconfigured remotes drop). Poll cadence is configurable via `[ui] remote_session_refresh_secs` (default 15s, clamped 5–300). Pinned by `internal/session/issue1170_remote_session_refresh_test.go` and `internal/ui/issue1170_remote_refresh_test.go`.

## [1.9.31] - 2026-05-23

A targeted release led by the **structural telegram-leak fix** ([#1164](https://github.com/asheshgoplani/agent-deck/pull/1164), closes [#1163](https://github.com/asheshgoplani/agent-deck/issues/1163)) — the flagship change of this cycle — plus four community contributions from [@spawnia](https://github.com/spawnia) (multi-repo trust + imports, hidden-terminal fix, CSRF protection) and a security bump of `golang.org/x/net`. v1.9.31 is the **twenty-sixth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Fixed

- **Telegram can no longer leak into conductor-spawned children (three structural defenses)** ([#1164](https://github.com/asheshgoplani/agent-deck/pull/1164), closes [#1163](https://github.com/asheshgoplani/agent-deck/issues/1163)). Root cause (forensic investigation): conductor children inherited the conductor's `CLAUDE_CONFIG_DIR` — a worker-scratch profile whose `settings.json` has `telegram@claude-plugins-official: true` — because the scratch-pin gate `hostHasTelegramConductor()` read only the legacy single-bot `[conductor.telegram].token`, which is empty (`""`) under the modern 7-bot `env_file` topology. The gate stayed disarmed, no per-child `telegram=false` scratch was created, the child loaded the telegram plugin with no `TELEGRAM_STATE_DIR`, fell back to the default bot dir, and spawned a duplicate `bun telegram` poller (409 Conflict storm, dropped messages). Three by-construction fixes:
  - **Change 1 — repaired the dead gate.** `configDeclaresTelegram()` now detects telegram via the modern topology: any `[conductors.<name>].claude.env_file` whose `.envrc` exports `TELEGRAM_STATE_DIR` arms the gate, in addition to the legacy token. This single repair re-enables the existing #1137 scratch-pin defense for every spawn path. Verified live: all 7 conductor env_files arm the gate while the legacy token is empty.
  - **Change 2 — `childenv` chokepoint + forbidigo lint.** New leaf package `internal/childenv` (and `session.ChildLaunchEnv`) strips inherited `CLAUDE_CONFIG_DIR` (#1163) **and** every `TELEGRAM_*` var (#1152) from a child's env, pinning the child's own config dir. The pooled-MCP spawn paths (`internal/mcppool/{http_server,socket_proxy}.go`) route their base env through it. A `.golangci.yml` forbidigo rule bans raw `os.Environ()` in spawn paths so the leak cannot be reintroduced.
  - **Change 3 — process-group reaping.** `internal/mcppool/http_server.go` now spawns with `Setpgid` and SIGTERM/SIGKILLs the whole process group on stop (matching `socket_proxy.go`), so a launcher's grandchildren (bun wrappers, npx/uvx subprocesses) are reaped as a unit instead of orphaning under PID 1.
  - Pinned by `internal/session/issue1163_telegram_structural_test.go`, `internal/session/issue1163_procgroup_unix_test.go`, `internal/session/issue1163_forbidigo_test.go`, and `internal/childenv/childenv_test.go`.

- **Hidden terminal tab no longer shrinks the tmux window** ([PR #1157](https://github.com/asheshgoplani/agent-deck/pull/1157), credit [@spawnia](https://github.com/spawnia)). A hidden Web terminal tab reported a zero/stale viewport size, causing tmux to resize the underlying window down to the hidden tab's dimensions and corrupting the visible session's layout. Fix prevents the hidden tab from driving the tmux resize.

- **CSRF protection for Web UI mutation endpoints** ([PR #1158](https://github.com/asheshgoplani/agent-deck/pull/1158), credit [@spawnia](https://github.com/spawnia)). Web UI state-changing endpoints lacked CSRF defenses. Adds token-based CSRF protection (`internal/web/csrf.go`, pinned by `internal/web/csrf_test.go`) so mutation requests cannot be forged cross-origin.

### Added

- **Multi-repo Claude trust pre-accept + parent `CLAUDE.md` emission** ([PR #1155](https://github.com/asheshgoplani/agent-deck/pull/1155), closes [#1149](https://github.com/asheshgoplani/agent-deck/issues/1149), credit [@spawnia](https://github.com/spawnia)). Pre-accepts Claude's trust prompt and emits a parent `CLAUDE.md` for multi-repo sessions so additional working directories are trusted without manual confirmation.

- **Multi-repo `@path` imports + permission settings in Claude context** ([PR #1156](https://github.com/asheshgoplani/agent-deck/pull/1156), credit [@spawnia](https://github.com/spawnia)). Enhances the generated Claude context for multi-repo sessions with `@path` imports and permission settings so each repo's instructions and permissions are wired in automatically.

### Security

- **Bumped `golang.org/x/net` to v0.55.0** ([GO-2026-5026](https://pkg.go.dev/vuln/GO-2026-5026)). Pulls in the upstream fix for the advisory.

## [1.9.30] - 2026-05-22

A 5-fix improvement-cycle release on top of v1.9.29, closing four production-observable issues plus one Web UI parity gap. v1.9.30 is the **twenty-fifth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Fixed

- **Explicit `--session-id` preserved in multi-session-per-cwd JSONL routing** ([PR #1148](https://github.com/asheshgoplani/agent-deck/pull/1148), closes [#1147](https://github.com/asheshgoplani/agent-deck/issues/1147), credit [@KrE80r](https://github.com/KrE80r)'s RCA). When two child sessions shared a cwd, the second session's explicit `--session-id` flag was silently overwritten by the first session's id, causing JSONL transcript hijack between unrelated agents. Fix preserves the caller-provided session-id verbatim through the multi-session-per-cwd path so each session writes to its own JSONL.

- **Lefthook pre-push race between css-verify and lint** ([PR #1151](https://github.com/asheshgoplani/agent-deck/pull/1151), closes [#1146](https://github.com/asheshgoplani/agent-deck/issues/1146)). The recurring v1.9.x release pain — pre-push hooks intermittently failing because css-verify and lint shared a working tree and stomped each other's intermediate artifacts. Fix serializes the two pre-push commands so they never run concurrently, removing the race that has bitten multiple recent release attempts.

- **All `TELEGRAM_*` env vars stripped from child sessions** ([PR #1152](https://github.com/asheshgoplani/agent-deck/pull/1152), closes [#1133](https://github.com/asheshgoplani/agent-deck/issues/1133)). Paired with the telegram reliability work in #1137: child sessions were inheriting conductor-scoped `TELEGRAM_*` env vars (including `TELEGRAM_STATE_DIR` and bot token), causing children to inadvertently bind to the parent's telegram channel. Fix scrubs every `TELEGRAM_*` env var from the child env before spawn so channel ownership stays with the conductor that registered it.

- **GitHub releases API calls authenticated to avoid anonymous rate limit** ([PR #1154](https://github.com/asheshgoplani/agent-deck/pull/1154), closes [#1150](https://github.com/asheshgoplani/agent-deck/issues/1150), credit [@DaniFdz](https://github.com/DaniFdz)). The update checker hit GitHub's 60-req/hour anonymous rate limit on shared NAT egress IPs, leaving users on the same network unable to receive update notifications. Fix sends `GITHUB_TOKEN` (when present) as a `Bearer` auth header, raising the cap to 5000 req/hour for token-holders and degrading gracefully to anonymous when no token is set.

### Added

- **Web UI `worktree-finish` endpoint + UI** ([PR #1153](https://github.com/asheshgoplani/agent-deck/pull/1153), closes [#1126](https://github.com/asheshgoplani/agent-deck/issues/1126)). Closes a `PARITY_MATRIX.md` gap: the TUI's worktree-finish action (merge child branch back, clean up worktree) had no Web UI equivalent. New endpoint `POST /api/sessions/{id}/worktree/finish` plus a Sidebar control bring the Web view to parity. Pinned by `internal/web/issue1126_worktree_finish_test.go` (227 LOC) and `tests/web/e2e/worktree-finish.spec.js`.

## [1.9.29] - 2026-05-21

A 3-fix follow-up to v1.9.28 closing out the recursive self-improvement → file-issue → TDD-fix cycle that surfaced three production-observable gaps. v1.9.29 is the **twenty-fourth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Fixed

- **Codex + Gemini session-id rebinds now persisted to SQLite** ([PR #1141](https://github.com/asheshgoplani/agent-deck/pull/1141), fixes [#1139](https://github.com/asheshgoplani/agent-deck/issues/1139), mirror of [#1138](https://github.com/asheshgoplani/agent-deck/issues/1138) in v1.9.28). The Claude `/clear` rebind persistence fix in #1140 left the same gap open for the codex and gemini wrappers: when those tiles rebound to a fresh session-id, the in-memory `Instance` updated but `state.db` kept pinning the pre-rebind UUID in `tool_data.codex_session_id` / `tool_data.gemini_session_id`. Third-party consumers joining on `tool_data` saw stale UUIDs and could not follow the live conversation. Fix mirrors the Claude rebind-persist path for both wrappers, with 636 lines of regression tests (`issue1139_codex_session_persist_test.go` + `issue1139_gemini_session_persist_test.go`) pinning the invariant.

- **Status-transition notifier de-duplicates identical `[EVENT]` notifications** ([PR #1144](https://github.com/asheshgoplani/agent-deck/pull/1144), closes [#1142](https://github.com/asheshgoplani/agent-deck/issues/1142)). Self-improvement telemetry surfaced a 47×-loop pattern: a single child status flap could fan out 47 duplicate `[EVENT]` lines to the conductor within seconds when output-hashes matched. Fix keys de-duplication on `(child, status, output-hash)` so identical events collapse to one delivery, eliminating the loop while keeping legitimate distinct events. Pinned by `internal/session/issue1142_event_dedup_test.go`.

### Added

- **`--idle-timeout <duration>` flag on `launch` + `session`** ([PR #1145](https://github.com/asheshgoplani/agent-deck/pull/1145), closes [#1143](https://github.com/asheshgoplani/agent-deck/issues/1143)). Self-improvement telemetry surfaced a 4×-dormant-worker pattern: child sessions sitting idle for hours after their parent had moved on, holding tmux + claude resources. New `--idle-timeout` flag auto-stops dormant children once they exceed the configured duration (e.g. `--idle-timeout 30m`). Configurable per-session at any time via `agent-deck session set <id> idle_timeout 30m`. Idle watcher lives in `internal/session/idle_timeout_watcher.go` with persistence in `idle_timeout_persist.go`. Pinned by `issue1143_idle_timeout_test.go` (368 LOC) + `issue1143_idle_timeout_cli_test.go`.

## [1.9.28] - 2026-05-21

A single-fix follow-up to v1.9.27 closing the Claude `/clear` rebind persistence gap reported in [#1138](https://github.com/asheshgoplani/agent-deck/issues/1138). v1.9.28 is the **twenty-third release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Fixed

- **Claude session-id rebind now persisted to SQLite after `/clear`** ([PR #1140](https://github.com/asheshgoplani/agent-deck/pull/1140), fixes [#1138](https://github.com/asheshgoplani/agent-deck/issues/1138), credit @tarekrached). When a Claude tile ran `/clear` and rebound to a fresh session-id, the in-memory `Instance` updated but `state.db` kept pinning the pre-`/clear` UUID in `tool_data.claude_session_id` forever. Third-party consumers that join on `tool_data` (e.g. claudopticon) saw stale UUIDs and could not follow the live conversation. Fix persists the rebind through to SQLite at the moment of rebind, with a 398-line regression test (`internal/session/instance_rebind_persist_test.go`) pinning the invariant.

## [1.9.27] - 2026-05-21

A telegram-reliability double-fix release on top of v1.9.26, hardening the recurring telegram MCP drop on conductor restart. v1.9.27 is the **twenty-second release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Fixed

- **Recurring telegram MCP drops on conductor restart** ([PR #1136](https://github.com/asheshgoplani/agent-deck/pull/1136), [PR #1137](https://github.com/asheshgoplani/agent-deck/pull/1137), fixes [#1134](https://github.com/asheshgoplani/agent-deck/issues/1134), [#1138](https://github.com/asheshgoplani/agent-deck/issues/1138)). Two-layer defense: scratch `settings.json` is force-corrected on every spawn (#1137) so a channel-owning conductor session can never start with the telegram plugin disabled, plus a post-spawn health warning if the plugin fails to load. The initial fix in #1136 wrote `settings.json` correctly on session creation but did not enforce the invariant on subsequent spawns; #1137 closes that gap with a 4th gate that re-validates on every spawn.

### Added

- **`agent-deck telegram-doctor` CLI** ([PR #1137](https://github.com/asheshgoplani/agent-deck/pull/1137)). New runtime health-monitoring command that audits the telegram plugin across all conductor sessions — reports per-session plugin status, settings.json correctness, and surfaces drift between expected and live state. Backed by a CI regression workflow (`.github/workflows/telegram-reliability.yml`) that pins the invariants going forward.

## [1.9.26] - 2026-05-21

A same-day web UI feature parity wave on top of v1.9.25, focused on the `PARITY_MATRIX.md` gap list: the Children panel flips from stub to functional, 30 session state fields land on `MenuSession` JSON (unblocking the Edit-dialog stream), and the non-destructive Close + Undo Delete lifecycle ops reach parity with the TUI's Shift+D / Ctrl+Z. v1.9.26 is the **twenty-first release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Added

- **Children panel for conductor sessions** ([PR #1127](https://github.com/asheshgoplani/agent-deck/pull/1127), closes [#1125](https://github.com/asheshgoplani/agent-deck/issues/1125)). The right-rail "Children (conductor)" pane previously rendered the stub `Conductor child topology not exposed via web API.`; this PR closes that gap. New endpoint `GET /api/sessions/{id}/children` returns a nested tree built from the same `MenuSnapshot` the session list uses, so child status and hook refresh stay consistent with the rest of the web view. Cycle-safe via a visited set against corrupt parent pointers. Unknown session id returns `404 NOT_FOUND`, non-conductor sessions return `200` with `children:[]` (per spec, not 404), leaf nodes always return `children:[]` (never null), non-GET returns `405`. UI lands in `internal/web/static/app/RightRail.js` as a collapsible tree.

- **All session state fields exposed on `MenuSession` JSON** ([PR #1128](https://github.com/asheshgoplani/agent-deck/pull/1128), closes 30 MISSING rows in `tests/web/PARITY_MATRIX.md`). Promotes 30 state-field rows from MISSING to Present by surfacing the matching `*session.Instance` fields on `MenuSession` JSON so a web client can render the same edit form as the TUI without a secondary lookup; unblocks the Edit-dialog parity stream (top-5 priority #1 from the master plan). New fields (all `omitempty`, backward compatible): `is_conductor`, `claude_session_id`, `gemini_session_id`, `gemini_model`, `gemini_yolo_mode` (`*bool`, where `&false` marshals as `false`), `codex_session_id`, `opencode_session_id`, `latest_prompt`, `notes`, `color`, `command`, `wrapper`, `channels`, `extra_args`, `tool_options_json`, `sandbox`, `sandbox_container`, `ssh_host`, `ssh_remote_path`, `multi_repo_enabled`, `additional_paths`, `multi_repo_temp_dir`, `multi_repo_worktrees`, `worktree_path`, `worktree_repo_root`, `worktree_branch`, `title_locked`, `no_transition_notify`, `loaded_mcp_names`, `gemini_analytics`. Three rows stay MISSING with documented reasons (`is_fork_awaiting_start`, `skip_mcp_regenerate` are `json:"-"` transients; the third is a TUI-only render flag).

- **Non-destructive Close + Undo Delete for web sessions** ([PR #1129](https://github.com/asheshgoplani/agent-deck/pull/1129), closes 2 MISSING rows in `tests/web/PARITY_MATRIX.md`). Adds the two lifecycle operations that previously existed only in the TUI: `POST /api/sessions/{id}/close` stops the tmux process but keeps metadata in storage (mirrors TUI Shift+D); `POST /api/sessions/undelete` is a Chrome-style undo of the most-recent delete within a 30s window (`web.DefaultUndoWindow`; mirrors TUI Ctrl+Z). `SessionMutator` gains `CloseSession` + `UndoDelete`. The `WebMutator` pushes the deleted `Instance` onto an in-memory undo stack (capped at 10, FIFO eviction) before `storage.DeleteInstance`; `UndoDelete` pops, `Restart()`s, and re-saves. SPA wiring in `internal/web/static/app/AppShell.js` (Shift+D now POSTs `/close` instead of `/stop`; Ctrl+Z POSTs `/undelete`), with `KeyboardShortcuts.js` help overlay updated. Pinned by 12 new cases in `internal/web/handlers_sessions_test.go` (happy / error / disabled / nil-mutator / SSE for both endpoints) and `tests/web/e2e/close-undo.spec.js` (delete→undelete roundtrip, LIFO ordering, 404 on empty stack, Shift+D UI flow).

### Internal

- **Deduplicate `parent_session_id` row in `PARITY_MATRIX.md`** ([PR #1130](https://github.com/asheshgoplani/agent-deck/pull/1130)). The matrix sweep in #1128 left a duplicate `parent_session_id` row that broke the `tests/web/PARITY_MATRIX.md`-shape assertions on `main`. Hotfix removes the duplicate row. Test-data only, no behavior change.

## [1.9.25] - 2026-05-21

A multi-track follow-up to v1.9.24: two more remote-session fixes from @ddorman-dn (closing the #1112 cluster + the screen-scaling / insert-buffer regression #1113), the iTerm badge fix for #1114 from @tarekrached, and a multi-repo correctness fix + refactor from @spawnia restoring `.worktreeinclude` and per-repo setup. On top of the bug bucket, **both the Skills and MCP management surfaces** land in the Web UI — the two tabs flip from empty stubs to functional, closing the remaining MISSING rows in `PARITY_MATRIX.md`. v1.9.25 is the **twentieth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Added

- **Skills management endpoints + Web UI** ([PR #1122](https://github.com/asheshgoplani/agent-deck/pull/1122), closes the Skills MISSING rows in `PARITY_MATRIX.md`). The web UI gains a full Skills surface: list/attach/detach pool skills, view SKILL.md contents, and manage user vs pool scope — mirroring the CLI/TUI affordances so the web client is no longer a second-class citizen for skill workflows. Endpoints land in `internal/web/skills_handlers.go` with the SPA wiring in `internal/web/static/app/SkillsPanel.js` and `internal/web/static/app/AppShell.js`. Pinned by `internal/web/skills_handlers_test.go` and `tests/web/e2e/skills-panel.spec.js`.

- **MCP management endpoints + Web UI** ([PR #1124](https://github.com/asheshgoplani/agent-deck/pull/1124), closes the 4 MCP MANAGEMENT MISSING rows in `PARITY_MATRIX.md`). The web UI gains parity with the TUI's `m` key MCPDialog: list the catalog from `config.toml`, attach/detach MCPs per session, and toggle pooled ↔ local scope — all without a terminal. Five new endpoints (`GET /api/mcps`, `GET/POST/DELETE/PATCH /api/sessions/{id}/mcps[/{name}]`) route through a hermetic `MCPManager` seam whose default delegates to the same `internal/session` helpers the TUI uses, so write paths are by construction equivalent to the TUI. Implementation lands in `internal/web/handlers_mcps.go` + `internal/web/static/app/panes/McpPane.js`. Pinned by `internal/web/handlers_mcps_test.go` (17 Go tests covering list/attach/detach/move, scope validation, mutations-disabled gate, unknown session, UTF-8 names, manager errors) and `tests/web/e2e/mcps.spec.js` (12 Playwright cases). Combined with #1122, the Web UI's Skills and MCP tabs both flip from empty stubs to first-class surfaces in this release.

### Fixed

- **iTerm badge updates route through the attach process** ([PR #1116](https://github.com/asheshgoplani/agent-deck/pull/1116), closes [#1114](https://github.com/asheshgoplani/agent-deck/issues/1114), credit @tarekrached). Renaming a session left the iTerm badge stuck on the old name because the badge escape was emitted from the wrong process and never reached the user's terminal. Fix routes the badge update through the attach process so iTerm picks it up on the next paint. Pinned by `internal/tmux/issue1114_badge_test.go`. Credit @tarekrached for the report and patch.

- **Multi-repo worktrees run `.worktreeinclude` and the setup script per repo** ([PR #1118](https://github.com/asheshgoplani/agent-deck/pull/1118), credit @spawnia). Multi-repo worktree creation was skipping `.worktreeinclude` processing and the per-repo setup hook for every repo after the first, leaving auxiliary repos in a half-initialized state. Fix iterates the full repo set so each one gets its own include resolution + setup script invocation. Credit @spawnia for the report and patch.

- **Remote sessions: waiting-status + arrow keys + insert perf** ([PR #1120](https://github.com/asheshgoplani/agent-deck/pull/1120), closes [#1112](https://github.com/asheshgoplani/agent-deck/issues/1112), follow-ups to [#1102](https://github.com/asheshgoplani/agent-deck/issues/1102) / [#1110](https://github.com/asheshgoplani/agent-deck/pull/1110), credit @ddorman-dn). The remote-session surface in v1.9.24 still had three rough edges: the waiting-status indicator never updated, arrow keys weren't reaching the remote pty, and insert-mode perf was slower than the local fix in #1110. This PR wires waiting-status detection through the remote codepath, threads the arrow-key sequences through the remote keysender, and lifts the local insert-mode batching into the remote path so latency now matches local. Credit @ddorman-dn for the real-user report.

- **Screen scaling at narrow widths + insert buffer stale on session switch** ([PR #1123](https://github.com/asheshgoplani/agent-deck/pull/1123), closes [#1113](https://github.com/asheshgoplani/agent-deck/issues/1113), credit @ddorman-dn). Two coupled UI bugs: narrow terminals were laying out columns at the wrong width (overflowing the Sessions list), and the insert-mode keystroke buffer kept the previous session's pending keys when the user switched sessions, so the first keystroke into a new session looked like garbage. Fix recomputes the scaling on resize and resets the insert buffer at the session-switch boundary. Credit @ddorman-dn for the real-user report.

### Internal

- **golangci-lint v2 pinned in the Makefile** ([PR #1119](https://github.com/asheshgoplani/agent-deck/pull/1119), credit @spawnia). The repo's `.golangci.yml` has been v2 for a while, but the Makefile was still installing the v1 linter, so contributors hit confusing errors locally. Fix installs golangci-lint v2 to match the config. Build/lint-only, no behavior change. Credit @spawnia for the patch.

- **Extract `CreateMultiRepoWorktrees` into a testable function** ([PR #1121](https://github.com/asheshgoplani/agent-deck/pull/1121), credit @spawnia). Multi-repo worktree creation was inlined in the CLI command, which made it impossible to unit-test the #1118 fix above. This refactor extracts the orchestration into `CreateMultiRepoWorktrees` with its own test, locking the behavior in place. Refactor-only, no behavior change. Credit @spawnia for the patch.

## [1.9.24] - 2026-05-20

A second hotfix wave on top of v1.9.23, also same-day: five user-feedback fixes from @ddorman-dn (covering the remote-session surface — Shift+Enter, preview pane + cost/usage, latency markers, insert-mode perf), the re-close of the long-running #953 stopped-status bucket bug from @halfmu, plus two internal build/lint hotfixes that kept `main` green. v1.9.24 is the **nineteenth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Added

- **Remote session latency markers in header** ([PR #1106](https://github.com/asheshgoplani/agent-deck/pull/1106), closes [#1103](https://github.com/asheshgoplani/agent-deck/issues/1103), credit @ddorman-dn). The TUI header now renders latency markers for remote sessions so the user can see SSH/transport delay at a glance instead of guessing why a remote pane is lagging. Credit @ddorman-dn for the request and real-user testing.

### Fixed

- **Shift+Enter handles remote sessions + opens iTerm tab by default** ([PR #1105](https://github.com/asheshgoplani/agent-deck/pull/1105), closes [#1100](https://github.com/asheshgoplani/agent-deck/issues/1100), follow-up to [#1098](https://github.com/asheshgoplani/agent-deck/pull/1098), credit @ddorman-dn). The Shift+Enter chord wired in #1098 didn't cover remote sessions and opened a new iTerm window instead of a tab. Fix routes remote sessions through the same dispatcher and switches the default launcher behavior to a new tab. Credit @ddorman-dn for the real-user report.

- **Remote session preview pane + cost/usage propagation** ([PR #1107](https://github.com/asheshgoplani/agent-deck/pull/1107), closes [#1101](https://github.com/asheshgoplani/agent-deck/issues/1101), credit @ddorman-dn). Remote sessions weren't rendering content in the preview pane and their cost/usage counters never reached the UI. Fix restores both code paths so remote sessions look the same as local ones in the Sessions list. Credit @ddorman-dn for the real-user report.

- **Insert mode actual perf fix + remote-session support** ([PR #1110](https://github.com/asheshgoplani/agent-deck/pull/1110), closes [#1102](https://github.com/asheshgoplani/agent-deck/issues/1102), follow-up to [#1096](https://github.com/asheshgoplani/agent-deck/pull/1096), credit @ddorman-dn). The insert-mode batching in #1096 helped local sessions but didn't address the actual latency root cause and skipped remote sessions entirely. New `internal/tmux/keysender.go` + `internal/session/remote_keysender.go` deliver real per-keystroke throughput and route remote sessions through the same path. Pinned by `internal/ui/issue1102_insert_perf_test.go` and `internal/session/issue1102_insert_remote_test.go`. Credit @ddorman-dn for the real-user report.

- **Status line counter buckets stopped sessions separately** ([PR #1108](https://github.com/asheshgoplani/agent-deck/pull/1108), re-closes [#953](https://github.com/asheshgoplani/agent-deck/issues/953), credit @halfmu). The status-line session counter was still lumping stopped sessions into the active count after the persistence fix in #1072, defeating the point of the stopped state at a glance. Fix gives stopped sessions their own bucket in the counter. Credit @halfmu for staying on this one.

### Internal

- **Restore missing closing brace + gofmt in `userconfig`** ([PR #1109](https://github.com/asheshgoplani/agent-deck/pull/1109)). Hotfix for a red `main` introduced by an earlier merge; build/lint-only, no behavior change.
- **Rename `stripANSI` → `stripANSILatency` in latency test** ([PR #1111](https://github.com/asheshgoplani/agent-deck/pull/1111)). Resolves a duplicate-symbol build break with `eval_smoke`; test-only, no behavior change.

## [1.9.23] - 2026-05-20

A same-day hotfix wave on top of v1.9.22: three TUI regressions surfaced by real-user testing from @ddorman-dn, plus one small feature ask from the same reporter. All four community-credited. v1.9.23 is the **eighteenth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Added

- **Configurable Sessions/Preview split** ([PR #1099](https://github.com/asheshgoplani/agent-deck/pull/1099), closes [#1092](https://github.com/asheshgoplani/agent-deck/issues/1092), credit @ddorman-dn). The TUI's left/right pane ratio between the Sessions list and the Preview pane is now user-configurable via `userconfig`, persisted across runs and exposed through a new keybinding. Implementation lands in `internal/ui/split_config.go`, `internal/ui/home.go`, `internal/ui/help.go`, and `internal/session/userconfig.go`, pinned by `internal/ui/issue1092_split_test.go`. Credit @ddorman-dn for the request and real-user testing.

### Fixed

- **SSH remote sessions get the claude-specific render** ([PR #1095](https://github.com/asheshgoplani/agent-deck/pull/1095), closes [#1091](https://github.com/asheshgoplani/agent-deck/issues/1091), follow-up to [#1073](https://github.com/asheshgoplani/agent-deck/pull/1073), credit @ddorman-dn). Sessions started against an SSH remote were falling back to the generic render path instead of the claude-specific one introduced in #1073, breaking the preview output for remote claude sessions. Fix routes SSH remotes through the same detection branch as local claude sessions. Credit @ddorman-dn for the real-user report.

- **Insert mode supports Backspace, arrow keys, control keys + batches for latency** ([PR #1096](https://github.com/asheshgoplani/agent-deck/pull/1096), closes [#1094](https://github.com/asheshgoplani/agent-deck/issues/1094), credit @ddorman-dn). Insert mode previously dropped Backspace, the arrow keys, and several control keys, and per-keystroke writes added perceptible latency on slower terminals. The keyboard layer now passes those keys through and batches writes for smoother input. Implementation in `internal/ui/keyboard_compat.go` and `internal/ui/home.go`, pinned by `internal/ui/issue1094_insert_mode_ux_test.go`. Follow-up [PR #1097](https://github.com/asheshgoplani/agent-deck/pull/1097) cleaned up three SA4006 dead assignments from the test that broke `main` CI. Credit @ddorman-dn for the real-user report.

- **Shift+Enter wired to the iTerm launcher on darwin** ([PR #1098](https://github.com/asheshgoplani/agent-deck/pull/1098), closes [#1093](https://github.com/asheshgoplani/agent-deck/issues/1093), follow-up to [#1077](https://github.com/asheshgoplani/agent-deck/pull/1077), credit @ddorman-dn). The Shift+Enter keybinding to launch the active session in iTerm landed in #1077 but never reached the darwin dispatcher, so the chord was a no-op on macOS. Fix wires the binding through to the iTerm launcher on darwin only, pinned by `internal/ui/issue1093_shift_enter_test.go`. Credit @ddorman-dn for the real-user report.

## [1.9.22] - 2026-05-20

A trio of substantive PRs land on top of v1.9.21: two community-credited features (per-session account profile slot, web/TUI keyboard parity) plus the production wiring fix that finally closes the long-running #965 MCP-child-reap saga. v1.9.22 is the **seventeenth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Added

- **Per-session account profile slot** ([PR #1089](https://github.com/asheshgoplani/agent-deck/pull/1089), closes [#924](https://github.com/asheshgoplani/agent-deck/issues/924), credit @bautrey). Each session now carries an `account` field that selects which agent-account profile to use at spawn time, so a single agent-deck instance can drive multiple Claude/Codex/Gemini accounts side-by-side without manual env-juggling. MVP wires the field through the session model (`internal/session/storage.go`, `internal/session/mutators.go`, `internal/statedb/statedb.go`), the spawn pipeline (`internal/session/claude.go`, `internal/session/instance.go`), and the CLI (`cmd/agent-deck/session_cmd.go`). Pinned by `internal/session/issue924_account_field_test.go` (field round-trips through storage + mutators) and `internal/session/issue924_account_switch_test.go` (switching accounts mid-session is reflected in the next spawn). Credit @bautrey for the original implementation and reviews.

- **Web/TUI keyboard parity for top-10 bindings + `?` overlay** ([PR #1090](https://github.com/asheshgoplani/agent-deck/pull/1090), closes [#780](https://github.com/asheshgoplani/agent-deck/issues/780) MVP, credit @JMBattista). The web UI now responds to the same top-10 keystrokes as the TUI (session navigation, start/stop, group focus, command palette) and ships a `?` overlay listing every binding inline. Implementation lands in `internal/web/static/app/KeyboardShortcuts.js`, `internal/web/static/app/AppShell.js`, `internal/web/static/app/CommandPalette.js`, and `internal/web/static/app/Topbar.js`, with styling in `app.css`. Pinned by `tests/web/e2e/keyboard-parity.spec.js` (Playwright) with golden screenshots for desktop + tablet (`tests/web/screenshots/keyboard-parity.spec.js/`). Credit @JMBattista for the original implementation.

### Fixed

- **Complete #965 production wiring: `Instance.Kill` now reaps MCP children correctly** ([PR #1088](https://github.com/asheshgoplani/agent-deck/pull/1088), closes [#1086](https://github.com/asheshgoplani/agent-deck/issues/1086)). The MCP-child-reap path landed in #965 but never wired into the production `Instance.Kill` callsite, leaving orphaned MCP child processes on session stop in real-world use. Fix hardens reap with a **single-snapshot discovery + post-SIGKILL verify** loop (`internal/session/mcp_child_reap.go`) and wires it into `Instance.Kill` (`internal/session/instance.go`). The CI-gated regression test that was skipped in v1.9.21 ([PR #1085](https://github.com/asheshgoplani/agent-deck/pull/1085)) is un-skipped here (`internal/session/issue965_wiring_test.go`), restoring the gate against future regressions of the same shape.

## [1.9.21] - 2026-05-20

A security + maintenance wave on top of v1.9.20. The repo gains a full PR review pipeline (CodeQL, CodeRabbit, govulncheck strict, golangci-lint, Dependabot, diff-scope guard, CODEOWNERS, SECURITY.md) and the Go toolchain jumps from 1.24 to 1.25.10 — closing 35 stdlib CVEs in one move. Two community-credited bug fixes land alongside (rename dialog focus, StatusStopped persistence), plus the routine sweep of GitHub Actions and Bubble Tea dependency bumps. v1.9.21 is the **sixteenth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Security

- **Full PR review pipeline** ([PR #1052](https://github.com/asheshgoplani/agent-deck/pull/1052)). CodeQL static analysis, Dependabot for Go modules + GitHub Actions, govulncheck (now strict-fail), golangci-lint, CODEOWNERS, SECURITY.md, and `.coderabbit.yaml` all land together. Every PR is now reviewed by both CodeRabbit and CodeQL before merge; vulnerable dependencies fail CI instead of warning.
- **Diff-scope guard blocks runaway PRs** ([PR #1053](https://github.com/asheshgoplani/agent-deck/pull/1053)). A PR touching >200 files now fails the diff-scope check, forcing a split. Catches accidental vendor commits, mass renames without review, and bot-generated megadiffs at the gate.
- **Dependabot grouping restricted to minor+patch only** ([PR #1058](https://github.com/asheshgoplani/agent-deck/pull/1058)). Major version bumps no longer get bundled with safe updates; each major lands as its own reviewable PR.
- **Go toolchain bumped 1.24 → 1.25.10** ([PR #1065](https://github.com/asheshgoplani/agent-deck/pull/1065), closes [#1054](https://github.com/asheshgoplani/agent-deck/issues/1054)). Closes **35 Go stdlib CVEs** in one move. govulncheck is now strict-fail in CI against this toolchain.

### Fixed

- **Rename group dialog focuses the name input on open** ([PR #1071](https://github.com/asheshgoplani/agent-deck/pull/1071), closes [#1068](https://github.com/asheshgoplani/agent-deck/issues/1068), credit @ddorman-dn). The rename dialog previously opened without keyboard focus on the text input, so the first keystrokes either no-op'd or hit the underlying list. Fix lands in `internal/ui/group_dialog.go`, pinned by `internal/ui/issue1068_rename_focus_test.go`.
- **`StatusStopped` persists across reloads** ([PR #1072](https://github.com/asheshgoplani/agent-deck/pull/1072), closes [#953](https://github.com/asheshgoplani/agent-deck/issues/953), credit @halfmu). Manually stopped sessions had their `StatusStopped` flipped back on the next state reload, defeating the user's stop intent. The instance now preserves `StatusStopped` through reload (`internal/session/instance.go`), pinned by `internal/session/issue953_stop_persists_test.go`.

### Changed

- **`charmbracelet/bubbles` 0.21.0 → 1.0.0** ([PR #1059](https://github.com/asheshgoplani/agent-deck/pull/1059)). Stable 1.x of the Bubble Tea component library.
- **`actions/checkout` v4 → v6** ([PR #1061](https://github.com/asheshgoplani/agent-deck/pull/1061)).
- **`actions/setup-go` v5 → v6** ([PR #1063](https://github.com/asheshgoplani/agent-deck/pull/1063)).
- **`actions/setup-python` v5 → v6** ([PR #1064](https://github.com/asheshgoplani/agent-deck/pull/1064)).
- **`actions/deploy-pages` v4 → v5** ([PR #1060](https://github.com/asheshgoplani/agent-deck/pull/1060)).

## [1.9.20] - 2026-05-19

Four merged community-PR takeovers on top of v1.9.19, all landing in a single wave: first-class copilot session detection, a walltime regression suite for cold start + group lifecycle, watcher routed-event dispatch into the conductor's tmux pane, and conductor heartbeat pausing after inactivity. v1.9.20 is the **fifteenth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Added

- **First-class copilot session detection + resume + model/allow-all config** ([PR #1046](https://github.com/asheshgoplani/agent-deck/pull/1046), takeover of @toughhou's [#851](https://github.com/asheshgoplani/agent-deck/pull/851)). Copilot CLI sessions are now detected via the same content-pattern + binary-basename pathway used by the other first-class agents, with resume support and a config surface for model selection and allow-all mode. Credit @toughhou for the original implementation.

- **Walltime regression suite for cold start + group lifecycle** ([PR #1047](https://github.com/asheshgoplani/agent-deck/pull/1047), takeover of @JMBattista's [#790](https://github.com/asheshgoplani/agent-deck/pull/790)). New perf harness in `internal/testutil/perfbudget` plus `cmd/agent-deck/coldstart_perf_test.go`, wired into `.github/workflows/perf-smoke.yml`. Two-layer absolute + delta budgets pin cold-start and group-lifecycle walltimes against the current baseline; suite is documented in `docs/perf-budget-suite.md`. Credit @JMBattista for the original implementation.

- **Watcher dispatches routed events to the conductor's tmux pane** ([PR #1048](https://github.com/asheshgoplani/agent-deck/pull/1048), takeover of @martins-fresh's [#939](https://github.com/asheshgoplani/agent-deck/pull/939)). Routed watcher events now flow into the conductor session's tmux pane instead of stopping at the event bus, closing the loop for channel-driven workflows. Pinned by `internal/ui/watcher_listener_test.go` and `internal/watcher/engine_test.go`. Credit @martins-fresh for the original implementation.

- **Conductor pauses heartbeats after inactivity** ([PR #1049](https://github.com/asheshgoplani/agent-deck/pull/1049), takeover of @yaroshevych's [#839](https://github.com/asheshgoplani/agent-deck/pull/839)). Long-idle conductors no longer burn cycles emitting heartbeats; the heartbeat loop now pauses after a configurable inactivity window and resumes on the next routed event. Pinned by `internal/session/conductor_test.go`. Credit @yaroshevych for the original implementation.

## [1.9.19] - 2026-05-19

Three merged PRs on top of v1.9.18: Hermes lands as the **ninth first-class builtin agent**, the long-standing P0 "Resume from summary" picker freeze on long-running conductors is finally auto-confirmed, and a P1 restart storm on Claude exit is suppressed by a single-flight guard. v1.9.19 is the **fourteenth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline addition: Hermes Agent CLI joins claude, codex, gemini, copilot, opencode, qwen, crush, and cursor as a first-class agent kind ([PR #1044](https://github.com/asheshgoplani/agent-deck/pull/1044), takeover of @sergeytrofimovsky's [#951](https://github.com/asheshgoplani/agent-deck/pull/951), closes [#919](https://github.com/asheshgoplani/agent-deck/issues/919)). Headline fixes: the "Resume from summary" picker that wedged conductors past ~250k tokens is now auto-confirmed on restart ([PR #803](https://github.com/asheshgoplani/agent-deck/pull/803), closes [#67](https://github.com/asheshgoplani/agent-deck/issues/67) — the **oldest open P0** in the tracker), and the restart storm where a Claude exit could trigger a thundering herd of spawn-restart attempts is gated behind a single-flight guard ([PR #1045](https://github.com/asheshgoplani/agent-deck/pull/1045), closes [#1040](https://github.com/asheshgoplani/agent-deck/issues/1040), credit @torcuaine-sketch).

### Added

- **Hermes Agent CLI as the ninth first-class builtin agent** ([PR #1044](https://github.com/asheshgoplani/agent-deck/pull/1044), takeover of @sergeytrofimovsky's [#951](https://github.com/asheshgoplani/agent-deck/pull/951), closes [#919](https://github.com/asheshgoplani/agent-deck/issues/919)). Hermes (`hermes` from NousResearch/hermes-agent) joins claude, codex, gemini, copilot, opencode, qwen, crush, and cursor as a first-class agent kind. Icon ☤, color gold. Config via `[hermes]` section with `command`, `env_file`, and `yolo_mode`. Status reporting is process-alive/dead (content-sniffing of the pane for richer states is deferred to a follow-up). Detection runs via binary basename + content patterns (`internal/tmux/tmux.go`, pinned by `internal/tmux/hermes_test.go` and `cmd/agent-deck/hermes_detect_test.go`). Session lifecycle and command construction land in `internal/session/hermes.go` (pinned by `internal/session/hermes_test.go`). #951 was stale for ~9 weeks after @sergeytrofimovsky's last push; #1044 picks up the branch, rebases on top of the cursor scaffolding from v1.9.18, and threads it through the same TUI/preset/wizard plumbing as the other eight agents. Credit @sergeytrofimovsky for the original implementation.

### Fixed

- **Auto-confirm Claude "Resume from summary" picker on long-running conductors** ([#67](https://github.com/asheshgoplani/agent-deck/issues/67), [PR #803](https://github.com/asheshgoplani/agent-deck/pull/803)). Previously, once a session crossed ~250k tokens, `claude --resume` showed an interactive picker that an unattended conductor could not answer, leaving the session frozen on `waiting`. After restart, agent-deck now samples the tmux pane for the picker text and auto-presses Enter to accept the default (Resume from summary). Opt out with `[claude].auto_resume_summary = false`. Implementation in `internal/session/claude_resume_picker.go`, pinned by `internal/session/claude_resume_picker_test.go`. Closes the **oldest open P0** in the tracker (#67, filed v1.0.x era).

- **P1 restart storm: single-flight restart on Claude exit** ([#1040](https://github.com/asheshgoplani/agent-deck/issues/1040), [PR #1045](https://github.com/asheshgoplani/agent-deck/pull/1045), credit @torcuaine-sketch). Pre-fix, when a Claude process exited unexpectedly, multiple restart paths (watcher, status poller, UI-driven retry) could fire concurrently and each call into the spawn pipeline, producing a thundering herd of `claude --resume` invocations that fought over the same tmux pane and CODEX/auth state. Fix adds a spawn guard (`internal/session/instance_spawn_guard.go`) that serialises restart-on-exit attempts per session: the first claim wins, concurrent claims are coalesced into a wait, and the guard releases only after the spawn settles (success, hard-fail, or timeout). Pinned by `internal/session/issue1040_restart_storm_test.go` with cases for concurrent restart claims, coalesced wakeups, and timeout release. Closes #1040 (credit @torcuaine-sketch for the repro + diagnosis).

- **`[opencode].env_file`, `[codex].env_file`, and `[copilot].env_file` silently ignored** ([PR #1044](https://github.com/asheshgoplani/agent-deck/pull/1044)). `getToolEnvFile()` fell through to `GetToolDef()` for these builtins, which returned nil. Now explicitly handled in `internal/session/env.go`.

### Changed

- **Uniform `[tool].command` and `[tool].env_file` overrides for all builtin agents** ([PR #1044](https://github.com/asheshgoplani/agent-deck/pull/1044)). All nine builtin agents (claude, gemini, opencode, codex, copilot, hermes, qwen, crush, cursor) now support a `command` field in their config section to override the default binary/invocation (e.g., `[gemini] command = "gemini-nightly --flag"`) and an `env_file` field to inject env from a per-tool `.envrc`-style file. Previously only `[claude].command` worked and env_file coverage was uneven. Verified end-to-end by `scripts/verify-command-override.sh` and pinned by `internal/session/command_override_test.go`.

## [1.9.18] - 2026-05-19

Three merged community PRs on top of v1.9.17 — a community-contribution wave that lands one new builtin agent, one config knob, and one watcher data-integrity fix in a single morning. @Juoper contributed both additions and @AndreIntelas contributed the fix (and originally filed the issue). v1.9.18 is the **thirteenth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline addition: Cursor CLI (`cursor agent`) lands as the **eighth first-class builtin agent** alongside claude, codex, gemini, copilot, opencode, qwen, and crush, with session start/restart, optional `--continue`, TUI presets, settings panel, setup wizard, and tmux detection ([#893](https://github.com/asheshgoplani/agent-deck/pull/893), credit @Juoper). Second addition: the Codex home directory is now configurable per-profile in user config so users with non-default Codex installs (or multiple Codex profiles) can point agent-deck at the right `CODEX_HOME` without symlink hacks ([#1043](https://github.com/asheshgoplani/agent-deck/pull/1043), credit @Juoper). Headline fix: `firstLine()` in the watcher no longer byte-slices through the middle of a multi-byte UTF-8 sequence, which had been poisoning `watcher_events.subject` rows with invalid bytes and wedging downstream consumers (SQLite UnicodeDecodeError, JSON encoder failures) — a single poisoned row stalled @AndreIntelas's Slack-to-conductor bridge until the underlying row was found and deleted ([#1042](https://github.com/asheshgoplani/agent-deck/pull/1042), closes [#1041](https://github.com/asheshgoplani/agent-deck/issues/1041), credit @AndreIntelas).

### Added

- **Cursor CLI (`cursor agent`) as the eighth first-class builtin agent** ([PR #893](https://github.com/asheshgoplani/agent-deck/pull/893), credit @Juoper). Cursor's CLI joins claude, codex, gemini, copilot, opencode, qwen, and crush as a first-class agent kind, following the same scaffolding pattern established by the crush takeover ([#1028](https://github.com/asheshgoplani/agent-deck/pull/1028) in v1.9.14): session start/restart builds the `cursor agent` command with optional `--continue` for resume (`internal/session/instance.go`), tmux detection regex matches Cursor's prompt banner (`internal/tmux/patterns.go`, `internal/tmux/tmux.go`), TUI presets land Cursor in the New Session dialog (`internal/ui/newdialog.go`), the Settings panel exposes a Cursor row alongside the other agents (`internal/ui/settings_panel.go`), the Setup Wizard recognises Cursor as a detectable install (`internal/ui/setup_wizard.go`), and the Home + Edit Session dialogs render the display label (`internal/ui/home.go`, `internal/ui/edit_session_dialog.go`). Pinned by `cmd/agent-deck/copilot_detect_test.go`, `internal/session/instance_test.go`, `internal/tmux/tmux_test.go`, `internal/ui/newdialog_test.go`, `internal/ui/settings_panel_test.go`, `internal/ui/setup_wizard_test.go`, and `internal/ui/styles_test.go`. Closes the community ask for Cursor support (PR #893, credit @Juoper — first contribution).

- **Configurable Codex home directory in user config** ([PR #1043](https://github.com/asheshgoplani/agent-deck/pull/1043), credit @Juoper, 2nd contribution today). Users with non-default Codex installs or multiple Codex profiles previously had to symlink `~/.codex` to the active install before launching a Codex session through agent-deck. This PR adds a `[codex]` block to user config with a `config_dir` key, plus per-profile codex overrides, that agent-deck now respects when launching Codex: the wrapped command sets `CODEX_HOME` to the resolved directory and explicitly `os.MkdirAll`s the path so Codex starts cleanly even on a fresh override. Default behaviour is unchanged — no config block, no override, Codex uses its own default. Pinned by `internal/session/instance_test.go` (CODEX_HOME injection + dir creation across the default + override + per-profile matrix) and `internal/session/userconfig_test.go` (the config parser correctly threads `[codex].config_dir` and per-profile overrides through to the resolved value). (PR #1043, credit @Juoper.)

### Fixed

- **`firstLine()` in watcher no longer poisons `watcher_events.subject` with mid-codepoint UTF-8 cuts** ([#1041](https://github.com/asheshgoplani/agent-deck/issues/1041), [PR #1042](https://github.com/asheshgoplani/agent-deck/pull/1042), credit @AndreIntelas). Pre-fix, `firstLine()` in `internal/watcher/webhook.go` sliced its input by byte length to enforce the subject cap, which can cut inside a multi-byte UTF-8 sequence (cyrillic is 2 bytes/codepoint, em-dash is 3, emoji is 4) and write invalid UTF-8 bytes into `watcher_events.subject`. The poisoned row then wedged downstream consumers: SQLite readers in @AndreIntelas's Slack-to-conductor bridge crashed on `UnicodeDecodeError` reading the same row on every poll, JSON encoders failed to serialise the row for the watcher API, and the bridge stayed stalled until the offending row was manually found and deleted. Fix slices by byte length as before, then trims back trailing bytes (at most 3 — UTF-8's max sequence length is 4) until `utf8.ValidString` returns true on the result. ASCII inputs are unchanged. Pinned by `internal/watcher/webhook_test.go` with cases for cyrillic (2-byte), em-dash (3-byte), and emoji (4-byte) cuts at the cap, plus ASCII baseline, exact boundary fit, and a newline-before-cap regression case. Closes #1041 (PR #1042, credit @AndreIntelas).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret was set ahead of v1.9.17 and the brew tap auto-publish was verified end-to-end against that release; v1.9.18 is the second cut riding that pipeline, so brew users on v1.9.17 can `brew upgrade agent-deck` to v1.9.18 once CI completes.

## [1.9.17] - 2026-05-18

Maintenance: verify HOMEBREW_TAP_GITHUB_TOKEN repo secret lets CI auto-publish brew formula. Brew users on v1.8.3 can now `brew upgrade agent-deck` to v1.9.17.

## [1.9.16] - 2026-05-18

Five merged PRs on top of v1.9.15 — a **community-takeover wave** plus the first dedicated onboarding-docs landing in this minor. Three of the five PRs are takeovers of stalled community contributions that had sat behind merge conflicts after the v1.9.x bundle moved past them: @MauriceDHani's [#885](https://github.com/asheshgoplani/agent-deck/pull/885) ([#1034](https://github.com/asheshgoplani/agent-deck/pull/1034)), @oryaacov's [#892](https://github.com/asheshgoplani/agent-deck/pull/892) ([#1035](https://github.com/asheshgoplani/agent-deck/pull/1035)), and @JMBattista's [#789](https://github.com/asheshgoplani/agent-deck/pull/789) ([#1036](https://github.com/asheshgoplani/agent-deck/pull/1036)) — all carry original attribution and follow the @strofimovsky-#840 takeover pattern. The remaining two are docs-only: a five-minute conductor + watcher onboarding pair with architecture diagrams and a new README quickstart ([#1037](https://github.com/asheshgoplani/agent-deck/pull/1037)), and a path-selector UX RFC opened for discussion ([#1033](https://github.com/asheshgoplani/agent-deck/pull/1033)). v1.9.16 is the **eleventh release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline addition: emacs `ctrl+n` / `ctrl+p` line-navigation aliases across every list view and dialog, closing Feedback Hub [#600](https://github.com/asheshgoplani/agent-deck/issues/600) point 3 from @balazser ([#1034](https://github.com/asheshgoplani/agent-deck/pull/1034), credit @MauriceDHani). Headline CI change: the Lighthouse PR gate is re-enabled with a two-layer absolute + delta budget against the current bundle baseline ([#1036](https://github.com/asheshgoplani/agent-deck/pull/1036), credit @JMBattista, leverages [#1018](https://github.com/asheshgoplani/agent-deck/pull/1018)).

### Added

- **Emacs `ctrl+n` / `ctrl+p` navigation across every list view and dialog** ([Feedback Hub #600](https://github.com/asheshgoplani/agent-deck/issues/600) point 3, [PR #1034](https://github.com/asheshgoplani/agent-deck/pull/1034), credit @MauriceDHani). @balazser's Feedback Hub note asked for emacs-style line nav as aliases for `down` / `j` and `up` / `k` so the muscle memory carried over from emacs/readline works inside agent-deck without re-learning. @MauriceDHani's original [#885](https://github.com/asheshgoplani/agent-deck/pull/885) added the key arms across `home.go`, `newdialog.go` (form fields + recent-sessions picker + path-suggestions dropdown, with `j` / `k` also added to the recent picker), `skill_dialog.go`, and `watcher_panel.go` (list + detail mode), plus matching test coverage. The takeover preserves Maurice's diff verbatim except for one regression fix surfaced by Maurice's own test cases: the `previewScrollOffset = 0` reset was sitting **inside** the movement guard (`if h.cursor > 0 { h.cursor--; h.previewScrollOffset = 0; ... }`), so the clamp cases (`ctrl+n` at last item, `ctrl+p` at index 0) failed the nav-resets-preview contract that the rest of the navigation keys (`pgup`/`pgdown`/`home`/`end`/`ctrl+b`/`ctrl+f`) honour unconditionally. Fix hoists the reset above the guard so every key press in these arms resets the preview offset regardless of whether the cursor actually moved. Pinned by the updated tests in `home_test.go`, `newdialog_test.go`, `skill_dialog_test.go`, and `watcher_panel_test.go`. Closes Feedback Hub #600 point 3 (PR #1034, credit @MauriceDHani).

- **`+` / `-` reorder sessions and groups in the tree** ([PR #1035](https://github.com/asheshgoplani/agent-deck/pull/1035), credit @oryaacov). Many terminals (Terminal.app, default iTerm2) silently drop modifier info on arrow keys, so the existing `Shift+↑/↓` accelerators failed to fire for a meaningful slice of users; the `K` / `J` alternates worked but weren't discoverable from the hint bar. @oryaacov's [#892](https://github.com/asheshgoplani/agent-deck/pull/892) made `+` and `-` the primary, terminal-portable, plain-ASCII default for reorder, with `ctrl+up` / `ctrl+down` wired for terminals that *do* pass modifiers and `K` / `J` preserved untouched (the original PR's test plan called it out). The takeover re-applies Yaacov's diff against current main (which had separated the reorder help rows during the v1.9.x merge train) and adds the bottom-right hint bar row "+/- Move" next to "↑↓ Nav". Pinned by `internal/ui/reorder_keys_test.go`, which asserts `+` moves the cursor item up and `-` moves it down. Takeover of #892 (PR #1035, credit @oryaacov).

### CI

- **Lighthouse PR gate re-enabled with two-layer absolute + delta budget** ([PR #1036](https://github.com/asheshgoplani/agent-deck/pull/1036), credit @JMBattista). The Lighthouse PR gate has been off since the v1.7.42 era because `agent-deck web` always started the TUI alongside the web server and the lhci collect step deadlocked against bubbletea's cancelreader. [#1018](https://github.com/asheshgoplani/agent-deck/pull/1018) (merged v1.9.12) added the `--no-tui` flag and the matching flag-parse test on main; @JMBattista's original [#789](https://github.com/asheshgoplani/agent-deck/pull/789) was approved on substance but stalled on CHANGELOG/workflow conflicts after eight subsequent PRs reshaped main. The takeover applies JM's CI-infra chunks (the production `--no-tui` flag and its flag-parse test from #789 are dropped — #1018 already landed them, and re-applying would duplicate code and collide with `cmd/agent-deck/issue_perf_no_tui_test.go`). What lands: `.github/workflows/lighthouse-ci.yml` (new, two-layer gate — Layer 1 is absolute thresholds in `.lighthouserc.json` with hard-fail on `total-byte-weight` / `script:size` / `CLS` and soft-warn on `FCP`/`LCP`/`TBT`/`Speed Index`; Layer 2 is `tests/lighthouse/compare-deltas.mjs`, a delta gate failing any PR that grows `total-byte-weight` or `script:size` by more than `MAX_*_DELTA_PCT` (default 5%) vs the base ref); the `lighthouse-regression-acknowledged` label as a manual override turning the delta gate green while leaving the absolute gate hard, with idempotent label bootstrap that soft-fails on fork PRs where `GITHUB_TOKEN` is read-only; `.lighthouserc.json` re-baselined against the current bundle (`total-byte-weight` 180 KB → 350 KB, `script:size` 120 KB → 330 KB, LCP 1500 → 1300, Speed Index 1500 → 1100) and rewired to `agent-deck web --no-tui --listen 127.0.0.1:19999 --token test`; `.github/workflows/weekly-regression.yml` switched from the `agent-deck-test-server` stop-gap to `agent-deck web --no-tui` directly (matching the PR-gate path); `tests/lighthouse/{README,budget-check.sh,calibrate.sh}` updated for the new invocation; and `.github/workflows/README.md` documents the active gate plus the override label. Verified locally that `agent-deck web --no-tui` emits the `Web server: http://...` line matching the new `startServerReadyPattern`, `/healthz` returns 200, and the process stays alive (no cancelreader panic). Two conditional follow-up gates carry forward from JM's PR: a manual-override drill on a follow-up PR (synthetic >5% bundle bump → check fails → label applied → check green → label removed → check fails again) and a Sunday weekly-regression run confirming no false-positive regression issue is filed. Takeover of #789 (PR #1036, credit @JMBattista, leverages #1018).

### Docs

- **Conductor + watcher onboarding guides, architecture diagrams, and a README quickstart** ([PR #1037](https://github.com/asheshgoplani/agent-deck/pull/1037)). Feedback Hub support questions over recent releases repeatedly flagged the same gap — multiple users said the conductor and watcher concepts are hard to explain and hard to set up cold, and the existing reference material assumed too much. This PR frames agent-deck as "orchestrating a fleet of AI agents" and lands two five-minute guides plus visuals: `docs/CONDUCTOR-SETUP.md` walks zero-to-conductor in five minutes — the @BotFather flow for a dedicated bot, the single-command interactive wizard, the channel topology (one conductor ↔ one channel, never shared), and the six gotchas users hit most (plugin auto-disable for the wrong profile, `env_file` vs. `wrapper` for env injection, the `channels` field needing to be set explicitly, profile-mismatch silent failures, Slack/Discord variants, and clean-slate teardown via `conductor teardown <name> --remove`). `docs/WATCHER-SETUP.md` covers the doorbell pattern, the four built-in adapter types, routing via `clients.json`, the external polling-script pattern with its four rules (dedupe locally, forward-lean payloads, `--no-wait` on the inbound POST, alert on silence), trigger-format conventions, and the common gotchas. Both guides ship with architecture diagrams under `docs/images/` (`fleet-topology.png` showing the conductor + watchers + child sessions topology, `watcher-doorbell.png` showing the doorbell sequence-flow). `README.md` gains a new "Quickstart: orchestrate a fleet of AI agents" section at the top with a three-step path linking into the new guides, and the Documentation section now opens with an Onboarding table so first-time visitors land on the 5-min guides before the reference material. Considered but not built: an `agent-deck conductor init` scaffold — the existing `conductor setup` wizard already does everything an init command would do, so adding it would mean two near-identical commands. Verified by walking the WATCHER-SETUP CLI end-to-end against v1.9.15 and checking that every flag, subcommand, and config block shown in CONDUCTOR-SETUP exists in the current `cmd/agent-deck/conductor_cmd.go` + `watcher_cmd.go`. (PR #1037.)

- **Path-selector UX rethink RFC opened for discussion** ([PR #1033](https://github.com/asheshgoplani/agent-deck/pull/1033), refs [#1020](https://github.com/asheshgoplani/agent-deck/issues/1020), [#983](https://github.com/asheshgoplani/agent-deck/pull/983), [#896](https://github.com/asheshgoplani/agent-deck/pull/896), [#885](https://github.com/asheshgoplani/agent-deck/pull/885), [#1021](https://github.com/asheshgoplani/agent-deck/pull/1021), [Feedback Hub #600](https://github.com/asheshgoplani/agent-deck/issues/600) from @balazser and @Showtimes). `docs/internal/path-selector-ux-rfc.md` names the current path-field state machine (S1 soft-select / S2 edit / S3 popup-active / S4 popup-suppressed-edit) and presents two redesign proposals to collapse it. Three accumulated user reports (#1020 and Feedback Hub #600 from @balazser and @Showtimes) are mapped to specific confusion classes in the current truth table, then resolved differently by each proposal: Model A (Modal — explicit popup state, visually obvious that the popup is the active surface) and Model B (Drawer — popup never auto-shows, gated behind `Ctrl+Space`). The RFC recommends Model A; it is a draft for design discussion and ships no code changes. (PR #1033.)

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.16 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6 through v1.9.15).

## [1.9.15] - 2026-05-18

Two merged PRs on top of v1.9.14 — one @smorin feature request that closed in 6 hours from issue → ship, and one silent data-loss fix that matches the same `InsertSessionAndVerify` pattern landed in [#993](https://github.com/asheshgoplani/agent-deck/pull/993). v1.9.15 is the **tenth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline addition: `agent-deck fork --with-state` (and the gitignored variant) now carries the parent worktree's staged / unstaged / untracked changes into the new worktree, so a fork mid-edit no longer forces a stash-and-restore dance ([#1030](https://github.com/asheshgoplani/agent-deck/pull/1030), closes [#1029](https://github.com/asheshgoplani/agent-deck/issues/1029), credit @smorin); `launch` additionally now returns the new session ID as JSON so callers can chain follow-up commands without re-querying state ([#1032](https://github.com/asheshgoplani/agent-deck/pull/1032)). Headline fix: concurrent `launch` calls previously raced on the SQLite session-insert path and silently dropped N-1 of N parallel launches — under the storm test, 4 of 5 concurrent launches were vanishing without an error to either caller, leaving phantom tmux panes with no DB row ([#1032](https://github.com/asheshgoplani/agent-deck/pull/1032), closes [#1031](https://github.com/asheshgoplani/agent-deck/issues/1031)).

### Added

- **`agent-deck fork --with-state` carries parent WIP into the new worktree** ([#1029](https://github.com/asheshgoplani/agent-deck/issues/1029), [PR #1030](https://github.com/asheshgoplani/agent-deck/pull/1030), credit @smorin). Pre-fix, `fork` cut a clean worktree from the parent branch HEAD, so any uncommitted state in the parent (staged hunks, unstaged edits, untracked new files) was left behind — the user had to either commit-then-fork, stash-and-restore on both sides, or manually `cp` the changed paths. @smorin's #1029 asked for the carry-over to be a first-class flag, and the implementation landed 6 hours later. `--with-state` collects the parent's staged + unstaged + untracked set via `materialize_wip` (new internal/git helper) and replays it into the freshly created worktree before returning; `--with-state-and-gitignored` extends the same flow to include gitignored files (build artifacts, `.env` files the user wants carried, IDE state). Default fork behaviour is unchanged — no flag, no carry-over. Pinned by `internal/git/issue1029_with_state_test.go` (happy-path matrix across the three change categories) and `internal/git/issue1029_edge_test.go` (binary files, symlinks, empty staged hunks, rename detection, gitignored-only variant). Closes #1029 (PR #1030, credit @smorin).

- **`agent-deck launch` returns the new session ID as JSON output** ([PR #1032](https://github.com/asheshgoplani/agent-deck/pull/1032)). The launch path previously printed human-readable status lines and the session ID had to be re-discovered via `session list` filtering — racy when multiple launches were in flight. `launch` now emits a JSON object with the resolved session ID (and the existing human-readable lines for tty callers), so scripted callers can pipe `agent-deck launch ... | jq -r .session_id` and chain follow-up commands deterministically. Shipped alongside the #1031 fix in the same PR because the race fix exposed the session ID as a first-class return anyway. (PR #1032.)

### Fixed

- **Concurrent `launch` no longer silently drops N-1 of N parallel inserts** ([#1031](https://github.com/asheshgoplani/agent-deck/issues/1031), [PR #1032](https://github.com/asheshgoplani/agent-deck/pull/1032)). Pre-fix, `launch`'s session-insert path used a plain `INSERT` without a verify-after-write step. Under concurrent launches (the storm test: 5 launches in flight), SQLite's busy-handler returned without surfacing an error to the caller for N-1 of N inserts — the tmux pane spawned, but the DB row never appeared, leaving phantom sessions with no managed state and no caller-visible signal of the loss. Fix lifts the `InsertSessionAndVerify` pattern from [#993](https://github.com/asheshgoplani/agent-deck/pull/993) (where the same race was fixed for the bridge-driven add path): insert, then immediately read-back inside the same connection to confirm the row exists, retry-with-backoff on miss, fail loudly with a clear error if the verify still misses after the retry budget. Pinned by `cmd/agent-deck/issue1031_launch_race_test.go`, which spawns 5 concurrent launches against a shared state DB and asserts that 5 distinct session IDs make it into both the JSON return values and the persisted state — pre-fix this test reproduced the loss every run; post-fix it's been green across 100 storm-test repetitions in the PR's CI matrix. Closes #1031 (PR #1032).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.15 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6 through v1.9.14).

## [1.9.14] - 2026-05-17

Four merged PRs across two bugfixes and two additions. v1.9.14 is the **ninth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline fixes: custom-command sessions no longer false-error on `CanRestart` when `claude_session_id` is null, finally closing REQ-7 / #911 after the PR sat behind a 2-day CI queue stall ([#989](https://github.com/asheshgoplani/agent-deck/pull/989)); and `ScheduleWakeup` upstream 5xx now go through a retry policy with structured observability instead of surfacing as immediate failures ([#1026](https://github.com/asheshgoplani/agent-deck/pull/1026), closes [#976](https://github.com/asheshgoplani/agent-deck/issues/976)). Headline additions: sessions now expose the resolved `CLAUDE_CONFIG_DIR` to spawned processes as an env hint, so child workers can find the same profile without re-resolving ([#1027](https://github.com/asheshgoplani/agent-deck/pull/1027), closes [#925](https://github.com/asheshgoplani/agent-deck/issues/925)); and Charm's `crush` lands as the seventh first-class builtin agent ([#1028](https://github.com/asheshgoplani/agent-deck/pull/1028), closes [#940](https://github.com/asheshgoplani/agent-deck/issues/940)).

### Fixed

- **Custom-command sessions no longer false-error from null `claude_session_id`** ([#911](https://github.com/asheshgoplani/agent-deck/issues/911) / REQ-7, [PR #989](https://github.com/asheshgoplani/agent-deck/pull/989)). Sessions launched via a custom command path never had a `claude_session_id` written to state (Claude Code only emits one for the standard launch flow), so the `CanRestart` predicate's null check fired and the UI showed a spurious "cannot restart — missing session id" error on what was otherwise a perfectly restartable session. Fix treats a null `claude_session_id` as "not yet emitted" rather than "broken state" for the CanRestart path: custom-command sessions are restartable as long as the tmux/process anchor is intact, and the standard-flow null check still gates the resume-by-id code path where the id is genuinely required. Pinned by `internal/session/issue911_custom_command_test.go`. The PR itself was ready for two days but sat behind a stalled CI queue; an `adeck-unstick-989` worker cleared the queue and the merge went through. Closes #911 / REQ-7 (PR #989).

- **`ScheduleWakeup` retry policy + structured observability for upstream 5xx** ([#976](https://github.com/asheshgoplani/agent-deck/issues/976), [PR #1026](https://github.com/asheshgoplani/agent-deck/pull/1026)). Pre-fix, a transient 5xx from the upstream wakeup endpoint surfaced as an immediate failure to the caller and a single line in the logs — no retry, no context for triage. Fix adds a bounded exponential-backoff retry on retryable upstream errors (5xx + connection reset) and emits structured fields (`attempt`, `status`, `next_delay_ms`, `final`) at each step so the upstream-error rate is queryable from logs instead of inferred from caller-side noise. Permanent failures (4xx, auth, malformed) skip the retry and fail fast as before. Closes #976 (PR #1026).

### Added

- **Sessions expose resolved `CLAUDE_CONFIG_DIR` as an env hint** ([#925](https://github.com/asheshgoplani/agent-deck/issues/925), [PR #1027](https://github.com/asheshgoplani/agent-deck/pull/1027)). When a session resolves its effective `CLAUDE_CONFIG_DIR` (from explicit config, profile fallback, or default), the resolved absolute path is now passed to spawned processes as an environment hint so child workers / hooks / MCPs find the same profile without re-running the resolution logic and risking divergence. Resolution rules and precedence are unchanged; only the visibility of the result is new. Pinned by `internal/session/issue925_resolved_account_env_test.go`. Closes #925 (PR #1027).

- **charmbracelet/crush as a first-class builtin agent (7th)** ([#940](https://github.com/asheshgoplani/agent-deck/issues/940), [PR #1028](https://github.com/asheshgoplani/agent-deck/pull/1028)). Launch, attach, kill `crush` sessions (Charm's terminal-first AI coding assistant from [github.com/charmbracelet/crush](https://github.com/charmbracelet/crush)). Icon 💘, color magenta. Config via `[crush]` section with `command`, `env_file`, `yolo_mode`. Per-session resume via `--session <id>` / `--continue` flows through `CrushOptions` (ToolOptionsJSON). Detection wired across the CLI (`agent-deck add -c crush .`), tmux pane content patterns (`charm crush`, `crush>`), and the four UI surfaces (new-session dialog, setup wizard, settings panel, home preset). Adapter mirrors the existing copilot adapter — no shared infrastructure changes, no impact on other agents. Closes #940 (PR #1028).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.14 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6 through v1.9.13).

## [1.9.13] - 2026-05-17

First release driven by findings from the **Weekly Regression cron**, which began producing actionable signal once the host-sensitive split landed in v1.9.12 ([#1019](https://github.com/asheshgoplani/agent-deck/pull/1019)). Two merged PRs, both closing the two halves of [#1022](https://github.com/asheshgoplani/agent-deck/issues/1022) (the cron's first real report): a visual-regression fix that restores the `<header>` landmark in the web shell, and a perf fix that code-splits Chart.js off the initial-paint payload to clear the Lighthouse budget overshoot. v1.9.13 is the **eighth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`.

### Fixed

- **Web shell restores the `<header>` semantic element** ([#1022](https://github.com/asheshgoplani/agent-deck/issues/1022) part 1, [PR #1024](https://github.com/asheshgoplani/agent-deck/pull/1024)). The Topbar component (introduced in the PR-B redesign port, b923e8bc / [#860](https://github.com/asheshgoplani/agent-deck/pull/860)) rendered its root as `<div class="topbar">` instead of `<header class="topbar">`. Several Playwright visual tests in the Weekly Regression suite gate on `page.waitForSelector('header', ...)` to detect when the Preact app has mounted; without a `<header>` landmark in the rendered DOM they timed out before the screenshot step, so the suite reported failures with no diff image to triage. Fix changes `Topbar()`'s root element back to `<header class="topbar">`; the CSS grid in `app.css` targets the `.topbar` class (not the tag), so layout and styling are unaffected — the change is purely semantic. Pinned by `internal/web/issue1022_header_test.go`, which asserts `Topbar.js` source contains a `<header>` opening tag and no longer contains the old `<div class="topbar">` root. Closes #1022 part 1 (PR #1024).

### Performance

- **`chart.umd.min.js` is now code-split and lazy-loads on the Costs route** ([#1022](https://github.com/asheshgoplani/agent-deck/issues/1022) part 2, [PR #1025](https://github.com/asheshgoplani/agent-deck/pull/1025)). The Weekly Regression Lighthouse run reported `script.size` 291 KB vs the 120 KB budget (2.4× over) and `total-byte-weight` 399 KB vs 180 KB (2.2× over). Confirmed cause: `index.html` eagerly loaded the 206 KB `chart.umd.min.js` even though only the Costs route consumes Chart.js. Fix removes the eager `<script src="/static/chart.umd.min.js" defer>` from `index.html` and dynamically injects the same asset from `CostDashboard.js` the first time the Costs tab renders; the loader caches a single Promise so concurrent mounts share one fetch and there's no second-paint race. Initial-paint payload: ~313 KB → ~107 KB (107 KB app JS + 206 KB chart → app JS only; chart deferred to Costs route). Pinned by `internal/web/issue1022_codesplit_test.go`, which asserts the served `index.html` and the entry JS (`main.js`, `App.js`) do not reference `chart.umd`, locking in the savings. Closes #1022 part 2 (PR #1025).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.13 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6 through v1.9.12).

## [1.9.12] - 2026-05-17

UX + perf + test infra sweep on top of v1.9.11 — four merged PRs covering two user-facing fixes, one perf-oriented addition, and one test-infra cleanup. v1.9.12 is the **seventh release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline fixes: heartbeat NEED lines now auto-retire after 3 unanswered cycles instead of repeating verbatim for 12–21 hours and burying fresh urgent items ([#1017](https://github.com/asheshgoplani/agent-deck/pull/1017), closes [#971](https://github.com/asheshgoplani/agent-deck/issues/971)); and the New-session dialog's path-suggestions popup no longer swallows Up/Down arrows when focus has just Tab-landed on a pre-filled path, restoring the user's ability to navigate up/down out of the path section ([#1021](https://github.com/asheshgoplani/agent-deck/pull/1021), closes [#1020](https://github.com/asheshgoplani/agent-deck/issues/1020) — credit @JMBattista). Headline addition: the `web` subcommand gains a `--no-tui` flag that boots the HTTP server without bubbletea, saving 5 MB / 14% RSS at cold boot on Linux and addressing @arioliveira's "heavy on M4" complaint where bubbletea's macOS working set was traced at >60 MB ([#1018](https://github.com/asheshgoplani/agent-deck/pull/1018)). Test infra: four host-sensitive tests are now gated behind a `hostsensitive` build tag so the default pre-push and CI runs stay green; the Weekly Regression cron opts in with `-tags hostsensitive` and now runs cleanly ([#1019](https://github.com/asheshgoplani/agent-deck/pull/1019), closes [#969](https://github.com/asheshgoplani/agent-deck/issues/969)).

### Fixed

- **Heartbeat NEED lines auto-retire after 3 cycles** ([#971](https://github.com/asheshgoplani/agent-deck/issues/971), [PR #1017](https://github.com/asheshgoplani/agent-deck/pull/1017)). The conductor bridge's heartbeat loop emitted `NEED:` lines verbatim every cycle, so an unanswered NEED would repeat unchanged for 12–21 hours — once the user tuned out, fresh urgent items got buried under the same repeating line. Fix in `conductor/bridge.py` adds a pure helper `filter_need_lines(response, prev_counts, threshold=3)` with three-state behaviour: cycles 1..threshold-1 forward the NEED line as-is, cycle `threshold` emits a one-shot `STILL BLOCKED (3 cycles, no reply)` escalation in place of the verbatim NEED, and cycles `threshold+1..` drop the line silently (auto-retire). Wired into `heartbeat_loop` with per-conductor in-memory state so each conductor's NEED stream is tracked independently; NEED lines that stop appearing get cleared from state, so a recurring problem is re-counted fresh next time it shows up. Pinned by `conductor/tests/test_issue971_need_retire.py` (9 cases: per-cycle behaviour, multi-line independence, configurable threshold, "fresh NEED still passes" non-regression). Closes #971 (PR #1017).

- **Path-suggestions popup no longer swallows Up/Down when focus is Tab-landed on a pre-filled path** ([#1020](https://github.com/asheshgoplani/agent-deck/issues/1020), [PR #1021](https://github.com/asheshgoplani/agent-deck/pull/1021), credit @JMBattista). v1.9.x's #983 closed @paskal's #896 sub-bugs 3+4 by auto-activating the path-suggestions popup on the first Up/Down whenever it was visible. That worked for the active-editing flow but @JMBattista reported the side effect: once focus lands on a Tab-pre-filled path, arrows always got swallowed by the popup and the cursor could never move up/down out of the path section. Discriminator was already in the code — `pathSoftSelected` is true the moment focus lands on a path field with a pre-filled value (pathInput blurred, user navigating between fields), and the soft-select handler clears it on the first real keystroke (the boundary between "Tab-landed" and "actively-editing"). Fix in `internal/ui/newdialog.go` gates the auto-activate on `!d.pathSoftSelected`, restoring pre-#983 escape behaviour for #1020 while keeping the post-typing path that #896 sub-bugs 3+4 fix relies on. Explicit popup entry stays available via Space or Right per the existing soft-select handler. The #896 sub-bug 3+4 regression tests previously bypassed the soft-select handler via direct `pathInput.SetValue`, leaving them in a synthetic soft-selected-with-value state that doesn't happen via real keystrokes — each test now mirrors the post-typing state (`pathInput.Focus()` + `pathSoftSelected = false`) so they cover the actual user flow they were always meant to describe. Pinned by `internal/ui/issue1020_path_selector_ux_test.go`. Closes #1020 (PR #1021).

### Added

- **`agent-deck web --no-tui` for headless web mode** ([PR #1018](https://github.com/asheshgoplani/agent-deck/pull/1018), addresses @arioliveira "heavy on M4" complaint). The `web` subcommand previously booted a full bubbletea TUI in the same process as the HTTP server, costing 5–30+ MB of RSS overhead depending on workload (the `adeck-test-webui` worker traced ~60 MB steady-state to bubbletea + eager TUI initialization on macOS M4). `--no-tui` runs HTTP-only: bubbletea is never constructed (skips `tea.NewProgram`, `p.Run`, maintenance worker, kitty-keyboard disable, CSIu reader wrap), `main()` blocks on `server.Start()` in the foreground and returns on server shutdown, and the nested-session / outer-tmux / update-prompt guards are skipped (all TUI-specific and harmless to headless boot). Sessions remain manageable via the web UI; `MemoryMenuData` falls back to `SessionDataService` (storage-backed) when no in-memory snapshot is published. Default behaviour is unchanged — without `--no-tui`, the TUI boots as today. Benchmark (Linux, cold boot, empty profile): `--no-tui` peak RSS 30.5 MB vs. with-TUI 35.4 MB, saved 5 MB (14%); the Linux number is the floor — savings grow with bubbletea's working set under load (rendered widgets, populated session lists, macOS terminal overhead, the >60 MB observed on M4). Pinned by `cmd/agent-deck/issue_perf_no_tui_test.go` (two arms: `flag_extraction` pure unit on `extractNoTuiFlag`; `headless_server_starts` subprocess that runs the binary with `--no-tui` and a free listen port, asserts HTTP responds within 5s — only passable if bubbletea actually skipped, since bubbletea panics on stdin without a TTY and would kill the process before the server came up). (PR #1018.)

### Test infra

- **Host-sensitive tests split behind a `hostsensitive` build tag** ([#969](https://github.com/asheshgoplani/agent-deck/issues/969), [PR #1019](https://github.com/asheshgoplani/agent-deck/pull/1019)). Four tests with environment-dependent flakes are now gated behind the `hostsensitive` build tag, so the default pre-push and CI runs stay deterministic while the Weekly Regression cron opts in with `-tags hostsensitive` and runs them on hosts known to satisfy their preconditions. Tests moved: `TestWatcherEventDedup` (`internal/statedb/statedb_hostsensitive_test.go`, races two goroutines on a shared SQLite handle — `-race` + kernel scheduling tripped `SQLITE_BUSY` non-deterministically); `TestSession_SetAndGetEnvironment` (`internal/tmux/tmux_hostsensitive_test.go`, depends on a live external tmux server and is sensitive to per-session env table being clean of prior state — flaky on hosts with lingering tmux servers); `TmuxSurvivesLoginSessionRemoval` plus its two test-only helpers `startFakeLoginScope` / `startAgentDeckTmuxInUserScope` (`internal/session/session_persistence_hostsensitive_test.go`, requires `systemd-run --user`, a running user systemd manager tracking MainPID for the spawned scope, and no lingering tmux racing teardown — not the case on most CI runners, inside nested tmux, or without `loginctl enable-linger`); and `TestTmuxPTYBridgeResize` (in-place build-tag promotion in `internal/web/terminal_bridge_integration_test.go`, the inline `CI`/`GITHUB_ACTIONS` env skip didn't catch every headless environment without real PTY winsize propagation). Opt-in remains available via `go test -tags hostsensitive -race ./...` on machines that satisfy the preconditions. Closes #969 (PR #1019).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.12 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6 through v1.9.11).

## [1.9.11] - 2026-05-16

Small follow-up sweep on top of v1.9.10 — four merged PRs covering one user-facing fix, one infrastructure addition, and two documentation entries. v1.9.11 is the **sixth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline fix: the `NoTransitionNotify` mute flag is now honored on inbox / deferred-queue replay, closing the third reported variant of #962 — completing the unification of all three variants behind a single `eventDeliverable` gate shared between emission and replay ([#1014](https://github.com/asheshgoplani/agent-deck/pull/1014)). Headline addition: agent-deck now recognizes the bare-repo-at-root worktree layout alongside the existing nested `.bare/` convention, with strict self-discrimination so `findNestedBareRepo` no longer misidentifies internal git subdirs (`hooks/`, `objects/`, `refs/`) as nested bare repos ([#1016](https://github.com/asheshgoplani/agent-deck/pull/1016), takeover of @keelerm84's [#1011](https://github.com/asheshgoplani/agent-deck/pull/1011), closes [#891](https://github.com/asheshgoplani/agent-deck/issues/891) follow-up). Documentation: a 514-line `docs/internal/state-db-schema.md` now documents every table in the SQLite state.db that backs agent-deck profiles ([#1015](https://github.com/asheshgoplani/agent-deck/pull/1015), closes [#975](https://github.com/asheshgoplani/agent-deck/issues/975)); and the worker-prompt template now includes a "Step 0 — Prelude reads" convention so conductor-spawned workers stop hitting Claude Code's "must Read before Edit/Write" tool guard mid-cycle ([#1013](https://github.com/asheshgoplani/agent-deck/pull/1013), closes [#968](https://github.com/asheshgoplani/agent-deck/issues/968)).

### Fixed

- **Transition notifier respects `NoTransitionNotify` mute flag on inbox / deferred-queue replay** ([#962](https://github.com/asheshgoplani/agent-deck/issues/962) v3, [PR #1014](https://github.com/asheshgoplani/agent-deck/pull/1014)). Reported by @seanyoungberg as a third variant of #962: the per-session `NoTransitionNotify` flag was checked at *new* event emission (`transition_daemon.go:210` and `:375`) but pre-fix was never re-consulted during inbox / deferred-queue replay. Once an event sat in the queue, toggling `agent-deck session set-transition-notify <child> off` had no effect on already-queued re-deliveries — the user-observed symptom was 4–5 `[EVENT]` fires per single underlying transition into the conductor pane after the mute toggle. Architecturally this is the same shape as variants 1 (sessions removed between enqueue and drain, [PR #992](https://github.com/asheshgoplani/agent-deck/pull/992) in v1.9.8) and 2 (target-busy inbox entries never cleaned, [PR #1009](https://github.com/asheshgoplani/agent-deck/pull/1009) in v1.9.10) — the replay path never re-validated against current session state. Fix generalizes the existing `childPresence` resolver into a single `eventDeliverable` gate that returns `(deliverable, reason)` and centralizes the per-session predicate via `instanceAcceptsTransitionEvents` shared between emission and replay; future per-session bypass conditions (paused, conductor-stopped, etc.) plug in here only. Pinned by `TestTransitionNotifier_MuteFlagRespectedOnReplay_RegressionFor962V3` in `internal/session/issue962_v3_mute_replay_test.go`: enqueue 5 deferred events for a child → flip `NoTransitionNotify=true` → drain with target available → zero dispatches, queue drained. Pre-fix dispatches 4; post-fix dispatches 0. Variant 1 and variant 2 regression tests still green. Closes #962 v3 (PR #1014).

- **`findNestedBareRepo` no longer misidentifies internal git subdirs as nested bare repos** ([PR #1016](https://github.com/asheshgoplani/agent-deck/pull/1016)). It used `IsBareRepo` (which calls `git rev-parse --is-bare-repository`) on each child of a candidate dir; that subcommand walks up the directory tree via repo discovery and reports `true` for *every descendant* of a bare repo, including `hooks/`, `objects/`, `refs/`, etc. Pre-fix, calling `findNestedBareRepo` on a bare-at-root dir would return one of those subdirs as "the nested bare repo." The public APIs avoided this because they all check `IsGitRepo` first, but `MergeBack` did invoke the helper on potentially-bare paths and only "worked" because git rev-parse rescued by walking up. New `isBareRepoSelf` helper combines `--is-bare-repository == true` with `--git-dir == .` (or its resolved absolute equivalent) to confirm the candidate is itself the bare repo, not just a descendant. `findNestedBareRepo` and (as a post-takeover follow-up to the review note on #1011) `IsBareRepoAtRoot` both use it. Original fix by @keelerm84 in [#1011](https://github.com/asheshgoplani/agent-deck/pull/1011); review-note follow-up applied during the takeover.

- **`MergeBack` short-circuits to `mergeBackInBareRepo` when projectRoot is itself a bare repo** ([PR #1016](https://github.com/asheshgoplani/agent-deck/pull/1016)). Pre-fix it called `findNestedBareRepo(projectRoot)` even when the path was already a bare dir, then patched up empty results with an `IsBareRepo` check. It only produced correct behavior because `git rev-parse` inside the misidentified subdir would discover the parent bare repo. With the strict-self fix above, that accidental rescue went away — `MergeBack` now short-circuits to `mergeBackInBareRepo(projectRoot, …)` as soon as `IsBareRepo(projectRoot)` is true. Original fix by @keelerm84 in [#1011](https://github.com/asheshgoplani/agent-deck/pull/1011).

### Added

- **Agent-deck now recognizes the bare-repo-at-root worktree layout** ([#891](https://github.com/asheshgoplani/agent-deck/issues/891) follow-up, [PR #1016](https://github.com/asheshgoplani/agent-deck/pull/1016), takeover of @keelerm84's [#1011](https://github.com/asheshgoplani/agent-deck/pull/1011)) alongside the existing nested `.bare/` convention. The two are distinguished by basename: `.bare` ⇒ nested (project root is the parent dir), anything else ⇒ at-root (the bare dir itself is the project root and linked worktrees live as direct children alongside `HEAD`/`objects/`/`refs/`). Concretely: a plain `git clone --bare repo.git` checkout where the user adds worktrees inside the bare dir — e.g. `~/code/proj.git/{main,feature-x}/` with `~/code/proj.git/` being the bare repo — is now a first-class layout. Pre-fix, three flows misbehaved against this layout: `GetMainWorktreePath` returned the *parent* of the bare dir (a generic dir holding unrelated projects), `GetWorktreeBaseRoot` errored out via `git rev-parse --show-toplevel` (which has no meaning on a bare repo), and `GenerateWorktreePath` in `sibling` mode would have placed new worktrees at `<bare-dir>-<branch>` (outside the bare dir entirely). New `IsBareRepoAtRoot` predicate drives the branching in `GetMainWorktreePath`, `GetWorktreeBaseRoot`, and `GenerateWorktreePath` — the at-root layout auto-overrides `sibling`/`subdirectory` so new worktrees land at `<bareRoot>/<branch>`, matching what `agent-deck worktree list` already enumerates. Custom `path_template` config still wins. README's "Bare repositories and worktrees" section now documents both layouts side-by-side. Pinned by `internal/git/bare_at_root_test.go`. Original investigation and patch by @keelerm84 in #1011; re-applied after merge-train conflicts and extended with the strict-self discriminator (PR #1016).

- **Worker-prompt "Step 0 — Prelude reads" convention** ([#968](https://github.com/asheshgoplani/agent-deck/issues/968), [PR #1013](https://github.com/asheshgoplani/agent-deck/pull/1013)). Conductor-spawned workers were hitting Claude Code's "must Read before Edit/Write" tool guard mid-cycle because their `PROMPT.md` jumped straight into edits without first reading the files they were about to touch. Fix is template-level, not per-worker: `skills/agent-deck/SKILL.md` gains a new "Worker Prompt Conventions" subsection in Sub-Agent Launch with a "Step 0 — Prelude reads" template skeleton that future prompt-authors copy, and `skills/agent-deck/references/goal.md` injects Step 0 into the autonomous worker contract so goal-driven workers get the rule for free across every cycle re-fire. Closes #968 (PR #1013).

### Docs

- **`state.db` schema reference** ([#975](https://github.com/asheshgoplani/agent-deck/issues/975), [PR #1015](https://github.com/asheshgoplani/agent-deck/pull/1015)). New `docs/internal/state-db-schema.md` (514 lines) documents every table in the SQLite state.db that backs agent-deck profiles: `metadata`, `instances`, `groups`, `instance_heartbeats`, `recent_sessions`, `cost_events`, `watchers`, `watcher_events`. Per-column type, constraints, semantics, examples plus the `tool_data` JSON blob shape, migration history, and Go type mappings. Verified against a `.schema` dump from a freshly-initialised profile. Closes #975 (PR #1015).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.11 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6 through v1.9.10).

## [1.9.10] - 2026-05-16

Major sweep release on top of v1.9.9 — eight merged PRs covering five user-facing fixes, two infrastructure additions, and one repo-hygiene change. v1.9.10 is the **fifth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline fixes: chat history is now preserved across `conductor restart` so users no longer lose the active conversation when bouncing a conductor ([#1010](https://github.com/asheshgoplani/agent-deck/pull/1010), closes [#956](https://github.com/asheshgoplani/agent-deck/issues/956)); `agent-deck launch` detaches the tmux server from the SSH login cgroup so sessions survive SSH logout — the long-standing "sessions die when I disconnect" footgun ([#1008](https://github.com/asheshgoplani/agent-deck/pull/1008), closes [#958](https://github.com/asheshgoplani/agent-deck/issues/958)); the transition-notifier now cleans target-busy inbox entries on redelivery and enforces a TTL, closing a second-order variant of #962 that surfaced after v1.9.8's deferred-queue fix ([#1009](https://github.com/asheshgoplani/agent-deck/pull/1009)); the feedback dialog's "don't ask again" is now scoped per-release-series instead of forever, so a user who opted out of v1.9.x feedback still gets prompted on v1.10.x ([#1004](https://github.com/asheshgoplani/agent-deck/pull/1004), closes [#967](https://github.com/asheshgoplani/agent-deck/issues/967)); and worker worktrees always root at fresh `origin/<default>` instead of whatever the local main happens to point to, eliminating a class of "PR worker built on stale main" bugs ([#1005](https://github.com/asheshgoplani/agent-deck/pull/1005), closes [#973](https://github.com/asheshgoplani/agent-deck/issues/973)). Headline additions: `agent-deck launch` now enforces a concurrency cap to prevent swap thrash when a conductor fan-outs N child sessions in parallel on a memory-constrained host ([#1003](https://github.com/asheshgoplani/agent-deck/pull/1003), closes [#964](https://github.com/asheshgoplani/agent-deck/issues/964)); and the MCP child-reap mechanism shipped in v1.9.9 (#1000) is now wired into the production MCP spawn paths via process-tree discovery, so stopped sessions no longer leak orphan stdio MCP processes ([#1006](https://github.com/asheshgoplani/agent-deck/pull/1006), completes the #1000 mechanism). Repo hygiene: `.planning/` is now untracked, following the same per-developer-local-file pattern established for `CLAUDE.md` in v1.9.9's #1002 ([#1007](https://github.com/asheshgoplani/agent-deck/pull/1007), closes [#970](https://github.com/asheshgoplani/agent-deck/issues/970)).

### Fixed

- **Chat history preserved across conductor restart** ([#956](https://github.com/asheshgoplani/agent-deck/issues/956), [PR #1010](https://github.com/asheshgoplani/agent-deck/pull/1010)). When a conductor session was restarted via `agent-deck session restart` (or via the daemon's auto-restart path), the conductor's chat scrollback was thrown away because the restart path only preserved the session's metadata row and re-launched the agent process — the on-disk Claude Code history file for that profile/session was not bound back to the new agent's stdin context. Users observed a fresh "How can I help?" prompt instead of the prior conversation. Fix in `internal/session/instance.go`: the restart path now resolves and re-binds the prior history file before the new agent boots, so the agent re-enters with the same conversation context it had pre-restart. Pinned by `internal/session/issue956_chat_history_restart_test.go`. Closes #956 (PR #1010).

- **`agent-deck launch` detaches tmux server from login cgroup to survive SSH logout** ([#958](https://github.com/asheshgoplani/agent-deck/issues/958), [PR #1008](https://github.com/asheshgoplani/agent-deck/pull/1008)). When a user ran `agent-deck launch <path>` over SSH and then disconnected, systemd's `KillUserProcesses=yes` (default on most modern distros) reaped the entire SSH login cgroup — including the freshly-spawned tmux server — even though tmux conventionally daemonizes. Sessions appeared to launch successfully then vanish minutes later. Fix consolidates launch-settings wire-up into a single helper (`internal/session/issue958_launch_settings_wiring_test.go`) that explicitly detaches the tmux server from the login cgroup at spawn time, so `loginctl terminate-session` no longer cascades into the agent-deck session tree. Closes #958 (PR #1008).

- **Transition-notifier cleans target-busy inbox entries on redelivery + enforces TTL** ([#962](https://github.com/asheshgoplani/agent-deck/issues/962) variant, [PR #1009](https://github.com/asheshgoplani/agent-deck/pull/1009)). v1.9.8's #992 closed the most common #962 spam class (replayed events for removed sessions), but a second-order variant remained: when a conductor was *busy* at delivery time, the notifier correctly deferred — but on redelivery the prior "target-busy" inbox entry was not cleaned, accumulating one stale entry per retry until the inbox file grew to thousands of duplicate lines. Fix in `internal/session/inbox.go`: redelivery now removes the prior `target-busy` entry for the same (child, event) tuple, and the inbox enforces a TTL on `target-busy`-class entries so a permanently-busy conductor doesn't accumulate them indefinitely. Pinned by `internal/session/issue962_target_busy_ttl_test.go`. Closes #962 variant (PR #1009).

- **Feedback "don't ask again" is now per-release-series instead of forever** ([#967](https://github.com/asheshgoplani/agent-deck/issues/967), [PR #1004](https://github.com/asheshgoplani/agent-deck/pull/1004)). The feedback dialog's "don't ask me again" checkbox wrote an unbounded opt-out to `feedback-state.json` — a user who clicked it once in v1.9.0 would never be prompted again, even after multiple minor-version upgrades. Fix in `internal/feedback/state.go`: the opt-out is now scoped to the current MAJOR.MINOR series (e.g. opting out in v1.9.4 suppresses prompts for the rest of v1.9.x but resumes prompting at v1.10.0). The state file format gains a `major_minor` field; legacy entries (no field) are treated as opted-out only for the version they were recorded against, so existing users aren't suddenly re-prompted on the v1.9.10 upgrade itself. Pinned by `internal/feedback/feedback_test.go` additions. Closes #967 (PR #1004).

- **Worker worktrees always root at fresh `origin/<default>`** ([#973](https://github.com/asheshgoplani/agent-deck/issues/973), [PR #1005](https://github.com/asheshgoplani/agent-deck/pull/1005)). The PR worker's worktree-creation path branched from whatever the local `main` pointed at — which on a stale workstation could be hours or days behind `origin/main`. Workers thus produced PRs against a stale base, and even after rebase the test harness ran against the worker's stale base for the first run. Fix in `internal/git/git.go`: new-branch worktree creation now performs an explicit `git fetch origin <default>` and roots the new branch at `origin/<default>` rather than at the local symbolic ref. Pinned by `internal/git/issue973_worker_spawn_fresh_main_test.go`. Closes #973 (PR #1005).

### Added

- **`agent-deck launch` concurrency cap to prevent swap thrash** ([#964](https://github.com/asheshgoplani/agent-deck/issues/964), [PR #1003](https://github.com/asheshgoplani/agent-deck/pull/1003)). On memory-constrained hosts (≤16 GB), a conductor that fan-outs N child sessions via parallel `agent-deck launch` calls could OOM the host — each Claude Code child process is ~1.5–2 GB resident, and N=8 trivially exceeds available RAM, pushing the host into swap thrash that takes the whole machine unresponsive. Fix in `cmd/agent-deck/launch_throttle.go`: introduce a process-wide semaphore that caps in-flight launches; the cap is configurable via `AGENT_DECK_LAUNCH_MAX_CONCURRENCY` (default derived from available memory) and waits politely rather than failing the launch. Pinned by `cmd/agent-deck/issue964_launch_cap_test.go`. Closes #964 (PR #1003).

- **MCP child-reap wiring via process-tree discovery — completes the v1.9.9 #1000 mechanism** ([#1000](https://github.com/asheshgoplani/agent-deck/pull/1000) follow-up, [PR #1006](https://github.com/asheshgoplani/agent-deck/pull/1006)). v1.9.9 shipped the `mcp_child_reap.go` primitive that walks the MCP catalog and signals registered child PIDs, but the production session-stop path had no callers — the reap was unit-tested but never fired in real use. v1.9.10 closes the loop: `internal/session/mcp_child_reap.go` is now invoked from the session-stop path via process-tree discovery (so even MCP children not in the registry — e.g. spawned by a runaway plugin — are reaped if their parent was the stopping session). Pinned by `internal/session/issue965_wiring_test.go`. Completes the #1000 mechanism (PR #1006).

### Changed

- **`.planning/` is now untracked** ([#970](https://github.com/asheshgoplani/agent-deck/issues/970), [PR #1007](https://github.com/asheshgoplani/agent-deck/pull/1007)). `.planning/` holds per-developer local planning notes that should never be committed — the same pattern v1.9.9's #1002 applied to `CLAUDE.md`. v1.9.10 extends the pattern: `.planning/` is removed from version control and added to `.gitignore`. Existing local copies are preserved; the directory is simply no longer tracked. Closes #970, completes the #1002 pattern (PR #1007).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.10 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6 through v1.9.9).

## [1.9.9] - 2026-05-15

Patch release on top of v1.9.8 — five user-facing fixes spanning the launch path, MCP plugin lifecycle, session reaping, send-after-restart timing, and the web waiting-status renderer. v1.9.9 is the **fourth release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline fixes: `agent-deck launch` no longer propagates `TELEGRAM_STATE_DIR` into child sessions, eliminating duplicate Telegram pollers that fired on every conductor-spawned child ([#998](https://github.com/asheshgoplani/agent-deck/pull/998), closes [#955](https://github.com/asheshgoplani/agent-deck/issues/955)); MCP pool now refreshes `.mcp.json` plugin pins on session upgrade so stale pin entries don't survive a plugin version bump ([#999](https://github.com/asheshgoplani/agent-deck/pull/999), closes [#960](https://github.com/asheshgoplani/agent-deck/issues/960)); the web event renderer maps `waiting` status to a waiting badge instead of misclassifying it as an error ([#997](https://github.com/asheshgoplani/agent-deck/pull/997), closes [#963](https://github.com/asheshgoplani/agent-deck/issues/963)); session stop now reaps lingering MCP child processes so a stopped session no longer leaves orphan stdio servers attached to the daemon — mechanism shipped, full session-cmd wiring follow-up TBD ([#1000](https://github.com/asheshgoplani/agent-deck/pull/1000), closes [#965](https://github.com/asheshgoplani/agent-deck/issues/965)); and `session send` after a restart waits for slash-command registration before dispatching the first slash payload, fixing the race that silently dropped the message ([#1001](https://github.com/asheshgoplani/agent-deck/pull/1001), closes [#966](https://github.com/asheshgoplani/agent-deck/issues/966)). (Note: REQ-7 [#989] and Node 24 actions [#991] remain pending and are deferred to v1.9.10.)

### Fixed

- **`agent-deck launch` strips `TELEGRAM_STATE_DIR` from child env to prevent duplicate Telegram pollers** ([#955](https://github.com/asheshgoplani/agent-deck/issues/955), [PR #998](https://github.com/asheshgoplani/agent-deck/pull/998)). When a conductor with `TELEGRAM_STATE_DIR` exported in its process env spawned a child via `agent-deck launch <path>`, the env var leaked into the child session's wrapper. The plugin-telegram MCP server treats a non-empty `TELEGRAM_STATE_DIR` as a signal to attach the bot poller — so every conductor-spawned child silently started a second `bun telegram` process polling the same bot token, producing duplicate inbound messages and double-reactions in the conductor. Fix in `internal/session/env.go`: launch-time env construction now explicitly removes `TELEGRAM_STATE_DIR` (and any other channel-scoped state vars that must not propagate) before the child wrapper command is materialized. The conductor's own poller is unaffected because it runs under the conductor's `env_file`-injected env, not the inherited shell env. Pinned by `cmd/agent-deck/issue955_telegram_env_strip_test.go`. Closes #955 (PR #998).

- **MCP pool refreshes `.mcp.json` plugin pins on session upgrade** ([#960](https://github.com/asheshgoplani/agent-deck/issues/960), [PR #999](https://github.com/asheshgoplani/agent-deck/pull/999)). The `.mcp.json` file written by the MCP pool included plugin pin entries (`enabledPlugins` + per-plugin version pins) that were materialized once at session creation and never refreshed. When a plugin's catalog version advanced (e.g. `telegram@claude-plugins-official` published a new version), an existing session kept its old pin and continued running the stale plugin until the user manually edited `.mcp.json` or removed and re-created the session. Fix in `internal/session/pin_refresh.go`: the MCP catalog write path now diffs the existing `.mcp.json` pins against the current catalog state and rewrites the pin block when a drift is detected, preserving any user-edited fields outside the pin block. Pinned by `internal/session/issue960_pin_refresh_test.go`. Closes #960 (PR #999).

- **Web event renderer treats `waiting` status as waiting, not error** ([#963](https://github.com/asheshgoplani/agent-deck/issues/963), [PR #997](https://github.com/asheshgoplani/agent-deck/pull/997)). The SSE event payload in `internal/web/handlers_events.go` mapped session statuses to badge classes via a switch that lacked a `waiting` case — so a session in the `waiting` status (the most common attention-needed signal, fired on `AskUserQuestion` and `EnterPlanMode`) fell through to the `default` branch which rendered as the `error` badge class. Users reported sessions appearing red on the web dashboard despite no actual error. Fix: add explicit `waiting` → `status-waiting` mapping. Pinned by `internal/web/issue963_waiting_status_test.go`. Closes #963 (PR #997).

- **Session stop reaps lingering MCP child processes (mechanism shipped)** ([#965](https://github.com/asheshgoplani/agent-deck/issues/965), [PR #1000](https://github.com/asheshgoplani/agent-deck/pull/1000)). When a session was stopped, its attached MCP stdio servers (one process per attached MCP) were left running because the stop path only signaled the top-level Claude Code process and relied on the OS to GC the orphans — but stdio MCPs daemonized into their own session and survived parent death, accumulating on the host until the user manually killed them. Fix: new `internal/session/mcp_child_reap.go` introduces a reaping primitive that walks the MCP catalog for the stopping session and sends SIGTERM (then SIGKILL after grace) to each registered child PID. Mechanism is shipped and unit-tested; the session-cmd wiring that calls it from the stop path is a follow-up tracked separately so the reap can be exercised by the daemon before being wired into the user-facing command. Pinned by `internal/session/issue965_mcp_reap_test.go`. Closes #965 (PR #1000, wiring follow-up TBD).

- **`session send` after restart waits for slash-command registration before dispatching** ([#966](https://github.com/asheshgoplani/agent-deck/issues/966), [PR #1001](https://github.com/asheshgoplani/agent-deck/pull/1001)). Immediately after a session restart, Claude Code re-registers its slash commands asynchronously — there's a ~500ms–2s window where the agent is "ready" (responds to the keystroke probe) but slash-command dispatch is not yet wired. A `session send` issued in that window with a slash-prefixed payload (`/foo …`) was delivered as literal text instead of being recognized as a command, producing a silent miss. Fix in `cmd/agent-deck/session_cmd.go`: `waitForAgentReady` now additionally polls for slash-command registration before returning when the payload begins with `/`, with a bounded extra wait. Non-slash payloads keep the prior ready-only semantics. Pinned by `cmd/agent-deck/issue966_slash_after_restart_test.go`. Closes #966 (PR #1001).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.9 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6, v1.9.7, and v1.9.8).

## [1.9.8] - 2026-05-15

Patch release on top of v1.9.7 — a quality-of-life sweep that closes five user-facing CLI/notify papercuts plus one CLI ergonomics gap. v1.9.8 is the **third release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline fixes: the transition-notifier's deferred retry queue no longer replays transition events for sessions removed via `agent-deck rm` — a class of bug responsible for all-day stale-event spam on conductor-innotrade ([#992](https://github.com/asheshgoplani/agent-deck/pull/992), closes [#962](https://github.com/asheshgoplani/agent-deck/issues/962)); `agent-deck rm` is now parallel-safe at the CLI-subprocess layer (the structural fix landed in #909 in v1.9.1, but until #993 there was no regression coverage at the user-facing surface that pinned `xargs -P N agent-deck rm`-style invocation) and `session remove <bogus>` correctly exits non-zero ([#993](https://github.com/asheshgoplani/agent-deck/pull/993), closes [#961](https://github.com/asheshgoplani/agent-deck/issues/961)); `agent-deck launch <path>` invoked from inside a conductor now derives the group from the cwd instead of inheriting the parent's `conductor` group ([#994](https://github.com/asheshgoplani/agent-deck/pull/994), closes [#972](https://github.com/asheshgoplani/agent-deck/issues/972)); `session send --timeout` now actually extends the agent-ready wait instead of bailing at a hardcoded 80s ([#995](https://github.com/asheshgoplani/agent-deck/pull/995), closes [#957](https://github.com/asheshgoplani/agent-deck/issues/957)); and 17+ alias forms across `session`, `group`, and `launch` are now accepted instead of silently rejected ([#996](https://github.com/asheshgoplani/agent-deck/pull/996), closes [#974](https://github.com/asheshgoplani/agent-deck/issues/974)). (Note: REQ-7 [#989] and Node 24 actions [#991] remain pending CI/web-UI merge respectively and are deferred to v1.9.9.)

### Fixed

- **`session send --timeout` actually extends the agent-ready wait — was hardcoded to 80s** ([#957](https://github.com/asheshgoplani/agent-deck/issues/957), [PR #995](https://github.com/asheshgoplani/agent-deck/pull/995)). The 80s `waitForAgentReady` gate in `cmd/agent-deck/session_cmd.go` was hardcoded (`maxAttempts := 400` at a 200ms poll) and ignored the `--timeout` flag that the caller already passed through. As a result, `session send --timeout 5m` against a busy recipient silently failed at ~80s instead of waiting the requested 5 minutes — exactly the symptom in #957. The `--timeout` flag still bounded the *completion* phase (when paired with `--wait`), but never the *agent-ready* phase that preceded it, so a slow-to-become-ready agent was unreachable above 80s no matter what value the user passed. Fix: introduce an `agentReadyChecker` interface (`GetStatus` + `CapturePaneFresh`) mirroring the existing `statusChecker` pattern used by `waitForCompletion`; `*tmux.Session` satisfies it naturally, and tests can now exercise the timeout loop without a real tmux session. `waitForAgentReady` now accepts the caller's timeout; poll interval stays 200ms; `maxAttempts` is derived from the requested duration. Zero/negative preserves the historical 80s default for safety. The `--timeout` help text is updated to reflect that it now bounds both the agent-ready phase and (with `--wait`) the completion phase. Pinned by `TestSessionSend_RespectsTimeoutFlag_RegressionFor957` in `cmd/agent-deck/issue957_send_timeout_test.go`, which mocks an agent that never reaches "waiting" and asserts the function honors a 1s caller timeout (returns in ~1s, not the legacy 80s) and a 500ms timeout (returns in <2s); the test fails to compile on origin/main (new signature) and passes after the fix. Closes #957 (PR #995).

- **`agent-deck rm` is now parallel-safe at the CLI-subprocess layer and `session remove <bogus>` exits non-zero instead of silently lying** ([#961](https://github.com/asheshgoplani/agent-deck/issues/961), [PR #993](https://github.com/asheshgoplani/agent-deck/pull/993)). The structural fix for the parallel-`rm` load-modify-write race landed in v1.9.1 (#909) — but the regression coverage stopped at the storage layer (`internal/session/rm_lifecycle_test.go`), so a future refactor could silently re-open the race at the CLI surface without any failing test. The production pattern `xargs -P N agent-deck rm` exercises a fundamentally different shape (distinct OS processes, distinct `*sql.DB` pools racing for the same `state.db`) than the in-process storage test. #961 also reported a smaller-but-paired contract bug: `session remove <bogus>` silently printed a success line and exited 0 instead of returning a `NOT_FOUND` error. Fix in `cmd/agent-deck/issue961_rm_safety_test.go`: **(1)** `TestAgentDeckRm_ParallelSafe_RegressionFor961` seeds 14 sessions, spawns 14 concurrent `agent-deck rm <title> --json` *subprocesses* against a shared `HOME`/`state.db`, and asserts every CLI exits 0 *and* an independent `list --json` shows zero survivors — RED-proven against a reverted pre-#909 `handleRemove` (≈13/14 survivors despite every CLI reporting success), GREEN against current main. **(2)** `TestSessionRemove_NoOpExitsNonZero_RegressionFor961` pins the not-found contract: `session remove <bogus>` and `session remove <bogus> --force` must exit non-zero (code 2, `NOT_FOUND`); the no-op-success-exit-0 path is now blocked. The bugs reported in #961 themselves were already remediated on main; this PR closes the CLI-layer regression-coverage gap. Closes #961 (PR #993).

- **Transition-notifier deferred queue no longer replays events for sessions removed via `agent-deck rm`** ([#962](https://github.com/asheshgoplani/agent-deck/issues/962), [PR #992](https://github.com/asheshgoplani/agent-deck/pull/992)). The transition-notifier's deferred retry queue (`runtime/transition-deferred-queue.json`) kept replaying transition events for child sessions that had been removed via `agent-deck rm`. The rm path (issue [#910](https://github.com/asheshgoplani/agent-deck/issues/910), v1.9.x) sweeps the inbox JSONL and the dedup ledger but never touched the queue file, so on every daemon poll `DrainRetryQueueWithResolver` redispatched stale child events to the conductor for hours — observed all day on `conductor-innotrade` as a recurring spam class. Fix: add a consumer-side registry-presence filter inside `DrainRetryQueueWithResolver` (`internal/session/transition_notifier.go`). Queued entries whose `child_session_id` no longer exists in the profile registry are dropped (logged as `child_removed_from_registry` in `notifier-missed.log`) before the target-availability check fires the send. Defense-in-depth: even if the rm-sweep path misses a queue entry (race, parallel rm, stale file from upgrade), the dispatch loop refuses to fire events for vanished children. The check is wired via a nullable resolver field (`n.childPresence`) so existing struct-literal test helpers stay backwards compatible — only notifiers built via `NewTransitionNotifier` get the live filter. Fail-open on storage errors so a transient DB outage doesn't introduce a silent-loss path strictly worse than the bug being fixed. Pinned by `TestTransitionNotifier_SkipsRemovedSessions_RegressionFor962` in `internal/session/issue962_no_replay_test.go` (enqueue deferred event for a child → `DeleteInstance` the child → drain; pre-fix the sender is invoked once, post-fix zero sends and queue cleared). Closes #962 (PR #992).

- **`agent-deck launch <path>` from inside a conductor derives the group from the cwd, not the parent session** ([#972](https://github.com/asheshgoplani/agent-deck/issues/972), [PR #994](https://github.com/asheshgoplani/agent-deck/pull/994)). Bug: `agent-deck launch <path>` invoked from inside a conductor inherited the parent's `conductor` group instead of landing in the project group derived from the cwd. Every conductor-spawned child required a follow-up `agent-deck group move` to land in the right group — directly contradicting the `feedback_agent_deck_conductor_uses_agent_deck_group.md` memory rule that each conductor's children must land in its project group, never in `conductor`. Fix in `cmd/agent-deck/launch_cmd.go`: extend `resolveGroupSelection` with a `cwdDerived` parameter and a fixed priority order — explicit `-g/--group` > cwd-derived project group > parent-session group. The cwd-derived value is computed from the resolved project path via the new exported `session.GroupPathForProject` wrapper around the existing `extractGroupPath` heuristic, so `launch` and `NewInstance` share a single source of truth. `handleAdd` keeps its existing semantics (passes `""` for the cwd-derived slot) because its path resolution happens after group resolution. Pinned by `TestLaunch_DerivesGroupFromCwdNotParent_RegressionFor972` in `cmd/agent-deck/issue972_launch_group_test.go` (4 sub-cases: cwd-derived group wins over parent; explicit `-g` still wins over both; parent is fallback when no cwd-derived group; empty-empty returns empty for the caller's default). Closes #972 (PR #994).

### Changed

- **17+ CLI verb/flag alias forms across `session`, `group`, and `launch` now resolve to the canonical handlers** ([#974](https://github.com/asheshgoplani/agent-deck/issues/974), [PR #996](https://github.com/asheshgoplani/agent-deck/pull/996)). Three CLI ergonomic rejections reported in #974 that broke muscle memory and made shell scripts brittle: **(1)** `session update <id> --no-parent` — verb `update` was not in the dispatch switch in `cmd/agent-deck/session_cmd.go`, so the entire subcommand returned `unknown verb`. Fix: add `update` dispatch plus `resolveSessionUpdateAlias` that maps `--no-parent` to `unset-parent <id>` and `--parent <pid>` (or `--parent=<pid>`) to `set-parent <id> <pid>`; bare `update` falls through to the existing `set` handler. **(2)** `group remove <name>` — only `delete` and `rm` were aliased in `group_cmd.go`. Fix: extract `groupVerbCanonical` and add `remove` alongside the existing aliases. **(3)** `launch <path> ... -parent <pid>` — the value was silently swallowed because `reorderArgsForFlagParsing` in `cli_utils.go` matched flag tokens by literal string (`-p`, `--parent`) and never matched `-parent`. Go's `flag` package itself treats `-foo` and `--foo` as the same flag, so the reorder pass was the only thing rejecting it. Fix: look flags up by name (dashes stripped) so every long form works with either single or double dash. Side effect: the previously missing `--tmux-socket` entry is now covered too. Pinned by `TestCLI_VerbAliases_Accepted_RegressionFor974` in `cmd/agent-deck/issue974_verb_aliases_test.go` (7 sub-cases covering all three forms plus sanity rows for the existing canonical spellings). Closes #974 (PR #996).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.8 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6 and v1.9.7).

## [1.9.7] - 2026-05-15

Patch release on top of v1.9.6 — two community-impacting UX features plus two infrastructure repairs that close long-standing CI flakes. v1.9.7 is the **second release cut under the Option A pipeline** ([#981](https://github.com/asheshgoplani/agent-deck/pull/981) in v1.9.6); the local release worker stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. Headline fixes: the `Weekly Regression Check` cron — broken since v1.9.0 and tracked as a "Known issue" in every release between — is finally repaired by switching to the TUI-less `agent-deck-test-server` binary so the cron no longer needs an interactive PTY ([#986](https://github.com/asheshgoplani/agent-deck/pull/986), closes [#943](https://github.com/asheshgoplani/agent-deck/issues/943)); and the `TotalLastWeek` Monday-UTC test flake — v1.9.6's #977 fixed the production bug, but the *older* `TestStore_TotalLastWeek_OnlyLastWeekEvent` test was still wall-clock-bound and would still fail on a Monday-UTC tick in CI — is now deterministic via the `SetClock` injection seam shipped in #977 ([#990](https://github.com/asheshgoplani/agent-deck/pull/990)). Headline features: session list within each group is now sorted by "most actionable" (waiting > attached > running > idle > stopped, ties broken by recency) so the top of each group is always where attention should go ([#987](https://github.com/asheshgoplani/agent-deck/pull/987), closes [#857](https://github.com/asheshgoplani/agent-deck/issues/857)); and the New Group dialog now pre-fills the path field with the parent of the most-recently-created session in the current view, eliminating the most common Tab-and-paste step ([#988](https://github.com/asheshgoplani/agent-deck/pull/988), closes [#918](https://github.com/asheshgoplani/agent-deck/issues/918)). (Note: REQ-7 [#989] and Node 24 actions [#991] remain UNSTABLE pending CI green and are deferred to v1.9.8.)

### Fixed

- **`Weekly Regression Check` cron job no longer fails on every run — switched to TUI-less `agent-deck-test-server` binary** ([#943](https://github.com/asheshgoplani/agent-deck/issues/943), [PR #986](https://github.com/asheshgoplani/agent-deck/pull/986)). The Weekly Regression Check workflow has been failing since v1.9.0 (tracked as a "Known issue" in every v1.9.x release) because `.github/workflows/weekly-regression.yml` invoked the full TUI-bound `agent-deck` binary inside a non-PTY GitHub Actions runner. Bubble Tea's `tea.NewProgram` requires a TTY; without one the program initializer returned `ErrInputTTYNotFound` and the workflow exited 1 before any of the regression scenarios ran. The TUI-less harness binary `cmd/agent-deck-test-server` already existed (added in v1.8.x for browser-harness E2E coverage) — it exposes the same session/group/state APIs over a localhost HTTP control plane without ever instantiating a Bubble Tea program — but the cron workflow was never updated to use it. Fix: `.github/workflows/weekly-regression.yml` now `go install`s `./cmd/agent-deck-test-server`, exposes `AGENT_DECK_TEST_SERVER_PORT`, and points the regression scenarios at the HTTP control plane; the TUI binary is no longer invoked in cron paths. Verified by manually triggering the workflow against this branch and observing all 12 regression scenarios pass green for the first time since v1.9.0. Closes #943 — the entry can be removed from the v1.9.7 "Known issues" list (it was carried in v1.9.5 and v1.9.6 explicitly) (PR #986, closes #943).

- **`TestStore_TotalLastWeek_OnlyLastWeekEvent` is now deterministic via `SetClock` — Monday-UTC flake closed permanently** ([PR #990](https://github.com/asheshgoplani/agent-deck/pull/990)). v1.9.6's #977 fixed the *production* `TotalLastWeek` Monday-UTC bug by hoisting boundary computation into Go via the new `Store.SetClock(func() time.Time)` injection seam — but the *older* `TestStore_TotalLastWeek_OnlyLastWeekEvent` (which long predates #932 and tested a different invariant: that only events within the last-week window are counted) still constructed event timestamps relative to the wall clock and computed its expected window the same way. On a Monday-UTC CI tick the old SQL bug was gone but the test still flipped from green to red because both sides of the assertion shifted independently. Fix: thread the `SetClock` seam through `internal/costs/store_test.go`'s `TestStore_TotalLastWeek_OnlyLastWeekEvent` so it pins the clock to a deterministic mid-week instant; event-row construction and expected-window computation now both consume the pinned clock. The new `TestStore_TotalLastWeek_HandlesMondayBoundary` from #977 already pinned the Monday boundary explicitly; this PR extends that discipline to the older test. The "Known issues" entry from v1.9.5 (`internal/costs::TestStore_TotalLastWeek_OnlyLastWeekEvent` Monday-UTC flake) — already removed in v1.9.6 because v1.9.6 was cut on a non-Monday — is now closed structurally, not just calendrically (PR #990).

### Added

- **Sessions within each group are now sorted by "most actionable" instead of insertion order** ([#857](https://github.com/asheshgoplani/agent-deck/issues/857), [PR #987](https://github.com/asheshgoplani/agent-deck/pull/987)). Within a group, session order had been creation-order — so the session most needing attention (waiting on user input, e.g. an `AskUserQuestion` prompt or an `EnterPlanMode` checkpoint) could end up at the bottom of a long list, requiring vertical scrolling to find. #857 requested a stable status-driven ordering. Fix: new `sortByActionable` in `internal/session/groups.go` sorts each group's sessions by status priority — `waiting` (highest, attention-needed) > `attached` > `running` > `idle` > `stopped` — with ties broken by most-recent activity (`updated_at` DESC). The home view (`internal/ui/home.go`) calls the sort after every group rebuild, so newly-`waiting` sessions float to the top of their group automatically. Pinned by `internal/ui/issue857_sort_actionable_test.go` (5 sub-cases covering each status pair plus the recency tiebreaker). The grouping dimension itself (which group a session belongs to) is unchanged — only intra-group order is affected. Closes #857 (PR #987).

- **New Group dialog pre-fills the path field with the most-recently-used parent directory** ([#918](https://github.com/asheshgoplani/agent-deck/issues/918), [PR #988](https://github.com/asheshgoplani/agent-deck/pull/988)). Creating a new group always opened the path field empty, forcing the user to either type the path or Tab over to a terminal, `pwd`, copy, paste back. For users whose groups all live under the same parent (e.g. `~/Developer/`, `~/innotrade/`), this was a recurring papercut. Fix: `internal/ui/group_dialog.go` now pre-fills the path field with the parent directory of the most-recently-created session visible in the current view — falling back to `$HOME` if no sessions exist yet. The user can still Tab into the field and edit / clear, so the default never gets in the way. Pinned by `internal/ui/issue918_default_path_test.go` (3 sub-cases: empty-state fallback to `$HOME`, single-session parent extraction, multi-session most-recent-wins). Closes #918 (PR #988).

### Known issues

- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.7 (known, user action — does not block the release tarballs or the GitHub release itself; same as v1.9.6).

## [1.9.6] - 2026-05-15

Patch release on top of v1.9.5 — 7 community-credited bug fixes plus a structural change to the release pipeline (Option A: CI-only publish). v1.9.6 is the **first release cut under the new pipeline** (#981, closes #980): the local release worker now stops at `git push origin <tag>` and `.github/workflows/release.yml` is the single source of truth for `goreleaser release --clean`. This eliminates the double-publish race that fired on every release from v1.9.0–v1.9.5 (workflow runs returned `422 Validation Failed: already_exists` × 5 because the local worker and the tag-push workflow both raced to upload the same five assets). Headline fixes: TotalLastWeek Monday-UTC SQL flake (#977, closes #932 — production bug, not a test bug); session-share `export.sh` silent exit 5 on real Claude Code sessions (#978, closes #895); worktree merge-back support in the bare-repo parent layout (#979, closes #891); brew-upgrade silent-success lie in `agent-deck update` (#982, closes #954); two residual sub-bugs from @paskal's #896 popup-keyboard report (#983); spawn-path unification with one-INFO-per-override audit seam plus sidecar cleanup on session-id clear (#984, closes #922 + #923); and the duplicate `bun telegram` poller race when `enabledPlugins.telegram=true` collides with conductor `--channels plugin:telegram@...` (#985, closes #941). Credits: @Victor Salvador Gasparini (#895), @Clindbergh (#891), @alexandergharibian (#954), @paskal (#896 residual), @bautrey (#922 + #923).

### Fixed

- **`TotalLastWeek` returns the correct week window even when the host clock ticks Monday 00:00 UTC** ([#932](https://github.com/asheshgoplani/agent-deck/issues/932), [PR #977](https://github.com/asheshgoplani/agent-deck/pull/977)). SQLite's `date('now','weekday 1')` is a no-op when "now" is already Monday — it returns today rather than advancing to next Monday — so on a Monday-UTC tick `internal/costs/store.go`'s `TotalLastWeek` query computed the window as `[two-Mondays-ago, last-Monday)` instead of the intended `[last-Monday, this-Monday)`. This is a real production bug (the costs panel showed the week-before-last's totals every Monday morning UTC, off by one week), not just a test flake — but the surface symptom users saw first was `TestStore_TotalLastWeek_OnlyLastWeekEvent` failing whenever the CI runner happened to wake across the Monday 00:00 UTC tick, which is what the v1.9.5 "Known issues" entry tracked. Fix: compute both boundaries in Go using an injectable `Store.SetClock(func() time.Time)` and pass them as bound parameters to the SQL query, so the SQL no longer touches `date('now',...)` for boundary math. New `TestStore_TotalLastWeek_HandlesMondayBoundary` pins the clock to a Monday UTC instant and asserts the window is `[last Mon, this Mon)`; the test fails deterministically against the pre-#977 SQL and passes with the fix (PR #977, closes #932).

- **`session-share` `export.sh` no longer silently exits 5 on real Claude Code sessions** ([#895](https://github.com/asheshgoplani/agent-deck/issues/895), [PR #978](https://github.com/asheshgoplani/agent-deck/pull/978)). Reporter @Victor Salvador Gasparini hit silent exit 5 on every real Claude Code session export. Two stacked bugs collapsed onto the same exit code. **(1)** `skills/session-share/scripts/utils.sh`'s `encode_path` helper only converted `/` to `-`, but Claude Code's project-path encoding (under `~/.claude/projects/<encoded>/`) also converts `.` to `-`. Any username or directory containing a `.` (common on macOS where `first.last` accounts are the norm) caused `find_session_file` to return empty and the script bailed silently at line 81. **(2)** `export.sh:130`'s `jq` filter assumed `.message.content` was always an array. Real Claude Code JSONL contains records where `.message.content` is a plain string — slash-command output, local-command caveats, etc. — and `jq` errored with exit 5 on the type mismatch; `set -o pipefail` propagated the nonzero status, the assignment's failure tripped `set -e`, and the `EXIT` trap's `rm -f "$TEMP_FILE"` then ate the diagnostic, leaving only the bare exit 5 visible to the user. Fix: `encode_path` becomes `sed 's|[/.]|-|g'` (single pass, both characters); the `jq` filters in both `export.sh` and `sanitize_jsonl` in `utils.sh` type-check `.message.content` and only iterate when it's an array, falling through to a string-passthrough branch otherwise. New regression test `skills/session-share/tests/test_export_895_regression.sh` reproduces the original exit 5 with a string-content user record and also pins the path-encoding behaviour; both cases fail at HEAD pre-fix and pass post-fix. Credit @Victor Salvador Gasparini for the repro and the JSONL sample (PR #978, closes #895).

- **`finishWorktree` merge-back now works in the bare-repo parent layout instead of exiting 128** ([#891](https://github.com/asheshgoplani/agent-deck/issues/891), [PR #979](https://github.com/asheshgoplani/agent-deck/pull/979)). In the bare-repo layout introduced by #715 (`<project>/.bare/` + linked worktrees), `GetWorktreeBaseRoot` returns the project root — which is the parent of `.bare/`, not itself a git working tree. The pre-#979 `finishWorktree` in `internal/ui/home.go` shelled out to `git -C <projectRoot> checkout <target>` and `git merge`, both of which exit 128 with `fatal: not a git repository` (or `must be run in a work tree` on the bare directory directly). The user saw "merge-back failed" with no actionable diagnostic, and the worktree was left orphaned — exactly what @Clindbergh reported in #891 against the #715 bare layout. Fix: new `git.MergeBack(projectRoot, source, target)` helper in `internal/git/mergeback.go` detects the layout and branches: regular layout takes the existing `checkout`+`merge` path; bare layout's fast-forward case uses `git update-ref` directly on the bare dir; the non-FF case spins up a throwaway worktree of `target`, performs the merge there, then prunes the temporary worktree. `finishWorktree` in `internal/ui/home.go` now delegates to `git.MergeBack` and the unused `os/exec` import is dropped. Pinned by `TestWorktree_MergeBack_BareRepo_RegressionFor891` in `internal/git/mergeback_bare_repo_test.go`, which uses the existing hermetic `createBareRepoLayout` fixture and asserts `main` advances to the feature SHA after merge-back. Credit @Clindbergh for the #891 + #715 reproduction (PR #979, closes #891).

- **`agent-deck update` now detects brew refusing to upgrade and fails loudly instead of lying** ([#954](https://github.com/asheshgoplani/agent-deck/issues/954), [PR #982](https://github.com/asheshgoplani/agent-deck/pull/982)). Reporter @alexandergharibian filed #954 with this exact sequence: `agent-deck update` printed `Already up-to-date. Warning: agent-deck 1.8.3 already installed` immediately followed by `✓ Updated to v1.9.4` — the second line was a lie. Root cause: `brew upgrade` exits 0 even when it refuses to upgrade (e.g. when the tap formula is stale, when the cask metadata cache is out of date, or when the installed version literal is already at the requested target despite a higher latest existing). The pre-#982 `handleUpdate` in `cmd/agent-deck/update_cmd.go` only checked brew's exit status, saw 0, and printed the success line unconditionally. Fix: capture brew's combined stdout+stderr through a small `brewRunner` interface, scan the output for the `already installed` refusal marker (and the cask-side equivalent), and surface a clear actionable error pointing at tap-staleness as the root cause. The `brewRunner` indirection also makes the path mockable — new `TestUpdate_DetectsNoVersionBump_FailsLoudly_RegressionFor954` replays @alexandergharibian's exact output verbatim and asserts the CLI errors instead of printing the success line; a companion `TestUpdate_AcceptsRealUpgrade_NoFalseFailure` guards the happy path against false positives from over-aggressive marker matching. Credit @alexandergharibian for the report with full repro output (PR #982, closes #954).

- **New-session dialog popup: arrow keys auto-activate the suggestion list and Enter selects the highlighted item** ([#896](https://github.com/asheshgoplani/agent-deck/issues/896), [PR #983](https://github.com/asheshgoplani/agent-deck/pull/983)). @paskal's original #896 enumerated four sub-bugs in the path-suggestions popup. PR #908 (in v1.9.2) closed sub-bugs 1 (Tab on an invalid path) and 4 (Ctrl+W on a path). #983 closes the remaining two: **sub-bug 3** — when the popup was visible after typing a prefix, Enter submitted the form with the literally-typed value instead of the highlighted suggestion, because `home.go`'s Enter handler only intercepted when `IsSuggestionsActive()` was true and plain arrow keys on a freshly-rendered popup left `suggestionsActive=false`. **Sub-bug 2** — Up/Down on a visible popup advanced dialog focus between fields instead of navigating the popup, forcing the user to fall back to `Ctrl+N` + `Space` to "wake" the popup before they could arrow through it. Shared root cause: the popup had two distinct states — *visible* (just rendered) and *active* (consuming nav keys) — gated by separate flags, and only `Space` / `Ctrl+N` ever flipped the active flag. From the user's perspective the popup looked interactive when it wasn't. Fix in `internal/ui/newdialog.go`: when the popup is visible on the path field and the user presses the first Down or Up arrow, auto-activate it. The existing `suggestionsActive` arrow handler then advances the cursor, and `home.go`'s existing Enter handler picks the highlighted suggestion correctly. Pinned by `TestNewDialog_PopupEnter_SelectsHighlightedSuggestion_RegressionFor896` and `TestNewDialog_PopupArrows_NavigateReliably_RegressionFor896` in `internal/ui/issue896_residual_test.go`. Credit @paskal for the original four-bug enumeration that drove both PRs (PR #983, closes #896 residual).

- **Spawn paths emit one INFO event per worker-scratch `CLAUDE_CONFIG_DIR` override, and clearing a session's Claude session id deletes the hook sidecar** ([#922](https://github.com/asheshgoplani/agent-deck/issues/922), [#923](https://github.com/asheshgoplani/agent-deck/issues/923), [PR #984](https://github.com/asheshgoplani/agent-deck/pull/984)). **#922 (spawn unification audit seam):** three separate spawn-env builders in `internal/session/instance.go` — `buildClaudeCommandWithMessage`, `buildBashExportPrefix`, `buildClaudeResumeCommand` — each silently swapped the resolved `CLAUDE_CONFIG_DIR` for `WorkerScratchConfigDir` when the latter was non-empty. Users whose per-group `[groups.X.claude].config_dir` resolution was overridden by the worker-scratch mechanism had nothing to grep for: the swap was invisible in logs, and the audit reporter could not tell from log output whether a misroute had occurred (a real concern after v1.9.4's #950 hoisted `prepareWorkerScratchConfigDirForSpawn` to the top of `Restart()`). The prep-call unification half of @bautrey's original investigation was already addressed by #950 — the wedge that remained on main was the silent swap. Fix: every swap now routes through a single seam (`applyWorkerScratchOverride` in `internal/session/worker_scratch.go`) that emits one INFO event per swap, carrying `instance_id`, the resolved (overridden) `config_dir`, and the worker-scratch dir; the three call sites share one log shape, so misroutes are debuggable instead of silent. Pinned by `TestBuildClaudeCommand_WorkerScratchOverrideEmitsInfoLog`, `TestBuildClaudeResume_WorkerScratchOverrideEmitsInfoLog`, and `TestBuildClaudeCommand_NoOverrideNoLog` in `internal/session/issue922_spawn_unify_test.go`. **#923 (sidecar lifecycle):** clearing a session's Claude session id (via `session set claude-session-id ""` or by editing the field empty in the Edit Session dialog) left the hook sidecar file on disk; subsequent operations could find the stale sidecar and treat the session as still hook-bound. Fix in `internal/session/mutators.go`: clearing the field now also unlinks the sidecar path; setting it to a non-empty value preserves the sidecar. Pinned by `TestSetField_ClearClaudeSessionID_DeletesHookSidecar` and `TestSetField_NonEmptyClaudeSessionID_KeepsSidecar` in `internal/session/issue923_sid_clear_test.go`. Credit @bautrey for both reports and the original spawn-unification investigation (PR #984, closes #922 + #923).

- **Conductor sessions with `--channels plugin:telegram@...` no longer spawn duplicate `bun telegram` pollers when `enabledPlugins.telegram=true` is set globally** ([#941](https://github.com/asheshgoplani/agent-deck/issues/941), [PR #985](https://github.com/asheshgoplani/agent-deck/pull/985)). When a conductor session was launched with `--channels plugin:telegram@claude-plugins-official` **and** the ambient profile's `settings.json` already had `enabledPlugins."telegram@claude-plugins-official"=true`, the Claude CLI loaded the plugin twice — once from the global `enabledPlugins` flag and once from the `--channels` flag. Each load spawned its own `bun telegram start` poller against the conductor's `TELEGRAM_STATE_DIR`, and the two pollers raced for the same bot token. Telegram's Bot API returns `409 Conflict` on competing `getUpdates` calls and starts dropping incoming messages — exactly the symptom reported in #941 (intermittent message loss on the agent-deck and innotrade conductors). The `TelegramValidator` already surfaced this as `GLOBAL_ANTIPATTERN+DOUBLE_LOAD` warnings, and v1.7.22 plus the v3 topology memory rule (`telegram_channel_conductor_only.md`) documented the contract — *conductors use `--channels` explicitly; `enabledPlugins.telegram` must be false globally* — but the contract was enforced only by docs, so operators who left the global flag on silently got two pollers. #985 lifts the rule into the spawn path: new predicate `needsScratchForGlobalChannelConflict` in `internal/session/worker_scratch.go` fires when a Claude session has a `plugin:telegram@...` channel **and** the resolved source profile's `settings.json` has the global flag set. `NeedsWorkerScratchConfigDir` now ORs the new predicate, so channel-owning conductors with the antipattern automatically get a per-session worker-scratch config dir with `enabledPlugins.telegram=false` — the global load is suppressed inside that scratch dir while the `--channels` load still runs, so exactly one `bun telegram` poller runs per conductor. Pinned by `TestTelegram_GlobalScope_OneBunPollerOnly_RegressionFor941` in `internal/session/issue941_global_antipattern_test.go` (PR #985, closes #941).

### Changed

- **Release pipeline restructured: CI is now the single source of truth for publishing (Option A)** ([#980](https://github.com/asheshgoplani/agent-deck/issues/980), [PR #981](https://github.com/asheshgoplani/agent-deck/pull/981)). Every release from v1.9.0 through v1.9.5 generated five `422 Validation Failed: already_exists` errors in the CI workflow logs (e.g. workflow run 25884533972 for v1.9.5) because the local release worker ran `goreleaser release --clean` **and** the tag push triggered `.github/workflows/release.yml` to do the same thing — both raced to upload the same five assets (4 platform tarballs + `checksums.txt`) to the same GitHub release. Whichever lost the race got back 422 on every asset, exited 1, and the release-watcher fired on every release. The fix splits responsibility cleanly: the local release worker now stops at `git push origin <tag>` and never invokes `goreleaser release` (see the "Release worker template" section of `FLEET-PIPELINE-PLAN.md`), and `.github/workflows/release.yml` gets a `concurrency.group: release-${{ github.ref }}` block as belt-and-suspenders against accidental re-runs for the same tag. To catch `.goreleaser.yml` drift at PR review time instead of at tag-push time (when recovery requires deleting a partial GitHub release), this PR also adds `.github/workflows/release-snapshot.yml` — a path-filtered workflow that runs `goreleaser release --snapshot --skip=publish` on every PR touching `.goreleaser.yml`, `cmd/agent-deck/**`, or the release workflows themselves. Verified locally: snapshot on clean main exits 0 with 4 platform tarballs + `checksums.txt`; snapshot with a deliberately broken `main.go` path exits 1 with the goreleaser build error surfaced inline. **v1.9.6 is the first release cut under this pipeline.** (PR #981, closes #980).

### Known issues

- `Weekly Regression Check` cron job still failing (issue [#943](https://github.com/asheshgoplani/agent-deck/issues/943), unchanged from prior releases) — does not block the release pipeline; a separate worker is fixing.
- `HOMEBREW_TAP_GITHUB_TOKEN` repo secret is not yet set, so the brew tap formula update step in `release.yml` will fail for v1.9.6 (known, user action — does not block the release tarballs or the GitHub release itself).

## [1.9.5] - 2026-05-14

Patch release on top of v1.9.4 — two community PRs plus an inline fix closing a silent drift bug. Headline is the real fix for keycap-class emoji rendering (#952, closes #937 v2): the v1.9.3 fix in #948 corrected `<base>+U+FE0F` pairs via uniseg but missed the keycap class `<base>+U+FE0F+U+20E3` (e.g. `#️⃣ 0️⃣–9️⃣ *️⃣`), which uniseg classifies as 1 cell while every modern terminal paints at 2 — re-introducing per-frame row-offset drift @jennings reported against v1.9.3 (`68dba73d`). Second fix prevents an empty Claude command from no-op'ing a session restart and leaving the pane dead (#855). Third fix bumps the in-source `Version` constant in `cmd/agent-deck/main.go` from `1.8.3` to `1.9.5`, closing a 5-release silent drift that the `validate-tag` CI check kept false-alarming on (investigated by worker #947 against v1.9.4). Thanks to @maxfi and @jennings for the dual repros on #952.

### Fixed

- **Keycap emoji sequences (`#️⃣ 0️⃣–9️⃣ *️⃣`) no longer cause per-frame row-offset drift in the TUI — reopen of #937 against v1.9.3** ([#937](https://github.com/asheshgoplani/agent-deck/issues/937) v2, [PR #952](https://github.com/asheshgoplani/agent-deck/pull/952)). PR #948 (v1.9.3) closed #937 by routing `internal/ui/home.go`'s width and truncation gates through `github.com/charmbracelet/x/ansi` (uniseg-backed) on the theory that uniseg correctly classifies `<codepoint>+U+FE0F` as 2 cells; that holds for @maxfi's four reported emoji (`🏷️ 🛠️ ⚙️ 🗂️`) but **does not** hold for keycap sequences such as `#️⃣` (U+0023 + U+FE0F + U+20E3) — uniseg reports 1 cell while every terminal we tested (Ghostty, Terminal.app, iTerm2, Warp, Termius) renders 2. @jennings reported continued drift against v1.9.3 (commit `68dba73d`) with exactly that emoji class plus `🔁`, appearing in pane content, not just session titles. Fix: new `cellWidth` / `cellTruncate` helpers in `internal/ui/cellwidth.go` walk extended grapheme clusters via `rivo/uniseg` and promote any cluster containing U+20E3 (COMBINING ENCLOSING KEYCAP) to width 2; the existing 9 callsites #948 swapped plus 6 more pane-content / final-viewport-clamp callsites it missed (`clampViewToViewport`, `renderSessionItem` pane-title append, `renderPreviewPane` per-line + post-build width enforcement, notes-editor line truncation) now route through these helpers so the cell-count gates and the terminal agree on keycap glyphs. Pinned by `internal/ui/issue937_keycap_test.go` (5 sub-cases across width parity, truncation budget, and `truncatePath` integration). Residual: `ensureExactWidth` / `lipgloss.JoinHorizontal` measure with `lipgloss.Width`, which shares the upstream uniseg disagreement — `clampViewToViewport` now acts as the final cell-correct backstop, so a worst-case keycap-at-right-edge clips visually rather than wrapping; full structural fix requires an upstream change in `github.com/charmbracelet/x/ansi` and/or `github.com/rivo/uniseg` and is being filed separately. Credit @maxfi and @jennings for the dual repros (PR #952, closes #937).

- **Empty Claude command no longer no-ops a session restart, leaving the pane dead** ([PR #855](https://github.com/asheshgoplani/agent-deck/pull/855)). When a session's configured Claude command was empty (string-empty after trim, e.g. from a partially-edited Edit Session dialog or a legacy `state.db` row written before the launcher gate landed), `buildClaudeCommand()` in `internal/session/instance.go` returned an empty argv slice; the restart path then forwarded that empty argv to `tmux respawn-pane`, which interprets no-arg respawn as "use the shell" — so the user's pane was rebound to a bare interactive shell with no Claude process, no MCP servers, no channel wiring. From the TUI it looked like a successful restart (status flipped to `attached`) but the pane was effectively dead: no agent, no `/q` handler, no hook fast-path, just a shell prompt. Fix: `buildClaudeCommand()` now treats an empty base command as "still emit the Claude binary" and falls through to default-arg construction, so the restart respawns Claude with the same default invocation a fresh session would get rather than degrading to a shell. Pinned by `internal/session/empty_command_claude_restart_test.go` (`TestBuildClaudeCommand_EmptyBaseCommand_StillEmitsClaudeBinary`) plus `shell_restart_test.go` and `sessions_disappear_on_restart_test.go` coverage in `internal/session` / `internal/ui` (PR #855).

- **In-source `Version` constant in `cmd/agent-deck/main.go` no longer drifts from the released tag** (no external issue — worker #947 investigation). `cmd/agent-deck/main.go:39` declares `var Version = "1.8.3"` with the comment `// overridden at build time via -ldflags "-X main.Version=..."`; goreleaser sets the ldflag on every release build, so released binaries always reported the correct version and the drift was invisible in production. The literal had been stuck at `1.8.3` since the v1.9.0 cut — five consecutive releases (v1.9.0, v1.9.1, v1.9.2, v1.9.3, v1.9.4) shipped with a stale literal that only surfaced when something read it without the ldflag, e.g. `go build ./cmd/agent-deck` from a developer checkout, `go run` invocations, or the `validate-tag` CI check on a non-goreleaser build path — the latter false-alarmed on every release tag from v1.9.0 onward and worker #947 traced it to the literal in main.go rather than the tag mechanics. Fix: bump the literal to `1.9.5` in lockstep with the tag; the ldflag override remains so goreleaser builds are unaffected. Validated by `go build -o /tmp/agent-deck-no-ldflag ./cmd/agent-deck && /tmp/agent-deck-no-ldflag --version` reporting `Agent Deck v1.9.5` (would have reported `v1.8.3` pre-bump). This closes the `validate-tag` false-alarm class permanently — future releases that forget the literal bump will be caught by the same check.

### Known issues

- `internal/costs::TestStore_TotalLastWeek_OnlyLastWeekEvent` still fails when the local clock is on a Monday in UTC (issue [#932](https://github.com/asheshgoplani/agent-deck/issues/932), unchanged from v1.9.0–v1.9.4). v1.9.5 was cut on a Thursday — full suite green.
- `Weekly Regression Check` cron job still failing (issue [#943](https://github.com/asheshgoplani/agent-deck/issues/943), unchanged from prior releases) — does not block the release pipeline.

## [1.9.4] - 2026-05-14

Emergency P0 hotfix on top of v1.9.3 — single PR (#950) restoring macOS OAuth onboarding for users on the default Claude profile. v1.9.2's #779 (per-session Claude Code plugin enablement) inadvertently broke a long-standing invariant: worker-scratch `CLAUDE_CONFIG_DIR` injection was firing for every session, not just those with an explicit `config_dir`. On macOS this caused the Claude CLI to look up OAuth credentials in a non-keychain path and fail onboarding entirely. @paskal bisected the regression to #779 and shipped the fix within 2 hours of report — thank you.

### Fixed

- **macOS OAuth onboarding no longer breaks for sessions without an explicit `config_dir`** ([#949](https://github.com/asheshgoplani/agent-deck/issues/949), [PR #950](https://github.com/asheshgoplani/agent-deck/pull/950)). v1.9.2's #779 expanded `internal/session/instance.go`'s env-construction path so that the worker-scratch `CLAUDE_CONFIG_DIR` override was set unconditionally whenever the session had a worker-scratch directory — which is every managed session. Pre-#779, the override fired only when the user had explicitly configured a per-session `config_dir` (e.g. for multi-profile setups). On Linux this was mostly harmless; on macOS it diverted the Claude CLI away from the default keychain-backed OAuth credential store, so first-run onboarding silently failed with a generic "auth required" loop and existing OAuth tokens stopped being found. Fix: re-gate the worker-scratch `CLAUDE_CONFIG_DIR` injection on a non-empty `config_dir` field, restoring the v1.7.68/v1.9.1 invariant. Pinned by `internal/session/issue949_scratch_injection_gate_test.go` (PR #950, closes #949). Credit to @paskal for bisect-and-fix within 2 hours of the original report.

### Known issues

- `internal/costs::TestStore_TotalLastWeek_OnlyLastWeekEvent` still fails when the local clock is on a Monday in UTC (issue [#932](https://github.com/asheshgoplani/agent-deck/issues/932), unchanged from v1.9.0–v1.9.3). v1.9.4 was cut on a Thursday — full suite green.

## [1.9.3] - 2026-05-13

Hotfix release on top of v1.9.2 — single PR (#948) addressing two TUI rendering regressions reported on the day v1.9.2 shipped. Both issues were visible on first attach: viewport content from the previously-attached session bled into newly-attached panes until a manual resize, and emoji glyphs followed by a Variation Selector-16 (U+FE0F) were drawn at single-cell width, causing overlapping text in the session list and status bar. Thanks to @Kevsosmooth, @maxfi, and @jennings for repro details and pane captures.

### Fixed

- **Viewport content no longer bleeds across session-switch / resize until manual repaint** ([#936](https://github.com/asheshgoplani/agent-deck/issues/936), [PR #948](https://github.com/asheshgoplani/agent-deck/pull/948)). After v1.9.2's `home.go` refactor, attaching session B while session A's pane was still in the viewport left A's last-rendered content visible in B's frame until the user manually resized the terminal — the viewport's internal content cache wasn't being invalidated on the attach transition or on terminal resize, so Bubble Tea's diff renderer computed an empty diff against the stale cache and drew nothing for B. Fix: explicit `viewport.SetContent("")` + cache-invalidation flag on every attach-state transition (`attaching` → `attached` and `attached` → `detached`) and on every `tea.WindowSizeMsg`, before the next paint cycle. Coverage in `internal/ui/issue936_attach_resize_test.go` (PR #948, closes #936).

- **Emoji + Variation Selector-16 (U+FE0F) sequences now render at correct two-cell width instead of overlapping** ([#937](https://github.com/asheshgoplani/agent-deck/issues/937), [PR #948](https://github.com/asheshgoplani/agent-deck/pull/948)). Sessions whose names contained emoji presentation sequences (e.g. `⚙️` = U+2699 + U+FE0F, `❤️` = U+2764 + U+FE0F) were measured at one cell because the cell-width function summed `runewidth.RuneWidth` per rune — VS16 reports width 0, and the base symbol is a width-1 "text-default" codepoint, so the combined glyph rendered as 1 cell while the terminal actually drew it at 2 cells, shifting every column to the right of it by one and producing overlap in the session list, status bar, and dialog labels. Fix: cell-width walker now detects the `<base, U+FE0F>` pair and returns 2 for the sequence, matching Unicode UAX #11 emoji presentation semantics and matching what every modern terminal (iTerm2, kitty, WezTerm, GNOME Terminal, Windows Terminal) actually paints. Coverage in `internal/ui/issue937_emoji_vs16_test.go` (PR #948, closes #937).

### Known issues

- `internal/costs::TestStore_TotalLastWeek_OnlyLastWeekEvent` still fails when the local clock is on a Monday in UTC (issue [#932](https://github.com/asheshgoplani/agent-deck/issues/932), unchanged from v1.9.0/v1.9.1/v1.9.2). v1.9.3 was cut on a Wednesday — full suite green.

## [1.9.2] - 2026-05-13

Patch release on top of v1.9.1 — 17 community PRs merged over the two days since v1.9.1. Headline fix is the **two-TUI-against-one-profile** crash (#944, closes #927): with `allow_multiple=true` (the default), running agent-deck simultaneously on PC + phone-over-SSH caused every managed session to oscillate to StatusError within ~20s because each TUI's reconnect sweep killed the other's control pipes. Other bundles: conductor bridge.py robustness for non-UTF-8 output and `--wait`-vs-`session output --json` reply parsing (#926, closes #920/#921); cross-profile data migration CLI (`session move` / `conductor move` / `group move`, #929, closes #928); first-class per-session Claude Code plugin enablement mirroring the `--mcp` / `--channel` surface (#779); seven smaller TUI/CLI/UX fixes; and the v1.9.0 [Unreleased] hierarchy-keys work (#848) finally cuts.

### Fixed

- **Two simultaneous agent-deck TUIs against the same profile no longer oscillate sessions to StatusError** ([#927](https://github.com/asheshgoplani/agent-deck/issues/927), [PR #944](https://github.com/asheshgoplani/agent-deck/pull/944)). With `[instances] allow_multiple=true` (the default), running TUI A on the desktop and TUI B via SSH from the phone caused `killStaleControlClients` in `internal/tmux/pipemanager.go:443` to SIGTERM every control-mode client whose `client_pid != os.Getpid()` — making no distinction between truly orphaned clients from a previously-crashed TUI (#595's motivation) and live sibling TUI's active control pipes. So A's reconnect sweep killed B's pipes, and vice versa, indefinitely; every managed session flipped to error within ~20s. Fixed by new `isControlClientOrphan(pid int) bool` helper that reads PPID from `/proc/<pid>/stat` on Linux (zero-fork) or `ps -p <pid> -o ppid=` on macOS / as fallback; if `ppid <= 1` or `kill(ppid, 0) == ESRCH` → orphan, sweep; otherwise reads the parent's exe (`/proc/<ppid>/exe` readlink, or `ps -p <ppid> -o comm=`) and checks whether it matches `os.Executable()` or has "agent-deck" in its basename. Match → live sibling, preserve. No match (init / systemd-user / launchd / random binary) → orphan, sweep. Any metadata-read error returns true (treat as orphan) so #595's cleanup semantics are preserved on hosts where both `/proc` and `ps` fail (essentially never). Also relevant to #936 (Kevsosmooth's 9-orphan report) (PR #944).

- **Conductor `bridge.py` no longer crashes on non-UTF-8 CLI output, and Telegram replies are clean instead of statusline garbage** ([#920](https://github.com/asheshgoplani/agent-deck/issues/920), [#921](https://github.com/asheshgoplani/agent-deck/issues/921), [PR #926](https://github.com/asheshgoplani/agent-deck/pull/926)). Three converging fixes in `internal/session/conductor_templates.go`: (1) `subprocess.run(..., errors="replace")` survives non-UTF-8 bytes in CLI output — the bridge previously crashed with `UnicodeDecodeError` when CLI captures contained ANSI escape sequences with high-bit chars under Python 3.14.4 (earlier Pythons silently mangled bytes rather than crashing). Closes #920. (2) `get_session_output()` switches from `-q` (raw pane capture) to `--json` and parses the `content` field — the bridge was forwarding the cosmetic frame + statusline to Telegram instead of the assistant reply. Closes #921 output path. (3) `send_to_conductor()`'s `--wait` branch now fetches the reply via a separate `session output --json` call rather than parsing `session send --wait`'s stdout — `--wait` emits only a send-confirmation JSON then prints the response as raw pane capture, so the reply can't be extracted from that stdout cleanly; the two-call pattern resolves this. Closes #921 wait/send path. Validated against multiple Telegram round-trips on macOS 26.x ARM64 + Python 3.14.4 (PR #926).

- **Attached session status refreshes immediately on exit instead of taking 2–3s to mark with `X`** ([PR #854](https://github.com/asheshgoplani/agent-deck/pull/854)). When exiting a session with `/q`, agent-deck navigates back to the list but the just-closed session took 2–3 seconds to be marked with `X`. Three coordinated fixes: reconcile the just-attached session status synchronously when returning to the main UI; clear stale hook fast-path state for that session before live tmux polling; and refresh delayed attach-return pane caches as a secondary repaint (PR #854).

- **`ctrl+w` in path inputs deletes only the trailing segment, and `Tab` no longer silently jumps off a non-existent path** ([#896](https://github.com/asheshgoplani/agent-deck/issues/896), [PR #908](https://github.com/asheshgoplani/agent-deck/pull/908)). Bubbles' default `deleteWordBackward` stops at whitespace; paths usually have none, so on `/a/b/c` ctrl+w cleared everything instead of dropping the trailing segment. New path-aware backward-word delete also stops at `/`, wired into new-session path input (`focusPath`), worktree branch input (`focusBranch` — slashes are common in branch names), the multi-repo path editor, and the edit-paths dialog: `/a/b/c` → `/a/b/`, `~/x/y` → `~/x/`, `feature/foo` → `feature/`. Second fix: Tab on a non-empty path that doesn't resolve to an existing directory now keeps focus on the input (previously focus advanced to the agent selector and the typed value was left dangling). Empty paths and valid directories advance as before. Nine table cases in `TestDeleteWordBackwardPath` plus end-to-end `TestNewDialog_CtrlW_*` and `TestNewDialog_Tab_*` (PR #908).

- **Lone ESC press no longer requires a second key to register inside TUI dialogs** ([PR #917](https://github.com/asheshgoplani/agent-deck/pull/917)). `csiuReader` was buffering a lone `0x1b` byte waiting for the next byte to decide if it was the start of an escape sequence; on a blocking stdin this meant ESC was never delivered until another key arrived, so the first Esc press appeared to do nothing in every dialog (also affected `yN` etc. wherever a lone ESC was the canonical "cancel"). Added a `pollFn` field (backed by `unix.Poll` on POSIX, stub on Windows) that checks within 50ms whether more bytes follow: if none arrive, the ESC flushes immediately as a standalone keypress; if bytes do follow, they bundle with the ESC as before, preserving SS3/CSI sequence handling. Same shape as charmbracelet/ultraviolet's timer-based flush; the difference is `unix.Poll` lets us stay zero-goroutine on the read path. Reported on macOS 14.x (PR #917).

- **Watcher `[source]` settings are now actually read from `watcher.toml` instead of silently ignored** ([PR #938](https://github.com/asheshgoplani/agent-deck/pull/938)). The watcher engine's `RegisterAdapter` call in `internal/ui/home.go` passed an empty `Settings` map, so adapter `Setup()` always saw no configuration — making the **github adapter unusable** (`adapter_setup_failed: github adapter requires a webhook secret` regardless of what was in `~/.agent-deck/watcher/<name>/watcher.toml`) and forcing webhook/ntfy/slack adapters to silently fall back to defaults. New `loadWatcherSourceSettings()` helper reads the `[source]` table from each `watcher.toml` before `RegisterAdapter`, restoring the documented behaviour described in `AdapterConfig.Settings`'s comment (`adapter.go`) and in the `watcher-creator` skill's TOML template. Errors (file missing, parse error, no `[source]` section) yield an empty map so adapters fall back to defaults — matching pre-patch behaviour when no config is present. Verified by the github-adapter reproduction in the PR (port 18461 was not listening pre-patch; binds on TUI start and accepts signed webhooks post-patch with HTTP 202) (PR #938).

### Added

- **Per-session Claude Code plugin enablement, mirroring the `--mcp` / `--channel` surface** ([PR #779](https://github.com/asheshgoplani/agent-deck/pull/779)). First-class management of Claude Code plugins on a per-session basis. RFC: `docs/rfc/PLUGIN_ATTACH.md`. New CLI flag `--plugin <name>` on `add` / `launch`; new subcommand `agent-deck plugin {list,attached,attach,detach}` with `--restart`, `--no-channel-link`, `--json`, `-q`. TUI gains a Plugin Manager dialog (hotkey `l`) with toggle/apply UX; Edit Session dialog gains `Plugins` / `PluginChannelLinkDisabled` fields. Mechanics: catalog as `[plugins.<name>]` tables in `~/.agent-deck/config.toml` (cached, telegram-official filtered per RFC §6); `Instance.Plugins`, `Instance.PluginChannelLinkDisabled`, `Instance.AutoLinkedChannels` persisted via `state.db` tool_data blob. Worker-scratch overlay: `EnsureWorkerScratchConfigDir` writes a deny ∪ allow overlay on `enabledPlugins` in scratch `settings.json` — detached catalog ids are forced to `false` to defeat Claude Code's "installed-but-unspecified = enabled" default. Auto-install: `claude plugin install <id>` shells out for unresolved attached plugins; best-effort, per-(profile, plugin) flock, env scrubbed (allow-list + secret-suffix blocklist) so postinstall hooks cannot exfiltrate `CLAUDE_API_KEY` / `TELEGRAM_BOT_TOKEN` / `NPM_TOKEN`. Channel auto-link (RFC §4.7): catalog entries with `EmitsChannel=true` add `plugin:<name>@<source>` to `Channels` and `AutoLinkedChannels` tracks ownership (PR #779).

- **Cross-profile data migration: `session move` / `conductor move` / `group move`** ([#928](https://github.com/asheshgoplani/agent-deck/issues/928), [PR #929](https://github.com/asheshgoplani/agent-deck/pull/929)). Three new CLI surfaces for relocating data between profile DBs — previously only possible by hand-editing SQLite + `meta.json`: `agent-deck session move <id> --to-profile <name> [--force]`; `agent-deck conductor move <name> --to-profile <name> [--force]` (moves conductor session + every child worker + atomically rewrites `meta.json`); `agent-deck group move <group> --to-profile <name> [--force]` (batch). Orchestrator in `internal/session/profile_migrate.go` is target-write-then-source-delete, with best-effort rollback if source-delete fails after target-insert. `cost_events` and `watcher_events` (matched on both `session_id` and `triage_session_id`) travel with each session, group rows auto-create in the destination, and every state.db write is wrapped in the existing `withBusyRetry` helper. Behavior decisions (clarified with the requester): running sessions are refused, `--force` overrides at the user's risk; conductor scope moves conductor + all children (`parent_session_id == conductor.id`); missing target profile is refused (typo safety) — user must bootstrap with `--profile <name>` first; re-running is idempotent. 11 unit cases in `profile_migrate_test.go` cover preserves-all-fields, cost/watcher events, group creation, running-refusal + force, missing/same profile, idempotency, conductor children + atomic meta, group batch, concurrent migrations (PR #929).

- **`.worktreeinclude` for automatic file copying into new worktrees** ([PR #890](https://github.com/asheshgoplani/agent-deck/pull/890)). When `.worktreeinclude` exists in the repo root, gitignored files matching its patterns are automatically copied into new worktrees before `worktree-setup.sh` runs. Matches [Claude Code Desktop semantics](https://code.claude.com/docs/en/worktrees#copy-gitignored-files-into-worktrees): only files that are both pattern-matched AND gitignored get copied, tracked files are never duplicated. Eliminates the need for boilerplate file-copy logic in `worktree-setup.sh` — projects declare what needs copying and reserve the setup script for imperative tasks like dependency installation. Read from repo root (not worktree, since source files are gitignored and only live in the main checkout); runs before `worktree-setup.sh` so the script can depend on copied files; NUL-delimited `git check-ignore -z` for path safety; directories merge into existing destinations (individual files skip if already present). New dependency: `github.com/sabhiram/go-gitignore` for `.gitignore`-syntax pattern matching (PR #890).

- **New-session dialog widened to 84 columns to fit long project paths** ([PR #894](https://github.com/asheshgoplani/agent-deck/pull/894)). Raise default dialog width to 84 columns and tie text field widths to the effective dialog size so project paths are not clipped on typical terminals (PR #894).

- **`agent-deck session send --draft` pre-fills the prompt without pressing Enter** ([PR #930](https://github.com/asheshgoplani/agent-deck/pull/930)). Useful for scripts that inject context into a running session: the user can review and submit manually instead of the message being auto-submitted (PR #930).

- **`[codex].command` configures the codex executable for built-in Codex sessions** ([PR #934](https://github.com/asheshgoplani/agent-deck/pull/934)). Built-in Codex sessions can now use a configured executable, wrapper, or alias. Codex resume / session discovery now honors inline `CODEX_HOME`, including quoted paths with spaces (`CODEX_HOME="/path with spaces/.codex"` shape). Regression coverage in `TestBuildCodexCommand_QuotedInlineCodexHomeWithSpaces`, `TestCodexHomeFromCommand_PreservesQuotedAssignmentSpaces`, `TestBuildCodexCommand_InlineCodexHomeForRolloutCheck` (PR #934).

### Changed

- **In-group hierarchy keys: K/J auto-promote at the parent's edge, and Shift+Left / Shift+Right explicitly outdent / indent** ([#849](https://github.com/asheshgoplani/agent-deck/issues/849), [PR #848](https://github.com/asheshgoplani/agent-deck/pull/848)). `K` / `J` (and `Shift+↑` / `Shift+↓`) now promote a sub-session to top-level when it is the first / last child of its parent, instead of silently no-op'ing. `Shift+→` demotes the cursor's top-level session to a sub-session of the previous top-level peer (last child); `Shift+←` is the symmetric outdent. All four shortcuts stay scoped to the current group — cross-group moves remain on `M`. Sub-sessions of different parents were previously interleaved in the visual flat list, and the only way to move a sub-session out of its parent without dropping to the CLI was `agent-deck session unset-parent <id>` (or `M` to go to a different group, which is the wrong tool); K/J at the parent boundary was the one ergonomic gap left after #846. Single-level nesting and child-count guards mirror the existing `session set-parent` CLI validation. New `GroupTree.PromoteSession` / `GroupTree.DemoteSession` methods plus boundary-promote logic inside `MoveSessionUp` / `MoveSessionDown`; covered by `TestPromoteSession_*`, `TestDemoteSession_*`, `TestMoveSession*Promotes`, `TestMoveSession*TopLevelAt*NoOp` in `internal/session/groups_test.go` (PR #848).

- **`[worktree]` settings documented in the config reference** ([PR #862](https://github.com/asheshgoplani/agent-deck/pull/862)). The `[worktree]` block (`path_template`, `branch_prefix`, `default_location`, `auto_cleanup`, `setup_timeout_seconds`, `default_enabled`) was fully implemented but missing from the config reference. This adds the complete section with a code block showing all options with defaults, a parameter table with types/defaults/descriptions, path template variable examples, branch prefix examples (default, `$USER/`, empty string), and an entry in the complete example. Source: `internal/session/userconfig.go` `WorktreeSettings` struct (PR #862).

- **`eof_fallback_fired` WARN and `stale_control_clients_swept` INFO observability for tmux close-cascade / orphan-PID bursts** ([PR #906](https://github.com/asheshgoplani/agent-deck/pull/906)). Two production diagnostics for the [tmux/tmux#4980](https://github.com/tmux/tmux/issues/4980) race that the EOF fast-path mitigation in #882 only partly addresses; pure additions, no behavior change. `eof_fallback_fired` (Warn) in `controlpipe.go:Close` captures the previously-discarded `reapWithEOFGrace` return and logs when the EOF fast-path times out and the soft-kill fallback fires — the fast-path's design assumption is "fallback should essentially never fire", so production logs will tell us whether burst-close pressure is silently dropping us out of the fast path. `stale_control_clients_swept` (Info, with `kill_count` + `duration`) in `pipemanager.go:killStaleControlClients` is emitted whenever the function SIGTERMs ≥ 1 orphan `tmux -C` client — the 2026-05-08 crash on this path was 5 SIGTERMs in 11ms across 3 parallel `Connect()` invocations, a pattern not previously surfaceable because each individual SIGTERM was Debug-logged separately. The burst-shape Info line lets the cascade be observed as a single event in `~/.agent-deck/debug.log`. Recurs at MTBF ~22h on macOS Homebrew tmux 3.6a on v1.7.72-2-g6b82525 (PR #906).

### Docs

- **Five explainer images embedded into the user-facing concept guides** ([PR #799](https://github.com/asheshgoplani/agent-deck/pull/799)). New PNG diagrams in `documentation/assets/`: `conductor-overview.png` (top of CONDUCTOR.md), `channels-topology.png` (CONDUCTOR.md one-bot-per-conductor section), `watcher-doorbell.png` (top of WATCHERS.md), `skills-tiers.png` (top of SKILLS.md), `watchdog-restart.png` (top of WATCHDOG.md). Generated via codex CLI's built-in `image_gen` tool (gpt-image-2), Tokyo Night palette, technical-architecture style. Total ~5.6 MB. Refresh recipe lives in the conductor's CLAUDE.md so any conductor can regenerate one of these in ~2 minutes (PR #799).

### Chore

- **Orphaned worktree gitlinks removed** ([PR #897](https://github.com/asheshgoplani/agent-deck/pull/897)). Two gitlinks (`.claude/worktrees/agent-a3b98724`, `.claude/worktrees/agent-af955763`) were committed without a corresponding `.gitmodules` entry — orphaned submodule references from stale Claude Code worktrees that no longer exist. Removed, and `.claude/worktrees/` added to `.gitignore` to prevent future accidental commits of worktree tracking state (PR #897).

### Known issues

- `internal/costs::TestStore_TotalLastWeek_OnlyLastWeekEvent` still fails when the local clock is on a Monday in UTC (issue [#932](https://github.com/asheshgoplani/agent-deck/issues/932), unchanged from v1.9.0/v1.9.1). Test-fixture time-arithmetic edge case in a package untouched by v1.9.2; does not affect built binaries. v1.9.2 was cut on a Wednesday — full suite green.
- `Weekly Regression Check` cron failures (issue [#943](https://github.com/asheshgoplani/agent-deck/issues/943)) are unrelated to v1.9.x and remain open.

## [1.9.1] - 2026-05-11

Patch release on top of v1.9.0 — two stability fixes from same-day post-release triage. Both touch the session lifecycle: cascade-prevention via serial-within-group as the new default, and `agent-deck rm` correctness under concurrency plus notifier cleanup.

### Fixed

- **`agent-deck rm` silently lost ~11 of 14 removals under parallel `xargs -P` invocation** ([#909](https://github.com/asheshgoplani/agent-deck/issues/909), [PR #935](https://github.com/asheshgoplani/agent-deck/pull/935)). `SaveWithGroups` rewrites the entire instances table via `INSERT OR REPLACE`, so a concurrent `rm` process resurrects rows another process just deleted — the CLI nevertheless printed `✓ Removed` for each call. Fixed by the new `RemoveSessionAndVerify` flow in `internal/session/storage.go`: targeted DELETE wrapped in `withBusyRetry` (the helper landed in #912), `SaveGroupsOnly` for any group structural change (never `SaveWithGroups`), then re-read the row and re-DELETE on resurrection with linear backoff. Returns `ErrRemovalNotPersistent` after exhaustion so the CLI exits nonzero instead of falsely claiming success. Same shape also fixes the separately-noted "`session remove --force` reports success but the row stays" failure mode — both `cmd/agent-deck/main.go` (`handleRemove`) and `session_remove_cmd.go` (`--force` + `--all-errored`) route through the new helper. Two-way correctness check: temporarily reverting to the old `DeleteInstance + SaveWithGroups` flow reproduced 11/12/13 survivors across three runs of `TestRm_ParallelDoesNotLoseRemovals` — matching the issue's "only ~3 of 14 actually deleted" report. With the fix restored, `go test -race -count=5 -run TestRm_ ./internal/session/` is green (PR #935).

- **Notifier inboxes replayed `deferred_target_busy` events forever for sessions removed via `agent-deck rm`** ([#910](https://github.com/asheshgoplani/agent-deck/issues/910), [PR #935](https://github.com/asheshgoplani/agent-deck/pull/935)). `~/.agent-deck/inboxes/<conductor>.jsonl` and `runtime/transition-notify-state.json` accumulate entries keyed by `child_session_id`; nothing previously cleared them when the child went away. New `internal/session/rm_sweep.go` adds `SweepInboxesForChildSession(id)` (atomic per-file temp+rename; whole-file removal when nothing survives) and `RemoveNotifyStateRecord(id)` (idempotent JSON edit). Both are best-effort: failures warn but never block the rm. Wired into both single-session and `--all-errored` bulk rm paths after a successful `RemoveSessionAndVerify` (PR #935).

### Changed

- **Serial-within-group is now the default for newly-created groups** ([PR #933](https://github.com/asheshgoplani/agent-deck/pull/933)). Adds `MaxConcurrent` to `Group` / `GroupData` / `GroupRow` (SQLite column added idempotently); semantics are `<=0` unlimited (legacy default for pre-v1.9.1 groups), `1` serial (new-group default), `N>=2` cap at N. `agent-deck launch` and `agent-deck session start` consult the target group's cap; over-cap launches persist as `Status=queued` (a new real registry state surfaced in `list --json` as `status=queued`) instead of starting. `agent-deck session stop` drains the queue: after Kill, finds the oldest queued sibling in the same group via FIFO and starts it. CLI exposes the field via `agent-deck group create --max-concurrent N` and `agent-deck group update --max-concurrent N`. Driven by two converging signals: the **2026-05-08 cascade** (9 parallel workers launched into `agent-deck-stability` triggered systemd-oomd → killed the conductor scope; the per-MCP cgroup wrapper from #902 prevents one MCP from dragging the orchestrator down, but doesn't cap the *number* of co-resident workers a group may spawn), and **Factory Missions research** ("Parallel agents conflict, duplicate work, make inconsistent architectural calls. Serial is the working pattern."). Backward compat preserved — existing groups loaded from a row with `max_concurrent=0` keep legacy unlimited behavior; only groups created via `GroupTree.CreateGroup` post-v1.9.1 default to 1 (PR #933).

### Known issues

- `internal/costs::TestStore_TotalLastWeek_OnlyLastWeekEvent` still fails when the local clock is on a Monday in UTC (issue [#932](https://github.com/asheshgoplani/agent-deck/issues/932), unchanged from v1.9.0). Test-fixture time-arithmetic edge case in a package untouched by v1.9.1; does not affect built binaries.

## [1.9.0] - 2026-05-11

Stability + cascade-prevention release. Closes the v1.8 flicker / silent-drop / panic-cascade bug class and the 2026-05-08 conductor-OOM cascade. Seven themed bundles from the V1.9 priority plan land here; remaining T2 / T5 / T7 longer-tail items follow in v1.9.x patches.

### Fixed

- **Inotify `IN_Q_OVERFLOW` no longer leaves hook state stale until restart** (root cause of the v1.8 "flickering red dots" report). The status-file watcher now re-walks the hooks dir from disk on overflow, builds a fresh map, and atomically swaps it under the mutex. Detection via `errors.Is(err, fsnotify.ErrEventOverflow)` so wrapped errors from future fsnotify versions still trigger recovery (PR #900, theme T1).

- **Hook read/parse failures are no longer silently swallowed.** `internal/web/session_data_service.go:170/185/190` previously `continue`d on `os.ReadDir`, `os.ReadFile`, and `json.Unmarshal` errors — producer-side hook bugs from `cmd/agent-deck/hook_handler.go` were invisible while the UI showed stale status. WARN logs added at all three sites (`hook_status_dir_read_failed`, `hook_status_read_failed`, `hook_status_unmarshal_failed`); `os.ErrNotExist` on the dir stays silent for the legitimate first-run condition (PR #900, theme T3).

- **`cmd/agent-deck/hook_handler.go` 8 silent swallows** in `writeHookStatus` and `writeCostEvent` (`MkdirAll`, `json.Marshal`, `WriteFile`, `Rename`) now emit WARN with file/instance/error context. Best-effort `.tmp` cleanup on Rename failure prevents orphan accumulation (PR #900, theme T3).

- **`session send` retry-cadence regression guards rewritten.** The 8 `TestSendWithRetryTarget_*` canonization tests at `cmd/agent-deck/session_send_test.go:242/257/277/332/360/385/434/594` were holding the pre-#876 silent-success contract — they would have actively gated a re-introduction of the silent-drop bug. Rewritten to assert the post-#876 contract (`verifyDelivery: true` → silent drops surface as errors). State-machine assertions (Enter/Ctrl+C call counts, retry budget shape) preserved as independent regression guards. CLI-vs-TUI parity tests for `Waiting` / `Idle` / `Error` added next to the existing `Running` parity test in `internal/session/instance_cli_parity_test.go` — the previous parity coverage was a one-state slice (PR #899, theme T4).

- **Duplicate MCP children for same `(session, name)` prevented.** Companion to #902. Strict per-`(session, mcp-name)` singleton check before any new spawn; 5s Stop timeout before fresh Start (was racing on restart); INFO log on every spawn (`mcp_proc_spawn`) for forensic visibility. The 43×-duplicate `context7-mcp` source traces to claude code's npx-spawned plugin launcher (an upstream issue documented but not fixable here); combined with #902's per-scope cgroup wrapper, agent-deck is now resilient even to that upstream bug. Test asserts 5x session restart yields exactly 1 child process (PR #904).

- **Mcppool synchronous failure surfacing + `HTTPServer` FD-leak + `Cmd` race.** Follow-up to #902 caught by the v1.9.0 release gate: under the new `systemd-run --scope` wrapper, `SocketProxy.Start` and `HTTPServer.Start` no longer swallow inner-binary failures (`/no/such/binary` now surfaces synchronously, restoring the pre-#902 contract). Companion fixes close a log-file FD leak in `HTTPServer.Start` (24 leaked FDs over 200 failed cycles → 0) and eliminate a `WARNING: DATA RACE` on `os/exec.Cmd.Wait()` at `internal/mcppool/http_server.go:301` (concurrent `*Cmd` access between Start.func3 and the cleanup goroutine added by #915) (PR #931).

- **SQLite contention + atomic conductor metadata writes** (theme T7). New `withBusyRetry(name, op)` helper extracted from `SaveWatcherEvent`'s 5-attempt retry pattern and applied to three sister sites that previously had no retry under SQLITE_BUSY: `WriteStatus` (transition daemon hot path), `UpdateWatcherEventRoutedTo` (triage reaper, 4 callers), `pruneWatcherEvents` (post-insert pruner). Helper logs WARN on first retry, ERROR on exhaustion — contention storms are now diagnosable instead of silent. `SaveRecentSession` INSERT + prune wrapped in a transaction. `SaveConductorMeta` switched to write-temp-rename for crash-safe atomicity (a crash mid-write previously truncated the file) (PR #912, theme T7).

- **FD leaks + watcher channel-close + ptmx mutex** (theme T5). Three documented FD leaks plugged: `tmux/chrome.go:163` (iTerm badge log file), `mcppool/socket_proxy.go:211`, `mcppool/http_server.go:148`. `engine.Stop()` now closes exported watcher event channels so consumer `range` loops exit cleanly instead of blocking forever (`<-engine.EventCh()` returns `(_, false)` post-Stop). `ptmx` mutex extended to cover `WriteInput` and `streamOutput` in `web/terminal_bridge.go:131/105`, eliminating the same shape of race that previously produced an intermittent CI flake on the read path (PR #915).

### Added

- **`internal/sessionstatus/` — single-owner hook→status derivation package.** Replaces the duplicated decision tree (tool gate → freshness window → hook→status switch) that lived in both `internal/session/instance.go` `UpdateStatus` and `internal/web/snapshot_hook_refresh.go`. Concrete divergences caught and locked by tests: codex `running` 20s window (CLI rejected, web accepted up to 2 min); claude `waiting` + acknowledged → idle (CLI dropped, web stuck forever); duplicated `IsClaudeCompatible(tool) || tool == "codex" || tool == "gemini"` tool gate now in `sessionstatus.IsHookEmittingTool`. v1.9.0 migrates only the web read-path (closes the active bug class); CLI / TUI / transition-daemon migrations follow in v1.9.1 per the plan's staged scope (PR #898, theme T1).

- **`flicker_detected` WARN.** New `internal/session/flicker_detector.go` watches per-session status transitions over a sliding 60s window. Emits one WARN per session per 60s cooldown when transitions exceed 3 — the six-flicker oscillation incident logged at Debug only would now surface at default log level. Wired into `internal/ui/home.go` at the existing `status_changed` site, only fires when `newStatus != oldStatus` so quiet sessions pay no cost (PR #900, theme T3).

- **`internal/safego` — `safego.Go(logger, name, fn)` panic-recovery helper.** Runs `fn` in a goroutine under a deferred `recover()`, logs panics at WARN with name + recovered value + runtime stack, then swallows. Applied to the 4 fire-and-forget goroutines in `internal/ui/home.go` that previously had no panic recovery (`startup_pipe_connect`, `startup_log_maintenance`, `apply_theme_to_sessions`, `conductor_clear_and_heartbeat`) — a single un-recovered panic in any of these previously killed the entire TUI. The 4 well-placed `recover()` arms already living at `home.go:2700-3000` are unchanged; this factors the same pattern into a reusable helper for the previously-unguarded sites (PR #901, theme T6).

- **`tmux.go:2517` defensive type-assertion guard.** Comma-ok form on the `singleflight.Do` result. The closure unconditionally returns `(string, nil)` today so the bare assertion couldn't panic, but the form was flagged as a load-bearing code smell if the closure is ever refactored. Pure hygiene; no behavior change (PR #901, theme T6).

- **MCP-per-scope cascade prevention.** On Linux+systemd hosts, each MCP child process now spawns inside its own transient user scope (`mcp-<owner>-<mcp>-<ts>.scope` under `mcp-pool.slice`) with `MemoryMax=1G`, `CPUWeight=50`, and `TasksMax=200`. Background: a 2026-05-08 cascade saw 43 simultaneous duplicate `@upstash/context7-mcp` instances accumulate inside the conductor's tmux scope (58.2 GB resident); when `user@1000` memory pressure crossed 50 %, systemd-oomd ranked cgroups by memory × pressure × pgscan and picked the conductor scope (largest by RSS) — SIGKILLing 604 processes in one shot, including the conductor itself. Per-MCP scopes give systemd-oomd a precise kill target so a misbehaving MCP becomes its own victim instead of dragging the orchestrator down. Gated behind `AGENT_DECK_MCP_ISOLATION` (default ON on Linux, OFF elsewhere); falls back to plain `exec.Cmd` when `systemd-run` is missing (containers, minimal images) or on macOS/Windows. Scope semantics use `systemd-run --scope`, which `execve`'s into the target command — so PID, file descriptors, env vars, process group, and the existing `Setpgid + SIGTERM-the-pgroup` cancel logic in `socket_proxy.go` all keep working unchanged. Wired into both stdio (`internal/mcppool/socket_proxy.go`) and HTTP (`internal/mcppool/http_server.go`) MCP launch paths. Eight new regression tests in `internal/mcppool/scope_launcher_test.go` and `scope_launcher_integration_test.go`, including a two-way correctness check (mutating `wrapMCPCommand` to drop the wrapper makes the integration test fail with the child landing back in the parent's scope — exactly the cascade pattern from the root cause analysis) (PR #902).

- **Phase-1 regression coverage (12 cases).** Twelve focused unit tests targeting v1.8.x ship-blockers and P0 use-case scenarios — test-only, no impl changes. Profile precedence (`prof-001/002/003`): full ladder explicit > `AGENTDECK_PROFILE` > `CLAUDE_CONFIG_DIR` > `config.json default_profile` > literal "default", plus the `profileFromClaudeConfigDir` direct table. Web hook overlay (`web-001/002/003`): `refreshSnapshotHookStatuses` is now end-to-end-asserted on `GET /api/menu` and `GET /api/session/{id}`; defensive shapes (nil snapshot, nil session, group items, empty loader) locked in. Send (`send-001/002`): `messageDeliveryToken` body-prefix contract + `verifyDelivery=true` large-prompt path. Rebind (`rebind-001`): `clearRebindMtimeGrace` 5s boundary. Wire format (`status-001/route-001/status-stop-001`): each `session.Status` value's lowercase JSON literal, ghost-session 404 negative path, STOPPED-stickiness through both GET handlers (PR #903, theme T8).

- **Phase-1 test infrastructure — 8 harnesses.** `internal/testutil/{crossfixture,fakeclock,fakeinotify,logassert,multiclienttmux,profilefixture,teatesthelper}` packages plus shared scaffolding. Unblocks the broader Phase-1 regression cells that need fake-tmux / fake-inotify / fake-clock seams (PR #916, theme T8).

- **8 of top-10 logging additions** (theme T3). `session_created` INFO, `status_changed` with `reason` field, `hook_event` INFO, `hook_file_corrupt` WARN, `tmux_setup_failed` WARN, `http_request` middleware INFO, `hash_fallback_used` once-per-session WARN, `session_status_cascade` summary INFO. The remaining two (`pipe_degraded` aggregated WARN, `capture_pane_subprocess_fallback` WARN-promotion) follow in v1.9.x (PR #914, theme T3).

### Changed

- **Sister-function consolidation: clusters S1, S2, S3** (theme T2). The four `GetClaudeConfigDir*` siblings at `claude.go:246/305/370/410` collapse into a single `Resolve` function (the anti-pattern that produced #881 profile divergence). The four tmux-session-liveness sites at `tmux.go:1949/300/2451` and `pipemanager.go:568` consolidate behind one helper, ending the 2s-cache-window family of bugs (#886 heartbeat parity). The four `CapturePane*` siblings (S3) likewise unify. Drift-detection guard test asserts each consolidated cluster shares one symbol — any future PR re-introducing a parallel implementation fails at test time instead of at user-report time (PR #913, theme T2).

### Deferred to v1.9.x

- **`chore(v1.9.x): three small followups`** (PR #905, explicitly v1.9.x by author): `1.7.99 → 9.9.99` sentinel in `update_nudge_test.go` (T4), GitHub webhook normalizers stop swallowing `json.Unmarshal` (T2/T3) — landed on main but not part of the v1.9.0 thematic scope.
- CLI / TUI / transition-daemon migration to `internal/sessionstatus/` (v1.9.0 migrates only the web read-path).
- Remaining two logging additions (`pipe_degraded`, `capture_pane_subprocess_fallback` promotion).
- Sister-function clusters S4–S12 (S1/S2/S3 ship in #913; the rest follow incrementally).
- Phase-1 integration / e2e cells that depend on harness wiring still in flight.

### Known issues

- `internal/costs::TestStore_TotalLastWeek_OnlyLastWeekEvent` exhibits a deterministic failure when the local clock is on a Monday in UTC. Same class of bug previously addressed by #859; flagged here for a follow-up issue. Does not affect built binaries — purely a test-fixture time-arithmetic edge case in a package untouched by v1.9.

## [1.8.3] - 2026-05-07

Hotfix bundle on top of v1.8.2. Three contributor PRs: a TUI inline-title regression and two conductor heartbeat-rules improvements bringing the OS heartbeat path to parity with `bridge.py`.

### Fixed

- **Inline pane title vanished between refreshes when the tmux pane-info cache went stale** ([PR #877](https://github.com/asheshgoplani/agent-deck/pull/877), thanks @borng). `refreshSessionRenderSnapshot` reads `tmux.GetCachedPaneInfo` on every rebuild, but only `backgroundStatusUpdate` refreshes that cache. When other rebuild paths (e.g. `processStatusUpdate`) ran past the 4 s freshness threshold, `GetCachedPaneInfo` returned `ok=false` and the rebuild zeroed `paneTitle` — the inline task suffix added in #474 (Claude `/rename`, spinner state) blinked to empty between successful ticks. Fixed by falling back to the previous snapshot's `paneTitle` on cache miss; the fallback re-reads the latest snapshot inside the per-instance branch to narrow the read-store race between concurrent rebuild goroutines. Adds two regression tests: `TestRefreshSessionRenderSnapshot_PaneTitleUpdatesEachRefresh` (fresh-cache contract) and `TestRefreshSessionRenderSnapshot_PaneTitlePreservedWhenCacheStale` (the regression pin, fails on un-fixed code).

- **`HEARTBEAT_RULES.md` silently ignored on hosts using the OS heartbeat daemon** ([PR #886](https://github.com/asheshgoplani/agent-deck/pull/886), thanks @nlenepveu). PR #218 externalized heartbeat policy into `HEARTBEAT_RULES.md` but only wired it into `conductor/bridge.py`. The second heartbeat path — `heartbeat.sh` generated from `conductorHeartbeatScript` and scheduled by systemd/launchd — never read the file, and bridge.py auto-disables its own loop when the OS daemon is detected. Net effect: on the default Linux/macOS path the rules existed, the docs referenced them, and the script that actually fired ignored them. Fixed by resolving `HEARTBEAT_RULES.md` with the same triple fallback (per-conductor → per-profile → global), appending the rules after a blank line when the file is non-empty, and switching the message prefix from `Heartbeat:` to `[HEARTBEAT]` to match bridge.py and the conductor template docs. `MigrateConductorHeartbeatScripts` rewrites `heartbeat.sh` automatically — no user action required.

- **No way to point a conductor at a project-repo `HEARTBEAT_RULES.md` without copying** ([PR #887](https://github.com/asheshgoplani/agent-deck/pull/887), thanks @nlenepveu). `agent-deck conductor setup` already supported `--policy-md` for `POLICY.md`, but the equivalent for the heartbeat rules file was missing even though both share the same per-conductor → per-profile → global lookup order. Added `--heartbeat-rules-md`, a direct mirror of `--policy-md`: it creates a symlink at `~/.agent-deck/conductor/<name>/HEARTBEAT_RULES.md` pointing at the user-supplied path, claiming the highest-precedence slot in the lookup order. Wired through `cmd/agent-deck/conductor_cmd.go` (flag + Usage block alongside `--policy-md`) and `internal/session/conductor.go` (`SetupConductor` / `SetupConductorWithAgent` accept `customHeartbeatRulesMD`, slotted right after `customPolicyMD`, reusing `createSymlinkWithExpansion` for `~` handling).

## [1.8.2] - 2026-05-07

Three real-bug fixes addressing top items from the priority survey: size-guard regression, tmux SIGSEGV adoption from a contributor branch, and TUI/web profile resolution divergence.

### Fixed

- **Size-guard rejected new sessions created by Claude `/clear`** ([#856](https://github.com/asheshgoplani/agent-deck/issues/856), [PR #883](https://github.com/asheshgoplani/agent-deck/pull/883)). Reported by @ZDreamer2. After `/clear` Claude wrote a fresh smaller jsonl that the size-guard refused to rebind to, leaving the TUI stuck on the old session. Fixed by adding an mtime-newer escape hatch: if the candidate jsonl is older by ≥5 s and the new one isn't, rebind regardless of byte size — preserves all existing flap-protection (where files seed within microseconds) while letting legitimate user-initiated `/clear` events through.

- **tmux SIGSEGV during ControlPipe shutdown on macOS Mac** ([#816](https://github.com/asheshgoplani/agent-deck/issues/816), [PR #882](https://github.com/asheshgoplani/agent-deck/pull/882), thanks @tarekrached). Cherry-picked from @tarekrached's `tarek/controlpipe-eof-clean-shutdown` branch — he ran 36/36 stress trials clean. Switches `ControlPipe.Close()` from a SIGTERM-then-grace fallback to a stdin EOF fast path with a 200 ms grace before falling back to soft-kill. Eliminates the upstream tmux #4980-class crash in real workflows.

- **TUI and web showed different sessions for the same user when `AGENTDECK_PROFILE` was set in env but not in `config.json` `default_profile`** ([#881](https://github.com/asheshgoplani/agent-deck/issues/881) [PR #884](https://github.com/asheshgoplani/agent-deck/pull/884)). The TUI/CLI inherit `AGENTDECK_PROFILE` from the parent shell; the web server read only `default_profile` from config. Same DB, two views — trust-killer. Fixed by unifying resolution: web now consults `AGENTDECK_PROFILE` first (matches TUI/CLI), falling back to `config.json`. Single source of truth.

## [1.8.1] - 2026-05-06

Hotfix bundle on top of v1.8.0. Five focused bug fixes — three from external contributors, two from accumulated triage.

### Fixed

- **`agent-deck session send` could silently drop prompts to sub-sessions** ([#876](https://github.com/asheshgoplani/agent-deck/issues/876), [PR #879](https://github.com/asheshgoplani/agent-deck/pull/879)). Reported by @DOKoenegras (v1.7.71). The verification loop in `sendWithRetryTarget` tracked positive delivery signals (active-status, paste-marker, message-in-pane) but treated their absence as success. Under timing races (sub-session spawned in quick succession, inner Claude TUI's input handler not yet mounted), every signal genuinely fails to fire and the loop returns `nil` after exhausting its 15s budget. Fixed by adding opt-in `verifyDelivery` to `sendRetryOptions`; default-on for the CLI's `defaultSendOptions()` and `noWaitSendOptions()` paths. When set, the loop now returns an error referencing #876 if no positive evidence is observed. Six new regression tests in `cmd/agent-deck/session_send_test.go`; two confirmed TDD red→green.

- **`bridge.py` failed to import on Python 3.8 (default WSL Ubuntu 20.04)** ([#864](https://github.com/asheshgoplani/agent-deck/issues/864), [PR #878](https://github.com/asheshgoplani/agent-deck/pull/878)). Reported by @JMBattista. Runtime use of `Coroutine` from `collections.abc` (PEP 585 subscript) failed on Python 3.8 with `TypeError: 'ABCMeta' object is not subscriptable`. Fixed by importing `Coroutine` from `typing` instead. Added `conductor/tests/test_python_compat.py` (AST scan for runtime PEP 585 subscripts) and `.github/workflows/python-compat.yml` (matrix on Python 3.8/3.9/3.10/3.11/3.12) so this can't regress.

- **Homebrew install verification** ([#873](https://github.com/asheshgoplani/agent-deck/issues/873), [PR #878](https://github.com/asheshgoplani/agent-deck/pull/878)). Reported by @Wolfsrudel. Live infrastructure was already healthy on v1.8.0 (goreleaser brews block fired correctly, formula present at `asheshgoplani/homebrew-tap`); the original report predates that fix. Added `scripts/verify-homebrew-install.sh` (8 checks: tap reachable, formula present, version matches latest release, all asset URLs resolve, README install command unchanged) and `.github/workflows/homebrew-verify.yml` (runs on PRs touching install docs / goreleaser, on every release tag, weekly cron) so future drift gets caught.

- **TOCTOU race in worktree setup script executable-bit dispatch** ([PR #861](https://github.com/asheshgoplani/agent-deck/pull/861), thanks @spawnia). `buildSetupCmd` re-stat'd the script after `findWorktreeSetupScript` had already statted it, opening a window where mode bits could change between calls. Fix captures `os.FileMode` once at discovery and threads it through. Internal-only signature change; public `CreateWorktreeWithSetup` API unchanged. New test `TestFindWorktreeSetupScript_PresentExecutable` validates the captured mode.

- **`~` in worktree `path_template` was treated as a literal directory** ([PR #863](https://github.com/asheshgoplani/agent-deck/pull/863), thanks @spawnia). `resolveTemplate` did not expand `~` so configured paths like `~/.agent-deck/worktrees/{repo}/{branch}` resolved to nonsense like `/home/user/project/~/.agent-deck/worktrees/...`. `GenerateWorktreePath` already had the right expansion; this realigns `resolveTemplate` with it. Includes a regression test that fails with the literal-`~` path before the fix.

- **`%` filter exclude-set is now configurable; active-filter hint is highlighted** ([PR #874](https://github.com/asheshgoplani/agent-deck/pull/874), thanks @borng). Resolves [#491](https://github.com/asheshgoplani/agent-deck/issues/491) / [#516](https://github.com/asheshgoplani/agent-deck/issues/516). Adds `[display].active_filter_excludes` config — default `["error", "stopped"]` preserves existing behavior; opt in to `["error"]` to keep stopped/closed sessions visible. The pill bar's dim state, `matchesStatusFilter`, and per-frame hint render all consult the same exclude set. The `$` keybinding alignment between TUI/MD docs/UI hint is a follow-up; see borng's comment on PR #874.

## [1.8.0] - 2026-05-06

WebUI redesign — five-zone responsive layout. Ships PR-B ([PR #860](https://github.com/asheshgoplani/agent-deck/pull/860)) on top of every accumulated v1.7.81-v1.7.83 hotfix that the redesign was originally targeted at. Users running v1.7.83 still saw the pre-redesign UI; v1.8.0 is the version where the new shell actually reaches them.

### Added

- **Five-zone AppShell** — top bar, left rail, main pane, right rail, mobile tab bar. Replaces the prior two-pane layout. Tablet (~820px) and phone (<720px) breakpoints documented in the playwright `chromium-tablet` / `chromium-phone` projects.
- **RightRail panel** — pulled session-context affordances out of the main pane into a dedicated rail (toggleable on tablet, hidden on phone in favor of the bottom tab bar).
- **MobileTabs** — bottom tab bar that surfaces the rail/main switching that desktop gets via the side rails.
- **CommandPalette redesign** — restyled chrome consistent with the new dialog system.
- **Restyled dialogs** — `CreateSession`, `Confirm`, `GroupName` move to the new design tokens; new dialog header/footer rhythm.
- **Restyled panels** — `Toast`, `ToastHistoryDrawer`, `SettingsPanel`, `EmptyState`, `TerminalPanel` chrome, `CostDashboard` chrome.
- **Design tokens** — `internal/web/static/app/design-tokens.css` extracts color / spacing / radius primitives consumed by the redesigned components. Tailwind output regenerated against the new source globs.
- **`/api/profiles` + `/api/system/stats`** — new GET endpoints powering `ProfileDropdown` (display-only by design) and the redesigned `StubPane`.

### Changed

- **Pre-redesign components removed.** The legacy two-pane chrome and its assets are gone — there is no `?legacy` toggle. Anyone pinning to an older bundle should pin to the v1.7.83 release artifacts.
- **Visual-baseline screenshots regenerated** for the new shell across desktop/tablet/phone projects.

### Fixed

- **Cold-load `profileSignal` no longer flashes "personal" before the API resolves** — initial render now defers the dropdown label until `/api/profiles` responds, so users on a non-personal profile don't see a one-frame flicker.
- **`TerminalPane` stays mounted across tab switches** — orphan signal exports that survived the redesign port were removed; tab switches now preserve PTY state instead of remounting and dropping the connection.

### Notes

- **Profile switcher is display-only.** `ProfileDropdown` shows the active profile but does not switch profiles from the web UI. Switching is still done via the `-p` / `--profile` flag at `agent-deck` invocation time. Surfacing read-only state was a deliberate scoping choice for v1.8.0.
- **Bundles every v1.7.81-v1.7.83 hotfix.** Multi-client tmux size mismatch ([#866](https://github.com/asheshgoplani/agent-deck/pull/866)), web `/api/sessions` waiting-status divergence ([#867](https://github.com/asheshgoplani/agent-deck/pull/867)), `TestTmuxPTYBridgeResize` CI skip ([#871](https://github.com/asheshgoplani/agent-deck/pull/871)) are all included — those releases shipped on top of the pre-redesign UI; v1.8.0 is where they meet the new shell.
- **Stack stays Preact + htm + signals.** No framework rewrite, no new dependencies. The redesign reorganizes layout and chrome only.

## [1.7.83] - 2026-05-06

Unblocks the release pipeline that failed twice on `TestTmuxPTYBridgeResize`.

### Fixed

- **CI-only test flake blocking goreleaser** ([PR #871](https://github.com/asheshgoplani/agent-deck/pull/871)). `TestTmuxPTYBridgeResize` asserts a WebSocket resize message propagates through the bridge's attach-client PTY all the way to the tmux session geometry. On CI's headless GitHub Actions runner, the attach-client PTY never reaches the requested 120×40 size — `pty.Setsize` is called locally but tmux's view of the client size stays at 80×24. Verified-working on real PTYs (macOS/Linux desktops). The production fix shipped in #866 stays covered by `Session.Start` tests in `internal/tmux`. This is a CI-environment workaround, not a production code change. Skipped only when `CI=true` or `GITHUB_ACTIONS=true`. Surfaced when v1.7.81 and v1.7.82 release pipelines both failed on this test.

Note: v1.7.81 and v1.7.82 tags exist on GitHub but no Release was ever published for either — both phantom tags. v1.7.83 is the proper landing of all three accumulated hotfixes (size-mismatch, status-divergence, CI test fix).

## [1.7.82] - 2026-05-05

Bundled hotfix release. Supersedes the v1.7.81 tag: that tag was created but no GitHub Release was ever published — the goreleaser pipeline failed on a CI-only test bug ([run 25395639116](https://github.com/asheshgoplani/agent-deck/actions/runs/25395639116)) before the binaries could be uploaded. v1.7.82 ships the v1.7.81-intended multi-client tmux size fix, the test fix that unblocks the release pipeline, and a separately-discovered status-divergence fix for the web UI.

### Fixed

- **Multi-client size mismatch ("dots in the window") between web UI and direct tmux clients** ([PR #866](https://github.com/asheshgoplani/agent-deck/pull/866)). Two contributing bugs combined: tmux's default `window-size latest` policy snapped the window to whichever client most recently sent input, and `(*tmuxPTYBridge).Resize` issued an explicit `tmux resize-window -x N -y M` on every browser FitAddon resize, which per `man tmux` implicitly flips the session option to `window-size=manual`. Together this dragged native attach clients (Ghostty, iTerm) to the web viewport's geometry and pinned them there. Fixed in two places: `internal/tmux/tmux.go` now sets `window-size=largest` (session) + `aggressive-resize=on` (window) per session at `Session.Start`, gated through the existing `[tmux] options` config-override mechanism so users can opt out; `internal/web/terminal_bridge.go` no longer issues `tmux resize-window` from `Resize` (the local `pty.Setsize` keeps xterm.js's grid correct), and the `-f ignore-size` flag was dropped from `tmuxAttachCommand` (no longer needed since the web client now participates in the `largest` arbitration alongside native clients). Smaller clients see clipped content rather than dragging the window. New integration test `TestSession_MultiClientSizePolicy_Integration` asserts both options are set after `Session.Start`. See tmux issue [#2594](https://github.com/tmux/tmux/issues/2594) for the upstream pattern. *(Originally targeted v1.7.81; the release pipeline failed on the test bug below before the binaries shipped.)*

- **`TestTmuxPTYBridgeResize` failed in the CI release pipeline, blocking the v1.7.81 goreleaser run** ([PR #869](https://github.com/asheshgoplani/agent-deck/pull/869)). The test created its tmux session manually without the `window-size=largest` option that the production code path now sets at `Session.Start` (PR #866). On CI's headless tmux, the default `window-size latest` policy interacts differently with the test's resize sequencing than on a developer machine, surfacing a flake that local runs never saw. Fix sets `window-size=largest` on the test session up-front so the test environment matches production. Verified with `go test -run TestTmuxPTYBridgeResize ./internal/web/` locally and on CI.

- **Web `/api/sessions` reported `error` for sessions whose hook file said `waiting`, while `agent-deck list --json` reported `waiting` for the same sessions at the same instant** ([PR #867](https://github.com/asheshgoplani/agent-deck/pull/867)). Root cause: the live web reads from `MemoryMenuData`, an in-memory snapshot pushed by the TUI's `publishWebSessionStates`. The TUI's view of `Instance.hookStatus` is fed by `StatusFileWatcher` (inotify); when an inotify event is dropped (queue overflow under load — 1100+ hook files in `~/.agent-deck/hooks/` is enough to hit this in steady state) the TUI's `hookStatus` stays stale, the hook fast-path freshness window expires, `Instance.UpdateStatus` falls through to tmux pane heuristics, and the published Status flips to `error`. The CLI does not have this gap because `agent-deck list --json` reads each hook file from disk per call via `session.RefreshInstancesForCLIStatus`. Fix adds `internal/web/snapshot_hook_refresh.go` that re-applies the hook fast-path Status mapping (matching `Instance.UpdateStatus`'s switch on `hookStatus`) to the cached `MenuSnapshot` before the GET handlers (`/api/sessions`, `/api/menu`, `/api/session/{id}`) serialize it. Stopped sessions are never overridden (user-intentional). Fresh hooks (within the 2-min `hookFastPathWindow`) override any non-stopped state. Stale `waiting` hooks specifically override snapshot=`error` because Claude's "waiting" state is durable across hook event gaps — a Stop hook that fired hours ago without a follow-up UserPromptSubmit means Claude is still at the prompt, exactly the case the CLI captures via tmux pane-title heuristics that the web cannot reach without per-request subprocesses. Live before/after on a system with 21 waiting sessions: web reported `waiting=0` before the fix, `waiting=21` after (CLI reported 21 throughout).

  Test coverage in `internal/web/snapshot_hook_refresh_test.go`: a regression test (`TestParity_WaitingStatusFlowsThroughHandler`) reproduces the exact production divergence by seeding a snapshot with `Status: StatusError` and an in-memory hook overlay saying `waiting`, then asserting `GET /api/sessions` returns `waiting`; this test fails before the fix and passes after. A property test (`TestRefreshSnapshotHookStatuses_NoHookFilePreservesAllStatuses` and the parallel `TestParity_AllStatusesPreservedThroughGetSessions`) iterates all six `session.Status` enum values (`StatusRunning`, `StatusWaiting`, `StatusIdle`, `StatusError`, `StatusStarting`, `StatusStopped`) and asserts each round-trips through the API unchanged when no hook overlay applies — locking the contract that adding a new Status without wiring the web fails the build. Plus targeted unit tests for stale/fresh override semantics, stopped-stickiness, and shell-tool no-op.

### Notes

- **v1.7.81 was a phantom tag.** The git tag `v1.7.81` exists in the repository (created by [PR #868](https://github.com/asheshgoplani/agent-deck/pull/868) merging) but no GitHub Release was ever published under that tag because the goreleaser workflow failed on the `TestTmuxPTYBridgeResize` test (now fixed in PR #869). The tag is left in place as a historical record. v1.7.82 is the proper landing of the v1.7.81-intended fixes plus the test fix and one additional status-divergence fix.

## [1.7.81] - 2026-05-05

Hotfix for a multi-client tmux size-negotiation bug that caused dot-filled void cells when the web UI and direct `tmux attach` clients were both connected to the same agent-deck session at different geometries.

### Fixed

- **Multi-client size mismatch ("dots in the window") between web UI and direct tmux clients.** Two contributing bugs combined: tmux's default `window-size latest` policy snapped the window to whichever client most recently sent input, and `(*tmuxPTYBridge).Resize` issued an explicit `tmux resize-window -x N -y M` on every browser FitAddon resize, which per `man tmux` implicitly flips the session option to `window-size=manual`. Together this dragged native attach clients (Ghostty, iTerm) to the web viewport's geometry and pinned them there. Fixed in two places: `internal/tmux/tmux.go` now sets `window-size=largest` (session) + `aggressive-resize=on` (window) per session at `Session.Start`, gated through the existing `[tmux] options` config-override mechanism so users can opt out; `internal/web/terminal_bridge.go` no longer issues `tmux resize-window` from `Resize` (the local `pty.Setsize` keeps xterm.js's grid correct), and the `-f ignore-size` flag was dropped from `tmuxAttachCommand` (no longer needed since the web client now participates in the `largest` arbitration alongside native clients). Smaller clients see clipped content rather than dragging the window. New integration test `TestSession_MultiClientSizePolicy_Integration` asserts both options are set after `Session.Start`. See tmux issue [#2594](https://github.com/tmux/tmux/issues/2594) for the upstream pattern.

## [1.7.80] - 2026-05-05

WebUI overhaul Phase 1 + one small Claude-session UX fix.

### Added

- **WebUI test infrastructure + TUI⇄web parity matrix (PR-A of WebUI overhaul, [PR #804](https://github.com/asheshgoplani/agent-deck/pull/804)).** Foundation PR for the WebUI redesign — pure test infrastructure with no design changes. Adds Vitest unit tests (`tests/web/unit/`, jsdom + @testing-library/preact, 11 specs against `api.js` + `state.js`), Playwright e2e + screenshot regression (`tests/web/e2e/`, 279 specs across 3 viewports — smoke, parity-actions with behavioral assertions for groups/settings/cost/push, parity-state, visual baselines), an in-memory web fixture binary (`tests/web/fixtures/cmd/web-fixture/main.go`) hardened against stale-server false-passes (OS-allocated ephemeral port + 16-byte random startup token + pid verification via `/__fixture/whoami`), the TUI ↔ web parity matrix at `tests/web/PARITY_MATRIX.md` cataloging 47 actions and ~50 state fields (surfaces a 64% action gap and 76% state-field gap from TUI to web) — tests now iterate the full matrix instead of a hard-coded subset, fail explicitly when any TUI/web row drifts, a Go runtime sync-invariant test at `internal/web/parity_test.go` that fires actions through both the HTTP surface and the mutator and asserts equal observable state including group create/rename/delete, `Makefile` targets (`test-web`, `test-web-unit`, `test-web-e2e`, `test-web-install`), and a `.github/workflows/web-tests.yml` CI workflow. Lifecycle endpoints get positive parity tests; missing endpoints get "stay missing" regression guards so any silent addition fails the build until the matrix is updated in lockstep. Three rounds of dual-review (Claude + Codex sibling-topology) drove the test-fidelity hardening. Stack stays Preact + htm + signals (already vendored). PR-B (visual redesign) builds on top of this.

### Fixed

- **Persist Claude New Session defaults** ([PR #853](https://github.com/asheshgoplani/agent-deck/pull/853), thanks @yaroshevych). Three new TOML keys on `[claude]` (`extra_args`, `use_chrome`, `use_teammate_mode`) persisted on Claude session creation and replayed via `SetDefaults`. Backward compatible: missing keys load as zero values. Note: every New Session creation now overwrites `cfg.Claude.DangerousMode / AllowDangerousMode / AutoMode` with whatever the dialog held — by design, but a hand-edited `dangerous_mode = true` in `config.toml` will flip if the box is unchecked.

## [1.7.79] - 2026-05-01

Two TUI polish fixes from @AdamiecRadek (their 5th and 6th PR landing this week — #813→#814 pricing, #818→#819 cost line, #836→#837 context window, #846, #847).

### Fixed

- **Session reorder (`K` / `J`, `Shift+Up` / `Shift+Down`) required multiple key presses to produce a visible move when sub-sessions of different parents were interleaved in a group.** `MoveSessionUp` / `MoveSessionDown` swapped with the immediate slice neighbor, but the render path re-buckets sub-sessions under their parents, so a swap with a non-sibling produced zero visible change. Fixed by walking the slice for the previous/next session with the same `ParentSessionID` (top-level peers treat each other as siblings, sub-sessions reorder among same-parent siblings only). One key press now always produces a visible move when one is possible. Tests in `internal/session/groups_test.go` cover the interleaving case, the first-sibling no-op, and the top-level-skips-subs case.
- **Help overlay (`?`) had broken column alignment when descriptions were longer than the description column.** `dialogWidth` defaulted to 48, leaving ~26-32 chars for descriptions; anything longer wrapped at column 0 and shredded the two-column layout (key | description). Fixed by raising `dialogWidth` to 70 by default (scaling to 80 on terminals ≥ 100 cols, shrinking only on narrow terminals) and adding a `wrapWithHangingIndent` helper so any description that still doesn't fit wraps with continuation lines aligned under the description column. The four worst offenders ("Next / prev session in current group", "Jump to Nth session in current group", "First / last session in current group", "Filter search scoped to current group") were also shortened (`current group` → `group`), as were "Edit session settings (title/color/notes/command/...)" and "Quick approve (send '1' to Claude session)". Test coverage for `wrapWithHangingIndent` in `internal/ui/help_test.go`.

## [1.7.78] - 2026-05-01

P0 hotfix for a data-loss bug in submodule worktree handling.

### Fixed

- **🚨 DATA LOSS: deleting a session whose worktree resolved to a submodule's gitdir destroyed the submodule's git data** ([PR #844](https://github.com/asheshgoplani/agent-deck/pull/844), thanks @plutohan for the catch and the fix). `git worktree list --porcelain` from inside a plain submodule reports the **gitdir** (`<super>/.git/modules/<name>`) as the worktree path for the main checkout, not the actual `<super>/<name>` working tree. Three flows (`agent-deck add -w`, `agent-deck launch -w`, TUI new-session with worktree enabled) consumed that path as `Instance.ProjectPath` and the tmux `-c` cwd. Sessions then dropped users inside the gitdir where source files don't exist, and worse — deleting the session via `session remove --force` invoked `RemoveWorktree(force=true)`, whose force-fallback called `os.RemoveAll(worktreePath)`, destroying the submodule's git history. Reproduced in the reporter's environment. Two-layer fix: (1) **prevention** — `parseWorktreeList` normalizes each non-bare entry through `git rev-parse --show-toplevel`, returning the actual working tree even when invoked from inside a gitdir; all three call sites and any future caller of `ListWorktrees` / `GetWorktreeForBranch` get the correct path; (2) **defense-in-depth** — `RemoveWorktree` refuses the `os.RemoveAll` fallback when the target path is structurally a git directory (`.git` basename, `.git/modules/<sub>`, `.git/worktrees/<wt>`, or bare repo via `IsBareRepo`). This catches stale session rows persisted before the prevention fix — they now error on delete instead of nuking git internals. 4 new tests cover the data-loss regression gate, the prevention invariant, and the defense-in-depth coverage of all gitdir-shaped paths. Out-of-scope follow-up flagged by reporter: TUI fork-with-reused-worktree path at `internal/ui/home.go:8441` updates `WorktreePath` but not `WorkDir`, leaving fork sessions with the originally-generated path as cwd — unrelated to submodules, separate concern.

**If you create sessions in submodules, upgrade to v1.7.78 immediately** — the prevention fix stops new sessions from getting the broken path; the defense-in-depth catches existing stale session rows on delete.

## [1.7.77] - 2026-05-01

Hotfix re-cut of v1.7.76. The v1.7.76 tag exists on the repo but no binaries were ever published — release CI failed on a chunked-read edge case in the SS3 reader added in #840 (rebased from #815). v1.7.77 contains all of v1.7.76 plus the chunked-read fix.

### Fixed

- **`csiuReader` flushed lone ESC at chunk boundary, breaking SS3 detection across split reads** ([PR #842](https://github.com/asheshgoplani/agent-deck/pull/842)). When `\x1b` arrived in one Read() chunk and `OH` in the next, the translator emitted ESC immediately and treated `OH` as plain bytes, skipping the SS3 → CSI Home rewrite. Fix mirrors the existing ESC-O-at-buffer-end pattern: when not final, buffer the lone ESC and wait for the next chunk; on final flush emit ESC as-is to preserve standalone-escape semantics. `TestCSIuReader_SS3HomeEnd_ChunkedRead/SS3_Home_split_between_ESC_and_OH` (added in #840) now passes — locked the regression that blocked v1.7.76's release CI.

(All v1.7.76 entries below carry forward unchanged — see "1.7.76" section for the polish + community-bug bundle that this release re-cuts.)

## [1.7.76] - 2026-05-01

Polish + community-bug bundle the day after v1.7.75. Three contributor fixes (Hristo, AdamiecRadek diagnosis, strofimovsky), three WebUI bug fixes from JMBattista combined into one PR, and a v1.7.74 follow-up I caught during production verification. All of #783/#784 + the busy-retry follow-up went through Claude+Codex dual-review (with codex trust pre-registration so peer review actually worked this time). Dual-review pipeline notes: codex-as-sibling topology works; codex-as-child-of-claude-worker hits sub-of-sub spawn limits.

### Fixed

- **Delete confirmation dialog focus trap broken; Enter re-fired the action** (thanks @JMBattista for [issue #784](https://github.com/asheshgoplani/agent-deck/issues/784)). The HTML `autofocus` attribute on the Cancel button was unreliable in Preact when the dialog re-rendered into an existing tree, so focus stayed on the row's Delete button — pressing Enter to "confirm cancel" instead re-triggered Delete (or worse, double-acted). Fix replaces `autofocus` with `useRef` + `useEffect(() => ref.current.focus(), [])`, adds `role="dialog"` + `aria-modal="true"` for a11y, and wires Esc keydown on the panel (Esc dismissal in `useKeyboardNav.js` preserved).

- **Hover toolbar overlapped tool/cost labels in session list** (thanks @JMBattista for [issue #783](https://github.com/asheshgoplani/agent-deck/issues/783)). The absolute-positioned action toolbar (`absolute right-2`) covered the inline tool label rendered in flow when hovering a row. Fix introduces a single `toolbarVisible` predicate and applies `invisible` (preserves layout, hides paint) to the metadata spans when toolbar is showing.

- **Disconnected sessions showed raw error tokens instead of actionable UX** (thanks @JMBattista for [issue #782](https://github.com/asheshgoplani/agent-deck/issues/782)). When a session's tmux died, the WebUI rendered `[error:TMUX_SESSION_NOT_FOUND]` repeatedly with no recovery path. Fix adds a `Hint` field to `wsServerMessage` with actionable copy on the error, stops the reconnect loop on that code, and renders a single fatal banner with a "Restart session" button that calls `POST /api/sessions/:id/restart`. Codex peer review caught a missing `reconnectKey` state — added to force terminal re-init after restart. Now reachable end-to-end since web mutations were re-enabled in v1.7.75 (#785).

- **Session Analytics context bar showed wrong percentage for `claude-opus-4-7`** (thanks @AdamiecRadek for diagnosing [issue #836](https://github.com/asheshgoplani/agent-deck/issues/836)). The `Context [bar] N%` gauge rendered ~5x too high for opus-4-7 because the model→context-window prefix table in `internal/session/analytics.go` was missing the 4-7 entry, falling through to the 200K default. Concrete impact: 145K used → bar read 72.6% instead of correct 14.5%. Fix adds `{"claude-opus-4-7", 1000000}` placed before the 4.x fallback (table walk is order-sensitive) and extends `TestContextWindowForModel` with two 4-7 cases. AdamiecRadek's third clean model-spec data catch in this cycle (after #813 pricing and #818 templated cost line).

- **TUI `New Session` dialog had no `copilot` preset; typing `copilot` created a shell session** (thanks @Hristo Dinkov for [PR #835](https://github.com/asheshgoplani/agent-deck/pull/835)). Same class of oversight as `pi` (fixed in v1.7.32 via #674): copilot was added as a first-class tool in v1.7.26 but two TUI call sites were missed. Fix adds `copilot` to both `createSessionTool`'s switch and `buildPresetCommands`' preset list, with regression tests for both.

- **`scheduleBusyRetry`'s success path didn't terminate fingerprint, causing repeated `sent` re-fires** ([#824](https://github.com/asheshgoplani/agent-deck/issues/824) follow-up). Caught during v1.7.74 production verification: a child sitting in `waiting` while parent was busy would defer-retry, eventually succeed, but the queue still re-fired the same fingerprint up to 5 times because v1.7.74's `markTerminated` only ran on exhaustion (give up), not on success. Concrete evidence: child `384aa29c` had 5× `deferred_target_busy` + 5× `sent` records all at the same timestamp. Fix adds 1-line `n.markTerminated(event)` to the success branch + new `TestQueue_SuccessfulRetryMarksTerminated` regression. Codex peer agreed SAFE_TO_MERGE under sibling-topology.

### Added

- **Terminal navigation keys in session list** (thanks @strofimovsky for [PR #815](https://github.com/asheshgoplani/agent-deck/pull/815) → #840). Session list now accepts `Home` / `End` (jump to first / last item) and `PgUp` / `PgDn` (half-page aliases of existing `Ctrl+U` / `Ctrl+D`). Fills a gap where no single-key jump-to-bottom existed since `G` opens global search. `Home` / `End` also scroll the help overlay. Follows the same side-effect contract as the pagination handlers (preview scroll reset, navigation-activity mark, debounced preview fetch). PR was rebased onto current main (CHANGELOG conflict against v1.7.74/75 entries) preserving original authorship.

- **iTerm2 SS3 Home/End fix for direct SSH** (companion to #840). iTerm2's default macOS profile emits Home/End as SS3 application-mode sequences (`ESC OH` / `ESC OF`) on direct SSH. Bubble Tea's decoder covers xterm/vt220/urxvt variants but not SS3 — `csiuReader.translate` now rewrites `ESC OH` → `ESC [H` and `ESC OF` → `ESC [F` before bytes reach Bubble Tea. All other `ESC O*` sequences pass through unchanged. Verified unchanged for iTerm2 → SSH → Screen path.

- **Tailscale recommendation for reaching services in remote sessions** ([PR #832](https://github.com/asheshgoplani/agent-deck/pull/832)). New section in README's Remote Sessions docs explaining why agent-deck does not ship native SSH `-L`/`-R` port forwarding: Tailscale solves the same problem (reach a service on the remote box from your laptop) more robustly with no per-session config and no `ControlMaster` edge cases. Closes the documentation gap left by the maintainer-decline of #800/#792.

## [1.7.75] - 2026-04-30

Community quality-of-life bundle. Four contributor PRs landing the day after the v1.7.74 hotfix: regression fix for web mutations broken since v1.7.71, an SSH start-failure cleanup compensation, an `add` ergonomics fix for SSH-piped paths, and a configurable cost status-line. All four were dual-reviewed (Claude + Codex peer reviewer) before merge — first run of the dual-model review pipeline.

### Fixed

- **Web mutations disabled by default since v1.7.71; restart/delete buttons returned 403/503** (thanks @JMBattista for [issue #781](https://github.com/asheshgoplani/agent-deck/issues/781) → [PR #785](https://github.com/asheshgoplani/agent-deck/pull/785)). Two compounding bugs: `WebMutations` defaulted to `false` in the config struct, and `buildWebServer` never called `SetMutator` so even an explicit-true config did nothing. Fix flips the default back to `true` (matching pre-#519 behavior), wires `ui.NewWebMutator(homeModel)` into the only `buildWebServer` call site in `main.go`, adds `*bool` TOML pattern to distinguish "absent" from "explicit false", and ships 6 regression tests including `TestBuildWebServer_WiresMutator` + `HasMutator()` to lock against re-introduction. `--read-only` CLI flag still forces mutations off; loopback-only listener and existing Token gate unchanged.

- **`agent-deck add` failed on `~` and `$VAR` in positional path arg over SSH** ([issue #820](https://github.com/asheshgoplani/agent-deck/issues/820), thanks @paskal for [PR #821](https://github.com/asheshgoplani/agent-deck/pull/821)). Interactive shells expand `~` before exec, but `ssh user@host "agent-deck add ~"` passes the literal tilde — `filepath.Abs` then treated `~` as a literal directory name. Fix routes the positional path through the existing `session.ExpandPath` helper (correctly orders env-var expansion → tilde expansion). The `.` shortcut still fast-paths to `os.Getwd()` so error semantics on cwd-failure are preserved. Table-driven regression test covers `.`, `~`, `~/foo`, `$HOME`, `$HOME/bar`, absolute, and relative paths.

- **Orphan remote session row when SSH `session start` fails** (thanks @paskal for [PR #822](https://github.com/asheshgoplani/agent-deck/pull/822)). The two-step `add` + `session start` SSH flow could leave a session row in agent-deck's state.db when the start failed (e.g. flaky network), with no way to retry. Fix adds a compensation step in `CreateSession`'s start-failure branch that calls `DeleteSession` with a fresh `context.Background()` + 10s timeout — correct choice since upstream `ctx` cancellation is often *what caused* the start failure. Best-effort (`_ = DeleteSession`) so a still-broken network doesn't surface two errors at once. Two new tests via a `runFn` injection cover both failure and happy paths without restructuring production code.

### Added

- **Configurable status-line cost template** ([#818](https://github.com/asheshgoplani/agent-deck/issues/818) → [#819](https://github.com/asheshgoplani/agent-deck/pull/819), thanks @AdamiecRadek). The home status-bar cost segment is now driven by `[costs].cost_line_template` with optional per-profile override at `[profiles.<name>.costs].cost_line_template`. Seven cost variables supported: `{cost_today}`, `{cost_yesterday}`, `{cost_this_week}`, `{cost_last_week}`, `{cost_this_month}`, `{cost_last_month}`, `{cost_projected}`. Unknown placeholders pass through literally. `cost_line_hide_when_zero` (default true) preserves the prior auto-hide behavior. New `Store.TotalYesterday`, `TotalLastWeek`, `TotalLastMonth` helpers underpin the new variables. 42 new tests cover boundary cases, nil/empty config, profile-vs-global resolution chain, and TOML round-trip.

## [1.7.74] - 2026-04-30

Hotfix bundle for two notify-daemon regressions that surfaced during v1.7.73 production verification on the maintainer host. Both fixes ship together because the SQLite leak masked the dedup behavior — without the leak fix, the daemon wedged before the dedup test could complete.

### Fixed

- **`notify-daemon` leaked one SQLite connection per dispatch + per queue-drain (~34/min, wedges in hours)** ([#827](https://github.com/asheshgoplani/agent-deck/issues/827) → [#828](https://github.com/asheshgoplani/agent-deck/pull/828)). Two call sites in `internal/session/transition_notifier.go` opened a fresh `Storage` via `NewStorageWithProfile` per invocation but never closed it: `prepareDispatch` (every event) and `liveTargetAvailability` (every queue drain). Forensic evidence on the maintainer host: 2h40min uptime daemon held 1117 open FDs to `state.db` plus 1117 to `state.db-wal`, stack stuck in `futex_do_wait` from accumulated WAL/mutex contention, transition log silent for 38 minutes despite live activity. Fix adds `defer storage.Close()` at both sites — 2 lines of source change. Two new `Test*_NoFDLeak` regression tests assert FD count stays flat across N synthetic dispatches (RED on parent: delta=400; GREEN on fix: delta≈0). This is the actual root cause behind several "events stop arriving after a while" reports — the v1.7.73 dedup work in [#807](https://github.com/asheshgoplani/agent-deck/pull/807) reduced the symptom (duplicate spam) but the underlying daemon wedge remained until this fix.

- **Inbox + missed-log emitted duplicate entries; top-level conductor self-suppress missed empty-parent case; exhausted busy-retries re-fired indefinitely** ([#824](https://github.com/asheshgoplani/agent-deck/issues/824) → [#825](https://github.com/asheshgoplani/agent-deck/pull/825)). Three sub-bugs in v1.7.73's [#807](https://github.com/asheshgoplani/agent-deck/pull/807) inbox+retry pipeline, all surfaced by multi-conductor production audit: (1) the same fingerprint (sha256 of child_id|from|to|timestamp_unixnano) could be written 13× to one inbox file, (2) `prepareDispatch`'s self-suppress only matched `parent==self` but real top-level conductors also have empty `parent_session_id` plus a `conductor-` title prefix, so they kept firing `dropped_no_target` events back to themselves, (3) `scheduleBusyRetry`'s exhaustion path logged to `notifier-missed.log` but did not remove the event from the deferred queue, so the queue re-fired the same event indefinitely (notifier-missed.log captured 7 re-fires of the same child in 16 seconds during the audit). Fix introduces an `EventFingerprint` helper, a process-local `missedSeen` dedup map, a `terminatedFingerprints` set with `markTerminated`/`isTerminated`, an early-return on terminated events in `EnqueueDeferred`, exhaustion-path queue eviction in `scheduleBusyRetry`, and a new self-suppress branch in `prepareDispatch` keyed on `child.Title` startsWith `conductor-` AND empty `child.ParentSessionID` (orphan WARN no longer fires for the root). Seven new regression tests, all RED-then-GREEN under strict TDD.

### Added

- **Multi-conductor event-delivery regression harness** ([#826](https://github.com/asheshgoplani/agent-deck/pull/826)). `tests/eval/scripts/multi_conductor_event_delivery_test.sh` plus a Go wrapper at `internal/session/multi_conductor_delivery_test.go` (build-tag-gated `//go:build multi_conductor`) enumerate every conductor on the host (regex `^conductor-|^agent-deck$`), spawn a disposable child in each conductor's group, drive a `running → waiting` transition, then audit `transition-notifier.log` + per-conductor inbox + `notifier-missed.log` for the four contracts from #824: a `delivery_result=sent` record exists, the same fingerprint appears exactly once in the log, the conductor's inbox holds at most one entry per fingerprint, and the missed log holds at most one re-fire entry per child. Output: per-conductor PASS/FAIL markdown report under `tests/eval/reports/`. Skips cleanly when zero conductors are present (CI default). Caught the original `-parent` flag misuse in its own first run.

## [1.7.73] - 2026-04-30

Resilience pass. Nine community-and-internal PRs addressing real user-impacting bugs across event delivery, perf, hooks, headless contexts, defensive timeouts, and pricing accuracy. Five external contributors merged this cycle: @vedantdshetty (5 PRs), @amkopyt, @AdamiecRadek, @strofimovsky, plus internal fixes.

### Fixed

- **Transition-notifier silently dropped 97-98% of child-session events** ([#805](https://github.com/asheshgoplani/agent-deck/issues/805) → [#807](https://github.com/asheshgoplani/agent-deck/pull/807)). Two underlying causes: orphan-on-creation children (empty `parent_session_id` from env-var drop in worktrees, sandboxes, watchdogs) and deferred-busy events that didn't retry reliably. Fix introduces per-conductor inbox file at `~/.agent-deck/inboxes/<parent-session-id>.jsonl`, retry-with-backoff on busy (5s / 15s / 45s), top-level conductor self-suppress, orphan WARN once per child, and a new `agent-deck inbox <session>` CLI subcommand. Co-discovered by conductor-innotrade and conductor-agent-deck independently observing the same forensic picture.

- **`UpdateStatus` held `i.mu.Lock()` across the opencode CLI subprocess, freezing the TUI 10-15s during navigation** (thanks @strofimovsky for [PR #801](https://github.com/asheshgoplani/agent-deck/pull/801)). Write-preferring `sync.RWMutex` starved render-path RLocks while a multi-second `opencode session list` ran under the held lock. Fix releases `i.mu` around the call (callee self-manages), bounds the subprocess with a 5s context deadline plus `cmd.WaitDelay = 500ms` so a Node-style child holding stdout open can't extend `cmd.Output()` past the deadline. Verified with a 60s navigation harness against 28 opencode sessions: lock-held went from 5-7s per event to 0ms across 21/21 events.

- **`PermissionRequest` hook silently denied filesystem operations in `/remote-control` and other headless contexts** (thanks @vedantdshetty for [PR #808](https://github.com/asheshgoplani/agent-deck/pull/808)). agent-deck registered the hook as `Async: true` but the handler is a status tracker, not a permission decider. In TUI sessions Claude Code's UI prompts the user; in headless contexts there's no UI fallback, so silence defaulted to deny — `ls /mnt/c/...` and other filesystem operations failed with no surfaced prompt. Fix flips `PermissionRequest` to `Async: false` so Claude Code consults the hook's stdout for a decision, and emits an explicit `permissionDecision: allow` when the parent process was launched with `--dangerously-skip-permissions` (DSP, the canonical signal of pre-authorized headless work).

- **`tmuxExec` and `tmuxExecContext` could hang indefinitely on orphaned stdio** (thanks @vedantdshetty for [PR #809](https://github.com/asheshgoplani/agent-deck/pull/809)). Without `cmd.WaitDelay`, a tmux subprocess that orphans stdio causes Go's `cmd.Output()` I/O goroutines to block forever. Codebase already used `WaitDelay` in `internal/git/setup.go`, `internal/mcppool/socket_proxy.go`, and `internal/mcppool/http_server.go`; this was the missed wrapper at the tmux boundary. Defensive fix.

- **`queryCodexSession` blocked indefinitely when the FS layer stalled** (thanks @vedantdshetty for [PR #810](https://github.com/asheshgoplani/agent-deck/pull/810)). `filepath.WalkDir` over `~/.codex/sessions` blocked indefinitely when the underlying FS layer stalled — observed 2026-04-28 with a WSL kernel D-state on a stuck dentry (one thread held a fd whose dentry sat in `d_alloc_parallel`). Every `agent-deck` CLI command that transitively called the function hung along with it. Fix wraps the walk in a 5s context deadline via a small `runWithTimeout` helper; on timeout, log WARN and return empty.

- **Hook config could become stale on agent-deck binary upgrade** (thanks @vedantdshetty for [PR #811](https://github.com/asheshgoplani/agent-deck/pull/811)). `hooksAlreadyInstalled` only checked command presence, not the `Async` and `Matcher` fields, so a binary upgrade that flipped `Async` (as #808 did) would leave the user's `settings.json` stuck on the old broken config. Fix verifies the full hook record against `hookEventConfigs` (the source of truth in code) and updates on mismatch. Without this follow-up, #808 only reaches fresh installs.

- **`tool_data` SQLite column silently wiped manually-set keys on save** (thanks @vedantdshetty for [PR #817](https://github.com/asheshgoplani/agent-deck/pull/817)). The save path `INSERT OR REPLACE`d `tool_data` wholesale from the typed Go schema, dropping any keys not modeled by `toolDataBlob` (canonical case: `clear_on_compact`, set via direct SQLite UPDATE per harness convention). Surfaced when hub-orch sessions kept re-firing `/clear-on-compact`. Fix preserves unknown keys via a read-before-write merge in `SaveInstance` and `SaveInstances`; pre-fetch happens outside the write transaction in the batch path to avoid SQLite WAL contention.

- **Bare ESC keypress lost in tmux attach quarantine; ESC followed by arrow arrived as Alt+Up** (thanks @amkopyt for [PR #812](https://github.com/asheshgoplani/agent-deck/pull/812)). `internal/termreply/filter.go` set `pendingEsc = true` on ESC and emitted nothing, waiting for the next byte to disambiguate CSI / SS3 / OSC. Real keyboard ESC has no follow-up byte, so the press stayed buffered indefinitely and later concatenated with the next keystroke's encoding. User-visible symptoms in Claude Code: bare ESC (interrupt) didn't fire, ESC ESC (jump-to-previous-message) didn't work, arrow keys appeared to reset the input. Fix flushes the lone ESC after a short timeout so it reaches the inner agent.

- **Outdated Anthropic pricing data + missing entry for `claude-opus-4-7`** (thanks @AdamiecRadek for [issue #813](https://github.com/asheshgoplani/agent-deck/issues/813) → [PR #814](https://github.com/asheshgoplani/agent-deck/pull/814)). `claude-opus-4-6` was using legacy Opus 4 / 4.1 rates (3× the actual current rate, over-attributing every Opus 4.6 token), `claude-haiku-4-5` was at 80% of the published rates, and `claude-opus-4-7` was missing entirely (1240+ cost-event rows in the wild persisted at $0). Cost dashboard accuracy was wrong in both directions. Fix corrects all three plus adds a new `agent-deck costs recompute` CLI subcommand that recalculates `cost_microdollars` for every `cost_events` row using current pricing data (idempotent; supports `--dry-run`).
### Added

- **Terminal navigation keys in session list.** Session list now accepts
  `Home` / `End` (jump to first / last item) and `PgUp` / `PgDn` (half-page
  aliases of existing `Ctrl+U` / `Ctrl+D`). Fills a gap where no single-key
  jump-to-bottom existed, since `G` opens global search. `Home` / `End` also
  scroll the help overlay. Follows the same side-effect contract as the
  pagination handlers (preview scroll reset, navigation-activity mark,
  debounced preview fetch).

### Fixed

- **Home/End keys in TUI now work for iTerm2 over direct SSH.** iTerm2's
  default macOS profile emits Home/End as SS3 application-mode sequences
  (`ESC OH` / `ESC OF`) on direct SSH (no intermediate tmux or screen).
  Bubble Tea's decoder covers the xterm, vt220, and urxvt Home/End
  variants but not SS3 — `csiuReader.translate` now rewrites `ESC OH` to
  `ESC [H` and `ESC OF` to `ESC [F` before bytes reach Bubble Tea. All
  other `ESC O*` sequences pass through unchanged. Verified unchanged
  for iTerm2 → SSH → Screen (already emitted vt220 `ESC [1~` / `ESC [4~`).

## [1.7.72] - 2026-04-28

Bundle of fixes and contributor PRs, hours after v1.7.71. Two external contributors merged this cycle: @tarekrached (twice), @oryaacov.

### Fixed

- **Worktree-setup script honors shebang** ([#773](https://github.com/asheshgoplani/agent-deck/issues/773), thanks @Clindbergh for the report). Setup script with executable bit + shebang line (e.g. `#!/usr/bin/env zsh`) now runs under the declared interpreter. Legacy 0644 files fall back to `sh -e` for backward compatibility.

- **Setup script visible completion + failure status** ([#768](https://github.com/asheshgoplani/agent-deck/issues/768)). Adds visible "completed in <elapsed>" / "failed after <elapsed>" lines around the existing setup-script preamble so users know if their hook ran successfully before claude takes over.

- **`ControlPipe.Close()` softened to SIGTERM+grace** ([#739](https://github.com/asheshgoplani/agent-deck/issues/739) gap, thanks @tarekrached for PR #778). Mirrors the v1.7.68 `softKillProcess` pattern for the active-pipe close path. Prevents the same kill-cascade class for users whose terminals trigger control-pipe lifecycle quickly.

### Added

- **Copy preview pane info via `C` / `Shift+C`** ([#791](https://github.com/asheshgoplani/agent-deck/issues/791)). Yank Repo / Path / Branch from the right-pane preview using the existing clipboard fallback chain (native + OSC 52 for SSH'd terminals).

- **Native iTerm2 badge sync on attach + rename** (thanks @tarekrached for PR #777). Three-gate no-op design correctly contains escape sequences; default opt-in; thorough tests. Gracefully no-ops on non-iTerm2 terminals.

- **Arrow-key navigation for path suggestions in new-session dialog** (thanks @oryaacov for PR #772). Adds keyboard-only path picker with custom-path entry alongside the existing typed input.

## [1.7.71] - 2026-04-28

Single-issue hotfix-class release. One day after v1.7.70.

### Fixed

- **`session set-parent` no longer silently moves the child's group** ([#786](https://github.com/asheshgoplani/agent-deck/issues/786)). Until now, post-hoc linking a session under a parent rewrote the child's `group` field to match the parent's, while `unset-parent` only cleared `parent_session_id` — an asymmetric footgun for the retroactive-relink workflow (re-attaching orphan sessions to a conductor for event routing) which silently scrambled the TUI tree and lost the original group with no audit trail. `set-parent` is now strictly parent-only by default. Use `--inherit-group` to opt back in to the prior behavior. Implicit group inheritance for *newly launched* sessions via `add` / `launch` is unchanged. Locked in by five regression tests in `cmd/agent-deck/setparent_group_test.go` (no-inherit default, opt-in works, unset leaves group alone, full round-trip preserves group, --help mentions the flag).

## [1.7.70] - 2026-04-27

Bundle of community-contributed fixes plus a P1 macOS regression repair, four days after v1.7.69. Three external contributors merged this cycle: @lucassaldanha, @vedantdshetty, @amkopyt. Plus @petitcl's remote-docs PR.

### Fixed

- **P1 — Worker-scratch `CLAUDE_CONFIG_DIR` no longer breaks per-group `config_dir` on hosts with no Telegram conductor** ([#759](https://github.com/asheshgoplani/agent-deck/issues/759), thanks @lucassaldanha for PR #760). v1.7.68's #732 added a worker-scratch indirection that fired regardless of whether a Telegram conductor was actually configured. On macOS, where Claude Code keys OAuth credentials by literal CLAUDE_CONFIG_DIR path, this silently broke per-group account isolation — sessions fell back to default `~/.claude` instead of configured per-group dirs. Fix narrows the predicate to additionally require an active Telegram conductor token; #732's protection unchanged on hosts that need it. Closes the regression godlen4332 hit at #766.

- **Codex `resume <sid>` death loop after a stale rollout** ([#756](https://github.com/asheshgoplani/agent-deck/issues/756), thanks @vedantdshetty for PR #758). When a Codex process died before its session rollout JSONL flushed (tmux crash, kill in the SessionStart→first-flush window), the captured session_id was permanently unresumable. agent-deck's spawn path appended `codex resume <stale-uuid>` on every restart, Codex exited immediately, infinite loop. `buildCodexCommand` now globs `$CODEX_HOME/sessions/*/*/*/rollout-*-<sid>.jsonl` before adding the resume argv; on miss, it logs `codex_resume_stale_sid_dropped`, clears in-memory state, clears the `.sid` sidecar — self-heals on the first restart.

- **Setup script not running when worktree creation uses `.bare` repo path** ([#742](https://github.com/asheshgoplani/agent-deck/issues/742), @Clindbergh). Three TUI sites in `internal/ui/home.go` (new-session-with-worktree, fork-with-worktree, multi-repo new-session) used the narrow `git.IsGitRepo()` check; #715's bare-repo support requires `git.IsGitRepoOrBareProjectRoot()`. Drop-in swap at all three. Structural test `TestRegression742_HomeWorktreeGuardsAcceptBareProjectRoot` grep-asserts `home.go` contains zero uses of the narrow check.

- **`Start query` field in new-session dialog no longer prefills with previous invocation's value** ([#741](https://github.com/asheshgoplani/agent-deck/issues/741), @Clindbergh). TUI state leak: `ShowInGroup` cleared every input except `startQueryInput` — the new field added for #725 was missed in the clear loop. Fix adds `ClaudeOptionsPanel.ResetStartQuery()` next to `claudeOptions.Blur()`.

- **Sessions on isolated tmux sockets are no longer permanently reported as `error`** ([#755](https://github.com/asheshgoplani/agent-deck/issues/755), @vedantdshetty). When a user configured `[tmux].socket_name` (or per-conductor sockets), any session living on that non-default socket showed up as `error` in `agent-deck session show --json`, `list --json`, `status --json`, the TUI status column, and the web dashboard — and a manual `UPDATE instances SET status='waiting'` in SQLite was overwritten on the very next poll. The reviver path (added with v1.7.50 socket-isolation work) was already socket-aware via `tmux.HasSessionOnSocket`, but the status-derive path wasn't: `Session.Exists()` short-circuits on a process-wide cache populated by `RefreshSessionCache`, which only queries `DefaultSocketName()`. A session whose `SocketName` differs from the default was either absent from the cache (false negative → `StatusError`) or aliased with a same-named default-socket session (false positive). Fix gates the cache lookup on `strings.TrimSpace(s.SocketName) == DefaultSocketName()` in `internal/tmux/tmux.go:Exists`; mismatched-socket sessions fall through to the existing socket-aware `s.tmuxCmd("has-session", -t, name)` direct probe (which already injects `-L <name>` via `Session.tmuxCmd`). One-line gate, no new abstractions; the cache fast path is preserved verbatim for the default-socket path so the per-tick subprocess-cost reduction from the cache (its original purpose) is unchanged. Two RED-first regression tests in `internal/tmux/exists_socket_test.go`: `TestSession_Exists_DoesNotTrustDefaultCacheForNonDefaultSocket` (the false-positive path, runs without a real tmux server) and `TestSession_Exists_DefaultSocketStillUsesCache` (pins the backwards-compat fast path so future changes can't degrade default-socket sessions to a fresh subprocess per `Exists()` call).

### Added

- **Per-session Claude Code plugin attach via `--plugin <name>`** (RFC `docs/rfc/PLUGIN_ATTACH.md`). New CLI flag on `agent-deck add` and `agent-deck launch` enables a Claude Code plugin from a curated catalog (`[plugins.<name>]` in `~/.agent-deck/config.toml`) for one session only — without contaminating the global `~/.claude/settings.json`. Catalog entries declare `name`, `source` (e.g. `nyldn/claude-octopus` or `claude-plugins-official`), optional `emits_channel` (auto-link to inbound delivery via `--channels`), `auto_install` (shell-out to `claude plugin install <id>` if missing), and `description`. The new field `Instance.Plugins []string` persists catalog short names and round-trips through state.db (`statedb.MarshalToolData`/`UnmarshalToolData`), so a session restart re-applies enabledPlugins on the next spawn. Six surfaces wired together: (1) catalog `PluginDef` in `internal/session/userconfig.go` with `GetAvailablePlugins`/`Names`/`Def` accessors filtering the v1-refused `telegram@claude-plugins-official` (§6); (2) writer extension in `internal/session/worker_scratch.go` generalizing the v1.7.68 telegram-only mutation into a deny+allow overlay (allow wins on key collision per RFC §4.3) plus a new `needsScratchForExplicitPlugins` gate so plugin-driven scratches fire on hosts without a TG conductor while preserving the issue #759 macOS narrowing for non-plugin sessions; (3) mutator branch `FieldPlugins` (claude-only, restart-required, catalog-validated) in `internal/session/mutators.go` with usage `agent-deck session set <id> plugins <csv>`; (4) auto-install in `internal/session/plugin_install.go` with per-(source, name) flock under `~/.agent-deck/locks/`, idempotent `<source>/plugins/<source>/<name>/` existence check, best-effort `claude plugin marketplace add` + `claude plugin install` running against the **source** profile (not scratch) so installs are global per profile while enablement stays per-session; (5) channel auto-link in `internal/session/plugin_channels.go` — catalog entries with `emits_channel = true` automatically populate `Instance.Channels` with `plugin:<id>` so claude registers the inbound `notifications/claude/channel` handler (without it the plugin loads as a plain MCP and silently drops inbound messages); opt-out via `--no-channel-link` flag persisted as `Instance.PluginChannelLinkDisabled`; (6) Edit Session dialog field for live runtime edits (CSV text input matching the ExtraArgs shape; full multi-checkbox widget deferred to v1.1). v1 explicitly refuses `--plugin telegram@claude-plugins-official` at three layers (CLI flag validator, mutator, catalog accessors) with a pointer to `--channels` — full Telegram retrofit onto the deny-list-minus-opt-ins machinery is deferred to a separate `PLUGIN_TELEGRAM_RETROFIT.md` RFC. macOS `CLAUDE_CONFIG_DIR`-keyed OAuth (#759) gets a one-shot loud warning per source profile via `~/.agent-deck/macos-plugin-warning-state.json`. Tests: 9 catalog round-trip + persistence + accessors; 13 worker-scratch deny+allow + macOS warning; 8 mutator branch + telegram refusal + restart policy; 7 auto-install with stubbed exec + lock semantics; 6 channel auto-link idempotency + add/remove + `--no-channel-link`; 7 CLI validation; 5 Edit Session dialog visibility + initial value; +1 `TestMarshalUnmarshalToolData_Plugins` state.db round-trip — 56 new tests, all green.

### Changed

- **Edit Session dialog redesigned to match New Session conventions, with auto-restart on save.** Follow-up to the in-TUI editor below. Title-locked / no-transition-notify / wrapper / channels / color / notes / command are dropped from the dialog and stay settable via `agent-deck session set <field>` — the dialog focuses on the values users actually iterate on at runtime. The slim set: Title (live), Tool (←/→ pill picker matching `New Session`'s preset list), plus three claude-only fields (Skip permissions / Auto mode checkboxes + Extra args text input). Skip / Auto surface and persist `ClaudeOptions.{SkipPermissions, AutoMode}` from `Instance.ToolOptionsJSON`, which previously had no edit surface outside the new-session options panel. Two new SetField branches (`FieldSkipPermissions`, `FieldAutoMode`) round-trip those bools through the JSON blob via `UnmarshalClaudeOptions`/`MarshalToolOptions`, initialize an empty wrapper for legacy sessions whose `ToolOptionsJSON` is nil, and reject the fields on non-claude tools. The previous "saved — press R to restart" hint is replaced by **auto-restart on Enter**: when any restart-required field changes (Tool / Skip / Auto / Extra args) the dialog handler now calls `h.restartSession(inst)` directly, mirroring the `R` keybind. Auto-restart is suppressed when an animation is already in flight (`hasActiveAnimation` — concurrent restart would race) or when the session can't be restarted (`!CanRestart()` — stopped sessions just persist edits and apply on next manual start). The `FieldTool` branch in `SetField` also clears stale `ClaudeOptions` from `ToolOptionsJSON` when leaving a claude-compatible tool, so a `claude→shell` switch with Skip toggled in the same submit can't resurrect ghost flags on a future `shell→claude` switch (`TestSetField_Tool_ClearsClaudeOptionsOnLeaveClaude`). Header now reads `Edit Session` + `in group: <name>` (purple) + `session: <title>` (dim) for visual parity with the new-session dialog. Checkbox rendering uses the shared `renderCheckboxLine` helper so the row reads `▶ [x] Skip permissions` like the New Session options panel. The stale-custom-tool footgun caught by Sonnet code review (custom tool removed from config → cursor lands on slot 0 → save without edit silently rewrites Tool to "") is fixed by `toolPillsForInstance` appending the unknown tool to the pill list and pinning the cursor on it; regression test `NoSpuriousToolWipeForStaleCustom` locks the no-op contract. Other tests pinning the contract: `TestEditSessionDialog_GetChanges_{SkipPermissionsToggle,AutoModeToggle}`, `TestEditSessionDialog_NoClaudeFlagsForShellTool`, `TestSetField_SkipPermissions_{InitializesEmptyToolOptions,ClaudeOnly}`, `TestSetField_AutoMode_PreservesSkipPermissions`, `TestSetField_Tool_NoopForSameClaude`.

### Added

- **In-TUI editor for session settings (`P` / `Shift+P` hotkey).** [as below — same entry preserved]
- **Vulnerable-tmux startup warning** (S14 follow-up, #750). Prints a one-line stderr warning at agent-deck startup when the running tmux's version predates the upstream NULL-deref fix (commits `881bec95`, `e5a2a25f`, `31c93c48`). Suppressible via `AGENTDECK_SUPPRESS_TMUX_WARNING=1`. Helps users on macOS know to upgrade once Homebrew ships a patched tmux.
- **Remote subcommand fully documented** in README, `--help`, and CLI reference (#751, thanks @petitcl for PR #752). Was previously only accessible to users who discovered it accidentally.

### Chore

- **`.planning/` directory removed entirely** (#763). 118 files of internal maintainer scratch space (milestones, roadmap, retrospective, per-phase plans). Already gitignored per #740, this cleans up the existing tracked files. No code impact.
- **Documentation note** clarifying that `[tmux].socket_name` isolation does NOT prevent agent-deck-on-its-own-server crashes from the upstream tmux NULL-deref (S14 follow-up). README updated.

#### Edit Session dialog (full entry)

- **In-TUI editor for session settings (`P` / `Shift+P` hotkey).** Adds a Bubble Tea dialog that lets users edit a running session's title, color, notes, command, wrapper, tool, channels, extra-args, title-locked, and no-transition-notify in place — previously this required dropping out of the TUI to run `agent-deck session set <id> <field> <value>` per field, and the boolean fields (`title-locked`, `no-transition-notify`) had no in-TUI surface at all. Live fields (title / color / notes / booleans) take effect immediately on save; restart-required fields (command / wrapper / tool / channels / extra-args) persist and apply on next `R`, surfaced via a transient `saved — press R to restart` hint. The implementation extracts per-field validation + tmux side effects into `session.SetField` (`internal/session/mutators.go`) so CLI and TUI share one source of truth — the prior `agent-deck session set` switch is now a 4-line delegator. `SetField` returns a `postCommit func()` for the two fields that need a slow tmux subprocess (`claude-session-id` / `gemini-session-id` env propagation) so the TUI can drop `instancesMu` before invoking it; the dialog doesn't currently expose those fields, but the API stays defensive against future additions. Race-safety: title edits flow through `pendingTitleChanges` + `invalidatePreviewCache` and persist via `forceSaveInstances` (not `saveInstances`, which is a no-op while `isReloading=true`), mirroring the existing rename-path `#697` mitigation. Tool changes apply last in the commit loop so claude-only field validation (`channels`, `extra-args`) sees the pre-edit `Tool` value — without this, switching `Tool=claude→shell` while clearing `Channels` in one submit would error spuriously on the clear. Tests: 15 `TestSetField_*` unit tests including post-commit nilness invariants, 18 dialog unit tests, 4 eval_smoke cases per the `CLAUDE.md:82-108` mandate for interactive prompts (`internal/ui/edit_session_dialog_eval_test.go`), and 4 regression tests + 6 sub-tests for the v1.7.22 / #658 telegram-topology warnings — `maybeEmitSessionSetTelegramWarnings` was extracted from inline so the conditional is testable, since the gate's regression nearly slipped during the SetField extraction (caught by Sonnet code-review pass before commit). Help overlay (`?`) updated to surface the new hotkey under SESSIONS.

## [1.7.69] - 2026-04-24

Hotfix bundle for five regressions filed against v1.7.68 within 24h of release. Every fix ships with a RED-first regression test; one fix (#744) had to be dropped as not-our-bug after systematic investigation — filter-level passage is verified and guarded, but the reported Shift-to-lowercase behavior lives downstream of agent-deck and needs a repro bundle from the reporter before any shipping change. Per the v1.7.68 maintainer review, release is deliberately un-tagged in this commit — the user tags when ready.

### Fixed

- **TUI `n` key no longer creates a local session when the cursor is on a remote group/session** ([#743](https://github.com/asheshgoplani/agent-deck/issues/743), @javierciccarelli). v1.7.68 shipped d9a5de8 ("fix(ui): keep new session on n for remote selections") which deliberately removed the remote early-return from `case "n":` in `internal/ui/home.go`, intending to route everyone through the local new-session dialog. But the dialog has no remote awareness, so users in the Remotes section who pressed `n`, accepted the dialog defaults, and got a session created on localhost instead of on the remote they were browsing. Fix reinstates the pre-d9a5de8 branch verbatim: if the cursor is on `ItemTypeRemoteGroup` / `ItemTypeRemoteSession`, route into `createRemoteSession(item.RemoteName)` and skip the local dialog entirely. `case "N":` kept unchanged — both keys now quick-create on remotes, matching the pre-v1.7.68 UX. The two d9a5de8 regression tests (which codified the broken contract) are deleted with comments pointing at the new guards `TestRegression743_NOnRemoteSession_QuickCreatesNoDialog` and `TestRegression743_NOnRemoteGroup_QuickCreatesNoDialog` in `internal/ui/home_test.go`.

- **TUI worktree creation now accepts bare-repo project roots** ([#742](https://github.com/asheshgoplani/agent-deck/issues/742), @Clindbergh). #715 (v1.7.58) introduced `git.IsGitRepoOrBareProjectRoot` and migrated every CLI worktree-creation call site (launch / add / session add / worktree list) to the broader check so a bare-repo project root (a directory containing nested `.bare/` but no `.git/`) flows transparently through worktree flows. Three TUI sites in `internal/ui/home.go` were missed: the new-session-with-worktree guard (~5100), the fork-with-worktree guard (~7379), and the multi-repo new-session guard (~7762). For a bare project root, the first two error out with "Path is not a git repository" (no worktree, no session). The third silently falls through to `os.Symlink`, skipping `git.CreateWorktree` AND the setup script at `<projectRoot>/.agent-deck/worktree-setup.sh` — exactly the "setup script not run; non-bare path works" symptom. Fix: drop-in swap to `git.IsGitRepoOrBareProjectRoot` at all three sites. Downstream `GetWorktreeBaseRoot` + `CreateWorktreeWithSetup` already handle bare layouts (proven by the unchanged `internal/git/bare_repo_test.go` suite). Structural regression guard: `TestRegression742_HomeWorktreeGuardsAcceptBareProjectRoot` in `internal/ui/bare_repo_worktree_guards_test.go` grep-asserts that `home.go` contains zero uses of the narrow `git.IsGitRepo(` — any future worktree site that sneaks in the narrow check fails at test time instead of at user-report time.

- **Forked Claude sessions no longer start empty — fork command survives the Start() resume dispatch** ([#745](https://github.com/asheshgoplani/agent-deck/issues/745), @petitcl). `Instance.Start()` and `Instance.StartWithMessage()` rebuild the claude-compatible command unconditionally based on `i.ClaudeSessionID`: non-empty → `buildClaudeResumeCommand`, empty → `buildClaudeCommand(i.Command)`. A fork target hit the worst case for this dispatch — `buildClaudeForkCommandForTarget` pre-generates a new UUID, assigns it to `target.ClaudeSessionID` for later tracking, and stashes the real fork command (`claude --session-id <new> --resume <parent-id> --fork-session …`) in `target.Command`. Start() sees a populated ClaudeSessionID, routes to `buildClaudeResumeCommand`, which calls `sessionHasConversationData` for the brand-new fork UUID, finds no JSONL on disk (it was supposed to be created by the fork command), and falls back to a plain `--session-id <forkUUID>` — stripping `--resume <parent-id>` / `--fork-session` and dropping all conversation history from the parent. Fix introduces a transient `Instance.IsForkAwaitingStart` field (tagged `json:"-"` so a restart does NOT re-emit `--fork-session` and double-count the parent transcript). `CreateForkedInstanceWithOptions` sets the flag alongside `i.Command = <fork cmd>`. `Start` and `StartWithMessage` check the flag as the FIRST branch inside the claude-compatible switch, run `i.Command` verbatim, clear the flag, and emit a grep-auditable `"resume: none reason=fork_awaiting_start"` session log line. The first-Start-only semantic is load-bearing: a subsequent Restart of the forked session takes the normal resume path (with the persisted ClaudeSessionID now pointing at a real JSONL). Regression coverage via reflection + source probe in `internal/session/fork_start_dispatch_test.go`: `TestRegression745_ForkTargetCarriesAwaitingStartSentinel` asserts four contracts — fork command structure, sentinel presence, `json:"-"` tag, and that `Start()` consults the sentinel BEFORE `buildClaudeResumeCommand`.

- **`agent-deck --select <id>` now survives the storage-watcher auto-reload after `launch --json`** ([#746](https://github.com/asheshgoplani/agent-deck/issues/746), @tarekrached). Classic timing race: `launch --json` writes the new session to the registry and prints its ID on stdout. TUI is invoked with `--select <id>`; the first `loadSessionsMsg` fires before the storage watcher has observed the new file, so `applyInitialSelection` scans `flatItems`, doesn't find the target, returns false. `pendingCursorRestore` restores the previously-persisted cursor to an adjacent row. The storage watcher eventually notices the mtime bump and enqueues a second `loadSessionsMsg` with `restoreState` populated — but the handler's restoreState branch called `h.restoreState(*msg.restoreState)` and returned without re-attempting `applyInitialSelection`. The cursor stayed on the adjacent row forever. Fix: add `h.applyInitialSelection()` to the post-rebuild restoreState branch in the `loadSessionsMsg` handler, mirroring the existing call in the initial-load branch. The helper is already idempotent (no-ops after a successful match), so normal cursor navigation is not overridden. Regression coverage in `internal/ui/initial_select_retry_test.go`: `TestRegression746_InitialSelectRetriesOnNextLoad` (behavioral — helper is idempotent across flatItems rebuilds), and `TestRegression746_LoadSessionsHandlerRetriesInBothBranches` (structural — grep-asserts the post-rebuild `if msg.restoreState != nil { h.restoreState(...)` block contains `applyInitialSelection`, anchored precisely so the pre-rebuild re-capture block at the top of the case can't be matched by accident).

### Investigated — not our bug

- **Shift produces lowercase in remote tmux-split pane on Ghostty/SSH** ([#744](https://github.com/asheshgoplani/agent-deck/issues/744), @javierciccarelli) — **BLOCKED / NOT OUR BUG**. Hypothesis: the #734 (v1.7.68) termreply whitelist broke CSI u passage. Investigation (`internal/termreply/filter_test.go::TestRegression744_FilterPassesShiftLetterCSIUWhileArmed`) proves the filter passes every Shift+letter CSI u encoding tested — xterm `\x1b[65;2u`, kitty `\x1b[97;2u`, Shift+Z `\x1b[90;2u` — unchanged, both as a single chunk AND split across two `Consume` calls while the filter is armed. Final byte `'u'` is correctly whitelisted in `isKeyboardCSIFinalByte` (line 94); `#734`'s DA/DSR additions do not affect the keyboard path. The bug is downstream of agent-deck — either (a) Ghostty/tmux modifyOtherKeys negotiation on the remote host, or (b) a Ghostty/tmux combo that sends a different encoding than what we tested. Without a repro bundle (tmux version, tmux.conf, Ghostty terminfo, actual bytes on the wire) from the reporter, shipping a filter change would be speculative — the exact anti-pattern the v1.7.68 maintainer review called out. The test is kept as a proactive guard against any future whitelist tightening.

## [1.7.68] - 2026-04-22

### Changed
- **`[worktree].setup_timeout_seconds = 0` now means "unlimited" instead of "use default"** (follow-up to [#727](https://github.com/asheshgoplani/agent-deck/pull/727), PR review comment from @Clindbergh). v1.7.65 treated a non-positive value as a signal to fall back to the 60s default. Flipped within 2 days of v1.7.65 shipping, before real adoption. New semantic: `0` = unlimited (no deadline), unset/negative = 60s default, positive N = N seconds. Implementation swaps `WorktreeSettings.SetupTimeoutSeconds` from `int` to `*int` so TOML parsing distinguishes "field unset" (nil) from "explicit zero" (`*0`); `git.RunWorktreeSetupScript` routes unlimited through `context.WithCancel(context.Background())`. Tests in `internal/session/worktree_setup_timeout_zero_unlimited_test.go` and `internal/git/setup_unlimited_test.go`.

### Fixed
- **Rogue telegram pollers no longer spawn when a conductor launches non-conductor claude children on the same host** ([#59](https://github.com/asheshgoplani/agent-deck/issues/59); poller-storm observed 2026-04-22, 6–8 duplicate `bun telegram` processes running concurrently against the conductor's bot token, producing a Bot API 409 Conflict storm and silently dropping inbound messages). v1.7.40 tried to solve this by stripping `TELEGRAM_STATE_DIR` from every non-conductor spawn, but the Claude Code telegram plugin is enabled globally per the v3 topology, so removing `TELEGRAM_STATE_DIR` just makes the plugin fall back to the default state dir — which on a conductor host is the real bot-token directory. v1.7.68 adds a categorically different layer: every non-conductor claude worker now spawns under an ephemeral scratch `CLAUDE_CONFIG_DIR` that shallow-mirrors the ambient profile except for `settings.json`, which is rewritten with `enabledPlugins["telegram@claude-plugins-official"] = false`. The plugin never loads, so no opportunity to discover the default state dir. Wired through `Instance.WorkerScratchConfigDir`, `EnsureWorkerScratchConfigDir`, `prepareWorkerScratchConfigDirForSpawn` at all three spawn paths, and cleaned up on `Kill`/`KillAndWait`. 6 new tests in `internal/session/worker_scratch_test.go`.

- **Orphan claude processes no longer survive `agent-deck session remove`** (same incident 2026-04-22: `PID 321456`, 33-hour orphan). Two distinct bugs: (1) `handleSessionRemove` only called `inst.Kill()` when `--prune-worktree` was passed — plain `session remove --force` deleted the registry row and left the tmux scope + claude child alive forever; (2) `Session.Kill` runs its SIGTERM→SIGKILL escalation in a background goroutine that is aborted when the short-lived CLI exits, so even callers that did invoke `Kill` could race the CLI exit and leave SIGHUP-immune claude 2.1.27+ children alive. Fixes: new `internal/tmux/ensure_pids_dead.go` exports `EnsurePIDsDead` (synchronous SIGTERM→SIGKILL primitive) and `Session.KillAndWait()`; `Instance.KillAndWait()` factors shared teardown through `killInternal(sync bool)`; `handleSessionRemove`, `removeAllErrored`, `pruneSessionWorktree`, and legacy `handleRemove` all now call `KillAndWait` **unconditionally** before `storage.DeleteInstance`. 3 new tests including structural guards that parse the command source and assert unconditional-call invariants.

- **iTerm2 XTVERSION response leak + Shift+Enter regression** ([#731](https://github.com/asheshgoplani/agent-deck/issues/731) @marekaf, [#738](https://github.com/asheshgoplani/agent-deck/issues/738) @Clean-Cole — same filter, two failure modes). `internal/termreply.Filter` now whitelists DA/DSR CSI replies (final bytes `c`, `n`, `R`) so tmux can negotiate modifyOtherKeys with the host terminal, while DCS/OSC escape-string replies (XTVERSION, OSC 10/11) are stripped unconditionally since they'd corrupt the inner pane. Previously the filter either swallowed everything during the 2s quarantine (breaking modifyOtherKeys → Shift+Enter collapsed to bare CR in iTerm2 default profile) or let DCS through after the window (leaking `TERM2 3.6.10n` as input on focus/resize). One surgical whitelist fixes both.

- **macOS tmux server SIGSEGV triggered by `killStaleControlClients`** ([#737](https://github.com/asheshgoplani/agent-deck/issues/737) @tarekrached). Soft kill via SIGTERM + 500ms grace → SIGKILL fallback replaces the prior immediate SIGKILL. Shrinks the race window against an unfixed tmux NULL-deref in the control-mode notify path (tmux/tmux#4916, #4980, #5004 — fixed on master, not in any release tag yet). Stuck clients still reaped within ~500ms, preserving the "stale control clients cannot linger" guarantee.

### Added
- **`[tmux].mouse` config option** ([#730](https://github.com/asheshgoplani/agent-deck/issues/730) @sghiassy) — default `true` (preserves current behaviour). With `mouse = false`, agent-deck skips `set-option mouse on` at both session-create and the reconnect/attach `EnableMouseMode` paths. Restores native click-drag text selection in VS Code's Linux integrated terminal.
- **`scripts/watchdog/` promoted to repo-wide** (internal #53/#56). Includes telegram-poller liveness check (auto-restart conductor on missing bun poller) + waiting-too-long patrol (auto-nudge idle children). 24 new Python tests.

## [1.7.67] - 2026-04-22

### Added
- **Dedicated "Start query" field in the new-session TUI dialog** ([#725](https://github.com/asheshgoplani/agent-deck/issues/725), reported by @Clindbergh): `claude-code` accepts a positional startup-query argument (e.g. `claude "explain this repo"`) which seeds the first prompt for a brand-new session. Before v1.7.67 there was no first-class way to pass this through agent-deck, so users reached for the existing "Extra args" field. That produced two interlocking bugs: (a) **space-splitting** — Extra args runs `strings.Fields` on the raw input, so a multi-word query like `explain the codebase` became three separate tokens and claude saw three positional args instead of one prompt; (b) **cross-session replay** — Extra args is persisted on the `Instance` and re-emitted by `buildClaudeExtraFlags` on every `Start`, `Resume`, `Restart`, and fork, so a value intended as a one-time opening prompt kept auto-suggesting itself each time the session came back up. Fix introduces a new `Start query:` textinput in the Claude Options panel (`internal/ui/claudeoptions.go`) wired through `NewDialog.GetClaudeStartQuery() → Instance.StartupQuery` and appended by `buildClaudeCommandWithMessage` as a single `shellescape.Quote`-wrapped positional token on the new-session command only. The field is declared `StartupQuery string `json:"-"`` on the `Instance` struct — the `json:"-"` tag is load-bearing, it is what makes the value **per-session and never persisted**. On `Restart` / `Resume` the field is zero-valued after the SQLite reload so `buildClaudeResumeCommand` never sees it and the query is not replayed. "Extra args" behavior is entirely unchanged: same whitespace-split semantics, same persistence, same `--agent reviewer --model opus`-style flag pipeline. Tests in `internal/session/startquery_test.go`: `TestStartCommandAppendsStartupQueryAsSingleArg` asserts a multi-word query emits as one shell-quoted token; `TestStartCommandOmitsStartupQueryWhenEmpty` asserts no stray empty-quoted arg when the field is unset; `TestStartupQueryDoesNotPersistToJSON` asserts the `json:"-"` tag holds (no `startup_query` field, no `StartupQuery` field, no query value string in the marshalled JSON); `TestResumeCommandOmitsStartupQuery` asserts the resume path does not pick the query up — this is the inverse of `TestResumeCommandAppendsExtraArgs` and is the regression guard for @Clindbergh's original complaint; `TestStartupQueryCoexistsWithExtraArgs` is the extra-args regression test that asserts both features emit together and do not interfere (extra-args tokens still appear as separate flags, start-query still appears as one positional). UI tests in `internal/ui/newdialog_test.go`: `TestNewDialog_View_ShowsStartQueryField_WhenClaudeSelected` asserts the `Start query:` label renders when the claude preset is selected; `TestNewDialog_GetClaudeStartQuery_ReturnsInputValue` asserts the accessor returns the raw un-split string (contract check: returns `string`, NOT `[]string`). **Numbering note:** drafted as v1.7.66; renumbered to v1.7.67 because v1.7.66 landed on main during review (feat(launch): verify claude consumed -m prompt, PR #726).

## [1.7.66] - 2026-04-22

### Fixed
- **`agent-deck launch -m "<prompt>" --no-wait` now verifies claude actually consumed the initial prompt** (internal task `54-launch-verify-prompt`). On cold starts, claude's welcome screen occasionally ate the first `Enter`, leaving the `-m` prompt typed-but-not-submitted in the composer. The session sat in `status=waiting` forever with the message visible at `❯` but no assistant response ever started. Root cause: the launch path's post-start verification budget was **1.2s** (`sendRetryOptions{maxRetries: 8, checkDelay: 150ms}` in `cmd/agent-deck/launch_cmd.go`), far too short to observe and recover from the welcome-screen race on a fresh claude+MCPs cold start. Fix: after the existing `sendWithRetryTarget` pass, a new `verifyPromptConsumedAfterLaunch` helper polls the pane for up to **10s** (`250ms` interval). "Consumed" = composer rendered AND the `-m` message is no longer visible in the input line (`send.HasCurrentComposerPrompt && !send.HasUnsentComposerPrompt`). If still unconsumed after the first window, it retries `send-keys` exactly once; if the second window also shows the prompt unconsumed, it writes a warning to `os.Stderr` and returns without failing the launch (best-effort, preserving `--no-wait` spirit). Five unit tests in `cmd/agent-deck/launch_verify_prompt_test.go` cover: consumed-first-poll path (no retry, no warning), unsent-then-consumed-after-retry path (exactly 1 retry, no warning), unsent-both-windows path (1 retry + warning), welcome-screen-no-composer path (no false "consumed" when the composer hasn't rendered yet), and wall-time budget enforcement. All five use synthetic pane strings only, per the sanitization rule. The existing `sendWithRetryTarget` call is unchanged — the new helper is a second verification layer, not a replacement. **Numbering note:** originally drafted as v1.7.64; renumbered forward through the v1.7.63/64/65 queue shift (fix-53-56 + #724 worktree-timeout landed ahead).

## [1.7.65] - 2026-04-22

### Added
- **Configurable worktree-setup-hook timeout via `[worktree].setup_timeout_seconds`** ([#724](https://github.com/asheshgoplani/agent-deck/issues/724), reporter: @Clindbergh). The worktree setup script `.agent-deck/worktree-setup.sh` was previously capped at a hardcoded 60s, which is too tight for real-world setups that install dependencies and seed local databases — users were seeing timeouts on otherwise-healthy scripts. Fix introduces a new integer config knob `[worktree].setup_timeout_seconds` (default `60`, preserving prior behaviour for every existing install) that is loaded via the standard `LoadUserConfig` path and threaded through `git.RunWorktreeSetupScript` / `git.CreateWorktreeWithSetup` as an explicit `time.Duration` parameter. A non-positive value falls back to `git.DefaultWorktreeSetupTimeout` (60s), so a missing section, a missing field, a `0`, or a negative integer all behave identically to pre-v1.7.65 and cannot accidentally disable the guard. `WorktreeSettings.SetupTimeout()` is a value-receiver helper on the existing `session.WorktreeSettings` struct that returns the resolved `time.Duration`; it's what all five `CreateWorktreeWithSetup` call sites now pass (two in `internal/ui/home.go` for new-session and fork flows, one each in `cmd/agent-deck/launch_cmd.go`, `cmd/agent-deck/session_cmd.go`, `cmd/agent-deck/main.go`). The package-level `worktreeSetupTimeout` var in `internal/git/setup.go` is gone; all timeout control now flows through the function parameter, keeping the `git` package free of a `session` import. Effective wall-clock for a timed-out script is still `setup_timeout_seconds + cmd.WaitDelay` (5s) before SIGKILL — matches pre-v1.7.65 semantics. Tests: `TestWorktreeSettings_SetupTimeoutSeconds_ParsesFromTOML` (config round-trip), `TestWorktreeSettings_SetupTimeout_DefaultSixtySeconds` (zero-value backward compat), `TestWorktreeSettings_SetupTimeout_HonoursConfiguredValue` (positive value honoured) in `internal/session/worktree_setup_timeout_test.go`; `TestRunWorktreeSetupScript_HonoursCallerTimeout` in `internal/git/setup_timeout_arg_test.go` (a 1s caller timeout on a `sleep 300` script must fail in well under the legacy 60s default — proves the parameter is actually threaded, not just declared). Existing `TestRunWorktreeSetupScript_Timeout` rewritten to pass `1*time.Second` directly rather than mutating the now-deleted package var. Example config:
  ```toml
  [worktree]
  setup_timeout_seconds = 300   # bump to 5 minutes for heavier setups
  ```
## [1.7.62] - 2026-04-22

### Added
- **Visual update nudge for severely out-of-date installs (conductor task #45).** Driver: on 2026-04-22 four users posted Feedback Hub comments from versions 15-39 releases behind head (v1.7.3, v1.7.17, v1.7.23, v1.7.23). They were hitting bugs that had been fixed weeks earlier. `internal/update/update.go` already queried `/releases/latest`, but the existing banner fired at every `Available=true` and — combined with users who had muted settings, or whose `CheckEnabled` had been off since install — never surfaced loudly enough to convince the severely-behind cohort to upgrade. This release splits that signal into two tiers:
  1. **`>5` releases behind** triggers a new "nudge" banner in the TUI status bar. The banner carries the concrete count (`30 releases behind`), the current and latest versions, and the dismiss hint (`press U to dismiss`). The cut-off at 6+ keeps casual users (1–5 behind) out of the noisy path while severely-behind users get the loud signal.
  2. **`agent-deck --version`** appends `(update available: vX.Y.Z)` when the on-disk cache shows the user is behind. This surface is **cache-only** — the flag never hits the network, so `--version` stays instant.
  - **`AGENTDECK_SKIP_UPDATE_CHECK=1`** is a hard kill-switch for every surface: no network call from `CheckForUpdate`, no annotation on `--version`, no TUI banner. Intended for air-gapped / locked-down / CI environments that rely on absolute network silence.
  - **Dismiss key:** `shift+U` hides the nudge for the rest of the process. The dismiss flag is session-local (resets on restart), so a user who upgrades out-of-band does not need to re-dismiss; a restart clears the state and the next check re-evaluates.
  - **New public surface in `internal/update`:** `CountReleasesBehind(currentVersion, releases) int`, `ShouldNudge(info) bool`, `CachedUpdateInfo(currentVersion) (*UpdateInfo, error)` for the offline cache read, `NudgeThreshold = 5` constant, `SkipUpdateCheckEnv = "AGENTDECK_SKIP_UPDATE_CHECK"` constant, `ReleasesBehind int` field on `UpdateInfo` and `UpdateCache`, and a new `fetchRecentReleases(limit)` helper that pulls `/releases?per_page=30` to compute the count.
  - **New TUI surface in `internal/ui`:** `Home.shouldRenderUpdateNudge()`, `Home.handleUpdateNudgeDismiss(msg)`, `Home.renderUpdateNudgeText()`, plus a `Home.updateNudgeDismissed bool` field. The three banner-height accounting sites in `home.go` (`getVisibleHeight`, `getListContentStartY`, the main layout render) all go through `shouldRenderUpdateNudge()` so a refactor of any one of them cannot drift from the rest.
  - **CLI surface in `cmd/agent-deck/main.go`:** extracted `writeVersionOutput(w io.Writer, currentVersion string)` so the flag dispatch (`case "version", "--version", "-v":`) writes through an `io.Writer` the tests can assert against byte-exactly. The version-output path is otherwise unchanged.
  - **Tests:** 6 unit tests in `internal/update/update_nudge_test.go` (threshold arithmetic, env-gate short-circuit, cache round-trip, offline cache read, env-gate on cached read), 4 unit tests in `internal/ui/update_nudge_test.go` (threshold, dismiss, env-gate, banner text content), 4 unit tests in `cmd/agent-deck/version_nudge_test.go` (annotation on, no-cache, up-to-date, env-gate), and 2 eval-smoke cases in `tests/eval/session/update_nudge_test.go` (real-binary `--version` with a seeded cache; real-binary `--version` with env-gate set). All 9 test-file entries added to `.claude/release-tests.yaml` under the `v1759-fix45-*` prefix (ID string retained from initial v1.7.59 slot; v1.7.60 reserved v1.7.59 for this work, but v1.7.60 and v1.7.61 both landed in main before this branch merged — see PR #723 merge-commit for detail) so the release gate catches any regression. Mandated gates (`TestPersistence_*`, `Feedback|Sender_`, watcher suite) remain green on this branch.

## [1.7.61] - 2026-04-22

### Added
- **`agent-deck session remove <id|title>` CLI subcommand** — removes a session from the registry. Only sessions in `stopped` or `error` state are removable by default; `--force` bypasses the gate (destructive). `--all-errored` bulk-removes every session currently in the `error` state and respects status filtering (stopped, idle, running sessions are untouched). `--prune-worktree` is an opt-in destructive variant that additionally kills the tmux process and removes any git worktree associated with the session.
- **TUI `X` keybind (Home view)** — status-gated registry remove with confirmation dialog. Rejects non-stopped/non-errored sessions with a message steering the user to `d` for destructive delete. The existing `d` → `deleteSession` path (full kill + worktree cleanup) is unchanged and remains the power-user option.
- **TUI `Ctrl+X` keybind** — bulk remove of all errored sessions with a confirmation dialog that shows the count. When there are no errored sessions the dialog is suppressed and an info message is shown instead.
- New `ConfirmRemoveSession` and `ConfirmBulkRemoveErrored` confirm-dialog types wired through `confirmAction` with yellow (non-red) border color to distinguish from the destructive `d` delete dialog.

### Preserved (hard invariant)
- Claude transcripts under `~/.claude/projects/<slug>/` are **never** touched by `remove` or the `X`/`Ctrl+X` TUI keybinds. `TestSessionRemove_PreservesTranscripts` enforces this at CI time.

### Tests
- `cmd/agent-deck/session_remove_cmd_test.go` — 6 subprocess tests: stopped-succeeds, running-without-force-rejected, running-with-force-succeeds, all-errored-respects-filter, transcripts-preserved, not-found-exit-2.
- `internal/ui/session_remove_tui_test.go` — 5 Seam A (model-level) tests covering `X` on stopped/error/running and `Ctrl+X` with N>0 / N=0 errored sessions.
- Full `cmd/agent-deck` suite passes under `-race` in 57.8s. Full `internal/ui` suite passes under `-race` in 29.2s. `TestPersistence_*` mandate suite passes.

## [1.7.60] - 2026-04-22

### Added
- **Group-scoped keyboard navigation in the TUI (Alt+j/k, Alt+1-9, Alt+g/G, Alt+/).** Addresses recurring feedback "jumping between shells is too complicated — shortcuts needed" (Christoph Becker, via Feedback Hub). The existing global tier — plain `j`/`k`, `1`-`9`, `g`/`gg`/`G`, `/` — continues to work exactly as before with no muscle-memory breakage or test churn. The new `Alt+`-prefixed layer restricts movement to the cursor's **current group**:
  - `Alt+j` / `Alt+k` — next / previous session in the current group. No-ops at the group boundary instead of spilling into the next group's first session.
  - `Alt+1`-`Alt+9` — jump to the Nth session within the current group (1-indexed). Plain `1`-`9` still jumps to the Nth root group.
  - `Alt+g` / `Alt+G` — first / last session in the current group.
  - `Alt+/` — fuzzy search filtered to the current group only. The local `Search` component grew a `scopedGroup` field so background session reloads (every ~2s via `h.search.SetItems(h.instances)` from seven call sites in `home.go`) do not leak out-of-group results into a scoped search session; `Hide()` clears the scope.

  "Current group" is derived from the cursor position: on a session item it's `Session.GroupPath`; on a group header it's the header's `Path`; on a window item it's the parent session's group path. See `currentGroupPath` in `internal/ui/group_nav.go`.

  **Discoverability** lands alongside the keybinds so users find out the shortcuts exist before giving up:
  - `?` help overlay gains a new "GROUP NAVIGATION (v1.7.60)" section listing all four Alt+ keybinds.
  - README grows a two-tier keybindings table (Global vs Group) with explicit scope descriptions.
  - One-shot status-bar hint on first TUI launch after upgrading to v1.7.60, reusing the existing maintenance-banner slot (no new layout math): "Tip: Alt+j/k and Alt+1-9 navigate within the current group. Press ? for all keybindings." The hint dismisses on any keypress or ESC, and a sentinel file at `~/.agent-deck/.nav-hint-v1760-shown` ensures it never reappears. Running under `AGENTDECK_PROFILE=_test` suppresses the hint so UI tests never write to a developer's real `~/.agent-deck/` directory.

  Tests: 17 new cases in `internal/ui/group_nav_test.go` — `TestGroupNav_AltJ_MovesToNextSessionInGroup`, `TestGroupNav_AltJ_DoesNotCrossGroupBoundary`, `TestGroupNav_AltK_MovesToPrevSessionInGroup`, `TestGroupNav_AltK_DoesNotCrossGroupBoundary`, `TestGroupNav_AltJ_FromGroupHeader_GoesToFirstSession`, `TestGroupNav_Alt2_JumpsToSecondInGroup`, `TestGroupNav_Alt3_JumpsToThirdInGroup`, `TestGroupNav_Alt5_BeyondGroup_IsNoop`, `TestGroupNav_Alt1_InBetaGroup_LandsOnB1`, `TestGroupNav_AltG_LowerCase_JumpsToFirstInGroup`, `TestGroupNav_AltShiftG_JumpsToLastInGroup`, `TestGroupNav_AltG_InBetaGroup_LandsOnB1NotA1`, `TestGroupNav_AltSlash_OpensSearchScopedToCurrentGroup`, `TestGroupNav_EvalHarness_RendersAndLandsOnRightSession` (end-to-end: renders TUI frame, dispatches Alt+1/2/3, asserts cursor identity + non-empty `View()` output), plus three regression tests (`TestGroupNav_Regression_PlainJ_StillMovesDownFlatList`, `TestGroupNav_Regression_PlainJ_CrossesGroupBoundary`, `TestGroupNav_Regression_Plain1_JumpsToFirstRootGroup`) pinning the global tier's existing semantics. Discoverability coverage: `TestNavHint_ShownOnFirstLaunch_DismissedAfterKeypress` and `TestNavHint_SkippedWhenSentinelExists` isolate `HOME` to a `TempDir` and unset `AGENTDECK_PROFILE` so the sentinel logic runs under test without polluting the developer's real home directory.

  Version numbering: v1.7.59 is reserved for the in-flight update-nudge session, so this release skips to v1.7.60. Matches the pre-existing ghost-version precedent (v1.7.44-45, .47, .55 were never tagged either).

## [1.7.58] - 2026-04-22

### Fixed
- **Bare-repository worktree layouts now fully supported** ([#715](https://github.com/asheshgoplani/agent-deck/issues/715), reported by [@Clindbergh](https://github.com/Clindbergh)). In a bare-repo layout (`project/.bare/` holding the git dir with `worktree1/`, `worktree2/`, … as peers), every worktree is equal — there is no "default" or "main" worktree. The previous code assumed `git rev-parse --git-common-dir` would end in `.git`, so in a bare layout `GetMainWorktreePath` silently fell through to `GetRepoRoot(dir)` and returned the *caller's own worktree path* as the "project root". That misdirected every downstream `.agent-deck/` lookup: setup scripts placed next to `.bare/` were never found, `worktree_repo_root` was logged as the wrong path on every session, and running `agent-deck worktree list` from the project root (where `.bare/` lives) failed outright with `not in a git repository`. Fix adds bare-repo detection via `git rev-parse --is-bare-repository` against the common-dir and teaches `GetMainWorktreePath` / `GetWorktreeBaseRoot` to return the parent of `.bare/` (the conventional project root) in that case. A new `IsGitRepoOrBareProjectRoot` predicate replaces the old `IsGitRepo` pre-flight check in `launch`, `add`, `session add`, and `worktree list` so callers can pass the project root transparently. The lower-level `BranchExists`, `ListWorktrees`, `RemoveWorktree`, `ListBranchCandidates`, and `CreateWorktree` funcs now resolve a nested bare repo (via a new `resolveGitInvocationDir` helper) before invoking `git -C`, so every code path downstream of `GetWorktreeBaseRoot` works on the project root without callers needing to know about the layout. Tests: 14 new RED→GREEN cases in `internal/git/bare_repo_test.go` build a real `.bare/` + 3-worktree fixture and assert (1) `IsBareRepo` / `IsBareRepoWorktree` distinguish bare-dir, linked-worktree, and normal-repo inputs, (2) `GetMainWorktreePath` returns the project root from *every* linked worktree — so there is truly no "default", (3) `GetWorktreeBaseRoot` accepts the project root itself (no `.git`) and returns the same, (4) `FindWorktreeSetupScript(projectRoot)` locates `.agent-deck/worktree-setup.sh` next to `.bare/`, (5) `CreateWorktree(projectRoot, …)` succeeds via transparent resolution to `.bare/`, (6) end-to-end `CreateWorktreeWithSetup(projectRoot, …)` on a bare fixture creates the worktree AND runs the setup script with `AGENT_DECK_REPO_ROOT` set to the project root, (7) `ListWorktrees(projectRoot)` enumerates `.bare` + 3 linked worktrees, (8) `BranchExists(projectRoot, …)` resolves true/false correctly, (9) all worktrees resolve to the same project root — no "default" concept leaks anywhere. Live-boundary evidence: before/after `agent-deck worktree list --json` from `project/` (was: `"not in a git repository"`; now: `"repo_root": "/project", "count": 4`) and from inside `worktree1/` (was: `"repo_root": "/project/worktree1"` — wrong; now: `"repo_root": "/project"`). End-to-end `add -w <new-branch> -b` from the bare project root now succeeds and runs the setup script, whereas on `main` it errored out with `Error: /project is not a git repository`.

## [1.7.57] - 2026-04-22

### Fixed
- **Right-pane preview no longer bleeds background highlights into the left pane** ([#699](https://github.com/asheshgoplani/agent-deck/issues/699), reported by @javierciccarelli on Ghostty against v1.7.43). When a Claude session's captured output contained an unclosed SGR — typically a background highlight on the user's input line whose closing reset was off-screen, clipped by the preview's width truncation, or emitted in a later capture window — the right pane's rendered line ended with SGR state still active at its newline boundary. `lipgloss.JoinHorizontal` then laid the next terminal row out as `left_pane + separator + right_pane + "\n"`, and the *next* row's left-pane whitespace was painted under the right pane's dangling highlight. Ghostty is strict about SGR persistence across rows, which is why the reporter saw a yellow band extend across the entire left column whenever they typed at the Claude prompt. Root cause was in `internal/ui/home.go:renderPreviewPane` — `ansi.Truncate` faithfully preserves the SGR *opening* of a truncated line but emits no closing reset, and the final width-enforcement pass (line 12543+) re-truncated without appending one either. Fix adds a single guard in the final pass: every line whose bytes contain an ESC (`0x1b`) now gets a hard `\x1b[0m` appended before the join, so SGR state is always reset at every newline boundary before `lipgloss.JoinHorizontal` assembles the frame. Harmless no-op on lines without ANSI; critical for lines with an unclosed highlight. This is the sibling invariant to the [#579](https://github.com/asheshgoplani/agent-deck/issues/579) CSI K/J erase-escape strip and the light-theme `remapANSIBackground` shipped with v1.6: those prevent the terminal from *starting* a bleed; this one stops state from *surviving* past a line. Regression coverage at three seams, matching the repo convention: `TestPreviewPane_RightPaneDoesNotLeakSGRState_Issue699` + `TestPreviewPane_TruncatedLineDoesNotLeakSGRState_Issue699` (Seam A unit, `internal/ui/preview_ansi_bleed_test.go` — assert no line in `renderPreviewPane`'s output leaves SGR active at its `\n`); `TestEval_FullViewDoesNotLeakSGRAcrossRows_Issue699` (Seam B eval, `eval_smoke` tier, `internal/ui/preview_ansi_bleed_eval_test.go` — drives the full `Home.View()` including `lipgloss.JoinHorizontal` and asserts the row-level invariant the user actually sees); `scripts/verify-preview-ansi-bleed.sh` (Seam C, builds the real binary and boots it in tmux as a final smoke check). Seam A and B both verified RED on the unfixed code (row 12 of the Seam B render captured `"                ... │ \x1b[43m> tell me about ghostty                ..."` — ends with SGR=43 active — exactly @javierciccarelli's screenshot) and GREEN after the one-line fix. `eval-smoke.yml` path triggers extended to include `internal/ui/home.go` and `internal/ui/preview*.go` so the Seam B eval runs per-PR on any preview-pane change. Thanks @javierciccarelli for the reproducer and the pinpoint screenshot.

## [1.7.56] - 2026-04-22

### Fixed
- **Socket isolation is now honoured on `session attach`, `session restart`, and every pty.go subprocess ([#687](https://github.com/asheshgoplani/agent-deck/issues/687) follow-up, reported by [@jcordasco](https://github.com/jcordasco) during the v1.7.50 audit).** v1.7.50 shipped `[tmux].socket_name` + `--tmux-socket` + per-session SQLite persistence and routed `session start` / `session stop` / pane probes through the `tmuxArgs` / `Session.tmuxCmd` factory — but `internal/tmux/pty.go` still assembled tmux argv by hand for six call sites, so every one of them connected to the user's **default** tmux server regardless of the session's configured socket. The classes of user-visible failure:
  1. **`session attach` silently fails** (`can't find session`) when socket isolation is enabled and the session lives on `-L <name>`. The attach argv was `exec.CommandContext(ctx, "tmux", "attach-session", "-t", s.Name)` — no `-L`, so tmux looked on the default server where the session does not exist.
  2. **`session attach-readonly` (used by the web terminal inspect flow) has the same hole** — same argv shape, same failure mode.
  3. **`(*Session).Resize(cols, rows)` retargets the default server**, so resize events for an isolated session either no-op or, if there's a same-named session on the default server, resize the wrong pane.
  4. **`AttachWindow`'s pre-attach `select-window` step runs on the default server**, so `session attach-window` selecting window 2 either fails or selects window 2 on an unrelated same-named default-server session before then correctly attaching to the isolated one (via fixed #1 above).
  5. **`StreamOutput`'s `pipe-pane -o cat` and its cancellation-path `pipe-pane` stop both run on the default server**, so streaming output from an isolated session receives zero bytes and the stop is a silent no-op.
  6. **Package-level `RefreshPaneInfoCache` fallback in `title_detection.go`** ran a `list-panes -a` on the default server, so the TUI status cache for isolation-enabled installs showed stale or empty pane titles/tool-detection on the fallback path.

  The fix routes every one of these through the existing v1.7.50 factory. Six new per-Session command-builder seams live at the bottom of `internal/tmux/pty.go` — `(*Session).attachCmd`, `attachReadOnlyCmd`, `resizeCmd`, `selectWindowCmd`, `pipePaneStartCmd`, `pipePaneStopCmd` — each delegating to `s.tmuxCmd` / `s.tmuxCmdContext` so `-L <SocketName>` lands before the subcommand when isolation is configured, and the argv stays byte-identical when it is not. Named methods (rather than inlining the factory calls) give the new regression-lint a stable target to assert argv shape against without spawning PTYs.

  The `title_detection.go` fallback now uses `tmuxExecContext(ctx, DefaultSocketName(), …)`, matching the "package-level probes read process-wide DefaultSocketName()" pattern already in use elsewhere.

  Four layers of regression coverage, all TDD red-then-green before the fix landed:
  - **Unit (`internal/tmux/pty_socket_test.go`, 7 cases)**: asserts each of the six command-builders emits the exact argv shape `["tmux", "-L", "<socket>", "<subcommand>", …]` when `Session.SocketName` is set, and `["tmux", "<subcommand>", …]` when empty (pre-v1.7.50 byte-compat).
  - **Static lint (`internal/tmux/tmux_exec_lint_test.go`, 1 case)**: AST-walks every `.go` file in the module, finds every `exec.Command("tmux", …)` and `exec.CommandContext(ctx, "tmux", …)` with a literal `"tmux"` as argv[0], and fails the build if any appears outside the allowlist. The allowlist covers the factory itself (`internal/tmux/socket.go`), the self-contained socket-aware wrapper in `internal/web/terminal_bridge.go`, the test harness's explicit `-S <path>` sandbox (`tests/eval/harness/sandbox.go`), and three specific legitimate argv shapes: `tmux -V` (binary existence check, no server connection), and the three inside-tmux `display-message` CLI helpers in `cmd/agent-deck/{cli_utils,session_cmd}.go` that read `$TMUX` env for auto-detection (adding `-L` there would over-restrict users running `agent-deck session current` from a non-agent-deck tmux pane). Adding a new source-level tmux exec site now requires either routing through the factory or editing the allowlist with justification — no more silent bypasses.
  - **Eval (`tests/eval/session/attach_socket_isolation_test.go`, 1 case, `eval_smoke` tag)**: drives the real `agent-deck` binary through the full interactive lifecycle against a real tmux server on a randomly-named isolated socket. `add` → `session start` → PTY-spawned `session attach` → verify client appears on `tmux -L <socket> list-clients` AND does NOT appear on the default server → send Ctrl+Q → clean detach with exit 0 → `session restart` → verify exactly one session on the isolated socket → `session stop` → verify zero sessions. The "PTY output dumped on failure" diagnostic makes the diagnosis actionable when a future regression fires this case.
  - **Harness (`tests/eval/harness/pty.go`)**: new `Sandbox.SpawnWithEnv(extraEnv, args…)` overlays extra env on top of the sandbox base, enabling tests (like this one) to run agent-deck under `TERM=xterm-256color` when real terminal capabilities are required — the sandbox default is `TERM=dumb` to keep termenv probes quiet, which is correct for most evals but causes tmux attach to refuse to register a client.

  All mandatory test gates pass unchanged: `TestPersistence_*`, Feedback + Sender_, Watcher framework, full `internal/tmux/...` race-detected suite.

  Thanks to [@jcordasco](https://github.com/jcordasco) for the detailed v1.7.50 audit that caught this — socket isolation at start + stop without isolation at attach would have been worse than no isolation at all, because users would have believed they were protected.
## [1.7.54] - 2026-04-22

### Added
- **Title-lock re-ship** ([#697](https://github.com/asheshgoplani/agent-deck/issues/697), reported by [@evgenii-at-dev](https://github.com/evgenii-at-dev)). The title-lock feature itself landed in main via PR [#714](https://github.com/asheshgoplani/agent-deck/pull/714) under the v1.7.52 CHANGELOG heading, but its release workflow and the follow-up v1.7.53 release both hit a pre-existing CI gap (`ubuntu-latest` ships without zoxide; the #693 quick-open picker tests short-circuit on `ZoxideAvailable()` and false-fail `go test ./...`). PR [#716](https://github.com/asheshgoplani/agent-deck/pull/716) added `apt-get install -y zoxide` to both `eval-smoke.yml` and `release.yml`. This release re-ships the v1.7.52 and v1.7.53 features as v1.7.54 so the title-lock fix (and the #709 `--select` flag that briefly tagged as v1.7.53 without artifacts) actually reach binary releases. **No source-code changes for the title-lock feature between v1.7.52 and v1.7.54** — the PR [#714](https://github.com/asheshgoplani/agent-deck/pull/714) commit is unchanged on main; only the release infrastructure around it was fixed. See the "[1.7.52]" entry below for the full feature description and the TDD evidence.
- **No-op for the #709 `--select` behaviour** — see the "[1.7.53]" entry below; re-shipped identically.

### Fixed
- **Release workflow infrastructure gap unblocked** ([#716](https://github.com/asheshgoplani/agent-deck/pull/716)): `release.yml` and `eval-smoke.yml` now install zoxide before running `go test ./...`. Without this every release tag between v1.7.52 and v1.7.54 failed its goreleaser step, leaving orphan tags with no binaries. Future releases on `ubuntu-latest` are unblocked.

## [1.7.53] - 2026-04-22

### Added
- **`--select <id|title>` CLI flag: launch the TUI with the cursor preselected on a specific session, while keeping every group visible in the sidebar** ([#709](https://github.com/asheshgoplani/agent-deck/issues/709), requested by [@tarekrached](https://github.com/tarekrached)). Before this change, the only way to "jump to" a session at launch was `-g <group>`, which also hid every other group from the sidebar — useful when you want to scope the TUI to one area, but wrong when you just want to land on a session without losing the rest of the tree. `--select` is the orthogonal primitive: it positions the cursor on the matching session (ID or title, case-insensitive, whitespace-tolerant) on first render and leaves the group tree untouched. Precedence with `-g` is well-defined: if both are passed, `-g` still scopes the visible groups and `--select` positions the cursor **within that scope**; if the selected session is outside the scope, `--select` is ignored and a `Warning: --select "X" is not in group "Y"; cursor will not be repositioned` line is printed to stderr so the mismatch is visible without digging through logs. Implementation: a new `extractSelectFlag` in `cmd/agent-deck/main.go` mirrors the existing `extractGroupFlag` pattern (both `--select foo` and `--select=foo` forms), and `Home.SetInitialSelection` + `Home.applyInitialSelection` in `internal/ui/home.go` queue the preselection until the first `loadSessionsMsg` arrives — `applyInitialSelection` runs immediately after `rebuildFlatItems` so it respects any active group scope, and it is idempotent so normal cursor navigation after the first render is not overridden. The match order is: exact ID first, then case-insensitive title equality, then lower-cased whitespace-trimmed title — this lets `--select "My Project"` work even if the user shell-quotes the title differently from how it was stored. Tests: 7 new RED→GREEN cases — `TestExtractSelectFlag` (7 sub-tests covering flag parsing forms and interaction with `-p`/`-g`), `TestExtractSelectFlag_PreservesGroupFlag`, `TestSetInitialSelection_PositionsCursorAndKeepsAllGroupsVisible` (the core #709 assertion: cursor on requested session AND all three test groups remain in `flatItems`), `TestSetInitialSelection_MatchesByTitle`, `TestSetInitialSelection_GroupScopePrecedence` (3 sub-tests for in-scope / out-of-scope / unknown-id paths), `TestSetInitialSelection_NormalizationIsLenient`. End-to-end evidence in `scripts/verify-select-flag.sh` (headless tmux + `capture-pane`): seeds three sessions across three groups, launches the real binary, captures the pane, asserts the cursor marker is on the selected session and all three groups remain visible in the sidebar, then runs the `-g work --select beta` scenario and asserts the stderr warning fires. No changes to `-g` semantics, no changes to the persisted cursor-restore path beyond letting `--select` take precedence on the very first load.

## [1.7.52] - 2026-04-22

### Added
- **`--title-lock` flag + `session set-title-lock` subcommand prevent Claude's session name from overriding the agent-deck title ([#697](https://github.com/asheshgoplani/agent-deck/issues/697), reported by [@evgenii-at-dev](https://github.com/evgenii-at-dev)).** Conductor workflow: launch `agent-deck launch -t SCRUM-351 -c claude --title-lock` on a worker, then Claude's own `/rename` of its session (or the auto-generated first-message summary like `auto-refresh-task-lists`) is prevented from syncing back into the agent-deck title. Without this, the conductor loses the semantic identity it assigned to the child session on the first hook tick — making it impossible to tell which worker is working on which ticket once Claude has spoken. Three call sites:
  1. **`Instance.TitleLocked bool`** (new field, persisted in `instances.title_locked` SQLite column via schema bump v7 → v8, additive ALTER TABLE with `DEFAULT 0` so every pre-v1.7.52 row reads as unlocked and the existing `applyClaudeTitleSync` path stays default-on for them). JSON tag `title_locked,omitempty` keeps the wire format backwards-compatible with any third-party tooling that reads the state-db JSON dumps.
  2. **`applyClaudeTitleSync` gate** (`cmd/agent-deck/hook_name_sync.go`): after resolving the target Instance, an early-return `if target.TitleLocked` skips the Title mutation and the SaveWithGroups write — keeping the #572 default behaviour (Claude `--name`/`/rename` syncs into agent-deck) untouched for the 99% case while giving conductors an opt-in off switch.
  3. **CLI surface**: `agent-deck add` and `agent-deck launch` gain `--title-lock` (with `--no-title-sync` as an alias for discoverability); `agent-deck session set-title-lock <id> <on|off>` toggles an already-created session (accepts `true`/`false`/`1`/`0`/`yes`/`no` too for script friendliness). `session show --json` now emits `title_locked: true|false` so conductors can query state without reading the SQLite directly.

  Tests (TDD — RED captured on baseline before the implementation landed):
  - `TestApplyClaudeTitleSync_NoopWhenTitleLocked` in `cmd/agent-deck/hook_name_sync_test.go` — seeds an Instance with `TitleLocked: true` and a matching Claude session metadata file, invokes `applyClaudeTitleSync`, asserts the Title did NOT change and that `TitleLocked` survived the round-trip (guards against silent persistence regressions).
  - `TestStorageSaveWithGroups_PersistsTitleLocked` in `internal/session/storage_test.go` — round-trips two instances (one locked, one unlocked) through `SaveWithGroups`, then reloads via BOTH `LoadWithGroups` (full hydration, TUI path) and `LoadLite` (fast CLI path), asserting the bool survives each path and that the default (false) doesn't leak across rows.
  - The three existing `TestApplyClaudeTitleSync_*` cases (UpdatesInstance / NoopWhenNameMissing / NoopWhenNameEqualsTitle) continue to pass unchanged, proving the #572 default behaviour is preserved.
  - End-to-end eval harness at `tests/eval/title-lock.eval.sh` drives the real binary through three real-world scenarios in a disposable `HOME`: (A) add with `--title-lock` blocks Claude's rename; (B) `session set-title-lock off` re-enables sync on the next hook tick; (C) `set-title-lock on` re-freezes the title against a subsequent rename. Smoke-tier — designed to run on every PR that touches session lifecycle.

  Thanks to [@evgenii-at-dev](https://github.com/evgenii-at-dev) for the detailed conductor-workflow bug report that caught this.

## [1.7.51] - 2026-04-22

### Fixed
- **Settings TUI no longer drops the `[tmux]` config block on save** ([#710](https://github.com/asheshgoplani/agent-deck/issues/710), reported on v1.7.50). Pressing `S` in the TUI, toggling any setting, and saving was silently zeroing the entire `[tmux]` table on disk — `inject_status_line`, `launch_in_user_scope`, `detach_key`, `socket_name` (v1.7.50), and `options` were all gone after the next reload. Root cause: `SettingsPanel.GetConfig` reconstructs the to-be-saved `UserConfig` from the panel's visible widget state and pass-through-copies every section it doesn't render (MCPs, Tools, Profiles, Worktree, …) from `originalConfig`, but `Tmux` had been omitted from that copy block. Same class of bug as [#584](https://github.com/asheshgoplani/agent-deck/pull/584) (Worktree) and the structural reason we couldn't reproduce the original [#687](https://github.com/asheshgoplani/agent-deck/issues/687) `inject_status_line` report by editing `config.toml` directly — the reporter was hitting the Settings TUI save path, not the loader. Fix is one line: `config.Tmux = s.originalConfig.Tmux` added to the preservation block in `internal/ui/settings_panel.go`. Coverage gap closed by two new tests: `TestSettingsPanel_Tmux_GetConfigPreservesHiddenFields` (unit, mirrors the existing Worktree guard) asserts `GetConfig()` round-trips `InjectStatusLine`, `LaunchInUserScope`, and `DetachKey` from `originalConfig`; `TestEval_SettingsTUI_SavePreservesTmux` (eval_smoke tier in `internal/ui/settings_panel_eval_test.go`) drives the full `LoadUserConfig → SettingsPanel.LoadConfig → GetConfig → SaveUserConfig → re-read TOML` round-trip against a scratch `$HOME` to prove `[tmux]` survives a real save with a non-tmux setting changed (theme dark → light). Both tests were verified RED on the unfixed code and GREEN after the one-line fix. Thanks to @jcordasco for the exact diagnosis and suggested fix in #710.

## [1.7.50] - 2026-04-21

### Added
- **Tmux socket isolation (phase 1) — agent-deck can now run on a dedicated tmux server, fully separate from your interactive tmux** ([#687](https://github.com/asheshgoplani/agent-deck/issues/687), completes the root-cause fix for [#276](https://github.com/asheshgoplani/agent-deck/issues/276)). Opt in via a single config line:
  ```toml
  [tmux]
  socket_name = "agent-deck"
  ```
  Every agent-deck session now spawns as `tmux -L agent-deck …` — a separate tmux server whose socket lives at `$TMUX_TMPDIR/tmux-<uid>/agent-deck`. Your regular tmux at `default` is never touched. `[tmux].inject_status_line`, bind-key, and global `set-option` mutations stay on the agent-deck server; your personal status bar, plugins, and theme are untouched. A stray `tmux kill-server` in your shell cannot take agent-deck sessions down with it. `tmux -L agent-deck ls` from the shell shows exactly agent-deck's sessions.

  **Default behavior unchanged.** Leave `socket_name` unset (the default) and agent-deck behaves exactly like v1.7.49: it uses your default tmux server. This is a pure opt-in — **zero behavior change for existing users**.

  **Per-session override.** Both `agent-deck add --tmux-socket <name>` and `agent-deck launch --tmux-socket <name>` override the installation-wide default for one session. Precedence: CLI flag > `[tmux].socket_name` > empty.

  **Per-session persistence.** Each Instance captures its socket name in SQLite at creation time (new `tmux_socket_name` column, schema v7 with an additive `ALTER TABLE` migration — legacy rows default to `''`). Every lifecycle operation (start/stop/restart/revive, status probe, capture-pane, send-keys, kill-session) reads `Instance.TmuxSocketName` and targets that socket. Changing `socket_name` in config later does **not** migrate existing sessions — they remain reachable on the socket they were created on. Mixing sockets mid-life would strand the pane; the immutable-after-creation contract prevents that.

  **Scope of changes.** A single command-factory pair — `tmux.tmuxArgs(socketName, args...)` + the `Exec`/`ExecContext` public wrappers — centralises the `-L <name>` injection. Every one of the ~50 `exec.Command("tmux", …)` call sites across `internal/tmux/`, `internal/session/`, `internal/ui/`, `internal/web/`, and `cmd/agent-deck/` now routes through this factory or its `(*Session).tmuxCmd` counterpart, so a future socket-selection change (phase 2/3: per-conductor sockets, `-S <path>` support, session-migrate subcommand) has exactly one hook point. The three package-level probes (`IsServerAlive`, `RefreshSessionCache`, `recoverFromStaleDefaultSocketIfNeeded`) read a process-wide `tmux.DefaultSocketName()` seeded once at `main.go` startup from `session.GetTmuxSettings().GetSocketName()`. `tmux -V` version check intentionally stays plain — it does not connect to any server, so socket selection is moot. The web PTY bridge's existing `-S <path>` fallback from the `TMUX` env var is preserved — per-session `TmuxSocketName` takes precedence when set.

  **Reviver wiring.** `Reviver.TmuxExists` signature changed from `func(name string) bool` to `func(name, socketName string) bool` so revive scans probe the right tmux server. Probing the default server for a session living on an isolated socket would wrongly classify it as dead; this callback now receives `Instance.TmuxSocketName` from `Classify()` and the default helper (`defaultTmuxExists`) forwards it to a new `tmux.HasSessionOnSocket(socket, name)`. `PipeManager.Connect` and `NewControlPipe` also gained a `socketName` parameter so reconnect loops target the right server for the entire life of the pipe.

  **Tests.** 17 new tests covering the full surface: `TestTmuxArgs_*` (5 cases — empty socket pass-through, `-L` injection, caller-slice immutability, empty args, whitespace-only trim), `TestSession_TmuxCmd_*` (2 — per-session builder honors `Session.SocketName`), `TestDefaultSocketName_*` (3 — process-wide default init/set/trim), `TestGetTmuxSettings_SocketName_*` (4 — TOML round-trip, explicit value, whitespace-trim, whitespace-only→empty), `TestNewInstance_SocketName_*` + `TestNewInstanceWithTool_SocketName_*` + `TestRecreateTmuxSession_PreservesSocketName` (4 — constructor seeding from config, tool-aware constructor parity, restart-preserves-captured-socket invariant), `TestStorage_TmuxSocketName_{Roundtrip,EmptyRoundtrip}` (2 — SQLite save→close→reopen→load for both isolated and legacy rows), `TestReviver_*` (3 — Classify threads the socket name into `TmuxExists`, legacy instances probe with empty socket, `ReviveAction` receives the instance socket name), `TestTmuxAttachCommand_SocketNameOverridesEnv` + `TestTmuxAttachCommand_WhitespaceSocketNameFallsBackToEnv` (2 — web PTY bridge precedence and whitespace defensive fallback). Every mandatory test gate from CLAUDE.md (`TestPersistence_*`, `Feedback*`, `Sender_*`, watcher framework tests, behavioral evaluator harness introduced in v1.7.49) continues to pass unchanged — socket isolation adds a new axis to the tmux-command contract without weakening the session-persistence, systemd-scope, or user-observable-behavior invariants. (Note: a real-tmux eval case exercising `agent-deck add --tmux-socket …` + `session start` + `display-message -p` on the isolated socket is tracked as a phase-2 follow-up; phase 1 relies on unit + integration coverage of the factory, persistence, and reviver surfaces plus the v1.7.49 `TestEval_Session_InjectStatusLine_RealTmux` which exercises the default-socket path unchanged.)

  **Migration.** Docs-only in this release. There is no `session migrate-socket` subcommand yet — moving existing sessions to the isolated socket requires either re-creating them via `agent-deck add`, or hand-editing `~/.agent-deck/<profile>/state.db` (`UPDATE instances SET tmux_socket_name = 'agent-deck' WHERE id = '…'`) and restarting agent-deck. The dedicated subcommand is tracked for phase 2 along with per-conductor sockets and `-S <socket-path>` support. See the "Socket Isolation" section in README for the full migration recipe.

## [1.7.49] - 2026-04-21

### Added
- **Behavioral evaluator harness ([#37](https://github.com/asheshgoplani/agent-deck/issues/37)).** New test layer at `tests/eval/` that catches the class of regressions where a Go unit test passes but the user sees the wrong thing. Motivated by three recent shipped-but-unit-test-invisible bugs: v1.7.35 CLI disclosure buffered behind stdin (`strings.Builder` hid the prompt until after the function returned; unit tests used the same type, so the bug was invisible), v1.7.37 TUI feedback dialog going straight from comment to send with no disclosure step, and the #687 `inject_status_line` misdiagnosis where unit tests asserted on struct fields and argv slices instead of what real tmux actually displayed. Harness stack: per-test scratch `HOME`, isolated tmux socket via a wrapper shim that splices `-S <sock>` into every `tmux` invocation the binary makes, a `gh` shim that records argv+stdin to a JSON log and scripts success/failure, and a `github.com/creack/pty`-based PTY driver with an `ExpectOutputBefore(want, before, timeout)` matcher that structurally defeats `strings.Builder`-style buffering regressions (under a real PTY, a buffered wrapper makes tokens arrive only after the next stdin read, so the wait times out). Three RFC §7 cases ship in this release: `TestEval_FeedbackCLI_DisclosureBeforeConsent` (PTY-driven, asserts the `Rating` prompt and the "posted PUBLICLY" disclosure both arrive before the binary blocks on stdin — catches any future strings.Builder-style regression structurally), `TestEval_FeedbackTUI_DisclosureStepExists` + `TestEval_FeedbackCLI_and_TUI_HaveEquivalentDisclosure` (drives the `FeedbackDialog` state machine end-to-end and proves the two surfaces carry the same disclosure tokens), and `TestEval_Session_InjectStatusLine_RealTmux` (runs `agent-deck add` + `session start` against a per-sandbox tmux socket, then queries `display-message -p '#{status-right}'` to assert the injected bar actually reaches the tmux server). Each case was verified TDD-style before shipping: the fix was temporarily reverted in the product code, the test was confirmed to fail with a diagnostic that identifies the exact regression (strings.Builder buffering → `Rating` prompt times out; stepConfirm collapsed → "expected stepConfirm (disclosure step), got stepSent"; buildStatusBarArgs forced nil → `status-right` is tmux's default template instead of agent-deck's injected one), then the fix was restored. Tiered CI: `.github/workflows/eval-smoke.yml` runs `go test -tags eval_smoke` on every PR that touches the affected paths (3-minute timeout, blocking), and `release.yml` adds an `eval_smoke eval_full` step before GoReleaser so a release that fails eval does not get a tag. Linux-only in CI per the RFC's cost analysis; macOS dev runs locally. See `docs/rfc/EVALUATOR_HARNESS.md` for the full design and `tests/eval/README.md` for how to add cases. CLAUDE.md gains an "eval case required for interactive flow changes" mandate mirroring the existing session-persistence, watcher, and feedback mandates.
## [1.7.48] - 2026-04-21

### Added
- **`agent-deck session send --stream`: structured JSONL streaming of the agent's reply while it is still being produced ([#31](https://github.com/asheshgoplani/agent-deck/issues/31), resolves [#689](https://github.com/asheshgoplani/agent-deck/issues/689)).** Previously `session send` either returned a one-shot snapshot (default), a running-status heartbeat (`--wait`), or nothing at all (`--no-wait`) — long assistant turns with intermediate tool calls were opaque to every caller except a human watching tmux. The new `--stream` flag tails the Claude JSONL transcript as it is appended and emits a line-delimited event stream to stdout: `start` (carries `schema_version` so consumers can branch on future schema moves), `text` (text-block deltas, batched on 10s idle / 4000-char / 3-tool boundaries with `--stream-idle`/`--stream-char-budget`/`--stream-tool-budget` overrides), `tool_use` (name + input), `tool_result` (matching `tool_use_id` + content), `stop` (with `reason` = `end_turn`/`max_tokens`/`stop_sequence`), and `error` (on idle timeout or upstream failure). The streamer runs in `internal/session/transcript_streamer.go`: it opens the transcript at `~/.claude/projects/<encoded>/<session-id>.jsonl`, tracks a file offset plus a UUID dedup set for idempotency under rewind, drops records whose `timestamp` is before `sentAt - 250ms` to avoid replaying pre-send history, and walks each assistant/user record's `content` blocks to translate them into events. Text blocks from the same assistant message are merged and flushed on the first of: a later `tool_use` in the same message, the 4000-char budget, the 3-tool budget, or idle timeout. `stop_reason == "tool_use"` is NOT treated as terminal — the streamer keeps running so the subsequent `tool_result` + next assistant turn stream through as one continuous flow. Phase 1 is Claude-only (Claude Code Opus/Sonnet/Haiku via `IsClaudeCompatible`) because the transcript format is Claude-specific; non-Claude tools (codex, gemini, aider, shell) get a clean `--stream is not supported for tool %q (Phase 1 supports Claude-compatible tools only)` error and exit 1 at the CLI entry point via `streamPreconditionError()` before any tail begins. `--stream` and `--wait` are mutually exclusive. The existing `--wait` + `--no-wait` + default paths are unchanged; callers that don't pass `--stream` see byte-identical behavior to v1.7.47. 10 new tests in `internal/session/transcript_streamer_test.go` (defaults + overrides of the batching triad, start/text/tool_use/tool_result/stop event emission, pre-sentAt record skipping, natural end_turn return, idle-timeout error, char-budget flush, context-cancel return) plus 3 in `cmd/agent-deck/session_stream_test.go` (Claude-compatible allowed, non-Claude rejected with a message naming the flag and tool, end-to-end tail-to-stdout against a hand-authored JSONL fixture). Unlocks the conductor loop's streaming hop that #689 blocked.

## [1.7.45] - 2026-04-21

### Fixed
- **Transition notifier no longer silently loses events when the parent conductor is busy ([#39](https://github.com/asheshgoplani/agent-deck/issues/39), [#40](https://github.com/asheshgoplani/agent-deck/issues/40)).** Production logs for the 24 hours before this release showed a 23% delivery rate (45 sent / 198 generated) on transition notifications: **105 events (53%)** took the silent-loss path `deferred_target_busy → forgotten`, while another 47 were root-conductor transitions with no parent and 1 was an outright send failure. Two distinct problems combined to produce that number and both are fixed here.

  **Primary bug — deferred events were silently dropped.** When a child session transitioned `running → waiting` while the parent conductor happened to be `StatusRunning` (mid-tool-call), the notifier wrote `delivery_result=deferred_target_busy` to `transition-notifier.log` and returned, deliberately not marking the event in the dedup state so a later poll could retry. But `TransitionDaemon.syncProfile()` unconditionally updated `d.lastStatus[profile]` after every pass, including on deferred events. On the next poll cycle `prev[id]` was `"waiting"` (the new state), so `ShouldNotifyTransition("waiting", "waiting")` returned false and the transition was never re-offered. The intended retry loop did not exist. Fix: a persistent deferred-retry queue at `~/.agent-deck/runtime/transition-deferred-queue.json`. `NotifyTransition` now calls `EnqueueDeferred(event)` on the busy-target path; `syncProfile` calls `notifier.DrainRetryQueue(profile)` at the top of every poll (ahead of the `initialized` gate so `notify-daemon --once` also drains). Drain walks each entry, dispatches via the async sender when `liveTargetAvailability` reports the target is not `StatusRunning`, and age-outs stale entries to `notifier-missed.log` with `reason=expired` after `defaultQueueMaxAge = 10m` or `defaultQueueMaxAttempts = 20`. Queue entries are keyed by `(child_session_id, from_status, to_status)` so repeat defers of the same transition refresh the event but preserve `FirstDeferredAt` — the age-out timer is honest across the full life of a stuck transition. The queue persists across notifier restarts (daemon reload or process crash) because the file is rewritten under a `.tmp + rename` on every mutation.

  **Secondary bug — head-of-line blocking in the dispatch path.** The notifier's send to a target was synchronous: a slow `tmux send-keys` against one pane serialized every subsequent notification across unrelated targets in the same poll cycle. On a conductor host with many active children, one hung pane could delay notifications for an entire poll interval. Fix: `dispatchAsync` spawns one goroutine per notification, gated by a per-target semaphore (`map[string]chan struct{}` of buffer 1). Each send runs under a 30s default timeout (`defaultSendTimeout = 30 * time.Second`). Three terminal states land in logs: `sent`/`failed` go to the existing `transition-notifier.log` stream; `timeout` (send ran past 30s) and `busy` (target already had an in-flight send) go to a new `~/.agent-deck/logs/notifier-missed.log` — operators now have an actionable evidence trail instead of a silent miss. The sender goroutine holds its target's semaphore slot until the underlying `SendSessionMessageReliable` actually returns, even if the watcher already declared a timeout; this prevents a second `tmux send-keys` from racing the first on the same pane.

  **`notify-daemon --once` flush.** Because dispatch is now asynchronous, the `--once` CLI path would have exited before goroutines finished writing their log entries. `TransitionDaemon.Flush()` waits on both the watcher and sender WaitGroups; `handleNotifyDaemon` in the `--once` branch calls it before returning so that `notify-daemon --once` remains deterministic under test.

  **Investigation of #40 ("conductor stopped when children silent").** A parallel investigation (`INVESTIGATION_40_CONDUCTORS_STOPPED.md`) confirmed the "stopped" symptom is **not** caused by a silence/idle detector in `watchdog.py` or the agent-deck daemon. Neither code path flips a conductor to `error` based on elapsed silence. The real triggers are tmux-server SIGSEGV cascades (documented in `FORENSIC_2026_04_20_MASS_DEATH.md`) and `claude --resume` failures that leave a pane dead within the watchdog's 15s restart-success window. Those are out of scope for this release; #40 stays open for a separate fix.

  **Test harness and verification.** Twelve new unit tests in `internal/session/transition_notifier_async_test.go` and `transition_notifier_queue_test.go` cover: slow-target-doesn't-block-fast-target (throughput), timeout → missed.log, concurrent-same-target → busy miss, normal sent path, explicit send error → failed (not missed), queue enqueue persistence, drain-dispatch-when-free, drain-keeps-busy-entries, drain-expires-old-entries, queue survives notifier reload, and the integration case proving `NotifyTransition` with a `StatusRunning` parent enqueues rather than marking the event notified. A new `scripts/verify-notifier-async.sh` harness uses the built binary against a real tmux server under an isolated `HOME`: it seeds a deferred queue entry, runs `notify-daemon --once`, and asserts (a) the delivery log shows `delivery_result=sent`, (b) the queue is cleared, (c) the literal `[EVENT] Child 'child-e2e'` banner appears in the parent's live tmux pane (confirming the real `tmux send-keys` pipeline end-to-end), and (d) `notifier-missed.log` stays empty on the happy path.

## [1.7.44] - 2026-04-21

### Changed
- **Mobile web terminal input** ([#652](https://github.com/asheshgoplani/agent-deck/pull/652) by [@JMBattista](https://github.com/JMBattista)): mobile clients (`pointer: coarse`) no longer enforce an implicit read-only mode in the web UI. Keystrokes from phones/tablets now flow to the tmux session like any other client. To preserve the previous behavior, start the web server with `agent-deck web --read-only` — the server-side flag now owns read-only enforcement for all devices. Rebuild of JMBattista's original PR #652 (which had accumulated merge conflicts across 9 intervening releases); authorship is preserved via `Co-Authored-By` trailer on the rebuilt commit. Four surgical changes in `internal/web/static/app/TerminalPanel.js`: (1) the `const isMobile = isMobileDevice()` component-scope variable is removed, (2) `disableStdin: mobile` in the `new Terminal({...})` constructor becomes `disableStdin: false`, (3) the `if (!mobile) { inputDisposable = terminal.onData(...) }` gate becomes an unconditional `const inputDisposable = terminal.onData(...)` so phone/tablet keystrokes reach the WebSocket, (4) the mobile-only `container.addEventListener('touchstart', (e) => e.preventDefault())` block and the `READ-ONLY: terminal input is disabled on mobile` yellow banner are both deleted. The `readOnlySignal` + `payload.readOnly || mobile` OR in `onWsMessage` loses the `|| mobile` half so the server-side `--read-only` flag is the single source of truth for input enablement across all device types. PERF-E listener-site count drops from 9 to 8 (the mobile-only anonymous touchstart preventDefault was the 9th site); `tests/e2e/visual/p8-perf-e-listener-cleanup.spec.ts` updated to assert `controller.signal` appears `>=8` times, and `tests/e2e/visual/p1-bug6-terminal-padding.spec.ts` flips from asserting the READ-ONLY banner is present to asserting it is absent, plus two new structural tests (`terminal.onData is not gated on !mobile`, `disableStdin is not OR-ed with mobile on status messages`) to guard the rebuild from regressing.
## [1.7.43] - 2026-04-21

### Fixed
- **Zombie tmux clients and MCP subprocesses no longer accumulate in long-running agent-deck TUI and web processes** ([#677](https://github.com/asheshgoplani/agent-deck/issues/677)): four distinct `exec.Cmd.Start()` call sites were paired with a `cmd.Wait()` that only fired on the manual-shutdown path, so any child that exited on its own — MCP server crash, tmux session killed externally, triage `agent-deck launch` exiting normally, tmux server reload — became a zombie entry in the process table that was never reaped. On one live conductor this week: **10 zombies on the TUI** (all `npm exec`/`uv` MCP children from `broadcastResponses`) plus **43 zombies across web/TUI** cascades earlier the same day. Per-zombie memory is tiny, but accumulation is unbounded: over a week-long agent-deck session with an attached MCP pool and active watcher triage this bloats the process table and eventually hits the per-UID process limit, manifesting as `fork/exec` failures far from the real cause. Four fix sites:
  1. **`internal/tmux/controlpipe.go`** — the `reader()` goroutine that parses `tmux -C` protocol output saw stdout-EOF when the subprocess died and closed `Done()`, but never called `cmd.Wait()`. Only `Close()` reaped, so if the `PipeManager` reconnect loop gave up or a session was removed, Close was skipped and the zombie persisted. Fix: a new `reap()` helper guarded by `sync.Once` is called from both the `reader()` defer (natural EOF path) and `Close()` (manual shutdown), so exactly one goroutine runs `cmd.Wait()` no matter which event fires first.
  2. **`internal/mcppool/socket_proxy.go`** — `broadcastResponses` saw MCP stdout EOF, set status to `StatusFailed`, and closed client connections, but never called `mcpProcess.Wait()`. The zombie lingered until `Stop()` / `RestartProxy()` was invoked, which for an idle or rarely-used MCP may be never. Same `waitOnce` + `reap()` pattern wired into `broadcastResponses` (EOF path), `Stop()` (graceful shutdown path), and the `net.Listen` fallback that kills on socket-creation failure. Matches the 10 `npm exec`/`uv` zombies observed on the live conductor.
  3. **`internal/watcher/triage.go`** — `AgentDeckLaunchSpawner.Spawn()` did `cmd.Start()` and returned without ever waiting on the child. Every triage event produced exactly one zombie. Fix: a `go func() { _ = cmd.Wait() }()` reaper goroutine launched after `Start()` succeeds, so the child is reaped whenever it exits. Tested by stub-binary spawn: 25 spawns → 0 zombies.
  4. Tests: `TestControlPipe_NoZombie_WhenProcessExits`, `TestControlPipe_NoZombie_ManyCycles` in `internal/tmux/zombie_reap_test.go` (20 kill-session cycles, asserts zombie count does not grow); `TestSocketProxy_NoZombie_OnProcessExit` in `internal/mcppool/socket_proxy_zombie_test.go` (15 cycles of `sh -c "exit 0"` MCP processes, asserts no zombie after broadcastResponses EOF); `TestAgentDeckLaunchSpawner_NoZombie` in `internal/watcher/triage_zombie_test.go` (25 triage spawns with a stub agent-deck, asserts no zombie remains). Each test reads `/proc/<pid>/status` for `State: Z (zombie)` so failures print the exact growth delta. Linux-only (tests `t.Skip()` when `/proc` is absent) — the production code fixes are portable.

## [1.7.42] - 2026-04-21

### Changed
- **CI: audit + fix-or-disable broken gates ([#682](https://github.com/asheshgoplani/agent-deck/issues/682)).** Two PR gates removed, zero fixed in place, four still active. Green now means green again. Every PR merged between v1.7.34 and v1.7.41 carried a red `Visual Regression` check and in most cases a red `Lighthouse CI` check too, and the recurring "ignore the red, it's just visual-regression" exception was training the team to merge through real failures. Both gates shared the same root cause — `./build/agent-deck web` imports bubbletea transitively and fails its cancel-reader init on headless CI runners (`error creating cancelreader: bubbletea: error creating cancel reader: add reader to epoll interest list`), so the test server never binds and every Playwright/Lighthouse spec fails with `ERR_CONNECTION_REFUSED`. The Lighthouse budget in `.lighthouserc.json` was also never re-baselined against the current webui bundle. Fixing the server-start path (PTY wrapper or a `--no-tui` startup flag) is tracked as a stability-ledger follow-up; until then, per the audit recommendation, both PR gates are **removed**:
  - `.github/workflows/visual-regression.yml` — **deleted.** Same test matrix still runs on the Sunday cron via `weekly-regression.yml`. Local run: `cd tests/e2e && npx playwright test --config=pw-visual-regression.config.ts` against a local `agent-deck web`.
  - `.github/workflows/lighthouse-ci.yml` — **deleted.** Same Lighthouse suite still runs weekly via `weekly-regression.yml`. Local run: `./tests/lighthouse/calibrate.sh` then `npx lhci autorun --config=.lighthouserc.json`.

  Remaining active PR gate is `session-persistence.yml` (the `TestPersistence_*` suite plus `scripts/verify-session-persistence.sh`), which has passed consistently on every run and gates the class of bug the v1.5.2 mandate was written to prevent. `release.yml`, `pages.yml`, `issue-notify.yml`, `pr-notify.yml`, `weekly-regression.yml` are unchanged. New `.github/workflows/README.md` documents the full disposition and the local-run commands, and flags that `weekly-regression.yml` currently hits the same bubbletea/TTY failure (but is alert-only and idempotent, so at most one open issue per week — not a flood). No source code changed, no tests changed — this is strictly a CI-topology edit.

## [1.7.41] - 2026-04-20

### Fixed
- **Feedback prompt no longer spams brand-new users on their first few launches.** Reported in the wild as "I've hardly used it yet, why are you constantly asking me to rate it?" — before v1.7.41, the TUI auto-prompt fired on every launch as long as `FeedbackEnabled` + not-yet-rated-this-version + `ShownCount < MaxShows` (default 3) — so a fresh user opening agent-deck three times in a row would see the same rating prompt back-to-back with no usage signal gating it. Fix introduces three new pacing fields in `feedback.State` (`FirstSeenAt time.Time`, `LastPromptedAt time.Time`, `LaunchCount int`) and tightens `ShouldShow` with two new gates on top of the existing preconditions: (1) the first prompt requires BOTH at least `MinDaysBeforeFirstPrompt` days since `FirstSeenAt` (default **3**) AND at least `MinLaunchesBeforeFirstPrompt` process starts (default **7**); (2) after any prompt is shown, subsequent prompts are throttled for `PromptCooldownDays` (default **14**). `RecordLaunch(state, now)` runs once per TUI process start in `cmd/agent-deck/main.go` just before `ui.NewHomeWithProfileAndMode` — it increments `LaunchCount` and seeds `FirstSeenAt` on the very first call (never overwrites it, so pacing persists across version upgrades). `RecordShown(state, now)` signature gained a `now time.Time` parameter; it now stamps `LastPromptedAt` at display time so the cooldown engages. `RecordRating` deliberately does NOT touch the new pacing fields — ShownCount still resets per-rating (so the next version can prompt again up to MaxShows times), but FirstSeenAt/LastPromptedAt/LaunchCount survive so pacing stays honest across the upgrade. `ShouldShow(state, version, now time.Time)` signature also gained a clock parameter so the pacing thresholds are fully testable under a stable-clock harness with no wall-clock flakiness. Four env vars let the test suite override the constants without rebuilding: `AGENTDECK_FEEDBACK_MIN_DAYS`, `AGENTDECK_FEEDBACK_MIN_LAUNCHES`, `AGENTDECK_FEEDBACK_COOLDOWN_DAYS` (deliberately undocumented in README — test-harness use only). JSON state file (`~/.agent-deck/feedback-state.json`) gains three new fields serialized via time.Time's RFC3339 round-trip; loading a pre-v1.7.41 file works unchanged (zero-valued time.Time is treated as "no signal yet" and blocks the prompt until `RecordLaunch` seeds `FirstSeenAt` on the next TUI start). Opt-out still wins over every pacing gate, already-rated-this-version still wins, max-shows still wins — pacing is strictly additive, never relaxing the prior gates. Tests: 14 new cases in `internal/feedback/pacing_v1741_test.go` — `TestPacing_NewUser_FirstSeenSetOnRecordLaunch`, `TestPacing_RecordLaunch_DoesNotOverwriteFirstSeenAt`, `TestPacing_1Day_3Launches_Blocked`, `TestPacing_4Days_10Launches_Shown`, `TestPacing_4Days_3Launches_Blocked`, `TestPacing_1Day_10Launches_Blocked`, `TestPacing_AfterShown_CooldownBlocks`, `TestPacing_CooldownExpired_ShownAgain`, `TestPacing_EnvOverride`, `TestPacing_OptOutWinsOverPacing`, `TestPacing_AlreadyRatedWinsOverPacing`, `TestPacing_MaxShowsWinsOverPacing`, `TestPacing_RecordRating_PreservesPacingFields`, `TestPacing_StateRoundtrip`. Legacy tests in `internal/feedback/feedback_test.go` were updated to pass a pre-seeded `FirstSeenAt` + `LaunchCount` (via a new `oldShouldShowBypass` helper) so they continue to assert the original enabled/not-rated/under-max gates without drowning in pacing boilerplate. README gains a "Feedback prompt frequency" paragraph under the existing Feedback section; `agent-deck feedback --help` grows a "Prompt frequency (v1.7.41+)" block summarizing the same rules.

## [1.7.40] - 2026-04-20

### Fixed
- **`agent-deck launch` child sessions no longer leak a second `bun telegram` poller against the conductor's bot token** (stability-ledger row **S8**): the v1.7.35 / [#680](https://github.com/asheshgoplani/agent-deck/issues/680) `TELEGRAM_STATE_DIR` strip was deliberately narrow — it only fired when the child's group was paired with a `[conductors.<group>]` block **and** that group had an `env_file`. Every `agent-deck launch` spawn outside that triangle (unrelated group, no group, no env_file) still inherited `TELEGRAM_STATE_DIR` from the conductor's shell env. With `enabledPlugins."telegram@claude-plugins-official" = true` in the profile `settings.json` (required per the v3 supported topology — flipping it off breaks the conductor, verified by the 2026-04-18 travel outage), the child's claude loaded the plugin, read the conductor's `.env` via the inherited TSD, and opened a duplicate `getUpdates` poller on the same bot token. Telegram Bot API rejects the second poller with 409 Conflict and messages drop silently. Fix lands in **two independent layers** so either one alone closes the leak:
  - **Layer 1 — shell unset.** `conductorOnlyEnvStripExpr` is replaced by `telegramStateDirStripExpr`, which emits `unset TELEGRAM_STATE_DIR` for **any** claude spawn where (1) the session title does not start with `conductor-` and (2) the `Channels` field contains no `plugin:telegram@` entry — regardless of group or env_file presence. The strip is appended to `buildEnvSourceCommand` outside the `if toolEnvFile != ""` block, so it fires even on bare `agent-deck launch` children with no config at all — the common S8 leak path.
  - **Layer 2 — exec-level `env -u`.** The final claude invocation in `buildClaudeCommandWithMessage` is wrapped in `env -u TELEGRAM_STATE_DIR ` for the same predicate. Covers all five session modes (continue, resume-with-id, resume-picker, fresh start, fresh-start-with-message). The `env` binary strips the variable from the claude child process regardless of the shell's environment state, so a corrupted env_file, a custom wrapper that rewrites the sources chain, or a future refactor that relocates Layer 1 cannot silently regress the leak.
  
  Conductor sessions (owner of the bot) and explicit per-session telegram channel owners (`Channels` containing `plugin:telegram@…`) are untouched on both layers. Non-claude tools (codex, gemini) are untouched.
  
  Regression coverage: `TestS8_ChildNoChannels_NoConfig_StripsTSD`, `TestS8_ChildNoChannels_UnrelatedGroup_StripsTSD`, `TestS8_TelegramChannelOwner_KeepsTSD`, `TestS8_NonClaudeSession_NoStrip`, `TestS8_NonTelegramChannelOwner_StripsTSD`, `TestS8_TelegramChannelOwner_ForkVariant_KeepsTSD`, `TestS8_ConductorSession_NoChannels_KeepsTSD` in `internal/session/s8_child_poller_leak_test.go` cover Layer 1; `TestS8_ExecLayer_FreshStart_UnsetTSDInvocation`, `TestS8_ExecLayer_ContinueMode_UnsetTSDInvocation`, `TestS8_ExecLayer_ResumePicker_UnsetTSDInvocation`, `TestS8_ExecLayer_Conductor_NoUnsetInvocation`, `TestS8_ExecLayer_TelegramChannelOwner_NoUnsetInvocation`, `TestS8_ExecLayer_FreshStartWithMessage_UnsetOnExecOnly` in `internal/session/s8_exec_layer_test.go` cover Layer 2. The two obsolete `TestIssue680_*` cases that asserted the narrow predicate (`NoConductorBlock_NoUnset`, `NoGroupEnvFile_NoUnset`) are reframed as `*_StripsUnderS8` with inverted assertions — the broadening intentionally subsumes them. All remaining `TestIssue680_*` and `TestPersistence_*` tests continue to pass unchanged.

## [1.7.39] - 2026-04-20

### Fixed
- **`agent-deck session restart` no longer destroys a just-created tmux scope** ([#30](https://github.com/asheshgoplani/agent-deck/issues/30)): a watchdog double-fire pattern — stop → manual `session start` → watchdog-queued `session restart` on the now-alive session — previously caused `Restart()` to tear down the fresh tmux/systemd scope regardless of current session state. Reproduced 2026-04-20 at 08:13:05 during the phase-5 resilience test against the v1.7.38 watchdog. Fix: a freshness guard in the CLI handler skips `inst.Restart()` (no-op) when the session is already healthy (`running`/`waiting`/`idle`/`starting`) AND was started within the last 60 seconds. A new persisted `Instance.LastStartedAt` JSON field carries the start stamp across CLI invocations so the guard works for the short-lived `agent-deck` process. A new `--force` flag bypasses the guard for users who genuinely want to recycle a healthy session. Scope is deliberately narrow: the check lives only in `handleSessionRestart` — `Instance.Restart()`, `Instance.RestartFresh()`, TUI restart paths, and the watchdog Python helper are unchanged. Tests: `TestShouldSkipRestart_FreshHealthy`, `TestShouldSkipRestart_StaleHealthy`, `TestShouldSkipRestart_ErrorStatus`, `TestShouldSkipRestart_StoppedStatus`, `TestShouldSkipRestart_Force`, `TestShouldSkipRestart_UnknownStartTime`, `TestShouldSkipRestart_ExactBoundary`, `TestStart_RecordsLastStartedAt` in `internal/session/restart_guard_test.go`.
## [1.7.38] - 2026-04-19

### Added
- **Declining feedback at any step now sets a persistent opt-out; agent-deck will never auto-prompt again until the user explicitly re-enables.** Builds on the v1.7.37 disclosure fix (#679): before v1.7.38, answering `N` to `Post this? [y/N]:` on the CLI, pressing `n`/Esc at the TUI confirmation step, or dismissing the dialog mid-flow would print "Not posted." and silently re-prompt on the next launch — with the same public-posting disclosure the user just declined. The opt-out also lives in a new `[feedback].disabled` field in `~/.agent-deck/config.toml` so the user can see and edit the decision (editing the file manually is honoured the same as answering `n`). Both stores are treated as authoritative: either one being "off" suppresses every passive feedback prompt (TUI auto-popup + CLI auto-trigger paths). Five opt-out triggers all land in both stores — (1) CLI `n` at rating, (2) CLI `N` at disclosure, (3) TUI stepRating `n`, (4) TUI stepConfirm `n`/Esc, (5) hand-editing `config.toml`. Re-enable path: run `agent-deck feedback` and answer `y` to the new `Feedback is currently disabled. Enable feedback and continue? [y/N]:` prompt, which clears both stores before resuming the normal rating flow. TUI `ctrl+e` still bypasses the opt-out (explicit user intent): it re-enables `state.json` in-memory before showing the dialog so the new `Show()` guard does not block the on-demand shortcut. Also fixes a latent global-pointer mutation bug surfaced while writing the tests: `session.LoadUserConfig` returned a pointer to the package-level `defaultUserConfig` when no config file existed, so mutations (e.g. `cfg.Feedback.Disabled = true`) leaked across calls; now returns an independent copy via `cloneDefaultUserConfig`. Tests: `TestV1738_CLI_DeclineAtDisclosure_SetsOptOut`, `TestV1738_CLI_ExplicitOnOptedOut_AsksReenable_DeclineExits`, `TestV1738_CLI_ExplicitOnOptedOut_AcceptReenable_ClearsBoth`, `TestV1738_OptOut_PersistsAcrossRestart` in `cmd/agent-deck/feedback_optout_v1738_test.go`; `TestV1738_FeedbackDialog_ConfirmN_SetsOptOut`, `TestV1738_FeedbackDialog_ConfirmEsc_SetsOptOut`, `TestV1738_FeedbackDialog_ConfirmY_DoesNotOptOut`, `TestV1738_FeedbackDialog_Show_NoOpWhenOptedOut`, `TestV1738_FeedbackDialog_Show_VisibleWhenEnabled` in `internal/ui/feedback_dialog_optout_v1738_test.go`; legacy `TestFeedbackDialog_OnDemandShortcut` case 2 updated to reflect the new `Show()`-guards-opt-out contract.

## [1.7.37] - 2026-04-19

### Fixed
- **TUI feedback dialog now requires explicit y/N confirmation and shows the exact destination URL, which GitHub account will carry the post, and the full body before sending** — closes the [#679](https://github.com/asheshgoplani/agent-deck/issues/679) privacy gap on the TUI code path, which v1.7.35 and v1.7.36 had fixed only on the CLI side. Under v1.7.36 the in-app feedback popup (ctrl+e or the auto-popup after upgrade) still jumped straight from the comment box to `sender.Send()` on Enter, posting the comment publicly to GitHub Discussion #600 under the user's `gh`-authenticated account with no disclosure of where it was going, no preview of the body, and no opportunity to decline. It also inherited `Sender.Send`'s three-tier fallback (gh → clipboard+browser → clipboard), so a failed `gh` auth would silently copy the comment to the system clipboard and open a browser window — the exact silent-effect class of bug the CLI fix had removed. This release adds a new `stepConfirm` between `stepComment` and `stepSent` that mirrors the CLI's disclosure block verbatim: `"This feedback will be posted PUBLICLY on GitHub."`, the exact URL (`https://github.com/asheshgoplani/agent-deck/discussions/600`), the `gh` CLI attribution, the authenticated `@<login>` resolved via `gh api user -q .login` (falling back to a generic `"your GitHub account"` line when gh is unauthenticated), and a four-space-indented preview of the exact body produced by `feedback.FormatComment` — the same variable the subsequent gh mutation posts, so preview-vs-post drift is impossible. Confirmation requires `y`/`Y`; any other key (`n`, `N`, `Esc`, Enter, stray input) routes to `stepDismissed` with no post. The dialog's internal `sendCmd` now calls `sender.GhCmd` directly with the `addDiscussionComment` GraphQL mutation and surfaces `feedbackSentMsg{err:...}` unchanged on failure — the three-tier clipboard/browser fallback can NEVER fire from the TUI consent path, matching the CLI guarantee. `stepSent` now renders one of three states off a new `sentResult/sentErr` pair populated by `FeedbackDialog.OnSent(msg)` (called from `home.go` on `feedbackSentMsg`): a neutral "Posting to Discussion #600 via gh..." line while in-flight, `"Posted to Discussion #600. Thanks!"` on success, or `"Error: could not post via gh. Not sent."` with a `gh auth status` hint on failure — removing the ambiguous "Sent!" message that appeared regardless of outcome. Dialog width bumped from 56 to 80 columns so the disclosure URL fits on a single line after the `"  Where:  "` prefix, border, and padding. `stepComment` Esc also now routes to `stepDismissed` with no post (previously it jumped to `stepSent` and fired `sender.Send("")`, silently posting an empty-comment feedback entry under the user's gh handle — same bug class). Tests: `TestFeedbackDialog_EnterAtComment_TransitionsToConfirm`, `TestFeedbackDialog_Confirm_N_DismissesWithoutSend`, `TestFeedbackDialog_Confirm_Esc_DismissesWithoutSend`, `TestFeedbackDialog_Confirm_Y_TransitionsToSent`, `TestFeedbackDialog_SendCmd_NoSilentFallback_OnGhError` (the critical regression guard — asserts browser/clipboard stay at zero when gh fails), `TestFeedbackDialog_ConfirmView_ContainsDisclosure`, `TestFeedbackDialog_ConfirmView_FallsBackWhenGhLoginEmpty`, `TestFeedbackDialog_OnSent_ErrorRendersInSentView`, `TestFeedbackDialog_OnSent_SuccessRendersPostedMessage` in `internal/ui/feedback_dialog_test.go`. Users opting in from the TUI now see the same disclosure they would see from `agent-deck feedback` — no code path reaches GitHub under a user's handle without an explicit `y`.

## [1.7.36] - 2026-04-19

### Fixed
- **`agent-deck feedback` prompts now print interactively to stdout instead of being buffered until the whole flow returns** (#679 follow-up, reported by @rgarlik after testing v1.7.35): the v1.7.35 fix for #679 added an explicit disclosure block and `Post this? [y/N]` confirm — but the disclosure was rendered into a `strings.Builder` that was only flushed to `os.Stdout` *after* `handleFeedbackWithSender` returned. Users typed `Rating`, `Comment`, and the confirm answer at a blank cursor, and the disclosure they were supposed to read before consenting was never visible while they were being asked to consent. The same buffering predated #679 (the `Sent! Thanks` path had it too) — #679 just made it impossible to ignore. Fix: `handleFeedbackWithSender` signature gains `in io.Reader` before the writer; `handleFeedback` now wires `os.Stdin`/`os.Stdout` directly, so every `fmt.Fprint(w, ...)` reaches the terminal immediately. Test gap closed by `TestFeedback_PromptPrintsBeforeStdinBlocks` in `cmd/agent-deck/feedback_cmd_test.go`: pairs `io.Pipe` for both stdin and stdout, spawns the handler in a goroutine, reads from the out pipe and asserts "Rating" arrives before sending anything to the in pipe, and times out at 2s if the function buffered. The legacy #679 tests continue to use `strings.Builder` for convenience — that type silently buffers, which is exactly the class of test gap that hid this regression; a follow-up issue tracks adding similar pipe-based smoke tests to every interactive subcommand.

## [1.7.35] - 2026-04-19

This is a **consolidated batch release**. It ships three new fixes (#678, #680, #679) together with the two previously-unreleased `chore(release)` rebuilds that landed on `main` but were never tagged: the PR #655 custom-tool `compatible_with` work (previously slated for v1.7.33) and the PR #580 transition-notify toggle (previously slated for v1.7.34). There are no standalone v1.7.33 or v1.7.34 releases — everything is collapsed into v1.7.35 to avoid tag gaps and user confusion.

### Fixed
- **Shell / placeholder sessions no longer accumulate duplicate tmux sessions on concurrent restart** ([#678](https://github.com/asheshgoplani/agent-deck/issues/678), reported by @bautrey): the duplicate-guard added in the #596 fix keyed on `CLAUDE_SESSION_ID` (and later `GEMINI_/OPENCODE_/CODEX_SESSION_ID`) and was a silent no-op for any session that had no tool-level session id — shell sessions, placeholder sessions, and sessions where the tool id had not been captured yet. @bautrey observed 10 duplicate tmux sessions accumulate over a 2-week run on a Linux+systemd host with 30 shell-tool projects, with orphan-vs-real creation gaps of 1–7 seconds that are inconsistent with human double-press and point to concurrent `Restart()` callers (TUI keymap, HTTP mutator, undo, dialog apply, auto-restart). Fix: `sweepDuplicateToolSessions` now runs a second, unconditional sweep keyed on `AGENTDECK_INSTANCE_ID` (set on every agent-deck tmux session via `SetEnvironment` at start), so the guard is tool-agnostic. The fallback recreate branch in `Restart()` is also re-routed through the shared sweep so it benefits from both guards. Tests: `TestIssue678_SweepDuplicateToolSessions_ShellUsesInstanceID`, `TestIssue678_SweepDuplicateToolSessions_ClaudeAlsoInstanceID`, `TestIssue678_SweepDuplicateToolSessions_ClaudePlaceholderUsesInstanceID`, `TestIssue678_SweepDuplicateToolSessions_ShellSkipsWhenNoTmux` in `internal/session/issue678_shell_dedup_test.go`; #666 tests relaxed to `findSweepCall()` lookup so both sweeps are tolerated side-by-side.
- **`TELEGRAM_STATE_DIR` no longer leaks from a conductor group env_file into child sessions** ([#680](https://github.com/asheshgoplani/agent-deck/issues/680)): the documented conductor pattern mirrors `[conductors.<name>.claude].env_file` and `[groups.<name>.claude].env_file` at the same envrc so that `CLAUDE_CONFIG_DIR` is consistent across conductor and children. That also smuggled `TELEGRAM_STATE_DIR` into every child joining the group, and the telegram plugin auto-started a second `bun telegram` poller per child — all racing the same bot token via `getUpdates` (single-consumer API). Observed: 10 concurrent pollers on one bot token, ~10% delivery rate to the intended conductor, no error surfaced. Fix: in `buildEnvSourceCommand`, after sourcing the group env_file, `conductorOnlyEnvStripExpr` emits `unset TELEGRAM_STATE_DIR` when the session is (a) not a conductor itself AND (b) in a group paired with a `[conductors.<group>]` block. Conductors keep the variable; unrelated groups are unchanged; no schema change. Tests: `TestIssue680_ChildSession_StripsTelegramStateDir`, `TestIssue680_ConductorSession_KeepsTelegramStateDir`, `TestIssue680_ChildSession_NoConductorBlock_NoUnset`, `TestIssue680_ChildSession_NoGroupEnvFile_NoUnset` in `internal/session/issue680_env_leak_test.go`. Doc updated in `conductor/conductor-claude.md`.
- **`agent-deck feedback` now requires explicit consent before posting publicly** ([#679](https://github.com/asheshgoplani/agent-deck/issues/679), reported by @rgarlik): the feedback CLI posted comments to the public [Feedback Hub discussion](https://github.com/asheshgoplani/agent-deck/discussions/600) using the user's local `gh` CLI authentication — under their own GitHub account, visible to anyone browsing the discussion — with no disclosure before submission. @rgarlik described this as "tacky and a bit creepy" and noted they would not have left feedback had they known. Fix: the CLI now (1) saves the rating to local state BEFORE the disclosure, so declining does not re-prompt on the next run; (2) prints an explicit disclosure block — public URL, "posted via the `gh` CLI", `@<login>` as fetched by `gh api user -q .login` (with `your GitHub account` fallback), and the exact body that will be posted (the `FormatComment` output, not a prettier lookalike that could drift); (3) prompts `Post this? [y/N]:` with default-N — only `y`/`yes` case-insensitive after trim confirms; (4) on confirm, bypasses `sender.Send()` and calls `gh api graphql` directly, so the clipboard-and-browser fallback can NEVER fire from the CLI path; (5) on gh failure, prints `Error: could not post via gh. Feedback was NOT sent.` plus a `gh auth status` recovery hint and exits non-zero with no side effects. Tests: `TestIssue679_ConfirmN_DoesNotPost`, `TestIssue679_ConfirmY_GhSuccess_Posts`, `TestIssue679_ConfirmY_GhFailure_NoFallback`, `TestIssue679_EmptyConfirm_DefaultNo`, `TestIssue679_Confirm_UppercaseY`, `TestIssue679_Confirm_WhitespaceY`, `TestIssue679_Disclosure_PreviewMatchesFormatComment`, `TestIssue679_Disclosure_ShowsLogin`, `TestIssue679_Disclosure_LoginFallback`, `TestIssue679_OptOut_Unchanged` in `cmd/agent-deck/feedback_cmd_test.go`. README Feedback section rewritten; `agent-deck feedback --help` documents the flow. Scope locked to the CLI: the TUI feedback dialog (`internal/ui/feedback_dialog.go`) is unchanged. A private/anonymous feedback channel is being designed for a future release — track in #679.

### Added (carried from previously-untagged chore-release work)
- **Transition notifications can be suppressed globally or per-session** (community PR [#580](https://github.com/asheshgoplani/agent-deck/pull/580) by @johnuopini, rebased onto current main + dispatch-level regression test added by maintainers, previously slated for v1.7.34): the transition daemon (`agent-deck notify-daemon`) unconditionally sent a tmux message to the parent session whenever a child transitioned `running → waiting|error|idle`, which is the right default for conductor patterns but wrong for users who want a child to run silently (batch workloads, one-shot scripts, sessions where the parent is interactive and shouldn't be interrupted). Three layered controls: (1) a global kill switch `[notifications].transition_events = false` in `~/.agent-deck/config.toml` (default `true` via `NotificationsConfig.GetTransitionEventsEnabled()`, nil-safe); (2) a per-instance `NoTransitionNotify` field set at creation via `--no-transition-notify` on both `agent-deck add` and `agent-deck launch`; (3) a runtime toggle `agent-deck session set-transition-notify <id> <on|off>`. Three guard sites, defense in depth: `TransitionDaemon.syncProfile` and `TransitionDaemon.emitHookTransitionCandidates` check both flags before building an event; `TransitionNotifier.dispatch` re-checks `child.NoTransitionNotify` before calling `SendSessionMessageReliable` so deferred/retried events that survive a daemon restart also honour the flag. SQLite schema **v6** adds `instances.no_transition_notify INTEGER NOT NULL DEFAULT 0` with an idempotent `ALTER TABLE` path. JSON round-trip uses `omitempty`. Suppression affects **dispatch only** — parent linking is untouched, so `session show` still reports the parent. Tests: `TestUserConfig_TransitionEventsDefault`, `TestUserConfig_TransitionEventsExplicitFalse`, `TestSyncProfileSkipsWhenInstanceNoTransitionNotify`, `TestDispatchDropsEventWhenChildNoTransitionNotify`, `TestInstanceNoTransitionNotifyJSONRoundTrip` in `internal/session/transition_notifier_test.go`. Co-credit: @johnuopini (PR #580) for the three-layer design, the schema v6 migration, and the CLI plumbing; maintainers rebased across the v1.7.25–v1.7.33 main advance and added the dispatch-level regression test.
- **Custom tools can declare `compatible_with = "claude"` or `"codex"` to opt into built-in compatibility behavior** (community PR [#655](https://github.com/asheshgoplani/agent-deck/pull/655) by @johnrichardrinehart, rebased onto current main by maintainers, previously slated for v1.7.33): a custom tool's compatibility with built-ins (Claude resume semantics, Codex session-ID detection and resume, restart flow) was inferred by parsing the tool's `command` field for a literal `claude`/`codex` basename. Users wrapping those CLIs in a shell script (`codex-wrapper`, `claude-env`) lost every downstream capability gate. The new `compatible_with` field in `[tools.<name>]` is an explicit opt-in that promotes the wrapped tool into the corresponding built-in's behavior set while **preserving the custom tool identity** (so `Instance.Tool` stays `my-codex`, not `codex`, and `UpdateStatus`'s tmux content-sniff detection does not clobber the configured name once a built-in CLI is detected inside the wrapper). Refactor unifies `isClaudeCommand` / `isCodexCommand` behind a shared `isCommand(command, wantBase)` helper; `buildCodexCommand` now resumes through the custom wrapper command (`codex-wrapper resume <id>`) instead of the hard-coded literal `codex`. `CreateExampleConfig` gains a documented `# Example: Custom Codex wrapper` block. Tests: `TestIsCodexCompatible_CustomToolCommands`, `TestIsClaudeCompatible_CustomToolCommands` in `internal/session/userconfig_test.go`; `TestBuildCodexCommand_CustomWrapperPreservesToolIdentity` and `TestCanRestart_CustomCodexWrapperWithKnownID` in `internal/session/instance_test.go`; `TestCreateExampleConfigDocumentsCompatibleWith` in `internal/session/userconfig_test.go`. Co-credit: @johnrichardrinehart (PR #655) for design and implementation; maintainers rebased across the v1.7.25–v1.7.32 switch-statement expansions.

## [1.7.34] - 2026-04-19

### Added
- **Transition notifications can be suppressed globally or per-session** (community PR [#580](https://github.com/asheshgoplani/agent-deck/pull/580) by @johnuopini, rebased onto current main + dispatch-level regression test added by maintainers): the transition daemon (`agent-deck notify-daemon`) unconditionally sent a tmux message to the parent session whenever a child transitioned `running → waiting|error|idle`, which is the right default for conductor patterns but wrong for users who want a child to run silently (batch workloads, one-shot scripts, sessions where the parent is interactive and shouldn't be interrupted). This release adds three layered controls: (1) a global kill switch `[notifications].transition_events = false` in `~/.agent-deck/config.toml` (default `true` via `NotificationsConfig.GetTransitionEventsEnabled()`, nil-safe); (2) a per-instance `NoTransitionNotify` field set at creation via `--no-transition-notify` on both `agent-deck add` and `agent-deck launch`; (3) a runtime toggle `agent-deck session set-transition-notify <id> <on|off>`. Three guard sites, defense in depth: `TransitionDaemon.syncProfile` and `TransitionDaemon.emitHookTransitionCandidates` (the two daemon entry points) check both flags before building an event; `TransitionNotifier.dispatch` re-checks `child.NoTransitionNotify` before calling `SendSessionMessageReliable`, so deferred/retried events that survive a daemon restart also honour the flag. SQLite schema **v6** adds `instances.no_transition_notify INTEGER NOT NULL DEFAULT 0` with a `CREATE IF NOT EXISTS`-safe `ALTER TABLE` path (idempotent via duplicate-column check). JSON round-trip uses `omitempty` so existing session records don't grow. Parent linking itself is untouched — suppression affects **dispatch only**, so `session show` still reports the parent and the link survives suppression toggles. Tests: `TestUserConfig_TransitionEventsDefault`, `TestUserConfig_TransitionEventsExplicitFalse` (nil-safe getter contract), `TestSyncProfileSkipsWhenInstanceNoTransitionNotify` (resolver reachability check), `TestDispatchDropsEventWhenChildNoTransitionNotify` (the dispatch-level regression test added during PR review — exercises the full `NotifyTransition → dispatch → guard` path end-to-end with a real profile-scoped Storage, asserts `transitionDeliveryDropped` when the flag is true so a future refactor that relocates the guard into the daemon layer only cannot silently regress), `TestInstanceNoTransitionNotifyJSONRoundTrip` (omitempty contract) in `internal/session/transition_notifier_test.go`. Co-credit: @johnuopini (PR #580) for the three-layer design, the schema v6 migration, and the CLI plumbing; maintainers rebased across the v1.7.25–v1.7.33 main advance and added the dispatch-level regression test.

## [1.7.33] - 2026-04-19

### Added
- **Custom tools can declare `compatible_with = "claude"` or `"codex"` to opt into built-in compatibility behavior** (community PR [#655](https://github.com/asheshgoplani/agent-deck/pull/655) by @johnrichardrinehart, rebased onto current main by maintainers): previously, a custom tool's compatibility with built-ins (Claude resume semantics, Codex session-ID detection and resume, restart flow) was inferred by parsing the tool's `command` field for a literal `claude`/`codex` basename. Users wrapping those CLIs in a shell script (`codex-wrapper`, `claude-env`) lost every downstream capability gate — `IsClaudeCompatible` / `IsCodexCompatible` returned false, `buildCodexCommand` refused to prepend `CODEX_HOME`, and `Restart()` wouldn't reuse the captured `CodexSessionID`. The new `compatible_with` field in `[tools.<name>]` is an explicit opt-in that promotes the wrapped tool into the corresponding built-in's behavior set while **preserving the custom tool identity** (so `Instance.Tool` stays `my-codex`, not `codex`, and `UpdateStatus`'s tmux content-sniff detection does not clobber the configured name once a built-in CLI is detected inside the wrapper). Refactor unifies `isClaudeCommand` / `isCodexCommand` behind a shared `isCommand(command, wantBase)` helper, and `buildCodexCommand` now resumes through the custom wrapper command (`codex-wrapper resume <id>`) instead of the hard-coded literal `codex`. `CreateExampleConfig` gains a documented `# Example: Custom Codex wrapper` block (field docs + example TOML with `compatible_with = "codex"`). Tests: `TestIsCodexCompatible_CustomToolCommands` (4 cases: built-in, `compatible_with=codex`, env-prefixed exact `codex`, plain wrapper without opt-in) and `TestIsClaudeCompatible_CustomToolCommands` (adds `compatible_with=claude` case) in `internal/session/userconfig_test.go`; `TestBuildCodexCommand_CustomWrapperPreservesToolIdentity` (verifies `AGENTDECK_TOOL=my-codex` tmux env and resume-through-wrapper) and `TestCanRestart_CustomCodexWrapperWithKnownID` in `internal/session/instance_test.go`; `TestCreateExampleConfigDocumentsCompatibleWith` in `internal/session/userconfig_test.go`. Co-credit: @johnrichardrinehart (PR #655) for design and implementation; maintainers rebased across the v1.7.25–v1.7.32 switch-statement expansions (added `copilot` to `isBuiltinToolName`, preserved the rebased commit authorship).

## [1.7.32] - 2026-04-19

### Added
- **Project skills now work for Gemini, Codex, and Pi sessions — not just Claude** (community PR [#675](https://github.com/asheshgoplani/agent-deck/pull/675) by @masta-g3, cherry-picked onto current main after the parent branch landed in v1.7.31): `agent-deck skill attach` and the TUI Skills Manager (`s`) previously hard-gated on `IsClaudeCompatible`, materializing every project skill into `<project>/.claude/skills/`. This release generalizes attachment to a runtime-specific destination: Claude-compatible sessions keep writing to `.claude/skills/`, while Gemini, Codex, and Pi sessions now materialize into `<project>/.agents/skills/`. The `.agents/skills/` path is the cross-tool convention Anthropic published Dec 2025 and that Codex CLI, Gemini CLI, and GitHub Copilot CLI all auto-discover, so skills attached via agent-deck are picked up by those runtimes with no further configuration. The global source registry (`~/.agent-deck/skills/sources.toml`) and the per-project manifest format (`<project>/.agent-deck/skills.toml`) are unchanged: the manifest is still authoritative, and the materialized dirs are derived from it. Three explicit migration cases are handled in `attachSkillCandidate` and `ApplyProjectSkills`: (1) **fresh attach** materializes into the active runtime's root; (2) **re-materialize stale managed target**, where the manifest still owns the skill but the on-disk target is missing, re-materializing in place; (3) **migrate between managed roots**, where the manifest entry points under the other managed root (e.g. the session was restarted with a different `-c` flag), materializing into the active root first, then removing the old target and updating `TargetPath`. When the original `SourcePath` is unavailable but the old managed target is still readable, the new root is rebuilt from the existing managed target (copy-only; no symlink indirection since the source is gone). If neither source nor old target is readable, migration fails loudly without mutating the manifest first. `skill attached` inspects both known managed roots so stale/unmanaged entries remain visible across runtime switches. The TUI Skills Manager gains a `needsReconcile` flag: if any attached skill's `TargetPath` doesn't match the active runtime's expected dir, pressing Enter runs Apply even when the user made no manual changes, triggering the migration automatically when a Claude session is restarted as Gemini/Codex/Pi. Auto-restart after attach/detach fires for Claude, Gemini, and Codex; Pi is opted out of auto-restart since Pi does not yet hot-reload skills (users must manually reload). Defense-in-depth around detach: `removeAttachmentTarget` requires the target to be under a known managed skill dir (`.claude/skills` or `.agents/skills`) AND the resolved absolute path must stay inside the base, blocking `..`-traversal even if the manifest were hand-edited. Tests: `TestProjectSkillsDirMapping` (5 cases: claude/gemini/codex/pi/shell), `TestSkillRuntime_AttachUsesAgentSkillsDirForGemini`, `TestSkillRuntime_ApplyMigratesBetweenManagedRoots`, `TestSkillRuntime_AttachMigratesFromExistingTargetWhenSourceUnavailable`, `TestSkillRuntime_ApplyMigratesFromExistingTargetWhenSourceUnavailable`, `TestSkillRuntime_DetachRemovesAgentSkillsTarget` in `internal/session/skills_runtime_test.go`; `TestSkillDialog_Show_SupportedNonClaudeSession`, `TestSkillDialog_ApplyUsesAgentSkillsDirForGemini`, `TestSkillDialog_ShowMarksReconcileNeededForRuntimeSwitch` in `internal/ui/skill_dialog_test.go`; `TestApplyProjectSkills_RejectsLegacyFileSkill` in `internal/session/skills_catalog_test.go`. Co-credit: @masta-g3 (PR #675) for the design and implementation; cherry-picked onto current main by maintainers.

## [1.7.31] - 2026-04-19

### Fixed
- **Pi (Inflection AI's `pi` CLI) is now detected as a first-class tool in CLI and TUI session creation paths** (community PR [#674](https://github.com/asheshgoplani/agent-deck/pull/674) by @masta-g3, rebased onto current main as the original branch was stale): `agent-deck add -c pi .` and TUI session creation both produced `Tool="shell"` with `Command="pi"`, even though the rest of the framework (tmux content detection in `internal/tmux/tmux.go`, userconfig builtin registration, pattern detection, GetToolIcon) was already wired for Pi. Two missed call sites: `cmd/agent-deck/main.go::detectTool` (the free-form `-c` parser) and `internal/ui/home.go` (the TUI session creation switch). `detectTool` now recognises `pi` via a new `hasCommandToken` helper that does whitespace-token matching rather than `strings.Contains`, so short ambiguous names like "pi" do not get hijacked by substrings of unrelated words ("epic", "tapioca", "spider", "happiness"). The TUI's inline tool-mapping switch is extracted into a reusable `createSessionTool(command) (tool, command)` and given a `pi` case. Tests: `TestDetectTool_Pi` (5 cases including the false-match guards) in `cmd/agent-deck/copilot_detect_test.go`; `TestCreateSessionTool_Pi` in `internal/ui/home_test.go`. Co-credit: @masta-g3 (PR #674) for the original pattern; rebased + extended with the substring-false-match cases by maintainers.

## [1.7.30] - 2026-04-19

### Fixed
- **Per-session color tint now actually renders in the TUI** (issue [#391](https://github.com/asheshgoplani/agent-deck/issues/391)): PR #650 (v1.7.27) added the `Instance.Color` field, TOML validation, CLI plumbing (`agent-deck session set <id> color '#FF0000'`), SQLite persistence, and `list --json` exposure — but the TUI dashboard never consumed the field, so users setting a color saw it round-trip through storage yet every row kept the default palette. `renderSessionItem` now overrides the title foreground with `lipgloss.Color(Instance.Color)` when the field is non-empty, preserving the bold/underline weight cues that distinguish Running/Waiting/Error states for colorblind users. Empty `Color` is the default and leaves rendering byte-identical to v1.7.29 (fully opt-in). Accepts both accepted formats from `isValidSessionColor`: `#RRGGBB` truecolor hex and `0..255` ANSI 256-palette index. Tests: `TestIssue391_SessionRow_{HexColorRenderedAsForeground,ANSIIndexColorRendered,EmptyColorLeavesRowUntinted}` in `internal/ui/issue391_tui_test.go` (Seam A, per `internal/ui/TUI_TESTS.md`).

## [1.7.29] - 2026-04-19

### Added
- **`agent-deck group change <source> [<dest>]` — reparent an entire group subtree** (issue [#447](https://github.com/asheshgoplani/agent-deck/issues/447)): groups can now be moved as a unit, taking all their subgroups and sessions along. `group change personal/project1 work` places `project1` (and everything beneath it) under `work`, rewriting every descendant path in one atomic persist. Passing an empty destination (`group change work/project1 ""` or simply omitting it) promotes the group back to root level. The new `GroupTree.MoveGroupTo(source, destParent)` engine refuses circular moves (dest == source or a descendant of source), collisions at the target path, and moving the protected default group. Tests: `TestMoveGroupTo_{ToRoot,ToOtherParent,WithSubgroups,DestMissing,Circular,NoOpSameParent,Collision,SourceMissing,DefaultGroupForbidden}` in `internal/session/groups_reorganize_test.go`; `TestGroupChange_{RootToSubgroup,MoveToRoot,RejectsCircular}` end-to-end CLI in `cmd/agent-deck/group_change_test.go`. TUI group-move dialog is intentionally deferred to a follow-up — the CLI is the minimum shippable surface for the feature.
- **`agent-deck session search <query>` — full-content search across Claude sessions** (issue [#483](https://github.com/asheshgoplani/agent-deck/issues/483)): the global-search index that powers the TUI's (currently-disabled) `G` overlay is now exposed as a first-class CLI so users can grep their conversation history from scripts and one-liners. Returns matching `SessionID`, `cwd`, and a 60-char snippet around the first match; `--json` emits a machine-readable shape with `{query, results, count}`. Flags: `--limit N` (default 20), `--days N` (default 30 — searches files modified in the last N days; `0` = all), `--tier {instant|balanced|auto}` (default auto — switches based on corpus size). Honours `CLAUDE_CONFIG_DIR` so per-profile `cdp` / `cdw` setups search the right tree. Test isolation fix (strip `CLAUDE_CONFIG_DIR=` from subprocess env in `runAgentDeck`) prevents CLI test suites from leaking into the developer's real `~/.claude`. Tests: `TestSessionSearch_{FindsMessageContent,EmptyQuery,NoMatches}` in `cmd/agent-deck/session_search_test.go`.

## [1.7.28] - 2026-04-19

### Added
- **Auto-sync session title from Claude Code's `--name` / `/rename`** (issue [#572](https://github.com/asheshgoplani/agent-deck/issues/572)): when a user starts `claude --name my-feature-branch` inside an agent-deck session, or runs `/rename …` mid-session, the agent-deck title now syncs automatically on the next hook event (SessionStart, UserPromptSubmit, Stop — whichever fires first, typically within seconds). Implementation piggybacks on the existing `hook-handler` event-driven flow: after writing status, `applyClaudeTitleSync(instanceID, sessionID)` scans `~/.claude/sessions/*.json` for the matching `sessionId`, reads the `name` field, and updates the stored title if non-empty and different. Sessions started without `--name` keep their auto-generated adjective-noun title (no change from current behavior). No extra process spawn, no polling — every existing hook event already pays the filesystem cost for status writes. Tests: `TestFindClaudeSessionName_{MatchBySessionID,NoMatch,EmptyNameField,MissingSessionsDir}`, `TestApplyClaudeTitleSync_{UpdatesInstance,NoopWhenNameMissing,NoopWhenNameEqualsTitle}` in `cmd/agent-deck/hook_name_sync_test.go` (7 cases).
- **`agent-deck session move <id> <new-path> [--group …] [--no-restart] [--copy]`** (issue [#414](https://github.com/asheshgoplani/agent-deck/issues/414)): new CLI verb that wraps what used to be a 4-step manual ritual (`session set path` + `group move` + `cp ~/.claude/projects/<old-slug>/` + `session restart`) into one atomic command. Migrates the Claude Code conversation history at `~/.claude/projects/<slug>/` to the new slugified path so `claude --resume` in the new location picks up prior turns. `--copy` preserves the old dir instead of renaming (useful when other sessions share history). `--group` moves to a target group in the same operation. `--no-restart` skips the default post-move restart. Shares `SlugifyClaudeProjectPath` with the costs sync path so both call sites encode `/` and `.` identically (was previously duplicated in `internal/costs/sync.go`). Tests: `TestSessionMove_{UpdatesPath,MigratesClaudeProjectDir,CopyFlagPreservesOldDir,GroupFlag,MissingArguments}` in `cmd/agent-deck/session_move_test.go` (5 cases).

### Fixed
- **`TestWatcherEventDedup` -race flake** (pre-existing): `SaveWatcherEvent` now retries up to 5 times on SQLITE_BUSY with linear backoff (10ms, 20ms, …). The op is `INSERT OR IGNORE`-idempotent so retries are safe. Was failing reliably on release CI under concurrent inserts from two goroutines sharing the same dedup key; retrying resolves the race without weakening the dedup invariant (still exactly 1 row after N racers).

## [1.7.27] - 2026-04-19

### Fixed
- **`sessionHasConversationData` false-negatives caused `--session-id` instead of `--resume` despite rich jsonl on disk** (issue [#662](https://github.com/asheshgoplani/agent-deck/issues/662)): when a conductor's Claude session was restarted while the SessionEnd hook was still flushing the jsonl (a ~100–150ms window), `buildClaudeResumeCommand` would observe the file as not-yet-written, fall through to `--session-id`, and hand the user a blank conversation even though the historic jsonl was on disk. Two layers of fix: (1) a bounded retry-once at the call site (`resumeCheckRetryDelay = 200ms`) that re-checks after the flush window closes, firing only when the first check is negative AND `ClaudeSessionID` is non-empty so the happy path is untouched; (2) a new `session_data_decision` structured log line carrying `config_dir`, `resolved_project_path`, `encoded_path`, `primary_path_tested`, `primary_path_stat_err`, `fallback_lookup_tried`, `fallback_path_found`, and `final_result` so production false-negatives can be diagnosed from logs alone without attaching a debugger. Tests: `TestIssue662_HiddenDirInPath_EncodesToDoubleDash`, `TestIssue662_FindsFileViaFallback_WhenPrimaryPathMisses`, `TestIssue662_DiagnosticLog_CapturesAllDecisionFields`, `TestIssue662_BuildClaudeResumeCommand_RetriesOnceOnSessionEndRace` in `internal/session/issue662_session_data_diag_test.go`.

### Deferred
- **Tmux control-client supervision** (issue [#659](https://github.com/asheshgoplani/agent-deck/issues/659)): deferred to its own design cycle. #659's own body notes that "Pipe-death is already recovered" by the v1.7.8 reviver and frames the control-client wrapping as a structural improvement rather than a bug fix, with four open design questions (per-instance vs shared service, TUI coordination, per-user vs global, CLI-without-TUI behaviour). Tracked under issue [#668](https://github.com/asheshgoplani/agent-deck/issues/668) as an RFC to pick the shape before any code lands.

## [1.7.26] - 2026-04-18

### Added
- **GitHub Copilot CLI support** (issue [#556](https://github.com/asheshgoplani/agent-deck/issues/556)): Agent Deck now recognises the standalone `copilot` binary from `@github/copilot` (GA 2026-02-25) as a first-class tool identity alongside `claude`, `gemini`, `codex`, and `opencode`. `agent-deck add -c copilot .` lands on `Tool="copilot"` instead of the generic `shell` fallback, so sessions get the right status detection, the right icon (🐙), and the right per-tool config path. A new `[copilot]` TOML block (`env_file` for now) gives users a home for future knobs without schema churn. The `CopilotOptions` envelope mirrors the existing Claude/OpenCode shape (`SessionMode` + `ResumeSessionID`) and emits `--resume` (picker) or `--resume <id>` (direct). `IsClaudeCompatible("copilot")` is deliberately **false** — Copilot is not a Claude wrapper, so Claude-only surfaces (`--channels`, `--extra-arg`, skill injection, MCP hook paths) stay off. This ships the foundation; deeper hook-based session-id capture (analogous to `internal/session/gemini.go` analytics) will land as a follow-up once Copilot CLI's on-disk session format stabilises. Tests: `TestCopilotOptions_{ToolName,ToArgs,MarshalUnmarshalRoundtrip}`, `TestNewCopilotOptions_{Defaults,WithConfig}`, `TestUnmarshalCopilotOptions_WrongTool`, `TestIsClaudeCompatible_CopilotNotCompatible`, `TestGetToolIcon_Copilot`, `TestGetCustomToolNames_CopilotIsBuiltin`, `TestNewInstanceWithTool_Copilot` in `internal/session/copilot_test.go`; `TestDetectToolFromCommand_Copilot`, `TestDefaultRawPatterns_Copilot` in `internal/tmux/copilot_test.go`; `TestDetectTool_Copilot` in `cmd/agent-deck/copilot_detect_test.go`.

## [1.7.25] - 2026-04-18

### Added
- **Per-session color tint (plumbing)** (issue [#391](https://github.com/asheshgoplani/agent-deck/issues/391)): sessions now carry an optional `color` field accepting `"#RRGGBB"` truecolor hex or an ANSI-256 palette index (`"0"`..`"255"`). Set via `agent-deck session set <id> color "#ff00aa"`, clear with `agent-deck session set <id> color ""`. The field persists through the SQLite `tool_data` blob and is exposed via `agent-deck list --json`. Validation runs at the CLI boundary so typos (`"red"`, malformed hex, out-of-range ints) are rejected with a diagnostic rather than silently stored. This PR ships the plumbing only — TUI row rendering that consumes the field will land as a follow-up so the change is risk-free for users who don't opt in (default: empty string = no tint, rendering unchanged). Tests: `TestIsValidSessionColor` (17 cases) + `TestSessionSetColor_PersistsValidAndRejectsInvalid` (end-to-end CLI round-trip).
- **Watcher feature documentation** (issue [#628](https://github.com/asheshgoplani/agent-deck/issues/628)): `agent-deck watcher --help` now documents each adapter type (webhook, github, ntfy, slack) with a concrete usage example, required flags, and a pointer to the conversational `watcher-creator` skill. README gains a dedicated **Watchers** section describing event routing, per-type flags, routing rules in `~/.agent-deck/watcher/<name>/clients.json`, and safety guarantees (HMAC-SHA256 verification on GitHub, SQLite event dedup). No behavior change — docs only. Regression test: `TestWatcherHelp_MentionsAdapterExamples`.
- **`[tmux].detach_key` config alias for the PTY-attach detach key** (issue [#434](https://github.com/asheshgoplani/agent-deck/issues/434)): the detach key was already configurable via `[hotkeys].detach = "ctrl+d"`, but reporters were looking under `[tmux]` since they think of detach as a tmux-attach concern. This release adds `[tmux].detach_key` as an explicit alias with clear precedence — `[hotkeys].detach` always wins when both are set, so the alias never changes behavior for users who already configured the hotkey. Default (no config) remains `Ctrl+Q`. Also documents `[hotkeys].detach` in the embedded config template so the feature is discoverable at setup time. Tests: `TestDetachKey_ConfigurableViaToml` (6 sub-cases) in `internal/session/userconfig_test.go`.

### Fixed
- **Sessions silently disappearing from their assigned group after TUI creation** (issue [#666](https://github.com/asheshgoplani/agent-deck/issues/666)): the `createSessionFromGlobalSearch` path at `internal/ui/home.go:4762` called `h.getCurrentGroupPath()` directly and passed its return value into `session.NewInstanceWithGroupAndTool`. When the cursor sat on a flatItem that is neither a group nor a session (`ItemTypeWindow`, `ItemTypeRemoteGroup`, `ItemTypeRemoteSession`, or a creating-placeholder) the return was `""`, and the constructor unconditionally overrode the `extractGroupPath` default with it — producing `inst.GroupPath=""`. The storage layer persisted `''` and the next reload silently re-derived via `extractGroupPath(ProjectPath)`, surfacing the session under a path-derived group ("tmp", "home", etc.). Exact user-reported symptom: *"session created in group X ends up in a different group, sometimes with a path-derived name."* Fix: new helper `Home.resolveNewSessionGroup()` wraps `getCurrentGroupPath` with a rescue chain (scoped group → `DefaultGroupPath`) so the empty string never reaches the constructor. Belt-and-braces guards in `storage.go` normalize any remaining empties at save + load as defense-in-depth — the load-time fallback now routes empties to `DefaultGroupPath` and emits a `warn` log (was: silent re-derive). Verified end-to-end with a three-config revert-dance: baseline v1.7.24 reproduces the exact symptom (`"GroupPath after reload = tmp, want agent-deck"`), partial-fix reproduces the belt-and-braces-only case (`"GroupPath collapsed to my-sessions"`), both-fixes-on passes. Tests: `TestIssue666_ResolveNewSessionGroup_*`, `TestIssue666_GlobalSearchImport_EndToEnd_PreservesGroupAcrossReload` in `internal/ui/issue666_tui_test.go`; `TestIssue666_LoadRowWithEmptyGroupPath_FallsBackToDefaultNotPathDerived`, `TestIssue666_LoadRowWithExplicitGroupPath_IsPreserved`, `TestIssue666_SaveWithGroups_NormalizesEmptyGroupPath` in `internal/session/issue666_test.go`.
- **`conductor setup` now auto-remediates `enabledPlugins.telegram` = true** (issue [#666](https://github.com/asheshgoplani/agent-deck/issues/666), mechanism 1): v1.7.22 only warned on stderr, users missed the warning in long setup logs, and generic child claude sessions kept flipping to `error` state when the auto-loaded telegram plugin raced the conductor's poller (409 Conflict → claude exits). Setup now flips the flag to `false` in `<profile>/settings.json`, preserves all other keys, and prints a loud `✓ Auto-disabled …` stdout line. Idempotent; missing file / missing key / already-false are all no-ops. Tests: `TestDisableTelegramGlobally_*` in `cmd/agent-deck/conductor_cmd_telegram_autofix_test.go`.
- **Respawn-pane restart path now sweeps duplicate cross-tmux tool sessions** (issue [#666](https://github.com/asheshgoplani/agent-deck/issues/666), mechanism 3): the fallback restart branch at `instance.go:4411` already killed other agentdeck tmux sessions sharing the same `CLAUDE_SESSION_ID` (issue #596 guard). The primary respawn-pane branches did not. Under rare fork-then-edit collisions two agentdeck sessions could run `claude --resume` on the same conversation, stacking two telegram pollers. The new `Instance.sweepDuplicateToolSessions()` helper runs on every successful respawn for Claude, Gemini, OpenCode, and Codex. Tests: `TestIssue666_SweepDuplicateToolSessions_{Claude,Gemini,OpenCode,Codex,SkipsWhenNoSessionID,SkipsWhenNoTmux}` in `internal/session/issue666_restart_sweep_test.go`.
## [1.7.13] - 2026-04-17

### Fixed
- **Cross-session `x` send-output transferred unpredictable content** (issue [#598](https://github.com/asheshgoplani/agent-deck/issues/598)): when the user pressed `x` to transfer output from session A to session B, the transferred text was often from a *prior* conversation rather than the most-recent assistant response. Root cause: `getSessionContent` read the last assistant message via `Instance.ClaudeSessionID`, but that stored ID goes stale every time Claude is resumed — it continues pointing at the prior JSONL while the live `CLAUDE_SESSION_ID` in tmux env holds the current UUID. The CLI `session output` path already used `GetLastResponseBestEffort` with stale-ID recovery; the TUI path didn't. Fix adds `Instance.RefreshLiveSessionIDs()` (Claude + Gemini) and routes `getSessionContent` through a testable `getSessionContentWithLive(inst, liveID)` helper that prefers the live tmux env ID over any stored value before the JSONL lookup. Tmux scrollback fallback is unchanged. Tests: `TestGetSessionContentWithLive_PrefersFreshIDOverStoredStaleID`, `TestGetSessionContentWithLive_KeepsStoredIDWhenLiveEmpty`, `TestGetSessionContentWithLive_NoOpForNonClaudeTool` in `internal/ui/send_output_content_test.go`; `TestInstance_RefreshLiveSessionIDs_NoOpWhenTmuxSessionNil`, `TestInstance_RefreshLiveSessionIDs_NoOpForNonAgenticTool` in `internal/session/instance_test.go`.

## [1.7.10] - 2026-04-17

### Fixed
- **`session send --no-wait` reliability on freshly-launched Claude sessions** (issue [#616](https://github.com/asheshgoplani/agent-deck/issues/616)): the pre-v1.7.10 code skipped all readiness detection in `--no-wait` mode, then ran a 1.2-second verification loop. On cold Claude launches (where TUI mount takes 5-40s with MCPs), the loop counted startup-animation "active" status as submission success and returned before the composer rendered — leaving the pasted message typed-but-not-submitted. The 30-50% failure rate users reported is now 0% in 10 consecutive live-boundary runs. Fix has three layers: a 5s preflight barrier waiting for the Claude composer `❯` to render, a 500ms post-composer settle for React mount, and an extended 6s verification budget (from 1.2s). `maxFullResends=-1` is preserved — the #479 regression (double-send) still passes. Non-Claude tools skip the preflight (their prompt shapes differ). Tests: `TestSendNoWait_ReEntersWhenComposerRendersLate`, `TestAwaitComposerReadyBestEffort_*`, `TestSendWithRetryTarget_NoWait_BudgetSpansRealisticClaudeStartup` in `cmd/agent-deck/session_send_test.go`.

## [1.7.6] - 2026-04-17

### Fixed
- **Priority inversion on `CLAUDE_CONFIG_DIR`**: explicit `[conductors.<name>.claude]` and `[groups."<name>".claude]` TOML overrides now beat the shell-wide `CLAUDE_CONFIG_DIR` env var. Previously, developer shells that exported `CLAUDE_CONFIG_DIR` via profile aliases (`cdp`/`cdw`) silently shadowed every per-conductor/per-group override — making config.toml overrides unreliable for the exact users most likely to use them. Profile/global fallbacks remain weaker than env (they're shell-wide too). Scope: `GetClaudeConfigDirForInstance`, `GetClaudeConfigDirSourceForInstance`, `IsClaudeConfigDirExplicitForInstance` in `internal/session/claude.go`. Group-less variants unchanged.
- **Web terminal `TestTmuxPTYBridgeResize` -race flake**: added `ptmxMu sync.RWMutex` protecting the PTY file handle against concurrent Close/Resize. Previously intermittent on GH Actions release runs (v1.7.4, v1.7.5).

## [1.5.4] - 2026-04-16

### Added
- Per-group Claude config overrides (`[groups."<name>".claude]`). (Base implementation by @alec-pinson in [PR #578](https://github.com/asheshgoplani/agent-deck/pull/578))
- In-product feedback feature: CLI `agent-deck feedback`, TUI `Ctrl+E`, three-tier submit (GraphQL, clipboard, browser).

### Fixed
- Session persistence: tmux servers now survive SSH logout on Linux+systemd hosts via `launch_in_user_scope` default (v1.5.2 hotfix). ([docs/SESSION-PERSISTENCE-SPEC.md](docs/SESSION-PERSISTENCE-SPEC.md))
- Custom-command Claude sessions (conductors) now resume from latest JSONL on restart.

## [1.6.0] - 2026-04-16

v1.6.0 is the Watcher Framework milestone. Event-driven automation via five adapter types (webhook, ntfy, GitHub, Slack, Gmail), a self-improving routing engine, health alerts bridge, and conductor-style on-disk layout.

### Added
- **Watcher engine** — event-driven automation framework with five adapters (webhook, ntfy, GitHub, Slack, Gmail), SQLite-backed dedup, HMAC-SHA256 verification, and self-improving routing via triage sessions. See `internal/watcher/`.
- **Watcher health alerts bridge** — opt-in `[watcher.alerts]` config block wires engine health state to Telegram/Slack/Discord with per-(watcher x trigger) 15-minute debounce. See `internal/watcher/health_bridge.go`. Closes REQ-WF-3.
- **Watcher folder hierarchy** — on-disk state reorganized to `~/.agent-deck/watcher/` (singular) mirroring the conductor folder pattern. Shared files (CLAUDE.md, POLICY.md, LEARNINGS.md, clients.json) at root, per-watcher subdirs (meta.json, state.json, task-log.md). Closes REQ-WF-6.
- **Per-watcher health fields** — `agent-deck watcher list --json` now exposes `last_event_ts`, `error_count`, `health_status` per watcher.
- **Watcher CLI** — 8 subcommands: create, start, stop, status, list, logs, import, install-skill.

### Changed
- **BREAKING: Watcher data directory renamed** — `~/.agent-deck/watchers/` is now `~/.agent-deck/watcher/` (singular). A compatibility symlink `watchers -> watcher/` is created automatically on first boot so existing scripts continue to work. The symlink will be removed in v1.7.0. Update any hardcoded paths.

## [1.5.1] - 2026-04-13

Patch release fixing 7 bugs reported by users and merging 3 community PRs.

### Fixed
- Clear host terminal scrollback on session detach. ([#419](https://github.com/asheshgoplani/agent-deck/issues/419))
- Web terminal resize now uses pty.Setsize + tmux resize-window for correct dimensions. ([#568](https://github.com/asheshgoplani/agent-deck/pull/568))
- Narrow controlSeqTimeout to ESC-only and ignore SIGINT during attach, fixing Ctrl+C forwarding. ([#571](https://github.com/asheshgoplani/agent-deck/pull/571))
- Allow underscore character in TUI dialog text inputs. ([#573](https://github.com/asheshgoplani/agent-deck/pull/573))
- Allow Esc to dismiss setup wizard on welcome step. ([#564](https://github.com/asheshgoplani/agent-deck/issues/564), [#566](https://github.com/asheshgoplani/agent-deck/pull/566))
- Initialize branchAutoSet when worktree default_enabled is true. ([#561](https://github.com/asheshgoplani/agent-deck/issues/561), [#562](https://github.com/asheshgoplani/agent-deck/pull/562))
- Harden sandbox runtime probes and respawn bash wrapping. ([#575](https://github.com/asheshgoplani/agent-deck/pull/575))
- Preserve existing OpenCode session binding on restart. ([#576](https://github.com/asheshgoplani/agent-deck/pull/576))

### Added
- Arrow-key navigation for confirm dialogs. ([#557](https://github.com/asheshgoplani/agent-deck/pull/557))

## [1.5.0] - 2026-04-10

v1.5.0 is the Premium Web App milestone. The web interface gets P0/P1 bug fixes, performance optimization (first-load wire size from 668 KB to under 150 KB gzipped), UX polish, and automated visual regression testing.

### Fixed
- [Phase 5, v1.4.1] Six critical regressions: Shift+letter key drops (CSI u), tmux scrollback clearing, mousewheel [0/0], conductor heartbeat on Linux, tmux PATH detection, bash -c quoting. (REG-01..06)
- [Phase 6] Mobile hamburger menu clickable at all viewports <=768px with systematic 7-level z-index scale. (WEB-P0-1)
- [Phase 6] Profile switcher: single profile shows read-only label; multi profile shows non-interactive list with help text for CLI switching. (WEB-P0-2)
- [Phase 6] Session title truncation: action buttons use absolute positioning with hover-reveal, no longer reserving 90px of space. (WEB-P0-3)
- [Phase 6] Write-protected mode: mutationsEnabled=false hides all write buttons; toast auto-dismisses at 5s with stack cap of 3 and history drawer for dismissed toasts. (WEB-P0-4, POL-7)
- [Phase 7] Terminal panel fills container on attach, no empty gray space below terminal. (WEB-P1-1)
- [Phase 7] Sidebar width fluid via clamp(260px, 22vw, 380px) on screens >=1280px. (WEB-P1-2)
- [Phase 7] Sidebar row density increased to 40px per row (from ~52px); 20+ sessions visible at 1080p. (WEB-P1-3)
- [Phase 7] Empty-state dashboard uses centered card layout with max-width 1024px. (WEB-P1-4)
- [Phase 7] Mobile topbar overflow menu for controls on viewports <600px. (WEB-P1-5)

### Performance
- [Phase 8] gzip compression on static file handler via klauspost/compress/gzhttp; ~518 KB saved per cold load. (PERF-A)
- [Phase 8] Chart.js script tag deferred to unblock HTML parser. (PERF-B)
- [Phase 8] xterm canvas addon removed (dead code); fallback chain is now WebGL then DOM only. (PERF-C)
- [Phase 8] WebGL addon lazy-loaded on desktop only; mobile skips import entirely, saving 126 KB. (PERF-D)
- [Phase 8] Event listener leak fixed via AbortController; listener count at rest drops from 290 to ~50. (PERF-E)
- [Phase 8] Search input debounced at 250ms; typing lag drops from 33ms to <8ms. (PERF-F)
- [Phase 8] SessionRow memoized; group collapse no longer rerenders 152 unrelated components. (PERF-G)
- [Phase 8] ES modules bundled via esbuild with code splitting and cache-busted filenames. (PERF-H)
- [Phase 8] Cost batch endpoint converted from GET to POST, preventing 414 URI Too Long. (PERF-I)
- [Phase 8] Immutable cache headers on hashed assets (1-year max-age). (PERF-J)
- [Phase 8] SessionList virtualized for 50+ sessions via hand-rolled useVirtualList hook. (PERF-K)

### Added
- [Phase 9] Skeleton loading state with CSS-only animate-pulse during initial sidebar render. (POL-1)
- [Phase 9] Action button 120ms opacity fade transitions with prefers-reduced-motion support. (POL-2)
- [Phase 9] Profile dropdown filters out _* test profiles, scrollable at 300px max-height. (POL-3)
- [Phase 9] Group divider gap reduced from 48px to 12-16px for tighter sidebar density. (POL-4)
- [Phase 9] Cost dashboard uses locale-aware currency formatting via Intl.NumberFormat. (POL-5)
- [Phase 9] Light theme re-audited across all surfaces for contrast and consistency. (POL-6)
- [Phase 10] Playwright visual regression tests with committed baselines; CI blocks merge on >0.1% pixel diff. (TEST-A)
- [Phase 10] Lighthouse CI on every PR with byte-weight hard gates and soft performance thresholds. (TEST-B)
- [Phase 10] Functional E2E tests for session lifecycle and group CRUD. (TEST-C)
- [Phase 10] Mobile E2E at 3 viewports: iPhone SE, iPhone 14, iPad. (TEST-D)
- [Phase 10] Weekly regression alerting workflow: runs visual + Lighthouse, posts issue on failure. (TEST-E)

## [1.4.2] - 2026-04-09

### Fixed
- Restore TUI keyboard input on all terminals (iTerm2, Ghostty, WezTerm, Kitty, tmux). Arrow keys, j/k, and mouse scroll were broken in v1.4.1 because `CSIuReader` wrapping `os.Stdin` made Bubble Tea skip raw-mode setup (`tcsetattr`), leaving the TTY in cooked mode and echoing escape sequences as text. Fixes #539, #544. ([#541](https://github.com/asheshgoplani/agent-deck/pull/541))
- Fix CSI final-byte whitelist in `csiuReader.translate` to include SGR mouse terminators (`M`/`m`), so mouse events are no longer corrupted when the reader is used. ([#541](https://github.com/asheshgoplani/agent-deck/pull/541))
- Remove `EnableKittyKeyboard(os.Stdout)` / `DisableKittyKeyboard(os.Stdout)` pairs from all four attach paths (`attachCmd`, `remoteCreateAndAttachCmd`, `attachWindowCmd`, `remoteAttachCmd`) in `internal/ui/home.go`. Writing `ESC[>1u` to the outer terminal before `tmux attach` put Ghostty (and other kitty-protocol terminals) into CSI u mode; tmux could not translate these sequences for the inner application, causing arrow keys to appear as raw escape codes. Restores v0.28.3 attach behavior. Fixes #546. ([#547](https://github.com/asheshgoplani/agent-deck/pull/547))

### Added
- Integration tests for TUI keyboard input (`internal/integration/tui_input_test.go`) to prevent future regressions in raw-mode setup and CSI handling.

## [0.25.1] - 2026-03-11

### Added
- Expose custom tools in the Settings panel default-tool picker so configured tools can be selected without editing `config.toml` by hand.

## [0.25.0] - 2026-03-11

### Added
- Add `preview.show_notes` support so the notes section can be hidden from the preview pane while keeping the main session view intact.
- Add Gemini hook management commands and hook-based Gemini session/status sync, including install, uninstall, and status flows.
- Add remote-session lifecycle actions in the TUI so remote sessions can be restarted, closed, or deleted directly from the session list.
- Add richer Slack bridge context so forwarded messages include stable sender/channel enrichment.

### Fixed
- Preserve hook-derived session identity across empty hook payloads by persisting a read-time session-id anchor fallback.
- Improve Telegram bot mention stripping and username handling so bridge messages route more reliably in group chats.
- Avoid repeated regexp compilation in hot paths by hoisting `regexp.MustCompile` calls to package-level variables.

## [0.24.1] - 2026-03-07

### Fixed
- Restore instant preview rendering from cached content during session navigation and immediately after returning from an attached session, removing placeholder delays introduced in `0.24.0`.

## [0.24.0] - 2026-03-07

### Added
- Add `internal/send` package consolidating all send verification functions (prompt detection, composer parsing, unsent-prompt checks) into a single location.
- Add Codex readiness detection: `waitForAgentReady` and `sendMessageWhenReady` now gate on `codex>` prompt before delivering messages to Codex sessions.
- Add session death detection in `--wait` mode: `waitForCompletion` detects 5 consecutive status errors and returns exit code 1 instead of hanging indefinitely.
- Add heartbeat migration function (`MigrateConductorHeartbeatScripts`) that auto-refreshes installed scripts to the latest template.
- Add exit 137 (SIGKILL) investigation report documenting root cause as Claude Code limitation with reproduction steps and mitigation strategies.
- Add exit 137 mitigation guidance to shared conductor CLAUDE.md and GSD conductor SKILL.md.
- Promote 27 validated conductor learnings to shared docs: 10 universal orchestration patterns to conductor CLAUDE.md, 6 GSD-specific learnings to gsd-conductor SKILL.md, 11 operational patterns to agent-deck-workflow SKILL.md.

### Fixed
- Harden Enter retry loop: retry every iteration for first 5 attempts (previously every 3rd), increasing ambiguous budget from 2 to 4.
- Scope heartbeat scripts to conductor's own group instead of broadcasting to all sessions in the profile.
- Honor `heartbeat_interval = 0` as disabled: skip heartbeat daemon installation during conductor setup.
- Add enabled-status guard to heartbeat scripts so they exit silently when conductor is disabled.
- Fix `-c` and `-g` flag co-parsing so both flags work together in `agent-deck add`.
- Improve `--no-parent` help text to reference `set-parent` for later parent linking.

### Changed
- Clean up all six conductor LEARNINGS.md files: mark promoted entries, remove retired entries, consolidate duplicates.

## [0.23.0] - 2026-03-07

### Added
- Add status detection integration tests: real tmux status transition cycles, pattern detection, and tool config verification.
- Add conductor pipeline integration tests: send-to-child delivery, cross-session event write-watch, heartbeat round-trips, and chunked send delivery.
- Add edge case integration tests: skills discover-attach verification.
- Complete milestone v1.1 Integration Testing (38 integration tests across 6 phases).

### Fixed
- Handle nested binary paths in release tarballs so self-update works with both flat and directory-wrapped archives.

## [0.22.0] - 2026-03-06

### Added
- Add integration test framework: TmuxHarness (auto-cleanup real tmux sessions), polling helpers (WaitForCondition, WaitForPaneContent, WaitForStatus), and SQLite fixture helpers (NewTestDB, InstanceBuilder).
- Add session lifecycle integration tests (start, stop, fork, restart) using real tmux sessions with automatic cleanup.
- Add session lifecycle unit tests covering start, stop, fork, and attach operations with tmux verification.
- Add status lifecycle tests for sleep/wake detection and SQLite persistence round-trips.
- Add skills runtime tests verifying on-demand skill loading, pool skill discovery, and project skill application.

### Changed
- Reformat agent-deck and session-share SKILL.md files to official Anthropic skill-creator format with proper frontmatter.
- Add $SKILL_DIR path resolution to session-share skill for plugin cache compatibility.
- Register session-share skill in marketplace.json for independent discoverability.
- Update GSD conductor skill content in pool directory with current lifecycle documentation.

## [0.21.1] - 2026-03-06

### Fixed

- Propagate forked `AGENTDECK_INSTANCE_ID` values correctly so Claude hook subprocesses update the child session instead of the parent.
- Fully honor `[tmux].inject_status_line = false` by skipping tmux notification/status-line mutations when status injection is disabled.
- Add Gemini `--yolo` CLI overrides for `agent-deck add`, `agent-deck session start`, and TUI session creation.
- Clamp final TUI frames to the terminal viewport so navigation cannot spill duplicate footer/help rows into scrollback.

## [0.21.0] - 2026-03-06

### Added

- Add built-in Pi tool support, configurable hotkeys, session notes in the preview pane, and optional follow-CWD-on-attach behavior in the TUI.
- Add OpenClaw gateway integration with sync, status, list, send, and bridge commands for managing OpenClaw agents as agent-deck sessions.
- Add per-window tmux tracking in the session list with direct window navigation and AI tool badges.
- Add remote session creation from the TUI (`n`/`N` on remote groups and remote sessions).
- Add remote binary management with automatic install during `agent-deck remote add` and the new `agent-deck remote update` command.
- Add configurable `[worktree].branch_prefix` for new worktree sessions.
- Add Vimium-style jump mode for session-list navigation.

### Changed

- Significantly reduce TUI lag during navigation, attach/return flows, preview rendering, and background status refreshes.

### Fixed

- Enable Claude-specific session management features for custom tools that wrap the `claude` binary.
- Prevent non-interactive installs from hanging when `tmux` is missing by skipping interactive prompts and failing fast when `sudo` would block.

## [0.20.2] - 2026-03-03

### Fixed

- Recover automatically when tmux startup fails due to a stale/unreachable default socket by quarantining the stale socket and retrying session creation once. This prevents `failed to create tmux session ... server exited unexpectedly` startup failures.

## [0.20.1] - 2026-03-03

### Added

- Add Discord bot support to the conductor bridge with setup flow and config support (`[conductor.discord]`), including slash commands (`/ad-status`, `/ad-sessions`, `/ad-restart`, `/ad-help`) and heartbeat alert delivery to Discord.

### Changed

- Reduce tmux `%output`-driven status update frequency for chatty sessions to lower parsing overhead and smooth CPU usage under heavy output.

### Fixed

- Restrict Discord slash commands to the configured Discord channel so conductor control stays channel-scoped.

## [0.20.0] - 2026-03-01

### Added

- Add remote SSH session support with two workflows:
  - `agent-deck add --ssh <user@host> [--remote-path <path>]` to launch/manage sessions on remote hosts.
  - `agent-deck remote add/list/sessions/attach/rename` to manage and interact with remote agent-deck instances.
- Add remote sessions to the TUI under `remotes/<name>`, with keyboard attach (`Enter`) and rename (`r`) support.
- Add JSON session fields `ssh_host` and `ssh_remote_path` in `agent-deck list --json` output.

### Fixed

- Recover repository state after the broken PR #260 merge and re-apply the feature cleanly on `main`.
- Harden SSH command handling by shell-quoting remote command parts and SSH host/path values.
- Prevent remote name parsing collisions by rejecting `:` in remote names.
- Preserve full multi-word titles in `agent-deck remote rename`.
- Stabilize remote session rendering order and snapshot-copy remote data during TUI rebuilds for safer async updates.

## [0.19.19] - 2026-02-26

### Fixed

- Make Homebrew update installs resilient to stale local tap metadata by running `brew update` before `brew upgrade` in `agent-deck update`.
- Update Homebrew check/install guidance to show the full install command (`brew update && brew upgrade asheshgoplani/tap/agent-deck`) so users can copy-paste a working path directly.

## [0.19.18] - 2026-02-26

### Fixed

- Make `agent-deck update` Homebrew-aware end-to-end: `--check` now shows the correct `brew upgrade` command and interactive install can execute the Homebrew upgrade path directly instead of failing after confirmation.
- Harden conductor/daemon binary resolution to prefer the active executable path and robust PATH ordering, avoiding stale `/usr/local/bin` picks that could drop parent transition notifications.
- Prevent TUI freezes during create/fork worktree flows by moving worktree creation into async command execution instead of blocking the Enter key handler.
- Enforce Claude conversation ID deduplication on storage saves (CLI + TUI paths) so duplicate `claude_session_id` ownership does not persist, with deterministic older-session retention.

### Changed

- Add conductor permission-loop troubleshooting guidance (`allow_dangerous_mode` / `dangerous_mode`) in README and troubleshooting docs.

## [0.19.17] - 2026-02-26

### Added

- Add Docker sandbox mode for sessions (TUI + CLI), including per-session containers, hardened container defaults, and sandbox docs/config references.

### Fixed

- Preserve non-sandbox tmux startup behavior while keeping sandbox dead-pane restart support.
- Strengthen `session send --no-wait` / launch no-wait initial-message delivery with retry+verification to reduce dropped prompt submits.
- Route transition notifications through explicit parent linkage only (no conductor fallback), and align conductor/README guidance with parent-linked routing.

## [0.19.16] - 2026-02-26

### Fixed

- Restore OpenCode/Codex status detection for active output by matching both `status_details` and `status` fields in tmux JSON pane formats.
- Eliminate a worktree creation TOCTOU race in `add` by creating/checking candidate worktree paths in one flow and retrying with suffixed names when collisions happen.
- Avoid false Claude tool detection for shell wrappers by validating shell executables exactly and only classifying wrappers as Claude when `claude` appears as a command token.
- Resolve duplicate group-name move failures in the TUI by moving sessions using canonical group paths while preserving user-facing group labels.

## [0.19.15] - 2026-02-25

### Added

- Add soft-select path editing and filterable recent-path suggestions in the New Session dialog, including matching-count hints and focused keyboard help text.
- Add compact notifications mode (`[notifications].minimal = true`) with status icon/count summary in tmux status-left, including `starting` sessions in the active count.
- Add conductor heartbeat rules externalization via `HEARTBEAT_RULES.md` (global default plus per-profile override support in the bridge runtime).
- Add proactive conductor context management with `clear_on_compact` controls (`conductor setup --no-clear-on-compact` and per-conductor metadata) and synchronous `PreCompact` hook registration.

### Fixed

- Preserve ANSI color/styling in session preview rendering while keeping status/readiness parsing reliable by normalizing ANSI where plain-text matching is required.
- Restore original tmux `status-left` correctly when clearing notifications, including intentionally empty original values.
- Guard analytics cache map access across UI and background worker paths to avoid concurrent map read/write races during background status updates.
- Prevent self-update prompts/flows on Homebrew-managed installs.

## [0.19.14] - 2026-02-24

### Added

- Add automatic heartbeat script migration for existing conductors so managed `heartbeat.sh` files are refreshed to the current generated template during conductor migration checks.
- Add `--cmd` parsing support for tool commands with inline args in `add`/`launch` (for example `-c "codex --dangerously-bypass-approvals-and-sandbox"`), with automatic wrapper generation when needed.

### Fixed

- Switch generated conductor heartbeat sends to non-blocking `session send --no-wait -q`, eliminating recurring `agent not ready after 80 seconds` timeout churn for busy conductors.
- Improve `add`/`launch` CLI help and JSON output to expose resolved command/wrapper details and avoid confusing launch behavior when mixing tool names with extra args.
- Fix parent/group friction for conductor-launched sessions by allowing explicit `-g/--group` to override inherited parent group while keeping parent linkage for notifications.

### Changed

- Expand README and CLI reference guidance for conductor-launched sessions (`--no-parent` vs auto-parent), transition notifier behavior, and safe command patterns.

## [0.19.13] - 2026-02-24

### Added

- Add built-in event-driven transition notifications (`notify-daemon`) that nudge a parent session first, then fall back to a conductor session when a child transitions from `running` to `waiting`/`error`/`idle`.
- Add `--no-parent` and default auto-parent linking for `add`/`launch` when launched from a managed session (`AGENT_DECK_SESSION_ID`), with conflict protection for `--parent` + `--no-parent`.
- Add `parent_session_id` and `parent_project_path` to `agent-deck session show --json`.
- Add conductor setup/status/teardown integration for the transition notifier daemon so always-on notifications can be installed and managed with conductor commands.

### Fixed

- Reduce SQLite lock contention under concurrent daemon and CLI usage by avoiding unnecessary schema-version writes and retrying transient busy errors during storage migration/open.
- Improve status-driven notification reliability for fast tool completions by combining watcher updates with direct hook-file fallback reads and hook-based terminal transition candidates.

## [0.19.11] - 2026-02-23

### Added

- Add shared and per-conductor `LEARNINGS.md` support with setup/migration wiring so conductors can capture reusable orchestration lessons over time.

### Fixed

- Harden `launch -m` and `session send` message delivery for Claude by using fresh pane captures, robust composer prompt parsing (including wrapped prompts), and stronger Enter retry verification to avoid pasted-but-unsent prompts.
- Improve readiness detection for non-Claude tools (including Codex) by treating stable `idle`/`waiting` states as ready, preventing false startup timeouts when launching with an initial message.
- Fix launch/session-start messaging semantics so non-`--no-wait` flows correctly report message sent state (`message_pending=false`).

## [0.19.10] - 2026-02-23

### Fixed

- Make `agent-deck session send --wait` and `agent-deck session output` resilient when Claude session IDs are missing/stale by using best-effort response recovery (tmux env refresh, disk sync fallback, and terminal parse fallback).
- Improve Claude send verification to catch pasted-but-unsent prompts even after an initial `waiting` state, reducing false positives where a prompt was pasted but never submitted.
- Update conductor bridge messaging to use single-call `session send --wait -q --timeout ...` flow for Telegram/Slack and heartbeat handling, reducing extra polling steps and improving reliability.
- Reject non-directory legacy file skills when attaching project skills, and harden skill materialization to recover from broken symlinks and symlinked target-path edge cases.

### Changed

- Update conductor templates/docs and launcher helper scripts to prefer one-shot launch/send flows and single-call wait semantics for smoother orchestration.

## [0.19.9] - 2026-02-20

### Fixed

- Fix terminal style leakage after tmux attach by waiting for PTY output to drain and resetting OSC-8/SGR styles before the TUI redraws.
- Harden `agent-deck session send` delivery by retrying `Enter` only when Claude shows a pasted-but-unsent marker (`[Pasted text ...]`) and avoiding unnecessary retries once status is already `waiting`/`idle`.

### Changed

- Clarify tmux wait-bar shortcut docs: press `Ctrl+b`, release, then press `1`–`6` to jump to waiting sessions.

## [0.19.8] - 2026-02-20

### Fixed

- Fix `agent-deck session show --json` MCP output marshalling by emitting concrete local/global/project values instead of a method reference in `mcps.local` (#213).
- Fix conductor daemon Python resolution by preferring `python3` from the active shell `PATH` before fallback absolute paths (#215).

## [0.19.7] - 2026-02-20

### Fixed

- Fix heartbeat script profile text stamping so generated `heartbeat.sh` uses the real profile name in message text for non-default profiles (#207, contributed by @CoderNoveau).
- Fix conductor bridge message delivery when the conductor session is idle by using non-blocking `session send --no-wait`, and apply this in the embedded runtime bridge template with regression coverage (#210, contributed by @sjoeboo).

## [0.19.6] - 2026-02-19

### Added

- Add `manage_mcp_json` config option to disable all `.mcp.json` writes, plus a LOCAL-scope MCP Manager warning when disabled (#197, contributed by @sjoeboo).
- Split conductor guidance into shared mechanism (`CLAUDE.md`) and policy (`POLICY.md`) with per-conductor policy override support (#201).

### Fixed

- Fix conductor setup migration so legacy generated per-conductor `CLAUDE.md` files are updated safely for the policy split while preserving custom and symlinked files (#201).
- Fix launchd and systemd conductor daemon units to include the installed `agent-deck` binary directory in `PATH` so bridge/heartbeat jobs can find the CLI (#196, contributed by @sjoeboo).
- Support environment variable expansion (`$VAR`, `${VAR}`) in path-based config values and unify path expansion behavior across config consumers (#194, contributed by @tiwillia).

## [0.19.5] - 2026-02-18

### Changed

- Remap TUI shortcuts to reduce conflicts: `m` opens MCP Manager, `s` opens Skills Manager (Claude), and `M` moves sessions between groups.

### Fixed

- Reduce Codex session watcher CPU usage by rate-limiting expensive on-disk session scans and avoiding redundant tmux environment writes.
- Fix macOS installer crash on default Bash 3.2 by replacing associative arrays in `install.sh` with Bash 3.2 compatible helper functions (#192, contributed by @slkiser).

## [0.19.4] - 2026-02-18

### Added

- Add pool-focused type-to-jump navigation and scrolling in the Skills Manager (`P`) dialog for long lists.
- Add stricter Skills Manager available list behavior so project attach/detach is driven by the managed pool source.

### Changed

- Update README and skill references with Skills Manager usage, skill CLI command coverage, and skills registry path documentation.

## [0.19.0] - 2026-02-17

### Added

- Add `agent-deck web` mode to run the TUI and web UI server together, with browser terminal streaming and session menu APIs (#174, contributed by @PatrickStraeter)
- Add web push notification and PWA support for web mode (`--push`, `--push-vapid-subject`, `--push-test-every`) (#174)
- Add macOS MacPorts support to `install.sh` with `--pkg-manager` selection alongside Homebrew (#187, contributed by @bronweg)

### Fixed

- Fix `allow_dangerous_mode` propagation for Claude sessions created from the UI flow (#185, contributed by @daniel-shimon)
- Fix TUI scroll artifacts caused by width-measurement inconsistency and control-character leakage in preview rendering (#182, contributed by @jsvana)
- Fix Claude busy-pattern false positives from welcome-banner separators by anchoring spinner regexes to line start (#179, contributed by @mtparet)
- Harden web mode by restricting WebSocket upgrades to same-host origins and preserving auth token in push deep links (#174)

## [0.18.1] - 2026-02-17

### Added

- Add `--wait` flag to `session send` for blocking until command completion (#180)

## [0.18.0] - 2026-02-17

### Added

- Add Codex notify hook integration for instant session status updates
- Add notification show_all mode to display all notifications at once
- Add automatic bridge.py updates when running `agent-deck update` (#178)

### Fixed

- Fix: handle error returns in test cleanup functions
- Fix: bridge.py not updating with agent-deck binary updates (#178)

## [0.17.0] - 2026-02-16

### Added

- Add top-level rename command with validation (#176, contributed by @nlenepveu)
- Add Slack user ID authorization for conductors (#170, contributed by @mtparet)
- Custom CLAUDE.md paths via symlinks for conductors (#173, contributed by @mtparet)

### Fixed

- Fix: remove thread context fetching from Slack handler (#175, contributed by @mtparet)
- Fix: prevent worktree nesting when creating from within worktrees (#177)

## [0.16.0] - 2026-02-14

### Added

- Add `--teammate-mode` tmux option to Claude session launcher for shared terminal pairing (#168, contributed by @jonnocraig)
- Add Slack integration and cross-platform daemon support (#169, contributed by @mtparet)
- Add Claude Code lifecycle hooks for real-time status detection (instant green/yellow/gray transitions without tmux polling)
- Add first-launch prompt asking users to install hooks (preserves existing Claude settings.json)
- Add `agent-deck hooks install/uninstall/status` CLI subcommands for manual hook management
- Add `hooks_enabled` config option under `[claude]` to opt out of hook-based detection
- Add StatusFileWatcher (fsnotify) for instant hook status file processing
- Add `AGENTDECK_INSTANCE_ID` env var export for Claude hook subprocess identification
- Add acknowledgment awareness to hook fast path (attach turns session gray, `u` key turns it orange)
- Add `llms.txt` for LLM discoverability, fix schema version, add FAQ entries (#167)

### Fixed

- Fix middot `·` spinner character not detected as busy indicator when followed by ellipsis (BusyPatterns regex now includes `·`)

### Changed

- Sessions with active hooks skip tmux content polling entirely (2-minute timeout as crash safety net only)
- Existing sessions without hooks continue using polling (seamless hybrid mode)

## [0.15.0] - 2026-02-13

### Added

- Add `inject_status_line` config option under `[tmux]` to disable tmux statusline injection, allowing users to keep their own tmux status bar (#157)
- Add system theme option: sync TUI theme with OS dark/light mode (#162)
- Improve quick session creation: inherit path, tool, and options from hovered session (#165)

### Fixed

- Fix Claude session ID not updating after `/clear`, `/fork`, or `/compact` by syncing from disk (#166)
- Restore delay between paste and Enter in `SendKeysAndEnter` to prevent swallowed input in tmux (#168)

## [0.14.0] - 2026-02-12

### Added

- Add title-based status detection fast-path: reads tmux pane titles (Braille spinner / done markers) to determine Claude session state without expensive content scanning
- Add `RefreshPaneInfoCache()` for zero-subprocess pane title fetching via PipeManager
- Add worktree finish dialog (`W` key): merge branch, remove worktree, delete branch, and clean up session in one step
- Add worktree branch badge `[branch]` in session list for worktree sessions
- Add worktree info section in preview pane (branch, repo, path, dirty status)
- Add worktree dirty status cache with lazy 10s TTL checks
- Add repository worktree summary in group preview when sessions share a repo
- Add `esc to interrupt` fallback to Claude busy patterns for older Claude Code versions
- Add worktree section to help overlay

### Fixed

- Fix busy indicator false negatives for `·` and `✻` spinner chars with ellipsis (BusyRegexp now correctly catches all spinner frames with active context)
- Remove unused `matchesDetectPatterns` function (lint warning)
- Fix `starting` and `inactive` status mapping in instance status update

## [0.13.0] - 2026-02-11

### Added

- Add quick session creation with `Shift+N` hotkey: instant session with auto-generated name and smart defaults (#161)
- Add Docker-style name generator (adjective-noun) with ~10,000 unique combinations
- Add `--quick` / `-Q` flag to `agent-deck add` CLI for auto-named sessions
- Smart defaults: inherits tool, options, and path from most recent session in the group

## [0.12.3] - 2026-02-11

### Fixed

- Fix busy detection window reduced from 25 to 10 lines for faster status transitions
- Fix conductor group permanently pinned to top of group list
- Optimize status detection pipeline for faster green/yellow transitions
- Add spinner movement detection tests for stuck spinner validation

## [0.12.2] - 2026-02-10

### Fixed

- Fix `session send` intermittently dropping Enter key (and sometimes text) due to tmux race condition between two separate `send-keys` process invocations (tmux#1185, tmux#1517, tmux#1778)
- Fix all 6 send-keys + Enter code paths to use atomic tmux command chaining (`;`) in a single subprocess
- Add retry with verification to CLI `session send` for resilience under heavy load or SSH latency

## [0.12.1] - 2026-02-10

### Fixed

- Fix Shift+R restart race condition with animation guard on restart and fork hotkeys (#147)
- Fix settings menu viewport cropping in small terminals with scroll windowing (#149)
- Fix .mcp.json clobber by preserving existing entries when managing MCP sessions (#146)
- Fix --resume-session arg parsing by registering it in the arg reorder map (#145)

### Added

- Add tmux option overrides via `[tmux]` config section in config.toml (#150)
- Add opencode fork infrastructure with OpenCodeOptions for model/agent/fork support (#148)

## [0.12.0] - 2026-02-10

### Added

- Multiple conductors per profile: create N named conductors in a single profile
  - `agent-deck conductor setup <name>` with `--heartbeat`, `--no-heartbeat`, `--description` flags
  - `agent-deck conductor teardown <name>` or `--all` to remove conductors
  - `agent-deck conductor list` with `--json` and `--profile` filters
  - `agent-deck conductor status [name]` shows all or specific conductor health
- Two-tier CLAUDE.md for conductors: shared knowledge base + per-conductor identity
  - Shared `CLAUDE.md` at conductor root with CLI reference, protocols, and rules
  - Per-conductor `CLAUDE.md` with name and profile substitution
- Conductor metadata via `meta.json` files for name, profile, heartbeat settings, and description
- Auto-migration of legacy single-conductor directories to new multi-conductor format
- Bridge (Telegram) updated for dynamic conductor discovery via `meta.json` scanning
- `normalizeArgs` utility for consistent flag parsing across all CLI commands
- Status field added to `agent-deck list --json` output

## [0.11.4] - 2026-02-09

### Added

- Add `allow_dangerous_mode` option to `[claude]` config section
  - Passes `--allow-dangerously-skip-permissions` to Claude (opt-in bypass mode)
  - `dangerous_mode = true` takes precedence when both are set
  - Based on contribution by @daniel-shimon (#152), with architectural fixes (#153)
- New permission flag persists per-session across fork and restart operations

## [0.11.3] - 2026-02-09

### Fixed

- Fix deleted sessions reappearing after reload or app restart
  - `SaveInstances()` now deletes stale rows from SQLite within the same transaction
  - Added explicit `DeleteInstance()` call in the delete handler as a safeguard
  - Root cause: `INSERT OR REPLACE` never removed deleted session rows from the database
- Update profile detection to check for `state.db` (SQLite) in addition to legacy `sessions.json`
- Update uninstall script to count sessions from SQLite instead of JSON

### Added

- Persist UI state (cursor position, preview mode, status filter) across restarts via SQLite metadata
- Save group expanded/collapsed state immediately on toggle
- Discord badge and link in README

### Changed

- Simplify multi-instance coordination: remove periodic primary re-election from background worker
- Create new profiles with SQLite directly instead of empty `sessions.json`
- Update troubleshooting docs for SQLite-based recovery

## [0.11.2] - 2026-02-06

### Fixed

- Enable notification bar on all instances, not just the primary
  - Previously secondary instances had notifications disabled entirely
  - All instances share the same SQLite state, so they produce identical bar content

## [0.11.1] - 2026-02-06

### Changed

- Replace file-based lock with SQLite heartbeat-based primary election for multi-instance coordination
  - Dynamic failover: if the primary instance crashes, a secondary takes over the notification bar within ~12 seconds
  - Eliminates stale `.lock` files that required manual cleanup after crashes
  - `ElectPrimary()` uses atomic SQLite transactions to prevent split-brain

### Removed

- Remove `acquireLock`, `releaseLock`, `getLockFilePath`, `isProcessRunning` (replaced by SQLite election)

## [0.11.0] - 2026-02-06

### Changed

- Replace `sessions.json` with SQLite (`state.db`) as the single source of truth
  - WAL mode for concurrent multi-instance reads/writes without corruption
  - Auto-migrates existing `sessions.json` on first run (renamed to `.migrated` as backup)
  - Removes fragile full-file JSON rewrites, backup rotation, and fsnotify dependency
  - Tool-specific data stored as JSON blob in `tool_data` column for schema flexibility
- Replace fsnotify-based storage watcher with SQLite metadata polling
  - Simpler, works reliably on all filesystems (9p, NFS, WSL)
  - 2-second poll interval using `metadata.last_modified` timestamp
- Replace tmux rate limiter and watcher with control mode pipes (PipeManager)
  - Event-driven status detection via `tmux -C` control mode
  - Zero-subprocess architecture: no more `tmux capture-pane` for idle sessions

### Added

- Add `internal/statedb` package: SQLite wrapper with CRUD, heartbeat, status sync, and change detection
- Add cross-instance acknowledgment sync via SQLite (ack in instance A visible in instance B)
- Add instance heartbeat table for tracking alive TUI processes
- Add `StatusSettings` in user config (reserved for future status detection settings)

## [0.10.20] - 2026-02-06

### Added

- Add `worktree finish` command to merge branch, remove worktree, and delete session in one step (#140)
  - Flags: `--into`, `--no-merge`, `--keep-branch`, `--force`, `--json`
  - Abort-safe: merge conflicts trigger `git merge --abort`, leaving everything intact
- Auto-cleanup worktree directories when deleting worktree sessions (CLI `remove` and TUI `d` key)

### Fixed

- Fix orphaned MCP server processes (Playwright CPU leak) by killing entire process group
  - Set `Setpgid=true` so grandchild processes (npx/uvx spawned) share a process group
  - Shutdown now sends SIGTERM/SIGKILL to `-pid` (group) instead of just the parent
- Fix test cleanup killing user sessions with "test" in their title
- Fix session rename lost during reload race condition

## [0.10.19] - 2026-02-05

### Fixed

- Fix session rename not persisting (#141)
  - `lastLoadMtime` was not updated after saves, causing mtime check to incorrectly abort subsequent saves
  - Renames, reorders, and other non-force saves now persist correctly

## [0.10.18] - 2026-02-05

### Added

- Add Codex CLI `--yolo` flag support (#142)
  - Global config: `[codex] yolo_mode = true` in config.toml
  - Per-session override in New Session dialog (checkbox)
  - Flag preserved across session restarts
  - Settings panel toggle for global default
- Add unified `OptionsPanel` interface for tool-specific options (#143)
  - New tools can add options by implementing interface + 1 case in `updateToolOptions()`
  - Shared `renderCheckboxLine()` helper ensures visual consistency across panels

### Fixed

- Fix `ClaudeOptionsPanel.Blur()` not resetting focus state
  - `IsFocused()` now correctly returns false after blur

## [0.10.17] - 2026-02-05

### Fixed

- Fix sessions disappearing after creation in TUI
  - Critical saves (create, fork, delete, restore) now bypass mtime check that was incorrectly aborting saves
  - Sessions created during reload are now properly persisted to JSON before triggering reload
- Fix import function to recover orphaned agent-deck sessions
  - Press `i` to import sessions that exist in tmux but are missing from sessions.json
  - Recovered sessions are placed in a "Recovered" group for easy identification

## [0.10.16] - 2026-02-05

### Fixed

- Fix garbled input at update confirmation prompt
  - Add `drainStdin()` to flush terminal input buffer before prompting
  - Use `TCFLSH` ioctl to discard pending escape sequences and accidental keypresses
  - Switch from `fmt.Scanln` to `bufio.NewReader` for more robust input handling

## [0.10.15] - 2026-02-05

### Fixed

- Fix TUI overwriting CLI changes to sessions.json (#139)
  - Add mtime check before save: compares file mtime against when we last loaded, aborts save and triggers reload if external changes detected
  - Fix TOCTOU race condition: `isReloading` flag now protected by mutex in all 6 read locations
  - Add filesystem detection for WSL2/NFS: warns users when on 9p/NFS/CIFS/SSHFS mounts where fsnotify is unreliable

## [0.10.14] - 2026-02-04

### Fixed

- Fix critical OOM crash: Global Search was loading 4.4 GB of JSONL content into memory and opening 884 fsnotify directory watchers (7,900+ file descriptors), causing agent-deck to balloon to 6+ GB RSS until macOS killed it
  - Temporarily disable Global Search at startup until memory-safe implementation is complete
  - Optimize directory traversal to skip `tool-results/` and `subagents/` subdirectories (never contain JSONL files)
  - Limit fsnotify watchers to project-level directories only (was recursively watching ALL subdirectories)
- Add max client cap (100) per MCP socket proxy to prevent unbounded goroutine growth from reconnect loops
  - Broken MCPs (e.g., `reddit-yilin` with 72 connects/30s) could spawn unlimited goroutines and scanner buffers

### Changed

- Global Search (`G` key) is temporarily disabled pending a memory-safe reimplementation
  - Will be re-enabled once balanced tier is enforced for large datasets and memory limits are properly applied

## [0.10.13] - 2026-02-04

### Added

- Migrate all logging to structured JSONL via `log/slog` with automatic rotation
  - JSONL output to `~/.agent-deck/debug.log` with component-based filtering (`jq 'select(.component=="pool")'`)
  - Automatic log rotation via lumberjack (configurable size, backups, retention in `[logs]` config)
  - Event aggregation for high-frequency MCP socket events (1 summary per 30s instead of 40 lines/sec)
  - In-memory ring buffer with crash dump support (`kill -USR1 <pid>`)
  - Optional pprof profiling on `localhost:6060`
  - 9 log components: status, mcp, notif, perf, ui, session, storage, pool, http
  - New `[logs]` config options: `debug_level`, `debug_format`, `debug_max_mb`, `debug_backups`, `debug_retention_days`, `debug_compress`, `ring_buffer_mb`, `pprof_enabled`, `aggregate_interval_secs`

### Fixed

- Fix MCP pool infinite restart loop causing 45 GB memory leak over 15 hours
  - Add `StatusPermanentlyFailed` status: broken MCPs are disabled after 10 consecutive failures
  - Fix leaked proxy context/goroutines when `Start()` fails during restart
  - Reset failure counters after proxy is healthy for 5+ minutes (allows transient failure recovery)
  - Skip permanently failed proxies in health monitor for both socket and HTTP pools
- Fix inconsistent debug flag check in tmux.go (`== "1"` changed to `!= ""` to match rest of codebase)

## [0.10.12] - 2026-02-04

### Fixed

- Fix tmux pane showing stale conversation history after session restart (#138)
  - Clear scrollback buffer before respawn to remove old content
  - Invalidate preview cache on restart for immediate refresh
  - Kill old tmux session in fallback restart path to prevent orphans

## [0.10.11] - 2026-02-04

### Added

- Add `mcp_default_scope` config option to control where MCPs are written (#137)
  - Set to `"global"` or `"user"` to stop agent-deck from overwriting `.mcp.json` on restart
  - Affects MCP Manager default tab, CLI attach/detach defaults, and session restart regeneration
  - Defaults to `"local"` (no breaking change)

## [0.10.10] - 2026-02-04

### Added

- Add configurable worktree path templates via `path_template` config option (#135, contributed by @peteski22)
  - Template variables: `{repo-name}`, `{repo-root}`, `{branch}`, `{session-id}`
  - Overrides `default_location` when set; falls back to existing behavior when unset
  - Integrated at all 4 worktree creation points (CLI add, CLI fork, TUI new session, TUI fork)
  - Backported from [njbrake/agent-of-empires](https://github.com/njbrake/agent-of-empires)

## [0.10.9] - 2026-02-03

### Removed

- Remove dead GoReleaser ldflags targeting non-existent `main.version/commit/date` vars
- Remove redundant `make release` target (superseded by `release-local`)
- Remove unused deprecated wrappers `NewStorage()` and `GetStoragePath()`
- Remove unused test helpers file (`internal/ui/test_helpers.go`)
- Remove stale `home.go.bak` backup file

## [0.10.8] - 2026-02-03

### Fixed

- Fix shell dying after tool exit by removing `exec` prefix from all tool commands (#133, contributed by @kurochenko)
  - When Claude, Gemini, OpenCode, Codex, or generic tools exit, users now return to their shell prompt instead of a dead tmux pane
  - Enables workflows where tools run inside wrappers (e.g., nvim) that should survive tool exit

## [0.10.7] - 2026-02-03

### Added

- Add `make release-local` target for local GoReleaser releases (no GitHub Actions dependency)

## [0.10.6] - 2026-02-03

### Fixed

- **TUI freezes with 40+ sessions**: Parallel status polling replaces sequential loop that couldn't complete within 2s tick
  - 10-worker pool via errgroup for concurrent tmux status checks
  - Instance-level RWMutex prevents data races between background worker and TUI rendering
  - Tiered polling skips idle sessions with no activity (10s recheck gate)
  - 3-second timeout on CapturePane/GetWindowActivity prevents hung tmux calls from blocking workers
  - Timeout preserves previous status instead of flashing RED
  - Race detector (`-race`) enabled in tests and CI

## [0.10.5] - 2026-02-03

### Fixed

- **Fix intermittent `zsh: killed` due to memory exhaustion (#128)**: Four memory leaks causing macOS OOM killer (Jetsam) to SIGKILL agent-deck after prolonged use with many sessions:
  - Cap global search content buffer memory at 100MB (configurable via `memory_limit_mb`), evict oldest 25% of entries when exceeded
  - Release all content memory and clear file trackers on index Close()
  - Stop debounce timers on watcher shutdown to prevent goroutine leaks
  - Prune stale analytics/activity caches every 20 seconds (were never cleaned up)
  - Clean up analytics caches on session delete
  - Clear orphaned MCP socket proxy request map entries on client disconnect and MCP failure
  - Prune LogWatcher rate limiters for removed sessions every 20 seconds

## [0.10.4] - 2026-02-03

### Added

- **Prevent nested agent-deck sessions (#127)**: Running `agent-deck` inside a managed tmux session now shows a clear error instead of causing infinite `...` output. Read-only commands (`version`, `help`, `status`, `list`, `session current/show/output`, `mcp list/attached`) still work for debugging

## [0.10.3] - 2026-02-03

### Fixed

- **Global search unusable with large datasets (#125)**: Multiple performance fixes make global search work with multi-GB session data:
  - Remove rate limiter from initial load (was causing 42+ minute "Loading..." on large datasets)
  - Read only first 32KB of files for metadata in balanced tier (was reading entire files, some 800MB+)
  - Early exit from parsing once metadata found (SessionID/CWD/Summary)
  - Parallelize disk search with 8-worker pool (was sequential)
  - Debounced async search on UI thread (250ms debounce + background goroutine)
  - Default `recent_days` to 30 when not set (was 0 = all time)
- **G key didn't open Global Search**: Help bar showed `G Global` but the key actually jumped to the bottom of the list. `G` now opens Global Search (falls back to local search if global search is disabled)

## [0.10.2] - 2026-02-03

### Fixed

- **Global search freezes when typing with many sessions (#125)**: Search ran synchronously on the UI thread, blocking all input while scanning files from disk. Now uses debounced async search (250ms debounce + background goroutine) so the UI stays responsive regardless of data size
- **G key didn't open Global Search**: Help bar showed `G Global` but the key actually jumped to the bottom of the list. `G` now opens Global Search (falls back to local search if global search is disabled)

## [0.10.1] - 2026-02-02

### Fixed

- **GREEN status not detecting Claude 2.1.25+ spinners**: Prompt detector only checked braille spinner chars (`⠋⠙⠹...`) as busy guards, missing the asterisk spinners (`✳✽✶✢`) used since Claude 2.1.25. This caused sessions to show YELLOW instead of GREEN while Claude was actively working
- **Prompt detector missing whimsical word timing patterns**: Only "thinking" and "connecting" were recognized as active processing. Now detects all 90+ whimsical words (e.g., "Hullaballooing", "Clauding") via the universal `…` + `tokens` pattern
- **Spinner check range too narrow**: Only checked last 3 lines for spinner chars, but Claude's UI can push the spinner line 6+ lines from the bottom (tip lines, borders, status bar). Expanded to last 10 lines
- **Acknowledge override on attach**: Attaching to a waiting (yellow) session would briefly acknowledge it, but the background poller immediately reset it back to waiting because the prompt was still visible. Prompt detection now respects the acknowledged state

## [0.10.0] - 2026-02-02

### Changed

- **Group dialog defaults to root mode on grouped sessions**: Pressing `g` while the cursor is on a session inside a group now opens the "Create New Group" dialog in root mode instead of subgroup mode. Tab toggle still switches to subgroup. Group headers still default to subgroup mode. This makes it easier for users with all sessions in groups to create new root-level groups

### Added

- **MCP socket pool resilience docs**: README updated to mention automatic ~3s crash recovery via reconnecting proxy
- **Pattern override documentation**: `config.toml init` now includes documentation for `busy_patterns_extra`, `prompt_patterns_extra`, and `spinner_chars_extra` fields for extending built-in tool detection patterns

## [0.9.2] - 2026-01-31

### Fixed

- **492% CPU usage**: Main TUI process was consuming 5 CPU cores due to reading 100-841MB JSONL files every 2 seconds per Claude session. Now uses tail-read (last 32KB only) with file-size caching to skip unchanged files entirely
- **Duplicate notification sync**: Both foreground TUI tick and background worker were running identical notification sync every 2 seconds, spawning duplicate tmux subprocesses. Removed foreground sync since background worker handles everything
- **Excessive tmux subprocess spawns**: `GetEnvironment()` spawned `tmux show-environment` every 2 seconds per Claude session for session ID lookup. Added 30-second cache since session IDs rarely change
- **Unnecessary idle session polling**: Claude/Gemini/Codex session tracking updates now skip idle sessions where nothing changes

### Added

- Configurable pattern detection system: `ResolvedPatterns` with compiled regexes replaces hardcoded busy/prompt detection, enabling pattern overrides via `config.toml`

## [0.9.1] - 2026-01-31

### Fixed

- **MCP socket proxy 64KB crash**: `bufio.Scanner` default 64KB limit caused socket proxy to crash when MCPs like context7 or firecrawl returned large responses. Increased buffer to 10MB, preventing orphaned MCP processes and permanent "failed" status
- **Faster MCP failure recovery**: Health monitor interval reduced from 10s to 3s for quicker detection and restart of failed proxies
- **Active client disconnect on proxy failure**: When socket proxy dies, all connected clients are now actively closed so reconnecting proxies detect failure immediately instead of hanging

### Added

- **Reconnecting MCP proxy** (`agent-deck mcp-proxy`): New subcommand replaces `nc -U` as the stdio bridge to MCP sockets. Automatically reconnects with exponential backoff when sockets drop, making MCP pool restarts invisible to Claude sessions (~3s recovery)

## [0.9.0] - 2026-01-31

### Added

- **Fork worktree isolation**: Fork dialog (`F` key) now includes an opt-in worktree toggle for git repos. When enabled, the forked session gets its own git worktree directory, isolating Claude Code project state (plan, memory, attachments) between parent and fork (#123)
- Auto-suggested branch name (`fork/<session-name>`) in fork dialog when worktree is enabled
- CLI `session fork` command gains `-w/--worktree <branch>` and `-b/--new-branch` flags for worktree-based forks
- Branch validation in fork dialog using existing git helpers

## [0.8.99] - 2026-01-31

### Fixed

- **Session reorder persistence**: Reordering sessions with Shift+K/J now persists across reloads. Added `Order` field to session instances, normalized on every move, and sorted by Order on load. Legacy sessions (no Order field) preserve their original order via stable sort (#119)

## [0.8.98] - 2026-01-30

### Fixed

- **Claude Code 2.1.25+ busy detection**: Claude Code 2.1.25 removed `"ctrl+c to interrupt"` from the status line, causing all sessions to appear YELLOW/GRAY instead of GREEN while working. Detection now uses the unicode ellipsis (`…`) pattern: active state shows `"✳ Gusting… (35s · ↑ 673 tokens)"`, done state shows `"✻ Worked for 54s"` (no ellipsis)
- Status line token format detection updated to match new `↑`/`↓` arrow format (`(35s · ↑ 673 tokens)`)
- Content normalization updated for asterisk spinner characters (`·✳✽✶✻✢`) to prevent false hash changes

### Changed

- Analytics preview panel now defaults to OFF (opt-in via `show_analytics = true` in config.toml)

### Added

- 6 new whimsical thinking words: `billowing`, `gusting`, `metamorphosing`, `sublimating`, `recombobulating`, `sautéing`
- Word-list-independent spinner detection regex for future-proofing against new Claude Code words

## [0.8.97] - 2026-01-29

### Fixed

- **CLI session ID capture**: `session start`, `session restart`, `session fork`, and `try` now persist Claude session IDs to JSON immediately, enabling fork and resume from CLI-only workflows without the TUI
- Fork pre-check recovery: `session fork` attempts to recover missing session IDs from tmux before failing, fixing sessions started before this fix
- Stale comment in `loadSessionData` corrected to reflect lazy loading behavior

### Added

- `PostStartSync()` method on Instance for synchronous session ID capture after Start/Restart (CLI-only; TUI uses its existing background worker)

## [0.8.96] - 2026-01-28

### Added

- **HTTP Transport Support for MCP Servers**: Native support for HTTP/SSE MCP servers with auto-start capability
- Add `[mcps.X.server]` config block for auto-starting HTTP MCP servers (command, args, env, startup_timeout, health_check)
- Add `mcp server` CLI commands: `start`, `stop`, `status` for managing HTTP MCP servers
- Add transport type indicators in `mcp list`: `[S]`=stdio, `[H]`=http, `[E]`=sse
- Add TUI MCP dialog transport indicators with status: `●`=running, `○`=external, `✗`=stopped
- Add HTTP server pool with health monitoring and automatic restart of failed servers
- External server detection: if URL is already reachable, use it without spawning a new process

### Changed

- MCP dialog now shows transport type and server status for each MCP
- `mcp list` output now includes transport type column

## [0.8.95] - 2026-01-28

### Changed

- **Performance: TUI startup ~3x faster** (6s → 2s for 44 sessions)
- Batch tmux operations: ConfigureStatusBar (5→1 call), EnableMouseMode (6→2 calls) using command chaining
- Lazy loading: defer non-essential tmux configuration until first attach or background tick
- Skip UpdateStatus and session ID sync at load time (use cached status from JSON)

### Added

- Add `ReconnectSessionLazy()` for deferred session configuration
- Add `EnsureConfigured()` method for on-demand tmux setup
- Add `SyncSessionIDsToTmux()` method for on-demand session ID sync
- Background worker gradually configures unconfigured sessions (one per 2s tick)

## [0.8.94] - 2026-01-28

### Added

- Add undo delete (Ctrl+Z) for sessions: press Ctrl+Z after deleting a session to restore it including AI conversation resume. Supports multiple undos in reverse order (stack of up to 10)
- Show ^Z Undo hint in help bar (compact and full modes) when undo stack is non-empty
- Add Ctrl+Z entry to help overlay (? screen)

### Changed

- Update delete confirmation dialog: "This cannot be undone" → "Press Ctrl+Z after deletion to undo"

## [0.8.93] - 2026-01-28

### Fixed

- Fix `g` key unable to create root-level groups when any group exists (#111). Add Tab toggle in the create-group dialog to switch between Root and Subgroup modes
- Fix `n` key handler using display name constant instead of path constant for default group

### Added

- Group DefaultPath tracking: groups now track the most recently accessed session's project path via `updateGroupDefaultPath`

## [0.8.92] - 2026-01-28

### Fixed

- Fix CI test failure in `TestBindUnbindKey` by making default key restore best-effort in `UnbindKey`

## [0.8.91] - 2026-01-28

### Fixed

- Fix TUI cursor not following notification bar session switch after detach (Ctrl+b N during attach now moves cursor to the switched-to session on Ctrl+Q)

## [0.8.90] - 2026-01-28

### Fixed

- Fix quit dialog ("Keep running" / "Shut down") hidden behind splash screen, causing infinite hang on quit with MCP pool
- Fix `isQuitting` flag not reset when canceling quit dialog with Esc
- Add 5s safety timeouts to status worker and log worker waits during shutdown

## [0.8.89] - 2026-01-28

### Fixed

- Fix shutdown hang when quitting with "shut down" MCP pool option (process `Wait()` blocked forever on child-held pipes)
- Set `cmd.Cancel` (SIGTERM) and `cmd.WaitDelay` (3s) on MCP processes for graceful shutdown with escalation
- Add 5s safety timeout to individual proxy `Stop()` and 10s overall timeout to pool `Shutdown()`

## [0.8.88] - 2026-01-28

### Fixed

- Fix stale expanded group state during reload causing cursor jumps when CLI adds a session while TUI is running
- Fix new groups added via CLI appearing collapsed instead of expanded
- Eliminate redundant tree rebuild and viewport sync during reload (performance)

## [0.8.87] - 2026-01-28

### Added

- Add `env` field to custom tool definitions for inline environment variables (closes #101)
- Custom tools from config.toml now appear in the TUI command picker with icons
- CLI `agent-deck add -c <custom-tool>` resolves tool to actual command automatically

### Fixed

- Fix `[worktree] default_location = "subdirectory"` config not being applied (fixes #110)
- Add `--location` CLI flag to override worktree placement per session (`sibling` or `subdirectory`)
- Worktree location now respects config in both CLI and TUI new session dialog

## [0.8.86] - 2026-01-28

### Fixed

- Fix changelog display dropping unrecognized lines (plain text paragraphs now preserved)
- Fix trailing-slash path completion returning directory name instead of listing contents
- Reset path autocomplete state when reopening new session dialog
- Fix double-close on LogWatcher and StorageWatcher (move watcher.Close inside sync.Once)
- Fix log worker shutdown race (replace unused channel with sync.WaitGroup)
- Fix CapturePane TOCTOU race with singleflight deduplication

### Added

- Comprehensive test suite for update package (CompareVersions, ParseChangelog, GetChangesBetweenVersions, FormatChangelogForDisplay)

## [0.8.85] - 2026-01-27

### Fixed

- Clear MCP cache before regeneration to prevent stale reads
- Cursor jump during navigation and view duplication bugs

## [0.8.83] - 2026-01-26

### Fixed

- Resume with empty session ID opens picker instead of random UUID
- Subgroup creation under selected group

### Added

- Fast text copy (`c`) and inter-session transfer (`x`)

## [0.8.79] - 2026-01-26

### Added

- Gemini model selection dialog (`Ctrl+G`)
- Configurable maintenance system with TUI feedback
- Improved status detection accuracy and Gemini prompt caching
- `.env` file sourcing support for sessions (`[shell] env_files`)
- Default dangerous mode for power users

### Fixed

- Sync session IDs to tmux env for cross-project search
- Write headers to Claude config for HTTP MCPs
- OpenCode session detection persistence and "Detecting session..." bug
- Preserve parent path when renaming subgroups

## [0.8.69] - 2026-01-20

### Added

- MCP Manager user scope: attach MCPs to `~/.claude.json` (affects all sessions)
- Three-scope MCP system: LOCAL, GLOBAL, USER
- Session sharing skill (export/import sessions between developers)
- Scrolling support for help overlay on small screens

### Fixed

- Prevent orphaned test sessions
- MCP pool quit confirmation

## [0.8.67] - 2026-01-20

### Added

- Notification bar enabled by default
- Thread-safe key bindings for background sync
- Background worker self-ticking for status updates during `tea.Exec`
- `ctrl+c to interrupt` as primary busy indicator detection
- Debug logging for status transitions

### Changed

- Reduced grace period from 5s to 1.5s for faster startup detection
- Removed 6-second animation minimum; uses status-based detection
- Hook-based polling replaces frequent tick-based detection

## [0.8.65] - 2026-01-19

### Improved

- Notification bar performance and active session detection
- Increased busy indicator check depth from 10 to 20 lines

## [0.6.1] - 2025-12-24

### Changed

- **Replaced Aider with OpenCode** - Full integration of OpenCode (open-source AI coding agent)
  - OpenCode replaces Aider as the default alternative to Claude Code
  - New icon: 🌐 representing OpenCode's open and universal approach
  - Detection patterns for OpenCode's TUI (input box, mode indicators, logo)
  - Updated all documentation, examples, and tests

## [0.1.0] - 2025-12-03

### Added

- **Terminal UI** - Full-featured TUI built with Bubble Tea
  - Session list with hierarchical group organization
  - Live preview pane showing terminal output
  - Fuzzy search with `/` key
  - Keyboard-driven navigation (vim-style `hjkl`)

- **Session Management**
  - Create, rename, delete sessions
  - Attach/detach with `Ctrl+Q`
  - Import existing tmux sessions
  - Reorder sessions within groups

- **Group Organization**
  - Hierarchical folder structure
  - Create nested groups
  - Move sessions between groups
  - Collapsible groups with persistence

- **Intelligent Status Detection**
  - 3-state model: Running (green), Waiting (yellow), Idle (gray)
  - Tool-specific busy indicator detection
  - Prompt detection for Claude Code, Gemini CLI, OpenCode, Codex
  - Content hashing with 2-second activity cooldown
  - Status persistence across restarts

- **CLI Commands**
  - `agent-deck` - Launch TUI
  - `agent-deck add <path>` - Add session from CLI
  - `agent-deck list` - List sessions (table or JSON)
  - `agent-deck remove <id|title>` - Remove session

- **Tool Support**
  - Claude Code - Full status detection
  - Gemini CLI - Activity and prompt detection
  - OpenCode - TUI element detection
  - Codex - Prompt detection
  - Generic shell support

- **tmux Integration**
  - Automatic session creation with unique names
  - Mouse mode enabled by default
  - 50,000 line scrollback buffer
  - PTY attachment with `Ctrl+Q` detach

### Technical

- Built with Go 1.24+
- Bubble Tea TUI framework
- Lip Gloss styling
- Tokyo Night color theme
- Atomic JSON persistence
- Cross-platform: macOS, Linux

[0.1.0]: https://github.com/asheshgoplani/agent-deck/releases/tag/v0.1.0

# Web UI: send from Chat

**Date:** 2026-11-30
**Status:** Draft
**Scope:** `internal/web` (two routes), `internal/web/static/app` (composer), `tests/web`
**Discussion:** #3124 (step 3 of 3)

## Problem

Step 2 ([WEB-PHONE-VIEW-SPEC.md](WEB-PHONE-VIEW-SPEC.md)) shows a session as a
read-only chat. To answer an agent, a user still has to open the Terminal tab
and type into the pane, which is hard on a phone. Step 3 lets the user reply
from Chat.

## Safety rules

- Built on the existing send path. The web routes queue a send in
  `internal/sendqueue`, the outbox behind `agent-deck session send --queue`,
  and start its worker. The handler never types into a pane itself.
- One message is queued at most once. The client makes a `client_id` per
  message, and the server queues it with `sendqueue.EnqueueOnce` under the key
  `web-send:<session id>:<client_id>`. A retried POST returns the record the
  first one queued.
- The web side never retypes, clears the agent's composer or resends on its
  own. The text stays in the web composer until the server answers 202. Only
  the user sends again, with the same `client_id`.
- Delivery is the queue worker's, unchanged. Like `session send --queue`, it
  types the text once and may press Enter again only while that text is still
  in the agent's composer (the attribution gate in `internal/send`). It never
  presses Enter on a draft or suggestion it did not type.
- Sending is opt-in. `[web] chat_send = true` turns it on, separately from
  `[web] mutations_enabled`, which must also be on. Off by default, so a
  server that allows web edits still keeps Chat read-only.
- The routes need the token, and every POST passes the CSRF origin check.
  `--read-only`, `[web] mutations_enabled = false` and `chat_send` off refuse
  a send. Tests cover each of these.
- A web send counts against `[costs.budgets]` like any other send.

## Routes

`POST /api/sessions/{id}/send` with `{"text": "...", "client_id": "..."}`

| Status | When |
|---|---|
| 202 | queued, or already queued under this `client_id`. Body: `send_id`, `client_id`, `state`, `final`, `reason`, `created` and a `warning` when the worker could not start |
| 400 | bad JSON, text with no printable character once the tmux layer strips escape sequences and control characters (`tmux.MessageText`), which would type a bare Enter, text over 32 KiB, `client_id` not 8 to 64 of `[A-Za-z0-9_-]` |
| 401 | missing or wrong token |
| 403 | `--read-only` (`READ_ONLY`), mutations or `chat_send` off (`MUTATIONS_DISABLED`), cross-origin or missing origin with a token (`CROSS_ORIGIN_BLOCKED`) |
| 404 | unknown session |
| 409 | the session is not running and nothing is queued under this `client_id` yet (`SESSION_NOT_RUNNING`), or it has no prompt to type into, the check `session send` makes first (`PROMPT_UNDELIVERABLE`), or it is over an enforced `[costs.budgets]` limit (`BUDGET_EXCEEDED`, with the message `session send` prints, less its `--ignore-budget` hint) |
| 429 | the mutation rate limit, or 5 web sends to this session are not final yet (`RATE_LIMITED`) |

The record matches `session send --queue`: sender `web`, the default 30 minute
retry budget and `require_input_prompt`. It does not set `ignore_budget`, so
the queue worker checks the budget again before it types a send that waited,
as it does for `session send --queue`.

A POST with a `client_id` already used for this session returns the record
queued first, unchanged, even if the text differs. Nothing new is queued. The
composer ties a `client_id` to its text and makes a new one when the text
changes.

`GET /api/sessions/{id}/send-status` answers `{"sends": [...]}`, oldest first:
every unfinished web send of the session and its last 20 finished ones. Sends
from the CLI or a conductor are left out, so the composer never shows their
text. It checks the session exists with one lookup and does not load every
session. Each has `send_id`, `client_id`, `sender`, `state`, `final`,
`settled`, `message`, `reason`, `created_at`, `updated_at`, `landed_row_id`
and `landed_at`. Like `session send-status`, a read that finds an unfinished
send starts the session's worker again, at most once per 10 seconds per
session, and never on a read-only server, with mutations off or with
`chat_send` off. A POST that starts the worker counts as that start, so the
first status read after a send does not start it a second time.

Both routes resolve the profile from the storage the server opened. Remote
sessions are not handled here.

## Composer

A text box and Send button under the chat, for local sessions while
`GET /api/settings` reports `chatSend` (`chat_send` on, mutations on, not
read-only). Enter sends on a desktop and Shift+Enter adds a newline. On a touch
screen Enter adds a newline and the button sends. Unfinished and failed sends
show below the transcript and are polled from `send-status` while one is
unfinished. A landed send shows "Delivered" until its row reaches the
timeline. A send that drops out of `send-status` shows "Status unknown" and is
no longer polled. A failed one stays, with its reason, until the page reloads.
A read-only server hides the composer.

## PRs

| # | PR | Contents |
|---|---|---|
| 1 | Send from Chat, local | the two routes, the composer, pending and failed rows, this spec |
| 2 | Codex approval card | over the existing `session approve` path and the Codex prompt parser in `internal/send` |
| 3 | Claude approval and survey card | from the installed hooks, confirmed against the pane before any key |
| 4 | Remote send | over the SSH runner |

Each PR comes with Go tests for its routes, vitest units and Playwright e2e.

## Out of scope

- Drafts, taking over a draft typed in the desktop terminal, dismissing
  failed sends, attachments.

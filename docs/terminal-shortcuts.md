# Terminal shortcuts and gotchas

This page documents keyboard shortcuts that interact with agent-deck's
tmux-backed session model — and the small set of platform / terminal
quirks that can surprise users.

## Text selection and copying

**Why dragging doesn't select text.** The agent-deck TUI starts with mouse
reporting enabled (`tea.WithMouseCellMotion`, mouse mode 1002), so button
presses, releases and drag motion are delivered to the application as escape
sequences. That is what powers click-to-select a row, double-click to attach,
wheel scrolling and dragging the preview divider — and it is also why your
terminal never interprets a drag as a selection gesture. This is expected
behavior, not a bug.

There are two ways around it.

**1. Bypass mouse reporting at the terminal level:**

| Keystroke | Where |
| --------- | ----- |
| `Shift`+drag | Most Linux terminals, Windows Terminal, WSL2 |
| `Option`+drag | iTerm2 |

**2. Use the built-in copy keys**, which go through the system clipboard with an
OSC 52 fallback so they also work over SSH:

| Key | Copies |
| --- | ------ |
| `c` | Last AI response |
| `B` | Session info — repo / path / branch |
| `V` | Current visible terminal pane, links included |
| `Y` | A fenced code block from output (picker when there are several) |

`c`, `B` and `V` are rebindable under `[hotkeys]` as `copy_output`, `copy_info`
and `copy_pane`; `Y` is fixed. `C` opens the context inspector (copy info moved
from `C` to `B`).

If your terminal has no selection bypass, you can disable tmux mouse mode for
new and reconnected sessions — this trades away tmux scrolling, pane resizing
and mouse copy mode:

```toml
[tmux]
mouse = false
```

Note that this applies to **attached sessions only**. The agent-deck list view
keeps its own mouse capture either way, so `Shift`+drag and the copy keys remain
the route there.

## Remove sessions from the list, and quick open

These keys work on the session list and are fixed (not under `[hotkeys]`):

| Key | What happens |
| --- | ------------ |
| `X` | Remove the selected session from the list, after a confirm. Only for a stopped or errored session; nothing is killed and no files or worktrees are deleted. On any other session a footer line points to `d` (delete). |
| `Ctrl+X` | Remove every errored session from the list, after a confirm that says how many. |
| `z` | Quick open: pick a recent directory (recents, group defaults and zoxide) and start a session there. |

Press `?` for help, then `Tab` for all keys. From either view, press `/` to
search all shortcuts by key or description. Try `move session` to find `K` and
`J`. Press `Enter` to scroll results with `j` and `k`, or `Esc` to return to
your previous spot in help.

## Detach from an attached session

| Keystroke | What happens |
| --------- | ------------ |
| `Ctrl-Q`  | Detach from the currently attached agent-deck session and return to the agent-deck TUI. |

`Ctrl-Q` is agent-deck's wrapper for tmux's session-detach binding. It
works in every terminal emulator we ship support for (iTerm2, Terminal.app,
Alacritty, Ghostty, gnome-terminal, kitty, WezTerm, the Linux console).

## Switch sessions without detaching

Cycle between sessions while staying attached — no detach-then-reattach
round trip through the list.

> **Opt-in — unbound by default.** Switching *while attached* requires
> intercepting a control byte in the attach loop **before the attached
> program sees it**, so the chord is taken from whatever runs inside the
> session. There is no control byte that's safe to steal from every tool:
> the previously-suggested `Ctrl-S` is Claude Code's "stash prompt" key and
> the terminal XOFF flow-control freeze. The switcher therefore ships
> **disabled**. Enable it by binding a `ctrl+<letter>` chord your attached
> tools don't use:
>
> ```toml
> [hotkeys]
> switch_session = "ctrl+s"   # pick a key free in your inner tools
> ```
>
> The examples below assume you've bound `Ctrl-S`.

| Keystroke | What happens |
| --------- | ------------ |
| `Ctrl-S` | Open the session switcher, pre-highlighted on the session you're currently in. |

With the switcher open from the overview or a full-screen attachment:

- **`Ctrl-S`** again — cycle **forward** (the first step lands on the
  most-recently-used *other* session); **`Ctrl-A`** — cycle **backward**.
  Once you've cycled at least once this way, the switcher **auto-attaches
  ~1 second after you stop** (the closest we can get to "switch when you
  let go of the key"; see below). Holding the key down advances a step and
  then stops — it does not spin through the list.
- **`Up` / `Down`** — browse without auto-committing. Touching an arrow
  cancels the pending auto-commit, so you stay put until you press Enter.
- **`Enter`** — attach to the highlight immediately.
- **`Esc`** — when you opened the switcher *while attached*, re-attach to
  the session you came from (you meant to switch, not to leave). When you
  opened it from the overview, it just closes.
- **`Ctrl-Q`** (the detach key) — leave the switcher *and* the session,
  dropping you in the overview.

The same `Ctrl-S` also works **from the overview list** — it opens the
switcher pre-highlighted on the session under the cursor, so you can hop
to a recent session without scrolling the grouped list.

> The switcher currently lists **local sessions only**. Remote (SSH) sessions
> use a separate attach path and aren't yet included in the picker.

A single `Ctrl-S` just opens the switcher (highlighting the session you're
already in, so an immediate `Enter` is a no-op) and waits — it only starts
the auto-attach countdown once you actually cycle inside it, so an
accidental press never yanks you away.

### Embedded layout

When pressed in a focused embedded local pane, the configured switcher chord
opens the local-session picker and reveals the sidebar. Cycling changes the highlight,
but there is no automatic idle commit. Press `Enter` to attach to the highlight.
Press `Esc` to return to the originating session. `Ctrl-Q` returns to the
overview. A picker opened from the overview or a full-screen attachment keeps
the timed behavior described above.

The explicit choice keeps queued input from being redirected by a timer. The
switcher remains unbound by default, and remote sessions do not intercept its
chord. Changing the embedded-layout setting takes effect at the next launch.

**Why a `ctrl+<letter>` chord and not `Ctrl-Tab` / `Ctrl-Shift-Tab`?**
Those chords only produce a distinct keystroke on terminals running an
enhanced keyboard protocol (kitty / Ghostty / WezTerm / foot), and not
reliably through an attach — everywhere else `Ctrl-Tab` is indistinguishable
from a plain `Tab`. A `ctrl+<letter>` byte is the only portable trigger.

**Why is it opt-in, and why not a built-in default key?** Because the
trigger is only useful if the attach loop grabs it *before* forwarding to
the attached program — which means that program never receives the byte.
Every `ctrl+<letter>` already means something to some tool: `Ctrl-S` is
Claude Code's "stash prompt" (and XON/XOFF flow-control), readline binds
`Ctrl-A`/`Ctrl-E`/`Ctrl-W`, and so on. There is no globally-safe choice, so
the switcher ships unbound and you pick a key that's free in the tools you
actually attach to.

**Why does the overview/full-screen picker auto-commit instead of switching on key release?**
Terminals don't deliver key-*release* events without an enhanced
keyboard protocol that isn't available here, so "switch the moment you
release Ctrl" can't be detected. The idle auto-commit (~1s) approximates
it: tap to cycle, stop, and it lands. Press `Enter` to commit instantly
or `Esc` to back out.

The trigger is configured under `[hotkeys]` as `switch_session` (must be a
`ctrl+<letter>` chord); it is unbound by default and never overrides the
detach key.

## Switch harness from inside an attached session

Switching a session's harness (`Shift+P` in the overview) hands its
conversation to a fresh session of another agent. While you are attached to a
session, full-screen or in the focused embedded pane, an opt-in shortcut opens
the same Edit Session dialog without detaching first. It is **unbound by
default**, because the chord has to be intercepted before the attached program
sees it:

```toml
[hotkeys]
switch_harness = "ctrl+]"   # aliases: handoff, context_handoff, switch_context
```

The value must be a portable `ctrl+<letter>` chord or `ctrl+]`. It never
overrides the detach key or the `switch_session` key; if the configured chord
collides with either, it is ignored. It also takes precedence over the
scrollback control-byte trigger if those collide. Pick a chord your inner
tools leave free: the byte is intercepted by agent-deck's attach loop and is
not forwarded to the session. `ctrl+i`, `ctrl+m`, `ctrl+g` and `ctrl+q` are
always ignored (Tab, Enter, the embedded pane's sidebar signal and its detach
key), and `ctrl+h` is the byte many terminals send for (Ctrl+)Backspace. The
help overlay (`?`) lists the shortcut only when it takes effect.

The shortcut works only while a session is attached or focused. In the overview
the same key keeps its usual meaning there; use `Shift+P` for the selected row.

When triggered, agent-deck returns to the dashboard and opens Edit Session
for the session that was focused, ready to pick the destination harness.
In an embedded remote pane the chord opens the remote Edit Session dialog and
runs the switch on the remote host. Full-screen remote attaches do not
intercept the chord locally: use `Shift+P` on the remote row in the overview
(or run the TUI on the remote host) to switch a remote session's harness on
its own host.

## Jump to a recently used session

The switcher above is one way to hop across the tree without scrolling;
these two are faster for the common case of bouncing between a couple of
sessions and don't open any overlay. Both are backed by the same persisted
`last_accessed` column the switcher's MRU ordering uses, so the order
survives a restart — see `agent-deck session recent` below for the CLI view
of the same data.

| Key | What happens |
| --- | ------------ |
| `` ` `` | **Alternate-session toggle.** Swap straight to the session you were on immediately before this one — vim's `Ctrl-^` for sessions. Press it again and you're back where you started. |
| `Alt-Left` | **MRU walk back.** Step to the previous session in visit order. |
| `Alt-Right` | **MRU walk forward.** Step to the next session in visit order (redo). |

Both cross group boundaries, like the switcher does. A burst of `Alt-Left`/
`Alt-Right` holds the walk order stable instead of reshuffling after every
hop — only a genuinely new selection (an ordinary `Enter`, or the alternate
toggle) advances the ring. Rebind them under `[hotkeys]` as `alt_session`,
`mru_back` and `mru_forward` if they collide with your terminal.

Unlike `switch_session`, these three work from the session list only — they
are not intercepted inside an attach loop, so pressing them while attached
to a session sends the keystroke to whatever is running inside that
session instead.

### `agent-deck session recent`

The CLI counterpart, useful for scripting or checking the ordering agent-deck
will walk without opening the TUI:

```console
$ agent-deck session recent
2026-08-23 07:21:34  FP-Agent-Desk                  a1b2c3d4
2026-08-23 07:20:19  Gog-Secure                      e5f6a7b8
2026-08-23 07:19:54  FP-Max-Memory                   c9d0e1f2

$ agent-deck session recent --json --limit 5
```

## Known terminal gotchas

### iTerm2 tabs disconnect on `Ctrl-Q` (expected)

When agent-deck is attached to a session inside an iTerm2 tab and you
press `Ctrl-Q`, iTerm2 itself receives the keystroke first. iTerm2's
default key map binds `Ctrl-Q` to "soft-quit / close window," which
tears down the SSH tunnel and the visible agent-deck panes along with
it. This is intentional iTerm2 behavior, not an agent-deck bug — the
keystroke is consumed by the terminal before reaching tmux.

Workarounds, in order of preference:

1. **Use the agent-deck TUI's own back-out keys** (`q` from a session
   list view, `Esc` from most overlays) instead of `Ctrl-Q` when inside
   iTerm2. They go through the TUI's bubbletea event loop, never
   through tmux's detach binding, and never reach iTerm2's hotkey
   handler.
2. **Remap iTerm2's `Ctrl-Q`**: open iTerm2 → Preferences → Keys → Key
   Bindings, find `^Q`, and either delete the binding or change it to
   "Send Escape Sequence" with no payload. After that `Ctrl-Q` flows
   through to tmux exactly like every other terminal.
3. **Attach via the macOS Terminal.app or a different terminal** for
   workflows that rely heavily on `Ctrl-Q`. Terminal.app does not bind
   the keystroke by default.

This is the same class of conflict as macOS's system `Cmd-Q` (force-
quit) — a terminal-level binding wins against any program running
inside the terminal. Tracked at GitHub #1112 (bug 4). No code change
ships in agent-deck for this case; the documentation here is the fix.

### `Ctrl-Q` inside an outer tmux

If you've launched `agent-deck` inside an outer tmux instance and that
outer tmux's prefix is `Ctrl-Q`, the detach is consumed by the outer
tmux instead of the agent-deck-owned tmux. Pick a non-default prefix
for your outer tmux (`Ctrl-A` and `Ctrl-B` are the conventional
choices) to keep `Ctrl-Q` reserved for agent-deck's detach.

## Related references

- `internal/tmux/pty.go` — the agent-deck-side intercept for `Ctrl-Q`
  and the session-switch keys across keyboard-encoding modes (raw bytes,
  xterm, kitty).
- `internal/ui/session_switcher.go` — the in-attach switcher overlay.
- GitHub #356, #357 — earlier hardening of `Ctrl-Q` detection across
  encodings.
- GitHub #1112 — the cluster of remote / direct-type bugs that
  motivated this page; this entry covers sub-issue 4 (Ctrl-Q in iTerm
  tabs).

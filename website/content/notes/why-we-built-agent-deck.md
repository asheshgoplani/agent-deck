---
title: "Why we built Agent Deck (and what a conductor actually is)"
date: 2026-12-03
tag: "Story & architecture"
summary: "Started on 3 December 2025 with too many terminal tabs open. One year, 4,700+ commits, and 200+ contributors later — why we stayed tmux-native, and what a conductor actually does."
subtitle: "From too many terminal tabs on 3 December 2025 to a self-hosted session manager with supervisor agents."
description: "Why we built Agent Deck as a tmux-native, multi-harness agent session manager — and what a conductor agent actually does."
source: "website/content/notes/why-we-built-agent-deck.md"
---

On 3 December 2025, I had too many coding agents open at once: Claude Code in one terminal, Gemini CLI in another, Codex in a third, spread across several repositories. None of them were broken, yet half my afternoon went to clicking through tabs trying to remember which agent had finished, which one was stuck on a permission prompt, and which one was still thinking.

So I wrote a small Go binary on top of tmux. The first commit was called *"Initial release: Terminal session manager for AI coding agents."* Every agent lived in its own tmux session. One list showed all of them, with three tiny marks that are still the logo today: `●` running, `◐` waiting on you, `○` idle.

## Growing one real itch at a time

We didn't start with a grand "agentic development environment" manifesto. Every major piece landed because something annoyed us while using the tool daily:

- **Conversation forking** (December 2025): when an agent was halfway down a good path and we wanted to test a riskier idea without throwing away the context.
- **Git worktrees** (January 2026): because two agents editing the same checkout will happily step on each other's uncommitted diffs.
- **Conductors** (February 2026): because watching eight agents yourself defeats the point of running eight agents.
- **A built-in web UI and SSH remotes** (February 2026): because half the sessions lived on a Linux box under a desk, and checking in from a browser or phone shouldn't require a cloud account or a third-party relay.
- **Docker sandboxes, cost tracking, and 15 built-in harnesses** (spring through autumn 2026): because no single model or CLI wins every job, and switching between Claude Code, Codex, Gemini CLI, OpenCode, Pi, Kimi, Antigravity, and Hermes should feel like pressing `Enter`, not learning five different wrappers.

One year later, the repo has crossed 4,700 commits, 400+ releases, and more than 200 contributors. It is still a single Go binary, still MIT licensed, and still honestly labeled a research preview.

## So what is a conductor, actually?

People hear "conductor" and picture either a fragile YAML workflow engine or a sci-fi autonomous swarm. In Agent Deck, it is much simpler — and much more boring in the best way.

A **conductor** is just a long-running coding-agent session (Claude Code, Codex, Hermes, or Pi) pinned inside its own tmux session (`conductor-<name>`), with four plain files in its folder:

```text
~/.local/share/agent-deck/conductor/<name>/
  CLAUDE.md      # (or AGENTS.md) its standing instructions
  POLICY.md      # what it may answer on its own vs. escalate with NEED:
  state.json     # working memory that survives context compaction
  task-log.md    # running log of what happened
```

Here is the loop:

```text
  worker sessions (claude / codex / gemini / opencode / ...)
         │
         ▼  status transitions + stop-hook inbox records
   notify-daemon ──► conductor tmux session
                          ▲           │
        heartbeat timer ──┘           ▼ (only on NEED: escalation)
      (systemd / launchd)     Telegram / Slack / Discord / Mattermost
```

1. **You give the conductor a job** — from the terminal or from your phone over Telegram, Slack, Discord, or Mattermost.
2. **It launches or watches child sessions** across your local machine or SSH remotes using the same `agent-deck` CLI you use (`launch`, `session send`, `session output`).
3. **It absorbs the noise.** When a worker finishes, hits an error, or waits for input, `notify-daemon` nudges the conductor and writes the completion to its inbox. Routine status stays local; if a worker needs a real human decision — say, approving a destructive command or resolving an ambiguous requirement — the conductor escalates with `NEED:` straight to your chat app.
4. **If it dies or compacts, it picks back up.** Because it lives in tmux and keeps its state on disk, a restart doesn't wipe out what it was supervising.

Think of it like an air-traffic controller for your coding agents, except the planes are Claude and Codex asking whether they can run `docker compose up -d redis`.

## Why we didn't turn it into a cloud platform

The coding-agent space got crowded fast in 2026. Several great tools went the desktop-IDE or hosted-cloud-factory route. That works well if you want a new editor and a hosted runtime.

We wanted something different:

- **Your harnesses, untouched.** Bring your own subscriptions, API keys, MCP servers, and skills.
- **Your hardware, your security boundary.** `agent-deck web` binds to `127.0.0.1` by default. If you want phone access, you put it behind your own Tailscale tailnet, SSH tunnel, or reverse proxy. Telemetry is opt-in and off by default.
- **Terminal-first durability.** If the TUI or browser disconnects, tmux keeps every agent alive.

We are building native Mac and Android apps ([early access](/early-access/)) for people who want a faster native client on top of the same self-hosted setup, while keeping the core TUI, CLI, web UI, and conductor architecture open under MIT.

## Try it in 30 seconds

If you already have tmux and at least one coding agent CLI installed:

```bash
curl -fsSL https://raw.githubusercontent.com/asheshgoplani/agent-deck/main/install.sh | bash
cd ~/code/your-repo
agent-deck launch . -c claude
agent-deck
```

Then read the [Quick start guide](/guide/quick-start/) or jump straight into [Conductors and watchers](/guide/conductor/). If something breaks — remember, research preview — open an issue or say hello on [Discord](https://discord.gg/e4xSs6NBN8).

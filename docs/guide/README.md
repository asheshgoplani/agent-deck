# Agent Deck guide

[Back to the README](../../README.md)

**Agent session manager**

**Run all your coding agents side by side, on your own machines.** Running Claude Code on ten projects, OpenCode on five more, Codex or Gemini CLI in the background? One terminal shows every session — running, waiting, or idle — and one keystroke switches between them. Groups, search, forking, git worktrees, cost tracking, and a [conductor](conductor.md) that reports to your chat app keep a whole fleet manageable.

**Demo video:** [a short tour of the deck](https://github.com/user-attachments/assets/e4f55917-435c-45ba-92cc-89737d0d1401) (recorded on an older version; the screenshots in the README are current).

## Documentation

**Onboarding** — five-minute walkthroughs for new users:

| Guide | What's Inside |
|-------|---------------|
| [Conductor](../../docs/conductor/) | Local quickstart, architecture, state files, lifecycle, remote channels, gotchas |
| [Watcher Setup](../../docs/WATCHER-SETUP.md) | Give your fleet ears: GitHub / Gmail / ntfy / Slack / calendar event forwarding |
| [Connect an assistant](../../docs/assistants/README.md) | Let an outside assistant (Hermes, OpenClaw, a Slack or Telegram bot, any MCP or HTTP client) see your sessions with one scoped token |

**User guides** — reference material for going deeper:

| Guide | What's Inside |
|-------|---------------|
| [Skills](../../documentation/SKILLS.md) | User-level vs pool skills, authoring, attach/detach, when to use which tier |
| [Watchdog](../../documentation/WATCHDOG.md) | Optional Python daemon that auto-restarts critical sessions and nudges stuck children |
| [Watchers](../../documentation/WATCHERS.md) | Event-forwarding framework: doorbell model, built-in adapters, custom watchers, gotchas |
| [Securing your setup](security.md) | Web tokens, Tailscale and proxies, remotes and SSH, chat bridges, file modes, updates, hooks and MCP, untrusted repos |
| [Plug in any machine](../../docs/PLUG-IN-ANY-MACHINE.md) | Sandbox providers: make a fresh machine (Docker, your VMs) per session, the JSON contract, security |

**References** — drill into specifics:

| Guide | What's Inside |
|-------|---------------|
| [CLI Reference](../../skills/agent-deck/references/cli-reference.md) | Commands, flags, scripting examples |
| [Configuration](../../skills/agent-deck/references/config-reference.md) | config.toml, MCP setup, custom tools, socket pool, skills registry paths, docker |
| [Passing secrets to sessions](secrets.md) | `agent-deck secret set`, `env = { KEY = "secret:NAME" }`, where values are stored, what it protects |
| [Docker Sandbox](../../skills/agent-deck/references/sandbox.md) | Containers, overlays, custom images, troubleshooting |
| [TUI Reference](../../skills/agent-deck/references/tui-reference.md) | Keyboard shortcuts, status indicators, navigation |
| [Troubleshooting](../../skills/agent-deck/references/troubleshooting.md) | Common issues, debugging, recovery, uninstalling |
| [Capability Checklist](../../docs/verification/README.md) | User-level verification matrix: every capability exercised against the real binary, per surface |
| [Observability](observability.md) | `agent-deck stats`: what every session is doing, tokens, cost, limits, time in state, PR links and errors, host security signals; what each harness reports; retention; `/api/stats`; privacy ([flags and JSON schema](../reference/stats.md)) |
| [Fleet view](../reference/obs-fleet.md) | `agent-deck stats collect` (scrubbed per-box snapshot, privacy classes, timer examples) and `stats --fleet` (every box merged, freshness, unsafe first) |
| [Security signals](../reference/obs-security-signals.md) | Metadata-only host security signals (SSH logins, authorized keys, listening ports, secret file modes): sources per OS, severity, privacy |
| [Performance](../../docs/performance.md) | How fast each operation is, targets, how it is measured, `agent-deck perf` |
| [Architecture Diagrams](../../docs/conductor/assets/) | D2 sources + rendered SVGs for the conductor, channels and fleet diagrams (session lifecycle: [docs/diagrams/](../../docs/diagrams/)) |

Additional resources:
- [CONTRIBUTING.md](../../CONTRIBUTING.md) — how to contribute; [Architecture](../../docs/architecture.md) — where the code lives; [AGENTS.md](../../AGENTS.md) — contributing with an agent
- [CHANGELOG.md](../../CHANGELOG.md) — release history
- [llms-full.txt](../../llms-full.txt) — full context for LLMs

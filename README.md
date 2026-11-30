<div align="center">

<img src="site/logo.svg" alt="Agent Deck logo" width="96">

# Agent Deck

**One terminal for all your AI coding agents. See which ones are working, which are waiting for you, and which are done.**

[![Latest Release](https://img.shields.io/github/v/release/asheshgoplani/agent-deck?style=flat-square&color=e0af68)](https://github.com/asheshgoplani/agent-deck/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-9ece6a?style=flat-square)](LICENSE)
[![Platform](https://img.shields.io/badge/macOS%20%7C%20Linux%20%7C%20WSL-7aa2f7?style=flat-square)](docs/guide/install.md)

[Install](#install) · [Quick start](#quick-start) · [Docs](#docs) · [Changelog](CHANGELOG.md) · [Discord](https://discord.gg/e4xSs6NBN8)

</div>

<p align="center">
  <img src="docs/images/readme/tui.png" alt="The Agent Deck terminal UI: nine demo sessions in three groups, each with its agent and a running, waiting or idle status, and a live preview of the selected session" width="900">
</p>

Agent Deck runs Claude Code, Codex, Gemini CLI, Antigravity CLI, OpenCode, Kimi Code, Pi and other coding agents side by side, each in its own tmux session, and shows them in one list. It is a single Go binary with a terminal UI, a CLI and a web UI.

## Why not just tmux?

- **Live status for every session.** Running, waiting for you, idle or error, read from the agent's hooks where it has them and from the terminal otherwise.
- **Many agents, one list.** Claude Code, Codex, Gemini CLI, Antigravity CLI, OpenCode, Cursor Agent, Copilot CLI, Kimi Code, Pi and more are built in; add any other CLI as a custom tool.
- **Other machines over SSH.** `agent-deck remote add` registers a host, and its sessions show up next to your local ones.
- **Web and phone.** `agent-deck web` serves the same sessions in a browser, with a live terminal and a phone layout.
- **A conductor that pings you.** A long-running agent watches your other sessions and reports through Telegram, Slack, Discord or Mattermost.
- **Worktrees, MCP servers and skills per session.** Start a session on its own git branch, and attach MCP servers and skills from a picker.

<p align="center">
  <img src="docs/images/readme/web.png" alt="The web UI: the session list on the left and a waiting Claude Code session's live terminal showing a permission prompt" width="640">
  &nbsp;
  <img src="docs/images/readme/phone.png" alt="The phone layout: sessions grouped by project, each marked running or waiting for you" width="180">
</p>

## Install

Works on macOS, Linux and Windows (WSL). Needs tmux; the script offers to install it.

```bash
curl -fsSL https://raw.githubusercontent.com/asheshgoplani/agent-deck/main/install.sh | bash
```

Or with Homebrew:

```bash
brew install asheshgoplani/tap/agent-deck
```

Or with Go: `go install github.com/asheshgoplani/agent-deck/cmd/agent-deck@latest`

Agent Deck updates itself: by default the terminal UI installs a new release when one is out. Homebrew installs update with `brew upgrade`. Details, uninstall and shell completion: [Install and update](docs/guide/install.md).

## Quick start

```bash
cd ~/code/my-project              # any project folder
agent-deck launch . -c claude     # start a Claude Code session here (or -c codex, -c gemini, ...)
agent-deck                        # open the deck: pick a session, press Enter
```

Inside the deck: `Enter` attaches, `Ctrl+Q` detaches, `n` starts a new session, `/` searches, `?` opens help (`Tab` there lists every key). `Alt+W` gives a short tour, `Alt+N` shows what is new.

To use it from a browser or a phone, run `agent-deck web` and open `http://127.0.0.1:8420`. More: [Quick start and keys](docs/guide/quick-start.md), [Remote machines and the web UI](docs/guide/remote-and-web.md).

## Research preview: you secure your setup

Agent Deck is a research preview, provided as is under the [MIT License](LICENSE). It runs your agents with your permissions on your machines. You are responsible for securing your own environment: the web UI's tokens, anything you expose through Tailscale, Funnel or a reverse proxy, the SSH hosts you add as remotes, and the bot tokens a conductor uses. Read [Security](docs/guide/security.md) before you open the web UI beyond `127.0.0.1`. To report a vulnerability, follow [SECURITY.md](SECURITY.md).

## Docs

- [Guide index](docs/guide/README.md): every guide and reference in one list
- [Sessions, groups and config](docs/guide/sessions.md): MCP and skills managers, groups, search, forking, archive
- [Worktrees and sandboxes](docs/guide/worktrees.md): git worktrees, Docker sandbox
- [Conductor and watchers](docs/guide/conductor.md): run a fleet from your phone
- [Tools, costs and quotas](docs/guide/tools.md): supported agents, custom tools, cost dashboard
- [Connect an assistant](docs/assistants/README.md): let Hermes, OpenClaw, Claude, ChatGPT or a bot see your sessions with a read-only token
- [FAQ](docs/guide/faq.md) · [CLI reference](skills/agent-deck/references/cli-reference.md) · [Config reference](skills/agent-deck/references/config-reference.md) · [Troubleshooting](skills/agent-deck/references/troubleshooting.md)

## Feedback and contributing

- Questions and ideas: [Discord](https://discord.gg/e4xSs6NBN8) or [Discussions](https://github.com/asheshgoplani/agent-deck/discussions). General feedback goes to the [Feedback Hub](https://github.com/asheshgoplani/agent-deck/discussions/600); `agent-deck feedback` posts there for you after showing you the text.
- Bugs: `agent-deck feedback bug`, or `Z` in the deck, or the [issue form](https://github.com/asheshgoplani/agent-deck/issues/new/choose).
- Contributing: [CONTRIBUTING.md](CONTRIBUTING.md) and [Contributing and development](docs/guide/contributing.md). Thanks to everyone who has sent a fix; many releases ship community PRs.

## License

MIT, see [LICENSE](LICENSE). Built with [Bubble Tea](https://github.com/charmbracelet/bubbletea) and [tmux](https://github.com/tmux/tmux).

[![Star History Chart](https://api.star-history.com/svg?repos=asheshgoplani/agent-deck&type=Date)](https://star-history.com/#asheshgoplani/agent-deck&Date)

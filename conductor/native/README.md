# Disposable native conductor rehearsal

This is a Linux integration fixture for a new `channel-test` profile. The public session ID comes from Agent Deck setup. The private supervisor checks it against the Go registry before each handoff and turn. The bridge ledger owns the active harness and epoch. The registered session stays stopped in the ordinary UI. Do not start it there.

Each native conversation handles one prompt. The supervisor recreates the conversation from confirmed DM pairs and validates an isolated challenge before releasing queued messages. Claude runs interactively in a PTY. Codex and Antigravity return structured streams. The proof accepts only the expected final result on the exclusive launch stream. An incomplete attempt with no saved answer stays held. A saved answer can settle only the original ticket.

## Operator requirements

Use an isolated test machine and synthetic messages. Model calls use actual quota. Rootless Docker runs a pinned Ubuntu image with read-only mounts, no gateway state and an ephemeral home. The trusted CLIs can read their own authorization and reach the network. The test assumes a trusted operator, OS, container runtime, image and CLI binaries. Do not expose the control socket or the worker home to other programs. A private profile alone cannot protect against other processes under the same UID.

Provide a trusted launcher outside the repository. It must create a fresh absolute 0700 HOME, set umask 077, clear inherited environment, create `HOME/keys` privately and install three single-link 0400 test authorization files named `claude`, `codex` and `agy`. Use the native CLI files for the paths in `workers.AUTH`. Clean up the copies on exit. Never put a Discord token there.

Build `./cmd/agent-deck` as `channel-deck` and `./conductor/channel-lab` as `channel-lab` under a private absolute base directory outside the checkout. Supply a local faster-whisper model in `speech-model/` and an Ogg Opus recording starting with “Hello” in `fixture.ogg`. Supply Python 3.11+ with toml, discord.py, pytest, Pillow, av and faster-whisper. Pre-pull the image pinned in `workers.py`.

The launcher should set `XDG_CONFIG_HOME=$HOME/config`, `XDG_DATA_HOME=$HOME/data`, `TMUX_TMPDIR=$HOME`, `AGENTDECK_PROFILE=channel-test`, `AGENTDECK_CHANNEL_LAB=$HOME/control`, `AGENTDECK_SKIP_UPDATE_CHECK=1` and a trusted PATH. Set `CLAUDE_BIN`, `AGY_BIN` and `CODEX_BIN` to the canonical native executables. Use a short HOME path for the Unix socket. Run the following in that isolated environment.

```sh
python -I -B -u conductor/native/proof.py "$BASE" --full
```

Omit `--full` for the four-DM check. Use `--interactive` for local `dm TEXT`, `switch agy`, `switch codex`, `switch claude`, `child`, `status` and `quit`. The provider is simulated in all three modes. The full test uses a real 45-second clock and checks latency separately from receipt identity. A slow model can overrun a test slot.

The optional `--live /absolute/path/to/file` uses only a dedicated personal Discord application named **Deck Switch Lab**. Supply an owner-only 0600 token file and follow the four terminal cues in the application owner's DM. This path sends real replies. Never reuse production applications. An uncertain post is held for reconciliation. The test does not certify provider replay windows, migrate existing owners, supervise unattended work or install host services.

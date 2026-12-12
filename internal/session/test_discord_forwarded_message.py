#!/usr/bin/env python3
"""
Unit tests for forwarded Discord messages (message_snapshots) in conductor_bridge.py.

Discord delivers forwarded messages with an empty outer `message.content` and the
forwarded payload inside `message.message_snapshots` (either discord.py's
MessageSnapshot objects with `.content`/`.attachments` or raw/wrapped
`message_snapshots[].message.{content,attachments}` payloads).
"""

import asyncio
import importlib.util
import os
import sys
import tempfile
import types
import unittest
from pathlib import Path
from unittest import mock

BRIDGE_PATH = Path(__file__).with_name("conductor_bridge.py")


def _install_stubs():
    """Install minimal discord.py and toml stubs so conductor_bridge.py loads
    without optional third-party packages or network access."""
    sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))

    class _Intents:
        message_content = False

        @classmethod
        def default(cls):
            return cls()

    class _Client:
        def __init__(self, intents=None):
            self.intents = intents
            self.user = types.SimpleNamespace(id=100)
            self.events = {}

        def event(self, coro):
            self.events[coro.__name__] = coro
            return coro

    class _CommandTree:
        def __init__(self, client):
            self.client = client

        def command(self, **kwargs):
            return lambda fn: fn

        def copy_global_to(self, guild=None):
            pass

        async def sync(self, guild=None):
            pass

    class _Message:
        pass

    discord = types.ModuleType("discord")
    discord.Intents = _Intents
    discord.Client = _Client
    discord.Object = lambda id: types.SimpleNamespace(id=id)
    discord.Message = _Message
    discord.Interaction = object
    discord.File = object
    discord.ChannelType = types.SimpleNamespace(
        text="text",
        private="private",
        public_thread="public_thread",
        private_thread="private_thread",
        news_thread="news_thread",
    )
    app_commands = types.ModuleType("discord.app_commands")
    app_commands.CommandTree = _CommandTree
    app_commands.describe = lambda **kwargs: (lambda fn: fn)
    discord.app_commands = app_commands
    sys.modules["discord"] = discord
    sys.modules["discord.app_commands"] = app_commands


def _load_bridge():
    _install_stubs()
    os.environ["AGENT_DECK_CONDUCTOR_DIR"] = tempfile.mkdtemp(prefix="bridge-fwd-test-")
    spec = importlib.util.spec_from_file_location("conductor_bridge_fwd_test", BRIDGE_PATH)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


bridge = _load_bridge()

_CONDUCTOR = {"name": "main", "profile": "personal"}


def _make_config(**overrides):
    dc = {
        "configured": True,
        "bot_token": "test-token",
        "guild_id": 1,
        "channel_id": 42,
        "user_id": 7,
        "listen_mode": "all",
        "ignore_replies_to_others": False,
    }
    dc.update(overrides)
    return {"discord": dc}


class _OkTyping:
    async def __aenter__(self):
        return self

    async def __aexit__(self, exc_type, exc, tb):
        return False


class _Channel:
    def __init__(self, channel_id=42):
        self.id = channel_id
        self.name = "general"
        self.type = "text"
        self.sent = []

    def typing(self):
        return _OkTyping()

    async def send(self, text, **kwargs):
        self.sent.append(text)

    async def fetch_message(self, message_id):
        # Simulate a message originally authored by another user in the same channel.
        return types.SimpleNamespace(id=message_id, author=types.SimpleNamespace(id=555))


def _message(channel, content="", snapshots=None, author_id=7, reference=None):
    author = types.SimpleNamespace(id=author_id, bot=False, name="ashesh", display_name="ashesh")
    return types.SimpleNamespace(
        author=author,
        channel=channel,
        content=content,
        mentions=[],
        reference=reference,
        message_snapshots=snapshots if snapshots is not None else [],
    )


# Fixture matching Discord's gateway payload shape for a forwarded message:
# outer content is empty; message_snapshots[].message holds content and attachments.
DISCORD_FORWARDED_FIXTURE = {
    "message_snapshots": [
        {
            "message": {
                "type": 0,
                "content": "Feedback from user: worktree setup hook would help",
                "attachments": [
                    {"id": "1001", "filename": "screenshot.png"},
                    {"id": "1002", "filename": "notes.txt"},
                ],
                "embeds": [],
            }
        }
    ]
}


class TestDiscordForwardedMessages(unittest.TestCase):
    async def _drive(self, msg, config=None):
        bot, _ = bridge.create_discord_bot(config or _make_config())
        on_message = bot.events["on_message"]
        delivered = []

        def fake_send_to_conductor(session_title, text, **kwargs):
            delivered.append((session_title, text))
            return True, "ack", False

        async def running(name, profile):
            return True

        with mock.patch.object(bridge, "discover_conductors", return_value=[_CONDUCTOR]), \
                mock.patch.object(bridge, "get_conductor_names", return_value=["main"]), \
                mock.patch.object(bridge, "get_default_conductor", return_value=_CONDUCTOR), \
                mock.patch.object(bridge, "ensure_conductor_running", running), \
                mock.patch.object(bridge, "send_to_conductor", fake_send_to_conductor):
            await on_message(msg)
        return delivered

    def test_forwarded_gateway_fixture_payload_delivered_with_attachments(self):
        channel = _Channel()
        msg = _message(
            channel,
            content="",
            snapshots=DISCORD_FORWARDED_FIXTURE["message_snapshots"],
        )
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(len(delivered), 1)
        text = delivered[0][1]
        self.assertIn("[Forwarded]", text)
        self.assertIn("Feedback from user: worktree setup hook would help", text)
        self.assertIn("screenshot.png", text)
        self.assertIn("notes.txt", text)

    def test_forwarded_wrapped_message_object_shape(self):
        channel = _Channel()
        snap = types.SimpleNamespace(
            message=types.SimpleNamespace(
                content="Wrapped snapshot content",
                attachments=[types.SimpleNamespace(filename="report.pdf")],
            )
        )
        msg = _message(channel, content="", snapshots=[snap])
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(len(delivered), 1)
        text = delivered[0][1]
        self.assertIn("[Forwarded]", text)
        self.assertIn("Wrapped snapshot content", text)
        self.assertIn("report.pdf", text)

    def test_forwarded_discord_py_snapshot_object_shape(self):
        """discord.py 2.4+ MessageSnapshot exposes .content and .attachments directly."""
        channel = _Channel()
        snap = types.SimpleNamespace(
            content="Direct MessageSnapshot content",
            attachments=[types.SimpleNamespace(filename="trace.log")],
        )
        msg = _message(channel, content="", snapshots=[snap])
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(len(delivered), 1)
        text = delivered[0][1]
        self.assertIn("[Forwarded]", text)
        self.assertIn("Direct MessageSnapshot content", text)
        self.assertIn("trace.log", text)

    def test_forwarded_attachments_only_not_dropped(self):
        channel = _Channel()
        snap = {
            "message": {
                "content": "",
                "attachments": [{"filename": "crash.png"}],
            }
        }
        msg = _message(channel, content="", snapshots=[snap])
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(len(delivered), 1)
        text = delivered[0][1]
        self.assertIn("[Forwarded]", text)
        self.assertIn("crash.png", text)

    def test_forwarded_multiple_snapshots(self):
        channel = _Channel()
        snaps = [
            {"message": {"content": "First forwarded line", "attachments": []}},
            {"message": {"content": "Second forwarded line", "attachments": [{"filename": "a.txt"}]}},
        ]
        msg = _message(channel, content="", snapshots=snaps)
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(len(delivered), 1)
        text = delivered[0][1]
        self.assertIn("[Forwarded]", text)
        self.assertIn("First forwarded line", text)
        self.assertIn("Second forwarded line", text)
        self.assertIn("a.txt", text)

    def test_non_empty_content_keeps_original_content(self):
        channel = _Channel()
        msg = _message(
            channel,
            content="Regular message",
            snapshots=DISCORD_FORWARDED_FIXTURE["message_snapshots"],
        )
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(len(delivered), 1)
        text = delivered[0][1]
        self.assertIn("Regular message", text)
        self.assertNotIn("[Forwarded]", text)

    def test_empty_content_and_empty_snapshots_ignored(self):
        channel = _Channel()
        msg = _message(channel, content="", snapshots=[{"message": {"content": "   ", "attachments": []}}])
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(delivered, [])

    def test_forwarded_message_not_dropped_by_ignore_replies_to_others(self):
        """Discord sets message.reference on forwarded messages; ignore_replies_to_others
        must not mistake a forward for a reply to another user."""
        channel = _Channel()
        ref = types.SimpleNamespace(message_id=9999, resolved=None)
        msg = _message(
            channel,
            content="",
            snapshots=DISCORD_FORWARDED_FIXTURE["message_snapshots"],
            reference=ref,
        )
        delivered = asyncio.run(self._drive(msg, config=_make_config(ignore_replies_to_others=True)))
        self.assertEqual(len(delivered), 1)
        self.assertIn("[Forwarded]", delivered[0][1])

    def test_unauthorized_forwarded_message_rejected(self):
        channel = _Channel()
        msg = _message(
            channel,
            content="",
            snapshots=DISCORD_FORWARDED_FIXTURE["message_snapshots"],
            author_id=999,
        )
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(delivered, [])

    def test_attachment_filename_newlines_collapsed(self):
        channel = _Channel()
        snap = {"message": {"content": "hi", "attachments": [{"filename": "bad\nname.txt"}]}}
        msg = _message(channel, content="", snapshots=[snap])
        delivered = asyncio.run(self._drive(msg))
        self.assertEqual(len(delivered), 1)
        self.assertIn("bad name.txt", delivered[0][1])
        self.assertNotIn("bad\nname.txt", delivered[0][1])


if __name__ == "__main__":
    unittest.main()

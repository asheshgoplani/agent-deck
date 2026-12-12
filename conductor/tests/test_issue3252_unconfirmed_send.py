"""Issue #3252: the bridge killed `session send --wait` at its outer deadline
and told the chat "[Failed to send message to conductor ...]" although Codex
had already accepted the message. A killed CLI printed no result, so nobody
knows whether the message landed: the bridge must say exactly that, never
call it a failure, never resend it and never attach a reply watcher to it.
"""

from __future__ import annotations

import asyncio
import json
import subprocess
import sys
import types
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).parent.parent))
try:
    import toml  # noqa: F401
except ModuleNotFoundError:
    sys.modules["toml"] = types.SimpleNamespace(load=lambda *_a, **_k: {})

import bridge  # noqa: E402

UNCONFIRMED = "unconfirmed"


def _killed_at_outer_deadline():
    # What run_cli returns after it SIGKILLs a CLI that outlived its timeout.
    return subprocess.CompletedProcess(["agent-deck"], 1, "", "timeout")


def _codex_submitted_without_receipt():
    # What `session send --wait --json` prints when Codex accepted the input
    # but no exact rollout turn-start record appeared before the receipt poll
    # ended (review-3254 M1).
    payload = json.dumps({
        "success": False,
        "error": "submitted Codex turn has no exact accepted generation; refusing uncorrelated output",
        "code": "INVALID_OPERATION",
        "delivery": "submitted",
        "submitted": True,
        "accepted_turn_kind": "codex_rollout",
    })
    return subprocess.CompletedProcess(["agent-deck"], 1, payload, "")


def test_outer_deadline_kill_is_unconfirmed_not_failed():
    with mock.patch("bridge.run_cli", return_value=_killed_at_outer_deadline()) as cli:
        ok, response, pending = bridge.send_to_conductor(
            "conductor-x", "do the thing", wait_for_reply=True, claim_late_reply=True,
        )
    assert (ok, response) == (False, "")
    assert pending == UNCONFIRMED, f"want an explicit unconfirmed result, got {pending!r}"
    assert cli.call_count == 1  # never resent
    assert not bridge._wait_send_reservations


def test_codex_submitted_without_receipt_is_unconfirmed_not_failed():
    with mock.patch("bridge.run_cli", return_value=_codex_submitted_without_receipt()) as cli:
        ok, response, pending = bridge.send_to_conductor(
            "conductor-x", "do the thing", wait_for_reply=True, claim_late_reply=True,
        )
    assert (ok, response) == (False, "")
    assert pending == UNCONFIRMED, f"want an explicit unconfirmed result, got {pending!r}"
    assert cli.call_count == 1  # never resent
    assert not bridge._wait_send_reservations  # fails closed: no reply ownership


def test_genuine_cli_error_is_still_a_failure():
    result = subprocess.CompletedProcess(["agent-deck"], 1, "", "session not found")
    with mock.patch("bridge.run_cli", return_value=result):
        ok, _, pending = bridge.send_to_conductor(
            "conductor-x", "hi", wait_for_reply=True,
        )
    assert ok is False and pending is False


def test_unconfirmed_notice_tells_the_user_not_to_resend_blindly():
    text = bridge._unconfirmed_send_notice("alpha")
    assert "Failed" not in text
    assert "alpha" in text
    assert "unconfirmed" in text.lower()
    assert "not resent" in text.lower()


def test_telegram_unconfirmed_notice_issue3252():
    """M3 + M1: Telegram reports unconfirmed (never 'Failed to send'), does not
    resend, does not enqueue, and does not attach a reply watcher."""

    class _FakeBot:
        def __init__(self, **_kwargs):
            pass

        async def get_me(self):
            return types.SimpleNamespace(username="testbot")

    class _FakeDispatcher:
        def __init__(self):
            self.fallback_handler = None

        def message(self, *filters):
            def decorator(fn):
                if not filters:
                    self.fallback_handler = fn
                return fn
            return decorator

    class _FakeMessage:
        def __init__(self, bot):
            self.bot = bot
            self.from_user = types.SimpleNamespace(id=42, username="owner")
            self.chat = types.SimpleNamespace(id=99, type="private")
            self.text = "check status"
            self.reply_to_message = None
            self.answers: list[str] = []

        async def answer(self, text, **_kwargs):
            self.answers.append(text)

    conductor = {"name": "main", "profile": "default"}
    cfg = {
        "telegram": {"configured": True, "token": "tok", "user_id": 42},
    }

    async def _running(_name, _profile):
        return True

    for label, cli_result in (
        ("killed", _killed_at_outer_deadline()),
        ("codex_submitted_no_receipt", _codex_submitted_without_receipt()),
    ):
        cli_calls = []

        def _fake_cli(*args, **kwargs):
            cli_calls.append(args)
            return cli_result

        with mock.patch.object(bridge, "HAS_AIOGRAM", True), \
                mock.patch.object(bridge, "Bot", _FakeBot, create=True), \
                mock.patch.object(bridge, "Dispatcher", _FakeDispatcher, create=True), \
                mock.patch.object(bridge, "Command", lambda *a, **k: ("cmd", a), create=True), \
                mock.patch.object(bridge, "CommandStart", lambda *a, **k: ("start", a), create=True), \
                mock.patch.object(bridge, "types", types.SimpleNamespace(Message=_FakeMessage), create=True), \
                mock.patch.object(bridge, "discover_conductors", return_value=[conductor]), \
                mock.patch.object(bridge, "get_conductor_names", return_value=["main"]), \
                mock.patch.object(bridge, "get_default_conductor", return_value=conductor), \
                mock.patch.object(bridge, "get_unique_profiles", return_value=["default"]), \
                mock.patch.object(bridge, "invoke_hook", return_value=None), \
                mock.patch.object(bridge, "ensure_conductor_running", _running), \
                mock.patch.object(bridge, "get_session_status", return_value="idle"), \
                mock.patch.object(bridge, "run_cli", side_effect=_fake_cli), \
                mock.patch.object(bridge, "_register_pending_reply") as register, \
                mock.patch.object(bridge, "_enqueue_message") as enqueue:
            bot, dp = bridge.create_telegram_bot(cfg)
            assert dp.fallback_handler is not None
            msg = _FakeMessage(bot)
            asyncio.run(dp.fallback_handler(msg))

        assert msg.answers, f"{label}: no Telegram reply sent"
        final_reply = msg.answers[-1]
        assert "Failed to send" not in final_reply, f"{label}: {final_reply!r}"
        assert "unconfirmed" in final_reply.lower(), f"{label}: {final_reply!r}"
        assert len([c for c in cli_calls if c[:2] == ("session", "send")]) == 1, label
        register.assert_not_called()
        enqueue.assert_not_called()
        assert not bridge._wait_send_reservations, label


def test_slack_unconfirmed_notice_issue3252():
    """M3 + M1: Slack reports unconfirmed in-thread (never 'Failed to send'),
    does not resend, does not enqueue, and does not attach a reply watcher."""

    class _FakeAsyncApp:
        def __init__(self, **_kwargs):
            self.events: dict[str, object] = {}
            self.client = types.SimpleNamespace()

        def event(self, name):
            def decorator(fn):
                self.events[name] = fn
                return fn
            return decorator

        def command(self, _name):
            def decorator(fn):
                return fn
            return decorator

    conductor = {"name": "main", "profile": "default"}
    cfg = {
        "slack": {
            "configured": True,
            "bot_token": "xoxb-test",
            "channel_id": "C123",
            "listen_mode": "all",
            "allowed_user_ids": ["U1"],
            "allow_all_users": False,
            "default_conductor": "main",
        },
    }

    async def _running(_name, _profile):
        return True

    for label, cli_result in (
        ("killed", _killed_at_outer_deadline()),
        ("codex_submitted_no_receipt", _codex_submitted_without_receipt()),
    ):
        cli_calls = []
        said: list[dict] = []

        def _fake_cli(*args, **kwargs):
            cli_calls.append(args)
            return cli_result

        async def _say(**kwargs):
            said.append(kwargs)

        with mock.patch.object(bridge, "HAS_SLACK", True), \
                mock.patch.object(bridge, "AsyncApp", _FakeAsyncApp, create=True), \
                mock.patch.object(bridge, "discover_conductors", return_value=[conductor]), \
                mock.patch.object(bridge, "ensure_conductor_running", _running), \
                mock.patch.object(bridge, "get_session_status", return_value="idle"), \
                mock.patch.object(bridge, "run_cli", side_effect=_fake_cli), \
                mock.patch.object(bridge, "_register_pending_reply") as register, \
                mock.patch.object(bridge, "_enqueue_message") as enqueue:
            app, _ = bridge.create_slack_app(cfg)
            handler = app.events["message"]
            event = {
                "channel": "C123",
                "channel_type": "channel",
                "user": "U1",
                "text": "check status",
                "ts": "1700000000.000100",
            }
            asyncio.run(handler(event, _say))

        assert said, f"{label}: no Slack reply sent"
        final_reply = said[-1]
        assert final_reply.get("thread_ts") == "1700000000.000100", f"{label}: {final_reply!r}"
        assert "Failed to send" not in final_reply["text"], f"{label}: {final_reply!r}"
        assert "unconfirmed" in final_reply["text"].lower(), f"{label}: {final_reply!r}"
        assert len([c for c in cli_calls if c[:2] == ("session", "send")]) == 1, label
        register.assert_not_called()
        enqueue.assert_not_called()
        assert not bridge._wait_send_reservations, label

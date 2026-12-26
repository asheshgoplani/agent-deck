import os
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace

from bridge import DiscordInbox


def dm(event, text="#lab ping", user=22, room=33):
    return SimpleNamespace(id=event, author=SimpleNamespace(id=user, bot=user == 11),
                           guild=None, channel=SimpleNamespace(id=room), content=text)


class TestDM(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = Path(tmp.name) / "inbox.db"

    def open(self, mode="lab"):
        box = DiscordInbox(self.path, mode, "lab", "owner", 11, 22, 33, "first")
        self.addCleanup(box.db.close)
        return box

    def test_shadow(self):
        box = self.open("shadow")
        box.receive(dm(1))
        box.receive(dm(1))
        box.receive(dm(2, user=11))
        self.assertEqual(box.db.execute("SELECT event,body,state FROM mail ORDER BY seq").fetchall(),
                         [("1", None, "observed"), ("2", None, "bot")])
        self.assertIsNone(box.outgoing())
        self.assertIsNone(box.claim())
        with self.assertRaises(ValueError):
            self.open()

    def test_gate_and_switch(self):
        box = self.open()
        for m in [dm(1, user=44), dm(2, room=55), dm(3, "ping"), dm(4, "#labor"), dm(5, user=11)]:
            box.receive(m)
        self.assertIsNone(box.claim())
        epoch = box.switch("begin", "next", 1)
        box.receive(dm(6))
        box.receive(dm(6))
        self.assertIsNone(box.claim())
        box = self.open()
        box.switch("settle", "next", epoch)
        event, text, worker, generation, ticket = box.claim()
        self.assertEqual((event, text, worker, generation), ("6", "#lab ping", "next", 2))
        self.assertTrue(ticket)
        self.assertIsNone(box.claim())
        with self.assertRaises(ValueError):
            box.switch("begin", "third", 2)
        with box.db:
            box.db.execute("UPDATE mail SET state='outbox',reply='pong' WHERE event='6'")
        self.assertEqual(box.outgoing(), ("6", "pong"))
        self.assertIsNone(self.open().outgoing())
        box.ack("6", 70)
        self.assertEqual(box.db.execute("SELECT receipt FROM mail").fetchall(), [("70",)])
        self.assertEqual(os.stat(self.path).st_mode & 0o777, 0o600)

    def test_abort_fences_stale_generations(self):
        box = self.open()
        epoch = box.switch("begin", "next", 1)
        box.receive(dm(1))
        box.receive(dm(2))
        with self.assertRaises(ValueError):
            box.switch("settle", "next", epoch - 1)
        box.switch("abort", "next", epoch)
        with self.assertRaises(ValueError):
            box.switch("settle", "next", epoch)
        self.assertEqual(box.claim()[:4], ("1", "#lab ping", "first", 2))
        self.assertIsNone(self.open().claim())

    def test_shadow_rejects_all_http_writes(self):
        import asyncio
        import contextlib
        import io
        from unittest import mock
        import bridge

        async def history(**kwargs):
            yield dm(1)

        class Client:
            def __init__(self):
                self.user = SimpleNamespace(id=11)
                self.http = SimpleNamespace(request=mock.AsyncMock())
                self.closed = asyncio.Event()

            async def __aenter__(self):
                return self

            async def __aexit__(self, *exc):
                await self.close()

            async def close(self):
                self.closed.set()

            def event(self, handler):
                setattr(self, handler.__name__, handler)
                return handler

            async def login(self, unused):
                pass

            async def connect(self, **kwargs):
                await self.on_ready()
                await self.on_message(dm(2))
                await self.closed.wait()

            def get_partial_messageable(self, room, **kwargs):
                return SimpleNamespace(history=history)

        async def check():
            client = Client()
            transport = client.http.request
            module = SimpleNamespace(Client=lambda **kw: client, Intents=SimpleNamespace(none=SimpleNamespace),
                                     ChannelType=SimpleNamespace(private=1))
            argv = ["bridge", "--discord-pilot", "shadow", "--db", str(self.path),
                    "--profile", "lab", "--owner", "owner", "--worker", "first",
                    "--user", "22", "--room", "33", "--seconds", "0"]
            with mock.patch.object(bridge, "discord", module, create=True), \
                    mock.patch.object(bridge, "_discord_pilot_token", return_value=None), \
                    mock.patch.object(bridge, "_discord_pilot_access"), \
                    mock.patch.dict(os.environ, {"DISCORD_STATE_DIR": str(self.path.parent)}), \
                    mock.patch("sys.argv", argv), contextlib.redirect_stdout(io.StringIO()):
                await bridge.discord_pilot()
            for verb in ("POST", "PUT", "DELETE", "PATCH"):
                with self.assertRaises(PermissionError):
                    await client.http.request(SimpleNamespace(method=verb))
            transport.assert_not_awaited()

        asyncio.run(check())

    def test_internal_turn_fences_dispatch_and_persists_receipt(self):
        box = self.open()
        self.assertTrue(box.begin_turn("inbox", "fp1", "first", 1))
        box.receive(dm(1))
        reopened = self.open()
        self.assertIsNone(reopened.claim())
        with self.assertRaises(ValueError):
            reopened.switch("begin", "next", 1)
        with self.assertRaises(ValueError):
            reopened.begin_turn("order", "change", "first", 1)
        with self.assertRaises(ValueError):
            reopened.finish_turn("inbox", "fp1", "other", 1)
        reopened.finish_turn("inbox", "fp1", "first", 1)
        epoch = reopened.switch("begin", "next", 1)
        with self.assertRaises(ValueError):
            box.begin_turn("heartbeat", "tick", "first", epoch)
        reopened.switch("settle", "next", epoch)
        self.assertFalse(box.begin_turn("inbox", "fp1", "next", epoch))
        with self.assertRaises(ValueError):
            box.begin_turn("checker", "ping", "first", 1)
        self.assertEqual(box.claim()[:4], ("1", "#lab ping", "next", epoch))
        with self.assertRaises(ValueError):
            box.begin_turn("order", "change", "next", epoch)

    def test_owner_requires_exclusive_dm_route(self):
        import json
        from bridge import _discord_pilot_access
        path = self.path.parent / "access.json"
        identity = {"profile": "lab", "owner": "owner", "user": "22", "room": "33"}
        parked = {"dmPolicy": "allowlist", "allowFrom": [], "groups": {}, "pending": {},
                  "bridgeOwner": identity}
        for change in ({"allowFrom": ["22"]}, {"dmPolicy": "pairing"}, {"dmPolicy": "disabled"},
                       {"groups": {"44": {}}}, {"bridgeOwner": {}},
                       {"bridgeOwner": dict(identity, room="44")}, {"bridgeOwner": dict(identity, owner="other")}):
            path.write_text(json.dumps(dict(parked, **change)))
            with self.assertRaises(PermissionError):
                _discord_pilot_access(path.parent, 22, identity)
        path.write_text(json.dumps(parked))
        _discord_pilot_access(path.parent, 22, identity)
        with self.assertRaises(PermissionError):
            _discord_pilot_access(path.parent, 22)
        box = self.open("owner")
        box.receive(dm(1, "wrong sender", user=44))
        box.receive(dm(2, "wrong room", room=44))
        guild = dm(3)
        guild.guild = object()
        box.receive(guild)
        self.assertIsNone(box.claim())
        box.receive(dm(4, "plain text"))
        self.assertEqual(box.claim()[:4], ("4", "plain text", "first", 1))

    def test_plugin_handoff_refuses_drift_and_restores_exact_bytes(self):
        import json
        from bridge import change_dm_owner, _discord_pilot_access
        access = self.path.parent / "access.json"
        identity = {"profile": "lab", "owner": "owner", "user": "22", "room": "33"}
        plugin = {"dmPolicy": "pairing", "allowFrom": ["22"], "groups": {}, "pending": {}}
        access.write_text(json.dumps(plugin, indent=2))
        access.chmod(0o600)
        original = access.read_bytes()
        with self.assertRaises(ValueError):
            change_dm_owner(access.parent, dict(identity, user="23"), original, "bridge")
        change_dm_owner(access.parent, identity, original, "bridge")
        parked = access.read_bytes()
        _discord_pilot_access(access.parent, 22, identity)
        access.write_text("{}")
        with self.assertRaises(ValueError):
            change_dm_owner(access.parent, identity, original, "plugin")
        self.assertEqual(access.read_text(), "{}")
        access.write_bytes(parked)
        for _ in range(2):
            change_dm_owner(access.parent, identity, original, "plugin")
        self.assertEqual(original, access.read_bytes())
        _discord_pilot_access(access.parent, 22)

    def test_return_to_plugin_requires_idle_queue_and_parked_worker(self):
        box = self.open("owner")
        epoch = box.switch("begin", "next", 1)
        box.switch("settle", "next", epoch)
        calls = []
        def restore():
            box.return_to_plugin("first", epoch, lambda: calls.append("ready"),
                                 lambda: calls.append("stop"), lambda: calls.append("restore"))
        box.receive(dm(1))
        with self.assertRaises(ValueError):
            restore()
        self.assertEqual(calls, [])
        box.claim()
        with box.db:
            box.db.execute("UPDATE mail SET state='sending'")
        with self.assertRaises(ValueError):
            restore()
        box.ack("1", 101)
        with self.assertRaises(RuntimeError):
            box.return_to_plugin("first", epoch, lambda: (_ for _ in ()).throw(RuntimeError()),
                                 lambda: calls.append("stop"), lambda: calls.append("restore"))
        self.assertEqual(calls, [])
        self.assertEqual(box.db.execute("SELECT worker,candidate FROM route").fetchone(), ("next", ""))
        epoch += 1
        restore()
        self.assertEqual(calls, ["ready", "stop", "restore"])
        self.assertEqual(box.db.execute("SELECT worker,candidate FROM route").fetchone(), ("first", ""))

    def test_arrival_during_shutdown_holds_rollback_for_reconciliation(self):
        box = self.open("owner")
        with self.assertRaises(ValueError):
            box.return_to_plugin("parked", 1, lambda: None, lambda: box.receive(dm(25)),
                                 lambda: self.fail("restored despite a late DM"))
        self.assertIsNone(self.open("owner").claim())
        self.assertEqual(box.db.execute("SELECT event,state FROM mail").fetchall(), [("25", "queued")])

    def test_approval_is_an_exact_list_of_sender_ids(self):
        import json
        from bridge import _discord_pilot_access
        access = self.path.parent / "access.json"
        for policy in ({"allowFrom": "122"}, {"allowFrom": ["22"], "dmPolicy": "typo"}):
            access.write_text(json.dumps(policy))
            with self.assertRaises(PermissionError):
                _discord_pilot_access(access.parent, 22)

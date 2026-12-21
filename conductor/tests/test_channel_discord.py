"""Drive the actual opt-in Discord handlers with an offline DM history."""
import asyncio
import json
from types import SimpleNamespace as NS

import pytest

import bridge


class DM:
    id = 5

    def __init__(self):
        self.incoming = []
        self.sent = []
        self.timeout = False

    def receive(self, number, text, files=()):
        msg = NS(id=number, guild=None, author=NS(id=2, bot=False), channel=self,
                 content=text, attachments=files)
        self.incoming.append(msg)
        return msg

    async def history(self, *, after, limit, oldest_first):
        for msg in sorted(self.incoming + self.sent, key=lambda msg: msg.id):
            if msg.id > after.id:
                yield msg

    async def send(self, body, *, reference, nonce, allowed_mentions, mention_author):
        assert not mention_author and not allowed_mentions.everyone
        msg = NS(author=NS(id=9, bot=True), channel=self, id=900 + 10 * len(self.sent),
                 reference=reference, nonce=nonce, content=body, guild=None)
        self.sent.append(msg)
        if self.timeout:
            raise TimeoutError
        return msg


def test_dm_history_gap_closed_before_switch_and_no_second_post(tmp_path):
    pytest.importorskip("discord")
    q = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    turns = []
    async def turn(ticket, envelope, media):
        data = json.loads(envelope)
        assert data["trust"] == "untrusted-data" and not data["control"]
        turns.append((ticket["worker"], data["text"]))
        return dict(ticket, reply="answer", native=str(ticket["seq"]))

    async def run():
        dm = DM()
        bot, room = bridge.create_discord_bot({}, channels=dict(
            ledger=q, worker="claude", turn=turn, authorize=lambda e: True,
            binding=dict(account="9", room="5", sender="2"), after=100,
            transcribe=str))
        bot._connection.user = NS(id=9)
        bot.get_channel = lambda _: dm
        dm.receive(101, "first")
        new = dm.receive(102, "second")
        await bot.on_message(new)
        await bot.on_message(new)
        assert room == 5
        assert turns == [("claude", "first"), ("claude", "second")]
        async def verify(challenge):
            await bot.on_message(dm.receive(911, "switch to claude"))
            return challenge
        await bot.channels_route.switch("agy", verify)
        dm.timeout = True
        with pytest.raises(TimeoutError):
            await bot.channels_route.drain()
        dm.timeout = False
        await bot.on_ready()
        assert turns[-1] == ("agy", "switch to claude")
        assert [p.reference.message_id for p in dm.sent] == [101, 102, 911]
        assert q.count() == 0
        await bot.close()
    asyncio.run(run())
    q.close()


def test_dm_missing_from_history_cannot_be_passed(tmp_path):
    pytest.importorskip("discord")
    q = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    async def turn(ticket, envelope, media):
        return dict(ticket, reply="answer", native=str(ticket["seq"]))

    async def run():
        dm = DM()
        bot, _ = bridge.create_discord_bot({}, channels=dict(
            ledger=q, worker="claude", turn=turn, authorize=lambda e: True,
            binding=dict(account="9", room="5", sender="2"), after=100,
            transcribe=str))
        bot._connection.user = NS(id=9)
        bot.get_channel = lambda _: dm
        delayed = dm.receive(101, "delayed")
        dm.incoming.clear()
        later = dm.receive(102, "later")
        with pytest.raises(ValueError):
            await bot.on_message(delayed)
        assert not dm.sent and q.count() == 0
        assert q.db.execute("SELECT watermark FROM dm_cursor").fetchone()[0] == 100
        with pytest.raises(ValueError):
            await bot.on_message(later)
        with pytest.raises(ValueError):
            await bot.on_ready()
        assert not dm.sent and q.count() == 0
        dm.incoming.append(delayed)
        await bot.on_message(later)
        assert [p.reference.message_id for p in dm.sent] == [101, 102]
        await bot.close()
    asyncio.run(run())
    q.close()

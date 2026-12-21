"""Recovery and exactly-once obligations for an isolated channel attachment."""
import asyncio
from types import SimpleNamespace

import pytest

import bridge


def event(number, text="equal", **kwargs):
    return dict(provider="discord", account="bot", room="dm", sender="person",
                message=str(number), text=text, files=[], **kwargs)


def open_queue(tmp_path):
    return bridge.ChannelLedger(tmp_path, "profile", "owner")


def test_durable_duplicates_and_fifo(tmp_path):
    q = open_queue(tmp_path)
    for i in range(100):
        assert q.reserve(event(i)) == (i+1, "ready")
    q.close()
    assert (tmp_path / "channels.sqlite3").stat().st_mode & 0o777 == 0o600
    q = open_queue(tmp_path)
    for _ in range(2):
        for i in range(100):
            assert q.reserve(event(i)) == (i+1, "ready")
    with pytest.raises(ValueError):
        q.reserve(event(3, "changed"))
    assert q.reserve(dict(event(1), room="other"))[0] == 101
    assert q.reserve(dict(event(1), provider="telegram"))[0] == 102
    assert q.reserve(dict(event(1), account="other"))[0] == 103
    assert q.head()["seq"] == 1
    assert q.count() == 103
    q.close()
    with pytest.raises(ValueError):
        bridge.ChannelLedger(tmp_path, "other", "owner")


def test_media_blocks_later_input_and_requires_full_batch(tmp_path):
    q = open_queue(tmp_path)
    payload = dict(event(1, ""), files=[{"id": "1"}, {"id": "2"}])
    assert q.reserve(payload) == (1, "staging")
    q.reserve(event(2))
    q.close()
    q = open_queue(tmp_path)
    assert q.head()["state"] == "staging"
    with pytest.raises(ValueError):
        q.staged(1, [{"id": "1"}])
    assert q.head()["state"] == "staging"
    q.close()


def test_refuse_shared_directory(tmp_path):
    tmp_path.chmod(0o755)
    with pytest.raises(PermissionError):
        open_queue(tmp_path)


def test_discord_admission_authorizes_before_download(tmp_path):
    q = open_queue(tmp_path)
    calls = []
    async def stage(*args):
        calls.append(args)
        raise OSError("media unavailable")

    message = SimpleNamespace(id=12, guild=None, author=SimpleNamespace(bot=False, id=43),
                              channel=SimpleNamespace(id=5), content="",
                              attachments=[SimpleNamespace(id=51, size=1, content_type="audio/ogg")])
    async def run():
        for key in ["room", "sender", "account"]:
            binding = dict(account="9", room="5", sender="43")
            binding[key] = "666"
            assert not await bridge.admit_discord_dm(q, binding, 9, message, stage)
        assert not calls and q.count() == 0
        with pytest.raises(OSError):
            await bridge.admit_discord_dm(q, dict(account="9", room="5", sender="43"),
                                          9, message, stage)
        assert len(calls) == 1
        assert q.head()["state"] == "staging"
    asyncio.run(run())
    q.close()


def test_media_sync_and_manifest_before_ack(tmp_path, monkeypatch):
    import hashlib
    import os
    q = open_queue(tmp_path)
    message = SimpleNamespace(id=12, guild=None, author=SimpleNamespace(bot=False, id=43),
                              channel=SimpleNamespace(id=5), content="",
                              attachments=[SimpleNamespace(id=51, size=1, content_type="audio/ogg")])
    synced = []
    original = os.fsync

    def sync(fd):
        synced.append(os.fstat(fd).st_ino)
        original(fd)

    monkeypatch.setattr(os, "fsync", sync)
    async def stage(items, directory):
        path = directory / "voice.ogg"
        path.write_bytes(b"a")
        path.chmod(0o600)
        return [dict(id="51", path=str(path), sha256=hashlib.sha256(b"a").hexdigest(),
                     kind="image", transcript="")]

    with pytest.raises(ValueError):
        asyncio.run(bridge.admit_discord_dm(q, dict(account="9", room="5", sender="43"),
                                           9, message, stage))
    assert tmp_path.stat().st_ino in synced
    assert q.head()["state"] == "staging"
    q.close()


def test_real_staging_replay_and_media_isolation(tmp_path):
    import base64
    import json
    from pathlib import Path
    pytest.importorskip("PIL")
    raw = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
    q = open_queue(tmp_path)
    photo = SimpleNamespace(id=51, size=len(raw), content_type="image/png",
                            url="https://cdn.discordapp.com/attachments/5/51/a.png")
    message = SimpleNamespace(id=12, guild=None, author=SimpleNamespace(bot=False, id=43),
                              channel=SimpleNamespace(id=5), content="", attachments=[photo])
    binding = dict(account="9", room="5", sender="43")
    downloads = []
    async def fetch(item):
        downloads.append(item.id)
        return raw
    async def stage(items, directory):
        return await bridge.stage_discord_media(items, directory, str, fetch=fetch)
    assert asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, stage))
    q.close()
    q = open_queue(tmp_path)
    assert asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, stage))
    assert downloads == [51]
    path = Path(json.loads(q.head()["media"])[0]["path"])
    assert path.parent == tmp_path / "media" / "1"
    assert path.read_bytes() == raw
    assert not list(q.media_dir.rglob("*.sqlite3"))
    q.close()


def test_filtered_dm_does_not_block_next_message(tmp_path):
    q = open_queue(tmp_path)
    message = SimpleNamespace(id=12, guild=None, author=SimpleNamespace(bot=False, id=43),
                              channel=SimpleNamespace(id=5), content="", attachments=[])
    binding = dict(account="9", room="5", sender="43")
    for _ in range(2):
        assert asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, None))
    assert q.count() == 0
    assert q.db.execute("SELECT COUNT(*) FROM filtered").fetchone()[0] == 1
    message.id, message.content = 13, "hello"
    assert asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, None))
    assert q.head()["message"] == "13"
    q.close()


@pytest.mark.parametrize("original,changed,has_pdf,pending", [
    ("hello", "", False, 1),
    ("", "hello", False, 0),
    ("", "  ", False, 0),
    ("first", "second", True, 0),
])
def test_filtered_dm_shares_event_identity_after_restart(tmp_path, original, changed, has_pdf, pending):
    binding = dict(account="9", room="5", sender="43")
    files = [SimpleNamespace(id=100, size=1, content_type="application/pdf")] if has_pdf else []
    message = SimpleNamespace(id=12, guild=None, author=SimpleNamespace(bot=False, id=43),
                              channel=SimpleNamespace(id=5), content=original, attachments=files)
    q = open_queue(tmp_path)
    assert asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, None))
    q.close()
    q = open_queue(tmp_path)
    message.content = changed
    with pytest.raises(ValueError):
        asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, None))
    message.content = original
    assert asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, None))
    assert q.db.execute("SELECT COUNT(*) FROM filtered").fetchone()[0] == 1 - pending
    assert q.count() == pending
    q.close()


def test_filtered_dm_conflict_with_changed_metadata(tmp_path):
    q = open_queue(tmp_path)
    binding = dict(account="9", room="5", sender="43")
    file = SimpleNamespace(id=100, size=1, content_type="application/pdf")
    message = SimpleNamespace(id=12, guild=None, author=SimpleNamespace(bot=False, id=43),
                              channel=SimpleNamespace(id=5), content="", attachments=[file])
    assert asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, None))
    file.size = 2
    with pytest.raises(ValueError):
        asyncio.run(bridge.admit_discord_dm(q, binding, 9, message, None))
    assert q.count() == 0
    q.close()


def test_unverifiable_legacy_filter_stays_closed(tmp_path):
    q = open_queue(tmp_path)
    with q.db:
        q.db.execute("INSERT INTO filtered VALUES('9','5','12','empty')")
    message = SimpleNamespace(id=12, guild=None, author=SimpleNamespace(bot=False, id=43),
                              channel=SimpleNamespace(id=5), content="", attachments=[])
    with pytest.raises(ValueError):
        asyncio.run(bridge.admit_discord_dm(q, dict(account="9", room="5", sender="43"), 9, message, None))
    assert q.db.execute("SELECT COUNT(*) FROM events").fetchone()[0] == 0
    q.close()

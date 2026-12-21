"""A disposable operator may submit one typed request and recover exact receipts."""
import asyncio
import json
import pytest
import bridge
import sys
from pathlib import Path
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "native"))
sys.modules["conductor_bridge"] = bridge


def test_recover_native_once(tmp_path):
    q = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    async def crash(*args):
        raise RuntimeError("interrupted after native completion")
    route = bridge.SessionChannels(q, "agy", crash, None, lambda _: True)
    seq, _ = route.child_report("child", "turn", "report")
    with pytest.raises(RuntimeError):
        asyncio.run(route.drain())
    ticket = json.loads(q.db.execute("SELECT ticket FROM attempts").fetchone()[0])
    result = dict(ticket, native="fresh", reply="checked")
    for field in ("worker", "owner", "profile", "epoch", "seq", "attempt"):
        with pytest.raises(ValueError):
            route.complete(seq, dict(result, **{field: "wrong"}))
        assert q.head()["state"] == "claimed"
    route.complete(seq, result)
    with pytest.raises(ValueError):
        route.complete(seq, result)
    assert q.count() == 0
    q.close()


def test_no_native_reuse(tmp_path):
    async def stale(ticket, envelope, media):
        return dict(ticket, native="old-session:old-turn", reply="old")
    q = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    route = bridge.SessionChannels(q, "agy", stale, None, lambda _: True)
    route.child_report("first", "a", "first")
    route.child_report("second", "b", "second")
    with pytest.raises(ValueError):
        asyncio.run(route.drain())
    assert q.head()["state"] == "claimed"
    q.close()


def test_scoped_operator_grant_and_epoch(tmp_path):
    import os
    from tempfile import TemporaryDirectory
    q = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    route = bridge.SessionChannels(q, "claude", None, None, None)
    async def verify(challenge):
        return challenge
    async def run():
        with TemporaryDirectory() as root:
            path = Path(root) / "control"
            grants = {}
            server = await bridge.serve_channel_lab(route, path, verify, grants)
            async with server:
                for grant in [("codex", 1), ("agy", 2), ("agy", 1), None]:
                    if grant:
                        grants[os.getpid()] = grant
                    reader, writer = await asyncio.open_unix_connection(str(path))
                    request = dict(profile="channel-test", owner="owner", target="agy")
                    writer.write(json.dumps(request).encode() + b"\n")
                    await writer.drain()
                    assert json.loads(await reader.readline())["lab"] == (grant == ("agy", 1))
                    writer.close()
                    await writer.wait_closed()
        assert route.status()["epoch"] == 2
    asyncio.run(run())
    q.close()


def test_selective_inbox_ack_only_after_matched_native_receipt(tmp_path):
    from supervisor import Supervisor
    sup = Supervisor(tmp_path, None, None)
    sup.queue = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    sup.db = sup.queue.db
    async def turn(ticket, envelope, media):
        return dict(ticket, native="A", reply="accepted")
    sup.route = bridge.SessionChannels(sup.queue, "agy", turn, None, lambda _: True)
    pending = {"a": "one"}
    async def read(action, ack=None):
        assert action == "inbox"
        if ack:
            assert ack == "a"
            pending.pop(ack)
        return [dict(child_session_id="child", turn_fingerprint=fp, done_summary=text)
                for fp, text in pending.items()]
    sup.registry = read
    async def run():
        await sup.inbox()
        await sup.inbox()
        assert sup.queue.count() == 1 and pending
        await sup.route.drain()
        pending["b"] = "two"
        await sup.inbox()
        assert pending == {"b": "two"} and sup.queue.count() == 1
        await sup.close()
    asyncio.run(run())


def test_claude_thinking_is_not_a_final_answer():
    from workers import claude_result
    def line(kind, parent, own, content):
        return (json.dumps(dict(type=kind, parentUuid=parent, uuid=own, sessionId="session",
                               message=dict(id="same", stop_reason="end_turn", content=content)))+"\n").encode()
    partial = line("user", None, "A", "prompt") + line("assistant", "A", "B", [{"type": "thinking"}])
    assert claude_result(partial, "session", "prompt", "trial") is None
    data = partial + line("assistant", "B", "C", [{"type":"text", "text":"trial ACK"}])
    assert claude_result(data, "session", "prompt", "trial") is None
    final = (json.dumps(dict(type="system", subtype="turn_duration", parentUuid="C",
                             sessionId="session"))+"\n").encode()
    assert claude_result(data + final, "session", "prompt", "trial") == ("session", "ACK")
    with pytest.raises(ValueError):
        claude_result(data + line("assistant", "C", "D", [{"type":"text", "text":"extra"}]),
                      "session", "prompt", "trial")
    with pytest.raises(ValueError):
        claude_result(data, "session", "prompt", "old")


def test_private_token_guard(tmp_path):
    import os
    from live import open_token
    path = tmp_path / "test.bot"
    with pytest.raises(OSError):
        open_token(path)
    path.touch(mode=0o600)
    with pytest.raises(PermissionError):
        open_token(path)
    path.write_text("test-only\n")
    path.chmod(0o644)
    with pytest.raises(PermissionError):
        open_token(path)
    path.chmod(0o600)
    link = tmp_path / "alias"
    link.symlink_to(path)
    with pytest.raises(OSError):
        open_token(link)
    with open_token(path) as valid:
        assert valid.read().strip() == "test-only"
        with pytest.raises(BlockingIOError):
            open_token(path)
    os.link(path, tmp_path / "copy")
    with pytest.raises(PermissionError):
        open_token(path)


def test_approved_deny_hook():
    import subprocess
    from workers import AGY_HOOKS
    group, = AGY_HOOKS["isolated"]["PreToolUse"]
    assert group["matcher"] == "*"
    hook, = group["hooks"]
    result = subprocess.run(["/bin/sh", "-c", hook["command"]], check=True, capture_output=True)
    assert json.loads(result.stdout)["decision"] == "deny"


def test_rejected_answer_never_recoverable(tmp_path):
    from supervisor import Supervisor
    class Fleet:
        async def run(self, *args):
            return "native", "wrong"
    async def verify(*args):
        return "owner"
    sup = Supervisor(tmp_path, None, Fleet())
    sup.registry = verify
    sup.owner = "owner"
    sup.queue = bridge.ChannelLedger(tmp_path, "channel-test", sup.owner)
    sup.db = sup.queue.db
    sup.route = bridge.SessionChannels(sup.queue, "claude", sup.turn, None, lambda _: True)
    sup.db.executescript("""
        CREATE TABLE activations(worker TEXT,epoch INTEGER);
        INSERT INTO activations VALUES('claude',1);
        CREATE TABLE responses(attempt TEXT,native TEXT,reply TEXT);
    """)
    ticket = dict(worker="claude", epoch=1, attempt="test")
    with pytest.raises(ValueError):
        asyncio.run(sup.turn(ticket, '{"source":"discord","text":"hello"}', [], expected="correct"))
    assert not sup.db.execute("SELECT * FROM responses").fetchall()
    asyncio.run(sup.close())


def test_clock_dispatches_without_operator_input(tmp_path):
    import time
    from supervisor import Supervisor
    sup = Supervisor(tmp_path, None, None)
    sup.queue = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    sup.db = sup.queue.db
    turns = []
    stop = asyncio.Event()
    async def empty(action):
        return []
    sup.registry = empty
    async def turn(ticket, envelope, media):
        turns.append(ticket["worker"])
        stop.set()
        return dict(ticket, native="one", reply="accepted")
    sup.route = bridge.SessionChannels(sup.queue, "agy", turn, None, lambda _: True)
    sup.route.schedule("heartbeat", "pulse", int(time.time()), 3600, "pulse")
    async def run():
        await asyncio.wait_for(asyncio.gather(sup.clock(stop), sup.dispatch(stop)), 2)
        assert turns == ["agy"] and sup.queue.count() == 0
        await sup.close()
    asyncio.run(run())


def test_codex_final_only_and_bounded_stream():
    from workers import bounded_output, codex_result
    thread = "27340f42-8f81-47ac-9b99-349f0f3f68b2"
    rows = [dict(type="thread.started", thread_id=thread), dict(type="turn.started"),
            dict(type="item.completed", item=dict(type="agent_message", text="t blue")),
            dict(type="turn.completed", usage={"input_tokens": 1})]
    def parse(events):
        return codex_result("\n".join(map(json.dumps, events)), "t")
    assert parse(rows) == (thread, "blue")
    for bad in [rows[:-1], rows + rows, rows[:2] + [dict(type="turn.failed")] + rows[2:]]:
        with pytest.raises(ValueError):
            parse(bad)
    async def oversized():
        reader = asyncio.StreamReader()
        reader.feed_data(b"abcd")
        reader.feed_eof()
        await bounded_output(reader, 3)
    with pytest.raises(RuntimeError):
        asyncio.run(oversized())


def test_no_redirected_transcript(tmp_path):
    from workers import transcript_data
    history = tmp_path / "-work"
    history.mkdir()
    target = tmp_path / "other"
    target.write_bytes(b"other conversation")
    (history / "a.jsonl").symlink_to(target)
    with pytest.raises(OSError):
        transcript_data(tmp_path, "a")
    (history / "b.jsonl").write_bytes(b"x" * ((2 << 20) + 1))
    with pytest.raises(ValueError):
        transcript_data(tmp_path, "b")


def test_disposable_dm_steps_are_constrained():
    from live import proof_input
    assert "project code" in proof_input(1, dict(text=""), [dict(kind="voice", transcript="Hello!")])
    with pytest.raises(ValueError):
        proof_input(1, dict(text=""), [dict(kind="voice", transcript="unrelated")])
    with pytest.raises(ValueError):
        proof_input(3, dict(text="unexpected"), [])


@pytest.mark.parametrize("saved", [True, False])
def test_supervisor_restart_never_reinvokes_claim(tmp_path, saved):
    from supervisor import Supervisor
    owner = "owner"
    calls = []
    async def lost(ticket, *args):
        calls.append(ticket)
        raise TimeoutError
    async def exercise():
        import tempfile
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            q = bridge.ChannelLedger(root, "channel-test", owner)
            route = bridge.SessionChannels(q, "agy", lost, None, lambda _: True)
            route.child_report("child", "turn", "result")
            with pytest.raises(TimeoutError):
                await route.drain()
            q.db.executescript("""
                CREATE TABLE reports(child TEXT, native TEXT, text TEXT);
                CREATE TABLE responses(attempt TEXT,native TEXT,reply TEXT);
            """)
            if saved:
                with q.db:
                    q.db.execute("INSERT INTO responses VALUES(?, 'native', 'ACK')", (calls[0]["attempt"],))
            q.close()
            sup = Supervisor(root, None, None)
            sup.owner = owner
            sup.queue = bridge.ChannelLedger(root, "channel-test", owner)
            sup.db = sup.queue.db
            sup.route = bridge.SessionChannels(sup.queue, "agy", lost, None, lambda _: True)
            async def verify(*args):
                return []
            sup.verify = verify
            sup.registry = verify
            try:
                if saved:
                    await sup.recover()
                    assert sup.queue.count() == 0
                else:
                    with pytest.raises(RuntimeError, match="claim held"):
                        await sup.recover()
                    assert sup.queue.head()["state"] == "claimed"
                await sup.route.drain()
                assert len(calls) == 1
            finally:
                await sup.close()
    asyncio.run(exercise())


def test_peer_pid_must_be_the_registered_operator(tmp_path):
    import os
    import tempfile
    async def run():
        with tempfile.TemporaryDirectory() as name:
            path = Path(name) / "control"
            q = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
            route = bridge.SessionChannels(q, "claude", None, None, None)
            child = await asyncio.create_subprocess_exec("/bin/cat", stdin=asyncio.subprocess.PIPE)
            try:
                assert child.pid != os.getpid()
                grants = {child.pid: ("status", 1)}
                async with await bridge.serve_channel_lab(route, path, None, grants):
                    reader, writer = await asyncio.open_unix_connection(str(path))
                    request = dict(profile="channel-test", owner="owner", target="status", pid=child.pid)
                    writer.write(json.dumps(request).encode() + b"\n")
                    await writer.drain()
                    assert not json.loads(await reader.readline())["lab"]
                    assert child.pid in grants
                    writer.close()
                    await writer.wait_closed()
            finally:
                await child.communicate()
                q.close()
    asyncio.run(run())


def test_wrong_image_held_before_worker():
    from live import proof_input
    with pytest.raises(ValueError):
        proof_input(2, dict(text=""), [dict(kind="image", sha256="wrong")])

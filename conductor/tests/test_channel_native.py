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


def test_interactive_prints_all_reply_chunks_and_advances_dm_id(tmp_path, monkeypatch, capsys):
    pytest.importorskip("discord")
    import io
    from types import SimpleNamespace as NS
    from proof import interactive
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    from test_channel_discord import DM

    q = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    dm = DM()
    parts = ["A" * 1000, "B" * 1000, "C" * 500]
    replies = {"long": "".join(parts), "follow": "SHORT"}

    async def turn(ticket, envelope, media):
        text = json.loads(envelope)["text"]
        return dict(ticket, native=f"turn-{ticket['seq']}", reply=replies[text])

    async def run():
        bot, _ = bridge.create_discord_bot({}, channels=dict(
            ledger=q, worker="claude", turn=turn, authorize=lambda e: True,
            binding=dict(account="9", room="5", sender="2"), after=100, transcribe=str))
        bot._connection.user = NS(id=9)
        bot.get_channel = lambda _: dm
        # Queue an unrelated earlier DM so its reply is posted during the first delivery too.
        q.reserve(dict(provider="discord", account="9", room="5", sender="2",
                       message="500", text="follow", files=[]))
        manager = NS(bot=bot, route=bot.channels_route)
        monkeypatch.setattr(sys, "stdin", io.StringIO("dm long\ndm follow\nquit\n"))
        try:
            await interactive(manager, dm)
        finally:
            await bot.close()

    asyncio.run(run())
    q.close()

    out = [line for line in capsys.readouterr().out.splitlines() if " reply to " in line]
    # First DM is 891; draining sends 1 chunk for queued DM 500 + 3 chunks for DM 891 (len(dm.sent)==4).
    # Only the 3 chunks referencing 891 must be printed.
    # Second DM must use 891 + 10 * 4 == 931 (> last sent id 930).
    assert out == [
        f"claude reply to 891 {json.dumps(parts[0], ensure_ascii=True)}",
        f"claude reply to 891 {json.dumps(parts[1], ensure_ascii=True)}",
        f"claude reply to 891 {json.dumps(parts[2], ensure_ascii=True)}",
        f"claude reply to 931 {json.dumps('SHORT', ensure_ascii=True)}",
    ]


def test_supervisor_context_bounds_history_to_budget(tmp_path):
    from supervisor import Supervisor

    def make_sup(name):
        root = tmp_path / name
        root.mkdir(mode=0o700)
        sup = Supervisor(root, None, None)
        sup.queue = bridge.ChannelLedger(root, "channel-test", "owner")
        sup.db = sup.queue.db
        sup.route = bridge.SessionChannels(sup.queue, "claude", None, None, None)
        return sup

    def add_pair(sup, seq, user, assistant, voice=()):
        payload = json.dumps(dict(provider="discord", account="9", room="5", sender="2",
                                  message=str(seq), text=user, files=[]), ensure_ascii=False)
        media = json.dumps([dict(id=str(i), path="", sha256="", kind="voice", transcript=t)
                            for i, t in enumerate(voice)], ensure_ascii=False)
        with sup.db:
            sup.db.execute(
                "INSERT INTO events(seq,provider,account,room,message,payload,media,state) VALUES(?,?,?,?,?,?,?,'done')",
                (seq, "discord", "9", "5", str(seq), payload, media))
            sup.db.execute(
                "INSERT INTO attempts(seq,ticket,native,reply) VALUES(?,?,?,?)",
                (seq, "{}", f"native-{seq}", assistant))

    def encoded_len(pairs):
        return len(json.dumps(
            {"chronological": pairs,
             "latest_confirmed_reply": pairs[-1]["assistant"] if pairs else None},
            ensure_ascii=False).encode("utf-8"))

    # 1. Exact 48000-byte limit keeps all pairs; 1 byte above drops only the oldest pair.
    sup = make_sup("exact")
    newest = dict(user="u2", voice=[], assistant="r2" * 5000)
    oldest = dict(user="u1", voice=[], assistant="r1")
    pad = 48000 - encoded_len([oldest, newest])
    assert pad > 0
    oldest_exact = dict(oldest, user="u1" + "x" * pad)
    assert encoded_len([oldest_exact, newest]) == 48000
    add_pair(sup, 1, oldest_exact["user"], oldest_exact["assistant"])
    add_pair(sup, 2, newest["user"], newest["assistant"])
    exact_json = sup.context()
    assert len(exact_json.encode("utf-8")) == 48000
    parsed = json.loads(exact_json)
    assert parsed["chronological"] == [oldest_exact, newest]
    assert parsed["latest_confirmed_reply"] == newest["assistant"]
    asyncio.run(sup.close())

    sup = make_sup("over-by-one")
    oldest_over = dict(oldest, user=oldest_exact["user"] + "x")
    assert encoded_len([oldest_over, newest]) == 48001
    add_pair(sup, 1, oldest_over["user"], oldest_over["assistant"])
    add_pair(sup, 2, newest["user"], newest["assistant"])
    trimmed_json = sup.context()
    assert len(trimmed_json.encode("utf-8")) <= 48000
    parsed = json.loads(trimmed_json)
    assert parsed["chronological"] == [newest]
    assert parsed["latest_confirmed_reply"] == newest["assistant"]
    asyncio.run(sup.close())

    # 2. Non-ASCII UTF-8 bytes (not character length) govern the 48000-byte limit.
    sup = make_sup("non-ascii")
    # "🙂" is 1 char / 4 UTF-8 bytes; "é" is 1 char / 2 UTF-8 bytes.
    non_ascii_newest = dict(user="café 🙂", voice=["über"], assistant="中" * 4000)
    non_ascii_oldest = dict(user="旧", voice=[], assistant="答")
    rem = 48000 - encoded_len([non_ascii_oldest, non_ascii_newest])
    assert rem > 10
    fill = "é" * (rem // 2) + ("a" if rem % 2 else "")
    non_ascii_oldest_exact = dict(non_ascii_oldest, user=non_ascii_oldest["user"] + fill)
    assert len(json.dumps({"chronological": [non_ascii_oldest_exact, non_ascii_newest],
                           "latest_confirmed_reply": non_ascii_newest["assistant"]},
                          ensure_ascii=False)) < 48000
    assert encoded_len([non_ascii_oldest_exact, non_ascii_newest]) == 48000
    add_pair(sup, 1, non_ascii_oldest_exact["user"], non_ascii_oldest_exact["assistant"])
    add_pair(sup, 2, non_ascii_newest["user"], non_ascii_newest["assistant"], non_ascii_newest["voice"])
    exact_utf8 = sup.context()
    assert len(exact_utf8.encode("utf-8")) == 48000
    assert len(json.loads(exact_utf8)["chronological"]) == 2
    asyncio.run(sup.close())

    sup = make_sup("non-ascii-over")
    # Add 1 two-byte char ("é") -> 48002 UTF-8 bytes, still < 48000 Python chars.
    add_pair(sup, 1, non_ascii_oldest_exact["user"] + "é", non_ascii_oldest_exact["assistant"])
    add_pair(sup, 2, non_ascii_newest["user"], non_ascii_newest["assistant"], non_ascii_newest["voice"])
    trimmed_utf8 = sup.context()
    assert len(trimmed_utf8.encode("utf-8")) <= 48000
    parsed = json.loads(trimmed_utf8)
    assert parsed["chronological"] == [non_ascii_newest]
    assert parsed["latest_confirmed_reply"] == non_ascii_newest["assistant"]
    asyncio.run(sup.close())

    # 3. Single pair too large on its own never blocks the channel and never sends half a pair.
    for name, pairs, kept_after in [
        ("huge-user-only", [(1, "u" * 48000, "short")],
         [{"user": "after", "voice": [], "assistant": "recovered"}]),
        # A 25000-byte reply appears twice while it is latest_confirmed_reply (> 50000 bytes),
        # so it is omitted alone, then fits (~25 KB) once a short newer reply replaces latest_confirmed_reply.
        ("huge-reply-as-latest", [(1, "short", "r" * 25000)],
         [{"user": "short", "voice": [], "assistant": "r" * 25000},
          {"user": "after", "voice": [], "assistant": "recovered"}]),
        ("huge-reply-always", [(1, "short", "r" * 48000)],
         [{"user": "after", "voice": [], "assistant": "recovered"}]),
        ("small-then-huge", [(1, "older", "old-reply"), (2, "u" * 48000, "new-reply")],
         [{"user": "after", "voice": [], "assistant": "recovered"}]),
    ]:
        sup = make_sup(name)
        for seq, u, a in pairs:
            add_pair(sup, seq, u, a)
        empty = sup.context()
        assert len(empty.encode("utf-8")) <= 48000
        assert json.loads(empty) == {"chronological": [], "latest_confirmed_reply": None}
        # A subsequent normal turn recovers context cleanly within budget.
        add_pair(sup, 99, "after", "recovered")
        recovered_raw = sup.context()
        assert len(recovered_raw.encode("utf-8")) <= 48000
        assert json.loads(recovered_raw) == {
            "chronological": kept_after,
            "latest_confirmed_reply": "recovered",
        }
        asyncio.run(sup.close())


def test_claude_run_already_exited_and_exit_status_rule(tmp_path, monkeypatch):
    from types import SimpleNamespace as NS
    import workers

    root = tmp_path.resolve()
    base = root / "base"
    keys = root / "keys"
    base.mkdir(mode=0o700)
    keys.mkdir(mode=0o700)
    binary = root / "claude"
    binary.write_text("#!/bin/sh\n")
    (keys / "claude").write_text("cred")
    (keys / "claude").chmod(0o400)
    fleet = workers.Workers(base, keys, {"claude": binary}, root / "helper")

    def make_transcript(session, prompt, attempt, text, complete=True):
        lines = [
            json.dumps(dict(type="user", parentUuid=None, uuid="u1", sessionId=session,
                            message=dict(role="user", content=prompt))),
            json.dumps(dict(type="assistant", parentUuid="u1", uuid="a1", sessionId=session,
                            message=dict(id="m1", stop_reason="end_turn",
                                         content=[{"type": "text", "text": f"{attempt} {text}"}]))),
        ]
        if complete:
            lines.append(json.dumps(dict(type="system", subtype="turn_duration",
                                         parentUuid="a1", sessionId=session)))
        return ("\n".join(lines) + "\n").encode()

    def run_case(attempt, *, returncode, write_mode, mutate_before_finally=False, exit_during_sleep=False):
        real_transcript_data = workers.transcript_data
        reads = []

        def tracked_transcript_data(history, session):
            reads.append(session)
            if mutate_before_finally and len(reads) == 2:
                return b""
            return real_transcript_data(history, session)

        monkeypatch.setattr(workers, "transcript_data", tracked_transcript_data)

        class FakeProc:
            def __init__(self, rc):
                self.returncode = rc
                self.stdin = NS(close=lambda: None)
                self.stdout = None

            async def wait(self):
                return self.returncode

            def kill(self):
                self.returncode = -9

        holder = {}

        async def fake_exec(*args, **kwargs):
            session = args[-1]
            work_dir = base / attempt / "work"
            prompt = (work_dir / "input").read_text()
            history_work = base / attempt / "history" / "-work"
            history_work.mkdir(parents=True, exist_ok=True)
            tfile = history_work / f"{session}.jsonl"
            if write_mode == "complete":
                tfile.write_bytes(make_transcript(session, prompt, attempt, "CONFIRMED", complete=True))
            elif write_mode == "incomplete":
                tfile.write_bytes(make_transcript(session, prompt, attempt, "CONFIRMED", complete=False))
            proc = FakeProc(None if exit_during_sleep else returncode)
            holder["proc"] = proc
            holder["session"] = session
            return proc

        async def fast_sleep(_delay):
            if exit_during_sleep:
                holder["proc"].returncode = returncode

        monkeypatch.setattr(asyncio, "create_subprocess_exec", fake_exec)
        monkeypatch.setattr(asyncio, "sleep", fast_sleep)
        result = asyncio.run(fleet.run("claude", attempt, "Say CONFIRMED", "hello"))
        return result, holder["session"], reads

    # 1. Already exited cleanly (rc=0) with complete transcript -> confirmed AND checked in finally.
    ans, session, reads = run_case("a" * 32, returncode=0, write_mode="complete")
    assert ans == (session, "CONFIRMED")
    assert len(reads) == 2

    # 2. Already exited cleanly (rc=0), but transcript changes before finally check -> rejected.
    with pytest.raises(RuntimeError, match="changed at shutdown"):
        run_case("b" * 32, returncode=0, write_mode="complete", mutate_before_finally=True)

    # 3. Already exited cleanly (rc=0) without transcript -> rejected.
    with pytest.raises(RuntimeError, match="exited before confirmation"):
        run_case("c" * 32, returncode=0, write_mode="missing")

    # 4. Already exited cleanly (rc=0) with incomplete transcript -> rejected.
    with pytest.raises(RuntimeError, match="exited before confirmation"):
        run_case("d" * 32, returncode=0, write_mode="incomplete")

    # 5. Already exited non-zero (rc=1) even with complete transcript -> NOT confirmed.
    with pytest.raises(RuntimeError, match="exit 1"):
        run_case("e" * 32, returncode=1, write_mode="complete")

    # 6. Exited non-zero (rc=1) during poll sleep even with complete transcript -> NOT confirmed.
    with pytest.raises(RuntimeError, match="exit 1"):
        run_case("f" * 32, returncode=1, write_mode="complete", exit_during_sleep=True)

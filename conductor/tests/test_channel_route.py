"""Supply explicit supervisor doubles. No tmux, Discord login or local profile."""
import asyncio
import time

import pytest

import bridge


def event(n):
    return dict(provider="discord", account="bot", room="dm", sender="person",
                message=str(n), text="same", files=[])


def make_route(tmp_path, turns, posts):
    q = bridge.ChannelLedger(tmp_path, "profile", "owner")
    async def turn(ticket, text, media):
        turns.append((ticket["worker"], ticket["seq"]))
        return dict(ticket, reply="reply", native=str(ticket["seq"]))

    async def post(payload, text, nonce):
        posts.append((payload["room"], payload["message"], nonce))
        return dict(room=payload["room"], account=payload["account"],
                    receipt="reply-" + payload["message"], message=payload["message"], nonce=nonce)

    return bridge.SessionChannels(q, "claude-worker", turn, post,
                                  lambda e: e["sender"] == "person")


def test_switch_twice_one_delivery_each(tmp_path):
    turns, posts = [], []
    route = make_route(tmp_path, turns, posts)
    async def run():
        route.queue.reserve(event(1))
        await route.drain()
        for i, worker in enumerate(("agy-worker", "claude-worker"), 2):
            async def verify(challenge):
                assert challenge["worker"] == worker
                for _ in range(3):
                    route.queue.reserve(event(i))
                await route.drain()
                assert len(turns) == i-1
                return challenge

            start = time.monotonic()
            await route.switch(worker if i == 2 else None, verify)
            print(worker, "fixture switch ms", (time.monotonic()-start)*1000)
            await route.drain()
        assert turns == [("claude-worker", 1), ("agy-worker", 2), ("claude-worker", 3)]
        assert [x[:2] for x in posts] == [("dm","1"), ("dm","2"), ("dm","3")]
        assert len({x[2] for x in posts}) == 3
        assert route.queue.count() == 0
        route.queue.close()
        resumed = make_route(tmp_path, turns, posts)
        for i in range(1,4):
            resumed.queue.reserve(event(i))
        await resumed.drain()
        assert len(posts) == len(turns) == 3
        resumed.queue.close()
    asyncio.run(run())


@pytest.mark.parametrize("stage", ["turn", "post", "wrong-worker", "wrong-room", "revoked"])
def test_uncertain_never_replayed(tmp_path, stage):
    turns, posts = [], []
    route = make_route(tmp_path, turns, posts)
    async def run():
        async def submit(ticket, text, media):
            turns.append(ticket)
            if stage == "turn":
                raise TimeoutError
            if stage == "revoked":
                route.authorize = lambda e: False
            if stage == "wrong-worker":
                ticket = dict(ticket, worker="other")
            return dict(ticket, reply="text", native="turn")

        async def post(event, text, nonce):
            posts.append(nonce)
            if stage == "post":
                raise TimeoutError
            return dict(room="elsewhere", account="bot", nonce=nonce, receipt="receipt")

        route.turn, route.post = submit, post
        route.queue.reserve(event(1))
        route.queue.reserve(event(2))
        with pytest.raises((TimeoutError, ValueError, PermissionError)):
            await route.drain()
        route.queue.close()
        resumed = make_route(tmp_path, turns, posts)
        await resumed.drain()
        assert resumed.queue.count() == 2
        assert len(turns) == 1
        assert len(posts) == int(stage in ("post", "wrong-room"))
        resumed.queue.close()
    asyncio.run(run())


def test_drain_in_progress_survives_switch(tmp_path):
    turns, posts = [], []
    route = make_route(tmp_path, turns, posts)
    async def run():
        started, finish = asyncio.Event(), asyncio.Event()
        original = route.turn
        async def slow(*args):
            started.set()
            await finish.wait()
            return await original(*args)
        route.turn = slow
        route.queue.reserve(event(1))
        task = asyncio.create_task(route.drain())
        await started.wait()
        async def verify(ticket):
            assert len(posts) == 1
            return ticket
        switch = asyncio.create_task(route.switch("codex-worker", verify))
        await asyncio.sleep(0)
        route.queue.reserve(event(2))
        finish.set()
        await asyncio.gather(task, switch)
        await route.drain()
        assert turns == [("claude-worker", 1), ("codex-worker", 2)]
        route.queue.close()
    asyncio.run(run())


def test_bad_proof_freezes_claims_across_restart(tmp_path):
    turns, posts = [], []
    route = make_route(tmp_path, turns, posts)
    async def run():
        async def wrong(ticket):
            return dict(ticket, epoch=0)
        with pytest.raises(ValueError):
            await route.switch("other", wrong)
        route.queue.close()
        resumed = make_route(tmp_path, turns, posts)
        resumed.queue.reserve(event(4))
        await resumed.drain()
        assert resumed.queue.count() == 1
        assert not turns
        resumed.queue.close()
    asyncio.run(run())


def test_wrong_reply_reference_is_held(tmp_path):
    route = make_route(tmp_path, [], [])
    async def post(payload, text, nonce):
        return dict(room=payload["room"], account=payload["account"],
                    receipt="reply", message="different", nonce=nonce)
    route.post = post
    route.queue.reserve(event(1))
    with pytest.raises(ValueError):
        asyncio.run(route.drain())
    assert route.queue.count() == 1
    route.queue.close()


def test_repeated_schedule_recovery_and_child_report(tmp_path):
    turns, posts = [], []
    route = make_route(tmp_path, turns, posts)
    async def run():
        route.authorize = lambda e: e["provider"] in ("heartbeat", "routine", "child")
        route.schedule("heartbeat", "pulse", 10, 5, "check")
        route.schedule("routine", "daily", 10, 20, "check")
        assert route.tick(9) == 0
        assert route.tick(10) == 2
        await route.drain()
        assert len(turns) == 2
        async def verify(proof):
            assert route.tick(20) == 2
            route.child_report("child-id", "run-id", "done")
            return proof
        await route.switch("agy-worker", verify)
        route.queue.close()
        resumed = make_route(tmp_path, turns, posts)
        resumed.authorize = route.authorize
        assert resumed.tick(20) == 0
        resumed.child_report("child-id", "run-id", "done")
        await resumed.drain()
        assert turns == [("claude-worker", 1), ("claude-worker", 2),
                         ("agy-worker", 3), ("agy-worker", 4), ("agy-worker", 5)]
        assert not posts
        assert resumed.queue.count() == 0
        resumed.queue.close()
    asyncio.run(run())


def test_explicit_abort_only_for_matching_unpublished_attempt(tmp_path):
    turns, posts = [], []
    route = make_route(tmp_path, turns, posts)
    async def run():
        seen = {}
        async def verify(proof):
            seen.update(proof)
            route.queue.reserve(event(1))
            raise TimeoutError
        with pytest.raises(TimeoutError):
            await route.switch("codex-worker", verify)
        with pytest.raises(ValueError):
            route.abort_switch("stale")
        route.abort_switch(seen["operation"])
        await route.drain()
        assert turns == [("claude-worker", 1)]
        assert route.status()["epoch"] == 1
        route.queue.close()
    asyncio.run(run())


def test_reconcile_post_proves_original_message_without_resending(tmp_path):
    turns, posts = [], []
    route = make_route(tmp_path, turns, posts)
    async def uncertain(payload, body, nonce):
        posts.append(nonce)
        raise TimeoutError
    route.post = uncertain
    async def run():
        route.queue.reserve(event(1))
        with pytest.raises(TimeoutError):
            await route.drain()
        route.queue.close()
        resumed = make_route(tmp_path, turns, posts)
        async def lookup(payload, body, nonce):
            assert nonce == posts[0]
            return dict(room="dm", account="bot", receipt="123", nonce=nonce, message="1")
        assert await resumed.reconcile_sending(lookup)
        await resumed.drain()
        assert resumed.queue.count() == 0
        assert len(turns) == len(posts) == 1
        resumed.queue.close()
    asyncio.run(run())


def test_control_rejects_foreign_owner(tmp_path):
    import json
    from pathlib import Path
    from tempfile import TemporaryDirectory
    q = bridge.ChannelLedger(tmp_path, "channel-test", "owner")
    route = bridge.SessionChannels(q, "claude", None, None, None)
    async def run():
        with TemporaryDirectory() as root:
            async def verify(challenge):
                return challenge
            path = Path(root) / "control"
            import os
            allowed = set()
            server = await bridge.serve_channel_lab(route, path, verify, allowed)
            async with server:
                for owner, authorized in [("owner", False), ("foreign", True), ("owner", True)]:
                    if authorized:
                        allowed.add(os.getpid())
                    r, w = await asyncio.open_unix_connection(str(path))
                    request = dict(profile="channel-test", owner=owner, target="agy")
                    w.write(json.dumps(request).encode() + b"\n")
                    await w.drain()
                    reply = json.loads(await r.readline())
                    assert bool(reply.get("lab")) == (owner == "owner" and authorized)
                    w.close()
                    await w.wait_closed()
            assert route.status()["worker"] == "agy"
    asyncio.run(run())
    q.close()


def test_prior_unresolved_post_does_not_deadlock_switch_recovery(tmp_path):
    route = make_route(tmp_path, [], [])
    async def run():
        async def post(*args):
            raise TimeoutError
        route.post = post
        route.queue.reserve(event(1))
        with pytest.raises(TimeoutError):
            await route.drain()
        with pytest.raises(ValueError):
            await route.switch("agy", None)
        assert not route.status()["switching"]
    asyncio.run(run())
    route.queue.close()


def test_status_exposes_unpublished_operation_for_verified_abort(tmp_path):
    route = make_route(tmp_path, [], [])
    async def verify(challenge):
        raise TimeoutError
    with pytest.raises(TimeoutError):
        asyncio.run(route.switch("agy", verify))
    route.abort_switch(route.status()["operation"])
    assert not route.status()["switching"]
    route.queue.close()


def test_only_definite_refusal_reopens_route(tmp_path):
    route = make_route(tmp_path, [], [])
    async def verify(challenge):
        raise RuntimeError("unexpected verifier failure")
    with pytest.raises(RuntimeError):
        asyncio.run(route.switch("agy", verify))
    assert route.status()["switching"]
    route.abort_switch(route.status()["operation"])
    async def refused(challenge):
        raise bridge.CandidateRefused()
    with pytest.raises(bridge.CandidateRefused):
        asyncio.run(route.switch("agy", refused))
    assert not route.status()["switching"]
    route.queue.close()

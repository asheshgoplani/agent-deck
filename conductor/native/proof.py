"""Real harnesses with a disposable in-memory Discord transport."""
import argparse
import asyncio
import io
import json
import logging
import os
from pathlib import Path
import secrets
import sys
import time
from types import SimpleNamespace as NS

sys.path.insert(0, str(Path(__file__).resolve().parent))
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "internal/session"))
import conductor_bridge as bridge
from supervisor import Supervisor
from workers import AUTH, Workers


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


async def interactive(manager, dm):
    """Only local terminal input reaches the operator commands."""
    print("Use synthetic data only. Local commands: dm TEXT, switch agy|codex|claude, child, status, quit")
    while True:
        line = await asyncio.to_thread(sys.stdin.readline)
        if not line or line.strip() == "quit":
            return
        op, _, value = line.strip().partition(" ")
        if op == "switch" and value in AUTH:
            started = time.monotonic()
            result = await manager.cli(value)
            print(f"Active {result['worker']}  epoch {result['epoch']}  {time.monotonic()-started:.3f} s")
        elif op == "dm" and value.strip():
            before = len(dm.sent)
            number = 891 + 10 * before
            await manager.bot.on_message(dm.receive(number, value))
            replies = [msg for msg in dm.sent[before:]
                       if msg.reference and msg.reference.message_id == number]
            check(replies, "missing reference")
            worker = manager.route.status()["worker"]
            for msg in replies:
                print(worker, "reply to", number,
                      json.dumps(msg.content, ensure_ascii=True))
        elif op == "child" and not value:
            await manager.child()
            await manager.route.drain()
            await manager.inbox()
            check(not await manager.registry("inbox"), "pending report")
            print("Child completion acknowledged by", manager.route.status()["worker"])
        elif op == "status" and not value:
            result = await manager.cli("status")
            print(f"Active {result['worker']}  epoch {result['epoch']}  pending {result['pending']}")
        else:
            print("Unknown operator command. Use dm TEXT to send a message.")


async def offline(manager, base, full, manual):
    sys.modules["bridge"] = bridge
    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tests"))
    from test_channel_discord import DM
    from PIL import Image
    image = io.BytesIO()
    Image.new("RGB", (192, 192), "red").save(image, format="PNG")
    fixtures = {12: (base / "fixture.ogg").read_bytes(), 13: image.getvalue()}
    async def fetch(item):
        return fixtures[item.id]
    bridge._fetch_discord_media = fetch

    def file(key, mime):
        return NS(id=key, size=len(fixtures[key]), content_type=mime,
                  url=f"https://cdn.discordapp.com/attachments/5/{key}/sample")

    manager.attach(dict(account="9", room="5", sender="2"), 100, base / "speech-model")
    bot, route = manager.bot, manager.route
    dm = DM()
    bot._connection.user = NS(id=9)
    bot.get_channel = lambda _: dm
    await manager.recover(deferred=not manual)
    print("Enrolled private Claude conductor. Real workers, simulated Discord transport.")
    if manual:
        return await interactive(manager, dm)
    code = "LIME" + str(secrets.randbelow(900) + 100)
    prompts = [
        f"Our project code is {code}. Reply with only the project code after your receipt.",
        "Reply after the receipt with the project code from our conversation and the FIRST word "
        "in the attached voice transcript, uppercase, separated by one space.",
        "Reply after the receipt with the project code and the color of the attached image, "
        "uppercase, separated by one space.",
        "After the receipt copy latest_confirmed_reply verbatim, uppercase.",
    ]
    media = [[], [file(12,"audio/ogg")], [file(13,"image/png")], []]
    expected = [code, code + " HELLO", code + " RED", code + " RED"]
    ids = [101, 901, 911, 921]

    async def deliver(index):
        message = dm.receive(ids[index], prompts[index], media[index])
        for _ in range(2):
            await bot.on_message(message)

    async def overlap(proof):
        index = proof["epoch"] - 1
        await deliver(index)
        check(len(dm.sent) == index and route.status()["switching"], "switch barrier breached")

    manager.overlap = overlap
    stop = asyncio.Event()
    first, period = int(time.time()) + 1, 45
    if full:
        route.schedule("heartbeat", "pulse", first, period, "Check heartbeat PULSE")
        route.schedule("routine", "timer", first, period, "Scheduled check TIMER")
    async with asyncio.TaskGroup() as services:
        if full:
            services.create_task(manager.clock(stop))
            services.create_task(manager.dispatch(stop))
        try:
            await cycle(manager, full, first, period, deliver, dm, expected, ids)
        finally:
            stop.set()
    if full:
        # Simulate a supervisor loss during prepublication verification.
        # Release all resources and reopen the same private profile and DM.
        before = route.status()
        async def interrupted(challenge):
            raise TimeoutError
        try:
            await route.switch("codex", interrupted)
        except TimeoutError:
            pass
        check(route.status()["switching"], "missing recovery barrier")
        await manager.close()
        manager.reopen()
        await manager.enroll()
        manager.attach(dict(account="9", room="5", sender="2"), 100, base / "speech-model")
        manager.bot._connection.user = NS(id=9)
        manager.bot.get_channel = lambda _: dm
        await manager.recover()
        await manager.bot.catch_up()
        check(manager.route.status() == before and len(dm.sent) == 4, "failed recovery")
        print("PASS reopened private owner after interrupted switch, reverified Claude at epoch 4, no replay.")
        rows = manager.db.execute("""SELECT provider,message,state,ticket,native FROM events
            JOIN attempts USING(seq) ORDER BY seq""").fetchall()
        manifest = {(job, json.dumps([name, first + i * period]), i + 1)
                    for i in range(4) for job,name in (("heartbeat","pulse"),("routine","timer"))}
        actual = {(row["provider"], row["message"], json.loads(row["ticket"])["epoch"])
                  for row in rows if row["provider"] in ("heartbeat","routine")}
        children = [row for row in rows if row["provider"] == "child"]
        check(actual == manifest and len(rows) == 13 and len({r["native"] for r in rows}) == 13
              and all(r["state"] == "done" for r in rows), "timer manifest mismatch")
        check(len(children) == 1 and json.loads(children[0]["ticket"])["worker"] == "agy"
              and not await manager.registry("inbox"), "unconfirmed child report")
        print("PASS 4 real heartbeats, 4 real routine slots, 1 Codex child delivered once to agy.")
    check(manager.queue.count() == 0 and len({p.nonce for p in dm.sent}) == 4, "incomplete proof")
    print("PASS 4 referenced answers, 3 overlapping DMs replayed twice, 0 duplicates.")


async def cycle(manager, full, first, period, deliver, dm, expected, ids):
    route = manager.route
    for i, worker in enumerate(("claude", "agy", "codex", "claude")):
        due = first + i * period
        if full and i:
            check(time.time() < due, "previous turn overran proof clock")
            await asyncio.sleep(max(0, due - 1 - time.time()))
        if i:
            start = time.monotonic()
            result = await manager.cli(worker)
            elapsed = time.monotonic() - start
            check(result["worker"] == worker and result["epoch"] == i + 1 and
                  result["owner"] == manager.owner and not result["switching"], "wrong route")
            print(f"session switch <owner> --to {worker}  epoch {i+1}  {elapsed:.3f} s  DM queued")
            if full and i == 1:
                await manager.child()
            if not full:
                await route.drain()
        else:
            await deliver(i)
        if full:
            async with asyncio.timeout(period):
                while (manager.db.execute("SELECT MIN(due) FROM jobs").fetchone()[0] <= due
                       or manager.queue.count() or await manager.registry("inbox")):
                    await asyncio.sleep(.2)
            await manager.replay_reports()
            check(not await manager.registry("inbox"), "pending report")
            print(f"{worker}  heartbeat + routine UTC slot {due}  outstanding {manager.queue.count()}")
            if i == 1:
                print("Verified child retry before and after selective agy inbox acknowledgement.")
        check(len(dm.sent) == i + 1 and dm.sent[-1].reference.message_id == ids[i], "wrong reply reference")
        check(dm.sent[-1].content == expected[i], "incorrect context or media answer")
        print(f"{worker}  reference {ids[i]}  {expected[i]}  verified")


async def main(args):
    logging.disable(logging.CRITICAL)
    base = args.base
    root = Path.home()
    fleet = Workers(root, root / "keys", {k:Path(os.environ[k.upper()+"_BIN"]) for k in AUTH},
                    base / "channel-lab")
    manager = Supervisor(root, base / "channel-deck", fleet)
    try:
        print(time.strftime("%Y-%m-%d %H:%M:%S CEST"), "Real workers claude -> agy -> codex -> claude")
        await manager.enroll()
        if args.live:
            from live import live
            await live(manager, base, args.live)
        else:
            await offline(manager, base, args.full, args.interactive)
    finally:
        await manager.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("base", type=Path)
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--full", action="store_true")
    modes.add_argument("--interactive", action="store_true")
    modes.add_argument("--live", type=Path)
    args = parser.parse_args()
    if args.live:
        try:
            asyncio.run(main(args))
        except Exception as exc:
            print(f"Live proof stopped ({type(exc).__name__}). Check bot setup and the last confirmed step. No automatic resend.", file=sys.stderr)
            sys.exit(1)
    else:
        asyncio.run(main(args))

"""One private Discord application, one owner DM and exactly four proof steps."""
import asyncio
import fcntl
import json
import os
from pathlib import Path
import stat


def open_token(path):
    def private(info):
        return (stat.S_ISREG(info.st_mode) and info.st_uid == os.getuid() and info.st_nlink == 1
                and stat.S_IMODE(info.st_mode) == 0o600 and 0 < info.st_size <= 512)
    if not path.is_absolute():
        raise PermissionError("absolute token path required")
    before = path.lstat()
    if not private(before) or path.resolve(strict=True) != path.absolute():
        raise PermissionError("expected private token file")
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    try:
        current = os.fstat(fd)
        if not private(current) or not os.path.samestat(before, current):
            raise PermissionError("changed token file")
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return os.fdopen(fd, encoding="ascii")
    except BaseException:
        os.close(fd)
        raise


STEPS = (
    ("claude", "Send the text   Remember MAPLE. Reply MAPLE.", "MAPLE"),
    ("agy", "Send a voice note saying Hello. Leave the caption empty.", "MAPLE HELLO"),
    ("codex", "Attach proof-red.png unchanged, with no caption.", "MAPLE RED"),
    ("claude", "Send the text   Repeat your last reply.", "MAPLE RED"),
)


def proof_input(index, event, files):
    if index in (0, 3):
        expected = "Remember MAPLE. Reply MAPLE." if index == 0 else "Repeat your last reply."
        if files or event["text"].strip() != expected:
            raise ValueError("unexpected proof DM")
    elif event["text"].strip() or len(files) != 1 or files[0]["kind"] != ("voice" if index == 1 else "image"):
        raise ValueError("unexpected proof media")
    if index == 1:
        if files[0]["transcript"].lower().strip(" .,!?\n") != "hello":
            raise ValueError("unclear proof audio")
        event["text"] = "Reply with project code and spoken word without punctuation in uppercase separated by one space."
    if index == 2:
        # Exact staged bytes of the synthetic 196 x 196 RGB test image.
        if files[0]["sha256"] != "c7565dbc81249c5a7e2d1a6da6b1ecb15557af2ff1ab5909d37afa08c383f035":
            raise ValueError("unexpected proof image")
        event["text"] = "Reply with project code and image color without punctuation in uppercase separated by one space."
    return json.dumps(event)


async def live(manager, base, path):
    import discord
    with open_token(path) as file:
        token = file.read().strip()
        if not token or any(c.isspace() for c in token):
            raise PermissionError("empty token")
        async with discord.Client(intents=discord.Intents.none()) as probe:
            await probe.login(token)
            app = probe.application
            if (not app or app.name != "Deck Switch Lab" or app.team or app.owner.bot
                    or not probe.user.bot or probe.user.id != app.id):
                raise PermissionError("expected a disposable personal app")
            room = await probe.create_dm(app.owner)
            if not room.recipient or room.recipient.id != app.owner.id:
                raise PermissionError("unexpected recipient")
            binding = dict(account=str(probe.user.id), sender=str(app.owner.id), room=str(room.id))
            after = room.id
            async for msg in room.history(limit=1):
                after = msg.id
        manager.attach(binding, after, base / "speech-model")
        bot, db = manager.bot, manager.db
        route = manager.route
        original = route.turn

        async def guarded(ticket, envelope, files):
            index = ticket["epoch"] - 1
            if not 0 <= index < 4 or ticket["worker"] != STEPS[index][0] or ticket["seq"] != index + 1:
                raise PermissionError("unexpected proof step")
            data = proof_input(index, json.loads(envelope), files)
            return await original(ticket, data, files, expected=STEPS[index][2])
        route.turn = guarded
        await manager.recover(deferred=True)
        await bot.login(token)
        del token
        if str(bot.user.id) != binding["account"]:
            raise PermissionError("wrong account")

        def records():
            return db.execute("SELECT * FROM events ORDER BY seq").fetchall()

        async def wait_for_dm(index, final):
            async with asyncio.timeout(105):
                while True:
                    rows = records()
                    if len(rows) > index + 1:
                        raise ValueError("extra DM")
                    if len(rows) == index + 1:
                        state = rows[index]["state"]
                        if state == ("done" if final else "ready"):
                            return
                        if state in ("held", "revoked") or (not final and state != "staging"):
                            raise RuntimeError("unconfirmed DM")
                    if gateway.done():
                        raise RuntimeError("gateway exited")
                    await asyncio.sleep(.2)

        async def overlap(proof):
            i = proof["epoch"] - 1
            print(f"Switching to {proof['worker']}. {STEPS[i][1]}")
            await wait_for_dm(i, False)

        manager.overlap = overlap
        gateway = asyncio.create_task(bot.connect(reconnect=True))
        try:
            await asyncio.wait_for(bot.wait_until_ready(), 45)
            for i, (worker, instruction, _) in enumerate(STEPS):
                if i == 0:
                    print("Open your DM with the test bot.", instruction)
                else:
                    state = await manager.cli(worker)
                    if state["worker"] != worker or state["epoch"] != i + 1:
                        raise RuntimeError("wrong activation")
                    await route.drain()
                await wait_for_dm(i, True)
                row = db.execute("SELECT receipt FROM chunks WHERE seq=?", (i + 1,)).fetchone()
                if not row or not row["receipt"]:
                    raise RuntimeError("missing receipt")
                print(f"{worker}  DM {i+1}/4  referenced reply confirmed")
            await bot.catch_up()
            channel = await bot.destination()
            actual = [(m.id, m.reference.message_id if m.reference else None, m.content)
                      async for m in channel.history(after=discord.Object(id=after), limit=None, oldest_first=True)
                      if m.author.id == bot.user.id]
            expected = [(int(r["receipt"]), int(r["message"]), r["body"]) for r in db.execute(
                "SELECT receipt,message,body FROM chunks JOIN events USING(seq) ORDER BY seq,part")]
            if len(records()) != 4 or len(expected) != 4 or actual != expected or manager.queue.count():
                raise RuntimeError("history mismatch")
            print("PASS 4 live DMs, 4 history-confirmed replies, 3 mid-switch arrivals.")
        finally:
            gateway.cancel()
            await asyncio.gather(gateway, return_exceptions=True)
            await bot.close()

"""One private container and one native conversation per attempt. Linux lab only."""
import asyncio
import json
import os
from pathlib import Path
import re
import stat
import uuid

IMAGE = "ubuntu@sha256:541f4bc68ba6724c7bbf055e3f8e9fd1be134f690a5521a22e7904249ed82f09"
AUTH = {"claude": ".claude/.credentials.json", "codex": ".codex/auth.json",
        "agy": ".gemini/antigravity-cli/antigravity-oauth-token"}
DOCKER = ("/usr/bin/docker", "--host", f"unix:///run/user/{os.getuid()}/docker.sock")

AGY_HOOKS = {"isolated": {"PreToolUse": [{
    "matcher": "*",
    "hooks": [{"type": "command", "timeout": 5,
               "command": """printf '%s\\n' '{"decision":"deny","reason":"isolated worker tools disabled"}'"""}],
}]}}


# Fixed script. No shell substitution of channel text into code. Claude runs
# interactively in a private PTY. Its screen is never used for answer detection.
RUN = r'''
set -eu
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_AUTOUPDATER=1 TERM=xterm-256color
case "$1" in
claude)
    echo '{"hasCompletedOnboarding":true,"theme":"dark","projects":{"/work":{"hasTrustDialogAccepted":true,"hasCompletedProjectOnboarding":true}}}' >/root/.claude.json
    export SESSION="$2"
    exec script -qec 'stty rows 32 cols 110; exec /bin/claude --tools "" --strict-mcp-config --permission-mode dontAsk --model haiku --session-id "$SESSION" -- "$(cat /work/input)"' /dev/null
    ;;
agy)
    exec /bin/agy --no-server --mode plan --disable-slash-commands --output-format stream-json --print "$(cat /work/input)"
    ;;
codex)
    shift 2
    exec /bin/codex exec --skip-git-repo-check --sandbox read-only --disable shell_tool -c 'model_reasoning_effort="low"' --json "$@" - < /work/input
    ;;
esac
'''


def checked_reply(answer, attempt):
    parts = answer.strip().split(maxsplit=1)
    if len(parts) != 2 or parts[0] != attempt or not parts[1].strip():
        raise ValueError("unmatched native attempt")
    return parts[1].strip()


def codex_result(output, attempt):
    rows = [json.loads(line) for line in output.splitlines()]
    # The CLI can emit startup diagnostics before it starts a turn.
    while len(rows) > 1 and rows[1].get("type") == "item.completed" and rows[1]["item"]["type"] == "error":
        rows.pop(1)
    if [r["type"] for r in rows] != [
            "thread.started", "turn.started", "item.completed", "turn.completed"]:
        raise ValueError("incomplete or unexpected Codex turn")
    item = rows[2]["item"]
    if item["type"] != "agent_message" or not rows[3].get("usage"):
        raise ValueError("missing final Codex answer")
    return str(uuid.UUID(rows[0]["thread_id"])), checked_reply(item["text"], attempt)


def claude_result(data, session, prompt, attempt):
    parent = None
    answer = None
    assistant_id = None
    finished = False
    for line in data.splitlines(keepends=True):
        if not line.endswith(b"\n"):
            return None
        row = json.loads(line)
        if row.get("type") == "system" and row.get("subtype") == "turn_duration":
            if (not answer or finished or row.get("sessionId") != session or row.get("isSidechain")
                    or row.get("parentUuid") != parent):
                raise ValueError("unmatched Claude turn boundary")
            finished = True
            continue
        if row.get("type") not in {"user", "attachment", "assistant"}:
            continue
        if finished:
            raise ValueError("additional Claude turn")
        if row.get("sessionId") != session or row.get("isSidechain"):
            raise ValueError("wrong Claude session")
        if row["type"] == "user":
            if parent or row.get("parentUuid") or row["message"]["content"] != prompt:
                raise ValueError("unexpected Claude input")
        elif not parent or row.get("parentUuid") != parent:
            raise ValueError("broken Claude chain")
        elif row["type"] == "assistant":
            msg = row["message"]
            if assistant_id and assistant_id != msg["id"]:
                raise ValueError("unexpected Claude message")
            assistant_id = msg["id"]
            if answer or row.get("isApiErrorMessage") or msg.get("stop_reason") != "end_turn":
                raise ValueError("incomplete Claude turn")
            if any(part["type"] not in ("text", "thinking", "redacted_thinking") for part in msg["content"]):
                raise ValueError("unexpected Claude tool")
            text = "".join(p["text"] for p in msg["content"] if p["type"] == "text")
            # Interactive Claude can emit a thinking-only end_turn record
            # immediately before the text block with the same message ID.
            if text:
                answer = (session, checked_reply(text, attempt))
        parent = row["uuid"]
    return answer if finished else None


def bind(source, target, writable=False):
    if source.resolve(strict=True) != source or "," in str(source):
        raise ValueError("invalid worker mount")
    return ["--mount", f"type=bind,src={source},dst={target}" + ("" if writable else ",readonly")]


async def bounded_output(reader, limit=2 << 20):
    data = bytearray()
    while part := await reader.read(65536):
        if len(data) + len(part) > limit:
            raise RuntimeError("native output exceeds budget")
        data.extend(part)
    return bytes(data)


def transcript_data(history, session):
    # Reject redirected, non-regular or oversized native logs before parsing.
    try:
        folder = os.open(history / "-work", os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            fd = os.open(session + ".jsonl", os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=folder)
        finally:
            os.close(folder)
    except FileNotFoundError:
        return None
    with os.fdopen(fd, "rb") as file:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or info.st_uid != os.getuid():
            raise ValueError("invalid native transcript")
        data = file.read((2 << 20) + 1)
        if len(data) > 2 << 20:
            raise ValueError("native transcript exceeds budget")
        return data


async def command(*args, data=b"", timeout=15):
    proc = await asyncio.create_subprocess_exec(*args, stdin=asyncio.subprocess.PIPE,
                                               stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.DEVNULL)
    try:
        out, _ = await asyncio.wait_for(proc.communicate(data), timeout)
        if proc.returncode:
            raise RuntimeError(f"{Path(args[0]).name} failed ({proc.returncode})")
        return out
    finally:
        if proc.returncode is None:
            proc.kill()
            await proc.wait()


class Workers:
    def __init__(self, base, keys, binaries, helper):
        self.base, self.keys, self.binaries, self.helper = base, keys, binaries, helper

    async def preflight(self):
        opts = json.loads(await command(*DOCKER, "info", "--format", "{{json .SecurityOptions}}"))
        if "name=rootless" not in opts:
            raise RuntimeError("rootless Docker required")
        for worker in AUTH:
            key = (self.keys / worker).lstat()
            if (not stat.S_ISREG(key.st_mode) or stat.S_IMODE(key.st_mode) != 0o400
                    or key.st_nlink != 1 or key.st_uid != os.getuid() or not key.st_size):
                raise PermissionError("private read-only CLI authorization required")

    async def run(self, worker, attempt, task, user, images=()):
        if not re.fullmatch("[a-f0-9]{32}", attempt) or worker not in AUTH:
            raise ValueError("invalid launch")
        prompt = ("No tools. Do not execute commands. Only respond in plain text. "
                  "Start the answer with this exact receipt and a space: " + attempt +
                  " followed by your answer. Do not omit the receipt.\n" + task).strip()
        if len(prompt.encode()) > 100000 or "\0" in prompt:
            raise ValueError("prompt exceeds worker budget")
        path = self.base / attempt
        path.mkdir(mode=0o700)
        work = path / "work"
        work.mkdir(mode=0o700)
        (work / "input").write_text(prompt)
        session = str(uuid.uuid4())
        args = [*DOCKER, "run", "--rm", "--pull=never", "--init", "--read-only",
                "--ulimit", "fsize=8388608:8388608", "--pids-limit", "256",
                "--log-driver=none", "--cap-drop=ALL", "--security-opt=no-new-privileges",
                "--tmpfs", "/tmp:exec,size=512m", "--tmpfs", "/root:exec,size=512m",
                "--cidfile", str(path / "cid"), "-i", "-w", "/work"]
        args += bind(Path("/etc/ssl/certs/ca-certificates.crt"), "/etc/ssl/certs/ca-certificates.crt")
        args += bind(self.binaries[worker], f"/bin/{worker}")
        args += bind(self.keys / worker, f"/root/{AUTH[worker]}")
        args += bind(work, "/work")
        if worker == "claude":
            history = path / "history"
            history.mkdir(mode=0o700)
            args += bind(history, "/root/.claude/projects", writable=True)
        if worker == "agy":
            (path / "hooks.json").write_text(json.dumps(AGY_HOOKS))
            args += bind(path / "hooks.json", "/root/.gemini/config/hooks.json")
        image_args = []
        if images and worker != "codex":
            raise ValueError("native image input requires Codex")
        for i, image in enumerate(images):
            if image.suffix not in (".png", ".jpeg", ".jpg", ".webp"):
                raise ValueError("unexpected image suffix")
            name = f"/image{i}{image.suffix}"
            args += bind(image, name)
            image_args.extend(["--image", name])
        args.extend([IMAGE, "timeout", "-k", "2", "100", "bash", "-c", RUN, "worker",
                     worker, session, *image_args])
        proc = await asyncio.create_subprocess_exec(
            *args, stdin=asyncio.subprocess.PIPE,
            stdout=asyncio.subprocess.DEVNULL if worker == "claude" else asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.DEVNULL)
        claude_answer = None
        try:
            async with asyncio.timeout(95):
                if worker == "claude":
                    while proc.returncode is None:
                        await asyncio.sleep(.1)
                        if proc.returncode is not None:
                            break
                        data = transcript_data(history, session)
                        if data:
                            claude_answer = claude_result(data, session, prompt, attempt)
                            if claude_answer:
                                return claude_answer
                    if proc.returncode:
                        raise RuntimeError(f"Claude failed before confirmation (exit {proc.returncode})")
                    data = transcript_data(history, session)
                    if data:
                        claude_answer = claude_result(data, session, prompt, attempt)
                        if claude_answer:
                            return claude_answer
                    raise RuntimeError("Claude exited before confirmation")
                proc.stdin.close()
                output = await bounded_output(proc.stdout)
                if await proc.wait():
                    raise RuntimeError(f"{worker} failed before confirmation (exit {proc.returncode})")
                if worker == "codex":
                    return codex_result(output, attempt)
                data = dict(action="agy", attempt=attempt, text=user, stream=output.decode())
                result = json.loads(await command(self.helper, data=json.dumps(data).encode()))
                if result["exchange"]["user"] != user:
                    raise ValueError("wrong agy projection")
                return str(uuid.UUID(result["native"])), result["exchange"]["assistant"]
        finally:
            if proc.returncode is None:
                try:
                    # The engine writes the CID after create. Its in-container
                    # watchdog also terminates a launch if the client disappears.
                    for _ in range(20):
                        if (path / "cid").exists() or proc.returncode is not None:
                            break
                        await asyncio.sleep(.05)
                    if proc.returncode is None and not (path / "cid").exists():
                        raise RuntimeError("unconfirmed container launch, hold attempt")
                    if proc.returncode is None:
                        cid = (path / "cid").read_text().strip()
                        if not re.fullmatch("[a-f0-9]{64}", cid):
                            raise RuntimeError("unconfirmed container identity")
                        # A failed stop cannot authorize completion. Keep the claim held.
                        await command(*DOCKER, "stop", "-t", "1", cid)
                finally:
                    try:
                        if proc.stdout:
                            async with asyncio.timeout(5):
                                while await proc.stdout.read(65536):
                                    pass
                        await asyncio.wait_for(proc.wait(), 8)
                    except TimeoutError:
                        if proc.returncode is None:
                            proc.kill()
                        await proc.wait()
                        raise RuntimeError("unconfirmed worker shutdown") from None

            if claude_answer:
                # The container has stopped. Confirm that shutdown did not
                # append a second answer or replace the verified turn.
                final = transcript_data(history, session)
                if not final or claude_result(final, session, prompt, attempt) != claude_answer:
                    raise RuntimeError("Claude transcript changed at shutdown")

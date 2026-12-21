"""Run with python3 -m unittest discover -s internal/session -p test_bridge_media.py.

The positive decoding tests use Pillow and PyAV. No Discord account is needed.
"""
import base64
import hashlib
import importlib.util
import os
from pathlib import Path
import stat
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import AsyncMock, Mock, patch


def load_bridge():
    spec = importlib.util.spec_from_file_location("test_bridge", Path(__file__).with_name("conductor_bridge.py"))
    bridge = importlib.util.module_from_spec(spec)
    with tempfile.TemporaryDirectory() as home, patch.dict(os.environ, {"HOME": home}, clear=True), \
            patch.dict(sys.modules, {"toml": SimpleNamespace()}):
        spec.loader.exec_module(bridge)
    return bridge


bridge = load_bridge()
PNG = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
)
# 20 ms of silent mono Opus.
OGG = base64.b64decode(
    "T2dnUwACAAAAAAAAAADsf3uIAAAAAIFydHEBE09wdXNIZWFkAQE4AYC7AAAAAABPZ2dTAAAAAAAAAAAAAOx/e4gBAAAA"
    "JpoiXQE2T3B1c1RhZ3MNAAAATGF2ZjYzLjE2LjEwMAEAAAAVAAAAZW5jb2Rlcj1MYXZmNjMuMTYuMTAwT2dnUwAE"
    "MAYAAAAAAADsf3uIAgAAAIAciAUCAwP4//74//4="
)


def attachment(key, mime, body):
    return SimpleNamespace(
        id=key, content_type=mime, size=len(body), filename="../../outside",
        url=f"https://cdn.discordapp.com/attachments/5/{key}/sample?ex=expiry",
    )


class DiscordMedia(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name).resolve()
        self.photo = attachment(1, "image/png", PNG)
        self.voice = attachment(2, "audio/ogg; codecs=opus", OGG)

    @unittest.skipUnless(importlib.util.find_spec("PIL") and importlib.util.find_spec("av"), "install Pillow and av")
    async def test_captionless_batch_is_private_complete_and_synced(self):
        def transcribe(path):
            self.assertEqual(path.read_bytes(), OGG)
            return " spoken example "

        fetch = AsyncMock(side_effect=[PNG, OGG])
        with patch.object(os, "fsync", wraps=os.fsync) as sync:
            items = await bridge.stage_discord_media(
                [self.photo, self.voice], self.directory, transcribe, fetch=fetch)
        self.assertGreaterEqual(sync.call_count, 3)
        self.assertEqual([i["kind"] for i in items], ["image", "voice"])
        self.assertEqual([i["transcript"] for i in items], ["", "spoken example"])
        for i, raw in enumerate((PNG, OGG)):
            path = Path(items[i]["path"])
            self.assertEqual(items[i]["id"], str(i + 1))
            self.assertEqual(path.parent, self.directory)
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
            self.assertEqual(path.read_bytes(), raw)
            self.assertEqual(hashlib.sha256(raw).hexdigest(), items[i]["sha256"])

    async def test_bad_manifest_refused_before_download(self):
        for key, value in [("url", "https://cdn.discordapp.com.example/attachments/5/2/x"),
                           ("url", "https://cdn.discordapp.com/attachments/5/3/x"),
                           ("size", 100_000_000), ("content_type", "text/plain")]:
            bad = SimpleNamespace(**{**vars(self.voice), key: value})
            fetch = AsyncMock()
            with self.assertRaises(ValueError):
                await bridge.stage_discord_media([self.photo, bad], self.directory, str, fetch=fetch)
            fetch.assert_not_called()

    async def test_no_fetch_into_symlink_or_shared_directory(self):
        link = self.directory / "link"
        link.symlink_to(self.directory)
        self.directory.chmod(0o755)
        fetch = AsyncMock()
        for directory in (link, self.directory):
            with self.assertRaises(ValueError):
                await bridge.stage_discord_media([self.photo], directory, str, fetch=fetch)
        fetch.assert_not_called()

    async def test_size_mismatch_never_reaches_transcriber(self):
        transcribe = Mock()
        with self.assertRaises(ValueError):
            await bridge.stage_discord_media(
                [self.voice], self.directory, transcribe, fetch=AsyncMock(return_value=OGG + b"x"))
        transcribe.assert_not_called()

    @unittest.skipUnless(importlib.util.find_spec("PIL") and importlib.util.find_spec("av"), "install Pillow and av")
    async def test_bad_second_file_or_blank_speech_leaves_no_partial_batch(self):
        for body in [bytes(len(OGG)), OGG]:
            with self.assertRaises(ValueError):
                await bridge.stage_discord_media(
                    [self.photo, self.voice], self.directory, lambda _: " ",
                    fetch=AsyncMock(side_effect=[PNG, body]))
            self.assertEqual(list(self.directory.iterdir()), [])

    async def test_redirect_and_oversized_download_fail_without_url_in_error(self):
        async def oversized(_):
            yield PNG
            yield b"x"

        for status in (302, 200):
            response = SimpleNamespace(
                status=status,
                content_length=None,
                content=SimpleNamespace(iter_chunked=oversized),
            )
            client = AsyncMock()
            client.get = Mock()
            response_context = AsyncMock()
            response_context.__aenter__.return_value = response
            client.get.return_value = response_context
            session = Mock()
            session.return_value.__aenter__ = AsyncMock(return_value=client)
            session.return_value.__aexit__ = AsyncMock(return_value=False)
            fake = SimpleNamespace(ClientSession=session, ClientTimeout=Mock(), DummyCookieJar=Mock())
            with patch.dict(sys.modules, {"aiohttp": fake}):
                with self.assertRaisesRegex(ValueError, "^Discord attachment download failed$"):
                    await bridge.stage_discord_media([self.photo], self.directory, None)
            client.get.assert_called_once_with(self.photo.url, allow_redirects=False)
            self.assertFalse(session.call_args.kwargs["trust_env"])
            self.assertFalse(session.call_args.kwargs["auto_decompress"])

    def test_local_transcriber_uses_isolated_process_and_offline_model(self):
        path = self.directory / "recording.ogg"
        path.write_bytes(OGG)
        with patch.object(bridge.subprocess, "run", return_value=SimpleNamespace(stdout=b"hello\n")) as run:
            self.assertEqual(bridge.transcribe_local_voice(path, model_dir=self.directory), "hello")
        command = run.call_args.args[0]
        self.assertEqual(command[:3], [sys.executable, "-I", "-c"])
        self.assertEqual(command[-2:], [str(self.directory), str(path)])
        self.assertEqual(run.call_args.kwargs["env"], {"PATH": os.defpath, "HF_HUB_OFFLINE": "1"})
        self.assertLessEqual(run.call_args.kwargs["timeout"], 120)

class DecodeBoundary(unittest.TestCase):
    def test_decode_receives_no_gateway_environment(self):
        with patch.object(bridge.subprocess, "run", return_value=SimpleNamespace(returncode=0)) as run:
            bridge._validate_discord_media(PNG, "png")
        self.assertEqual(run.call_args.kwargs["env"], {"PATH": os.defpath})
        self.assertEqual(run.call_args.kwargs["input"], PNG)
        self.assertLessEqual(run.call_args.kwargs["timeout"], 30)

import asyncio
import io
from pathlib import Path
import threading
import unittest
import wave

from impo_devices.xiaoxin_asr import CloudASR


def audio():
    output = io.BytesIO()
    with wave.open(output, "wb") as target:
        target.setparams((1, 2, 16000, 0, "NONE", ""))
        target.writeframes(b"\0" * 32000)
    return output.getvalue()


class ASRTests(unittest.IsolatedAsyncioTestCase):
    async def test_invalid_audio_and_unprepared_model_are_rejected(self):
        asr = CloudASR(Path("/test-only-model-not-loaded"))
        with self.assertRaises(ValueError):
            await asr.transcribe(b"bad")
        with self.assertRaisesRegex(RuntimeError, "not_ready"):
            await asr.transcribe(audio())

    async def test_cancelled_turn_cannot_run_a_second_decode_concurrently(self):
        asr = CloudASR(Path("/test-only-model-not-loaded"))
        asr.model = object()
        entered, release = threading.Event(), threading.Event()
        calls = []

        def decode(_):
            calls.append(1)
            if len(calls) == 1:
                entered.set()
                if not release.wait(2):
                    raise TimeoutError("test decode did not release")
            return "识别测试"

        asr._decode = decode
        first = asyncio.create_task(asr.transcribe(audio()))
        try:
            self.assertTrue(await asyncio.to_thread(entered.wait, 1))
            first.cancel()
            with self.assertRaises(asyncio.CancelledError):
                await first
            second = asyncio.create_task(asr.transcribe(audio()))
            await asyncio.sleep(.02)
            self.assertEqual(len(calls), 1)
            release.set()
            self.assertEqual(await second, "识别测试")
            self.assertEqual(len(calls), 2)
        finally:
            release.set()

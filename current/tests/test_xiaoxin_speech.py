import asyncio
import base64
import io
import json
import unittest
import wave
from types import SimpleNamespace
from unittest.mock import AsyncMock

from impo_devices.xiaoxin_audio import OpusInput
from impo_devices.xiaoxin_gateway import Peer
from impo_devices.xiaoxin_speech import speech_segments


def audio():
    output = io.BytesIO()
    with wave.open(output, "wb") as target:
        target.setparams((1, 2, 16000, 0, "NONE", ""))
        target.writeframes(b"\0\0" * 3840)
    return output.getvalue()


TEXT = "现在共有三台设备在线。分别是小新、乐迪和客厅电视。"


class Socket:
    def __init__(self):
        self.rows = []
        self.audio_started = asyncio.Event()

    async def send(self, value):
        self.rows.append(value)
        if isinstance(value, bytes):
            self.audio_started.set()

    def control(self):
        return [json.loads(row) for row in self.rows if isinstance(row, str)]


class SpeechTests(unittest.IsolatedAsyncioTestCase):
    async def test_disabled_candidate_uses_complete_reply_path(self):
        peer, socket, backend = self.setup_peer()
        backend.segmented_speech_enabled = False
        backend.reply.return_value = {"ok": True, "text": TEXT, "audio_base64": base64.b64encode(audio()).decode()}
        await peer.respond(0, audio(), transcript="查询在线设备")
        backend.reply.assert_awaited_once()
        backend.reply_text.assert_not_awaited()
        backend.synthesize_segment.assert_not_awaited()
        self.assertEqual(peer.last["state"], "written_to_socket")

    def test_split_preserves_exact_answer_and_keeps_two_request_bound(self):
        self.assertEqual(speech_segments(TEXT), ["现在共有三台设备在线。", "分别是小新、乐迪和客厅电视。"])
        for text in ("收到。", "设备文档 https://example.com/devices", "设备数量为123,456.78台并且状态未知", TEXT * 50):
            parts = speech_segments(text)
            self.assertLessEqual(len(parts), 2)
            self.assertEqual("".join(parts), text)
        self.assertEqual(len(speech_segments("设备数量为123,456.78台并且状态未知")), 1)

    def setup_peer(self, *, tail_error=False, first_error=False):
        socket = Socket()
        self.release = asyncio.Event()
        self.tail_cancelled = asyncio.Event()

        async def segment(text, deadline):
            if text == speech_segments(TEXT)[0]:
                if first_error:
                    raise RuntimeError("TTS unavailable")
            else:
                try:
                    await self.release.wait()
                except asyncio.CancelledError:
                    self.tail_cancelled.set()
                    raise
                if tail_error:
                    raise RuntimeError("tail unavailable")
            return audio()

        backend = SimpleNamespace(segmented_speech_enabled=True, reply=AsyncMock(), synthesize_segment=AsyncMock(side_effect=segment),
            reply_text=AsyncMock(return_value={"ok": True, "text": TEXT, "synthesis_deferred": True,
                "metadata": {"timing_ms": {"agent": 8350, "tts": 0}}}))
        peer = Peer(socket, backend, pace=False)
        peer.ready = True
        return peer, socket, backend

    async def test_first_audio_precedes_unfinished_tail_and_subtitles_are_complete(self):
        peer, socket, backend = self.setup_peer()
        peer.task = asyncio.create_task(peer.respond(0, audio(), transcript="查询在线设备"))
        await asyncio.wait_for(socket.audio_started.wait(), 3)
        self.assertFalse(peer.task.done())
        self.assertFalse(self.release.is_set())
        self.assertEqual([r.get("state") for r in socket.control() if r["type"] == "tts"].count("start"), 1)
        self.release.set()
        await peer.task
        backend.reply.assert_not_called()
        backend.reply_text.assert_awaited_once()
        self.assertEqual(backend.synthesize_segment.await_count, 2)
        self.assertEqual(peer.last["state"], "written_to_socket")
        self.assertEqual(peer.last["tts_segments"], 2)
        self.assertEqual(peer.last["backend_timing_ms"]["agent"], 8350)
        self.assertFalse(peer.last["physical_playback_verified"])
        control = socket.control()
        self.assertEqual([r.get("state") for r in control if r["type"] == "tts"].count("stop"), 1)
        self.assertEqual("".join(r["text"] for r in control if "text" in r), TEXT)
        decoder = OpusInput()
        for row in socket.rows:
            if isinstance(row, bytes):
                decoder.feed(row)
        self.assertTrue(decoder.wav())

    async def test_wake_cancels_owned_synthesis_and_late_tail_never_plays(self):
        peer, socket, backend = self.setup_peer()
        peer.task = asyncio.create_task(peer.respond(0, audio(), transcript="查询在线设备"))
        await asyncio.wait_for(socket.audio_started.wait(), 3)
        await peer.control({"type": "abort"})
        await asyncio.wait_for(self.tail_cancelled.wait(), 1)
        before = list(socket.rows)
        self.release.set()
        await asyncio.sleep(0)
        self.assertEqual(socket.rows, before)
        backend.reply_text.assert_awaited_once()
        backend.reply.assert_not_called()
        self.assertEqual(socket.control()[-1]["state"], "stop")

    async def test_tail_failure_is_partial_and_not_retried(self):
        peer, socket, backend = self.setup_peer(tail_error=True)
        task = asyncio.create_task(peer.respond(0, audio(), transcript="查询在线设备"))
        await asyncio.wait_for(socket.audio_started.wait(), 3)
        self.release.set()
        await task
        self.assertEqual(peer.last["state"], "unknown")
        self.assertTrue(peer.last["partial_audio_written"])
        self.assertFalse(peer.last["task_retried"])
        self.assertEqual(socket.control()[-1]["state"], "stop")
        backend.reply_text.assert_awaited_once()
        self.assertEqual(backend.synthesize_segment.await_count, 2)

    async def test_first_failure_cancels_tail_without_sending_audio(self):
        peer, socket, backend = self.setup_peer(first_error=True)
        await peer.respond(0, audio(), transcript="查询在线设备")
        self.assertFalse(any(isinstance(row, bytes) for row in socket.rows))
        self.assertTrue(self.tail_cancelled.is_set())
        self.assertEqual(peer.last["state"], "unknown")
        backend.reply_text.assert_awaited_once()

    async def test_tail_finishing_first_cannot_change_playback_order(self):
        peer, socket, backend = self.setup_peer()
        first_release, tail_done = asyncio.Event(), asyncio.Event()
        async def segment(text, deadline):
            if text == speech_segments(TEXT)[0]:
                await first_release.wait()
            else:
                tail_done.set()
            return audio()
        backend.synthesize_segment.side_effect = segment
        task = asyncio.create_task(peer.respond(0, audio(), transcript="查询在线设备"))
        await asyncio.wait_for(tail_done.wait(), 1)
        self.assertEqual(socket.rows, [])
        first_release.set()
        await task
        self.assertEqual("".join(r["text"] for r in socket.control() if "text" in r), TEXT)

    async def test_short_answer_needs_only_one_synthesis_request(self):
        peer, socket, backend = self.setup_peer()
        backend.reply_text.return_value["text"] = "收到。"
        backend.synthesize_segment.side_effect = None
        backend.synthesize_segment.return_value = audio()
        await peer.respond(0, audio(), transcript="测试")
        backend.synthesize_segment.assert_awaited_once()
        self.assertEqual(peer.last["tts_segments"], 1)
        self.assertEqual(peer.last["state"], "written_to_socket")

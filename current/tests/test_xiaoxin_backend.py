import asyncio
import io
import json
import unittest
import wave
import tempfile
import uuid
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock, patch

from impo_devices.xiaoxin_backend import XiaoxinVoiceWorker, device_diagnostic
from impo_devices.authorize import save_private
from reachy_impo_voice import HTTPError


def audio():
    output = io.BytesIO()
    with wave.open(output, "wb") as target:
        target.setparams((1, 2, 16000, 0, "NONE", ""))
        target.writeframes(b"\0" * 32000)
    return output.getvalue()


class TranscriptionTests(unittest.IsolatedAsyncioTestCase):
    async def test_final_text_defers_speech_without_repeating_agent_submission(self):
        from unittest.mock import Mock
        with tempfile.TemporaryDirectory() as directory:
            worker = XiaoxinVoiceWorker(SimpleNamespace(), account_ref="test-vm", node_id="test-node",
                state=Path(directory), socket_path=Path(directory) / "unused.sock")
            channel = SimpleNamespace(start=AsyncMock(), close=AsyncMock(), _headers=lambda **kw: [],
                _queue=Mock(), next_reply=AsyncMock(return_value={"text": "现在有三台设备在线。", "message_id": "answer"}))
            def create(session, reducer):
                channel.reducer = reducer
                channel.close_turn = lambda key, reason: reducer.close(key, reason=reason)
                return channel
            request = AsyncMock(side_effect=[b'{"message_id":"user-message-1"}', b'{"message_id":"user-message-2"}'])
            synthesis = AsyncMock(return_value=b"original-audio")
            try:
                with patch("reachy_impo_voice.ChatChannel", side_effect=create), patch("reachy_impo_voice.post", request), \
                        patch.object(worker, "synthesize_reply", synthesis):
                    key = str(uuid.uuid4())
                    result = await worker.reply_text(key, audio(), transcript="哪些设备在线")
                    self.assertTrue(result["ok"])
                    self.assertTrue(result["synthesis_deferred"])
                    self.assertNotIn("audio_base64", result)
                    synthesis.assert_not_awaited()
                    request.assert_awaited_once()
                    duplicate = await worker.reply_text(key, audio(), transcript="哪些设备在线")
                    self.assertTrue(duplicate["duplicate"])
                    request.assert_awaited_once()
                    normal = await worker.reply(str(uuid.uuid4()), audio(), transcript="普通完整回复")
                    self.assertTrue(normal["ok"])
                    self.assertEqual(normal["audio_base64"], "b3JpZ2luYWwtYXVkaW8=")
                    synthesis.assert_awaited_once()
            finally:
                await worker.close()

    async def test_xiaoxin_tts_requests_mp3_without_mutating_shared_headers(self):
        from impo_devices.sdk import sdk_imports
        sdk_imports()
        from impogadget.noise import Header
        headers = [Header("Content-Type", "application/json"), Header("Accept", "audio/wav")]
        request = AsyncMock(return_value=b"bounded-mp3-body")
        with patch("reachy_impo_voice.post", request):
            result = await self.worker().synthesize_reply("测试语音", headers, asyncio.get_running_loop().time() + 3)
        self.assertEqual(result, b"bounded-mp3-body")
        self.assertEqual(headers[-1].value, "audio/wav")
        passed = request.await_args.args[3]
        self.assertEqual([(h.key, h.value) for h in passed if h.key.lower() == "accept"], [("accept", "audio/mpeg")])

    async def test_read_only_device_probe_paginates_and_bounded_samples_once(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            key = "b04865b0-51d6-40d7-a502-607a1ec39df0"
            save_private(root / "mcp-probe-request.json", {"id": key, "sample_seconds": 1})
            request = AsyncMock(side_effect=[
                {"tools": [{"name": "self.get_device_status"}], "nextCursor": "self.chat.exit"},
                {"tools": [{"name": "self.chat.exit"}]},
                {"content": [{"type": "text", "text": {"impo_state": {"fsm": 3}}}]},
                {"content": [{"type": "text", "text": {"impo_state": {"fsm": 6}}}]},
            ])
            gateway = SimpleNamespace(peer=SimpleNamespace(ready=True, read_mcp=request))
            with patch("impo_devices.xiaoxin_backend.asyncio.sleep", new=AsyncMock()):
                await device_diagnostic(gateway, root)
            state = json.loads((root / "mcp-probe-result.json").read_text())
            self.assertEqual(state["state"], "passed")
            self.assertEqual(len(state["tool_pages"]), 2)
            self.assertEqual(len(state["samples"]), 1)
            for call in request.await_args_list:
                method, params = call.args
                self.assertTrue(method == "tools/list" or
                                method == "tools/call" and params["name"] == "self.get_device_status")
            await device_diagnostic(gateway, root)
            self.assertEqual(request.await_count, 4)

    async def test_device_sampling_rejects_unbounded_duration_without_any_command(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            save_private(root / "mcp-probe-request.json", {
                "id": "b04865b0-51d6-40d7-a502-607a1ec39df0", "sample_seconds": 61})
            command = AsyncMock()
            with self.assertRaisesRegex(ValueError, "bounded_device_sample"):
                await device_diagnostic(SimpleNamespace(peer=SimpleNamespace(ready=True, read_mcp=command)), root)
            command.assert_not_called()

    def worker(self):
        worker = XiaoxinVoiceWorker.__new__(XiaoxinVoiceWorker)
        worker.session = object()
        return worker

    async def test_transcription_does_not_submit_an_agent_task(self):
        worker = self.worker()
        request = AsyncMock(return_value=json.dumps({"text": "你去应诺看看哪些设备在线"}).encode())
        with patch("impo_devices.xiaoxin_backend.post", request):
            self.assertEqual(await worker.transcribe(audio()), "你去应诺看看哪些设备在线")
        self.assertEqual(request.await_count, 1)
        args = request.await_args.args
        self.assertIs(args[0], worker.session)
        self.assertEqual(args[1], "/voice/transcriptions")
        body = json.loads(args[2])
        self.assertEqual(set(body), {"audio", "mimeType"})
        self.assertEqual(body["mimeType"], "audio/wav")

    async def test_unavailable_endpoint_does_not_fall_back_to_chat(self):
        request = AsyncMock(side_effect=HTTPError(404, b"{}"))
        with patch("impo_devices.xiaoxin_backend.post", request):
            with self.assertRaises(HTTPError):
                await self.worker().transcribe(audio())
        self.assertEqual(request.await_count, 1)

    async def test_invalid_audio_is_not_sent_and_empty_transcript_is_rejected(self):
        request = AsyncMock(return_value=b'{"text":""}')
        with patch("impo_devices.xiaoxin_backend.post", request):
            with self.assertRaises(ValueError):
                await self.worker().transcribe(b"bad")
            request.assert_not_called()
            with self.assertRaisesRegex(ValueError, "empty_transcription"):
                await self.worker().transcribe(audio())

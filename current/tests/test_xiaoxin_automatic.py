import asyncio
import base64
from contextlib import asynccontextmanager
import io
import json
import math
import struct
import time
import unittest
from unittest.mock import patch
import wave

from websockets.asyncio.client import connect
from websockets.asyncio.server import serve

from impo_devices.xiaoxin_automatic import AutomaticPeer
from impo_devices.xiaoxin_audio import encode_reply
from impo_devices.xiaoxin_gateway import Gateway, PROFILE


def wav(tail_silence=0):
    output = io.BytesIO()
    with wave.open(output, "wb") as target:
        target.setparams((1, 2, 16000, 0, "NONE", ""))
        target.writeframes(b"".join(struct.pack("<h", int(6000 * math.sin(2 * math.pi * 440 * i / 16000))) for i in range(9600)))
        if tail_silence:
            target.writeframes(b"\0" * round(16000 * tail_silence * 2))
    return output.getvalue()


class Native:
    def __init__(self, *_):
        self.sent = []
        self.output = asyncio.Queue()
        self.closed = False

    async def connect(self, hello):
        return {"type": "hello", "session_id": "native-id", "audio_params": PROFILE}

    async def send(self, frame):
        self.sent.append(frame)
        if isinstance(frame, dict) and frame.get("type") == "listen" and frame.get("state") == "detect":
            for value in ({"type": "tts", "state": "start"},
                          {"type": "tts", "state": "sentence_start", "text": "我在，请说。"},
                          b"original-native-wake", {"type": "tts", "state": "stop"}):
                await self.output.put(value if isinstance(value, bytes) else json.dumps(value))
        if isinstance(frame, dict) and frame.get("type") == "listen" and frame.get("state") == "stop":
            for value in ({"type": "tts", "state": "start"},
                          {"type": "tts", "state": "sentence_start", "text": "原生测试", "image_url": "original-image"},
                          b"original-native-audio", {"type": "tts", "state": "stop"}):
                await self.output.put(value if isinstance(value, bytes) else json.dumps(value))

    async def frames(self):
        while True:
            frame = await self.output.get()
            if frame is None:
                return
            yield frame

    async def close(self):
        self.closed = True
        await self.output.put(None)


class Backend:
    def __init__(self, transcript):
        self.transcript = transcript
        self.calls = []
        self.asr = []

    async def transcribe(self, audio):
        self.asr.append(audio)
        return self.transcript

    async def reply(self, request_id, audio, *, transcript):
        self.calls.append((request_id, transcript))
        return {"ok": True, "text": "IMPO 测试回复", "audio_base64": base64.b64encode(wav()).decode()}

    async def tts(self, request_id, text):
        return {"ok": True, "audio_base64": base64.b64encode(wav()).decode()}


@asynccontextmanager
async def running(backend, native_type=Native, *, state_polling=False):
    natives = []

    def factory(*args):
        native = native_type(*args)
        natives.append(native)
        return native

    def peer(ws, worker):
        return AutomaticPeer(ws, worker, native_config={"websocket": {"url": "ws://databerrypi.com/native"}},
                             device_id="test-device", native_factory=factory, pace=False, state_polling=state_polling)

    gateway = Gateway(device_id="test-device", token="t" * 40, peer_factory=peer)
    gateway.backend = backend
    async with serve(gateway.handle, "127.0.0.1", 0, process_request=gateway.authenticate) as server:
        port = server.sockets[0].getsockname()[1]
        async with connect(f"ws://127.0.0.1:{port}/xiaoxin/v1/", proxy=None,
                           additional_headers={"Device-Id": "test-device", "Authorization": "Bearer " + "t" * 40}) as ws:
            await ws.send(json.dumps({"type": "hello", "version": 1, "transport": "websocket", "audio_params": PROFILE}))
            assert json.loads(await ws.recv())["type"] == "hello"
            await asyncio.wait_for(gateway.peer.native_ready.wait(), 2)
            yield ws, gateway, natives
    await gateway.detach()


async def turn(ws):
    await ws.send('{"type":"listen","state":"start","mode":"manual"}')
    packets = encode_reply(wav())
    for packet in packets:
        await ws.send(packet)
    await ws.send('{"type":"listen","state":"stop"}')
    output = []
    async with asyncio.timeout(4):
        while True:
            value = await ws.recv()
            output.append(value)
            if isinstance(value, str):
                message = json.loads(value)
                if message.get("type") == "tts" and message.get("state") == "stop":
                    return output, packets


class AutomaticTests(unittest.IsolatedAsyncioTestCase):
    async def test_input_duration_and_native_transcription_are_separate_evidence(self):
        class PartialNative(Native):
            async def send(self, frame):
                if isinstance(frame, dict) and frame.get("type") == "listen" and frame.get("state") == "stop":
                    await self.output.put(json.dumps({"type": "stt", "text": "你让"}))
                await super().send(frame)
        backend = Backend("请你讲一个简短的故事")
        async with running(backend, PartialNative) as (ws, gateway, natives):
            diagnostic = []
            gateway.peer.route_diagnostic = diagnostic.append
            _, packets = await turn(ws)
            record = gateway.peer.route_history[-1]
            self.assertAlmostEqual(record["input"]["buffer_audio_ms"], len(packets) * 60, delta=2)
            self.assertEqual(record["input"]["opus_packets"], len(packets))
            self.assertEqual(record["input"]["dispatch"], "device_stop")
            self.assertEqual(record["native_stt_chars"], 2)
            self.assertFalse(record["native_stt_matches_asr"])
            self.assertEqual(diagnostic[-1]["transcript"], backend.transcript)
            self.assertEqual(diagnostic[-1]["native_transcript"], "你让")
            self.assertEqual(backend.calls, [])

    @unittest.skip("v2 hardware state candidate failed boot; wire adapter remains quarantined")
    async def test_repeated_firmware_sequence_cannot_refresh_idle_on_wire(self):
        async with running(Backend("native"), state_polling=True) as (ws, gateway, natives):
            data = {"version": 2, "fsm": 3, "net_playing": 0, "recording": 0, "pcm_playing": 0,
                "recording_known": 1, "pcm_known": 1, "stable": 1, "local_audio_covered": True,
                "seq": 1, "pcm_write_seq": 2}
            for index in range(2):
                query = json.loads(await asyncio.wait_for(ws.recv(), 3))["payload"]
                await ws.send(json.dumps({"type": "mcp", "payload": {"jsonrpc": "2.0", "id": query["id"],
                    "result": {"type": "text", "text": {"impo_state": data}}}}))
                async with asyncio.timeout(2):
                    if index == 0:
                        while gateway.peer.idle.status() != "idle": await asyncio.sleep(.01)
                    else:
                        while gateway.peer.hardware_error is None: await asyncio.sleep(.01)
            self.assertEqual(gateway.peer.idle.status(), "unknown")
            self.assertIsNone(gateway.peer.hardware_state)

    async def test_explicit_exit_uses_fixed_device_tool_and_never_invokes_either_agent(self):
        backend = Backend("退出聊天。")
        async with running(backend) as (ws, gateway, natives):
            await ws.send('{"type":"listen","state":"start","mode":"manual"}')
            for packet in encode_reply(wav()):
                await ws.send(packet)
            await ws.send('{"type":"listen","state":"stop"}')
            async with asyncio.timeout(3):
                while True:
                    value = json.loads(await ws.recv())
                    if value.get("type") == "mcp":
                        query = value["payload"]
                        break
            self.assertEqual(query["params"], {"name": "self.chat.exit", "arguments": {}})
            raw = json.dumps({"type": "mcp", "payload": {"jsonrpc": "2.0", "id": query["id"],
                "result": "LEGACY_EXIT"}})
            await ws.send(raw.replace('"LEGACY_EXIT"', '聊天会话即将退出。设备将返回空闲状态。'))
            async with asyncio.timeout(2):
                while (gateway.peer.last or {}).get("state") != "device_chat_exit_acknowledged":
                    await asyncio.sleep(.01)
            self.assertEqual(backend.calls, [])
            self.assertFalse(any(isinstance(x, bytes) for x in natives[0].sent))
            self.assertTrue(natives[0].closed)
            self.assertEqual(gateway.peer.phase, "ready")
            self.assertFalse(gateway.peer.auto_input_enabled)
            self.assertEqual(gateway.peer.legacy_exit_replies, 1)
            await ws.send('{"type":"ping"}')
            self.assertEqual(json.loads(await asyncio.wait_for(ws.recv(), 3))["type"], "pong")

    async def test_native_exit_reply_is_repaired_only_for_the_matching_forwarded_request(self):
        async with running(Backend("native")) as (ws, gateway, natives):
            await natives[0].output.put(json.dumps({"type": "mcp", "payload": {"jsonrpc": "2.0",
                "id": 42, "method": "tools/call", "params": {"name": "self.chat.exit", "arguments": {}}}}))
            query = json.loads(await ws.recv())["payload"]
            raw = json.dumps({"type": "mcp", "payload": {"jsonrpc": "2.0", "id": query["id"],
                "result": "LEGACY_EXIT"}})
            await ws.send(raw.replace('"LEGACY_EXIT"', '聊天会话即将退出。设备将返回空闲状态。'))
            async with asyncio.timeout(2):
                while not natives[0].sent:
                    await asyncio.sleep(.01)
            self.assertEqual(natives[0].sent[-1]["payload"]["id"], 42)
            self.assertEqual(natives[0].sent[-1]["payload"]["result"], '聊天会话即将退出。设备将返回空闲状态。')

    async def test_native_clean_eof_after_tts_start_emits_stop_instead_of_sticking(self):
        class MissingStop(Native):
            async def send(self, frame):
                self.sent.append(frame)
                if isinstance(frame, dict) and frame.get("type") == "listen" and frame.get("state") == "stop":
                    await self.output.put('{"type":"tts","state":"start"}')
                    await self.output.put(b"original-native-audio")
                    await self.output.put(None)
        async with running(Backend("讲个故事"), MissingStop) as (ws, gateway, natives):
            output, _ = await turn(ws)
            self.assertIn(b"original-native-audio", output)
            self.assertEqual(gateway.peer.phase, "ready")
            self.assertFalse(gateway.peer.native_ready.is_set())
            self.assertEqual(gateway.peer.last["state"], "native_channel_closed")

    async def test_status_polling_pauses_during_playback_to_preserve_firmware_watchdog(self):
        async with running(Backend("native"), state_polling=True) as (ws, gateway, natives):
            query = json.loads(await asyncio.wait_for(ws.recv(), 3))["payload"]
            gateway.peer.phase = "speaking"
            await ws.send(json.dumps({"type": "mcp", "payload": {"jsonrpc": "2.0", "id": query["id"],
                "result": {"type": "text", "text": {"impo_state": {"version": 1, "fsm": 3,
                    "net_playing": 0, "listening": 0, "stable": 1, "local_audio_covered": False}}}}}))
            await asyncio.sleep(1.25)
            await ws.send('{"type":"ping"}')
            self.assertEqual(json.loads(await asyncio.wait_for(ws.recv(), 3))["type"], "pong")
            self.assertEqual(gateway.peer.mcp_counter, query["id"])

    async def test_fresh_mcp_application_state_is_visible_but_never_proves_full_idle(self):
        async with running(Backend("native"), state_polling=True) as (ws, gateway, natives):
            query = json.loads(await asyncio.wait_for(ws.recv(), 3))["payload"]
            self.assertEqual(query["params"]["name"], "self.get_device_status")
            self.assertGreaterEqual(query["id"], 900000000)
            data = {"version": 1, "fsm": 3, "net_playing": 0, "listening": 0,
                    "stable": 1, "local_audio_covered": False}
            await ws.send(json.dumps({"type": "mcp", "payload": {"id": query["id"],
                "jsonrpc": "2.0", "result": {"type": "text", "text": {"impo_state": data}}}}))
            async with asyncio.timeout(2):
                while gateway.peer.hardware_state is None:
                    await asyncio.sleep(.01)
            status = gateway.peer.route_status()
            self.assertEqual(status["device_application_state"]["fsm"], 3)
            self.assertEqual(status["idle_evidence"], "partial_device_mcp")
            self.assertEqual(status["device_idle"], "unknown")
            gateway.peer.hardware_received = time.monotonic() - 6
            self.assertIsNone(gateway.peer.route_status()["device_application_state"])
            self.assertEqual(gateway.peer.route_status()["device_idle"], "unknown")

    async def test_recorder_resumes_when_listening_state_outlives_decoder(self):
        for mode in (None, "auto"):
            with self.subTest(mode=mode):
                async with running(Backend("native")) as (ws, gateway, natives):
                    peer = gateway.peer
                    peer.phase, peer.decoder, peer.listen_mode = "listening", None, mode
                    peer.auto_input_enabled = True
                    await ws.send(encode_reply(wav())[0])
                    await ws.send('{"type":"ping"}')
                    self.assertEqual(json.loads(await asyncio.wait_for(ws.recv(), 3))["type"], "pong")
                    self.assertIsNotNone(peer.decoder)
                    self.assertEqual(peer.phase, "listening")

    async def test_followup_window_starts_after_slow_impo_reply(self):
        now = [100.0]
        class SlowBackend(Backend):
            async def reply(self, *args, **kwargs):
                now[0] += 60
                return await super().reply(*args, **kwargs)
        async with running(SlowBackend("你去应诺看看哪些设备在线")) as (ws, gateway, natives):
            gateway.peer.policy.clock = lambda: now[0]
            await turn(ws)
            self.assertEqual(gateway.peer.policy.impo_until, 205.0)
            self.assertEqual(gateway.peer.policy.decide("那打开客厅电视").target, "impo")

    async def test_native_reply_timeout_recovers_and_never_replays_task_to_impo(self):
        class SilentBusiness(Native):
            async def send(self, frame):
                if isinstance(frame, dict) and frame.get("type") == "listen" and frame.get("state") == "stop":
                    self.sent.append(frame)
                    return
                await super().send(frame)
        timeout = asyncio.timeout
        backend = Backend("讲个故事")
        with patch("impo_devices.xiaoxin_automatic.asyncio.timeout",
                   side_effect=lambda seconds: timeout(.03 if seconds == 25 else seconds)):
            async with running(backend, SilentBusiness) as (ws, gateway, natives):
                await turn(ws)
                self.assertEqual(gateway.peer.last["state"], "route_failed")
                self.assertEqual(gateway.peer.last["error"], "TimeoutError")
                self.assertTrue(natives[0].closed)
                self.assertEqual(backend.calls, [])
                self.assertEqual(gateway.peer.phase, "ready")
                await ws.send('{"type":"listen","state":"detect","text":"你好，小新"}')
                await ws.send('{"type":"listen","state":"start","mode":"auto"}')
                frames = []
                async with timeout(3):
                    while True:
                        value = await ws.recv()
                        frames.append(value)
                        if isinstance(value, str) and json.loads(value).get("state") == "stop":
                            break
                self.assertIn(b"original-native-wake", frames)

    async def test_inflight_audio_after_abort_before_listen_start_is_not_a_disconnect(self):
        async with running(Backend("你去应诺看看哪些设备在线")) as (ws, gateway, natives):
            await ws.send('{"type":"abort"}')
            self.assertEqual(json.loads(await ws.recv())["state"], "stop")
            await ws.send(encode_reply(wav())[0])
            await ws.send('{"type":"ping"}')
            self.assertEqual(json.loads(await asyncio.wait_for(ws.recv(), 3))["type"], "pong")
            self.assertEqual(gateway.peer.dropped_inflight_audio, 1)
            self.assertEqual(gateway.backend.calls, [])
            output, _ = await turn(ws)
            self.assertEqual(len(gateway.backend.calls), 1)

    async def test_wake_during_stuck_native_turn_fences_old_turn_before_new_wake(self):
        async with running(Backend("给我讲个故事")) as (ws, gateway, natives):
            gateway.peer.native_turn_active = True
            gateway.peer.phase = "thinking"
            await ws.send('{"type":"listen","state":"detect","text":"你好，小新"}')
            await ws.send('{"type":"listen","state":"start","mode":"auto"}')
            output = []
            async with asyncio.timeout(3):
                while True:
                    value = await ws.recv()
                    output.append(value)
                    if isinstance(value, str) and json.loads(value).get("state") == "stop":
                        break
            self.assertTrue(natives[0].closed)
            self.assertEqual(len(natives), 2)
            self.assertIn(b"original-native-wake", output)
            self.assertEqual(gateway.peer.wake_replies, 1)

    async def test_long_silent_listening_is_bounded_and_does_not_disconnect(self):
        backend = Backend("给我讲个故事")
        async with running(backend) as (ws, gateway, native):
            await ws.send('{"type":"listen","state":"start","mode":"auto"}')
            blank = io.BytesIO()
            with wave.open(blank, "wb") as target:
                target.setparams((1, 2, 16000, 0, "NONE", ""))
                target.writeframes(b"\0" * 19200)
            silence = encode_reply(blank.getvalue())[2]
            for _ in range(600):  # 36 seconds without advancing wall time.
                await ws.send(silence)
            await ws.send('{"type":"ping"}')
            self.assertEqual(json.loads(await asyncio.wait_for(ws.recv(), 3))["type"], "pong")
            self.assertLessEqual(len(gateway.peer.decoder.pcm), 6 * 960 * 2)
            self.assertLessEqual(len(gateway.peer.packet_buffer), 6)
            self.assertEqual(backend.asr, [])
            await ws.send('{"type":"listen","state":"stop"}')
            await ws.send('{"type":"ping"}')
            self.assertEqual(json.loads(await asyncio.wait_for(ws.recv(), 3))["type"], "pong")
            self.assertEqual(backend.asr, [])
            self.assertEqual(gateway.peer.phase, "ready")

    async def test_native_wake_feedback_and_impo_followup_without_second_listen_start(self):
        backend = Backend("你去应诺看看哪些设备在线")
        async with running(backend) as (ws, gateway, native):
            await ws.send('{"type":"listen","state":"detect","text":"你好，小新"}')
            await ws.send('{"type":"listen","state":"start","mode":"auto"}')
            frames = []
            async with asyncio.timeout(3):
                while True:
                    frame = await ws.recv()
                    frames.append(frame)
                    if isinstance(frame, str) and json.loads(frame).get("state") == "stop":
                        break
            self.assertIn(b"original-native-wake", frames)
            self.assertEqual(backend.calls, [])
            self.assertEqual(backend.asr, [])
            await asyncio.sleep(.07)
            # A02 resumes microphone packets, with no additional listen/start.
            for packet in encode_reply(wav(tail_silence=1.2)):
                await ws.send(packet)
                await asyncio.sleep(.001)
            async with asyncio.timeout(3):
                while True:
                    frame = await ws.recv()
                    if isinstance(frame, str) and json.loads(frame).get("state") == "stop":
                        break
            self.assertEqual(len(backend.calls), 1)
            self.assertEqual([x for x in native[0].sent if isinstance(x, bytes)], [])
            self.assertEqual(gateway.status()["routing"]["native_wake_replies"], 1)

    async def test_default_native_preserves_original_audio_image_and_text(self):
        backend = Backend("给我讲个故事")
        async with running(backend) as (ws, gateway, native):
            output, packets = await turn(ws)
            self.assertEqual([x for x in native[0].sent if isinstance(x, bytes)], packets)
            self.assertIn(b"original-native-audio", output)
            messages = [json.loads(x) for x in output if isinstance(x, str)]
            self.assertTrue(any(x.get("image_url") == "original-image" for x in messages))
            self.assertEqual(backend.calls, [])
            self.assertEqual(gateway.status()["routing"]["last_route"]["target"], "native")
            self.assertEqual(gateway.status()["routing"]["device_idle"], "unknown")

    async def test_explicit_impo_task_is_never_sent_to_native(self):
        backend = Backend("你去应诺看看哪些设备在线")
        async with running(backend) as (ws, gateway, native):
            output, _ = await turn(ws)
            self.assertEqual(len(backend.calls), 1)
            self.assertEqual(backend.calls[0][1], backend.transcript)
            self.assertEqual([x for x in native[0].sent if isinstance(x, bytes)], [])
            self.assertNotIn(b"original-native-audio", output)
            self.assertEqual(gateway.status()["routing"]["last_route"]["target"], "impo")

    async def test_empty_transcript_cannot_execute_either_backend(self):
        backend = Backend("")
        async with running(backend) as (ws, gateway, native):
            await turn(ws)
            self.assertEqual(backend.calls, [])
            self.assertEqual(native[0].sent, [])
            self.assertEqual(gateway.peer.last["state"], "route_failed")

    async def test_observed_homophone_is_normalized_only_for_explicit_impo_call(self):
        backend = Backend("你去硬诺看看哪些设备在线。")
        async with running(backend) as (ws, gateway, native):
            await turn(ws)
            self.assertEqual(backend.calls[0][1], "你去应诺看看哪些设备在线。")
            self.assertEqual([x for x in native[0].sent if isinstance(x, bytes)], [])

    async def test_native_mcp_roundtrip_is_preserved(self):
        async with running(Backend("native")) as (ws, gateway, native):
            payload = {"jsonrpc": "2.0", "method": "tools/list", "id": 42}
            await native[0].output.put(json.dumps({"type": "mcp", "payload": payload}))
            received = json.loads(await ws.recv())["payload"]
            self.assertEqual(received["method"], payload["method"])
            self.assertLess(received["id"], 900000000)
            response = {"type": "mcp", "payload": {"jsonrpc": "2.0", "id": received["id"], "result": {"tools": []}}}
            await ws.send(json.dumps(response))
            for _ in range(20):
                if native[0].sent:
                    break
                await asyncio.sleep(.01)
            self.assertEqual(native[0].sent[-1]["payload"]["id"], 42)
            self.assertEqual(native[0].sent[-1]["payload"]["result"], {"tools": []})

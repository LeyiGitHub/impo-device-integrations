import json
import unittest

from websockets.asyncio.server import serve

from impo_devices.xiaoxin_native import NativeSession, native_headers, native_url


class NativeTests(unittest.IsolatedAsyncioTestCase):
    def test_native_headers_never_contain_internal_pairing_token(self):
        headers = native_headers("real-device", {
            "Authorization": "Bearer internal-private",
            "X-Xiaoxin-Original-Authorization": "Bearer original-native",
            "X-Xiaoxin-Original-Client-Id": "original-client"})
        self.assertEqual(headers["Authorization"], "Bearer original-native")
        self.assertNotIn("internal-private", repr(headers))
        self.assertEqual(headers["Device-Id"], "real-device")

    def test_native_url_is_limited_to_original_service(self):
        self.assertEqual(native_url("ws://databerrypi.com/xiaozhi/v1/"), "ws://databerrypi.com/xiaozhi/v1/")
        for value in ("ws://127.0.0.1/admin", "ws://databerrypi.com.evil.example/path",
                      "ws://user:password@databerrypi.com/path", "http://databerrypi.com/path"):
            with self.assertRaises(ValueError):
                native_url(value)

    async def test_native_audio_and_ui_frames_are_preserved(self):
        raw_audio = b"test-raw-opus-frame"
        ui = {"type": "tts", "state": "sentence_start", "text": "原生文本", "qrcode": "https://example.org/image"}
        mcp = {"type": "mcp", "payload": {"jsonrpc": "2.0", "method": "tools/list", "id": 42}}

        async def original(ws):
            self.assertEqual(ws.request.headers["Authorization"], "Bearer original")
            self.assertEqual(json.loads(await ws.recv())["type"], "hello")
            await ws.send(json.dumps({"type": "hello", "session_id": "native-session", "audio_params": {"sample_rate": 24000}}))
            value = json.loads(await ws.recv())
            self.assertEqual(value["session_id"], "native-session")
            self.assertEqual(await ws.recv(), raw_audio)
            await ws.send(json.dumps(ui, ensure_ascii=False))
            await ws.send(raw_audio)
            await ws.send(json.dumps(mcp))
            await ws.close()

        async with serve(original, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            session = NativeSession(f"ws://127.0.0.1:{port}/native", {"Authorization": "Bearer original"}, allowed_hosts=("127.0.0.1",))
            hello = await session.connect({"type": "hello"})
            self.assertEqual(hello["audio_params"]["sample_rate"], 24000)
            await session.send({"type": "listen", "state": "start", "session_id": "frontend-session"})
            await session.send(raw_audio)
            frames = [frame async for frame in session.frames()]
            self.assertEqual(json.loads(frames[0]), ui)
            self.assertEqual(frames[1], raw_audio)
            self.assertEqual(json.loads(frames[2]), mcp)
            await session.close()

    async def test_invalid_native_handshake_is_closed(self):
        async def original(ws):
            await ws.recv()
            await ws.send('{"type":"wrong"}')
            await ws.wait_closed()

        async with serve(original, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            session = NativeSession(f"ws://127.0.0.1:{port}/native", {}, allowed_hosts=("127.0.0.1",))
            with self.assertRaisesRegex(ValueError, "native_hello"):
                await session.connect({"type": "hello"})
            self.assertIsNone(session.ws)

import asyncio
import base64
from contextlib import asynccontextmanager
import io
import json
import math
from pathlib import Path
import struct
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
import wave

from websockets.asyncio.client import connect
from websockets.asyncio.server import serve
from websockets.exceptions import InvalidStatus, ConnectionClosed

from impo_devices.xiaoxin_audio import OpusInput, encode_reply, pages
from impo_devices.xiaoxin_gateway import Gateway, PROFILE, Peer
from impo_devices.xiaoxin_service import initialize, private_json, serve as serve_service
from impo_devices.sdk import sdk_imports
from impo_devices.authorize import save_private


def wav(seconds=.6, tone=True):
    buf = io.BytesIO()
    pcm = b"".join(struct.pack("<h", int(6000 * math.sin(2 * math.pi * 440 * i / 16000)) if tone else 0)
                   for i in range(round(16000 * seconds)))
    with wave.open(buf, "wb") as out:
        out.setparams((1, 2, 16000, 0, "NONE", ""))
        out.writeframes(pcm)
    return buf.getvalue()


class Backend:
    def __init__(self, block=False):
        self.calls = []
        self.entered = asyncio.Event()
        self.release = asyncio.Event()
        self.cancelled = asyncio.Event()
        self.block = block
        self.reply_audio = base64.b64encode(wav(.24)).decode()

    async def reply(self, request_id, data):
        with wave.open(io.BytesIO(data)) as source:
            assert (source.getnchannels(), source.getframerate(), source.getsampwidth()) == (1, 16000, 2)
            assert .2 <= source.getnframes() / 16000 <= 20
        self.calls.append(request_id)
        self.entered.set()
        try:
            if self.block:
                await self.release.wait()
        except asyncio.CancelledError:
            self.cancelled.set()
            raise
        return {"ok": True, "text": "测试回复，不代表云端已接通。", "audio_base64": self.reply_audio}


@asynccontextmanager
async def gateway(backend):
    hub = Gateway(device_id="test-device", token="a" * 40)
    hub.backend = backend
    async with serve(hub.handle, "127.0.0.1", 0, process_request=hub.authenticate, max_size=16384) as server:
        port = server.sockets[0].getsockname()[1]
        yield hub, f"ws://127.0.0.1:{port}/xiaoxin/v1/"
    await hub.detach()


HEADERS = {"Device-Id": "test-device", "Authorization": "Bearer " + "a" * 40}


async def hello(ws, **changes):
    await ws.send(json.dumps({"type": "hello", "version": 1, "transport": "websocket",
                              "audio_params": {**PROFILE, **changes}}))
    return json.loads(await ws.recv())


async def record(ws, mode="manual"):
    await ws.send(json.dumps({"type": "listen", "state": "start", "mode": mode}))
    for packet in encode_reply(wav(.6)):
        await ws.send(packet)


class LegacyReplyTests(unittest.TestCase):
    def test_bare_exit_result_is_not_general_json_repair(self):
        peer = Peer(SimpleNamespace(), None, pace=False)
        def raw(key, text="聊天会话即将退出。设备将返回空闲状态。", **outer):
            value = {"type": "mcp", "payload": {"jsonrpc": "2.0", "id": key, "result": "PLACEHOLDER"}, **outer}
            return json.dumps(value).replace('"PLACEHOLDER"', text)
        peer.mcp_requests[900000001] = ("tools/call", "self.chat.exit")
        self.assertEqual(peer.decode_control(raw(900000001))["payload"]["id"], 900000001)
        for value in (raw(900000002), raw(900000001, "未核实的回执"),
                      raw(900000001, session_id="old-session"), raw(900000001, command="other")):
            with self.subTest(value=value), self.assertRaises(ValueError):
                peer.decode_control(value)
        peer.mcp_requests[900000001] = ("tools/call", "self.get_device_status")
        with self.assertRaises(ValueError):
            peer.decode_control(raw(900000001))


class AudioTests(unittest.TestCase):
    def test_real_opus_roundtrip_and_utf8_pages(self):
        packets = encode_reply(wav(1.2))
        decoder = OpusInput()
        for packet in packets:
            decoder.feed(packet)
        with wave.open(io.BytesIO(decoder.wav())) as source:
            self.assertGreaterEqual(source.getnframes(), 16000)
            self.assertLess(source.getnframes(), 24000)
            samples = struct.unpack("<%dh" % source.getnframes(), source.readframes(source.getnframes()))
            self.assertGreater(max(samples), 2000)
        text = "你好🙂，这里是小新。" * 80
        split = pages(text)
        self.assertEqual("".join(split), text)
        self.assertTrue(all(len(page.encode()) <= 120 for page in split))

    def test_oversized_or_empty_audio_is_rejected(self):
        decoder = OpusInput()
        with self.assertRaises(ValueError):
            decoder.feed(b"x" * 1537)
        with self.assertRaises(ValueError):
            decoder.wav()


class ProtocolTests(unittest.IsolatedAsyncioTestCase):
    async def test_real_websocket_audio_reply_and_no_duplicate_stop(self):
        backend = Backend()
        async with gateway(backend) as (hub, url):
            async with connect(url, additional_headers=HEADERS, proxy=None) as ws:
                self.assertEqual((await hello(ws))["audio_params"], PROFILE)
                await record(ws)
                for _ in range(2):
                    await ws.send(json.dumps({"type": "listen", "state": "stop"}))
                audio = OpusInput()
                texts = []
                async with asyncio.timeout(5):
                    while True:
                        message = await ws.recv()
                        if isinstance(message, bytes):
                            audio.feed(message)
                        else:
                            message = json.loads(message)
                            if message.get("text"):
                                texts.append(message["text"])
                            if message.get("type") == "tts" and message.get("state") == "stop":
                                break
                self.assertTrue(audio.wav())
                self.assertEqual("".join(texts), "测试回复，不代表云端已接通。")
                self.assertEqual(len(backend.calls), 1)
                self.assertFalse(hub.status()["physical_playback_verified"])
                # A second genuine turn is admitted on the same connection.
                await record(ws)
                await ws.send(json.dumps({"type": "listen", "state": "stop"}))
                async with asyncio.timeout(5):
                    while True:
                        value = await ws.recv()
                        if isinstance(value, str) and json.loads(value).get("state") == "stop":
                            break
                self.assertEqual(len(backend.calls), 2)

    async def test_authentication_and_link_readiness(self):
        async with gateway(None) as (_, url):
            for headers, status in [({}, 401), (HEADERS, 503),
                                    ({**HEADERS, "Device-Id": "other"}, 401)]:
                with self.assertRaises(InvalidStatus) as error:
                    async with connect(url, additional_headers=headers, proxy=None):
                        pass
                self.assertEqual(error.exception.response.status_code, status)

    async def test_rejects_profile_and_unstarted_audio(self):
        async with gateway(Backend()) as (_, url):
            async with connect(url, additional_headers=HEADERS, proxy=None) as ws:
                await ws.send(json.dumps({"type": "hello", "version": 1, "transport": "websocket",
                                         "audio_params": {**PROFILE, "frame_duration": 20}}))
                with self.assertRaises(ConnectionClosed):
                    await ws.recv()
            async with connect(url, additional_headers=HEADERS, proxy=None) as ws:
                await hello(ws)
                await ws.send(encode_reply(wav())[0])
                with self.assertRaises(ConnectionClosed):
                    await ws.recv()

    async def test_abort_cancels_wait_and_drops_old_output(self):
        backend = Backend(block=True)
        async with gateway(backend) as (_, url):
            async with connect(url, additional_headers=HEADERS, proxy=None) as ws:
                await hello(ws)
                await record(ws)
                await ws.send(json.dumps({"type": "listen", "state": "stop"}))
                await asyncio.wait_for(backend.entered.wait(), 3)
                await ws.send(json.dumps({"type": "abort"}))
                self.assertEqual(json.loads(await ws.recv())["state"], "stop")
                await asyncio.wait_for(backend.cancelled.wait(), 3)
                backend.release.set()
                await ws.send(json.dumps({"type": "ping"}))
                self.assertEqual(json.loads(await ws.recv())["type"], "pong")
                self.assertEqual(len(backend.calls), 1)

    async def test_disconnect_or_impo_change_cancels_work(self):
        backend = Backend(block=True)
        async with gateway(backend) as (hub, url):
            async with connect(url, additional_headers=HEADERS, proxy=None) as ws:
                await hello(ws)
                await record(ws)
                await ws.send(json.dumps({"type": "listen", "state": "stop"}))
                await asyncio.wait_for(backend.entered.wait(), 3)
                await hub.detach()
                await asyncio.wait_for(backend.cancelled.wait(), 3)
                with self.assertRaises(ConnectionClosed):
                    await ws.recv()
                self.assertFalse(hub.status()["impo_connected"])

    async def test_auto_mode_silence_ends_once_and_duplicate_device_is_rejected(self):
        backend = Backend()
        async with gateway(backend) as (_, url):
            async with connect(url, additional_headers=HEADERS, proxy=None) as ws:
                await hello(ws)
                with self.assertRaises(InvalidStatus) as error:
                    async with connect(url, additional_headers=HEADERS, proxy=None):
                        pass
                self.assertEqual(error.exception.response.status_code, 409)
                # One continuous encoder stream includes tone then silence.
                tone, silence = wav(.6), wav(1.2, False)
                with wave.open(io.BytesIO(tone)) as a, wave.open(io.BytesIO(silence)) as b:
                    pcm = a.readframes(a.getnframes()) + b.readframes(b.getnframes())
                joined = io.BytesIO()
                with wave.open(joined, "wb") as out:
                    out.setparams((1, 2, 16000, 0, "NONE", ""));out.writeframes(pcm)
                await ws.send(json.dumps({"type": "listen", "state": "start", "mode": "auto"}))
                # Stop transmitting once server has moved out of listening.
                for packet in encode_reply(joined.getvalue()):
                    await ws.send(packet)
                    await asyncio.sleep(.001)
                    # Real clients may have several tail packets in flight.
                    if backend.entered.is_set():
                        break
                await asyncio.wait_for(backend.entered.wait(), 3)
                self.assertEqual(len(backend.calls), 1)


class FirmwareTests(unittest.TestCase):
    def test_host_router_fences_old_callback_and_never_opens_before_close(self):
        root = Path(__file__).resolve().parents[1] / "firmware/xiaoxin"
        source = r'''
#include "vn_impo_route.h"
#include <assert.h>
#include <string.h>
static int closed, cleared, opened, attempts, fail_open;
static int stop(void *p) { (void)p;return 0; }
static int close_media(void *p) { (void)p; if (++attempts == 1) return 1;closed=1;return 0; }
static int clear(void *p) { (void)p;assert(closed);cleared=1;return 0; }
static int open_media(void *p,const char *url,const char *token,uint32_t generation) {
 (void)p;assert(closed&&cleared);assert(generation>=2);
 if(fail_open) return -1;
 assert(strstr(url,"gateway"));assert(strlen(token)>=32);opened++;return 0;
}
int main(void) {
 VnRoute r;VnRouteHooks h={0,stop,close_media,clear,open_media};
 assert(VnRoute_Init(&r,"wss://original/chat",h)==0);
 assert(VnRoute_Accepts(&r,1));
 assert(VnRoute_Request(&r,VN_ROUTE_IMPO)==-1);
 assert(VnRoute_ConfigureImpo(&r,"ws://gateway/chat","12345678901234567890123456789012")==-1);
 assert(VnRoute_ConfigureImpo(&r,"wss://gateway/xiaoxin/v1/","12345678901234567890123456789012")==0);
 assert(VnRoute_Request(&r,VN_ROUTE_IMPO)==0);
 assert(!VnRoute_Accepts(&r,1));assert(!VnRoute_Accepts(&r,2));
 assert(VnRoute_Poll(&r)==1);assert(!opened);
 assert(VnRoute_Poll(&r)==1);assert(!opened);
 assert(VnRoute_Poll(&r)==1);assert(!opened);
 assert(VnRoute_Poll(&r)==0);assert(opened==1);assert(VnRoute_Accepts(&r,2));
 assert(strcmp(r.native_url,"wss://original/chat")==0);
 fail_open=1;assert(VnRoute_Request(&r,VN_ROUTE_NATIVE)==0);
 assert(VnRoute_Poll(&r)==1);assert(VnRoute_Poll(&r)==1);
 assert(VnRoute_Poll(&r)==-1);assert(r.stage==VN_ROUTE_FAILED);
 assert(!VnRoute_Accepts(&r,2));assert(!VnRoute_Accepts(&r,3));assert(opened==1);
 return 0;
}'''
        with tempfile.TemporaryDirectory() as temp:
            c = Path(temp) / "route_test.c";c.write_text(source)
            binary = Path(temp) / "route_test"
            subprocess.run(["cc", "-std=c99", "-Wall", "-Wextra", "-Werror", "-I", str(root),
                            str(root / "vn_impo_route.c"), str(c), "-o", str(binary)], check=True)
            subprocess.run([str(binary)], check=True)


class StateTests(unittest.IsolatedAsyncioTestCase):
    async def test_new_identity_is_private_and_existing_identity_is_preserved(self):
        sdk_imports()
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "xiaoxin"
            result = initialize(path, "verified-fixture-device")
            scope = private_json(path / "xiaoxin-scope.json")
            original = (path / "identity.json").read_bytes()
            self.assertEqual(scope["node_id"], result["node_id"])
            self.assertEqual(path.stat().st_mode & 0o777, 0o700)
            self.assertGreaterEqual(len(private_json(path / "media-token.json")["token"]), 32)
            self.assertFalse((path / "pairing.json").exists())
            with self.assertRaises(ValueError):
                initialize(path, "another-fixture-device")
            self.assertEqual((path / "identity.json").read_bytes(), original)

    async def test_public_plaintext_listener_fails_before_any_impo_connection(self):
        sdk_imports()
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "xiaoxin"
            result = initialize(path, "verified-fixture-device")
            scope = private_json(path / "xiaoxin-scope.json")
            save_private(path / "xiaoxin-scope.json", {**scope, "product_id": "00000000-0000-4000-8000-000000000001"})
            save_private(path / "pairing.json", {"node_id": result["node_id"]})
            with self.assertRaisesRegex(ValueError, "public_listener_requires_tls"):
                await serve_service(SimpleNamespace(state_dir=str(path), cert=None, key=None,
                                                    host="0.0.0.0", port=8769))

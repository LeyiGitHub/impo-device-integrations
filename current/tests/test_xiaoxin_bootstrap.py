import asyncio
from contextlib import asynccontextmanager
import copy
import json
from pathlib import Path
import tempfile
import unittest

from aiohttp import ClientSession, web
from websockets.asyncio.client import connect
from websockets.asyncio.server import serve

from impo_devices.authorize import save_private
from impo_devices.xiaoxin_bootstrap import Bootstrap, initialize, response_for_mode, PREFIX
from impo_devices.xiaoxin_gateway import Gateway, PROFILE
from impo_devices.xiaoxin_service import private_json
from impo_devices.xiaoxin_cloud import bind_observed_identity

ORIGINAL = {"websocket": {"url": "wss://native.example.org/chat", "token": "original-native-token"},
            "activation": {"message": "success"},
            "firmware": {"version": "9.9.9", "url": "https://native.example.org/new.bin"},
            "firmware_4g": [{"version": "9.9.9"}]}
BODY = {"application": {"name": "xiaozhi", "version": "1.1.1"},
        "board": {"type": "EC800MCN_LE", "mac": "test-device"}}


@asynccontextmanager
async def running(bootstrap):
    runner = web.AppRunner(bootstrap.application(), access_log=None)
    await runner.setup()
    site = web.TCPSite(runner, "127.0.0.1", 0)
    await site.start()
    try:
        yield "http://127.0.0.1:" + str(site._server.sockets[0].getsockname()[1])
    finally:
        await runner.cleanup()


class RelayTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.state = Path(self.temp.name) / "bootstrap"
        initialize(self.state, "https://device.example.org")
        self.config = private_json(self.state / "bootstrap.json")

    async def fetch(self, body, headers):
        self.assertEqual(body, BODY)
        self.assertEqual(headers["Device-Id"], "test-device")
        return copy.deepcopy(ORIGINAL)

    def test_mode_selection_preserves_native_and_pins_all_updates(self):
        before = copy.deepcopy(ORIGINAL)
        for mode in ("native", "impo"):
            response = response_for_mode(ORIGINAL, version="1.1.1", mode=mode,
                media_url="wss://relay.example.org/media/private")
            self.assertEqual(response["firmware"]["version"], "1.1.1")
            self.assertNotIn("firmware_4g", response)
            self.assertEqual(response["activation"], ORIGINAL["activation"])
            if mode == "native":
                self.assertEqual(response["websocket"], ORIGINAL["websocket"])
            else:
                self.assertNotIn("token", response["websocket"])
                self.assertEqual(response["websocket"]["url"], "wss://relay.example.org/media/private")
        self.assertEqual(ORIGINAL, before)

    async def test_authenticated_first_boot_and_other_device_rejection(self):
        relay = Bootstrap(self.state, fetch=self.fetch)
        async with running(relay) as origin, ClientSession() as client:
            bad = await client.post(origin + PREFIX + "/bad-token", json=BODY, headers={"Device-Id": "test-device"})
            self.assertEqual(bad.status, 404)
            self.assertFalse((self.state / "observed-device.json").exists())
            url = origin + PREFIX + "/" + self.config["boot_token"]
            response = await client.post(url, json=BODY, headers={"Device-Id": "test-device"})
            self.assertEqual(response.status, 200)
            self.assertEqual((await response.json())["websocket"], ORIGINAL["websocket"])
            self.assertEqual(relay.device(), "test-device")
            other = copy.deepcopy(BODY)
            other["board"]["mac"] = "another-device"
            response = await client.post(url, json=other, headers={"Device-Id": "another-device"})
            self.assertEqual(response.status, 401)

    def test_cellular_ws_requires_explicit_compatibility_setting(self):
        args = dict(version="1.1.1", mode="impo", media_url="ws://relay.example.org/media/private")
        with self.assertRaisesRegex(ValueError, "invalid_IMPO_media_endpoint"):
            response_for_mode(ORIGINAL, **args)
        result = response_for_mode(ORIGINAL, **args, allow_legacy_ws=True)
        self.assertEqual(result["websocket"]["url"], args["media_url"])
        self.assertNotIn("token", result["websocket"])

    async def test_impo_bootstrap_without_gateway_fails_without_native_fallback(self):
        save_private(self.state / "mode.json", {"mode": "impo"})
        relay = Bootstrap(self.state, fetch=self.fetch)
        async with running(relay) as origin, ClientSession() as client:
            response = await client.post(origin + PREFIX + "/" + self.config["boot_token"],
                                         json=BODY, headers={"Device-Id": "test-device"})
            self.assertEqual(response.status, 503)

    async def test_media_relay_injects_independent_credentials_and_keeps_native_greeting(self):
        save_private(self.state / "observed-device.json", {"device_id": "test-device"})
        media = Path(self.temp.name) / "media"
        media.mkdir(mode=0o700)
        save_private(media / "xiaoxin-scope.json", {"scope": "xiaoxin-ec800m-v1", "device_id": "test-device"})
        save_private(media / "media-token.json", {"token": "i" * 40})
        gateway = Gateway(device_id="test-device", token="i" * 40)
        gateway.backend = object()  # No speech submitted in this routing test.
        async with serve(gateway.handle, "127.0.0.1", 0, process_request=gateway.authenticate) as server:
            relay = Bootstrap(self.state, media_state=media, media_port=server.sockets[0].getsockname()[1])
            async with running(relay) as origin:
                uri = origin.replace("http:", "ws:") + PREFIX + "/media/" + self.config["media_token"]
                async with connect(uri, additional_headers={"Device-Id": "test-device",
                                    "Authorization": "Bearer <token>"}) as ws:
                    await ws.send(json.dumps({"type": "hello", "version": 1, "transport": "websocket",
                                              "features": {"mcp": True}, "audio_params": PROFILE}))
                    hello = json.loads(await ws.recv())
                    self.assertEqual(hello["type"], "hello")
                    await ws.send(json.dumps({"type": "cml_message_bridge", "payload": {
                        "jsonrpc": "2.0", "destination": "cml_server", "method": "greeting_request"}}))
                    await ws.send('{"type":"ping"}')
                    self.assertEqual(json.loads(await ws.recv())["type"], "pong")
                for _ in range(20):
                    if not relay.media_busy:
                        break
                    await asyncio.sleep(.01)
                self.assertFalse(relay.media_busy)
        await gateway.detach()

    def test_rejects_public_state_directory(self):
        self.state.chmod(0o755)
        with self.assertRaisesRegex(ValueError, "private_bootstrap_directory"):
            Bootstrap(self.state)

    def test_legacy_certificate_pin_requires_explicit_full_sha256(self):
        save_private(self.state / "bootstrap.json", {**self.config, "upstream_certificate_sha256": "invalid"})
        with self.assertRaisesRegex(ValueError, "invalid_explicit_upstream_certificate_pin"):
            Bootstrap(self.state)

    def test_cloud_binds_only_authenticated_boot_and_preserves_existing_identity(self):
        runtime = Path(self.temp.name) / "runtime"
        runtime.mkdir(mode=0o700)
        save_private(runtime / "xiaoxin-scope.json", {"scope": "xiaoxin-ec800m-v1", "device_id": None})
        save_private(self.state / "observed-device.json", {"device_id": "test-device",
            "source": "authenticated_original_firmware_bootstrap"})
        self.assertEqual(bind_observed_identity(runtime, self.state), "test-device")
        self.assertEqual(private_json(runtime / "xiaoxin-scope.json")["device_id"], "test-device")
        save_private(self.state / "observed-device.json", {"device_id": "other-device",
            "source": "authenticated_original_firmware_bootstrap"})
        with self.assertRaisesRegex(ValueError, "existing_hardware_binding_preserved"):
            bind_observed_identity(runtime, self.state)

"""Offline X6 adapter tests: no Impo account, network, BLE radio or hardware."""
import asyncio
import base64
import json
import queue
import tempfile
import threading
import unittest
import uuid
from pathlib import Path
from unittest.mock import Mock, patch

from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from impogadget import config
from impogadget.ble_framing import ChunkAssembler, encode_chunks
from impogadget.link_client import MessageDecoder, encode_message
from impogadget.noise import (ApplicationResponse, BodyChunk, NoiseFrameDecoder,
                              NoiseXXResponder, ServiceFrame, encode_noise_frames)
from impogadget.noise.transport import decode_request_envelope, encode_response_envelope
from impogadget.pairing import PairingSession, b64url_decode, b64url_encode
import x6_gadget as x6


def cli_file():
    return {"node_id": "impo-" + str(uuid.uuid5(uuid.NAMESPACE_URL, "example-for-X6-only")),
            "display_name": "Test X6", "access_token": "synthetic-device-access",
            "refresh_token": "synthetic-device-refresh",
            "noise_host": x6.HOST, "api_url_v2": "https://" + x6.HOST}


class Bridge:
    def __init__(self):
        self.states = []
        self.messages = queue.Queue()
        self.assembler = ChunkAssembler()
        self.shown = []
        self.ui_entered = threading.Event()
        self.ui_drawn = threading.Event()

    def onState(self, code, detail):
        self.states.append((code, detail))

    def isNetworkOnline(self):
        return True

    def getBleMtu(self):
        return 23

    def sendBlePacket(self, data):
        packet = base64.b64decode(data)
        assert len(packet) <= 20
        complete = self.assembler.feed(packet)
        if complete:
            self.messages.put(json.loads(complete))

    def disconnectBle(self, delay):
        pass

    def showText(self, value):
        self.ui_entered.set()
        if not self.ui_drawn.wait(2) or value == "unrenderable":
            return False
        self.shown.append(value)
        return True


class CredentialsAndBle(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.bridge = Bridge()
        self.g = x6.Gadget(self.tmp.name, self.bridge)
        self.addCleanup(self.g.stop)
        self.g.start()
        self.g._launch = Mock()  # Never start a real network connection.

    def test_stop_after_network_event_loop_closed(self):
        loop = asyncio.new_event_loop()
        stop = asyncio.Event()
        self.g._stop_link = lambda: x6.stop_event_loop(loop, stop)
        loop.close()
        self.g.end_pairing = Mock()
        self.g.stop()
        self.g.stop()
        self.assertFalse(self.g._foreground)
        self.assertIsNone(self.g._stop_link)
        self.assertEqual(self.g.end_pairing.call_count, 2)

    def test_pairing_only_never_starts_a_second_control_connection(self):
        with tempfile.TemporaryDirectory() as directory:
            setup = x6.Gadget(directory, self.bridge, pairing_only=True)
            setup.start()
            with patch.object(x6, "fetch_vm", return_value=(("test-vm", "fake"), 200)), patch.object(x6.threading, "Thread") as thread:
                self.assertTrue(setup.import_pairing(json.dumps(cli_file())))
                self.assertTrue(setup.is_paired())
                self.assertIsNone(setup._worker)
                thread.assert_not_called()
            setup.stop()

    def test_cli_import_verifies_one_independent_identity(self):
        record = cli_file()
        with patch.object(x6, "fetch_vm", return_value=(None, 403)):
            self.assertFalse(self.g.import_pairing(json.dumps(record)))
            self.assertFalse(self.g.is_paired())
        with patch.object(x6, "fetch_vm", return_value=(("test-vm", "fake"), 200)) as fetch:
            self.assertTrue(self.g.import_pairing(json.dumps(record)))
            self.assertFalse(self.g.import_pairing(json.dumps(record)))
            fetch.assert_called_once()
        self.assertEqual(self.g._record()["node_id"], record["node_id"])
        self.assertNotEqual(self.g.identity.node_id, record["node_id"])
        self.assertEqual((self.g.directory / "pairing.json").stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.g.begin_pairing(), "")
        self.assertNotIn("online", [s for s, _ in self.bridge.states])

    def test_untrusted_gateway_or_developer_key_never_leaves_app(self):
        with patch.object(x6, "fetch_vm") as fetch:
            for key, value in (("noise_host", "other.example"), ("api_url_v2", "http://"+x6.HOST),
                               ("api_url_v2", "https://gadgets.impo.ai@other.example"),
                               ("api_url_v2", "https://gadgets.impo.ai.evil.example"),
                               ("access_token", "impo_dev_not-a-device-token"),
                               ("node_id", "homelink-123456")):
                with self.subTest(key=key, value=value):
                    self.assertFalse(self.g.import_pairing(json.dumps({**cli_file(), key: value})))
            fetch.assert_not_called()

    def test_official_v5_vector_over_fragmented_android_notifications(self):
        vectors = Path(__file__).parent / "upstream" / "vectors" / "link_pairing_v5.json"
        vec = next(v for v in json.loads(vectors.read_text())["vectors"] if v["name"] == "community_app_v5")
        def deterministic_pairing(**kwargs):
            return PairingSession(**kwargs,
                                  generate_key=lambda: ec.derive_private_key(
                                      int(vec["device_private_scalar_hex"], 16), ec.SECP256R1()),
                                  random_bytes=lambda n: b64url_decode(vec["device_nonce"]))
        def write(msg):
            for part in encode_chunks(json.dumps(msg).encode(), 23):
                self.g.on_write_b64(base64.b64encode(part).decode())
        def read_encrypted():
            frame = self.bridge.messages.get(timeout=3)
            n = int(frame["counter"])
            iv = b"\x01\0\0\0" + n.to_bytes(8, "big")
            aad = f"hatch-link ble setup v1|{vec['session_id']}|d2m|{n}".encode()
            encrypted = b64url_decode(frame["ciphertext"]) + b64url_decode(frame["tag"])
            return json.loads(AESGCM(bytes.fromhex(vec["mobile_rx_key_hex"])).decrypt(iv, encrypted, aad))

        # Only the test adopts the published synthetic identity and ephemeral key.
        config.save_json(config.IDENTITY_FILE, {"mac": vec["mac"]}, self.g.directory)
        self.g.identity = x6.load_or_create(self.g.directory)
        with patch.object(x6, "VERSION", vec["firmware_version"]), patch.object(x6, "PairingSession", side_effect=deterministic_pairing):
            self.assertEqual(self.g.begin_pairing(), self.g.get_ble_name())
        write({"action": "get_device_info"})
        self.assertEqual(self.bridge.messages.get(timeout=3)["node_id"], vec["node_id"])
        write({"action": "pairing_client_hello", "version": 5, "pairing_auth": "none",
               "pairing_policy": "confirm_app", "mobile_pub": vec["mobile_pub"],
               "mobile_nonce": vec["mobile_nonce"]})
        self.assertEqual(self.bridge.messages.get(timeout=3)["session_id"], vec["session_id"])
        write({"action": "pairing_encrypted", "session_id": vec["session_id"], "counter": "0",
               "ciphertext": vec["client_finished_ciphertext"], "tag": vec["client_finished_tag"]})
        self.assertEqual(read_encrypted()["status"], "pairing_confirmed")
        provision = {"action": "provision_v2", "ssid": "", "password": "", "token_type": "device",
                     "access_token": "synthetic-BLE-token", "refresh_token": "synthetic-refresh"}
        iv = bytes(4) + (1).to_bytes(8, "big")
        aad = f"hatch-link ble setup v1|{vec['session_id']}|m2d|1".encode()
        blob = AESGCM(bytes.fromhex(vec["mobile_tx_key_hex"])).encrypt(iv, json.dumps(provision).encode(), aad)
        with patch.object(x6, "fetch_vm", return_value=(("test-vm", "test-token"), 200)):
            write({"action": "pairing_encrypted", "session_id": vec["session_id"], "counter": "1",
                   "ciphertext": b64url_encode(blob[:-16]), "tag": b64url_encode(blob[-16:])})
            self.assertEqual([read_encrypted()["status"] for _ in range(3)],
                             ["wifi_connecting", "wifi_connected", "auth_ok"])
        self.assertEqual(self.g._record()["node_id"], vec["node_id"])
        self.assertNotIn("online", [s for s, _ in self.bridge.states])


class QueueSocket:
    def __init__(self):
        self.sent = asyncio.Queue()
        self.received = asyncio.Queue()

    async def send(self, value):
        await self.sent.put(value)

    async def recv(self):
        return await self.received.get()

    async def close(self):
        pass


class LocalVm:
    """In-memory peer using the SDK's actual Noise responder and frame codecs."""
    def __init__(self):
        self.ws = QueueSocket()
        self.frames = NoiseFrameDecoder()
        self.json = MessageDecoder()

    async def handshake(self):
        self.noise = NoiseXXResponder()
        self.noise.initialize()
        first = await asyncio.wait_for(self.ws.sent.get(), 2)
        await self.ws.received.put(self.noise.read_message1_and_write_message2(first))
        self.noise.read_message3(await asyncio.wait_for(self.ws.sent.get(), 2))
        self.tx, self.rx = self.noise.split()

    async def frame(self):
        while True:
            packet = await asyncio.wait_for(self.ws.sent.get(), 2)
            data = self.frames.decode(self.rx.decrypt_with_ad(b"", packet))
            if data is not None:
                return decode_request_envelope(data)

    async def send_frame(self, frame):
        for part in encode_noise_frames(encode_response_envelope(frame)):
            await self.ws.received.put(self.tx.encrypt_with_ad(b"", part))

    async def accept(self):
        frame = await self.frame()
        assert frame.value.path == "/link-control" and frame.value.verb == "POST"
        self.stream = frame.stream_id
        await self.send_frame(ServiceFrame.response(self.stream, ApplicationResponse(status=200)))

    async def read(self):
        while True:
            frame = await self.frame()
            messages = self.json.feed(frame.value.data)
            if messages:
                return messages[0]

    async def send(self, message):
        await self.send_frame(ServiceFrame.body_chunk(self.stream, BodyChunk(data=encode_message(message))))


class ActualNoiseLink(unittest.IsolatedAsyncioTestCase):
    async def test_registration_display_ack_and_remote_unpair(self):
        with tempfile.TemporaryDirectory() as directory:
            bridge, vm = Bridge(), LocalVm()
            g = x6.Gadget(directory, bridge)
            g._worker = worker = object()
            g._foreground = True
            record = cli_file()
            config.save_json(config.PAIRING_FILE, {**record, "access_token_saved_at": 2**35}, g.directory)
            async def connect(url, headers):
                self.assertEqual(url, "wss://gadgets.impo.ai/v1/noise?vm_id=example")
                self.assertEqual(headers, {"Authorization": "Bearer dummy-vm-token"})
                return vm.ws
            with patch.object(x6, "secure_connect", connect), patch.object(
                    x6, "fetch_vm", return_value=(("example", "dummy-vm-token"), 200)):
                task = asyncio.create_task(g._serve(worker))
                try:
                    await vm.handshake()
                    await vm.accept()
                    reg = await vm.read()
                    self.assertEqual(reg["method"], "link.register")
                    params = reg["params"]
                    self.assertEqual(params["node_id"], record["node_id"])
                    self.assertEqual(set(params["commands_v2"]), {x6.COMMAND})
                    self.assertEqual(params["commands_v2"][x6.COMMAND]["required"]["text"]["type"], "string")
                    self.assertNotIn("online", [s for s, _ in bridge.states])
                    await vm.send({"type": "res", "ok": True, "id": reg["id"]})
                    await vm.send({"method": "link.invoke", "id": "hello", "command": x6.COMMAND,
                                   "params": {"text": "电视已连接"}})
                    self.assertTrue(await x6.run_blocking(bridge.ui_entered.wait, 2))
                    self.assertTrue(vm.ws.sent.empty())
                    bridge.ui_drawn.set()
                    self.assertEqual(await vm.read(), {"method": "link.result", "id": "hello",
                                                       "ok": True, "payload": {}})
                    self.assertEqual(bridge.shown, ["电视已连接"])
                    self.assertIn("online", [s for s, _ in bridge.states])
                    for cmd, data in [(x6.COMMAND, "unrenderable"), (x6.COMMAND, "x" * 201),
                                      ("anything.unregistered", "x")]:
                        await vm.send({"method": "link.invoke", "id": "reject", "command": cmd,
                                       "params": {"text": data}})
                        res = await vm.read()
                        self.assertEqual((res["id"], res["ok"]), ("reject", False))
                        self.assertIn("error", res)
                    await vm.send({"type": "evt", "event": "link.unpaired"})
                    await asyncio.wait_for(task, 2)
                    self.assertFalse(g.is_paired())
                    self.assertEqual(bridge.states[-1][0], "unpaired")
                finally:
                    task.cancel()
                    await asyncio.gather(task, return_exceptions=True)


if __name__ == "__main__":
    unittest.main()

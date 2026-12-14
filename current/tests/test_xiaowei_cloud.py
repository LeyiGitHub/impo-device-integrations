import asyncio
import http.client
import json
from pathlib import Path
import socket
import tempfile
import unittest
from unittest.mock import patch

from impo_devices.xiaowei_relay import TokenRegistry, serve_relay
from impo_devices.xiaowei_service import validate_delegation_config
from impo_devices.xiaowei_tasks import TaskManager, TaskStore


class CloudTests(unittest.IsolatedAsyncioTestCase):
    async def test_public_origin_and_path_work_through_different_bind_address(self):
        from websockets.asyncio.client import connect
        from websockets.asyncio.server import serve
        from websockets.exceptions import InvalidStatus

        with tempfile.TemporaryDirectory() as directory:
            store = TaskStore(Path(directory) / "tasks.sqlite3")
            manager = TaskManager(store)
            tokens = TokenRegistry(Path(directory) / "tokens.sqlite3")
            tokens.add("device-a", "issued", 9999999999)
            sock = socket.socket()
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
            sock.close()
            stop = asyncio.Event()

            async def cloud(connection):
                async for message in connection:
                    await connection.send(message)

            async with serve(cloud, "127.0.0.1", 0) as upstream_server:
                upstream_port = upstream_server.sockets[0].getsockname()[1]

                def upstream(uri, **kwargs):
                    self.assertEqual(uri, "wss://soul.xiaoweisoul.vip/")
                    return connect(f"ws://127.0.0.1:{upstream_port}", **kwargs)

                with patch("websockets.asyncio.client.connect", upstream):
                    task = asyncio.create_task(serve_relay(
                        host="127.0.0.1", port=port, ssl_context=None,
                        public_host="gateway-test.dbpi.cloud", session_path="/impo-xiaowei/session",
                        device_id="device-a", registry=tokens, manager=manager, stop=stop))
                    try:
                        headers = {"Device-Id": "device-a", "Authorization": "Bearer issued"}
                        for _ in range(100):
                            try:
                                device = await connect(f"ws://127.0.0.1:{port}/impo-xiaowei/session",
                                    origin="http://gateway-test.dbpi.cloud", additional_headers=headers)
                                break
                            except OSError:
                                await asyncio.sleep(.01)
                        else:
                            self.fail("Relay did not listen")
                        async with device:
                            audio = b"\x00\x01unchanged-opus"
                            await device.send(audio)
                            self.assertEqual(await asyncio.wait_for(device.recv(), 2), audio)
                            for path, origin, auth in [
                                ("/session", "http://gateway-test.dbpi.cloud", headers),
                                ("/impo-xiaowei/session", "http://127.0.0.1", headers),
                                ("/impo-xiaowei/session", "https://other.invalid", headers),
                                ("/impo-xiaowei/session", "http://gateway-test.dbpi.cloud", {**headers, "Device-Id": "other"}),
                                ("/impo-xiaowei/session", "http://gateway-test.dbpi.cloud", {**headers, "Authorization": "Bearer unissued"}),
                            ]:
                                with self.subTest(path=path, origin=origin), self.assertRaises(InvalidStatus):
                                    await connect(f"ws://127.0.0.1:{port}{path}", origin=origin, additional_headers=auth)

                        def health():
                            connection = http.client.HTTPConnection("127.0.0.1", port, timeout=2)
                            connection.request("GET", "/impo-xiaowei/healthz")
                            response = connection.getresponse()
                            result = response.status, response.read()
                            connection.close()
                            return result

                        self.assertEqual(await asyncio.to_thread(health), (200, b"ok\n"))
                        self.assertEqual(store.db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0], 0)
                    finally:
                        stop.set()
                        await task
                        await manager.close()
                        store.db.close()

    def test_ack_config_requires_network_wakeup_and_fixed_public_origin(self):
        config = {"delegation_mode": "impo_dynamic_discovery", "deployment": "ack",
                  "relay_public_host": "gateway-test.dbpi.cloud", "relay_path": "/impo-xiaowei/session",
                  "playback": {"wakeup": "network_https"}}
        validate_delegation_config(config)
        for updates in [{"relay_public_host": None}, {"relay_public_host": "https://evil/"},
                        {"relay_public_host": "*.dbpi.cloud"}, {"relay_path": "/arbitrary"},
                        {"playback": {"wakeup": "usb_adb"}}]:
            with self.subTest(updates=updates), self.assertRaises(ValueError):
                validate_delegation_config({**config, **updates})

"""Simulated startup only: local HTTP fixture, fake Noise service, synthetic state."""
import asyncio
from http.server import ThreadingHTTPServer
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from impo_devices.authorize import save_private
from impo_devices.config import identity
from impo_devices.core import DeviceError, Registry
from impo_devices.runtime import manifest, process_lock, providers_for, run
from tests.test_lifelike_speech import VoiceGateway, cold_voice_context


class VoiceStartupTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.state = Path(temporary.name)
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), VoiceGateway)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.thread.join)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.server.calls, self.server.submissions, self.server.lookups = [], [], []
        self.server.context_reads = 0
        service = {"base_url": "http://127.0.0.1:" + str(self.server.server_port), "voice_enabled": True,
                   "user_id": "synthetic-user", "tenant_id": "synthetic-tenant", "product_id": "synthetic-cloud-product",
                   "device_id": "synthetic-device", "robot_device_id": "synthetic-robot", "request_timeout_seconds": .1}
        self.device = {"id": "arcs-mini", "owner_ref": "synthetic-owner", "physical_device_id": "synthetic-chip",
                       "enabled": True, "route": "lifelike_network", "product_id": "synthetic-product",
                       "commands": ["device.health", "speaker.say"], "service": service}
        self.registry = Registry([self.device])
        stable = identity(self.state, self.device)
        self.directory = self.state / "arcs-mini"
        self.pairing = self.directory / "pairing.json"
        save_private(self.pairing, {"node_id": stable["node_id"], "access_token": "SYNTHETIC_ACCESS",
                                   "refresh_token": "SYNTHETIC_REFRESH"})
        self.server.context = cold_voice_context(dict(service, source_node_id=stable["node_id"]))
        self.server.context["online"] = False
        self.env = patch.dict(os.environ, {"REPLACE_WITH_PRIVATE_CREDENTIAL": "SYNTHETIC_VOICE_GRANT"})
        self.env.start(); self.addCleanup(self.env.stop)
        self.instances, self.service_starts, self.service_hook = [], [], None
        test = self

        class Description:
            def __init__(self, **kwargs): self.__dict__.update(kwargs)

        class Service:
            def __init__(self, **kwargs):
                self._stop = asyncio.Event()
                test.instances.append(self)

            def stop(self): self._stop.set()

            async def run(self):
                test.service_starts.append(True)
                with test.assertRaises(DeviceError):
                    with process_lock(test.directory): pass
                if test.service_hook:
                    await test.service_hook(self)
                else:
                    self.stop()

        self.sdk = patch("impo_devices.runtime.sdk_imports", return_value=(None, Description, object,
                         SimpleNamespace(STOPPED="stopped"), Service, "synthetic.invalid"))
        self.sdk.start(); self.addCleanup(self.sdk.stop)

    async def observed(self, count=1):
        until = time.monotonic() + 3
        while self.server.context_reads < count:
            if time.monotonic() >= until: self.fail("bounded local GET was not observed")
            await asyncio.sleep(.01)

    def test_run_defers_only_construction_without_advertising_or_enabling_speech(self):
        providers = providers_for(self.registry, self.state, _defer_voice_for_run=True)
        self.assertEqual(self.server.context_reads, 0)
        self.assertNotIn("speaker.say", providers["arcs-mini"].commands)
        with self.assertRaises(DeviceError): manifest(self.device, providers["arcs-mini"])
        with self.assertRaises(DeviceError): providers_for(self.registry, self.state)
        self.assertEqual(self.server.context_reads, 1)
        self.device["service"]["voice_enabled"] = False
        with self.assertRaises(DeviceError): providers_for(self.registry, self.state, _defer_voice_for_run=True)
        self.assertEqual(self.server.context_reads, 1)
        self.assertFalse(self.server.submissions)

    def test_offline_run_remains_alive_holds_lock_then_starts_only_after_fresh_cold_zero(self):
        providers = providers_for(self.registry, self.state, _defer_voice_for_run=True)
        pairing, stable = self.pairing.read_bytes(), (self.directory / "identity.json").read_bytes()

        async def scenario():
            task = asyncio.create_task(run(self.device, self.registry, self.state, providers))
            try:
                await self.observed()
                self.assertFalse(task.done())
                self.assertFalse(self.service_starts)
                with self.assertRaises(DeviceError):
                    with process_lock(self.directory): pass
                self.server.context["online"] = True
                await asyncio.wait_for(task, 3)
            finally:
                task.cancel(); await asyncio.gather(task, return_exceptions=True)
        asyncio.run(scenario())
        self.assertEqual(self.service_starts, [True])
        self.assertEqual(type(providers["arcs-mini"].voice_handshake["audio_epoch"]), int)
        self.assertEqual(providers["arcs-mini"].voice_handshake["audio_epoch"], 0)
        self.assertEqual(self.pairing.read_bytes(), pairing)
        self.assertEqual((self.directory / "identity.json").read_bytes(), stable)
        self.assertTrue(all(method == "GET" and path.endswith("/voice/context") for method, path in self.server.calls))
        self.assertFalse(self.server.submissions)

    def test_false_capability_never_starts_noise_and_stop_interrupts_backoff(self):
        self.server.context.update(online=True, say_supported=False)
        providers = providers_for(self.registry, self.state, _defer_voice_for_run=True)
        pairing = self.pairing.read_bytes()

        async def scenario():
            task = asyncio.create_task(run(self.device, self.registry, self.state, providers))
            try:
                await self.observed(2)
                self.assertFalse(task.done())
                self.assertFalse(self.service_starts)
                self.instances[0].stop()
                await asyncio.wait_for(task, .5)
            finally:
                task.cancel(); await asyncio.gather(task, return_exceptions=True)
        with self.assertLogs(level="WARNING") as logs:
            asyncio.run(scenario())
        self.assertEqual(len(logs.output), 1)
        self.assertIn("protected_voice_context_state=waiting", logs.output[0])
        self.assertFalse(self.service_starts)
        self.assertNotIn("speaker.say", providers["arcs-mini"].commands)
        self.assertEqual(self.pairing.read_bytes(), pairing)
        self.assertFalse(self.server.submissions)
        with process_lock(self.directory): pass  # Released after orderly stop.

    def test_reconnect_rechecks_capability_and_cannot_register_while_false(self):
        self.server.context["online"] = True
        providers = providers_for(self.registry, self.state, _defer_voice_for_run=True)

        async def reconnect(service):
            self.server.context["say_supported"] = False
            session = asyncio.create_task(service._session({}, {}))
            await self.observed(2)
            self.assertFalse(session.done())
            service.stop()
            self.assertEqual(await asyncio.wait_for(session, .5), ("stopped", 0))
        self.service_hook = reconnect
        asyncio.run(asyncio.wait_for(run(self.device, self.registry, self.state, providers), 3))
        self.assertFalse(self.server.submissions)

    def test_cli_process_without_device_stays_alive_and_sigterm_exits_without_noise(self):
        config = self.state / "device.json"
        save_private(config, {"version": 1, "state_dir": str(self.state), "devices": [self.device]})
        pairing = self.pairing.read_bytes()
        # The child's SDK is stubbed before the real CLI starts. Any accidental
        # Service.run is a hard failure; this fixture cannot connect to Impo.
        script = '''
import asyncio,sys
from types import SimpleNamespace
from impo_devices import runtime
from impo_devices.__main__ import main
class Description:
 def __init__(self,**kwargs): self.__dict__.update(kwargs)
class Service:
 def __init__(self,**kwargs): self._stop=asyncio.Event()
 def stop(self): self._stop.set()
 async def run(self): raise AssertionError("Noise service started before capability")
runtime.sdk_imports=lambda:(None,Description,object,SimpleNamespace(STOPPED="stopped"),Service,"synthetic.invalid")
sys.argv=["impo_devices","--config",sys.argv[1],"run","arcs-mini"]
raise SystemExit(main())
'''
        child = subprocess.Popen([sys.executable, "-c", script, str(config)], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                 env=dict(os.environ, PYTHONDONTWRITEBYTECODE="1"))
        try:
            until = time.monotonic() + 3
            while self.server.context_reads < 1 and time.monotonic() < until and child.poll() is None:
                time.sleep(.01)
            self.assertGreaterEqual(self.server.context_reads, 1)
            self.assertIsNone(child.poll())
            with self.assertRaises(DeviceError):
                with process_lock(self.directory): pass
            child.send_signal(signal.SIGTERM)
            stdout, stderr = child.communicate(timeout=3)
            self.assertEqual(child.returncode, 0, stderr.decode())
            self.assertEqual(stdout, b"")
            self.assertIn(b"protected_voice_context_state=waiting", stderr)
        finally:
            if child.poll() is None:
                child.kill(); child.communicate(timeout=3)
        self.assertEqual(self.pairing.read_bytes(), pairing)
        self.assertFalse(self.server.submissions)


if __name__ == "__main__":
    unittest.main()

"""Encrypted protocol simulation against the pinned SDK's in-memory fake VM."""
import asyncio
import importlib.util
from pathlib import Path
import sys
import tempfile
import unittest

from impo_devices.core import Controller, DeviceError, Journal, Registry
from impo_devices.runtime import ROOT, SPECS, build_session_class, manifest, providers_for, sdk_imports


class RuntimeTests(unittest.TestCase):
    def test_real_noise_register_invoke_result_and_duplicate_no_replay(self):
        config, Description, LinkSession, Outcome, Service, host = sdk_imports()
        spec = importlib.util.spec_from_file_location("impo_fake_vm_fixture", ROOT/"vendor/impo_gadget_sdk/linux/tests/test_link_client.py")
        fixture = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(fixture)

        class Provider:
            commands = {"speaker.stop"}
            calls = 0

            def execute(self, command, params, **kwargs):
                self.calls += 1
                return "device_received", {"device_received": True, "execution_completed": None,
                                           "source": "simulated_device_ack"}

        class ProductDescription(Description):
            def register_params(self):
                return {**super().register_params(), "product_id": "test-product"}

        async def scenario(directory):
            a, b = asyncio.Queue(), asyncio.Queue()
            device_ws, vm_ws = fixture.Pipe(a, b), fixture.Pipe(b, a)
            async def connect(url, headers):
                return device_ws
            device = {"id": "arcs", "owner_ref": "test-owner", "physical_device_id": "test-physical",
                      "enabled": True, "commands": ["speaker.stop"]}
            provider = Provider()
            controller = Controller(Registry([device]), Journal(Path(directory)/"ops.sqlite3"), {"arcs": provider})
            Session = build_session_class(LinkSession)
            session = Session(noise_host="simulation.invalid", vm_id="test-vm", vm_auth_token="test-token",
                              device=ProductDescription(node_id="test-independent-node", display_name="test", version="0.1.0",
                                                        commands={"speaker.stop": SPECS["speaker.stop"]}),
                              run_command=None, controller=controller, source="arcs",
                              state_path=Path(directory)/"link-state.json", connect=connect)
            vm = fixture.FakeVm(vm_ws)
            task = asyncio.create_task(session.run(asyncio.Event()))
            try:
                await vm.handshake()
                request = await vm.accept_control_stream()
                self.assertEqual(request.value.path, "/link-control")
                register = await vm.next_message()
                self.assertEqual(register["params"]["product_id"], "test-product")
                self.assertEqual(register["params"]["device_family"], "homehub")
                self.assertEqual(set(register["params"]["commands_v2"]), {"speaker.stop"})
                await vm.send_message({"id": register["id"], "ok": True})
                invoke = {"method": "link.invoke", "id": "original-request-id", "command": "speaker.stop", "params": {}, "timeout_ms": 3000}
                await vm.send_message(invoke)
                result = await vm.next_message()
                self.assertEqual(result["id"], invoke["id"])
                self.assertEqual(result["payload"]["status"], "device_received")
                self.assertIsNone(result["payload"]["evidence"]["execution_completed"])
                await vm.send_message(invoke)
                duplicate = await vm.next_message()
                self.assertTrue(duplicate["payload"]["duplicate"])
                self.assertEqual(provider.calls, 1)
                await vm.send_message(dict(invoke, id="shell-attempt", command="system.run"))
                denied = await vm.next_message()
                self.assertFalse(denied["ok"])
                self.assertEqual(provider.calls, 1)
                await vm.send_message({"event": "link.unpaired"})
                self.assertEqual(await asyncio.wait_for(task, 2), Outcome.UNPAIRED)
            finally:
                task.cancel()
                await asyncio.gather(task, return_exceptions=True)

        with tempfile.TemporaryDirectory() as directory:
            asyncio.run(asyncio.wait_for(scenario(directory), 10))

    def test_manifest_only_includes_actual_provider_commands(self):
        provider = type("P", (), {"commands": {"device.health"}})()
        with self.assertRaises(DeviceError):
            manifest({"commands": ["device.health", "speaker.say"]}, provider)
        product = manifest({"commands": ["device.health"]}, provider)
        self.assertEqual([c["name"] for c in product["commands"]], ["device.health"])
        self.assertEqual(product["minFirmware"], "0.1.0")

    def test_unconfigured_phone_does_not_block_selected_arcs(self):
        devices = [{"id": "arcs", "owner_ref": "owner", "physical_device_id": "physical-arcs", "enabled": True,
                    "route": "lifelike", "commands": ["device.health"], "service": {"base_url": "http://127.0.0.1:18080"}},
                   {"id": "phone", "owner_ref": "owner", "physical_device_id": "phone", "enabled": True,
                    "route": "home_assistant", "commands": ["phone.locate"], "service": {}}]
        with tempfile.TemporaryDirectory() as tmp:
            providers = providers_for(Registry(devices), Path(tmp), selected={"arcs"})
        self.assertEqual(set(providers), {"arcs"})


if __name__ == "__main__":
    unittest.main()

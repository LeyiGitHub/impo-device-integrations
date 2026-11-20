"""Exercise live encrypted frames against the SDK's fake VM, without a robot."""
import asyncio
import json
from pathlib import Path
import sys
import tempfile
import time
import unittest
from types import SimpleNamespace
from unittest.mock import patch, AsyncMock, sentinel

import reachy_gadget as gadget
import reachy_bridge as bridge
from reachy_link import CheckedLinkSession, tolerant_connect

sys.path.insert(0, str(gadget.ROOT / "vendor/impo_gadget_sdk/linux/tests"))
from test_link_client import FakeVm, Pipe
from impogadget.link_client import Outcome, _UpgradeRejected
from impogadget.noise import ApplicationResponse, ServiceFrame


class ClosingPipe(Pipe):
    async def close(self):
        await self._inbox.put(None)
        await super().close()


class LinkTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        p = patch.object(bridge, "STATE", Path(tmp.name))
        p.start()
        self.addCleanup(p.stop)

    async def start(self, callback=lambda *args: {"ok": True}):
        incoming, outgoing = asyncio.Queue(), asyncio.Queue()
        ws = ClosingPipe(incoming, outgoing)
        vm = FakeVm(Pipe(outgoing, incoming))
        async def connect(*args):
            return ws
        session = CheckedLinkSession(noise_host="test", vm_id="test", vm_auth_token="fixture",
                                     device=gadget.device_description("homelink-test"),
                                     run_command=callback, connect=connect)
        session.REGISTER_TIMEOUT = 0.08
        session.CHECK_INTERVAL = 0.03
        session.CHECK_TIMEOUT = 0.04
        session.CHECK_FAILURE_LIMIT = 1
        session.ACTION_DRAIN_TIMEOUT = 0.5
        stop = asyncio.Event()
        task = asyncio.create_task(session.run(stop))
        await vm.handshake()
        await vm.accept_control_stream()
        register = await vm.next_message()
        return session, vm, stop, task, register

    def test_registration_acknowledgement_has_a_deadline(self):
        async def scenario():
            _, _, _, task, _ = await self.start()
            self.assertIs(await asyncio.wait_for(task, 1), Outcome.CLOSED)
            state = json.loads((bridge.STATE / "link-state.json").read_text())
            self.assertEqual(state["state"], "disconnected")
            self.assertEqual(state["failure_type"], "TimeoutError")
        asyncio.run(scenario())

    def test_encrypted_check_is_read_only_and_does_not_invoke_camera(self):
        async def scenario():
            calls = []
            _, vm, stop, task, registration = await self.start(lambda *a: calls.append(a))
            await vm.send_message({"id": registration["id"], "ok": True})
            request = await asyncio.wait_for(vm.next_frame(), 1)
            self.assertEqual((request.value.verb, request.value.path, request.value.end_body), ("GET", "/identity", True))
            await vm.send_frame(ServiceFrame.response(request.stream_id, ApplicationResponse(status=200, body=b"{}", end_body=True)))
            await asyncio.sleep(0.01)
            self.assertIn("last_channel_check_at", json.loads((bridge.STATE / "link-state.json").read_text()))
            stop.set()
            self.assertIs(await asyncio.wait_for(task, 1), Outcome.STOPPED)
            self.assertEqual(calls, [])
        asyncio.run(scenario())

    def test_live_websocket_with_no_encrypted_response_is_closed(self):
        async def scenario():
            _, vm, _, task, registration = await self.start()
            await vm.send_message({"id": registration["id"], "ok": True})
            await vm.next_frame()
            self.assertIs(await asyncio.wait_for(task, 1), Outcome.CLOSED)
        asyncio.run(scenario())

    def test_one_failed_check_does_not_disconnect_and_success_resets_failures(self):
        async def scenario():
            session, vm, stop, task, registration = await self.start()
            session.CHECK_FAILURE_LIMIT = 3
            await vm.send_message({"id": registration["id"], "ok": True})
            await vm.next_frame()  # First check deliberately times out.
            request = await asyncio.wait_for(vm.next_frame(), 1)
            state = json.loads((bridge.STATE / "link-state.json").read_text())
            self.assertEqual(state["consecutive_check_failures"], 1)
            self.assertFalse(task.done())
            await vm.send_frame(ServiceFrame.response(request.stream_id, ApplicationResponse(status=200, body=b"{}", end_body=True)))
            await asyncio.sleep(0.01)
            state = json.loads((bridge.STATE / "link-state.json").read_text())
            self.assertEqual(state["consecutive_check_failures"], 0)
            self.assertEqual(state["state"], "registered")
            await vm.next_frame()  # Timeout after recovery starts at one again.
            await asyncio.wait_for(vm.next_frame(), 1)
            state = json.loads((bridge.STATE / "link-state.json").read_text())
            self.assertEqual(state["consecutive_check_failures"], 1)
            self.assertFalse(task.done())
            stop.set()
            self.assertIs(await asyncio.wait_for(task, 1), Outcome.STOPPED)
        asyncio.run(scenario())

    def test_only_three_consecutive_failed_checks_recycle_the_link(self):
        async def scenario():
            session, vm, _, task, registration = await self.start()
            session.CHECK_FAILURE_LIMIT = 3
            await vm.send_message({"id": registration["id"], "ok": True})
            for _ in range(3):
                await asyncio.wait_for(vm.next_frame(), 1)
                self.assertFalse(task.done())
            self.assertIs(await asyncio.wait_for(task, 1), Outcome.CLOSED)
            state = json.loads((bridge.STATE / "link-state.json").read_text())
            self.assertEqual(state["consecutive_check_failures"], 3)
        asyncio.run(scenario())

    def test_transport_tolerates_latency_and_preserves_auth_errors(self):
        async def scenario():
            from websockets.exceptions import InvalidStatus
            with patch("websockets.asyncio.client.connect", new=AsyncMock(return_value=sentinel.ws)) as connect:
                self.assertIs(await tolerant_connect("wss://test", {"Authorization": "fixture"}), sentinel.ws)
                self.assertEqual(connect.call_args.kwargs["ping_timeout"], 60)
                self.assertEqual(connect.call_args.kwargs["open_timeout"], 45)
            for code in (401, 403):
                with patch("websockets.asyncio.client.connect", new=AsyncMock(side_effect=InvalidStatus(SimpleNamespace(status_code=code)))):
                    with self.assertRaises(_UpgradeRejected):
                        await tolerant_connect("wss://test", {})
        asyncio.run(scenario())

    def test_registration_rejection_does_not_remain_online(self):
        async def scenario():
            _, vm, _, task, registration = await self.start()
            await vm.send_message({"id": registration["id"], "error": {"code": "rejected"}})
            self.assertIs(await asyncio.wait_for(task, 1), Outcome.CLOSED)
        asyncio.run(scenario())

    def test_a_command_arriving_during_check_gets_time_to_finish_without_replay(self):
        async def scenario():
            calls = []
            def command(*args):
                calls.append(args)
                time.sleep(0.12)
                return {"ok": True, "payload": {"fixture": True}}
            _, vm, _, task, registration = await self.start(command)
            await vm.send_message({"id": registration["id"], "ok": True})
            await vm.next_frame()  # Deliberately leave identity unanswered.
            await vm.send_message({"method": "link.invoke", "id": "one", "command": "camera.capture", "params": {}})
            result = await asyncio.wait_for(vm.next_message(), 1)
            self.assertEqual(result["id"], "one")
            self.assertTrue(result["ok"])
            self.assertIs(await asyncio.wait_for(task, 1), Outcome.CLOSED)
            self.assertEqual(len(calls), 1)
        asyncio.run(scenario())


if __name__ == "__main__":
    unittest.main()

"""Real Noise/envelope simulation; not an authenticated live Impo test."""
import asyncio
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

from impo_devices.chat import ChatChannel, ChatError, MAX_LINE, SubmissionUnknown
from impo_devices.runtime import ROOT, sdk_imports
from impo_devices.turns import TurnError, TurnReducer

sdk_imports()
from impogadget.noise import ApplicationResponse, BodyChunk, ServiceFrame


def reply(message_id="reply-1", parent="user-1", text="回答中文"):
    return {"type": "event", "event": "message.assistant", "seq": 1,
            "payload": {"message_id": message_id, "reply_to_message_id": parent,
                        "display_text": text, "display_text_ready": True}}


class ChatTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.directory = tempfile.TemporaryDirectory()
        _, Description, Session, _, _, _ = sdk_imports()
        spec = importlib.util.spec_from_file_location(
            "chat_fake_vm", ROOT / "vendor/impo_gadget_sdk/linux/tests/test_link_client.py")
        fixture = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(fixture)
        a, b = asyncio.Queue(), asyncio.Queue()
        device_ws, vm_ws = fixture.Pipe(a, b), fixture.Pipe(b, a)
        async def connect(*args):
            return device_ws
        self.session = Session(noise_host="simulation.invalid", vm_id="test-vm", vm_auth_token="test-token",
                               device=Description(node_id="test-node", display_name="test", version="0.1.0", commands={}),
                               run_command=None, connect=connect)
        self.vm = fixture.FakeVm(vm_ws)
        self.stop = asyncio.Event()
        self.running = asyncio.create_task(self.session.run(self.stop))
        await self.vm.handshake()
        await self.vm.accept_control_stream()
        register = await self.vm.next_message()
        await self.vm.send_message({"id": register["id"], "ok": True})
        async def registered():
            while self.session.registered_at is None:
                await asyncio.sleep(0)
        await asyncio.wait_for(registered(), 1)
        self.path = Path(self.directory.name) / "turn.json"
        self.reducer = TurnReducer(account_ref="test-owner", node_id="test-node", session_id="test-chat", state_path=self.path)
        self.channel = ChatChannel(self.session, self.reducer)

    async def asyncTearDown(self):
        await self.channel.close()
        self.stop.set()
        await asyncio.wait_for(self.running, 2)
        self.directory.cleanup()

    async def start(self, status=200):
        task = asyncio.create_task(self.channel.start(timeout=1))
        frame = await self.vm.next_frame()
        self.assertEqual(frame.value.path, "/chat/subscribe")
        self.assertEqual(frame.value.verb, "POST")
        self.assertEqual(frame.value.body, b"{}")
        self.assertTrue(frame.value.end_body)
        headers = {h.key: h.value for h in frame.value.headers}
        self.assertEqual(headers["Accept"], "application/x-ndjson")
        self.subscription_id = frame.stream_id
        await self.vm.send_frame(ServiceFrame.response(frame.stream_id, ApplicationResponse(status=status)))
        return await task

    async def event(self, event):
        await self.bytes(json.dumps(event, ensure_ascii=False).encode() + b"\n")

    async def bytes(self, data, *, ended=False):
        await self.vm.send_frame(ServiceFrame.body_chunk(self.subscription_id, BodyChunk(data=data, end_body=ended)))

    async def ack(self, stream_id, *, parent="user-1", status=200):
        await self.vm.send_frame(ServiceFrame.response(
            stream_id, ApplicationResponse(status=status, body=json.dumps({"result": {"message_id": parent}}).encode(), end_body=True)))

    async def submit(self, request_id="request-1", parent="user-1"):
        task = asyncio.create_task(self.channel.submit(request_id, "最终识别的输入", timeout=1))
        frame = await self.vm.next_frame()
        await self.ack(frame.stream_id, parent=parent)
        await task
        return frame

    async def test_encrypted_subscription_pre_ack_split_utf8_and_multiple_final_ids(self):
        await self.start()
        submit = asyncio.create_task(self.channel.submit("request-1", "输入中文", timeout=1))
        frame = await self.vm.next_frame()
        self.assertEqual(frame.value.path, "/chat/stream")
        self.assertEqual(json.loads(frame.value.body), {"message": "输入中文", "output_modality": "text",
                                                        "device_id": "test-node", "session_id": "test-chat"})
        self.assertEqual({h.key: h.value for h in frame.value.headers}["x-request-id"], "request-1")
        self.assertIn("request-1", json.loads(self.path.read_text())["requests"])
        data = json.dumps(reply(), ensure_ascii=False).encode() + b"\n"
        cut = data.index("中文".encode()) + 1
        await self.bytes(data[:cut])
        await self.bytes(data[cut:])
        await self.ack(frame.stream_id)
        accepted = await submit
        self.assertFalse(accepted["reply_completed"])
        one = await self.channel.next_reply(timeout=1)
        self.assertEqual((one["text"], one["request_id"], one["node_id"]), ("回答中文", "request-1", "test-node"))
        await self.event(reply())  # identical message replay
        await self.event(reply("other-device", parent="not-this-turn"))
        await self.event(reply("reply-2"))  # same text, different final ID is valid
        two = await self.channel.next_reply(timeout=1)
        self.assertEqual(two["message_id"], "reply-2")
        with self.assertRaises(asyncio.TimeoutError):
            await self.channel.next_reply(timeout=0.02)
        self.assertEqual(self.reducer.status, "accepted")  # silence != turn done

    async def test_cancel_tombstone_suppresses_old_reply_after_next_turn(self):
        await self.start()
        await self.submit()
        self.channel.cancel("request-1")
        await self.submit("request-2", "user-2")
        await self.event(reply("late-old"))
        await self.event(reply("fresh", parent="user-2"))
        row = await self.channel.next_reply(timeout=1)
        self.assertEqual(row["message_id"], "fresh")
        self.assertEqual(self.reducer.state["requests"]["request-1"], "cancelled")

    async def test_unknown_ack_timeout_consumes_id_across_restart(self):
        await self.start()
        task = asyncio.create_task(self.channel.submit("request-1", "输入", timeout=0.02))
        await self.vm.next_frame()  # server could already have run tools
        with self.assertRaises(SubmissionUnknown):
            await task
        restored = TurnReducer(**self.reducer.scope, state_path=self.path)
        self.channel.reducer = restored
        with self.assertRaises(TurnError):
            await self.channel.submit("request-1", "输入")
        self.assertEqual(restored.status, "timed_out")

    async def test_task_cancel_before_ack_does_not_allow_replay(self):
        await self.start()
        task = asyncio.create_task(self.channel.submit("request-1", "输入"))
        await self.vm.next_frame()
        task.cancel()
        with self.assertRaises(asyncio.CancelledError):
            await task
        with self.assertRaises(TurnError):
            await self.channel.submit("request-1", "输入")
        self.assertEqual(self.reducer.status, "cancelled")

    async def test_subscription_refused_and_oversize_event_fail_closed(self):
        with self.assertRaises(ChatError):
            await self.start(status=403)
        with self.assertRaises(ChatError):
            await self.channel.submit("not-sent", "输入")
        self.assertNotIn("not-sent", self.reducer.state["requests"])

    async def test_invalid_or_oversize_line_stops_consumption(self):
        await self.start()
        await self.submit()
        await self.bytes(b"x" * (MAX_LINE + 1))
        with self.assertRaises(ChatError):
            await self.channel.next_reply(timeout=1)

    async def test_disconnect_ends_subscription_without_resubmitting_turn(self):
        await self.start()
        await self.submit()
        await self.vm.ws.close()
        await asyncio.wait_for(self.running, 1)
        with self.assertRaises(ChatError):
            await self.channel.next_reply(timeout=1)
        with self.assertRaises(ChatError):
            await self.channel.submit("request-2", "输入")

    async def test_node_scope_mismatch_never_opens_a_stream(self):
        wrong = TurnReducer(account_ref="test-owner", node_id="another-node", session_id="test-chat")
        with self.assertRaises(TurnError):
            ChatChannel(self.session, wrong)

    async def test_network_chat_requires_durable_state_and_bounded_timeouts(self):
        volatile = TurnReducer(**self.reducer.scope)
        with self.assertRaises(TurnError):
            ChatChannel(self.session, volatile)
        for value in [None, True, 0, -1, float("nan"), 121]:
            with self.assertRaises(TurnError):
                await self.channel.start(timeout=value)

    async def test_delta_only_and_parentless_final_are_not_adopted(self):
        await self.start()
        await self.submit()
        event = reply("delta")
        event["event"] = "delta.text_append"
        await self.event(event)
        orphan = reply("orphan")
        del orphan["payload"]["reply_to_message_id"]
        await self.event(orphan)
        with self.assertRaises(asyncio.TimeoutError):
            await self.channel.next_reply(timeout=0.02)


if __name__ == "__main__":
    unittest.main()

import asyncio
import json
from pathlib import Path
import tempfile
import sqlite3
import unittest
from types import SimpleNamespace
from unittest.mock import patch
import socket

from impo_devices.xiaowei_tasks import TaskStore, TaskManager, TaskError, ImpoDelegateRunner, tools, DELEGATE, VERSION
from impo_devices.xiaowei_relay import RelaySession, TokenRegistry
from impo_devices.xiaowei_relay import serve_relay
from impo_devices.xiaowei_service import validate_delegation_config

REQUEST = "列出我在 Impo 中的设备和可用能力"


class BridgeTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.path = Path(self.tmp.name)
        self.store = TaskStore(self.path / "tasks.sqlite3")
        self.calls = []
        self.finish = asyncio.Event()

        async def runner(task_id, request):
            self.calls.append((task_id, request))
            await self.finish.wait()
            return {"text": "actual platform reply", "request_id": task_id}
        self.manager = TaskManager(self.store, runner)
        self.relay = RelaySession(self.manager, "device-a", tool_wait_seconds=0)
        self.sent = []

    async def asyncTearDown(self):
        await self.relay.close()
        await self.manager.close()
        self.store.db.close()
        self.tmp.cleanup()

    async def send(self, value):
        self.sent.append(json.loads(value))

    async def input(self, turn=1, text=REQUEST):
        if not self.relay.session:
            await self.relay.server_message(json.dumps({"type": "hello", "session_id": "cloud-session"}), self.send)
        await self.relay.server_message(json.dumps({"type": "stt", "session_id": "cloud-session", "turn_id": turn, "text": text}), self.send)

    async def tool(self, name, args, tool_id="call-1"):
        packet = {"type": "mcp", "session_id": "cloud-session", "payload": {"jsonrpc": "2.0", "id": tool_id,
                  "method": "tools/call", "params": {"name": name, "arguments": args}}}
        value = await self.relay.server_message(json.dumps(packet), self.send)
        await asyncio.sleep(.02)
        return value

    async def test_audio_bytes_unchanged_and_hello_preserved(self):
        raw = b"\0\0\0\x03abc"
        self.assertIs(self.relay.client_message(raw), raw)
        self.assertIs(await self.relay.server_message(raw, self.send), raw)
        hello = {"type": "hello", "audio_params": {"format": "opus", "sample_rate": 16000}, "features": {"wait_filler": True}, "session_config": {"mcp_tools": []}}
        out = json.loads(self.relay.client_message(json.dumps(hello)))
        self.assertEqual(out["audio_params"], hello["audio_params"])
        self.assertTrue(out["features"]["wait_filler"])
        self.assertTrue(out["features"]["mcp"])
        self.assertEqual([t["name"] for t in out["session_config"]["mcp_tools"]], ["impo_delegate", "impo_task_result"])

    async def test_tool_discovery_works_before_input_and_preserves_original_tools(self):
        old = {"name": "existing_tool", "description": "existing", "inputSchema": {"type": "object"}}
        self.relay.client_message(json.dumps({"type": "hello", "session_config": {"mcp_tools": [old]}}))
        await self.relay.server_message(json.dumps({"type": "hello", "session_id": "cloud-session"}), self.send)
        for method in ["initialize", "tools/list"]:
            forwarded = await self.relay.server_message(json.dumps({"type": "mcp", "session_id": "cloud-session", "payload": {"jsonrpc": "2.0", "id": method, "method": method}}), self.send)
            self.assertIsNone(forwarded)
        self.assertEqual(self.sent[0]["payload"]["result"]["protocolVersion"], "2024-11-05")
        names = [t["name"] for t in self.sent[1]["payload"]["result"]["tools"]]
        self.assertEqual(names, ["existing_tool", "impo_delegate", "impo_task_result"])
        self.assertEqual(self.calls, [])

    async def test_duplicate_ids_and_new_call_ids_do_not_resubmit(self):
        await self.input()
        await self.tool("impo_delegate", {})
        await self.tool("impo_delegate", {})
        await self.tool("impo_delegate", {}, "call-2")
        self.assertEqual(len(self.calls), 1)
        task_ids = [json.loads(v["payload"]["result"]["content"][0]["text"])["task_id"] for v in self.sent]
        self.assertEqual(len(set(task_ids)), 1)

    async def test_model_cannot_replace_actual_user_input_or_supply_target(self):
        await self.input()
        for i, args in enumerate([{"request": "另一条指令"}, {"target": "other"}, {"command": "camera.capture"}]):
            await self.tool("impo_delegate", args, "bad-" + str(i))
        self.assertEqual(self.calls, [])
        self.assertTrue(all("error" in v["payload"] for v in self.sent))

    async def test_new_devices_and_operations_need_no_local_target_registration(self):
        requests = ["查询新接入的温度计状态", "把书房的新台灯关掉"]
        for turn, request in enumerate(requests, 1):
            await self.input(turn, request)
            await self.tool("impo_delegate", {}, "new-device-" + str(turn))
        self.assertEqual([c[1] for c in self.calls], requests)
        self.assertFalse(hasattr(self.store, "targets"))
        self.assertNotIn('"enum"', json.dumps(tools()))

    async def test_missing_or_invalid_stt_never_dispatches(self):
        for i, text in enumerate([None, "", "  ", "x" * 2001, "bad\x00text"], 1):
            await self.input(i, text)
            await self.tool("impo_delegate", {}, "no-input-" + str(i))
        self.assertEqual(self.calls, [])
        self.assertEqual(self.store.db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0], 0)

    async def test_stale_stt_cannot_replace_current_request(self):
        await self.input(2, "查询新灯状态")
        await self.input(1, "让另一台设备动作")
        await self.input(2, "改写同一轮请求")
        await self.tool("impo_delegate", {})
        self.assertEqual(self.calls[0][1], "查询新灯状态")
        self.assertEqual(len(self.calls), 1)

    async def test_abort_retires_input_until_new_connection(self):
        await self.input()
        self.relay.client_message(json.dumps({"type": "abort"}))
        await self.input(2, "新请求")
        await self.tool("impo_delegate", {})
        self.assertEqual(self.calls, [])

    async def test_old_tools_return_migration_error_without_dispatch(self):
        await self.input()
        for name in ["impo_device_status", "impo_office_presence"]:
            await self.tool(name, {"target": "reachy"}, name)
        self.assertEqual(self.calls, [])
        self.assertTrue(all(v["payload"]["error"]["message"] == "tool_removed_use_impo_delegate" for v in self.sent))

    async def test_digest_ledger_rejects_changed_request_in_same_turn(self):
        first, created = self.store.start("a", "s", "1", "查询温度计")
        self.assertTrue(created)
        same, created = self.store.start("a", "s", "1", "查询温度计")
        self.assertFalse(created)
        self.assertEqual(first["task_id"], same["task_id"])
        with self.assertRaises(TaskError):
            self.store.start("a", "s", "1", "打开别的设备")
        row = self.store.db.execute("SELECT * FROM tasks").fetchone()
        self.assertEqual(row["operation"], DELEGATE)
        self.assertEqual(len(row["request_digest"]), 64)
        self.assertNotIn("查询温度计", str(dict(row)))

    async def test_old_ledger_migration_preserves_ids_without_replaying(self):
        path = self.path / "legacy.sqlite3"
        with sqlite3.connect(path) as db:
            db.execute("CREATE TABLE tasks (id TEXT PRIMARY KEY, source TEXT NOT NULL, session TEXT NOT NULL, turn TEXT NOT NULL, target TEXT NOT NULL, state TEXT NOT NULL, created REAL NOT NULL, reply TEXT, UNIQUE(source,session,turn))")
            db.execute("INSERT INTO tasks VALUES ('old','a','s','1','reachy','submitting',1,NULL)")
        migrated = TaskStore(path)
        try:
            result = migrated.result("old", "a", "s", "1")
            self.assertEqual(result["state"], "unknown")
            self.assertEqual(result["operation"], "device.health")
            with self.assertRaises(TaskError):
                migrated.start("a", "s", "1", REQUEST)
            self.assertEqual(self.calls, [])
        finally:
            migrated.db.close()

    async def test_runner_preserves_original_request_and_discovers_gadgets(self):
        messages = []
        class Channel:
            reducer = SimpleNamespace(state={"active": None})
            async def submit(self, request_id, message, *, timeout):
                messages.append((request_id, message))
            async def next_reply(self, *, timeout):
                return {"request_id": "generic", "text": "实际平台回复", "message_id": "m", "parent_message_id": "p"}
        request = '让刚接入的灯先关掉，再查温度计；保持用户原话 "完整"'
        runner = ImpoDelegateRunner(Channel())
        result = await runner("generic", request)
        self.assertEqual(result["request_id"], "generic")
        self.assertEqual(len(messages), 1)
        context = json.loads(messages[0][1].splitlines()[1])
        self.assertEqual(context, {"task_id": "generic", "user_request": request})
        self.assertIn("impo_list_gadgets", messages[0][1])
        self.assertIn("动态发现本账户授权", messages[0][1])
        self.assertNotIn("target_node_id", messages[0][1])
        self.assertIn("未知时不自动重试", messages[0][1])

    async def test_unknown_submission_is_not_retried_by_new_tool_id(self):
        async def fails(task_id, request):
            self.calls.append((task_id, request))
            raise TimeoutError()
        self.manager.runner = fails
        await self.input()
        await self.tool("impo_delegate", {})
        await self.tool("impo_delegate", {}, "repeat-unknown")
        self.assertEqual(len(self.calls), 1)
        self.assertEqual(self.store.db.execute("SELECT state FROM tasks").fetchone()[0], "unknown")

    async def test_delegation_requires_explicit_dynamic_mode_without_targets(self):
        validate_delegation_config({"delegation_mode": "impo_dynamic_discovery"})
        for cfg in [{}, {"targets": {}}, {"delegation_mode": "impo_dynamic_discovery", "targets": {}}]:
            with self.assertRaises(ValueError):
                validate_delegation_config(cfg)

    async def test_result_remains_platform_reply_without_physical_claim(self):
        await self.input()
        await self.tool("impo_delegate", {})
        self.finish.set()
        await asyncio.sleep(.02)
        result = self.store.db.execute("SELECT id FROM tasks").fetchone()
        await self.tool("impo_task_result", {"task_id": result["id"]}, "poll")
        value = json.loads(self.sent[-1]["payload"]["result"]["content"][0]["text"])
        self.assertEqual(value["state"], "reply_received")
        self.assertFalse(value["physical_execution_verified"])

    async def test_initial_call_and_poll_wait_for_delayed_reply(self):
        await self.input()
        self.relay.tool_wait_seconds = .3
        await self.tool("impo_delegate", {})
        self.assertEqual(self.sent, [])
        self.finish.set()
        await asyncio.gather(*list(self.relay.jobs))
        initial = json.loads(self.sent[-1]["payload"]["result"]["content"][0]["text"])
        self.assertEqual(initial["state"], "reply_received")
        self.assertEqual(len(self.calls), 1)

        self.finish.clear()
        await self.input(2)
        self.relay.tool_wait_seconds = 0
        await self.tool("impo_delegate", {}, "second-input")
        pending = json.loads(self.sent[-1]["payload"]["result"]["content"][0]["text"])
        count = len(self.sent)
        self.relay.tool_wait_seconds = .3
        await self.tool("impo_task_result", {"task_id": pending["task_id"]}, "wait-poll")
        self.assertEqual(len(self.sent), count)
        self.finish.set()
        await asyncio.gather(*list(self.relay.jobs))
        final = json.loads(self.sent[-1]["payload"]["result"]["content"][0]["text"])
        self.assertEqual(final["state"], "reply_received")
        self.assertEqual(final["task_id"], pending["task_id"])
        self.assertEqual(len(self.calls), 2)

    async def test_new_input_cancels_pending_and_drops_late_delivery(self):
        await self.input()
        await self.tool("impo_delegate", {})
        task_id = self.calls[0][0]
        await self.tool("impo_task_result", {"task_id": task_id}, "poll")
        count = len(self.sent)
        await self.input(2)
        self.finish.set()
        await asyncio.sleep(.03)
        self.assertEqual(len(self.sent), count)
        self.assertEqual(self.store.db.execute("SELECT state FROM tasks").fetchone()[0], "cancelled")
        await self.tool("impo_task_result", {"task_id": task_id}, "old-query")
        self.assertIn("error", self.sent[-1]["payload"])

    async def test_id_cannot_replay_result_in_new_turn(self):
        await self.input()
        await self.tool("impo_delegate", {})
        await self.input(2)
        await self.tool("impo_delegate", {})
        self.assertIn("error", self.sent[-1]["payload"])
        self.assertEqual(len(self.calls), 1)

    async def test_restart_marks_unknown_without_dispatch(self):
        self.store.start("a", "s", "1", REQUEST)
        self.store.db.close()
        self.store = TaskStore(self.path / "tasks.sqlite3")
        self.manager.store = self.store
        row = self.store.db.execute("SELECT state FROM tasks").fetchone()
        self.assertEqual(row[0], "unknown")
        self.assertEqual(self.calls, [])

    async def test_cancellation_before_worker_starts_does_not_dispatch_or_leak(self):
        result = self.manager.start("a", "s", "1", REQUEST)
        self.manager.cancel("a", "s")
        await asyncio.sleep(.02)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.manager.jobs, {})
        self.assertEqual(self.store.result(result["task_id"], "a", "s", "1")["state"], "cancelled")

    async def test_no_input_or_disconnected_impo_never_dispatches(self):
        await self.relay.server_message(json.dumps({"type": "hello", "session_id": "cloud-session"}), self.send)
        await self.tool("impo_delegate", {})
        self.assertEqual(self.calls, [])
        await self.input()
        self.manager.runner = None
        await self.tool("impo_delegate", {}, "not-ready")
        self.assertEqual(self.calls, [])

    async def test_auth_token_is_bound_to_issued_device_and_expiry(self):
        registry = TokenRegistry(self.path / "tokens.sqlite3", clock=lambda: 100)
        registry.add("a", "token", 120)
        self.assertTrue(registry.accepts("a", "token"))
        self.assertFalse(registry.accepts("b", "token"))
        self.assertFalse(registry.accepts("a", "unissued-token"))
        registry.clock = lambda: 121
        self.assertFalse(registry.accepts("a", "token"))

    async def test_real_websocket_audio_continues_while_impo_waits(self):
        from websockets.asyncio.client import connect as real_connect
        from websockets.asyncio.server import serve
        cloud_ready = asyncio.Event()
        cloud_result = asyncio.Event()
        cloud_hellos = []

        async def cloud(ws):
            cloud_hellos.append(json.loads(await ws.recv()))
            await ws.send(json.dumps({"type": "hello", "session_id": "s"}))
            await ws.send(json.dumps({"type": "stt", "session_id": "s", "turn_id": 1, "text": REQUEST}))
            await ws.send(json.dumps({"type": "mcp", "session_id": "s", "payload": {"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": {"name": "impo_delegate", "arguments": {}}}}))
            cloud_ready.set()
            async for packet in ws:
                if isinstance(packet, bytes):
                    await ws.send(packet)
                else:
                    response = json.loads(packet)
                    if response.get("type") == "mcp":
                        cloud_result.set()

        registry = TokenRegistry(self.path / "issued.sqlite3")
        registry.add("device-a", "issued-token", 9999999999)
        sock = socket.socket()
        sock.bind(("127.0.0.1", 0))
        relay_port = sock.getsockname()[1]
        sock.close()
        stop = asyncio.Event()
        async with serve(cloud, "127.0.0.1", 0) as cloud_server:
            cloud_port = cloud_server.sockets[0].getsockname()[1]
            def upstream(uri, **kwargs):
                self.assertEqual(uri, "wss://soul.xiaoweisoul.vip/")
                return real_connect(f"ws://127.0.0.1:{cloud_port}", **kwargs)
            with patch("websockets.asyncio.client.connect", upstream):
                relay_task = asyncio.create_task(serve_relay(host="127.0.0.1", port=relay_port, ssl_context=None,
                    device_id="device-a", registry=registry, manager=self.manager, stop=stop, tool_wait_seconds=.05))
                try:
                    for attempt in range(100):
                        try:
                            device = await real_connect(f"ws://127.0.0.1:{relay_port}/session", origin="http://127.0.0.1", additional_headers={"Device-Id": "device-a", "Authorization": "Bearer issued-token"})
                            break
                        except OSError:
                            await asyncio.sleep(.01)
                    else:
                        self.fail("Relay did not listen")
                    async with device:
                        from websockets.exceptions import InvalidStatus
                        with self.assertRaises(InvalidStatus) as denied:
                            await real_connect(f"ws://127.0.0.1:{relay_port}/session", additional_headers={"Device-Id": "device-a", "Authorization": "Bearer unissued-token"})
                        self.assertEqual(denied.exception.response.status_code, 401)
                        with self.assertRaises(InvalidStatus) as bad_origin:
                            await real_connect(f"ws://127.0.0.1:{relay_port}/session", origin="https://untrusted.invalid", additional_headers={"Device-Id": "device-a", "Authorization": "Bearer issued-token"})
                        self.assertEqual(bad_origin.exception.response.status_code, 403)
                        await device.send(json.dumps({"type": "hello", "session_config": {"mcp_tools": []}}))
                        await asyncio.wait_for(cloud_ready.wait(), 2)
                        await device.recv()
                        await device.recv()
                        # The accepted tool result travels upstream, not to
                        # the unmodified device that has an empty tool list.
                        await asyncio.wait_for(cloud_result.wait(), 2)
                        packet = b"\0\0\0\x03abc"
                        await device.send(packet)
                        self.assertEqual(await asyncio.wait_for(device.recv(), 2), packet)
                        self.assertFalse(self.finish.is_set())
                        self.assertEqual(len(self.calls), 1)
                        self.assertTrue(cloud_hellos[0]["features"]["mcp"])
                finally:
                    stop.set()
                    await asyncio.wait_for(relay_task, 3)


if __name__ == "__main__":
    unittest.main()

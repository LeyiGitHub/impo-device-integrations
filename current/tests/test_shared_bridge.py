"""Shared source isolation and Reachy input fencing; no physical actions."""
import asyncio
import json
import os
from pathlib import Path
import socket
import tempfile
import time
import unittest
from types import SimpleNamespace
from unittest.mock import patch

from impo_devices.delegation import TaskStore, TaskManager, TaskError
from impo_devices.link import run_link_with_uplink
from impo_devices.chat import ChatError
from impo_devices.delegation_link import TaskChannelWorker
from reachy_uplink import CONTRACT, TaskPort, VoiceScope


class SharedTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.store = TaskStore(self.root / "reachy.sqlite3", task_prefix="rb-")
        self.calls = []
        self.finish = asyncio.Event()

        async def runner(task_id, request):
            self.calls.append((task_id, request))
            await self.finish.wait()
            return {"request_id": task_id, "text": "platform reply"}
        self.manager = TaskManager(self.store, runner)
        self.scope = VoiceScope(self.manager, "reachy-node", "authenticated-control")

    async def asyncTearDown(self):
        await self.manager.close()
        self.store.db.close()
        self.tmp.cleanup()

    def context(self, sequence=1, text="列出我的 IMPO 设备"):
        return {"contract": CONTRACT, "control_session_id": "authenticated-control",
                "turn_id": "turn-" + str(sequence), "turn_sequence": sequence,
                "request": text, "deadline_unix_ms": int((time.time() + 60) * 1000)}

    async def call(self, context=None, **kw):
        return await self.scope.call("impo_delegate", {}, context or self.context(), wait_seconds=0, **kw)

    async def test_duplicate_turn_submits_once_and_preserves_rb_namespace(self):
        first = await self.call()
        second = await self.call()
        await asyncio.sleep(0)
        self.assertEqual(first["task_id"], second["task_id"])
        self.assertTrue(first["task_id"].startswith("rb-"))
        self.assertEqual(len(self.calls), 1)
        self.assertFalse(first["physical_execution_verified"])

    async def test_cannot_substitute_model_arguments_or_missing_server_context(self):
        for args, ctx in (({"request": "替代原话"}, self.context()), ({}, {}), ({}, {"request": "hi"})):
            with self.assertRaises(TaskError):
                await self.scope.call("impo_delegate", args, ctx, wait_seconds=0)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.store.db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0], 0)

    async def test_wrong_session_expired_and_unbounded_context_never_submit(self):
        for key, value in (("control_session_id", "other"), ("deadline_unix_ms", 1),
                           ("deadline_unix_ms", int((time.time() + 121) * 1000)),
                           ("turn_sequence", True), ("request", "x" * 2001)):
            ctx = self.context(); ctx[key] = value
            with self.assertRaises(TaskError):
                await self.call(ctx)
        self.assertEqual(self.calls, [])

    async def test_new_turn_cancels_local_wait_and_rejects_old_turn(self):
        first = await self.call()
        await asyncio.sleep(0)
        await self.call(self.context(2))
        await asyncio.sleep(0)
        self.assertEqual(self.store.result(first["task_id"], "reachy-node", "authenticated-control", "turn-1")["state"], "cancelled")
        with self.assertRaisesRegex(TaskError, "stale_voice_turn"):
            await self.call(self.context(1))
        with self.assertRaisesRegex(TaskError, "voice_turn_changed"):
            await self.call(self.context(2, "不同原话"))

    async def test_poll_cannot_read_another_turn_or_source(self):
        first = await self.call()
        with self.assertRaisesRegex(TaskError, "task_scope_mismatch"):
            await self.scope.call("impo_task_result", {"task_id": first["task_id"]}, self.context(2), wait_seconds=0)
        with self.assertRaises(TaskError):
            self.store.result(first["task_id"], "xiaowei-node", "authenticated-control", "turn-1")

    async def test_disconnection_consumes_pending_task_without_remote_cancel_claim(self):
        first = await self.call()
        self.scope.close()
        await asyncio.sleep(0)
        replay = await self.call()
        self.assertEqual(replay["state"], "cancelled")
        self.assertFalse(replay["remote_cancel_confirmed"])
        self.assertEqual(self.store.db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0], 1)

    async def test_retired_connection_close_cannot_cancel_replacement_turn(self):
        await self.call()
        replacement = VoiceScope(self.manager, "reachy-node", "authenticated-control")
        second = await replacement.call("impo_delegate", {}, self.context(2), wait_seconds=0)
        self.scope.close()
        self.assertIn(self.store.result(second["task_id"], "reachy-node", "authenticated-control", "turn-2")["state"], {"pending", "submitting"})

    async def test_deadline_cancels_pending_job_without_retry(self):
        value = self.manager.start("reachy-node", "s", "t", "查设备", deadline=time.time() + .02)
        await asyncio.sleep(.04)
        replay = self.manager.start("reachy-node", "s", "t", "查设备", deadline=time.time() + 1)
        self.assertEqual(replay["state"], "unknown")
        self.assertEqual(len(self.calls), 1)
        self.assertEqual(value["task_id"], replay["task_id"])

    async def test_cannot_open_reachy_ledger_as_xiaowei(self):
        await self.call()
        with self.assertRaisesRegex(TaskError, "task_namespace_mismatch"):
            TaskStore(self.root / "reachy.sqlite3")

    async def test_closed_reply_subscription_retires_worker_readiness(self):
        class Channel:
            def __init__(self, session, reducer):
                self.subscription = SimpleNamespace(done=asyncio.get_running_loop().create_future())
            async def start(self):
                pass
            async def close(self):
                if not self.subscription.done.done():
                    self.subscription.done.set_result(None)
        readiness = []
        worker = TaskChannelWorker(None, self.manager, account_ref="fixture-owner", node_id="fixture-node",
                                   session_id="fixture-tasks", state_path=self.root / "chat.json",
                                   source_kind="reachy_lifelike", on_ready=readiness.append)
        stop = asyncio.Event()
        with patch("impo_devices.delegation_link.ChatChannel", Channel):
            task = asyncio.create_task(worker.run(stop))
            await asyncio.sleep(0)
            self.assertEqual(readiness, [True])
            worker.channel.subscription.done.set_result(None)
            with self.assertRaises(ChatError):
                await task
            await worker.close()
        self.assertIsNone(self.manager.runner)
        self.assertEqual(readiness, [True, False])

    @unittest.skipUnless(hasattr(socket, "SO_PEERCRED"), "Reachy uses Linux peer credentials")
    async def test_port_closes_bound_clients_before_waiting_for_server(self):
        port = TaskPort(self.root / "task.sock", self.manager, "reachy-node")
        await port.start()
        reader, writer = await asyncio.open_unix_connection(str(port.path))
        try:
            writer.write(b'{"id":"b","method":"bind","control_session_id":"fixture-control"}\n')
            await writer.drain()
            self.assertTrue(json.loads(await reader.readline())["result"]["bound"])
            await asyncio.wait_for(port.close(), 1)
            self.assertEqual(await asyncio.wait_for(reader.read(), 1), b"")
        finally:
            writer.close()
            await writer.wait_closed()
            await port.close()

    @unittest.skipUnless(hasattr(socket, "SO_PEERCRED"), "Reachy uses Linux peer credentials")
    async def test_real_unix_port_is_private_and_has_no_implicit_voice_binding(self):
        port = TaskPort(self.root / "task.sock", self.manager, "reachy-node")
        await port.start()
        try:
            self.assertEqual((self.root / "task.sock").stat().st_mode & 0o777, 0o600)
            reader, writer = await asyncio.open_unix_connection(str(port.path))
            writer.write(b'{"id":"s","method":"status"}\n')
            await writer.drain()
            self.assertFalse(json.loads(await reader.readline())["result"]["native_voice_enabled"])
            packet = {"id": "bad", "method": "call", "tool": "impo_delegate", "arguments": {}, "context": self.context()}
            writer.write(json.dumps(packet).encode() + b"\n"); await writer.drain()
            self.assertEqual(json.loads(await reader.readline())["error"], "trusted_voice_session_required")
            writer.write(b'{"id":"b","method":"bind","control_session_id":"authenticated-control"}\n'); await writer.drain()
            self.assertTrue(json.loads(await reader.readline())["result"]["bound"])
            self.finish.set()
            packet["id"] = "ok"
            writer.write(json.dumps(packet).encode() + b"\n"); await writer.drain()
            result = json.loads(await reader.readline())["result"]
            self.assertEqual(result["state"], "reply_received")
            self.assertFalse(result["physical_execution_verified"])
            writer.close(); await writer.wait_closed()
        finally:
            await port.close()


class OptionalWorkerTests(unittest.IsolatedAsyncioTestCase):
    async def test_failed_optional_subscription_recovers_on_same_device_link(self):
        stop, recovered = asyncio.Event(), asyncio.Event()
        attempts, closed = [], []
        class Session:
            registered_at = 1
            async def run(self, local_stop):
                await local_stop.wait()
                return "stopped"
        class Worker:
            def __init__(self):
                attempts.append(self)
            async def run(self, local_stop):
                if len(attempts) == 1:
                    raise ChatError("fixture subscription lost")
                recovered.set()
                await local_stop.wait()
            async def close(self):
                closed.append(self)
        task = asyncio.create_task(run_link_with_uplink(Session(), stop, Worker, required=False, retry_delay=.01))
        await asyncio.wait_for(recovered.wait(), 1)
        self.assertEqual(len(attempts), 2)
        self.assertEqual(closed, attempts[:1])
        self.assertFalse(task.done())
        stop.set()
        self.assertEqual(await task, "stopped")
        self.assertEqual(closed, attempts)

    async def test_optional_factory_failure_keeps_original_device_link(self):
        stop, started = asyncio.Event(), asyncio.Event()
        class Session:
            registered_at = 1
            async def run(self, local_stop):
                await local_stop.wait()
                return "stopped"
        def factory():
            started.set()
            raise RuntimeError("private state unavailable")
        task = asyncio.create_task(run_link_with_uplink(Session(), stop, factory, required=False))
        await asyncio.wait_for(started.wait(), 1)
        await asyncio.sleep(.01)
        self.assertFalse(task.done())
        stop.set()
        self.assertEqual(await asyncio.wait_for(task, 1), "stopped")

    async def test_optional_task_failure_keeps_original_device_link(self):
        stop, failed, link_closed = asyncio.Event(), asyncio.Event(), asyncio.Event()
        class Session:
            registered_at = 1
            async def run(self, local_stop):
                await local_stop.wait()
                link_closed.set()
                return "stopped"
        class Worker:
            async def run(self, local_stop):
                failed.set()
                raise RuntimeError("subscription unavailable")
            async def close(self):
                pass
        task = asyncio.create_task(run_link_with_uplink(Session(), stop, Worker, required=False))
        await asyncio.wait_for(failed.wait(), 1)
        await asyncio.sleep(.01)
        self.assertFalse(task.done())
        self.assertFalse(link_closed.is_set())
        stop.set()
        self.assertEqual(await asyncio.wait_for(task, 1), "stopped")


if __name__ == "__main__":
    unittest.main()

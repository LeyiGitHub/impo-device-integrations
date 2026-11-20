import asyncio
from pathlib import Path
from types import SimpleNamespace
import tempfile
import unittest

from impo_devices.delegation import ImpoDelegateRunner, TaskManager, TaskStore, TaskError


class RetainedTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.store = TaskStore(Path(self.temp.name) / "tasks.sqlite3")
        self.entered = asyncio.Event()
        self.replies = asyncio.Queue()
        self.submissions = []
        owner = self
        class Channel:
            def __init__(self):
                self.reducer = SimpleNamespace(state={"active": None}, close=lambda _: self.reducer.state.update(active=None))
            async def submit(self, task, message, **kw):
                owner.submissions.append(task)
                self.reducer.state["active"] = {"request_id": task}
                owner.entered.set()
            async def next_reply(self, **kw): return await owner.replies.get()
        self.runner = ImpoDelegateRunner(Channel())
        self.manager = TaskManager(self.store, self.runner, retain_cancelled_results=True)

    async def asyncTearDown(self):
        await self.manager.close()
        self.store.db.close()
        self.temp.cleanup()

    async def test_new_turn_retires_delivery_but_keeps_original_receipt_readable(self):
        task = self.manager.start("box", "session", "old", "查询对方状态")["task_id"]
        await self.entered.wait()
        self.manager.cancel("box", "session", turn="old")
        self.assertEqual(self.store.result(task, "box", "session", "old")["state"], "cancelled")
        self.assertEqual(self.manager.query(task, "box", "session", "new")["state"], "submitting")
        await self.replies.put({"request_id": task, "text": "对方在线", "message_id": "m", "parent_message_id": "p"})
        await self.manager.jobs[task]
        result = self.manager.query(task, "box", "session", "new")
        self.assertEqual(result["state"], "reply_received")
        self.assertEqual(result["delivery_state"], "cancelled")
        self.assertTrue(result["from_previous_turn"])
        self.assertEqual(result["platform_reply"]["text"], "对方在线")
        self.assertEqual(self.submissions, [task])
        self.assertEqual(self.store.result(task, "box", "session", "old")["state"], "cancelled")
        for source, session in (("other", "session"), ("box", "other-session")):
            with self.assertRaises(TaskError): self.manager.query(task, source, session, "new")

    async def test_cancel_before_submission_never_dispatches_later(self):
        task = self.manager.start("box", "session", "old", "做一次动作")["task_id"]
        self.manager.cancel("box", "session")
        await asyncio.sleep(.01)
        self.assertEqual(self.submissions, [])
        self.assertEqual(self.manager.query(task, "box", "session", "new")["state"], "cancelled")

    async def test_cancel_while_queued_behind_another_task_does_not_start_it(self):
        await self.runner.lock.acquire()
        task = self.manager.start("box", "session", "old", "做一次动作")["task_id"]
        await asyncio.sleep(.01)
        self.manager.cancel("box", "session")
        self.runner.lock.release()
        await asyncio.sleep(.01)
        self.assertEqual(self.submissions, [])
        self.assertEqual(self.manager.query(task, "box", "session", "new")["delivery_state"], "cancelled")

    async def test_shutdown_retains_unknown_not_a_false_remote_cancel(self):
        task = self.manager.start("box", "session", "old", "做一次动作")["task_id"]
        await self.entered.wait()
        self.manager.cancel("box", "session")
        await self.manager.close()
        result = self.manager.query(task, "box", "session", "new")
        self.assertEqual(result["state"], "unknown")
        self.assertFalse(result["remote_cancel_confirmed"])

    async def test_voice_scope_queries_previous_result_using_new_trusted_turn(self):
        import time
        from reachy_uplink import VoiceScope, CONTRACT
        scope = VoiceScope(self.manager, "box", "session")
        def context(sequence):
            return {"contract": CONTRACT, "control_session_id": "session", "turn_id": str(sequence),
                    "turn_sequence": sequence, "request": "查询状态" if sequence == 1 else "刚才结果呢",
                    "deadline_unix_ms": int((time.time() + 60) * 1000)}
        first = await scope.call("impo_delegate", {}, context(1), wait_seconds=0)
        await self.entered.wait()
        await self.replies.put({"request_id": first["task_id"], "text": "对方在线", "message_id": "m", "parent_message_id": "p"})
        result = await scope.call("impo_task_result", {"task_id": first["task_id"]}, context(2))
        self.assertEqual(result["state"], "reply_received")
        self.assertTrue(result["from_previous_turn"])
        self.assertEqual(self.submissions, [first["task_id"]])

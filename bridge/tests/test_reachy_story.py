import asyncio
from pathlib import Path
import tempfile
import threading
import unittest

from reachy_story import StoryController, build_story_session


class StoryTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name) / "ops.sqlite3"

    def test_original_operation_survives_restart_without_replaying_output(self):
        calls = []
        def native(body=None):
            calls.append(body)
            return {"state": "submitted", "physical_playback_verified": False}
        controller = StoryController(self.path, request=native)
        first = controller.execute("native-id", "story.play", {})
        again = StoryController(self.path, request=native).execute("native-id", "story.play", {})
        self.assertTrue(first["ok"])
        self.assertTrue(again["payload"]["duplicate"])
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0]["operation_id"], "native-id")
        self.assertFalse(first["payload"]["evidence"]["physical_execution_verified"])

    def test_lost_transport_and_conflicting_replay_never_dispatch_again(self):
        calls = []
        def lost(body):
            calls.append(body)
            raise TimeoutError()
        controller = StoryController(self.path, request=lost)
        self.assertFalse(controller.execute("lost", "story.play", {})["ok"])
        self.assertEqual(controller.execute("lost", "story.play", {})["payload"]["status"], "unknown")
        self.assertEqual(controller.execute("lost", "story.stop", {})["error"], "request_conflict")
        self.assertEqual(len(calls), 1)

    def test_status_and_invalid_parameters_have_no_output_effects(self):
        calls = []
        controller = StoryController(self.path, request=lambda body=None: calls.append(body) or {"resume_context_available": False})
        for name, args in (("story.play", {"text": "other task"}), ("story.stop", {"interrupt": True}),
                           ("story.play", {"interrupt": "yes"})):
            self.assertFalse(controller.execute("bad", name, args)["ok"])
        self.assertEqual(calls, [])
        self.assertTrue(controller.execute("read", "story.playback_status", {})["ok"])
        self.assertEqual(calls, [None])


class SessionTests(unittest.IsolatedAsyncioTestCase):
    async def test_stop_bypasses_inflight_play_and_preserves_real_invoke_ids(self):
        results = []
        entered, release = threading.Event(), threading.Event()
        class Controller:
            def execute(self, operation, command, args):
                if command == "story.play":
                    entered.set(); release.wait(3)
                return {"ok": True, "payload": {"operation_id": operation}}
        class Base:
            async def send(self, value): results.append(value)
            async def _invoke(self, message): raise AssertionError("story passed to generic executor")
        session = build_story_session(Base, Controller())()
        play = asyncio.create_task(session._invoke({"id": "play-id", "command": "story.play", "params": {}}))
        try:
            self.assertTrue(await asyncio.to_thread(entered.wait, 1))
            await asyncio.wait_for(session._invoke({"id": "stop-id", "command": "story.stop", "params": {}}), 1)
            self.assertEqual(results[0]["id"], "stop-id")
        finally:
            release.set(); await play
        self.assertEqual(results[-1]["payload"]["operation_id"], "play-id")

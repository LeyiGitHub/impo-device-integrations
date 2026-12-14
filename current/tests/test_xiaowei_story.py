import asyncio
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import tempfile
import unittest

from impo_devices.xiaowei_story import StoryStore, STORY_TOOL, SESSION_PROMPT, command_specs
from impo_devices.xiaowei_tasks import TaskError, TaskStore, TaskManager
from impo_devices.xiaowei_relay import RelaySession


STORY = {"title": "小狐狸上台", "content": "小狐狸要上台讲故事，紧张得尾巴发抖。小兔陪它练习了一遍。最后它勇敢地走上台。"}


class StoryStoreTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.path = Path(self.tmp.name) / "published-story.json"
        self.store = StoryStore(self.path, clock=lambda: 100)

    def tearDown(self):
        self.tmp.cleanup()

    def test_publish_survives_restart_without_starting_playback_or_tracking_progress(self):
        self.assertEqual(self.store.command("story.status", {})["payload"]["state"], "no_story")
        result = self.store.command("story.publish", STORY)
        self.assertTrue(result["ok"])
        self.assertFalse(result["payload"]["playback_started"])
        self.assertNotIn("content", result["payload"])
        loaded = StoryStore(self.path).read()
        self.assertEqual(loaded["content"], STORY["content"])
        self.assertEqual(loaded["version"], 1)
        self.assertEqual(self.path.stat().st_mode & 0o777, 0o600)
        self.assertNotIn("cursor", loaded)

    def test_idempotent_republication_and_new_revision(self):
        first = self.store.publish(STORY)
        same = self.store.publish(STORY | {"content_kind": "text"})
        self.assertEqual(first["story_id"], same["story_id"])
        self.assertFalse(same["changed"])
        self.assertEqual(same["version"], 1)
        new = self.store.publish(STORY | {"content": "小狐狸遇见了小熊。", "content_kind": "outline"})
        self.assertNotEqual(first["story_id"], new["story_id"])
        self.assertEqual(new["version"], 2)

    def test_bad_publish_never_replaces_confirmed_story(self):
        self.store.publish(STORY)
        for args in [None, {}, STORY | {"content": ""}, STORY | {"content": "a" * 3001},
                     STORY | {"content": "bad\x00text"}, STORY | {"content_kind": "url"},
                     STORY | {"content": "\ud800"}, STORY | {"device_id": "other"},
                     STORY | {"title": "x" * 81}]:
            with self.subTest(args=repr(args)[:70]):
                self.assertFalse(self.store.command("story.publish", args)["ok"])
                self.assertEqual(self.store.read()["content"], STORY["content"])

    def test_status_is_content_evidence_and_rejects_arguments(self):
        self.store.publish(STORY)
        status = self.store.command("story.status", {})["payload"]
        self.assertFalse(status["playback_tracked"])
        self.assertEqual(status["resume_mode"], "conversation_context")
        self.assertNotIn("content", status["story"])
        self.assertEqual(status["story"]["content_characters"], len(STORY["content"]))
        self.assertFalse(self.store.command("story.status", {"device": "other"})["ok"])
        self.assertFalse(self.store.command("speaker.say", {})["ok"])

    def test_concurrent_duplicate_invokes_publish_one_revision(self):
        with ThreadPoolExecutor(max_workers=4) as pool:
            results = list(pool.map(self.store.publish, [STORY] * 8))
        self.assertEqual({r["version"] for r in results}, {1})
        self.assertEqual(sum(r["changed"] for r in results), 1)

    def test_corrupt_or_exposed_publication_is_not_overwritten(self):
        self.store.publish(STORY)
        value = json.loads(self.path.read_text())
        value["content"] = "篡改的正文"
        self.path.write_text(json.dumps(value))
        with self.assertRaises(TaskError):
            self.store.read()
        self.assertFalse(self.store.command("story.publish", STORY)["ok"])
        self.path.chmod(0o644)
        with self.assertRaises(TaskError):
            self.store.read()

    def test_symlink_publication_is_rejected(self):
        other = self.path.parent / "other.json"
        other.write_text("{}")
        self.path.symlink_to(other)
        with self.assertRaises(TaskError):
            StoryStore(self.path)

    def test_manifest_and_runtime_story_contracts_match(self):
        manifest = json.loads((Path(__file__).resolve().parents[1] / "config/xiaowei-source.manifest.json").read_text())
        for name, spec in command_specs().items():
            command = next(c for c in manifest["commands"] if c["name"] == name)
            self.assertEqual(command["parameters"]["properties"], spec["required"] | spec["optional"])
            self.assertEqual(command["parameters"]["required"], list(spec["required"]))


class StoryRelayTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.path = Path(self.tmp.name)
        self.stories = StoryStore(self.path / "published-story.json")
        self.tasks = TaskStore(self.path / "tasks.sqlite3")
        # Story reading must work without an Impo Agent connection.
        self.manager = TaskManager(self.tasks)
        self.relay = RelaySession(self.manager, "physical-box", story_store=self.stories)
        self.sent = []

    async def asyncTearDown(self):
        await self.relay.close()
        await self.manager.close()
        self.tasks.db.close()
        self.tmp.cleanup()

    async def send(self, raw):
        self.sent.append(json.loads(raw))

    async def input(self, turn=1, text="讲今天准备的故事"):
        if not self.relay.session:
            await self.relay.server_message(json.dumps({"type": "hello", "session_id": "s"}), self.send)
        await self.relay.server_message(json.dumps({"type": "stt", "session_id": "s", "turn_id": turn, "text": text}), self.send)

    async def get_story(self, call_id=1, args=None):
        packet = {"type": "mcp", "session_id": "s", "payload": {"jsonrpc": "2.0", "id": call_id,
                  "method": "tools/call", "params": {"name": STORY_TOOL, "arguments": {} if args is None else args}}}
        self.assertIsNone(await self.relay.server_message(json.dumps(packet), self.send))
        await asyncio.gather(*list(self.relay.jobs))
        return self.sent[-1]["payload"]

    def test_hello_preserves_native_tools_prompt_and_audio_parameters(self):
        old = {"name": "native", "inputSchema": {"type": "object"}}
        hello = {"type": "hello", "audio_params": {"format": "opus"},
                 "session_config": {"prompt": "原来的人设", "mcp_tools": [old]}}
        out = json.loads(self.relay.client_message(json.dumps(hello)))
        self.assertEqual(out["audio_params"], hello["audio_params"])
        self.assertEqual(out["session_config"]["mcp_tools"][0], old)
        self.assertEqual(out["session_config"]["prompt"], "原来的人设\n" + SESSION_PROMPT)
        self.assertIn(STORY_TOOL, [t["name"] for t in out["session_config"]["mcp_tools"]])

    def test_tool_collision_is_rejected(self):
        with self.assertRaises(TaskError):
            self.relay.client_message(json.dumps({"type": "hello", "session_config": {"mcp_tools": [{"name": STORY_TOOL}]}}))

    async def test_retrieval_returns_full_published_content_without_impo_task(self):
        self.stories.publish(STORY)
        await self.input()
        response = await self.get_story()
        value = json.loads(response["result"]["content"][0]["text"])
        self.assertEqual(value["state"], "story_ready")
        self.assertEqual(value["story"]["content"], STORY["content"])
        self.assertFalse(value["playback_tracked"])
        self.assertEqual(self.tasks.db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0], 0)

    async def test_missing_publication_is_explicit_and_not_invented(self):
        await self.input()
        response = await self.get_story()
        value = json.loads(response["result"]["content"][0]["text"])
        self.assertEqual(value["state"], "no_story")
        self.assertIsNone(value["story"])

    async def test_same_session_pins_story_and_passes_interruption_audio_unchanged(self):
        self.stories.publish(STORY)
        await self.input()
        first = await self.get_story()
        self.stories.publish(STORY | {"title": "另一故事", "content": "新故事"})
        stt = json.dumps({"type": "stt", "session_id": "s", "turn_id": 2, "text": "为什么小狐狸害怕？"})
        self.assertEqual(await self.relay.server_message(stt, self.send), stt)
        pcm = b"unchanged audio"
        self.assertIs(await self.relay.server_message(pcm, self.send), pcm)
        self.assertIs(self.relay.client_message(pcm), pcm)
        second = await self.get_story(2)
        self.assertEqual(first["result"], second["result"])
        self.assertEqual(self.relay.loaded_story["title"], STORY["title"])
        fresh = RelaySession(self.manager, "physical-box", story_store=self.stories)
        try:
            await fresh.server_message(json.dumps({"type": "hello", "session_id": "s"}), self.send)
            await fresh.server_message(json.dumps({"type": "stt", "session_id": "s", "turn_id": 1, "text": "讲今天准备的故事"}), self.send)
            packet = {"type": "mcp", "session_id": "s", "payload": {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": STORY_TOOL, "arguments": {}}}}
            await fresh.server_message(json.dumps(packet), self.send)
            await asyncio.gather(*list(fresh.jobs))
            self.assertEqual(fresh.loaded_story["title"], "另一故事")
        finally:
            await fresh.close()

    async def test_no_turn_or_model_supplied_content_cannot_read_or_write(self):
        self.stories.publish(STORY)
        await self.relay.server_message(json.dumps({"type": "hello", "session_id": "s"}), self.send)
        self.assertIn("error", await self.get_story())
        await self.input()
        self.assertIn("error", await self.get_story(2, STORY))
        self.assertEqual(self.stories.read()["version"], 1)

    async def test_interruption_drops_late_story_delivery(self):
        import threading
        started, release = threading.Event(), threading.Event()
        def slow_read():
            started.set()
            release.wait(2)
            return None
        self.stories.read = slow_read
        await self.input()
        pending = asyncio.create_task(self.get_story())
        await asyncio.to_thread(started.wait, 1)
        await self.input(2, "不用讲了")
        release.set()
        await asyncio.gather(pending, return_exceptions=True)
        self.assertEqual(self.sent, [])


if __name__ == "__main__":
    unittest.main()

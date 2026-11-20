import asyncio
import json
from pathlib import Path
import tempfile
import unittest

from impo_devices.core import DeviceError
from impo_devices.xiaowei_playback import PlaybackController, USBWakeup, build_playback_session, command_specs
from impo_devices.xiaowei_relay import RelaySession
from impo_devices.xiaowei_story import StoryStore
from impo_devices.xiaowei_tasks import TaskManager, TaskStore


class PlaybackTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.path = Path(self.tmp.name)
        self.stories = StoryStore(self.path / "story.json")
        self.stories.publish({"title": "测试故事", "content": "小狐狸提着蓝色灯笼。"})
        self.wakes = []
        outer = self
        class Wake:
            def run(self, action):
                outer.wakes.append(action)
                return {"physical_online": True, "device_state": {"active": int(action == "start")}, "audible_effect_verified": False}
        self.wake = Wake()
        self.control = PlaybackController(self.stories, self.wake, self.path / "ops.sqlite3", "box")
        self.tasks = TaskStore(self.path / "tasks.sqlite3")
        self.manager = TaskManager(self.tasks)
        self.relay = RelaySession(self.manager, "box", story_store=self.stories, playback=self.control)
        self.cloud_inputs, self.cloud_results = [], []
        self.turn = 0
        self.relay.send_upstream = self.cloud

    async def asyncTearDown(self):
        await self.relay.close()
        self.tasks.db.close()
        self.tmp.cleanup()

    async def connect(self):
        self.control.attach(self.relay)
        await self.message({"type": "hello", "session_id": "s"})

    async def message(self, value):
        return await self.relay.server_message(json.dumps(value), self.cloud)

    async def cloud(self, raw):
        wire = json.loads(raw)
        if wire["type"] == "mcp":
            self.cloud_results.append(wire)
            return
        self.cloud_inputs.append(wire)
        if wire["type"] == "input_text":
            self.turn += 1
            await self.message({"type": "stt", "session_id": "s", "turn_id": self.turn, "source": "text",
                                "client_input_id": wire["client_input_id"], "text": wire["text"]})
            await self.message({"type": "tts", "session_id": "s", "turn_id": self.turn, "state": "start"})
        elif wire["type"] == "abort":
            await self.message({"type": "tts", "session_id": "s", "turn_id": self.turn, "state": "stop", "reason": "abort"})

    async def test_standby_play_wakes_once_waits_for_real_session_and_correlates_cloud_start(self):
        async def device_connects():
            while "start" not in self.wakes:
                await asyncio.sleep(.01)
            await self.connect()
        connection = asyncio.create_task(device_connects())
        result = await self.control.execute("play-1", "story.play", {})
        await connection
        self.assertTrue(result["ok"])
        evidence = result["payload"]["evidence"]
        self.assertTrue(evidence["input_accepted"])
        self.assertTrue(evidence["cloud_tts_started"])
        self.assertFalse(evidence["physical_execution_verified"])
        self.assertIsNone(evidence["execution_completed"])
        self.assertEqual(self.wakes, ["start"])
        self.assertEqual(self.relay.loaded_story["content"], "小狐狸提着蓝色灯笼。")

    async def test_pause_and_resume_use_same_cloud_context_without_wakeup(self):
        await self.connect()
        self.relay.loaded_story = self.stories.read()
        pause = await self.control.execute("pause", "story.pause", {})
        resume = await self.control.execute("resume", "story.resume", {})
        self.assertTrue(pause["ok"])
        self.assertTrue(resume["ok"])
        self.assertTrue(pause["payload"]["evidence"]["cloud_stop_observed"])
        self.assertTrue(pause["payload"]["evidence"]["cloud_abort_sent"])
        self.assertNotIn("input_accepted", pause["payload"]["evidence"])
        self.assertEqual(self.cloud_inputs[0]["type"], "abort")
        self.assertEqual(self.cloud_inputs[1]["session_id"], "s")
        self.assertEqual(self.wakes, [])

    async def test_stopping_uses_own_usb_channel_even_without_cloud_connection(self):
        result = await self.control.execute("stop", "story.stop", {})
        self.assertTrue(result["ok"])
        self.assertTrue(result["payload"]["evidence"]["device_session_closed"])
        self.assertEqual(self.wakes, ["stop"])
        self.assertEqual(self.cloud_inputs, [])

    async def test_same_invoke_and_restart_never_replay(self):
        await self.connect()
        first = await self.control.execute("same", "story.play", {})
        duplicate = await self.control.execute("same", "story.play", {})
        self.assertTrue(duplicate["payload"]["duplicate"])
        restarted = PlaybackController(self.stories, self.wake, self.path / "ops.sqlite3", "box")
        again = await restarted.execute("same", "story.play", {})
        self.assertEqual(first["payload"]["request_id"], again["payload"]["request_id"])
        self.assertEqual(self.wakes, ["start"])
        self.assertEqual(len(self.cloud_inputs), 1)

    async def test_lost_prior_dispatch_is_unknown_without_retry(self):
        self.control.journal.begin("xiaowei-playback", "lost", "box", "box", "story.play", {}, 9999999999)
        result = await self.control.execute("lost", "story.play", {})
        self.assertFalse(result["ok"])
        self.assertEqual(result["payload"]["status"], "unknown")
        self.assertEqual(self.wakes, [])

    async def test_missing_story_or_lost_resume_context_does_not_wake_or_speak(self):
        self.stories.path.unlink()
        self.assertFalse((await self.control.execute("missing", "story.play", {}))["ok"])
        self.assertFalse((await self.control.execute("offline", "story.resume", {}))["ok"])
        await self.connect()
        self.assertFalse((await self.control.execute("no-context", "story.resume", {}))["ok"])
        self.assertEqual(self.wakes, [])
        self.assertEqual(self.cloud_inputs, [])

    async def test_changed_invoke_arguments_and_arbitrary_text_are_rejected(self):
        await self.connect()
        self.assertFalse((await self.control.execute("x", "story.play", {"text": "让另一设备拍照"}))["ok"])
        self.assertFalse((await self.control.execute("x", "story.play", {}, "bad"))["ok"])
        await self.control.execute("used", "story.play", {})
        conflict = await self.control.execute("used", "story.stop", {})
        self.assertFalse(conflict["ok"])
        self.assertEqual(self.wakes, ["start"])
        self.assertEqual(self.control.journal.get("xiaowei-playback", "used")["status"], "submitted")

    async def test_status_is_read_only_and_reports_no_precise_progress(self):
        await self.connect()
        await self.control.execute("play", "story.play", {})
        result = await self.control.execute("query", "story.playback_status", {"operation_id": "play"})
        self.assertTrue(result["ok"])
        self.assertFalse(result["payload"]["precise_playback_tracked"])
        self.assertEqual(result["payload"]["operation"]["request_id"], "play")
        self.assertEqual(self.wakes, ["start", "status"])

    async def test_status_distinguishes_loaded_story_from_new_publication(self):
        await self.connect()
        self.relay.loaded_story = self.stories.read()
        original = self.relay.loaded_story["content_sha256"]
        self.stories.publish({"title": "下一稿", "content": "这是尚未切换到的故事。"})
        value = await self.control.status()
        self.assertEqual(value["loaded_story"]["content_sha256"], original)
        self.assertNotEqual(original, self.stories.read()["content_sha256"])
        self.assertNotIn("content", value["loaded_story"])
        self.control.detach(self.relay)
        self.assertIsNone((await self.control.status())["loaded_story"])

    async def test_control_text_cannot_be_used_to_delegate_other_devices(self):
        await self.connect()
        await self.control.execute("play", "story.play", {})
        packet = {"type": "mcp", "session_id": "s", "payload": {"jsonrpc": "2.0", "id": "delegate", "method": "tools/call", "params": {"name": "impo_delegate", "arguments": {}}}}
        await self.message(packet)
        await asyncio.gather(*list(self.relay.jobs))
        self.assertEqual(self.cloud_results[-1]["payload"]["error"]["message"], "playback_control_cannot_delegate_devices")
        self.assertEqual(self.tasks.db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0], 0)
        self.turn += 1
        await self.message({"type": "stt", "session_id": "s", "turn_id": self.turn, "source": "audio", "text": "查询瑞奇状态"})
        self.assertTrue(self.relay.delegation_allowed)

    async def test_voice_superseding_play_does_not_claim_start(self):
        await self.connect()
        async def voice_wins(raw):
            wire = json.loads(raw)
            self.turn += 1
            await self.message({"type": "stt", "session_id": "s", "turn_id": self.turn, "source": "audio", "text": "先别讲"})
            await self.message({"type": "tts", "session_id": "s", "turn_id": self.turn, "state": "start"})
        self.relay.send_upstream = voice_wins
        result = await self.control.execute("superseded", "story.play", {})
        self.assertEqual(result["payload"]["status"], "unknown")
        self.assertFalse(result["payload"]["evidence"]["cloud_tts_started"])

    async def test_native_invoke_retains_original_id(self):
        results = []
        class Base:
            def __init__(self):
                self._invokes = asyncio.Semaphore(1)
            async def send(self, value):
                results.append(value)
        session = build_playback_session(Base, self.control)()
        await session._invoke({"id": "native-42", "command": "story.stop", "params": {}})
        self.assertEqual(results[0]["id"], "native-42")
        self.assertEqual(results[0]["payload"]["request_id"], "native-42")

    async def test_short_speech_uses_direct_welcome_tts_and_does_not_overwrite_story(self):
        async def device_connects():
            while "start" not in self.wakes:
                await asyncio.sleep(.01)
            await self.connect()
            hello = json.loads(self.relay.client_message(json.dumps({"type": "hello", "session_config": {"mcp_tools": []}})))
            self.assertEqual(hello["session_config"]["welcome_message"], "你好，我是小微。")
            await self.message({"type": "tts", "session_id": "s", "state": "start"})
        connected = asyncio.create_task(device_connects())
        result = await self.control.execute("greet", "speaker.say", {"text": "你好，我是小微。"})
        await connected
        self.assertTrue(result["ok"])
        self.assertEqual(self.wakes, ["status", "start"])
        self.assertEqual(self.stories.read()["title"], "测试故事")
        self.assertEqual(self.cloud_inputs, [])
        record = self.control.journal.get("xiaowei-playback", "greet")
        self.assertNotIn("你好", json.dumps(record, ensure_ascii=False))

    async def test_notification_refuses_active_story_without_losing_context(self):
        await self.connect()
        self.relay.loaded_story = self.stories.read()
        result = await self.control.execute("busy-notice", "speaker.say", {"text": "任务完成"})
        self.assertFalse(result["ok"])
        self.assertEqual(result["error"], "active_conversation_requires_explicit_interrupt")
        self.assertTrue(result["payload"]["evidence"]["not_dispatched"])
        self.assertEqual(self.wakes, ["status"])
        self.assertIsNotNone(self.relay.loaded_story)
        self.assertEqual(self.cloud_inputs, [])

    async def test_explicit_interruption_is_validated_before_device_effects(self):
        for value in (1, "true", None):
            result = await self.control.execute("bad-interrupt", "speaker.say", {"text": "你好", "interrupt": value})
            self.assertFalse(result["ok"])
        self.assertEqual(self.wakes, [])

    async def test_explicit_notification_can_replace_active_conversation_once(self):
        await self.connect()
        async def new_connection():
            while "stop" not in self.wakes:
                await asyncio.sleep(.001)
            self.control.detach(self.relay)
            await self.relay.close()
            self.relay = RelaySession(self.manager, "box", story_store=self.stories, playback=self.control)
            self.relay.send_upstream = self.cloud
            while "start" not in self.wakes:
                await asyncio.sleep(.001)
            await self.connect()
            await self.message({"type": "tts", "session_id": "s", "state": "start"})
        connection = asyncio.create_task(new_connection())
        result = await self.control.execute("interrupt-notice", "speaker.say", {"text": "你好", "interrupt": True})
        await connection
        self.assertTrue(result["ok"])
        self.assertTrue(result["payload"]["evidence"]["prior_conversation_ended"])
        self.assertEqual(self.wakes, ["status", "stop", "start"])
        await self.control.execute("interrupt-notice", "speaker.say", {"text": "你好", "interrupt": True})
        self.assertEqual(self.wakes, ["status", "stop", "start"])

    async def test_short_speech_rejects_urls_long_text_and_arbitrary_parameters(self):
        for args in [{"text": "https://example.com/audio.mp3"}, {"text": "a" * 81}, {"text": "你好", "command": "reboot"}]:
            self.assertFalse((await self.control.execute("bad-speech", "speaker.say", args))["ok"])
        self.assertEqual(self.wakes, [])

    def test_manifest_matches_playback_runtime(self):
        manifest = json.loads((Path(__file__).resolve().parents[1] / "config/xiaowei-source.manifest.json").read_text())
        for name, spec in command_specs().items():
            command = next(c for c in manifest["commands"] if c["name"] == name)
            self.assertEqual(command["parameters"]["properties"], spec["required"] | spec["optional"])


class WakeupTests(unittest.TestCase):
    def test_identity_mismatch_never_starts_device(self):
        from unittest.mock import patch
        class WrongShell:
            def __init__(self, *args): pass
            def __enter__(self): return self
            def __exit__(self, *args): pass
            def chip_id(self): return "a" * 16
            def _command(self, *args): raise AssertionError("No command allowed")
        with tempfile.TemporaryDirectory() as d:
            adb = Path(d) / "adb"
            adb.write_text("")
            adb.chmod(0o700)
            wake = USBWakeup({"wakeup": "usb_adb", "adb_path": str(adb), "usb_serial": "f17c0a1a5628d2ad"}, "f17c0a1a5628d2ad", shell_class=WrongShell)
            with patch.object(wake.usb, "_selector", return_value=["-s", "f17c0a1a5628d2ad"]):
                with self.assertRaisesRegex(ValueError, "identity_mismatch"):
                    wake.run("start")


if __name__ == "__main__":
    unittest.main()

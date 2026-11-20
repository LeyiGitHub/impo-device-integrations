"""Synthetic Gateway/Impo fixtures; no account, HTTP socket or real device."""
import asyncio
from copy import deepcopy
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path
from types import SimpleNamespace
import tempfile
import unittest
from unittest.mock import patch

from impo_devices.chat import SubmissionUnknown
from impo_devices.uplink import EPOCH_KEYS
from impo_devices.uplink_worker import UplinkWorker, UplinkWorkerError, canonical_key
from tests.test_uplink import SCOPE

CHAT_SCOPE = {"account_ref": "test-owner", "node_id": "test-node", "session_id": "ls26-test-voice"}


def stamp(now):
    return datetime.fromtimestamp(now, timezone.utc).isoformat().replace("+00:00", "Z")


def record():
    text = "请查询另一台已授权设备状态"
    row = {"scope": deepcopy(SCOPE), "session_id": "gateway-session", "client_turn_id": "client-turn-1",
           "run_id": "run-1", "turn_id": "turn-1", "utterance_id": "utterance-1", "revision": 1,
           "epochs": dict.fromkeys(EPOCH_KEYS, 1), "capture_fence": 4, "live_process_id": "process-1",
           "owner": "impo", "proof": "impo_owner-012345678901234567890123456789", "text": text,
           "text_sha256": hashlib.sha256(text.encode()).hexdigest(), "accepted_at": stamp(1000),
           "deadline_at": stamp(1120), "state": "accepted"}
    row["key"] = canonical_key(SCOPE, row["session_id"], row["client_turn_id"])
    return row


class Provider:
    scope = SCOPE
    timeout = .1

    def __init__(self):
        self.record = record()
        self.calls = []
        self.reply_mode = "ok"
        self.authorize_mode = "ok"
        self.cancel_mode = "ok"

    def _http(self, method, suffix, deadline, body=None):
        self.calls.append((method, suffix, deepcopy(body)))
        if suffix == "/uplink/events":
            return {"events": [deepcopy(self.record)] if self.record["state"] == "accepted" else []}
        expected = "/uplink/turns/" + self.record["key"]
        if suffix == expected:
            return deepcopy(self.record)
        if suffix == expected + "/authorize":
            if self.authorize_mode == "error":
                raise OSError("synthetic unavailable")
            value = {"authorized": True, "key": self.record["key"], "proof": self.record["proof"],
                     "epochs": deepcopy(self.record["epochs"]), "capture_fence": self.record["capture_fence"]}
            if self.authorize_mode == "wrong_fence":
                value["capture_fence"] += 1
            if self.authorize_mode == "bool_epoch":
                value["epochs"]["audio_epoch"] = True
            return value
        if suffix == expected + "/reply":
            if self.reply_mode == "unknown_unapplied":
                raise OSError("synthetic missing response")
            self.record["reply"] = deepcopy(body["reply"])
            self.record["state"] = "reply_ready"
            if self.reply_mode == "unknown_applied":
                raise OSError("synthetic missing response after commit")
            return deepcopy(self.record)
        if suffix == expected + "/cancel":
            if self.cancel_mode == "unknown_unapplied":
                raise OSError("synthetic cancellation timeout")
            self.record["state"] = "cancelled"
            self.record["reason"] = body["reason"]
            if self.cancel_mode == "unknown_applied":
                raise OSError("synthetic cancellation response lost")
            return {"record": deepcopy(self.record), "remote_cancel_confirmed": False}
        raise AssertionError("Unexpected fake route")


class WorkerTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        self.provider = Provider()
        self.now = 1000
        self.impo_calls = []
        self.reply_text = "已查询设备状态。"
        self.submit_unknown = False
        self.worker = self.open()
        self.addAsyncCleanup(self.cleanup)

    async def cleanup(self):
        await self.worker.close()

    def open(self):
        session = SimpleNamespace(_device=SimpleNamespace(node_id="test-node"), registered_at=1)
        worker = UplinkWorker(session=session, provider=self.provider, directory=self.directory,
                              chat_scope=CHAT_SCOPE, clock=lambda: self.now, poll_interval=.05)
        async def submit(request_id, text, **kwargs):
            worker.reducer.begin(request_id)
            self.impo_calls.append((request_id, text))
            if self.submit_unknown:
                worker.reducer.close(request_id, reason="timed_out")
                raise SubmissionUnknown("synthetic submission timeout")
            worker.reducer.accept_ack(request_id, {"message_id": "impo-parent-1"})
            if self.reply_text is not None:
                worker.reducer.feed_event({"type": "event", "event": "message.assistant",
                    "payload": {"message_id": "impo-reply-1", "reply_to_message_id": "impo-parent-1",
                                "text": self.reply_text}}, **CHAT_SCOPE)
            return {"status": "accepted", "request_id": request_id}
        worker.channel.submit_unobserved = submit
        return worker

    async def restart(self):
        await self.worker.close()
        self.worker = self.open()

    def posts(self, endpoint):
        return [call for call in self.provider.calls if call[0] == "POST" and call[1].endswith(endpoint)]

    async def test_exact_once_roundtrip_and_private_journal_has_no_transcript(self):
        await self.worker.step()
        self.assertEqual(len(self.impo_calls), 1)
        self.assertEqual(self.impo_calls[0][1], self.provider.record["text"])
        self.assertEqual(len(self.posts("/reply")), 1)
        self.assertEqual(self.provider.record["reply"]["text"], self.reply_text)
        row = self.worker.state["turns"][self.provider.record["key"]]
        self.assertEqual(row["local_state"], "replied")
        self.assertFalse(self.worker.last_status["device_effect_confirmed"])
        self.assertEqual(row["trace"]["impo_submit_outcome"], "accepted")
        self.assertEqual(row["trace"]["handoff_outcome"], "accepted")
        for field in ("received_at", "impo_submit_started_at", "impo_submit_finished_at", "reply_seen_at",
                      "handoff_started_at", "handoff_finished_at", "handoff_confirmed_at", "local_terminal_at"):
            self.assertTrue(row["trace"][field].endswith("Z"))
        self.assertNotIn("handoff_readback_at", row["trace"])  # a POST response is not independent readback
        self.assertGreaterEqual(row["trace"]["impo_submit_elapsed_ms"], 0)
        self.assertGreaterEqual(row["trace"]["handoff_elapsed_ms"], 0)
        self.assertEqual(self.worker.reducer.pending_deliveries(), [])
        await self.worker.step()
        await self.restart()
        await self.worker.step()
        self.assertEqual(len(self.impo_calls), 1)
        self.assertEqual(len(self.posts("/reply")), 1)
        raw = json.loads((self.directory / "uplink-worker-v1.json").read_text())
        self.assertNotIn("text", raw["turns"][self.provider.record["key"]]["immutable"])
        self.assertNotIn("text", raw["turns"][self.provider.record["key"]]["reply"])
        self.assertEqual((self.directory / "uplink-worker-v1.json").stat().st_mode & 0o777, 0o600)

    async def test_unknown_applied_post_recovers_with_get_only_after_restart(self):
        self.provider.reply_mode = "unknown_applied"
        await self.worker.step()
        self.assertEqual(self.worker.last_status["state"], "reply_unknown")
        pending = self.worker.reducer.pending_deliveries()
        self.assertEqual(pending[0]["delivery_state"], "intent")
        await self.restart()
        before = len(self.provider.calls)
        await self.worker.step()
        self.assertEqual([c[0] for c in self.provider.calls[before:]], ["GET"])
        self.assertEqual(len(self.posts("/reply")), 1)
        self.assertEqual(len(self.impo_calls), 1)
        self.assertEqual(self.worker.last_status["state"], "replied")
        row = self.worker.state["turns"][self.provider.record["key"]]
        self.assertIn("handoff_readback_at", row["trace"])

    async def test_unknown_unapplied_post_never_retries_even_when_get_has_no_reply(self):
        self.provider.reply_mode = "unknown_unapplied"
        await self.worker.step()
        await self.restart()
        for _ in range(3):
            await self.worker.step()
        self.assertEqual(len(self.posts("/reply")), 1)
        self.assertEqual(len(self.impo_calls), 1)
        self.now = 1121
        before = len(self.provider.calls)
        await self.worker.step()
        self.assertEqual(len(self.provider.calls), before)  # expiry is local even offline
        self.assertEqual(self.worker.last_status["state"], "cancelled")
        self.assertEqual(self.worker.reducer.pending_deliveries(), [])

    async def test_unknown_impo_submit_is_not_retried(self):
        self.submit_unknown = True
        await self.worker.step()
        await self.restart()
        await self.worker.step()
        self.assertEqual(len(self.impo_calls), 1)
        self.assertEqual(self.posts("/reply"), [])
        self.assertEqual(self.worker.state["turns"][self.provider.record["key"]]["trace"]["impo_submit_outcome"], "unknown")

    async def test_crash_after_reply_ack_before_worker_finish_recovers_without_post(self):
        with patch.object(self.worker, "_finish", side_effect=RuntimeError("synthetic crash window")):
            with self.assertRaises(RuntimeError):
                await self.worker.step()
        self.assertEqual(self.worker.reducer.delivery_record("impo-reply-1")["delivery_state"], "acknowledged")
        await self.restart()
        before = len(self.provider.calls)
        await self.worker.step()
        self.assertEqual([c[0] for c in self.provider.calls[before:]], ["GET"])
        self.assertEqual(self.worker.last_status["state"], "replied")
        self.assertEqual(len(self.posts("/reply")), 1)

    async def test_crash_after_boundary_terminal_before_worker_terminal_recovers(self):
        self.provider.reply_mode = "unknown_unapplied"
        await self.worker.step()
        row = self.worker.state["turns"][self.provider.record["key"]]
        self.worker.boundary.cancel(row["request_id"])
        await self.restart()
        await self.worker.step()
        self.assertEqual(self.worker.state["turns"][self.provider.record["key"]]["local_state"], "cancelled")
        self.assertEqual(self.worker.reducer.pending_deliveries(), [])
        self.assertEqual(len(self.posts("/reply")), 1)

    async def test_gateway_cancellation_fences_pending_reply(self):
        self.reply_text = None
        await self.worker.step()
        self.worker.reducer.feed_event({"type": "event", "event": "message.assistant",
            "payload": {"message_id": "later", "reply_to_message_id": "impo-parent-1", "text": "不要播放"}}, **CHAT_SCOPE)
        self.provider.record["state"] = "cancelled"
        await self.worker.step()
        self.assertEqual(self.posts("/reply"), [])
        self.assertEqual(self.worker.reducer.pending_deliveries(), [])
        self.assertEqual(self.worker.reducer.status, "cancelled")

    async def test_scope_epoch_key_body_or_reply_changes_fail_closed(self):
        self.reply_text = None
        await self.worker.step()
        original = deepcopy(self.provider.record)
        for change in (
                lambda r: r["scope"].update(device_id="another"),
                lambda r: r["epochs"].update(audio_epoch=2),
                lambda r: r.update(proof="changed-proof-012345678901234567890123456789"),
                lambda r: r.update(key="wrong-key"),
                lambda r: r.update(text="changed body")):
            self.provider.record = deepcopy(original)
            change(self.provider.record)
            with self.assertRaises((UplinkWorkerError, ValueError)):
                await self.worker.step()
        self.provider.record = original
        self.assertEqual(len(self.impo_calls), 1)
        self.assertEqual(self.posts("/reply"), [])

    async def test_authorization_requires_exact_current_fence_and_integer_epochs(self):
        self.provider.authorize_mode = "bool_epoch"
        await self.worker.step()
        self.assertEqual(self.impo_calls, [])
        self.assertEqual(self.worker.last_status["state"], "rejected")
        await self.worker.step()
        self.assertEqual(len(self.posts("/authorize")), 1)
        self.assertEqual(len(self.posts("/cancel")), 1)
        self.assertEqual(self.provider.record["state"], "cancelled")

    async def test_oversize_reply_rejected_without_truncation_or_post(self):
        self.reply_text = "字" * 81
        await self.worker.step()
        self.assertEqual(self.posts("/reply"), [])
        self.assertEqual(self.worker.last_status["state"], "rejected")
        self.assertEqual(self.worker.reducer.pending_deliveries(), [])
        self.assertEqual(self.provider.record["state"], "cancelled")
        self.assertEqual(self.posts("/cancel")[0][2]["reason"], "adapter_rejected")

    async def test_unknown_cancel_after_commit_recovers_get_without_duplicate_post(self):
        self.reply_text = "字" * 81
        self.provider.cancel_mode = "unknown_applied"
        await self.worker.step()
        row = self.worker.state["turns"][self.provider.record["key"]]
        self.assertEqual(row["cancel_feedback"]["state"], "unknown")
        await self.restart()
        before = len(self.provider.calls)
        await self.worker.step()
        self.assertEqual([c[0] for c in self.provider.calls[before:]], ["GET"])
        self.assertEqual(len(self.posts("/cancel")), 1)
        self.assertEqual(self.worker.state["turns"][self.provider.record["key"]]["cancel_feedback"]["state"], "confirmed")

    async def test_unknown_unapplied_cancel_gets_then_retries_only_exact_cancel(self):
        self.reply_text = "字" * 81
        self.provider.cancel_mode = "unknown_unapplied"
        await self.worker.step()
        first_body = self.posts("/cancel")[0][2]
        await self.restart()
        self.provider.cancel_mode = "ok"
        before = len(self.provider.calls)
        await self.worker.step()
        self.assertEqual([c[0] for c in self.provider.calls[before:]], ["GET", "POST"])
        self.assertEqual(self.posts("/cancel")[1][2], first_body)
        self.assertEqual(self.posts("/reply"), [])
        self.assertEqual(len(self.impo_calls), 1)
        self.assertEqual(self.provider.record["state"], "cancelled")

    async def test_reply_readback_conflict_does_not_ack_or_repost(self):
        self.provider.reply_mode = "unknown_applied"
        await self.worker.step()
        self.provider.record["reply"]["message_id"] = "other-message"
        with self.assertRaisesRegex(UplinkWorkerError, "readback_conflict"):
            await self.worker.step()
        self.assertEqual(self.worker.reducer.pending_deliveries()[0]["delivery_state"], "intent")
        self.assertEqual(len(self.posts("/reply")), 1)

    async def test_worker_save_failure_prevents_submit_and_requires_reopen(self):
        with patch("impo_devices.uplink_worker.save_private", side_effect=OSError("synthetic disk error")):
            with self.assertRaisesRegex(UplinkWorkerError, "persistence"):
                await self.worker.step()
        self.assertEqual(self.impo_calls, [])
        self.assertEqual(self.posts("/authorize"), [])
        with self.assertRaisesRegex(UplinkWorkerError, "reopen"):
            await self.worker.step()

    async def test_stop_run_preserves_unknown_and_closes_only_worker_channel(self):
        self.provider.reply_mode = "unknown_unapplied"
        entered = asyncio.Event()
        async def start(**kwargs):
            entered.set()
        self.worker.channel.start = start
        stop = asyncio.Event()
        task = asyncio.create_task(self.worker.run(stop))
        await entered.wait()
        for _ in range(100):
            if self.worker.last_status["state"] == "reply_unknown":
                break
            await asyncio.sleep(.001)
        self.assertEqual(self.worker.last_status["state"], "reply_unknown")
        stop.set()
        await asyncio.wait_for(task, 1)
        self.assertTrue(self.worker.closed)
        self.worker = self.open()
        self.assertEqual(self.worker.reducer.pending_deliveries()[0]["delivery_state"], "intent")
        await self.worker.step()
        self.assertEqual(len(self.posts("/reply")), 1)

    async def test_preset_stop_makes_no_gateway_request_or_chat_subscription(self):
        async def unexpected_start(**kwargs):
            self.fail("stopped worker must not subscribe")
        self.worker.channel.start = unexpected_start
        stop = asyncio.Event()
        stop.set()
        await self.worker.run(stop)
        self.assertEqual(self.provider.calls, [])
        self.assertTrue(self.worker.closed)

    async def test_close_channel_failure_still_releases_boundary_lock(self):
        async def fail_close(**kwargs):
            raise RuntimeError("synthetic close failure")
        self.worker.channel.close = fail_close
        with self.assertRaises(RuntimeError):
            await self.worker.close()
        self.assertTrue(self.worker.closed)
        self.worker = self.open()  # original boundary lock must be released


from tests import test_chat as chat_fixture


class WorkerNoiseTests(unittest.IsolatedAsyncioTestCase):
    asyncSetUp = chat_fixture.ChatTests.asyncSetUp
    asyncTearDown = chat_fixture.ChatTests.asyncTearDown
    start = chat_fixture.ChatTests.start
    ack = chat_fixture.ChatTests.ack
    event = chat_fixture.ChatTests.event
    bytes = chat_fixture.ChatTests.bytes

    async def test_same_registered_noise_session_submits_and_hands_reply_to_gateway(self):
        provider = Provider()
        worker = UplinkWorker(session=self.session, provider=provider, directory=self.directory.name,
                              chat_scope=self.reducer.scope, clock=lambda: 1000)
        self.channel, self.reducer = worker.channel, worker.reducer
        try:
            await self.start()
            step = asyncio.create_task(worker.step())
            frame = await self.vm.next_frame()
            self.assertEqual(frame.value.path, "/chat/stream")
            self.assertEqual(json.loads(frame.value.body)["message"], provider.record["text"])
            await self.ack(frame.stream_id, parent="impo-parent-1")
            await step
            await self.event(chat_fixture.reply(message_id="impo-reply-1", parent="impo-parent-1", text="设备状态已查询。"))
            await self.channel.next_reply(timeout=1)
            await worker.step()
            self.assertEqual(worker.last_status["state"], "replied")
            self.assertEqual(provider.record["reply"]["message_id"], "impo-reply-1")
            self.assertEqual(len([c for c in provider.calls if c[0] == "POST" and c[1].endswith("/reply")]), 1)
        finally:
            await worker.close()


if __name__ == "__main__":
    unittest.main()

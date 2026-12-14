"""Durable handoff fault tests, including local Noise VM; no real devices."""
import asyncio
from copy import deepcopy
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from impo_devices.chat import ChatChannel, ChatError
from impo_devices.durable_turns import DELIVERY_CONTRACT, DurableTurnReducer
from impo_devices.turns import TurnError, TurnReducer
from tests.test_turns import SCOPE, event


class DurableTurnTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.path = Path(temporary.name) / "new-durable-turns.json"
        self.reducer = self.open()
        self.reducer.begin("request-1")

    def open(self, **options):
        return DurableTurnReducer(**SCOPE, state_path=self.path,
                                  delivery_contract=DELIVERY_CONTRACT, **options)

    def accept(self):
        return self.reducer.accept_ack("request-1", {"message_id": "user-1"})

    def feed(self, **kwargs):
        return self.reducer.feed_event(event(**kwargs), **SCOPE)

    def ready(self):
        self.accept()
        self.feed(text="私有回复正文")
        return self.reducer.peek_reply()

    def test_correlation_outbox_atomic_and_duplicate_replay_after_restart(self):
        self.feed(text="私有回复正文")  # final precedes ACK
        self.assertIsNone(self.reducer.peek_reply())
        self.reducer = self.open()  # provisional final survives independently
        self.accept()
        saved = json.loads(self.path.read_text())
        self.assertEqual(set(saved["emitted"]), set(saved["outbox"]))
        self.reducer = self.open()
        first = self.reducer.peek_reply()
        self.assertEqual(first["text"], "私有回复正文")
        self.assertEqual(self.feed(), [])
        self.assertEqual(self.reducer.peek_reply(), first)
        first["text"] = "caller mutation"
        self.assertEqual(self.reducer.peek_reply()["text"], "私有回复正文")

    def test_intent_is_once_only_and_restart_is_query_only(self):
        row = self.ready()
        intent = self.reducer.prepare_delivery(row["message_id"])
        self.assertTrue(intent["dispatch_allowed"])
        self.assertIsNone(self.reducer.peek_reply())
        self.reducer = self.open()
        query = self.reducer.prepare_delivery(row["message_id"])
        self.assertFalse(query["dispatch_allowed"])
        self.assertEqual(query["delivery_id"], intent["delivery_id"])
        self.assertEqual(query["delivery_state"], "intent")
        receipt = self.reducer.ack_delivery(row["message_id"], query["delivery_id"])
        self.assertNotIn("text", receipt)
        self.assertEqual(receipt["delivery_state"], "acknowledged")
        self.assertNotIn("私有回复正文", self.path.read_text())
        self.assertNotIn("\\u79c1\\u6709", self.path.read_text())
        self.reducer = self.open()
        self.assertFalse(self.reducer.prepare_delivery(row["message_id"])["dispatch_allowed"])
        self.assertEqual(self.feed(), [])
        self.assertEqual(self.reducer.ack_delivery(row["message_id"], query["delivery_id"]), receipt)

    def test_ack_requires_original_intent_and_exact_delivery_id(self):
        row = self.ready()
        with self.assertRaises(TurnError):
            self.reducer.ack_delivery(row["message_id"], row["delivery_id"])
        self.reducer.prepare_delivery(row["message_id"])
        with self.assertRaises(TurnError):
            self.reducer.ack_delivery(row["message_id"], "wrong-delivery")
        self.assertFalse(self.reducer.prepare_delivery(row["message_id"])["dispatch_allowed"])

    def test_cancel_clears_pending_ready_intent_and_preserves_dedup(self):
        row = self.ready()
        self.reducer.prepare_delivery(row["message_id"])
        self.feed(message="second", text="second body")
        self.reducer.cancel("request-1")
        state = json.loads(self.path.read_text())
        self.assertEqual(state["outbox"], {})
        self.assertEqual(state["pending"], {})
        self.assertEqual(len(state["emitted"]), 2)
        self.assertNotIn("text", json.dumps(state["delivery_receipts"]))
        self.reducer = self.open()
        self.assertIsNone(self.reducer.peek_reply())
        self.assertEqual(self.feed(), [])
        self.assertEqual(self.reducer.ack_delivery(row["message_id"], row["delivery_id"])["delivery_state"], "cancelled")
        self.reducer.begin("request-2")
        self.reducer.accept_ack("request-2", {"message_id": "user-2"})
        self.assertEqual(self.feed(message="late-old"), [])
        self.feed(message="new", parent="user-2")
        self.assertEqual(self.reducer.peek_reply()["request_id"], "request-2")

    def test_order_unknown_intent_blocks_next_ready_until_receipt(self):
        row = self.ready()
        self.feed(message="second")
        with self.assertRaisesRegex(TurnError, "preceding"):
            self.reducer.prepare_delivery("second")
        self.reducer.prepare_delivery(row["message_id"])
        self.assertIsNone(self.reducer.peek_reply())
        self.reducer.ack_delivery(row["message_id"], row["delivery_id"])
        self.assertEqual(self.reducer.peek_reply()["message_id"], "second")

    def test_save_failure_never_exposes_unsaved_reply_and_requires_reopen(self):
        self.accept()
        original = self.path.read_bytes()
        with patch("impo_devices.durable_turns.save_private", side_effect=OSError("synthetic failure")):
            with self.assertRaisesRegex(TurnError, "persist"):
                self.feed()
        self.assertEqual(self.path.read_bytes(), original)
        self.assertNotIn("assistant-1", self.reducer.state["emitted"])
        with self.assertRaisesRegex(TurnError, "reopen"):
            self.reducer.peek_reply()
        self.reducer = self.open()
        self.feed()
        self.assertIsNotNone(self.reducer.peek_reply())

    def test_prepare_and_ack_save_failures_preserve_unknown_on_reopen(self):
        row = self.ready()
        with patch("impo_devices.durable_turns.save_private", side_effect=OSError("synthetic failure")):
            with self.assertRaises(TurnError):
                self.reducer.prepare_delivery(row["message_id"])
        self.reducer = self.open()
        self.assertEqual(self.reducer.peek_reply()["delivery_state"], "ready")
        self.reducer.prepare_delivery(row["message_id"])
        with patch("impo_devices.durable_turns.save_private", side_effect=OSError("synthetic failure")):
            with self.assertRaises(TurnError):
                self.reducer.ack_delivery(row["message_id"], row["delivery_id"])
        self.reducer = self.open()
        self.assertFalse(self.reducer.prepare_delivery(row["message_id"])["dispatch_allowed"])

    def test_post_replace_failure_cannot_allow_second_dispatch(self):
        row = self.ready()
        from impo_devices.authorize import save_private
        def committed_then_error(path, value):
            save_private(path, value)
            raise OSError("synthetic failure after atomic replace")
        with patch("impo_devices.durable_turns.save_private", side_effect=committed_then_error):
            with self.assertRaises(TurnError):
                self.reducer.prepare_delivery(row["message_id"])
        self.reducer = self.open()
        self.assertFalse(self.reducer.prepare_delivery(row["message_id"])["dispatch_allowed"])

    def test_failed_cancel_does_not_silently_clear_or_reuse_live_instance(self):
        row = self.ready()
        with patch("impo_devices.durable_turns.save_private", side_effect=OSError("synthetic failure")):
            with self.assertRaises(TurnError):
                self.reducer.cancel("request-1")
        with self.assertRaisesRegex(TurnError, "reopen"):
            self.reducer.prepare_delivery(row["message_id"])
        self.reducer = self.open()
        self.reducer.cancel("request-1")  # trusted owner retries cancellation before consumption
        self.assertIsNone(self.reducer.peek_reply())

    def test_old_v1_refused_without_modification_and_new_v2_refused_by_old(self):
        old = self.path.with_name("legacy-turns.json")
        legacy = TurnReducer(**SCOPE, state_path=old)
        legacy.begin("old-request")
        original = old.read_bytes()
        with self.assertRaisesRegex(TurnError, "version"):
            DurableTurnReducer(**SCOPE, state_path=old, delivery_contract=DELIVERY_CONTRACT)
        self.assertEqual(old.read_bytes(), original)
        with self.assertRaises(TurnError):
            TurnReducer(**SCOPE, state_path=self.path)

    def test_capacity_rollback_does_not_lose_new_reply_or_dedup(self):
        self.reducer = self.open(max_outbox=1)
        row = self.ready()
        with self.assertRaisesRegex(TurnError, "capacity"):
            self.feed(message="second")
        self.assertNotIn("second", self.reducer.state["emitted"])
        self.reducer.prepare_delivery(row["message_id"])
        self.reducer.ack_delivery(row["message_id"], row["delivery_id"])
        self.feed(message="second")
        self.assertEqual(self.reducer.peek_reply()["message_id"], "second")

    def test_missing_outbox_corrupt_state_scope_contract_and_private_mode_rejected(self):
        self.ready()
        original = deepcopy(self.reducer.state)
        for mutate in (
                lambda s: s["outbox"].clear(),
                lambda s: s.update(delivery_contract="unknown"),
                lambda s: s["scope"].update(node_id="wrong-node"),
                lambda s: s.update(active=None),
                lambda s: s["active"].update(request_id=[])):
            changed = deepcopy(original)
            mutate(changed)
            self.path.write_text(json.dumps(changed))
            with self.assertRaises(TurnError):
                self.open()
        self.path.write_text(json.dumps(original))
        self.path.chmod(0o644)
        with self.assertRaisesRegex(TurnError, "private"):
            self.open()


from tests import test_chat as chat_fixture


class DurableNoiseTests(unittest.IsolatedAsyncioTestCase):
    asyncSetUp = chat_fixture.ChatTests.asyncSetUp
    asyncTearDown = chat_fixture.ChatTests.asyncTearDown
    start = chat_fixture.ChatTests.start
    ack = chat_fixture.ChatTests.ack
    event = chat_fixture.ChatTests.event
    bytes = chat_fixture.ChatTests.bytes
    submit = chat_fixture.ChatTests.submit

    def use_durable(self):
        reducer = DurableTurnReducer(**self.reducer.scope,
                                     state_path=Path(self.directory.name) / "durable-v2.json",
                                     delivery_contract=DELIVERY_CONTRACT)
        self.reducer = reducer
        self.channel = ChatChannel(self.session, reducer)

    async def test_noise_queue_is_durable_and_disconnect_preserves_unacknowledged_reply(self):
        self.use_durable()
        await self.start()
        await self.submit()
        await self.event(chat_fixture.reply(text="durable reply"))
        row = await self.channel.next_reply(timeout=1)
        self.assertEqual(self.channel.replies, [])
        self.assertEqual(await self.channel.next_reply(timeout=1), row)
        await self.channel.close()  # transport-only for durable contract
        self.assertEqual(self.reducer.status, "accepted")
        with self.assertRaises(ChatError):
            await self.channel.next_reply(timeout=.02)
        restored = DurableTurnReducer(**self.reducer.scope, state_path=self.reducer.path,
                                      delivery_contract=DELIVERY_CONTRACT)
        replacement = ChatChannel(self.session, restored)
        self.assertEqual((await replacement.next_reply(timeout=1))["text"], "durable reply")
        prepared = restored.prepare_delivery(row["message_id"])
        self.assertTrue(prepared["dispatch_allowed"])
        with self.assertRaises(TimeoutError):
            await replacement.next_reply(timeout=.02)
        restored.ack_delivery(row["message_id"], prepared["delivery_id"])
        await replacement.close(cancel_active=True)
        self.assertEqual(restored.status, "cancelled")

    async def test_explicit_cancel_drops_durable_text_and_late_frames(self):
        self.use_durable()
        await self.start()
        await self.submit()
        await self.event(chat_fixture.reply())
        row = await self.channel.next_reply(timeout=1)
        self.channel.cancel("request-1")
        await self.event(chat_fixture.reply("late"))
        with self.assertRaises(TimeoutError):
            await self.channel.next_reply(timeout=.02)
        result = self.reducer.prepare_delivery(row["message_id"])
        self.assertFalse(result["dispatch_allowed"])
        self.assertNotIn("text", result)


if __name__ == "__main__":
    unittest.main()

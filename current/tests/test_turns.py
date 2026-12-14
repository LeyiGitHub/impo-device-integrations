import tempfile
from pathlib import Path
import unittest

from impo_devices.turns import TurnError, TurnReducer


SCOPE = {"account_ref": "synthetic-owner", "node_id": "independent-node", "session_id": "conversation-1"}


def event(message="assistant-1", parent="user-1", text="Hello", kind="message.assistant", **fields):
    payload = {"message_id": message, **fields}
    if parent is not None:
        payload["reply_to_message_id"] = parent
    if text is not None:
        payload["display_text"] = text
    return {"type": "event", "event": kind, "payload": payload}


class TurnReducerTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.path = Path(temporary.name) / "turns.json"
        self.reducer = TurnReducer(**SCOPE, state_path=self.path)
        self.reducer.begin("request-1")

    def feed(self, value):
        return self.reducer.feed_event(value, **SCOPE)

    def ack(self):
        return self.reducer.accept_ack("request-1", {"result": {"message_id": "user-1", "reply_to_message_id": "parent-1"}})

    def test_ack_is_not_response_and_multiple_same_text_messages_survive_by_id(self):
        self.assertEqual(self.ack(), [])
        first = self.feed(event())
        second = self.feed(event(message="assistant-2"))
        self.assertEqual([first[0]["message_id"], second[0]["message_id"]], ["assistant-1", "assistant-2"])
        self.assertEqual(first[0]["text"], second[0]["text"])
        self.assertEqual(self.reducer.status, "accepted")  # message final is not turn final

    def test_final_before_ack_is_provisional_until_exact_parent_correlates(self):
        self.assertEqual(self.feed(event()), [])
        self.assertEqual(self.feed(event(message="unrelated", parent="another-user")), [])
        ready = self.ack()
        self.assertEqual([r["message_id"] for r in ready], ["assistant-1"])

    def test_done_and_full_replay_deduplicate_by_id_across_restart(self):
        self.ack()
        self.assertEqual(len(self.feed(event(kind="delta.message_done"))), 1)
        self.assertEqual(self.feed(event()), [])
        self.reducer = TurnReducer(**SCOPE, state_path=self.path)
        self.assertEqual(self.feed(event()), [])

    def test_cancel_late_frames_and_previous_parent_do_not_enter_next_turn(self):
        self.ack()
        self.reducer.cancel("request-1")
        self.assertEqual(self.feed(event()), [])
        self.reducer.begin("request-2")
        self.reducer.accept_ack("request-2", {"message_id": "user-2"})
        self.assertEqual(self.feed(event()), [])
        self.assertEqual(self.feed(event(message="late-delta", kind="delta.message_start")), [])
        self.assertEqual(len(self.feed(event(message="assistant-2", parent="user-2"))), 1)
        self.reducer = TurnReducer(**SCOPE, state_path=self.path)
        self.assertEqual(self.feed(event(message="old-after-restart")), [])

    def test_unknown_parentless_reply_cannot_be_adopted_by_time_or_text(self):
        self.ack()
        self.assertEqual(self.feed(event(parent=None)), [])
        self.assertEqual(self.feed(event(message="wrong-parent", parent="another-user")), [])

    def test_parent_can_be_inherited_from_correlated_message_start(self):
        self.ack()
        self.assertEqual(self.feed(event(kind="delta.message_start", text=None)), [])
        self.assertEqual(len(self.feed(event(parent=None))), 1)

    def test_deltas_are_never_output_and_done_without_authoritative_text_waits(self):
        self.ack()
        for _ in range(2):
            self.assertEqual(self.feed(event(kind="delta.text_append", text="partial")), [])
        self.assertEqual(self.feed(event(kind="delta.message_done", text=None)), [])
        self.assertEqual(self.feed(event(display_text_ready=False)), [])
        self.assertEqual(self.feed(event(text="authoritative final"))[0]["text"], "authoritative final")

    def test_transport_account_node_and_session_must_match_even_if_event_is_valid(self):
        self.ack()
        for field in SCOPE:
            scope = {**SCOPE, field: "wrong"}
            with self.subTest(field=field), self.assertRaises(TurnError):
                self.reducer.feed_event(event(), **scope)
        with self.assertRaises(TurnError):
            TurnReducer(**{**SCOPE, "node_id": "other-node"}, state_path=self.path)

    def test_receipts_tool_events_and_user_messages_are_never_assistant_replies(self):
        self.ack()
        for kind in ("link.result", "message.user", "tool.result", "delta.tool_start"):
            with self.subTest(kind=kind):
                self.assertEqual(self.feed(event(kind=kind)), [])

    def test_ack_conflict_and_parent_reuse_fail_closed(self):
        self.ack()
        with self.assertRaises(TurnError):
            self.reducer.accept_ack("request-1", {"message_id": "different-parent"})
        self.reducer.close("request-1", reason="timed_out")
        self.reducer.begin("request-2")
        with self.assertRaises(TurnError):
            self.reducer.accept_ack("request-2", {"message_id": "user-1"})

    def test_new_turn_requires_explicit_close_and_closed_request_cannot_restart(self):
        with self.assertRaises(TurnError):
            self.reducer.begin("request-2")
        self.reducer.cancel("request-1")
        with self.assertRaises(TurnError):
            self.reducer.begin("request-1")

    def test_reordered_final_messages_are_retained_without_sequence_watermark_loss(self):
        self.ack()
        second = event(message="assistant-2")
        second["seq"] = 22
        first = event(message="assistant-1")
        first["seq"] = 21
        self.assertEqual(len(self.feed(second)), 1)
        self.assertEqual(len(self.feed(first)), 1)


if __name__ == "__main__":
    unittest.main()

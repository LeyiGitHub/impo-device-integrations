"""Offline boundary/fault tests; no real ASR, account or physical device."""
import asyncio
from dataclasses import replace
from pathlib import Path
import tempfile
import unittest

from impo_devices.chat import SubmissionUnknown
from impo_devices.turns import TurnReducer
from impo_devices.uplink import AcceptedFinal, EPOCH_KEYS, UplinkBoundary, UplinkError

SCOPE = {"user_id": "test-owner", "tenant_id": "test-tenant", "product_id": "test-product",
         "device_id": "test-device", "robot_device_id": "test-robot", "source_node_id": "test-node"}


def final(**changes):
    value = AcceptedFinal(dict(SCOPE), "gateway-session", "turn-1", "utterance-1", 1,
                          dict.fromkeys(EPOCH_KEYS, 1), "impo", "synthetic-owner-proof",
                          1000, 1060, "请查询已授权设备状态")
    return replace(value, **changes)


class Channel:
    def __init__(self, directory):
        self.reducer = TurnReducer(account_ref="test-owner", node_id="test-node",
                                   session_id="test-chat", state_path=directory / "chat.json")
        self.calls = []
        self.failure = False
        self.entered = asyncio.Event()
        self.release = None

    async def submit(self, request_id, text, **kwargs):
        self.reducer.begin(request_id)
        self.calls.append((request_id, text))
        self.entered.set()
        if self.release is not None:
            await self.release.wait()
        if self.failure:
            raise SubmissionUnknown("test lost ACK")
        self.reducer.accept_ack(request_id, {"message_id": f"parent-{len(self.calls)}"})
        return {"request_id": request_id, "status": "accepted"}

    def close_turn(self, request_id, *, reason):
        self.reducer.close(request_id, reason=reason)


class UplinkTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        self.channel = Channel(self.directory)
        self.now = 1000
        self.admissions = []

        async def authorize(value):
            self.admissions.append(value)
            return True

        self.authorize = authorize
        self.boundary = self.open()
        self.addCleanup(lambda: self.boundary.close())

    def open(self, **kwargs):
        return UplinkBoundary(channel=self.channel, scope=SCOPE, state_path=self.directory / "uplink.sqlite3",
                              authorize=kwargs.pop("authorize", self.authorize), clock=lambda: self.now, **kwargs)

    async def test_once_exact_text_and_body_conflict(self):
        result = await self.boundary.submit_final(final())
        self.assertEqual(result["status"], "accepted")
        self.assertFalse(result["device_effect_confirmed"])
        self.assertEqual(await self.boundary.submit_final(final()), result)
        for changed in (final(text="另一条命令"), final(revision=2), final(owner_proof="changed"),
                        final(epochs=dict.fromkeys(EPOCH_KEYS, 2))):
            with self.assertRaisesRegex(UplinkError, "body_conflict"):
                await self.boundary.submit_final(changed)
        self.assertEqual(len(self.channel.calls), 1)
        self.assertEqual(self.channel.calls[0][1], final().text)
        self.assertEqual(len(self.admissions), 1)

    async def test_prearrival_cancel_and_restart_never_submit(self):
        request = self.boundary.request_id(final())
        self.boundary.cancel(request)
        self.boundary.close()
        self.boundary = self.open()
        self.assertEqual((await self.boundary.submit_final(final()))["status"], "cancelled")
        self.assertEqual(self.channel.calls, [])

    async def test_unknown_survives_restart_without_authorization_or_resend(self):
        self.channel.failure = True
        first = await self.boundary.submit_final(final())
        self.assertEqual(first["status"], "unknown")
        self.boundary.close()
        self.boundary = self.open()
        self.assertEqual(await self.boundary.submit_final(final()), first)
        self.assertEqual(len(self.channel.calls), 1)

    async def test_crash_after_intent_is_unknown_even_without_send(self):
        request = self.boundary.request_id(final())
        await self.boundary.submit_final(final())
        self.boundary._set(request, "intent", "simulated_crash")
        self.boundary.close()
        self.boundary = self.open()
        self.assertEqual((await self.boundary.submit_final(final()))["status"], "unknown")
        self.assertEqual(len(self.channel.calls), 1)

    async def test_cancel_while_admission_pending_never_submits(self):
        started, release = asyncio.Event(), asyncio.Event()

        async def authorize(value):
            started.set()
            await release.wait()
            return True

        self.boundary.authorize = authorize
        pending = asyncio.create_task(self.boundary.submit_final(final()))
        await started.wait()
        self.boundary.cancel(self.boundary.request_id(final()))
        release.set()
        self.assertEqual((await pending)["status"], "cancelled")
        self.assertEqual(self.channel.calls, [])

    async def test_cancel_before_ack_cannot_be_overwritten_or_allow_new_inflight_turn(self):
        self.channel.release = asyncio.Event()
        pending = asyncio.create_task(self.boundary.submit_final(final()))
        await self.channel.entered.wait()
        request = self.boundary.request_id(final())
        self.boundary.cancel(request)
        with self.assertRaisesRegex(UplinkError, "previous_turn"):
            await self.boundary.submit_final(final(client_turn_id="turn-2"))
        self.channel.release.set()
        result = await pending
        self.assertEqual(result["status"], "cancelled")
        self.assertEqual(result["submission_state"], "unknown")
        self.assertFalse(result["remote_cancel_confirmed"])
        self.assertEqual(self.channel.reducer.status, "cancelled")
        self.assertEqual(self.channel.reducer.feed_event({"type": "event", "event": "message.assistant",
                         "payload": {"message_id": "late", "parent_message_id": "parent-1", "text": "迟到"}},
                         **self.channel.reducer.scope), [])

    async def test_task_cancel_during_ack_persists_tombstone(self):
        self.channel.release = asyncio.Event()
        pending = asyncio.create_task(self.boundary.submit_final(final()))
        await self.channel.entered.wait()
        pending.cancel()
        with self.assertRaises(asyncio.CancelledError):
            await pending
        self.assertEqual(self.boundary.status(self.boundary.request_id(final()))["status"], "cancelled")

    async def test_whole_submission_deadline_bounds_stalled_transport(self):
        self.channel.release = asyncio.Event()
        value = final(deadline_at=1000.02)
        result = await asyncio.wait_for(self.boundary.submit_final(value), .5)
        self.assertEqual(result["status"], "unknown")
        self.assertEqual((await self.boundary.submit_final(value))["status"], "unknown")
        self.assertEqual(len(self.channel.calls), 1)

    async def test_restart_reconciles_tombstone_committed_before_reducer_save(self):
        request = (await self.boundary.submit_final(final()))["request_id"]
        # Exact crash window: boundary committed; reducer still accepted.
        self.boundary._set(request, "cancelled", "local_output_only")
        self.assertEqual(self.channel.reducer.status, "accepted")
        self.boundary.close()
        self.channel = Channel(self.directory)
        self.boundary = self.open()
        self.assertEqual(self.channel.reducer.status, "cancelled")
        from tests.test_chat import reply
        self.assertEqual(self.channel.reducer.feed_event(reply(parent="parent-1"), **self.channel.reducer.scope), [])
        self.assertEqual(self.boundary.status(request)["submission_state"], "accepted")

    async def test_failed_tombstone_reconciliation_refuses_startup(self):
        request = (await self.boundary.submit_final(final()))["request_id"]
        self.boundary._set(request, "cancelled", "local_output_only")
        self.boundary.close()
        self.channel = Channel(self.directory)
        old = self.channel.close_turn
        def failed(*args, **kwargs):
            raise OSError("synthetic persistence failure")
        self.channel.close_turn = failed
        with self.assertRaises(OSError):
            self.open()
        self.channel.close_turn = old
        self.boundary = self.open()
        self.assertEqual(self.channel.reducer.status, "cancelled")

    async def test_untrusted_scope_owner_epoch_and_expiry_rejected(self):
        bad = [final(scope={**SCOPE, "device_id": "another"}), final(owner="lifelike"),
               final(epochs=dict.fromkeys(EPOCH_KEYS, 0)), final(revision=True),
               final(accepted_at=float("nan")), final(text=""), final(accepted_at=900, deadline_at=999),
               final(accepted_at=1010, deadline_at=1060), final(text="\ud800"),
               final(owner_proof="\ud800")]
        for value in bad:
            with self.assertRaises(UplinkError):
                await self.boundary.submit_final(value)
        self.assertEqual(self.channel.calls, [])
        self.assertEqual(self.admissions, [])

    async def test_live_rejection_error_and_expiry_do_not_submit(self):
        for i, mode in enumerate(("reject", "error", "expired", "truthy")):
            async def authorize(value):
                if mode == "error":
                    raise OSError("synthetic service unavailable")
                if mode == "expired":
                    self.now = 1061
                return 1 if mode == "truthy" else mode == "expired"
            self.now = 1000
            self.boundary.authorize = authorize
            result = await self.boundary.submit_final(final(client_turn_id=f"turn-{i}"))
            self.assertEqual(result["status"], "not_dispatched")
        self.assertEqual(self.channel.calls, [])

    async def test_state_failure_before_submit_and_capacity_fail_closed(self):
        self.boundary.db.execute("PRAGMA query_only=ON")
        with self.assertRaises(Exception):
            await self.boundary.submit_final(final())
        self.assertEqual(self.channel.calls, [])
        self.boundary.db.execute("PRAGMA query_only=OFF")
        self.boundary.max_turns = 1
        self.boundary.cancel(self.boundary.request_id(final()))
        with self.assertRaisesRegex(UplinkError, "history_full"):
            await self.boundary.submit_final(final(client_turn_id="turn-2"))

    async def test_explicit_local_close_required_and_persisted_state_has_no_transcript(self):
        result = await self.boundary.submit_final(final())
        with self.assertRaisesRegex(UplinkError, "previous_turn"):
            await self.boundary.submit_final(final(client_turn_id="turn-2"))
        self.boundary.close_turn(result["request_id"])
        self.assertEqual(self.boundary.status(result["request_id"])["submission_state"], "accepted")
        self.assertEqual((await self.boundary.submit_final(final(client_turn_id="turn-2")))["status"], "accepted")
        raw = (self.directory / "uplink.sqlite3").read_bytes()
        self.assertNotIn(final().text.encode(), raw)
        self.assertNotIn(final().owner_proof.encode(), raw)
        self.assertEqual((self.directory / "uplink.sqlite3").stat().st_mode & 0o777, 0o600)

    def test_second_consumer_and_scope_change_refused(self):
        with self.assertRaisesRegex(UplinkError, "already_running"):
            self.open()
        self.boundary.close()
        with self.assertRaisesRegex(UplinkError, "scope_mismatch"):
            UplinkBoundary(channel=self.channel, scope={**SCOPE, "device_id": "other"},
                           state_path=self.directory / "uplink.sqlite3", authorize=self.authorize)
        self.boundary = self.open()


# Reuse the existing actual Noise XX / HTTP-envelope fake VM, not a live account.
from tests import test_chat as chat_fixture


class UplinkNoiseTests(unittest.IsolatedAsyncioTestCase):
    asyncSetUp = chat_fixture.ChatTests.asyncSetUp
    asyncTearDown = chat_fixture.ChatTests.asyncTearDown
    start = chat_fixture.ChatTests.start
    ack = chat_fixture.ChatTests.ack
    event = chat_fixture.ChatTests.event
    bytes = chat_fixture.ChatTests.bytes

    async def test_uplink_on_registered_noise_link(self):
        async def authorize(value):
            return True
        boundary = UplinkBoundary(channel=self.channel, scope=SCOPE,
                                  state_path=Path(self.directory.name) / "uplink.sqlite3",
                                  authorize=authorize, clock=lambda: 1000)
        try:
            await self.start()
            pending = asyncio.create_task(boundary.submit_final(final()))
            frame = await self.vm.next_frame()
            import json
            self.assertEqual(frame.value.path, "/chat/stream")
            self.assertEqual(json.loads(frame.value.body)["message"], final().text)
            self.assertEqual({h.key: h.value for h in frame.value.headers}["x-request-id"], boundary.request_id(final()))
            await self.ack(frame.stream_id)
            self.assertEqual((await pending)["status"], "accepted")
            self.assertEqual((await boundary.submit_final(final()))["status"], "accepted")
            boundary.cancel(boundary.request_id(final()))
            from tests.test_chat import reply
            await self.event(reply())
            await asyncio.sleep(0)
            with self.assertRaises(TimeoutError):
                await self.channel.next_reply(timeout=.02)
        finally:
            boundary.close()


if __name__ == "__main__":
    unittest.main()

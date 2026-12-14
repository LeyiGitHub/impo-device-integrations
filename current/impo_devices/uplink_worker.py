"""Single LS26 Gateway final -> existing registered Gadget chat worker.

The enclosing runtime owns the identity process lock and original Noise link.
HTTP uses the existing grant-scoped LifeLikeNetworkProvider; no new credentials,
public routes, alternate device tools, or private state migration are created.
"""
from __future__ import annotations

import asyncio
from copy import deepcopy
from datetime import datetime, timezone
import hashlib
import json
import math
import os
from pathlib import Path
import re
import time

from .authorize import save_private
from .chat import ChatChannel, ChatError
from .durable_turns import DELIVERY_CONTRACT, DurableTurnReducer
from .lifelike_network import _timestamp
from .turns import TurnError
from .uplink import AcceptedFinal, EPOCH_KEYS, MAX_TURNS, SCOPE_KEYS, UplinkBoundary, UplinkError

PREFIX = "/uplink"
CONTRACT = "ls26-uplink-v1"
_IMMUTABLE = {"key", "scope", "session_id", "client_turn_id", "run_id", "turn_id", "utterance_id",
              "revision", "epochs", "capture_fence", "live_process_id", "owner", "proof", "text_sha256",
              "accepted_at", "deadline_at"}
_STATES = {"accepted", "reply_ready", "output_intent", "cancelled", "expired"}
_TRACE_TIMES = {"received_at", "impo_submit_started_at", "impo_submit_finished_at", "reply_seen_at",
                "handoff_started_at", "handoff_finished_at", "handoff_confirmed_at", "handoff_readback_at", "local_terminal_at"}
_TRACE_DURATIONS = {"impo_submit_elapsed_ms", "handoff_elapsed_ms"}
_TRACE_OUTCOMES = {"impo_submit_outcome": {"accepted", "unknown", "cancelled"},
                   "handoff_outcome": {"accepted", "unknown"}}


class UplinkWorkerError(ValueError):
    """Credential-free error code, without recognized or returned text."""


class _Unavailable(UplinkWorkerError):
    pass


class _ObservedChannel(ChatChannel):
    """Measure the actual submit call, after Gateway admission has returned."""

    def __init__(self, session, reducer, observe, monotonic):
        super().__init__(session, reducer)
        self.observe, self.monotonic = observe, monotonic

    async def submit_unobserved(self, request_id, text, **kwargs):
        return await super().submit(request_id, text, **kwargs)

    async def submit(self, request_id, text, **kwargs):
        started = self.monotonic()
        self.observe(request_id, {"impo_submit_started_at": None})
        outcome = "unknown"
        try:
            result = await self.submit_unobserved(request_id, text, **kwargs)
            if isinstance(result, dict) and result.get("status") == "accepted":
                outcome = "accepted"
            return result
        except asyncio.CancelledError:
            outcome = "cancelled"
            raise
        finally:
            self.observe(request_id, {"impo_submit_finished_at": None, "impo_submit_outcome": outcome,
                                      "impo_submit_elapsed_ms": (self.monotonic() - started) * 1000})


def _id(value):
    if not isinstance(value, str) or value in {".", ".."} or not re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", value):
        raise UplinkWorkerError("invalid_uplink_identifier")
    return value


def _sha(text):
    try:
        return hashlib.sha256(text.encode("utf-8")).hexdigest()
    except (AttributeError, UnicodeError):
        raise UplinkWorkerError("invalid_uplink_text") from None


def _short_reply(value):
    if (not isinstance(value, dict) or set(value) != {"parent_id", "message_id", "text", "text_sha256"} or
            not isinstance(value["text"], str) or not value["text"].strip() or
            not 1 <= len(value["text"]) <= 80 or _sha(value["text"]) != value["text_sha256"] or
            len(value["text"].encode("utf-8")) > 320):
        raise UplinkWorkerError("invalid_or_oversize_uplink_reply")
    _id(value["parent_id"])
    _id(value["message_id"])
    return value


def canonical_key(scope, session_id, client_turn_id):
    # Go struct field order is part of CanonicalKey's JSON hash; all IDs are
    # ASCII ValidID strings, so json.Marshal HTML escaping cannot differ.
    ordered_scope = {key: scope[key] for key in SCOPE_KEYS}
    raw = json.dumps([ordered_scope, session_id, client_turn_id], separators=(",", ":"), ensure_ascii=False)
    return "ls26-uplink-" + hashlib.sha256(raw.encode()).hexdigest()


def _request_id(scope, session_id, client_turn_id):
    raw = json.dumps([scope, session_id, client_turn_id], sort_keys=True, separators=(",", ":"), ensure_ascii=False)
    return "impo-uplink-" + hashlib.sha256(raw.encode()).hexdigest()


def _record(value, scope):
    if (not isinstance(value, dict) or not _IMMUTABLE | {"text", "state"} <= set(value) or
            set(value) - (_IMMUTABLE | {"text", "state", "reply", "reason"}) or
            value["scope"] != scope or value["state"] not in _STATES):
        raise UplinkWorkerError("invalid_uplink_scope_or_record")
    for key in ("key", "session_id", "client_turn_id", "run_id", "turn_id", "utterance_id", "live_process_id", "proof"):
        _id(value[key])
    if (len(value["proof"]) < 32 or value["key"] != canonical_key(scope, value["session_id"], value["client_turn_id"]) or
            _sha(value["text"]) != value["text_sha256"] or type(value["capture_fence"]) is not int or
            not 0 <= value["capture_fence"] < 2**64):
        raise UplinkWorkerError("uplink_record_conflict")
    accepted, deadline = _timestamp(value["accepted_at"]), _timestamp(value["deadline_at"])
    if accepted is None or deadline is None:
        raise UplinkWorkerError("invalid_uplink_timestamp")
    final = AcceptedFinal(scope, value["session_id"], value["client_turn_id"], value["utterance_id"],
                          value["revision"], value["epochs"], value["owner"], value["proof"],
                          accepted, deadline, value["text"]).checked(scope)
    if value.get("reply") is not None:
        _short_reply(value["reply"])
    if (value["state"] in {"reply_ready", "output_intent"} and value.get("reply") is None or
            value["state"] == "accepted" and value.get("reply") is not None):
        raise UplinkWorkerError("invalid_uplink_reply_state")
    return final


class UplinkWorker:
    """Construct only when explicitly enabled; run on the original session.

    `provider` is the existing LifeLikeNetworkProvider. `directory` must be its
    original identity's private directory. `chat_scope` is the trusted mapping
    {account_ref,node_id,session_id}; it never comes from Gateway input claims.
    A stopped worker cannot be reused: create a new instance for a new link.
    """

    def __init__(self, *, session, provider, directory, chat_scope, poll_interval=.25, clock=time.time,
                 monotonic=time.monotonic):
        if (not isinstance(chat_scope, dict) or set(chat_scope) != {"account_ref", "node_id", "session_id"} or
                not isinstance(provider.scope, dict) or set(provider.scope) != set(SCOPE_KEYS) or
                chat_scope["node_id"] != provider.scope["source_node_id"] or
                isinstance(poll_interval, bool) or not isinstance(poll_interval, (int, float)) or
                not math.isfinite(poll_interval) or not .05 <= poll_interval <= 5):
            raise UplinkWorkerError("invalid_uplink_worker_configuration")
        self.scope = {key: _id(provider.scope[key]) for key in SCOPE_KEYS}
        self.provider, self.clock, self.poll_interval = provider, clock, poll_interval
        self.monotonic = monotonic
        directory = Path(directory)
        if (not directory.is_dir() or directory.is_symlink() or directory.stat().st_mode & 0o077 or
                directory.stat().st_uid != os.getuid()):
            raise UplinkWorkerError("private_uplink_directory_required")
        self.path = directory / "uplink-worker-v1.json"
        self.state = {"version": 1, "contract": CONTRACT, "scope": self.scope,
                      "chat_scope": deepcopy(chat_scope), "turns": {}}
        self.failed, self.running, self.closed = False, False, False
        self.last_status = {"state": "initialized", "device_effect_confirmed": False}
        if self.path.exists() or self.path.is_symlink():
            if (self.path.is_symlink() or not self.path.is_file() or self.path.stat().st_mode & 0o077 or
                    self.path.stat().st_uid != os.getuid() or self.path.stat().st_size > 32 * 1024 * 1024):
                raise UplinkWorkerError("invalid_private_uplink_worker_state")
            try:
                restored = json.loads(self.path.read_text())
            except (OSError, ValueError):
                raise UplinkWorkerError("unreadable_uplink_worker_state") from None
            if (not isinstance(restored, dict) or set(restored) != set(self.state) or
                    any(restored.get(key) != self.state[key] for key in self.state if key != "turns") or
                    not isinstance(restored.get("turns"), dict) or len(restored["turns"]) > MAX_TURNS):
                raise UplinkWorkerError("uplink_worker_state_scope_mismatch")
            self.state = restored
            self._validate_saved()
        self.reducer = DurableTurnReducer(**chat_scope, state_path=directory / "uplink-chat-v2.json",
                                          delivery_contract=DELIVERY_CONTRACT)
        self.channel = _ObservedChannel(session, self.reducer, self._observe_submit, monotonic)
        self.boundary = UplinkBoundary(channel=self.channel, scope=self.scope,
                                       state_path=directory / "uplink-boundary.sqlite3",
                                       authorize=self._authorize, clock=clock)
        try:
            if not self.path.exists():
                self._save()
        except BaseException:
            self.boundary.close()
            raise

    def _validate_saved(self):
        request_ids = set()
        for key, row in self.state["turns"].items():
            if (not isinstance(row, dict) or set(row) != {"request_id", "immutable", "local_state", "reply", "trace", "cancel_feedback"} or
                    row["local_state"] not in {"active", "cancelled", "replied", "rejected"} or
                    not isinstance(row["immutable"], dict) or set(row["immutable"]) != _IMMUTABLE):
                raise UplinkWorkerError("invalid_saved_uplink_turn")
            feedback = row["cancel_feedback"]
            if feedback is not None and (
                    not isinstance(feedback, dict) or set(feedback) != {"reason", "state"} or
                    feedback["reason"] not in {"adapter_rejected", "adapter_cancelled"} or
                    feedback["state"] not in {"pending", "unknown", "confirmed", "expired_unconfirmed"} or
                    row["local_state"] not in {"cancelled", "rejected"}):
                raise UplinkWorkerError("invalid_saved_uplink_cancel_feedback")
            trace = row["trace"]
            if (not isinstance(trace, dict) or "received_at" not in trace or
                    set(trace) - (_TRACE_TIMES | _TRACE_DURATIONS | set(_TRACE_OUTCOMES))):
                raise UplinkWorkerError("invalid_saved_uplink_trace")
            for field, value in trace.items():
                if field in _TRACE_TIMES and _timestamp(value) is None:
                    raise UplinkWorkerError("invalid_saved_uplink_trace_time")
                if field in _TRACE_DURATIONS and (type(value) not in {float, int} or not math.isfinite(value) or value < 0):
                    raise UplinkWorkerError("invalid_saved_uplink_trace_duration")
                if field in _TRACE_OUTCOMES and value not in _TRACE_OUTCOMES[field]:
                    raise UplinkWorkerError("invalid_saved_uplink_trace_outcome")
            item = row["immutable"]
            if (item["scope"] != self.scope or item["key"] != key or
                    key != canonical_key(self.scope, item["session_id"], item["client_turn_id"]) or
                    row["request_id"] != _request_id(self.scope, item["session_id"], item["client_turn_id"]) or
                    row["request_id"] in request_ids):
                raise UplinkWorkerError("invalid_saved_uplink_correlation")
            request_ids.add(row["request_id"])
            # Validate private immutable metadata without storing the ASR body.
            _id(key)
            for field in ("session_id", "client_turn_id", "run_id", "turn_id", "utterance_id", "live_process_id", "proof"):
                _id(item[field])
            if (not isinstance(item["text_sha256"], str) or not re.fullmatch(r"[a-f0-9]{64}", item["text_sha256"]) or
                    _timestamp(item["deadline_at"]) is None or _timestamp(item["accepted_at"]) is None):
                raise UplinkWorkerError("invalid_saved_uplink_metadata")
            AcceptedFinal(self.scope, item["session_id"], item["client_turn_id"], item["utterance_id"],
                          item["revision"], item["epochs"], item["owner"], item["proof"],
                          _timestamp(item["accepted_at"]), _timestamp(item["deadline_at"]),
                          "metadata validation only").checked(self.scope)
            if (len(item["proof"]) < 32 or type(item["capture_fence"]) is not int or
                    not 0 <= item["capture_fence"] < 2**64):
                raise UplinkWorkerError("invalid_saved_uplink_fence")
            reply = row["reply"]
            if reply is not None:
                if not isinstance(reply, dict) or set(reply) != {"parent_id", "message_id", "text_sha256", "delivery_id"}:
                    raise UplinkWorkerError("invalid_saved_uplink_reply")
                for name in ("parent_id", "message_id", "delivery_id"):
                    _id(reply[name])
                if not isinstance(reply["text_sha256"], str) or not re.fullmatch(r"[a-f0-9]{64}", reply["text_sha256"]):
                    raise UplinkWorkerError("invalid_saved_uplink_reply_hash")

    def _live(self):
        if self.failed or self.closed:
            raise UplinkWorkerError("uplink_worker_requires_reopen")

    def _utc(self):
        return datetime.fromtimestamp(self.clock(), timezone.utc).isoformat().replace("+00:00", "Z")

    def _mark(self, row, fields):
        row["trace"].update({key: self._utc() if key in _TRACE_TIMES and value is None else value
                             for key, value in fields.items()})
        self._save()

    def _observe_submit(self, request_id, fields):
        rows = [row for row in self.state["turns"].values() if row["request_id"] == request_id]
        if len(rows) != 1:
            raise UplinkWorkerError("untracked_uplink_submit")
        self._mark(rows[0], fields)

    def _save(self):
        self._live()
        self._validate_saved()
        if len(json.dumps(self.state, indent=2).encode()) + 1 > 32 * 1024 * 1024:
            raise UplinkWorkerError("uplink_worker_state_capacity")
        try:
            save_private(self.path, self.state)
            fd = os.open(self.path.parent, os.O_RDONLY)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)
        except Exception:
            self.failed = True
            raise UplinkWorkerError("uplink_worker_persistence_failed") from None

    async def _http(self, method, suffix, *, deadline=None, body=None):
        self._live()
        deadline = deadline if deadline is not None else self.clock() + min(self.provider.timeout, 8)
        if deadline <= self.clock():
            raise _Unavailable("uplink_deadline_expired")
        try:
            return await asyncio.to_thread(self.provider._http, method, PREFIX + suffix, deadline, body)
        except Exception:
            raise _Unavailable("uplink_protected_request_unavailable") from None

    async def _authorize(self, final):
        request_id = self.boundary.request_id(final)
        matches = [row for row in self.state["turns"].values() if row["request_id"] == request_id]
        if len(matches) != 1 or matches[0]["local_state"] != "active":
            return False
        saved = matches[0]["immutable"]
        if (_sha(final.text) != saved["text_sha256"] or final.epochs != saved["epochs"] or
                final.owner_proof != saved["proof"]):
            return False
        value = await self._http("POST", "/turns/" + saved["key"] + "/authorize",
                                 deadline=final.deadline_at, body={"proof": saved["proof"]})
        return (isinstance(value, dict) and set(value) == {"authorized", "key", "proof", "epochs", "capture_fence"} and
                value["authorized"] is True and value["key"] == saved["key"] and value["proof"] == saved["proof"] and
                isinstance(value["epochs"], dict) and set(value["epochs"]) == set(EPOCH_KEYS) and
                all(type(v) is int for v in value["epochs"].values()) and
                value["epochs"] == saved["epochs"] and type(value["capture_fence"]) is int and
                value["capture_fence"] == saved["capture_fence"])

    def _remember(self, record, final):
        key = record["key"]
        immutable = {name: deepcopy(record[name]) for name in _IMMUTABLE}
        request = self.boundary.request_id(final)
        if key in self.state["turns"]:
            row = self.state["turns"][key]
            if row["immutable"] != immutable or row["request_id"] != request:
                raise UplinkWorkerError("uplink_original_context_changed")
            return row
        if len(self.state["turns"]) >= MAX_TURNS:
            raise UplinkWorkerError("uplink_worker_history_full")
        if any(row["local_state"] == "active" for row in self.state["turns"].values()):
            raise UplinkWorkerError("uplink_previous_turn_unresolved")
        if any(row["request_id"] == request for row in self.state["turns"].values()):
            raise UplinkWorkerError("uplink_turn_key_conflict")
        row = {"request_id": request, "immutable": immutable, "local_state": "active", "reply": None,
               "trace": {"received_at": self._utc()}, "cancel_feedback": None}
        self.state["turns"][key] = row
        self._save()  # link to original Gateway key is durable before any submit
        return row

    async def _finish(self, row, state, *, notify_gateway=True):
        # Boundary tombstone precedes local terminal marking. Constructor
        # reconciles any crash before its reducer save, before consumers run.
        if state == "replied":
            self.boundary.close_turn(row["request_id"])
        else:
            self.boundary.cancel(row["request_id"])
        row["local_state"] = state
        row["trace"]["local_terminal_at"] = self._utc()
        if state != "replied" and notify_gateway:
            reason = "adapter_rejected" if state == "rejected" else "adapter_cancelled"
            if row["cancel_feedback"] is None:
                row["cancel_feedback"] = {"reason": reason, "state": "pending"}
        self._save()
        self.last_status = {"state": state, "request_id": row["request_id"],
                            "remote_cancel_confirmed": False, "device_effect_confirmed": False}
        if state != "replied" and notify_gateway:
            await self._cancel_feedback(row)

    def _same_original(self, row, record):
        _record(record, self.scope)
        if {name: record[name] for name in _IMMUTABLE} != row["immutable"]:
            raise UplinkWorkerError("uplink_original_context_changed")

    async def _cancel_feedback(self, row):
        """Only original-row cancellation is replayable; never chat or reply."""
        feedback = row["cancel_feedback"]
        if feedback is None or feedback["state"] in {"confirmed", "expired_unconfirmed"}:
            return
        if _timestamp(row["immutable"]["deadline_at"]) <= self.clock():
            # Gateway Next excludes expired reservations; retain the unknown
            # cancellation evidence without blocking later accepted inputs.
            feedback["state"] = "expired_unconfirmed"
            self._save()
            return
        suffix = "/turns/" + row["immutable"]["key"]
        try:
            if feedback["state"] == "unknown":
                record = await self._http("GET", suffix)
                self._same_original(row, record)
                if record["state"] in {"cancelled", "expired"}:
                    feedback["state"] = "confirmed"
                    self._save()
                    return
                # A readback still shows an active original row. Retrying this
                # exact idempotent cancel only suppresses output; it cannot
                # resubmit input, create audio or cancel remote Impo tools.
            feedback["state"] = "unknown"
            self._save()
            result = await self._http("POST", suffix + "/cancel", body={
                "proof": row["immutable"]["proof"], "reason": feedback["reason"]})
        except _Unavailable:
            return
        if (not isinstance(result, dict) or set(result) != {"record", "remote_cancel_confirmed"} or
                result["remote_cancel_confirmed"] is not False):
            raise UplinkWorkerError("invalid_uplink_cancel_response")
        self._same_original(row, result["record"])
        if result["record"]["state"] not in {"cancelled", "expired"}:
            raise UplinkWorkerError("uplink_cancel_not_confirmed")
        feedback["state"] = "confirmed"
        self._save()

    async def _confirm_reply(self, row, record, *, observed_via_get=False):
        expected, remote = row["reply"], record.get("reply")
        if expected is None or remote is None or any(remote[k] != expected[k] for k in ("parent_id", "message_id", "text_sha256")):
            raise UplinkWorkerError("uplink_reply_readback_conflict")
        delivery = self.reducer.delivery_record(expected["message_id"])
        if (delivery is None or delivery["delivery_id"] != expected["delivery_id"] or
                delivery["request_id"] != row["request_id"] or
                delivery["parent_message_id"] != expected["parent_id"] or
                delivery["delivery_state"] not in {"intent", "acknowledged"}):
            raise UplinkWorkerError("uplink_reply_without_original_intent")
        self.reducer.ack_delivery(expected["message_id"], expected["delivery_id"])
        fields = {"handoff_confirmed_at": None, "handoff_outcome": "accepted"}
        if observed_via_get:
            fields["handoff_readback_at"] = None
        self._mark(row, fields)
        await self._finish(row, "replied")  # local one-reply policy, not remote turn-end

    async def _process(self, record):
        final = _record(record, self.scope)
        row = self._remember(record, final)
        if row["local_state"] != "active":
            return
        if record["state"] in {"cancelled", "expired"} or final.deadline_at <= self.clock():
            await self._finish(row, "cancelled", notify_gateway=False)
            return
        boundary_status = self.boundary.status(row["request_id"])
        if boundary_status and boundary_status["status"] in {"cancelled", "locally_closed"}:
            # Recover a crash after boundary close but before worker-state save.
            state = "replied" if boundary_status["status"] == "locally_closed" else "cancelled"
            await self._finish(row, state)
            return
        if record.get("reply") is not None:
            await self._confirm_reply(row, record, observed_via_get=True)
            return
        if boundary_status is None:
            boundary_status = await self.boundary.submit_final(final)
        if boundary_status["status"] == "not_dispatched":
            await self._finish(row, "rejected")
            return
        if boundary_status["status"] not in {"accepted", "unknown", "intent"}:
            return
        if row["reply"] is not None:
            candidate = self.reducer.delivery_record(row["reply"]["message_id"])
        else:
            candidate = self.reducer.peek_reply()
        if candidate is None:
            return
        if candidate["request_id"] != row["request_id"]:
            raise UplinkWorkerError("uplink_reply_turn_mismatch")
        if candidate["delivery_state"] != "ready":
            return  # unknown POST intents only get original-key GET recovery
        if "reply_seen_at" not in row["trace"]:
            self._mark(row, {"reply_seen_at": None})
        reply = {"parent_id": candidate["parent_message_id"], "message_id": candidate["message_id"],
                 "text": candidate["text"], "text_sha256": _sha(candidate["text"])}
        try:
            _short_reply(reply)
        except UplinkWorkerError:
            await self._finish(row, "rejected")
            return
        expected = {key: value for key, value in reply.items() if key != "text"}
        expected["delivery_id"] = candidate["delivery_id"]
        if row["reply"] is not None and row["reply"] != expected:
            raise UplinkWorkerError("uplink_selected_reply_changed")
        row["reply"] = expected
        self._save()
        if final.deadline_at <= self.clock():
            await self._finish(row, "cancelled", notify_gateway=False)
            return
        intent = self.reducer.prepare_delivery(candidate["message_id"])
        if not intent["dispatch_allowed"]:
            return
        self._mark(row, {"handoff_started_at": None})
        started = self.monotonic()
        try:
            result = await self._http("POST", "/turns/" + record["key"] + "/reply", deadline=final.deadline_at,
                                      body={"proof": record["proof"], "reply": reply})
        except asyncio.CancelledError:
            self._mark(row, {"handoff_finished_at": None, "handoff_outcome": "unknown",
                             "handoff_elapsed_ms": (self.monotonic() - started) * 1000})
            raise
        except _Unavailable:
            self._mark(row, {"handoff_finished_at": None, "handoff_outcome": "unknown",
                             "handoff_elapsed_ms": (self.monotonic() - started) * 1000})
            self.last_status = {"state": "reply_unknown", "request_id": row["request_id"], "device_effect_confirmed": False}
            return
        self._mark(row, {"handoff_finished_at": None, "handoff_outcome": "unknown",
                         "handoff_elapsed_ms": (self.monotonic() - started) * 1000})
        _record(result, self.scope)
        if {name: result[name] for name in _IMMUTABLE} != row["immutable"]:
            raise UplinkWorkerError("uplink_original_context_changed")
        if result["state"] in {"cancelled", "expired"}:
            await self._finish(row, "cancelled", notify_gateway=False)
        else:
            await self._confirm_reply(row, result)

    async def step(self):
        """One bounded polling pass; useful for deterministic offline tests."""
        self._live()
        if self.channel.error:
            raise ChatError("Uplink original chat link is no longer live")
        for row in self.state["turns"].values():
            feedback = row["cancel_feedback"]
            if feedback and feedback["state"] in {"pending", "unknown"}:
                await self._cancel_feedback(row)
                return
        active = [row for row in self.state["turns"].values() if row["local_state"] == "active"]
        if len(active) > 1:
            raise UplinkWorkerError("multiple_local_uplink_turns")
        if active:
            row = active[0]
            # Expired turns are cancelled even if Gateway is unreachable.
            if _timestamp(row["immutable"]["deadline_at"]) <= self.clock():
                await self._finish(row, "cancelled", notify_gateway=False)
                return
            value = await self._http("GET", "/turns/" + row["immutable"]["key"])
            if not isinstance(value, dict) or value.get("key") != row["immutable"]["key"]:
                raise UplinkWorkerError("uplink_query_key_mismatch")
            await self._process(value)
            return
        value = await self._http("GET", "/events")
        if not isinstance(value, dict) or set(value) != {"events"} or not isinstance(value["events"], list) or len(value["events"]) > 1:
            raise UplinkWorkerError("invalid_uplink_events_response")
        for record in value["events"]:
            await self._process(record)

    async def run(self, stop):
        """Subscribe once and poll until stop or original link failure."""
        self._live()
        if self.running:
            raise UplinkWorkerError("uplink_worker_already_running")
        self.running = True
        async def loop():
            await self.channel.start(timeout=min(self.provider.timeout, 10))
            while not stop.is_set():
                try:
                    await self.step()
                except _Unavailable:
                    self.last_status = {"state": "protected_read_unavailable", "device_effect_confirmed": False}
                try:
                    await asyncio.wait_for(stop.wait(), self.poll_interval)
                except TimeoutError:
                    pass
        task, stopping = None, None
        try:
            if stop.is_set():
                return
            task = asyncio.create_task(loop())
            stopping = asyncio.create_task(stop.wait())
            done, _ = await asyncio.wait({task, stopping}, return_when=asyncio.FIRST_COMPLETED)
            if task in done:
                await task
        finally:
            for pending in (task, stopping):
                if pending is not None and not pending.done():
                    pending.cancel()
            await asyncio.gather(*(p for p in (task, stopping) if p is not None), return_exceptions=True)
            self.running = False
            await self.close()

    async def close(self):
        if self.running:
            raise UplinkWorkerError("stop_uplink_worker_before_close")
        if not self.closed:
            try:
                await self.channel.close(cancel_active=False)
            finally:
                try:
                    self.boundary.close()
                finally:
                    self.closed = True

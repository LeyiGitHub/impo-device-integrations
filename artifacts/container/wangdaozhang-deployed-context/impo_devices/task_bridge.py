"""Local-only LifeLike-owned task delegation over an injected Gadget channel.

No runtime entrypoint, HTTP listener, TTS, Gateway /reply call or remote tool
result contract is supplied here. The host owns the original identity lock and
sole registered Noise session, subscribes its ChatChannel, and supplies actual
current authorization for each submission and result continuation. A structured
chat request is not itself a server-enforced target/capability restriction.
"""
from __future__ import annotations

import asyncio
from copy import deepcopy
from dataclasses import asdict, dataclass
import fcntl
import hashlib
import json
import math
import os
from pathlib import Path
import re
import sqlite3
import time

from .chat import ChatChannel
from .durable_turns import DurableTurnReducer
from .uplink import EPOCH_KEYS, MAX_TURNS, SCOPE_KEYS

CONTRACT = "lifelike-impo-task-v1"
_ACTIVE = {"reserved", "intent", "accepted", "unknown"}
_CONTEXT_IDS = ("session_id", "run_id", "turn_id", "tool_call_id", "action_id", "execution_id")
_FORBIDDEN_PARAMETERS = {"prompt", "instructions", "system", "url", "uri", "text", "message", "code", "script"}


class TaskBridgeError(ValueError):
    """Bounded error code; contains no task text, result or credential."""


def _id(value):
    if not isinstance(value, str) or value in {".", ".."} or not re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", value):
        raise TaskBridgeError("invalid_task_identifier")
    return value


def _json(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False, allow_nan=False)


def _digest(value):
    return hashlib.sha256(_json(value).encode()).hexdigest()


@dataclass(frozen=True)
class TaskSpec:
    target_ref: str
    command: str
    parameters: dict

    def checked(self):
        value = asdict(self)
        _id(value["target_ref"])
        if (not isinstance(value["command"], str) or len(value["command"]) > 80 or
                not re.fullmatch(r"[a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)+", value["command"]) or
                not isinstance(value["parameters"], dict) or len(value["parameters"]) > 16):
            raise TaskBridgeError("invalid_task_spec")
        for key, item in value["parameters"].items():
            if (not isinstance(key, str) or not re.fullmatch(r"[A-Za-z][A-Za-z0-9_]{0,31}", key) or
                    key.lower() in _FORBIDDEN_PARAMETERS):
                raise TaskBridgeError("task_parameter_not_supported")
            # First local contract deliberately accepts bounded scalars/enums,
            # not arbitrary prompts, URLs, nested payloads, scripts or speech.
            if item is None or type(item) is bool:
                continue
            if type(item) is int and -(2**53) < item < 2**53:
                continue
            if type(item) is float and math.isfinite(item) and abs(item) < 2**53:
                continue
            if isinstance(item, str) and re.fullmatch(r"[A-Za-z0-9_-]{1,64}", item):
                continue
            raise TaskBridgeError("task_parameter_not_supported")
        return TaskSpec(**value)


@dataclass(frozen=True)
class TaskContext:
    scope: dict
    owner: str
    session_id: str
    run_id: str
    turn_id: str
    tool_call_id: str
    action_id: str
    execution_id: str
    generation: int
    epochs: dict
    capture_fence: int
    deadline_at: float

    def checked(self, expected_scope):
        value = asdict(self)
        if value["scope"] != expected_scope or value["owner"] != "lifelike":
            raise TaskBridgeError("task_owner_or_scope_mismatch")
        for key in _CONTEXT_IDS:
            _id(value[key])
        if (type(value["generation"]) is not int or not 1 <= value["generation"] < 2**64 or
                not isinstance(value["epochs"], dict) or set(value["epochs"]) != set(EPOCH_KEYS) or
                any(type(v) is not int or not 1 <= v < 2**64 for v in value["epochs"].values()) or
                type(value["capture_fence"]) is not int or not 0 <= value["capture_fence"] < 2**64 or
                type(value["deadline_at"]) not in {int, float} or not math.isfinite(value["deadline_at"])):
            raise TaskBridgeError("invalid_task_continuation")
        return TaskContext(**value)


class TaskBridge:
    """One delegation and one honest evidence continuation per source user turn.

    allowed_specs is an explicit finite set of fully approved structured tasks;
    it is only a local gate. authorize(context, spec, phase) must also verify
    current source ownership/fence AND actual platform target/tool permission.
    It is mandatory for effects; absent/false/error never permits submission.
    `phase` is "submit" or "deliver". Do not implement it with prompt text or a
    constant True in production. Source LifeLike ownership never transfers.
    """

    def __init__(self, *, channel, scope, state_path, allowed_specs=(), authorize=None, clock=time.time):
        if (not isinstance(channel, ChatChannel) or not isinstance(channel.reducer, DurableTurnReducer) or
                channel.session.registered_at is None or not isinstance(scope, dict) or set(scope) != set(SCOPE_KEYS) or
                (authorize is not None and not callable(authorize))):
            raise TaskBridgeError("invalid_task_bridge_configuration")
        self.scope = {key: _id(scope[key]) for key in SCOPE_KEYS}
        if channel.reducer.scope["node_id"] != self.scope["source_node_id"]:
            raise TaskBridgeError("task_source_node_mismatch")
        self.channel, self.authorize, self.clock = channel, authorize, clock
        self.allowed = {_json(asdict(spec.checked())) for spec in allowed_specs}
        self.busy = self.failed = self.closed = False
        self._submission = None
        path = Path(state_path)
        if (path.name != "task-bridge-v1.sqlite3" or path.resolve() == channel.reducer.path.resolve() or
                not path.parent.is_dir() or path.parent.is_symlink() or path.parent.stat().st_mode & 0o077 or
                path.parent.stat().st_uid != os.getuid() or path.is_symlink()):
            raise TaskBridgeError("independent_private_task_state_required")
        lock_path = Path(str(path) + ".lock")
        if lock_path.exists() and (lock_path.is_symlink() or lock_path.stat().st_mode & 0o077 or lock_path.stat().st_uid != os.getuid()):
            raise TaskBridgeError("invalid_task_lock")
        self.lock = os.open(lock_path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        try:
            fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            os.close(self.lock)
            raise TaskBridgeError("task_bridge_already_running") from None
        self.db = None
        try:
            new = not path.exists()
            if new:
                fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_RDWR | os.O_NOFOLLOW, 0o600)
                os.close(fd)
            elif not path.is_file() or path.stat().st_mode & 0o077 or path.stat().st_uid != os.getuid():
                raise TaskBridgeError("invalid_private_task_state")
            self.db = sqlite3.connect(path)
            self.db.row_factory = sqlite3.Row
            self.db.execute("PRAGMA synchronous=FULL")
            metadata = _json({"contract": CONTRACT, "scope": self.scope, "chat_scope": channel.reducer.scope})
            if new:
                with self.db:
                    self.db.execute("CREATE TABLE metadata(value TEXT NOT NULL)")
                    self.db.execute("INSERT INTO metadata VALUES (?)", (metadata,))
                    self.db.execute("CREATE TABLE tasks(task_id TEXT PRIMARY KEY,request_id TEXT UNIQUE NOT NULL,context TEXT,spec TEXT,status TEXT NOT NULL,submission_state TEXT NOT NULL,reason TEXT NOT NULL)")
                    self.db.execute("CREATE TABLE deliveries(task_id TEXT PRIMARY KEY,message_id TEXT NOT NULL,parent_id TEXT NOT NULL,delivery_id TEXT NOT NULL,state TEXT NOT NULL)")
                fd = os.open(path.parent, os.O_RDONLY)
                try:
                    os.fsync(fd)
                finally:
                    os.close(fd)
            else:
                rows = self.db.execute("SELECT value FROM metadata").fetchall()
                if len(rows) != 1 or rows[0][0] != metadata:
                    raise TaskBridgeError("task_state_scope_mismatch")
            with self.db:
                self.db.execute("UPDATE tasks SET status='unknown',reason='restart_after_intent' WHERE status='intent'")
                self.db.execute("UPDATE tasks SET status='not_dispatched',reason='restart_before_intent' WHERE status='reserved'")
            for row in self.db.execute("SELECT * FROM tasks").fetchall():
                self._validate_row(row)
            if self.db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0] > MAX_TURNS:
                raise TaskBridgeError("task_history_full")
            for delivery in self.db.execute("SELECT * FROM deliveries").fetchall():
                if self._row(delivery["task_id"]) is None:
                    raise TaskBridgeError("orphan_task_result")
                self._validate_delivery(delivery)
            self._reconcile()
        except BaseException:
            if self.db is not None:
                self.db.close()
            os.close(self.lock)
            raise

    def _live(self):
        if self.failed or self.closed:
            raise TaskBridgeError("task_bridge_requires_reopen")

    def _write(self, action):
        self._live()
        try:
            with self.db:
                action()
        except (sqlite3.Error, OSError):
            self.failed = True
            raise TaskBridgeError("task_state_persistence_failed") from None

    def task_id(self, context):
        context = context.checked(self.scope)
        # Neither tool-call/action/run/revision nor task body creates a fresh
        # slot. Changing them for the same user turn must not execute twice.
        return "impo-task-" + _digest([self.scope, context.session_id, context.turn_id])

    @staticmethod
    def _request_id(task_id):
        if not isinstance(task_id, str) or not re.fullmatch(r"impo-task-[a-f0-9]{64}", task_id):
            raise TaskBridgeError("invalid_task_id")
        return "impo-task-request-" + task_id.removeprefix("impo-task-")

    def _row(self, task_id):
        self._live()
        self._request_id(task_id)
        row = self.db.execute("SELECT * FROM tasks WHERE task_id=?", (task_id,)).fetchone()
        if row is not None:
            self._validate_row(row)
        return row

    def _validate_row(self, row):
        try:
            if (row["request_id"] != self._request_id(row["task_id"]) or
                    row["status"] not in _ACTIVE | {"not_dispatched", "cancelled", "returned"} or
                    row["submission_state"] not in {"not_dispatched", "unknown", "accepted"}):
                raise TaskBridgeError("invalid_saved_task_state")
            if row["context"] is None or row["spec"] is None:
                if (row["context"] is not None or row["spec"] is not None or row["status"] != "cancelled" or
                        row["submission_state"] != "not_dispatched"):
                    raise TaskBridgeError("invalid_saved_task_tombstone")
            else:
                context = TaskContext(**json.loads(row["context"])).checked(self.scope)
                TaskSpec(**json.loads(row["spec"])).checked()
                if self.task_id(context) != row["task_id"]:
                    raise TaskBridgeError("saved_task_slot_mismatch")
        except (TypeError, KeyError, json.JSONDecodeError):
            raise TaskBridgeError("invalid_saved_task_state") from None

    @staticmethod
    def _validate_delivery(row):
        for key in ("message_id", "parent_id", "delivery_id"):
            _id(row[key])
        if row["state"] not in {"intent", "acknowledged"}:
            raise TaskBridgeError("invalid_saved_task_delivery")

    def _delivery(self, task_id):
        row = self.db.execute("SELECT * FROM deliveries WHERE task_id=?", (task_id,)).fetchone()
        if row is not None:
            self._validate_delivery(row)
        return row

    def _capacity(self):
        if self.db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0] >= MAX_TURNS:
            raise TaskBridgeError("task_history_full")

    def _set(self, task_id, status, reason, submission=None):
        def write():
            self.db.execute("UPDATE tasks SET status=?,reason=? WHERE task_id=?", (status, reason, task_id))
            if submission is not None:
                self.db.execute("UPDATE tasks SET submission_state=? WHERE task_id=?", (submission, task_id))
        self._write(write)

    def _reconcile(self):
        active = self.channel.reducer.state["active"]
        if not active:
            return
        row = self.db.execute("SELECT * FROM tasks WHERE request_id=?", (active["request_id"],)).fetchone()
        if row is None:
            return  # another channel user remains active; submit will refuse
        if row["status"] == "cancelled":
            self.channel.cancel(row["request_id"])
        elif row["status"] == "returned":
            delivery = self._delivery(row["task_id"])
            if delivery is None or delivery["state"] != "acknowledged":
                raise TaskBridgeError("missing_task_result_receipt")
            self.channel.reducer.ack_delivery(delivery["message_id"], delivery["delivery_id"])
            self.channel.close_turn(row["request_id"])

    async def _authorized(self, context, spec, phase):
        if self.authorize is None or _json(asdict(spec)) not in self.allowed:
            return False
        remaining = context.deadline_at - self.clock()
        if remaining <= 0:
            return False
        try:
            result = await asyncio.wait_for(self.authorize(deepcopy(context), deepcopy(spec), phase), min(10, remaining))
            return result is True and context.deadline_at > self.clock()
        except asyncio.CancelledError:
            raise
        except Exception:
            return False

    async def submit(self, context, spec):
        self._live()
        context, spec = context.checked(self.scope), spec.checked()
        task_id = self.task_id(context)
        context_json, spec_json = _json(asdict(context)), _json(asdict(spec))
        row = self._row(task_id)
        if row is not None:
            if row["spec"] is not None and row["spec"] != spec_json:
                raise TaskBridgeError("task_spec_conflict")
            if row["context"] is not None and row["context"] != context_json:
                raise TaskBridgeError("task_continuation_conflict")
            return self.evidence(task_id)
        if (self.busy or self.channel.reducer.status in {"awaiting_ack", "accepted"} or
                self.db.execute("SELECT 1 FROM tasks WHERE status IN ('reserved','intent','accepted','unknown') LIMIT 1").fetchone()):
            raise TaskBridgeError("explicitly_close_previous_task")
        if not 0 < context.deadline_at - self.clock() <= 120:
            raise TaskBridgeError("invalid_task_deadline")
        self._capacity()
        request_id = self._request_id(task_id)
        self._write(lambda: self.db.execute("INSERT INTO tasks VALUES (?,?,?,?,?,?,?)",
                    (task_id, request_id, context_json, spec_json, "reserved", "not_dispatched", "awaiting_authorization")))
        self.busy = True
        try:
            allowed = await self._authorized(context, spec, "submit")
            if self._row(task_id)["status"] == "cancelled":
                return self.evidence(task_id)
            if not allowed:
                self._set(task_id, "not_dispatched", "authorization_not_verified")
                return self.evidence(task_id)
            self._set(task_id, "intent", "submission_may_have_reached_impo", "unknown")
            # Structured chat data, not a newly claimed remote command API.
            message = _json({"contract": CONTRACT, "task": asdict(spec)})
            try:
                remaining = min(30, context.deadline_at - self.clock())
                async with asyncio.timeout(remaining):
                    # Track the actual coroutine, including time waiting for
                    # ChatChannel's lock before reducer.begin. A tombstone
                    # alone cannot fence that not-yet-active submission.
                    self._submission = (task_id, asyncio.create_task(
                        self.channel.submit(request_id, message, timeout=remaining)))
                    ack = await self._submission[1]
            except asyncio.CancelledError:
                self.cancel(task_id)
                if asyncio.current_task().cancelling():
                    raise
                return self.evidence(task_id)  # explicit local task cancellation
            except Exception:
                if self._row(task_id)["status"] != "cancelled":
                    self._set(task_id, "unknown", "submission_outcome_unknown", "unknown")
            else:
                accepted = isinstance(ack, dict) and ack.get("status") == "accepted" and ack.get("request_id") == request_id
                if self._row(task_id)["status"] == "cancelled":
                    if accepted:
                        self._set(task_id, "cancelled", "local_continuation_cancelled", "accepted")
                    self.cancel(task_id)  # a late ACK cannot leave reducer active
                else:
                    if accepted:
                        self._set(task_id, "accepted", "platform_submission_ack_only", "accepted")
                    else:
                        self._set(task_id, "unknown", "invalid_submission_ack", "unknown")
            return self.evidence(task_id)
        except asyncio.CancelledError:
            self.cancel(task_id)
            raise
        finally:
            self._submission = None
            self.busy = False

    def evidence(self, task_id):
        row = self._row(task_id)
        if row is None:
            raise TaskBridgeError("unknown_task")
        replies = []
        if row["status"] in {"accepted", "unknown", "intent"}:
            for reply in self.channel.reducer.pending_deliveries():
                if reply["request_id"] == row["request_id"]:
                    replies.append({"message_id": reply["message_id"], "parent_id": reply["parent_message_id"],
                                    "text": reply["text"], "source": "correlated_platform_text"})
        delivery = self._delivery(task_id)
        return {"task_id": task_id, "request_id": row["request_id"], "wait_state": row["status"],
                "submission_state": row["submission_state"], "reason": row["reason"],
                "continuation": json.loads(row["context"]) if row["context"] else None,
                "platform_replies": replies, "tool_result": None, "execution_state": "unknown",
                "remote_turn_state": "unknown", "physical_observation": {"state": "not_observed"},
                "remote_cancel_confirmed": False,
                "result_delivery": dict(delivery) if delivery else None}

    async def prepare_result_delivery(self, task_id, message_id, context):
        context = context.checked(self.scope)
        row = self._row(task_id)
        if row is None or row["context"] != _json(asdict(context)) or self.task_id(context) != task_id:
            raise TaskBridgeError("task_continuation_conflict")
        _id(message_id)
        if row["status"] in {"cancelled", "returned", "not_dispatched"}:
            return {"dispatch_allowed": False, "evidence": self.evidence(task_id)}
        existing = self._delivery(task_id)
        if existing is not None:
            if existing["message_id"] != message_id:
                raise TaskBridgeError("task_result_already_selected")
            return {"dispatch_allowed": False, "evidence": self.evidence(task_id)}
        spec = TaskSpec(**json.loads(row["spec"])).checked()
        if not await self._authorized(context, spec, "deliver"):
            self.cancel(task_id)
            return {"dispatch_allowed": False, "evidence": self.evidence(task_id)}
        if self._row(task_id)["status"] == "cancelled":
            return {"dispatch_allowed": False, "evidence": self.evidence(task_id)}
        existing = self._delivery(task_id)  # another awaiter may have selected it
        if existing is not None:
            if existing["message_id"] != message_id:
                raise TaskBridgeError("task_result_already_selected")
            return {"dispatch_allowed": False, "evidence": self.evidence(task_id)}
        candidate = self.channel.reducer.delivery_record(message_id)
        first = self.channel.reducer.peek_reply()
        if (candidate is None or candidate["request_id"] != row["request_id"] or
                candidate["delivery_state"] != "ready" or first is None or first["message_id"] != message_id):
            raise TaskBridgeError("task_reply_not_deliverable")
        # This independent intent deliberately makes a crash before reducer
        # prepare conservative/query-only, rather than risking a second resume.
        self._write(lambda: self.db.execute("INSERT INTO deliveries VALUES (?,?,?,?,?)",
                    (task_id, message_id, candidate["parent_message_id"], candidate["delivery_id"], "intent")))
        prepared = self.channel.reducer.prepare_delivery(message_id)
        if context.deadline_at <= self.clock():
            self.cancel(task_id)
            return {"dispatch_allowed": False, "evidence": self.evidence(task_id)}
        return {"dispatch_allowed": prepared["dispatch_allowed"], "evidence": self.evidence(task_id),
                "delivery_id": candidate["delivery_id"]}

    def ack_result_delivery(self, task_id, message_id, delivery_id, context):
        context = context.checked(self.scope)
        row, delivery = self._row(task_id), self._delivery(task_id)
        if (row is None or row["context"] != _json(asdict(context)) or delivery is None or
                delivery["message_id"] != message_id or delivery["delivery_id"] != delivery_id):
            raise TaskBridgeError("task_result_receipt_mismatch")
        if row["status"] == "cancelled":
            return self.evidence(task_id)
        if delivery["state"] == "acknowledged":
            self._reconcile()
            return self.evidence(task_id)
        candidate = self.channel.reducer.delivery_record(message_id)
        if candidate is None or candidate["delivery_state"] != "intent" or candidate["delivery_id"] != delivery_id:
            raise TaskBridgeError("task_result_receipt_without_intent")
        def commit():
            self.db.execute("UPDATE deliveries SET state='acknowledged' WHERE task_id=?", (task_id,))
            self.db.execute("UPDATE tasks SET status='returned',reason='platform_text_handed_to_lifelike' WHERE task_id=?", (task_id,))
        self._write(commit)
        self.channel.reducer.ack_delivery(message_id, delivery_id)
        # One local tool continuation has consumed the evidence. This local
        # close says nothing about remote Impo turn/tool/physical completion.
        self.channel.close_turn(row["request_id"])
        return self.evidence(task_id)

    def cancel(self, task_id):
        row = self._row(task_id)
        request_id = self._request_id(task_id)
        if row is None:
            self._capacity()
            self._write(lambda: self.db.execute("INSERT INTO tasks VALUES (?,?,NULL,NULL,?,?,?)",
                        (task_id, request_id, "cancelled", "not_dispatched", "local_continuation_cancelled")))
        elif row["status"] not in {"cancelled", "returned"}:
            self._set(task_id, "cancelled", "local_continuation_cancelled")
        if (self._submission is not None and self._submission[0] == task_id and
                not self._submission[1].done()):
            self._submission[1].cancel()
        active = self.channel.reducer.state["active"]
        if active and active["request_id"] == request_id and self._row(task_id)["status"] == "cancelled":
            self.channel.cancel(request_id)
        return self.evidence(task_id)

    def close(self):
        """Release this ledger only; the host owns the injected chat/session."""
        if self.busy:
            raise TaskBridgeError("task_submission_in_progress")
        if not self.closed:
            try:
                self.db.close()
            finally:
                os.close(self.lock)
                self.closed = True

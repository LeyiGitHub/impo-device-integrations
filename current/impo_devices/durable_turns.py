"""Opt-in durable reply handoff; no Gateway calls or playback.

Use a NEW state file under the original identity process lock. Version 1 turn
files are deliberately not migrated or overwritten. A committed delivery
intent permits one dispatch attempt; after a crash it is query-only until a
trusted consumer supplies a correlated receipt or cancels the original turn.
"""
from __future__ import annotations

from copy import deepcopy
import hashlib
import json
import os
from pathlib import Path

from .authorize import save_private
from .turns import MAX_IDS, MAX_PENDING, MAX_TEXT, TurnError, TurnReducer, _id

DELIVERY_CONTRACT = "impo-reply-outbox-v1"
MAX_OUTBOX = 64
MAX_STATE_BYTES = 16 * 1024 * 1024
_OPEN = {"awaiting_ack", "accepted"}
_CLOSED = {"closed", "cancelled", "timed_out"}
_RECORD_KEYS = {"account_ref", "node_id", "session_id", "request_id", "message_id",
                "parent_message_id", "delivery_id", "delivery_state"}


def _identifier(value):
    _id(value)
    try:
        value.encode("utf-8")
    except UnicodeError:
        raise TurnError("Invalid durable reply identifier") from None
    return value


def _text(value):
    if not isinstance(value, str) or not value:
        raise TurnError("Invalid durable reply text")
    try:
        size = len(value.encode("utf-8"))
    except UnicodeError:
        raise TurnError("Invalid durable reply text") from None
    if size > MAX_TEXT:
        raise TurnError("Durable reply exceeds text limit")


class DurableTurnReducer(TurnReducer):
    """Persist correlation and outbox in one atomically replaced state file.

    peek_reply does not consume. prepare_delivery must precede any effect and
    returns dispatch_allowed=True only on the first durable intent. Delivery
    acknowledgement means the trusted consumer accepted responsibility, not
    that a speaker was audible. A persistence failure poisons this instance;
    reopen the original file to resolve the possibly committed state.
    """

    delivery_contract = DELIVERY_CONTRACT

    def __init__(self, *, account_ref, node_id, session_id, state_path,
                 delivery_contract, max_outbox=MAX_OUTBOX):
        if (delivery_contract != DELIVERY_CONTRACT or state_path is None or
                type(max_outbox) is not int or not 1 <= max_outbox <= MAX_OUTBOX):
            raise TurnError("Explicit durable reply contract and private state are required")
        for value in (account_ref, node_id, session_id):
            _identifier(value)
        super().__init__(account_ref=account_ref, node_id=node_id, session_id=session_id)
        self.path = Path(state_path)
        if (not self.path.parent.is_dir() or self.path.parent.is_symlink() or
                self.path.parent.stat().st_mode & 0o077 or
                self.path.parent.stat().st_uid != os.getuid()):
            raise TurnError("A preexisting private durable reply directory is required")
        self.max_outbox = max_outbox
        self._failed = False
        self.state.update(version=2, delivery_contract=DELIVERY_CONTRACT,
                          outbox={}, delivery_receipts={})
        if self.path.exists() or self.path.is_symlink():
            if (self.path.is_symlink() or not self.path.is_file() or
                    self.path.stat().st_size > MAX_STATE_BYTES or
                    self.path.stat().st_mode & 0o077 or self.path.stat().st_uid != os.getuid()):
                raise TurnError("Invalid private durable reply state")
            try:
                self.state = json.loads(self.path.read_text(encoding="utf-8"))
            except (OSError, ValueError):
                raise TurnError("Cannot read durable reply state; do not reset it") from None
            try:
                self._validate()
            except TurnError:
                raise
            except (TypeError, KeyError, ValueError):
                raise TurnError("Invalid durable reply state shape") from None
        else:
            self._save()

    def _live(self):
        if self._failed:
            raise TurnError("Durable reply persistence failed; reopen original state")

    def _transaction(self, action):
        self._live()
        previous = deepcopy(self.state)
        try:
            return action()
        except BaseException:
            self.state = previous
            raise

    def _delivery_id(self, row):
        data = [DELIVERY_CONTRACT, self.scope, row["request_id"],
                row["parent_message_id"], row["message_id"]]
        encoded = json.dumps(data, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode()
        return "impo-reply-" + hashlib.sha256(encoded).hexdigest()

    def _validate_record(self, message_id, row, *, pending):
        if not isinstance(row, dict) or set(row) != _RECORD_KEYS | ({"text"} if pending else set()):
            raise TurnError("Invalid durable reply record")
        for key in _RECORD_KEYS:
            _identifier(row[key])
        if (row["message_id"] != message_id or
                any(row[key] != value for key, value in self.scope.items()) or
                self.state["emitted"].get(message_id) != row["request_id"] or
                self.state["parents"].get(row["parent_message_id"]) != row["request_id"] or
                row["delivery_id"] != self._delivery_id(row)):
            raise TurnError("Durable reply correlation mismatch")
        if pending:
            _text(row["text"])
            active = self.state["active"]
            if (row["delivery_state"] not in {"ready", "intent"} or not active or
                    active["request_id"] != row["request_id"] or active["status"] != "accepted"):
                raise TurnError("Outbox does not belong to an accepted active turn")
        elif row["delivery_state"] not in {"acknowledged", "cancelled", "closed", "timed_out"}:
            raise TurnError("Invalid durable reply receipt")

    def _validate(self):
        value = self.state
        required = {"version", "delivery_contract", "scope", "active", "requests", "parents",
                    "emitted", "pending", "outbox", "delivery_receipts"}
        if (not isinstance(value, dict) or set(value) != required or value.get("version") != 2 or
                value.get("delivery_contract") != DELIVERY_CONTRACT or value.get("scope") != self.scope):
            raise TurnError("Wrong durable reply version or scope; use a separate new state file")
        for key in ("requests", "parents", "emitted", "pending", "outbox", "delivery_receipts"):
            if not isinstance(value[key], dict):
                raise TurnError("Invalid durable reply state")
        if any(len(value[key]) > MAX_IDS for key in ("requests", "parents", "emitted", "delivery_receipts")):
            raise TurnError("Durable reply history limit reached; preserve state")
        if len(value["pending"]) > MAX_PENDING or len(value["outbox"]) > self.max_outbox:
            raise TurnError("Durable reply outbox capacity reached")
        for request, status in value["requests"].items():
            _identifier(request)
            if status not in _OPEN | _CLOSED:
                raise TurnError("Invalid durable request state")
        for key in ("parents", "emitted"):
            for identifier, request in value[key].items():
                _identifier(identifier)
                if request not in value["requests"]:
                    raise TurnError("Unknown durable request owner")
        active = value["active"]
        if active is not None:
            if (not isinstance(active, dict) or set(active) != {"request_id", "status", "ack_ids"} or
                    not isinstance(active["ack_ids"], list) or len(active["ack_ids"]) > 2 or
                    value["requests"].get(active["request_id"]) != active["status"]):
                raise TurnError("Invalid durable active turn")
            for parent in active["ack_ids"]:
                _identifier(parent)
                if value["parents"].get(parent) != active["request_id"]:
                    raise TurnError("Invalid durable parent owner")
        open_requests = {request for request, status in value["requests"].items() if status in _OPEN}
        expected_open = {active["request_id"]} if active and active["status"] in _OPEN else set()
        if open_requests != expected_open:
            raise TurnError("Unresolved durable request has no matching active turn")
        for message_id, row in value["pending"].items():
            _identifier(message_id)
            if (not isinstance(row, dict) or set(row) != {"parent", "final", "text"} or
                    type(row["final"]) is not bool or not active or active["status"] not in _OPEN):
                raise TurnError("Invalid provisional durable reply")
            if row["parent"] is not None:
                _identifier(row["parent"])
            if row["text"] is not None:
                _text(row["text"])
        if (set(value["outbox"]) & set(value["delivery_receipts"]) or
                set(value["emitted"]) != set(value["outbox"]) | set(value["delivery_receipts"])):
            raise TurnError("Durable reply handoff record is missing or duplicated")
        for message_id, row in value["outbox"].items():
            self._validate_record(message_id, row, pending=True)
        for message_id, row in value["delivery_receipts"].items():
            self._validate_record(message_id, row, pending=False)

    def _save(self):
        self._live()
        self._validate()
        # Match save_private's actual serialization, including indentation.
        if len(json.dumps(self.state, indent=2, ensure_ascii=True).encode()) + 1 > MAX_STATE_BYTES:
            raise TurnError("Durable reply state size limit reached")
        try:
            save_private(self.path, self.state)
            directory = os.open(self.path.parent, os.O_RDONLY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        except Exception:
            self._failed = True
            raise TurnError("Cannot persist durable reply state; outcome requires reopen") from None

    def begin(self, request_id):
        return self._transaction(lambda: super(DurableTurnReducer, self).begin(request_id))

    def accept_ack(self, request_id, response):
        return self._transaction(lambda: super(DurableTurnReducer, self).accept_ack(request_id, response))

    def feed_event(self, event, **scope):
        return self._transaction(lambda: super(DurableTurnReducer, self).feed_event(event, **scope))

    def _drain(self):
        rows = super()._drain()
        for row in rows:
            self.state["outbox"][row["message_id"]] = {
                **row, "delivery_id": self._delivery_id(row), "delivery_state": "ready"}
        return rows

    def close(self, request_id, *, reason="closed"):
        def change():
            if reason not in _CLOSED:
                raise TurnError("Use an explicit local close reason")
            self._active(request_id)
            for message_id, row in list(self.state["outbox"].items()):
                if row["request_id"] == request_id:
                    self.state["delivery_receipts"][message_id] = {
                        key: (reason if key == "delivery_state" else value)
                        for key, value in row.items() if key != "text"}
                    del self.state["outbox"][message_id]
            return super(DurableTurnReducer, self).close(request_id, reason=reason)
        return self._transaction(change)

    def peek_reply(self):
        """Return the oldest ready record without consuming; an intent blocks it.

        Unknown intents must be queried by their stable delivery ID before later
        replies can proceed. No automatic replay is permitted on restart.
        """
        self._live()
        row = next(iter(self.state["outbox"].values()), None)
        return deepcopy(row) if row and row["delivery_state"] == "ready" else None

    def pending_deliveries(self):
        """Read-only recovery inventory, including uncertain intent records."""
        self._live()
        return deepcopy(list(self.state["outbox"].values()))

    def delivery_record(self, message_id):
        """Read a pending record or tombstone without creating dispatch intent."""
        self._live()
        _identifier(message_id)
        row = self.state["outbox"].get(message_id, self.state["delivery_receipts"].get(message_id))
        return deepcopy(row) if row is not None else None

    def prepare_delivery(self, message_id):
        """Commit one attempt; all repeated calls are query-only."""
        _identifier(message_id)
        def change():
            row = self.state["outbox"].get(message_id)
            if row is None:
                receipt = self.state["delivery_receipts"].get(message_id)
                if receipt is None:
                    raise TurnError("Unknown durable reply")
                return {**deepcopy(receipt), "dispatch_allowed": False}
            dispatch_allowed = row["delivery_state"] == "ready"
            if dispatch_allowed:
                # Preserve order: later replies cannot pass an unresolved intent.
                if next(iter(self.state["outbox"])) != message_id:
                    raise TurnError("Resolve the preceding durable reply first")
                row["delivery_state"] = "intent"
                self._save()
            return {**deepcopy(row), "dispatch_allowed": dispatch_allowed}
        return self._transaction(change)

    def ack_delivery(self, message_id, delivery_id):
        """Clear text only for a trusted consumer receipt with the exact ID."""
        _identifier(message_id)
        _identifier(delivery_id)
        def change():
            row = self.state["outbox"].get(message_id)
            if row is None:
                receipt = self.state["delivery_receipts"].get(message_id)
                if not receipt or receipt["delivery_id"] != delivery_id:
                    raise TurnError("Unknown or mismatched durable delivery receipt")
                return deepcopy(receipt)  # cancellation stays cancellation
            if row["delivery_id"] != delivery_id or row["delivery_state"] != "intent":
                raise TurnError("Receipt requires the original durable delivery intent")
            receipt = {key: ("acknowledged" if key == "delivery_state" else value)
                       for key, value in row.items() if key != "text"}
            self.state["delivery_receipts"][message_id] = receipt
            del self.state["outbox"][message_id]
            self._save()
            return deepcopy(receipt)
        return self._transaction(change)

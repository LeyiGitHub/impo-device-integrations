"""LS26 accepted-input submission boundary; no HTTP listener, ASR or playback.

AcceptedFinal is the internal form of a protected Gateway accepted-final record.
The opt-in authenticated Gateway worker supplies the live admission check.
This module must live under the original runtime identity lock and Noise link.
Only submission safety is implemented here; the worker owns durable reply handoff.
"""
from __future__ import annotations

import asyncio
from dataclasses import asdict, dataclass
import fcntl
import hashlib
import json
import math
import os
from pathlib import Path
import sqlite3
import time

from .chat import ChatChannel

SCOPE_KEYS = ("user_id", "tenant_id", "product_id", "device_id", "robot_device_id", "source_node_id")
EPOCH_KEYS = ("connection_epoch", "audio_epoch", "media_epoch", "session_generation", "coordinator_epoch")
MAX_TURNS = 10000
ACTIVE = ("reserved", "intent", "accepted", "unknown")


class UplinkError(ValueError):
    """Bounded error code; never includes transcript, proof or credentials."""


def _identifier(value):
    if not isinstance(value, str) or not 1 <= len(value) <= 160 or any(ord(c) < 32 for c in value):
        raise UplinkError("invalid_identifier")
    try:
        value.encode("utf-8")
    except UnicodeError:
        raise UplinkError("invalid_identifier") from None
    return value


def _json(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False, allow_nan=False)


def _hash(value):
    return hashlib.sha256(_json(value).encode()).hexdigest()


@dataclass(frozen=True)
class AcceptedFinal:
    scope: dict
    gateway_session_id: str
    client_turn_id: str
    utterance_id: str
    revision: int
    epochs: dict
    owner: str
    owner_proof: str
    accepted_at: float
    deadline_at: float
    text: str

    def checked(self, expected_scope):
        # Copy nested values: caller mutation must not change an awaited input.
        value = asdict(self)
        if value["scope"] != expected_scope or set(value["scope"]) != set(SCOPE_KEYS):
            raise UplinkError("scope_mismatch")
        for key in ("gateway_session_id", "client_turn_id", "utterance_id", "owner_proof"):
            _identifier(value[key])
        if value["owner"] != "impo":
            raise UplinkError("not_impo_owned")
        if type(value["revision"]) is not int or not 1 <= value["revision"] < 2**64:
            raise UplinkError("invalid_revision")
        if (not isinstance(value["epochs"], dict) or set(value["epochs"]) != set(EPOCH_KEYS) or
                any(type(v) is not int or not 1 <= v < 2**64 for v in value["epochs"].values())):
            raise UplinkError("invalid_epochs")
        for key in ("accepted_at", "deadline_at"):
            v = value[key]
            if isinstance(v, bool) or not isinstance(v, (int, float)) or not math.isfinite(v):
                raise UplinkError("invalid_deadline")
        if not 0 < value["deadline_at"] - value["accepted_at"] <= 120:
            raise UplinkError("invalid_deadline")
        text = value["text"]
        if not isinstance(text, str) or not text.strip():
            raise UplinkError("invalid_final_text")
        try:
            size = len(text.encode("utf-8"))
        except UnicodeError:
            raise UplinkError("invalid_final_text") from None
        if size > 16 * 1024:
            raise UplinkError("invalid_final_text")
        return AcceptedFinal(**value)


class UplinkBoundary:
    """One-shot submission with independent pre-ACK cancellation tombstones.

    authorize(final) is mandatory and async. It must verify live binding,
    grant, frozen owner, final admission and the exact original epochs/fence,
    returning exactly True. A caller-supplied proof alone is not authorization.
    The proof must resolve to the original capture fence; a fresh current
    context cannot authorize an older turn. Construct before starting consumers.
    Only the explicitly enabled worker constructs this class. cancel/close_turn are trusted
    consumer operations, not unauthenticated remote endpoints.
    """

    def __init__(self, *, channel: ChatChannel, scope, state_path, authorize,
                 clock=time.time, max_turns=MAX_TURNS):
        if (not isinstance(scope, dict) or set(scope) != set(SCOPE_KEYS) or
                not callable(authorize) or type(max_turns) is not int or not 1 <= max_turns <= MAX_TURNS):
            raise UplinkError("invalid_configuration")
        self.scope = {key: _identifier(scope[key]) for key in SCOPE_KEYS}
        if channel.reducer.scope["node_id"] != self.scope["source_node_id"]:
            raise UplinkError("node_mismatch")
        if channel.reducer.path is None:
            raise UplinkError("durable_chat_required")
        self.channel, self.authorize, self.clock = channel, authorize, clock
        self.max_turns, self.busy = max_turns, False
        path = Path(state_path)
        if (path.is_symlink() or not path.parent.is_dir() or path.parent.is_symlink() or
                path.parent.stat().st_mode & 0o077):
            raise UplinkError("private_state_directory_required")
        self.lock = os.open(str(path) + ".lock", os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        try:
            fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            os.close(self.lock)
            raise UplinkError("already_running") from None
        self.db = None
        try:
            new = not path.exists()
            if new:
                fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_RDWR | os.O_NOFOLLOW, 0o600)
                os.close(fd)
            elif not path.is_file() or path.stat().st_mode & 0o077 or path.stat().st_uid != os.getuid():
                raise UplinkError("invalid_private_state")
            self.db = sqlite3.connect(path)
            self.db.row_factory = sqlite3.Row
            self.db.execute("PRAGMA synchronous=FULL")
            expected = _json({"version": 1, "scope": self.scope, "chat_scope": channel.reducer.scope})
            if new:
                with self.db:
                    self.db.execute("CREATE TABLE metadata (value TEXT NOT NULL)")
                    self.db.execute("INSERT INTO metadata VALUES (?)", (expected,))
                    self.db.execute("CREATE TABLE turns (request_id TEXT PRIMARY KEY, digest TEXT, status TEXT NOT NULL, submission_state TEXT NOT NULL, reason TEXT NOT NULL, updated_at REAL NOT NULL)")
                directory = os.open(path.parent, os.O_RDONLY)
                try:
                    os.fsync(directory)
                finally:
                    os.close(directory)
            else:
                rows = self.db.execute("SELECT value FROM metadata").fetchall()
                if len(rows) != 1 or rows[0][0] != expected:
                    raise UplinkError("state_scope_mismatch")
            # A crash after intent is ambiguous even if no byte was sent.
            with self.db:
                self.db.execute("UPDATE turns SET status='unknown', reason='restart_after_intent' WHERE status='intent'")
                self.db.execute("UPDATE turns SET status='not_dispatched', reason='restart_before_intent' WHERE status='reserved'")
            # Reconcile a crash between the boundary tombstone commit and the
            # reducer's independent save. Do this before any consumer can use
            # this object; failure to save the reducer fails construction.
            active = self.channel.reducer.state["active"]
            if active:
                previous = self.status(active["request_id"])
                if previous and previous["status"] in {"cancelled", "locally_closed"}:
                    self.channel.close_turn(active["request_id"],
                                            reason="cancelled" if previous["status"] == "cancelled" else "closed")
        except BaseException:
            if self.db is not None:
                self.db.close()
            os.close(self.lock)
            raise

    def request_id(self, final: AcceptedFinal):
        final = final.checked(self.scope)
        # Revision/text/proof/epochs are NOT part of identity. Changing them
        # for the same admitted turn must conflict, never create another send.
        return "impo-uplink-" + _hash([self.scope, final.gateway_session_id, final.client_turn_id])

    def status(self, request_id):
        _identifier(request_id)
        row = self.db.execute("SELECT request_id,status,submission_state,reason FROM turns WHERE request_id=?", (request_id,)).fetchone()
        if row is None:
            return None
        return {**dict(row), "remote_cancel_confirmed": False, "device_effect_confirmed": False}

    def _capacity(self):
        if self.db.execute("SELECT COUNT(*) FROM turns").fetchone()[0] >= self.max_turns:
            raise UplinkError("turn_history_full")

    def _set(self, request_id, status, reason):
        with self.db:
            submission = {"intent": "unknown", "unknown": "unknown", "accepted": "accepted",
                          "not_dispatched": "not_dispatched"}.get(status)
            if submission is not None:
                self.db.execute("UPDATE turns SET submission_state=? WHERE request_id=?", (submission, request_id))
            self.db.execute("UPDATE turns SET status=?, reason=?, updated_at=? WHERE request_id=?",
                            (status, reason, self.clock(), request_id))

    def _terminal(self, request_id, status, reason):
        if self.status(request_id)["status"] not in {"cancelled", "locally_closed"}:
            self._set(request_id, status, reason)

    async def submit_final(self, final: AcceptedFinal):
        final = final.checked(self.scope)
        request_id, digest = self.request_id(final), _hash(asdict(final))
        row = self.db.execute("SELECT digest FROM turns WHERE request_id=?", (request_id,)).fetchone()
        if row is not None:
            if row[0] is not None and row[0] != digest:
                raise UplinkError("turn_body_conflict")
            return self.status(request_id)  # includes cancellation before arrival
        if self.busy or self.db.execute("SELECT 1 FROM turns WHERE status IN (?,?,?,?) LIMIT 1", ACTIVE).fetchone():
            raise UplinkError("explicitly_close_previous_turn")
        if self.channel.reducer.status in {"awaiting_ack", "accepted"}:
            raise UplinkError("chat_turn_already_active")
        now = self.clock()
        if final.accepted_at > now + 2 or final.deadline_at <= now:
            raise UplinkError("expired_or_future_final")
        self._capacity()
        with self.db:
            self.db.execute("INSERT INTO turns VALUES (?,?,'reserved','not_dispatched','awaiting_live_admission',?)",
                            (request_id, digest, now))
        self.busy = True
        try:
            try:
                allowed = await asyncio.wait_for(self.authorize(final), min(10, final.deadline_at - now))
            except asyncio.CancelledError:
                self.cancel(request_id)
                raise
            except Exception:
                self._terminal(request_id, "not_dispatched", "admission_unavailable")
                return self.status(request_id)
            if self.status(request_id)["status"] in {"cancelled", "locally_closed"}:
                return self.status(request_id)
            if allowed is not True or final.deadline_at <= self.clock():
                self._set(request_id, "not_dispatched", "admission_denied_or_expired")
                return self.status(request_id)
            # Last durable fence check and intent are synchronous before the
            # channel coroutine starts; cancellation during ACK cannot undo it.
            self._set(request_id, "intent", "submission_may_have_reached_impo")
            try:
                remaining = min(30, final.deadline_at - self.clock())
                # Bound the entire send, including transport backpressure and
                # channel lock acquisition, not just the response ACK wait.
                async with asyncio.timeout(remaining):
                    ack = await self.channel.submit(request_id, final.text, timeout=remaining)
            except asyncio.CancelledError:
                self.cancel(request_id)
                raise
            except Exception:
                self._terminal(request_id, "unknown", "submission_outcome_unknown")
            else:
                if not isinstance(ack, dict) or ack.get("status") != "accepted" or ack.get("request_id") != request_id:
                    self._terminal(request_id, "unknown", "invalid_submission_ack")
                else:
                    self._terminal(request_id, "accepted", "impo_ack_only")
            return self.status(request_id)
        finally:
            self.busy = False

    def _close_turn(self, request_id, status):
        _identifier(request_id)
        existing = self.status(request_id)
        if existing is None:
            self._capacity()
            with self.db:
                self.db.execute("INSERT INTO turns VALUES (?,NULL,?,'not_dispatched','local_output_only',?)",
                                (request_id, status, self.clock()))
        elif existing["status"] not in {"cancelled", "locally_closed"}:
            self._set(request_id, status, "local_output_only")
        active = self.channel.reducer.state["active"]
        if active and active["request_id"] == request_id:
            self.channel.close_turn(request_id, reason="cancelled" if status == "cancelled" else "closed")
        return self.status(request_id)

    def cancel(self, request_id):
        """Persist even pre-arrival cancellation; no claim of remote tool stop."""
        return self._close_turn(request_id, "cancelled")

    def close_turn(self, request_id):
        """Explicit local consumer decision, never a server turn-complete signal."""
        return self._close_turn(request_id, "locally_closed")

    def close(self):
        if self.busy:
            raise UplinkError("submission_in_progress")
        if self.db is not None:
            self.db.close()
            self.db = None
            os.close(self.lock)

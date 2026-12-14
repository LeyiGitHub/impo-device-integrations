"""Bound Home Assistant iOS Companion provider; standard library only.

HTTP acceptance is never evidence of phone delivery or sound. The durable journal
claims a request before network dispatch and never retries an uncertain effect.
"""
from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime, timezone
import hashlib
from http.client import HTTPException
import ipaddress
import json
import math
import os
from pathlib import Path
import re
import sqlite3
import ssl
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import build_opener, HTTPSHandler, HTTPRedirectHandler, Request
import uuid


class PhoneError(ValueError):
    """Safe-to-display error: never includes a URL, token, response or coordinates."""
    def __init__(self, code, message):
        super().__init__(message)
        self.code = code


def _number(value, name, low, high):
    if (isinstance(value, bool) or not isinstance(value, (int, float)) or
            not math.isfinite(value) or not low <= value <= high):
        raise PhoneError("invalid_parameters", name + " is outside its permitted range")
    return float(value)


def _request_id(value):
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}", value):
        raise PhoneError("invalid_parameters", "request_id must be a bounded stable identifier")
    return value


def _utc():
    return datetime.now(timezone.utc).isoformat()


def _timestamp(value):
    if not isinstance(value, str) or len(value) > 80:
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        if parsed.tzinfo is None:
            return None
        return parsed.astimezone(timezone.utc).isoformat()
    except (ValueError, OverflowError):
        return None


@dataclass(frozen=True)
class PhoneConfig:
    base_url: str
    tracker_entity_id: str
    notify_service: str
    journal_path: str
    token_env: str = "REPLACE_WITH_PRIVATE_CREDENTIAL"
    refresh_wait_seconds: float = 10
    poll_interval_seconds: float = 1
    timeout_seconds: float = 5
    stale_after_seconds: float = 300
    alert_volume: float = 1
    # Only set these when the installation has verified attribute semantics.
    # Stock tracker last_updated is NOT a GPS sample or a phone report time.
    sampled_at_attribute: str | None = None
    reported_at_attribute: str | None = None

    def __post_init__(self):
        try:
            parts = urlsplit(self.base_url)
            port = parts.port
        except (ValueError, TypeError, AttributeError):
            raise PhoneError("invalid_config", "Invalid Home Assistant base URL") from None
        if (parts.scheme not in {"https", "http"} or not parts.hostname or
                parts.username is not None or parts.password is not None or
                parts.query or parts.fragment or parts.path not in {"", "/"} or
                any(ord(c) < 33 or ord(c) == 127 for c in self.base_url) or
                "\\" in self.base_url or (port is not None and not 1 <= port <= 65535)):
            raise PhoneError("invalid_config", "Use a clean Home Assistant origin without credentials, path or query")
        if parts.scheme == "http":
            try:
                loopback = ipaddress.ip_address(parts.hostname).is_loopback
            except ValueError:
                loopback = parts.hostname == "localhost"
            if not loopback:
                raise PhoneError("invalid_config", "Home Assistant requires HTTPS outside loopback")
        if not isinstance(self.tracker_entity_id, str) or not re.fullmatch(r"device_tracker\.[a-z0-9_]+", self.tracker_entity_id):
            raise PhoneError("invalid_config", "Bind one device_tracker entity")
        if not isinstance(self.notify_service, str) or not re.fullmatch(r"notify\.mobile_app_[a-z0-9_]+", self.notify_service):
            raise PhoneError("invalid_config", "Bind one official mobile_app notify service")
        if not isinstance(self.token_env, str) or not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,127}", self.token_env):
            raise PhoneError("invalid_config", "token_env must name an environment variable")
        for name, low, high in (("refresh_wait_seconds", 0, 60), ("poll_interval_seconds", .05, 10),
                                ("timeout_seconds", .05, 30), ("stale_after_seconds", 1, 86400),
                                ("alert_volume", 0, 1)):
            _number(getattr(self, name), name, low, high)
        for name in ("sampled_at_attribute", "reported_at_attribute"):
            attr = getattr(self, name)
            if attr is not None and (not isinstance(attr, str) or
                    not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,63}", attr) or
                    attr in {"last_changed", "last_updated", "last_reported", "queried_at"}):
                raise PhoneError("invalid_config", "Time attribute must have verified phone-side semantics")
        if not isinstance(self.journal_path, str) or not self.journal_path:
            raise PhoneError("invalid_config", "A persistent absolute journal path is required")
        path = Path(self.journal_path)
        if not path.is_absolute() or ".." in path.parts or path.suffix not in {".db", ".sqlite3"}:
            raise PhoneError("invalid_config", "Journal must be an absolute .db or .sqlite3 file path")
        if any(p.is_symlink() for p in (path, *path.parents)):
            raise PhoneError("invalid_config", "Journal paths must not contain symbolic links")


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        # Prevent bearer credentials from following an unexpected endpoint.
        return None


class _HTTP:
    def __init__(self, config, token):
        self.base = config.base_url.rstrip("/")
        self.timeout = config.timeout_seconds
        self._token = token
        self._opener = build_opener(_NoRedirect(), HTTPSHandler(context=ssl.create_default_context()))

    def request(self, method, path, payload=None, timeout=None):
        data = None if payload is None else json.dumps(payload, allow_nan=False).encode("utf-8")
        req = Request(self.base + path, data=data, method=method, headers={
            "Authorization": "Bearer " + self._token,
            "Content-Type": "application/json", "Accept": "application/json"})
        try:
            with self._opener.open(req, timeout=self.timeout if timeout is None else timeout) as response:
                # Keep response content private and bounded, including service responses.
                raw = response.read(1024 * 1024 + 1)
                if len(raw) > 1024 * 1024:
                    raise PhoneError("invalid_response", "Home Assistant response exceeds the size limit")
                if not raw:
                    return None
                try:
                    return json.loads(raw)
                except (ValueError, UnicodeError, RecursionError):
                    raise PhoneError("invalid_response", "Home Assistant returned invalid JSON") from None
        except HTTPError as error:
            if error.code in (401, 403):
                code, message = "unauthorized", "Home Assistant rejected the configured credentials or permission"
            elif error.code == 404:
                code, message = "not_found", "Configured Home Assistant entity or service was not found"
            elif 300 <= error.code < 400:
                code, message = "redirect_rejected", "Home Assistant redirect was rejected; configure its final HTTPS origin"
            else:
                code, message = "service_error", "Home Assistant rejected the request"
            error.close()
            raise PhoneError(code, message) from None
        except (URLError, TimeoutError, OSError, HTTPException):
            raise PhoneError("unreachable", "Home Assistant connection failed or timed out; no retry was made") from None


class _Journal:
    """At most one dispatch per request ID, including process crashes and races."""
    def __init__(self, path):
        self.path = path
        try:
            Path(path).parent.mkdir(parents=True, exist_ok=True, mode=0o700)
            flags = os.O_CREAT | os.O_RDWR | getattr(os, "O_NOFOLLOW", 0)
            fd = os.open(path, flags, 0o600)
            os.close(fd)
            os.chmod(path, 0o600)
            with self.connect() as db:
                db.execute("""CREATE TABLE IF NOT EXISTS phone_notifications (
                    request_id TEXT PRIMARY KEY, fingerprint TEXT NOT NULL,
                    requested_at TEXT NOT NULL, status TEXT NOT NULL,
                    finished_at TEXT, error_code TEXT)""")
        except (OSError, sqlite3.Error):
            raise PhoneError("journal_unavailable", "Private notification journal is unavailable") from None

    def connect(self):
        db = sqlite3.connect(self.path, timeout=5)
        db.row_factory = sqlite3.Row
        return db

    def claim(self, request_id, fingerprint):
        try:
            with self.connect() as db:
                db.execute("BEGIN IMMEDIATE")
                row = db.execute("SELECT * FROM phone_notifications WHERE request_id=?", (request_id,)).fetchone()
                if row:
                    if row["fingerprint"] != fingerprint:
                        raise PhoneError("request_conflict", "request_id was already used with different action or binding")
                    return False, dict(row)
                db.execute("INSERT INTO phone_notifications VALUES (?,?,?,'dispatching',NULL,NULL)",
                           (request_id, fingerprint, _utc()))
                return True, dict(db.execute("SELECT * FROM phone_notifications WHERE request_id=?", (request_id,)).fetchone())
        except sqlite3.Error:
            raise PhoneError("journal_unavailable", "Notification was not dispatched because its journal is unavailable") from None

    def finish(self, request_id, status, error_code=None):
        try:
            with self.connect() as db:
                db.execute("UPDATE phone_notifications SET status=?, finished_at=?, error_code=? WHERE request_id=?",
                           (status, _utc(), error_code, request_id))
                return dict(db.execute("SELECT * FROM phone_notifications WHERE request_id=?", (request_id,)).fetchone())
        except sqlite3.Error:
            raise PhoneError("journal_unavailable", "Dispatch outcome could not be recorded; do not retry this request") from None


class PhoneProvider:
    commands = frozenset({"phone.locate", "phone.alert"})

    def __init__(self, config):
        self.config = config if isinstance(config, PhoneConfig) else PhoneConfig(**config)
        token = os.environ.get(self.config.token_env, "")
        if not token or len(token) > 8192 or any(ord(c) < 33 or ord(c) > 126 for c in token):
            raise PhoneError("missing_credentials", "Set the configured Home Assistant token environment variable")
        self._http = _HTTP(self.config, token)
        self._journal = _Journal(self.config.journal_path)

    def _state(self, timeout=None):
        state = self._http.request("GET", "/api/states/" + self.config.tracker_entity_id, timeout=timeout)
        if (not isinstance(state, dict) or state.get("entity_id") != self.config.tracker_entity_id or
                not isinstance(state.get("attributes"), dict) or
                not isinstance(state.get("state"), str) or len(state["state"]) > 255):
            raise PhoneError("invalid_response", "Home Assistant did not return the bound tracker state")
        return state

    def _notification(self, request_id, action, payload, timeout=None, deadline=None):
        _request_id(request_id)
        binding = [self.config.base_url.rstrip("/"), self.config.tracker_entity_id,
                   self.config.notify_service, action, payload]
        fingerprint = hashlib.sha256(json.dumps(binding, sort_keys=True, allow_nan=False).encode()).hexdigest()
        fresh, row = self._journal.claim(request_id, fingerprint)
        if fresh:
            if deadline is not None and time.time() >= deadline:
                row = self._journal.finish(request_id, "expired", "deadline_expired")
            else:
                try:
                    service = self.config.notify_service.split(".", 1)[1]
                    self._http.request("POST", "/api/services/notify/" + service, payload, timeout=timeout)
                except PhoneError as error:
                    # Even an HTTP error may follow a physical effect. Never retry.
                    row = self._journal.finish(request_id, "unknown", error.code)
                else:
                    row = self._journal.finish(request_id, "submitted")
        return {"request_id": request_id, "status": "unknown" if row["status"] == "dispatching" else row["status"],
                "requested_at": row["requested_at"], "submitted_at": row["finished_at"] if row["status"] == "submitted" else None,
                "duplicate": not fresh, "error_code": row["error_code"], "not_retried": True,
                "delivery": "unknown", "sound": "unknown", "device_received": None,
                "execution_started": None, "execution_completed": None}

    def alert(self, request_id, *, deadline=None):
        """Submit once for this stable invocation ID; no phone sound/delivery claim."""
        _request_id(request_id)
        if deadline is not None:
            _number(deadline, "deadline", 0, 1e12)
        payload = {"title": "Impo 寻机", "message": "已请求一次寻机提示音", "data": {
            "push": {"sound": {"name": "default", "critical": 1, "volume": self.config.alert_volume}}}}
        timeout = self.config.timeout_seconds
        if deadline is not None:
            timeout = min(timeout, max(.001, deadline - time.time()))
        return self._notification(request_id, "alert", payload, timeout, deadline)

    def locate(self, refresh=False, wait_seconds=None, *, request_id=None, deadline=None):
        """Read recent evidence; optionally submit one silent location-update request.

        wait_seconds bounds the polling window after submission. Network operations
        also have their own configured timeouts. A changed HA state does not prove
        a newly sampled GPS fix or causality from this refresh request.
        """
        if not isinstance(refresh, bool):
            raise PhoneError("invalid_parameters", "refresh must be a boolean")
        wait = self.config.refresh_wait_seconds if wait_seconds is None else _number(wait_seconds, "wait_seconds", 0, 60)
        if request_id is not None:
            _request_id(request_id)
        if deadline is not None:
            _number(deadline, "deadline", 0, 1e12)
            if deadline <= time.time():
                raise PhoneError("expired", "Phone query deadline has expired")
        timeout = self.config.timeout_seconds if deadline is None else min(self.config.timeout_seconds, max(.001, deadline - time.time()))
        state = self._state(timeout)
        refresh_result = {"requested": refresh, "status": "not_requested", "causality": "unconfirmed"}
        if refresh:
            refresh_id = request_id or "refresh-" + uuid.uuid4().hex
            timeout = self.config.timeout_seconds if deadline is None else min(self.config.timeout_seconds, max(.001, deadline - time.time()))
            result = self._notification(refresh_id, "refresh", {"message": "request_location_update"}, timeout, deadline)
            refresh_result.update(result)
            refresh_result["submission_status"] = result["status"]
            if result["status"] == "submitted" and not result["duplicate"]:
                end = time.monotonic() + wait
                if deadline is not None:
                    end = min(end, time.monotonic() + max(0, deadline - time.time()))
                refresh_result["status"] = "submitted_without_wait" if wait == 0 else "timed_out"
                before = _timestamp(state.get("last_updated"))
                while time.monotonic() < end:
                    time.sleep(min(self.config.poll_interval_seconds, max(0, end - time.monotonic())))
                    remaining = end - time.monotonic()
                    if remaining <= 0:
                        break
                    try:
                        updated = self._state(min(self.config.timeout_seconds, remaining))
                    except PhoneError as error:
                        refresh_result.update(status="poll_failed", error_code=error.code)
                        break
                    state = updated
                    updated_at = _timestamp(updated.get("last_updated"))
                    if updated_at and (before is None or datetime.fromisoformat(updated_at) > datetime.fromisoformat(before)):
                        refresh_result["status"] = "newer_state_observed"
                        break
            elif result["duplicate"]:
                refresh_result["status"] = "duplicate_not_resent"
        return self._evidence(state, refresh_result)

    def _evidence(self, state, refresh_result):
        attrs = state["attributes"]
        queried_at = _utc()
        sampled_at = _timestamp(attrs.get(self.config.sampled_at_attribute)) if self.config.sampled_at_attribute else None
        reported_at = _timestamp(attrs.get(self.config.reported_at_attribute)) if self.config.reported_at_attribute else None
        age = None
        freshness, basis = "unknown", "GPS sample time is not available"
        if sampled_at:
            age = (datetime.fromisoformat(queried_at) - datetime.fromisoformat(sampled_at)).total_seconds()
            if age < 0:
                freshness, basis, age = "unknown", "GPS sample time is in the future; clock validity is unknown", None
            else:
                freshness = "recent_sample" if age <= self.config.stale_after_seconds else "stale"
                basis = "verified sampling attribute: " + self.config.sampled_at_attribute
        def numeric(name, low, high):
            value = attrs.get(name)
            if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value) or not low <= value <= high:
                return None
            return value
        lat, lon = numeric("latitude", -90, 90), numeric("longitude", -180, 180)
        coordinates = {"latitude": lat, "longitude": lon} if lat is not None and lon is not None else None
        state_value = state.get("state")
        unavailable = state_value in {"unknown", "unavailable", None}
        return {"source": "home_assistant_ios_companion", "tracker_entity_id": self.config.tracker_entity_id,
                "data_status": "unavailable" if unavailable else "record_available", "area_or_place": None if unavailable else state_value,
                "coordinates": coordinates, "accuracy_m": numeric("gps_accuracy", 0, 1e7),
                "sampling_at": sampled_at, "phone_reported_at": reported_at,
                "server_state_updated_at": state.get("last_updated"), "server_state_changed_at": state.get("last_changed"),
                "server_state_reported_at": state.get("last_reported"), "queried_at": queried_at,
                "freshness": {"status": freshness, "basis": basis, "sample_age_seconds": age,
                              "stale_after_seconds": self.config.stale_after_seconds},
                "refresh": refresh_result, "phone_online": "unknown", "room": None,
                "interpretation": "Recent HA record only; home state does not establish current phone presence or a room"}

    def execute(self, command, params, *, request_id, deadline):
        """Account authorization/routing belongs to Controller; target is immutable here."""
        _request_id(request_id)
        _number(deadline, "deadline", 0, 1e12)
        if deadline <= time.time():
            return "expired", {"not_dispatched": True, "reason": "deadline_expired"}
        if not isinstance(params, dict):
            raise PhoneError("invalid_parameters", "Parameters must be an object")
        if command == "phone.alert":
            if params:
                raise PhoneError("invalid_parameters", "Phone binding and volume are configuration only")
            result = self.alert(request_id, deadline=deadline)
            return result["status"], result
        if command == "phone.locate":
            if set(params) - {"refresh"}:
                raise PhoneError("invalid_parameters", "Only a boolean refresh parameter is accepted")
            result = self.locate(params.get("refresh", False), request_id=request_id, deadline=deadline)
            # This completion is the provider's read operation, not phone execution.
            return "completed", dict(result, execution_completed=True, completion_scope="provider_evidence_query")
        raise PhoneError("unsupported", "Unsupported phone capability")

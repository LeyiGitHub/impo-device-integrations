"""Account-scoped routing and durable non-replay of device effects.

The journal records intent BEFORE dispatch. A crash or a lost response leaves
an unknown outcome, which is returned on duplicate delivery, never re-executed.
This is at-most-one dispatch per stable invocation id, not exactly-once effects.
"""
from __future__ import annotations

from datetime import datetime, timezone
import hashlib
import json
import math
import os
from pathlib import Path
import re
import sqlite3
import time


class DeviceError(ValueError):
    def __init__(self, code, message):
        super().__init__(message)
        self.code = code


def utc(timestamp=None):
    return datetime.fromtimestamp(time.time() if timestamp is None else timestamp,
                                  timezone.utc).isoformat()


def identifier(value, name="id"):
    if not isinstance(value, str) or value in {".", ".."} or not re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", value):
        raise DeviceError("invalid_parameters", name + " must be a bounded identifier")
    return value


class Registry:
    """Aliases are configuration, and cannot cross an account boundary."""
    def __init__(self, devices):
        self.devices = {}
        self.aliases = {}
        seen_nodes = set()
        seen_physical = set()
        for d in devices:
            key = identifier(d["id"], "device id")
            if not re.fullmatch(r"[a-z][a-z0-9_-]{0,63}", key):
                raise DeviceError("invalid_config", "Device id must be a lowercase directory-safe name")
            owner = identifier(d["owner_ref"], "owner_ref")
            if key in self.devices:
                raise DeviceError("invalid_config", "Duplicate device id")
            if d.get("enabled", False):
                for field, seen in (("node_id", seen_nodes), ("physical_device_id", seen_physical)):
                    val = d.get(field)
                    if field == "node_id" and not val:
                        continue  # init creates an independent stable node, never copies one
                    if not isinstance(val, str) or not val.strip() or (owner, val) in seen:
                        raise DeviceError("invalid_config", "Missing or duplicate " + field)
                    seen.add((owner, val))
            aliases = [key] + d.get("aliases", [])
            if any(not isinstance(a, str) or not a.strip() or len(a) > 80 for a in aliases):
                raise DeviceError("invalid_config", "Invalid device alias")
            self.devices[key] = d
            for alias in set(a.strip().casefold() for a in aliases):
                self.aliases.setdefault((owner, alias), []).append(key)

    def resolve(self, owner, alias):
        if not isinstance(alias, str):
            raise DeviceError("invalid_target", "Target must be a configured device name")
        matches = self.aliases.get((owner, alias.strip().casefold()), [])
        if not matches:
            raise DeviceError("unknown_target", "No authorized device has that name")
        if len(matches) != 1:
            raise DeviceError("ambiguous_target", "More than one device has that name; clarify target")
        return self.devices[matches[0]]

    def authorize(self, source, target, command):
        src, dst = self.devices.get(source), self.devices.get(target)
        if not src or not dst or src["owner_ref"] != dst["owner_ref"]:
            raise DeviceError("forbidden", "Source and target must belong to the configured account")
        if not src.get("enabled") or not dst.get("enabled"):
            raise DeviceError("not_configured", "Source or target is disabled")
        if source != target and target not in src.get("allowed_targets", []):
            raise DeviceError("forbidden", "This source is not allowed to control that target")
        if command not in dst.get("commands", []):
            raise DeviceError("unsupported", "Target does not declare this capability")
        return dst


def validate(command, params):
    if not isinstance(params, dict):
        raise DeviceError("invalid_parameters", "Parameters must be an object")
    if command == "speaker.say":
        from .speech_text import parameter_record
        try:
            parameter_record(params)
        except (ValueError, TypeError, UnicodeError):
            raise DeviceError("invalid_parameters", "Use 1 through 80 unchanged plain-text characters without URLs, markup or controls") from None
    elif command == "speaker.set_volume":
        value = params.get("volume")
        if (set(params) != {"volume"} or isinstance(value, bool) or
                not isinstance(value, int) or not 0 <= value <= 100):
            raise DeviceError("invalid_parameters", "volume must be an integer from 0 to 100")
    elif command in ("speaker.stop", "speaker.playback_status", "device.health"):
        if params:
            raise DeviceError("invalid_parameters", "This command takes no parameters")
    elif isinstance(command, str) and command.startswith("robot."):
        from .motutu_usb import validate_robot
        validate_robot(command, params)
    elif command == "phone.locate":
        if set(params) - {"refresh"} or ("refresh" in params and not isinstance(params["refresh"], bool)):
            raise DeviceError("invalid_parameters", "Only a boolean refresh is accepted")
    elif command == "phone.alert":
        if params:
            raise DeviceError("invalid_parameters", "Phone target and volume are administrator configuration")
    elif command == "story.publish":
        from .story import _content
        from .delegation import TaskError
        try:
            _content(params)
        except TaskError:
            raise DeviceError("invalid_parameters", "Use a bounded story title, content and text/outline kind") from None
    elif command in {"story.status", "story.read", "story.play", "story.pause", "story.resume",
                     "story.stop", "story.playback_status"}:
        if params:
            raise DeviceError("invalid_parameters", "This story command takes no parameters")
    else:
        raise DeviceError("unsupported", "Unsupported capability")


class Journal:
    def __init__(self, path):
        self.path = Path(path)
        self.path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        fd = os.open(self.path, os.O_CREAT | os.O_APPEND | os.O_WRONLY, 0o600)
        os.close(fd)
        os.chmod(self.path, 0o600)
        with self.connect() as db:
            db.execute("""CREATE TABLE IF NOT EXISTS operations (
                source TEXT NOT NULL, request_id TEXT NOT NULL, fingerprint TEXT NOT NULL,
                target TEXT NOT NULL, physical_device_id TEXT NOT NULL, command TEXT NOT NULL,
                parameters_summary TEXT NOT NULL, requested_at REAL NOT NULL, deadline REAL NOT NULL,
                status TEXT NOT NULL, evidence TEXT NOT NULL, updated_at REAL NOT NULL,
                PRIMARY KEY(source,request_id))""")

    def connect(self):
        db = sqlite3.connect(str(self.path), timeout=5)
        db.row_factory = sqlite3.Row
        return db

    def begin(self, source, request_id, target, physical_id, command, params, deadline, now=None):
        now = time.time() if now is None else now
        identifier(source, "source")
        identifier(request_id, "request id")
        if isinstance(deadline, bool) or not isinstance(deadline, (int, float)) or not math.isfinite(deadline):
            raise DeviceError("invalid_parameters", "A finite deadline is required")
        raw = json.dumps([target, physical_id, command, params], sort_keys=True, allow_nan=False, separators=(",", ":"))
        digest = hashlib.sha256(raw.encode()).hexdigest()
        summary = ({"text_characters": len(params["text"]),
                    "text_sha256": hashlib.sha256(params["text"].encode()).hexdigest()}
                   if command == "speaker.say" else params)
        if command == "story.publish":
            summary = {"title_characters": len(params["title"]), "content_characters": len(params["content"]),
                       "content_sha256": hashlib.sha256(params["content"].encode()).hexdigest(),
                       "content_kind": params.get("content_kind", "text")}
        with self.connect() as db:
            db.execute("BEGIN IMMEDIATE")
            previous = db.execute("SELECT * FROM operations WHERE source=? AND request_id=?", (source, request_id)).fetchone()
            if previous:
                if previous["fingerprint"] != digest:
                    raise DeviceError("request_conflict", "Request id was already used with different target or parameters")
                return False, self._result(previous, duplicate=True)
            status = "expired" if deadline <= now else "dispatching"
            evidence = {"dispatch_intent_recorded": status == "dispatching", "device_received": None,
                        "execution_started": None, "execution_completed": None}
            db.execute("INSERT INTO operations VALUES (?,?,?,?,?,?,?,?,?,?,?,?)",
                       (source, request_id, digest, target, physical_id, command, json.dumps(summary),
                        now, deadline, status, json.dumps(evidence), now))
            row = db.execute("SELECT * FROM operations WHERE source=? AND request_id=?", (source, request_id)).fetchone()
            return status == "dispatching", self._result(row)

    def finish(self, source, request_id, status, evidence):
        if status not in {"submitted", "device_received", "started", "completed", "failed", "unknown", "unsupported", "offline", "expired"}:
            raise DeviceError("invalid_result", "Invalid provider result state")
        # Providers must provide protocol evidence for any physical effect claim.
        claims = {"device_received": "device_received", "started": "execution_started", "completed": "execution_completed"}
        if status in claims and evidence.get(claims[status]) is not True:
            raise DeviceError("invalid_result", "Physical progress requires matching receipt evidence")
        with self.connect() as db:
            db.execute("UPDATE operations SET status=?,evidence=?,updated_at=? WHERE source=? AND request_id=?",
                       (status, json.dumps(private_evidence(evidence), allow_nan=False), time.time(), source, request_id))
            row = db.execute("SELECT * FROM operations WHERE source=? AND request_id=?", (source, request_id)).fetchone()
            return self._result(row)

    def get(self, source, request_id):
        with self.connect() as db:
            row = db.execute("SELECT * FROM operations WHERE source=? AND request_id=?", (source, request_id)).fetchone()
            return self._result(row) if row else None

    @staticmethod
    def _result(row, duplicate=False):
        result = {k: row[k] for k in ("source", "request_id", "target", "physical_device_id", "command", "status")}
        result.update(requested_at=utc(row["requested_at"]), deadline=utc(row["deadline"]),
                      updated_at=utc(row["updated_at"]), evidence=json.loads(row["evidence"]), duplicate=duplicate)
        if duplicate and result["status"] == "dispatching":
            result["status"] = "unknown"
            result["evidence"]["reason"] = "Prior dispatch may still be running or was interrupted; not replayed"
        return result


class Controller:
    def __init__(self, registry, journal, providers):
        self.registry, self.journal, self.providers = registry, journal, providers

    def execute(self, source, target_alias, command, params, request_id, deadline):
        src = self.registry.devices.get(source)
        if not src:
            raise DeviceError("forbidden", "Unknown source device")
        dst = self.registry.resolve(src["owner_ref"], target_alias)
        self.registry.authorize(source, dst["id"], command)
        validate(command, params)
        provider = self.providers.get(dst["id"])
        if provider is None or command not in provider.commands:
            raise DeviceError("unsupported", "No verified provider for this capability")
        fresh, result = self.journal.begin(source, request_id, dst["id"], dst["physical_device_id"],
                                            command, params, deadline)
        if not fresh:
            return result
        # No automatic retry, including after a service-level error or a crash.
        try:
            state, evidence = provider.execute(command, params, request_id=request_id, deadline=deadline)
            result = self.journal.finish(source, request_id, state, evidence)
            result["evidence"] = evidence  # precise data is only returned to the authorized caller
            return result
        except Exception as error:
            # Exception text may include tokens, speech text or exact coordinates.
            known_preflight = isinstance(error, DeviceError) and error.code in {
                "not_configured", "unsupported", "invalid_parameters", "invalid_config"}
            read_only = command == "device.health" or (command == "phone.locate" and not params.get("refresh"))
            return self.journal.finish(source, request_id, "failed" if known_preflight or read_only else "unknown",
                                       {"failure_type": type(error).__name__, "reason": getattr(error, "code", "provider_failure"),
                                        "not_dispatched": True if known_preflight else None, "not_retried": True,
                                        "operation_kind": "read_only_query" if read_only else "device_operation",
                                        "execution_completed": None})


def private_evidence(value):
    """Keep diagnostic time/status fields without storing precise phone location."""
    private_keys = {"latitude", "longitude", "coordinates", "altitude", "altitude_m",
                    "street", "address", "place", "location_name", "zone", "area", "area_or_place"}
    if isinstance(value, dict):
        result = {}
        for key, item in value.items():
            if key.lower() in private_keys:
                result[key] = None
                result["private_data_omitted_from_journal"] = True
            else:
                result[key] = private_evidence(item)
        return result
    if isinstance(value, list):
        return [private_evidence(item) for item in value]
    return value

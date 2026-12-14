"""Restricted, grant-scoped LS26 network adapter.

This uses the integrations/v1/ls26 Gateway contract, never debug controls,
USB, generic shell execution, or the LifeLike Agent announcement endpoint.
The original authenticated scope and complete operation body are persisted
before one POST. Recovery only queries that same ActionID.
"""
from __future__ import annotations

from contextlib import contextmanager
from datetime import datetime
import hashlib
import ipaddress
import json
import math
import os
from pathlib import Path
import re
import sqlite3
import time
import urllib.error
import urllib.parse
import urllib.request

from .core import DeviceError, identifier, utc, validate
from .lifelike import NoRedirect
from .speech_text import parameter_record, original_parameters, text_facts

PREFIX = "/internal/integrations/v1/ls26"
SCOPES = ("user_id", "tenant_id", "product_id", "device_id", "robot_device_id", "source_node_id")
BODY_FIELDS = ("request_id", "invoke_id", "source_node_id", "action_id", "session_id",
               "connection_epoch", "catalog_version", "deadline_at", "tool_name", "arguments")
VOLUME_READ = "ls.get_device_info"
VOLUME_WRITE = "ls.set_volume"
VOICE_PREFIX = PREFIX + "/voice"
VOICE_PHASE = "say"
VOICE_BODY_FIELDS = BODY_FIELDS + ("voice_context_version", "audio_epoch", "media_epoch",
                                  "session_generation", "coordinator_epoch", "text_sha256")
VOICE_EPOCHS = ("audio_epoch", "media_epoch", "session_generation", "coordinator_epoch")
AUDIO_EPOCH_SEMANTICS = "observed_capture_fence_v1"
COLD_PROOF_FIELDS = {"audio_epoch_semantics", "cold_idle_supported", "audio_epoch", "voice_context_version"}
VOICE_CAPABILITIES = {"pcm_stream_playback", "media_websocket", "playback_feedback", "urgent_playback_stop"}
VOICE_UNAVAILABLE_REASONS = frozenset({
    "speech_disabled", "speech_forbidden", "invalid_observed_capture_fence",
    "missing_playback_capability", "session_not_active", "control_not_current",
    "media_not_current", "invalid_session_generation", "synthesis_not_configured", "debug_voice_blocked", "quiet_voice_blocked",
})
SPEECH_IMMUTABLE = ("owner", "text_sha256", "run_id", "output_id", "delivery_id", "playback_generation",
                    "session_generation", "coordinator_epoch", "media_epoch", "audio_epoch")
SPEECH_PROGRESS = ("synthesis_completed", "local_stream_sent", "device_started", "device_completed",
                   "device_cancelled", "device_failed")


def _valid_voice_epoch(key, value):
    return type(value) is int and (0 if key == "audio_epoch" else 1) <= value < 2**64


def _cold_proof(value):
    proof = {key: value.get(key) for key in COLD_PROOF_FIELDS}
    if (proof["audio_epoch_semantics"] != AUDIO_EPOCH_SEMANTICS or
            proof["cold_idle_supported"] is not True or type(proof["audio_epoch"]) is not int or
            proof["audio_epoch"] != 0 or not isinstance(proof["voice_context_version"], str) or
            not re.fullmatch(r"[a-f0-9]{64}", proof["voice_context_version"])):
        raise ValueError("Invalid cold-idle capture proof")
    return proof


def _validate_capture_context(value):
    if (any(not _valid_voice_epoch(key, value.get(key)) for key in VOICE_EPOCHS) or
            not isinstance(value.get("voice_context_version"), str) or
            not re.fullmatch(r"[a-f0-9]{64}", value["voice_context_version"])):
        raise ValueError("Invalid voice capture context")
    # Existing positive-epoch contexts remain valid. A partial or incorrect
    # new proof never implies support, even when the observed epoch is positive.
    if value["audio_epoch"] == 0 or any(key in value for key in ("audio_epoch_semantics", "cold_idle_supported")):
        if value.get("audio_epoch_semantics") != AUDIO_EPOCH_SEMANTICS or value.get("cold_idle_supported") is not True:
            raise ValueError("Unsupported capture fence semantics")


def _speech_parameter_record(params, context):
    _validate_capture_context(context)
    record = parameter_record(params)
    if context["audio_epoch"] == 0:
        record.update(version=2, context_proof=_cold_proof(context))
    return record


def speech_ids(scope, action_id, text_sha256):
    raw = "\n".join(("ls26_speech_v1", *(scope[k] for k in SCOPES), action_id, text_sha256))
    digest = hashlib.sha256(raw.encode("utf-8")).hexdigest()
    return {key + "_id": "ls26_voice_" + key + "_" + digest for key in ("run", "output", "delivery")}


def validate_speech_record(record, body, scope, previous=None):
    """Pure persisted/remote receipt validation, also used by offline migration."""
    status, speech = record.get("status"), record.get("speech")
    if (any(not _valid_voice_epoch(key, record.get(key)) or record[key] != body[key] for key in VOICE_EPOCHS) or
            type(record.get("connection_epoch")) is not int or record["connection_epoch"] != body["connection_epoch"]):
        raise ValueError
    if status not in {"accepted", "device_started", "completed", "cancelled", "failed", "unknown"}:
        raise ValueError
    for key in ("not_dispatched", "device_received", "execution_started", "execution_completed"):
        if key not in record or (record[key] is not None and type(record[key]) is not bool):
            raise ValueError
    if type(record.get("dispatch_intent_recorded")) is not bool:
        raise ValueError
    if speech is None and status == "failed" and record["not_dispatched"] is True:
        if record["device_received"] is True or record["execution_started"] is True or record["execution_completed"] is True:
            raise ValueError
        return
    if not isinstance(speech, dict) or set(speech) != set(SPEECH_IMMUTABLE + SPEECH_PROGRESS):
        raise ValueError
    if (speech["owner"] != "impo" or speech["text_sha256"] != body["text_sha256"] or
            any(speech.get(key) != expected for key, expected in speech_ids(scope, body["action_id"], body["text_sha256"]).items()) or
            type(speech["playback_generation"]) is not int or not 1 <= speech["playback_generation"] < 2**64 or
            any(not _valid_voice_epoch(key, speech[key]) or speech[key] != body[key] for key in VOICE_EPOCHS) or
            any(speech[key] is not None and type(speech[key]) is not bool for key in SPEECH_PROGRESS)):
        raise ValueError
    if isinstance(previous, dict) and isinstance(previous.get("speech"), dict):
        if any(previous["speech"].get(key) != speech[key] for key in SPEECH_IMMUTABLE):
            raise ValueError
    if status in {"accepted", "device_started", "completed", "cancelled"}:
        if record["dispatch_intent_recorded"] is not True or record["not_dispatched"] is not False:
            raise ValueError
    if status == "accepted" and (record["device_received"] is True or record["execution_started"] is True or
                                  any(speech[k] is True for k in ("device_started", "device_completed", "device_cancelled", "device_failed"))):
        raise ValueError
    if status == "device_started" and (record["execution_started"] is not True or speech["device_started"] is not True):
        raise ValueError
    if status == "completed":
        if (record["execution_completed"] is not True or speech["device_completed"] is not True or
                record.get("completion_scope") != "device_playback_completed"):
            raise ValueError
    elif record["execution_completed"] is True or speech["device_completed"] is True:
        raise ValueError
    if status == "cancelled":
        if speech["device_cancelled"] is not True:
            raise ValueError
    elif speech["device_cancelled"] is True:
        raise ValueError
    if speech["device_failed"] is True and status != "failed":
        raise ValueError
    if status != "completed" and record.get("completion_scope") == "device_playback_completed":
        raise ValueError


def _unique_json(pairs):
    value = {}
    for key, item in pairs:
        if key in value:
            raise ValueError("Duplicate JSON key")
        value[key] = item
    return value


def _decode_json(raw):
    return json.loads(raw, object_pairs_hook=_unique_json)


def saved_parameters(command, value):
    """Read old volume parameters or the versioned speech/hash envelope."""
    if command == "speaker.say" and isinstance(value, dict) and type(value.get("version")) is int and value["version"] == 2:
        if set(value) != {"version", "parameters", "text_sha256", "text_characters", "text_utf8_bytes", "context_proof"}:
            raise ValueError("Invalid saved cold-idle parameters")
        proof = value["context_proof"]
        if not isinstance(proof, dict) or set(proof) != COLD_PROOF_FIELDS:
            raise ValueError("Invalid saved capture proof")
        _cold_proof(proof)
        value = {key: item for key, item in value.items() if key != "context_proof"}
        value["version"] = 1
    params = original_parameters(value) if command == "speaker.say" else value
    validate(command, params)
    return params


def body_fields(row):
    return VOICE_BODY_FIELDS if row["phase"] == VOICE_PHASE else BODY_FIELDS


class _NetworkFailure(Exception):
    def __init__(self, reason, *, http_status=None, not_dispatched=None,
                 current_request_not_dispatched=None, dispatch_scope=None, prior_operation_may_have_executed=None,
                 gateway_error=None, voice_context_diagnostic=None):
        self.reason, self.http_status, self.not_dispatched = reason, http_status, not_dispatched
        self.current_request_not_dispatched = current_request_not_dispatched
        self.dispatch_scope = dispatch_scope
        self.prior_operation_may_have_executed = prior_operation_may_have_executed
        self.gateway_error = gateway_error
        self.voice_context_diagnostic = voice_context_diagnostic


def _timestamp(value):
    if not isinstance(value, str):
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        return parsed.timestamp() if parsed.tzinfo is not None else None
    except (ValueError, OverflowError):
        return None


def _number(value, minimum, maximum, name):
    if (isinstance(value, bool) or not isinstance(value, (int, float)) or
            not math.isfinite(value) or not minimum <= value <= maximum):
        raise DeviceError("invalid_config", name + " is outside its supported range")
    return value


def operation_ids(source_node_id, invoke_id, phase):
    project = "impo-request-" + hashlib.sha256((source_node_id + "\0" + invoke_id).encode()).hexdigest()[:48]
    return project, "impo-action-" + hashlib.sha256((project + "\0" + phase).encode()).hexdigest()[:48]


def validate_saved_row(row):
    """Pure validator for the unchanged 19-column ledger, with no I/O.

    Migration and container startup call this same validator. A prepared row
    remains ambiguous and eligible only for original-ID lookup, never replay.
    """
    for key in ("action_id", "request_id", "invoke_id", *SCOPES):
        identifier(row[key])
    parameters = _decode_json(row["parameters_json"])
    params = saved_parameters(row["command"], parameters)
    body, result = _decode_json(row["body_json"]), _decode_json(row["result_json"])
    project, action = operation_ids(row["source_node_id"], row["invoke_id"], row["phase"])
    if (not isinstance(body, dict) or set(body) != set(body_fields(row)) or not isinstance(result, dict) or
            row["request_id"] != project or row["action_id"] != action or
            hashlib.sha256(row["body_json"].encode()).hexdigest() != row["body_sha256"] or
            any(body.get(key) != row[key] for key in ("request_id", "action_id", "invoke_id", "source_node_id")) or
            _timestamp(body.get("deadline_at")) is None or type(body.get("connection_epoch")) is not int or
            not 1 <= body["connection_epoch"] < 2**64):
        raise ValueError
    identifier(body["session_id"])
    catalog = body["catalog_version"]
    if not isinstance(catalog, str) or len(catalog) > 256 or any(ord(c) < 32 for c in catalog):
        raise ValueError
    phase = row["phase"]
    if row["command"] == "speaker.say" and phase == VOICE_PHASE:
        if (not isinstance(body["voice_context_version"], str) or
                not re.fullmatch(r"[a-f0-9]{64}", body["voice_context_version"]) or
                any(not _valid_voice_epoch(k, body[k]) for k in VOICE_EPOCHS) or
                body["text_sha256"] != text_facts(params["text"])["text_sha256"]):
            raise ValueError
        if body["audio_epoch"] == 0:
            if (parameters["version"] != 2 or parameters["context_proof"] != _cold_proof({
                    "audio_epoch_semantics": AUDIO_EPOCH_SEMANTICS, "cold_idle_supported": True,
                    "audio_epoch": body["audio_epoch"], "voice_context_version": body["voice_context_version"]})):
                raise ValueError
        elif parameters["version"] != 1:
            raise ValueError
        tool, arguments = "speaker.say", params
        statuses = {"prepared", "accepted", "device_started", "completed", "cancelled", "failed", "unknown"}
    elif row["command"] == "device.health" and phase == "health_volume":
        tool, arguments = VOLUME_READ, {"fields": ["volume"]}
        statuses = {"prepared", "unknown", "device_received", "completed", "failed", "offline", "expired", "unsupported"}
    elif row["command"] == "speaker.set_volume" and params["volume"] >= 10 and phase in {"set_volume", "volume_readback"}:
        tool, arguments = ((VOLUME_WRITE, {"intent": "set", "value": str(params["volume"]), "unit": "百分比"})
                           if phase == "set_volume" else (VOLUME_READ, {"fields": ["volume"]}))
        statuses = {"prepared", "unknown", "device_received", "completed", "failed", "offline", "expired", "unsupported"}
    else:
        raise ValueError
    if (body["tool_name"] != tool or body["arguments"] != arguments or row["status"] not in statuses or
            (phase != VOICE_PHASE and not catalog)):
        raise ValueError
    if result:
        if (any(result.get(k) != row[k] for k in SCOPES) or
                any(result.get(k) != body[k] for k in body_fields(row)) or result.get("status") != row["status"]):
            raise ValueError
        if phase == VOICE_PHASE:
            validate_speech_record(result, body, {key: row[key] for key in SCOPES})
    return params, body, result


class LifeLikeNetworkProvider:
    commands = {"device.health", "speaker.set_volume"}

    def __init__(self, config, physical_device_id):
        self.device_id = identifier(physical_device_id, "physical_device_id")
        self.owner_ref = identifier(config.get("owner_ref"), "owner_ref")
        # The existing physical/chip mapping is preserved. Canonical cloud IDs
        # must be filled from a verified Registry mapping, never chip fallback.
        self.scope = {key: identifier(config.get(key), key) for key in SCOPES}
        if type(config.get("writes_enabled", False)) is not bool:
            raise DeviceError("invalid_config", "writes_enabled must be an explicit boolean")
        self.writes_enabled = config.get("writes_enabled", False)
        self.commands = set(type(self).commands) if self.writes_enabled else {"device.health"}
        if type(config.get("voice_enabled", False)) is not bool:
            raise DeviceError("invalid_config", "voice_enabled must be an explicit boolean")
        self.voice_enabled = config.get("voice_enabled", False)
        self.voice_handshake = None  # configured intent is never proof of a usable voice path
        self.token_env = config.get("token_env", "REPLACE_WITH_PRIVATE_CREDENTIAL")
        if not isinstance(self.token_env, str) or not re.fullmatch(r"[A-Z][A-Z0-9_]{0,63}", self.token_env):
            raise DeviceError("invalid_config", "Invalid network credential environment name")
        if "debug_token_env" in config or config.get("development_control"):
            raise DeviceError("invalid_config", "Network integration cannot use development controls")
        base = config.get("base_url", "")
        try:
            parsed = urllib.parse.urlsplit(base)
            port = parsed.port
            if not parsed.hostname or (port is not None and not 1 <= port <= 65535):
                raise ValueError
            try:
                local = ipaddress.ip_address(parsed.hostname).is_loopback
            except ValueError:
                local = parsed.hostname == "localhost"
            if (parsed.username or parsed.password or parsed.path not in {"", "/"} or
                    parsed.query or parsed.fragment or any(c.isspace() for c in base) or
                    not (parsed.scheme == "https" or (parsed.scheme == "http" and local))):
                raise ValueError
        except (TypeError, ValueError):
            raise DeviceError("invalid_config", "Use a verified HTTPS Gateway origin; HTTP is only for loopback tests") from None
        self.base = base.rstrip("/")
        self.max_age = _number(config.get("status_max_age_seconds", 90), 1, 3600, "status_max_age_seconds")
        self.timeout = _number(config.get("request_timeout_seconds", 8), .05, 10, "request_timeout_seconds")
        self.recovery_timeout = _number(config.get("recovery_timeout_seconds", 2), .05, 10, "recovery_timeout_seconds")
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}) if local else
                                                urllib.request.ProxyHandler(), NoRedirect())
        self.path = Path(config.get("provider_state_path", ""))
        if not config.get("provider_state_path") or self.path.is_symlink():
            raise DeviceError("invalid_config", "An independent private provider_state_path is required")
        self.path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        fd = os.open(self.path, os.O_WRONLY | os.O_CREAT | getattr(os, "O_NOFOLLOW", 0), 0o600)
        os.close(fd)
        os.chmod(self.path, 0o600)
        with self._db() as db:
            db.execute("""CREATE TABLE IF NOT EXISTS network_operations (
                action_id TEXT PRIMARY KEY, request_id TEXT NOT NULL, invoke_id TEXT NOT NULL,
                phase TEXT NOT NULL, owner_ref TEXT NOT NULL, physical_device_id TEXT NOT NULL,
                source_node_id TEXT NOT NULL, user_id TEXT NOT NULL, tenant_id TEXT NOT NULL,
                product_id TEXT NOT NULL, device_id TEXT NOT NULL, robot_device_id TEXT NOT NULL,
                command TEXT NOT NULL, parameters_json TEXT NOT NULL, body_json TEXT NOT NULL, body_sha256 TEXT NOT NULL,
                status TEXT NOT NULL, result_json TEXT NOT NULL, updated_at REAL NOT NULL,
                UNIQUE(invoke_id, phase))""")
            columns = {row[1] for row in db.execute("PRAGMA table_info(network_operations)")}
            if "body_sha256" not in columns:
                raise DeviceError("operation_store_schema_mismatch", "Preserve this operation store and reconcile its schema explicitly")

    @contextmanager
    def _db(self):
        db = sqlite3.connect(str(self.path), timeout=5)
        db.row_factory = sqlite3.Row
        try:
            with db:
                yield db
        finally:
            db.close()

    @staticmethod
    def _json(value):
        return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":"), allow_nan=False)

    @staticmethod
    def _catalog(value):
        if not isinstance(value, str) or not 1 <= len(value) <= 256 or any(ord(c) < 32 for c in value):
            raise ValueError
        return value

    def _find(self, invoke_id, phase, command, params):
        with self._db() as db:
            rows = db.execute("SELECT * FROM network_operations WHERE invoke_id=?", (invoke_id,)).fetchall()
        for row in rows:
            self._validate_row(row)
            same_parameters = (saved_parameters(row["command"], _decode_json(row["parameters_json"])) == params
                               if command == "speaker.say" else row["parameters_json"] == self._json(params))
            if (row["command"] != command or not same_parameters or
                    row["owner_ref"] != self.owner_ref or row["physical_device_id"] != self.device_id or
                    any(row[key] != self.scope[key] for key in SCOPES)):
                raise DeviceError("request_conflict", "Saved operation belongs to different scope, command or parameters")
        return next((dict(row) for row in rows if row["phase"] == phase), None)

    def _ids(self, invoke_id, phase):
        return operation_ids(self.scope["source_node_id"], invoke_id, phase)

    def _validate_row(self, row):
        try:
            _, body, _ = validate_saved_row(row)
            if (row["owner_ref"] != self.owner_ref or row["physical_device_id"] != self.device_id or
                    any(row[key] != self.scope[key] for key in SCOPES)):
                raise ValueError
        except (ValueError, TypeError, KeyError, IndexError):
            raise DeviceError("operation_record_conflict", "Saved operation scope, digest or immutable request is invalid") from None
        return body

    def _prepare(self, invoke_id, phase, command, params, context, deadline, tool, arguments):
        parameters = _speech_parameter_record(params, context) if command == "speaker.say" else params
        project_request, action = self._ids(invoke_id, phase)
        body = {"request_id": project_request, "invoke_id": invoke_id, "source_node_id": self.scope["source_node_id"],
                "action_id": action, "session_id": context["session_id"],
                "connection_epoch": context["connection_epoch"], "catalog_version": context["catalog_version"],
                "deadline_at": utc(deadline), "tool_name": tool, "arguments": arguments}
        if phase == VOICE_PHASE:
            body.update({key: context[key] for key in ("voice_context_version", *VOICE_EPOCHS)})
            body["text_sha256"] = text_facts(params["text"])["text_sha256"]
        with self._db() as db:
            db.execute("BEGIN IMMEDIATE")
            existing = db.execute("SELECT body_json FROM network_operations WHERE action_id=?", (action,)).fetchone()
            if existing:
                raise DeviceError("request_conflict", "Operation is already prepared; recover it instead of dispatching again")
            serialized = self._json(body)
            db.execute("INSERT INTO network_operations VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
                       (action, project_request, invoke_id, phase, self.owner_ref, self.device_id,
                        *(self.scope[key] for key in ("source_node_id", "user_id", "tenant_id", "product_id", "device_id", "robot_device_id")), command,
                        self._json(parameters),
                        serialized, hashlib.sha256(serialized.encode()).hexdigest(), "prepared", "{}", time.time()))
        return self._find(invoke_id, phase, command, params)

    def _store(self, row, record):
        with self._db() as db:
            db.execute("UPDATE network_operations SET status=?,result_json=?,updated_at=? WHERE action_id=?",
                       (record["status"], self._json(record), time.time(), row["action_id"]))

    def _http(self, method, suffix, deadline, body=None, *, voice=False):
        remaining = deadline - time.time()
        if remaining <= 0:
            raise _NetworkFailure("deadline_expired", not_dispatched=True)
        token = os.environ.get(self.token_env, "")
        if not token or any(ord(c) < 32 for c in token):
            raise _NetworkFailure("credential_missing", not_dispatched=True)
        req = urllib.request.Request(self.base + (VOICE_PREFIX if voice else PREFIX) + suffix, method=method,
                                     data=self._json(body).encode() if body is not None else None,
                                     headers={"Authorization": "Bearer " + token, "Accept": "application/json",
                                              "Content-Type": "application/json"})
        try:
            with self.opener.open(req, timeout=min(remaining, self.timeout)) as response:
                maximum = 65536 if voice else 1024 * 1024
                if voice and (response.status not in ({200, 202} if method == "POST" else {200}) or
                              response.headers.get_content_type() != "application/json"):
                    raise _NetworkFailure("invalid_voice_http_response")
                raw = response.read(maximum + 1)
                if len(raw) > maximum:
                    raise _NetworkFailure("response_too_large")
                value = _decode_json(raw)
                if not isinstance(value, dict):
                    raise _NetworkFailure("invalid_response")
                return value
        except urllib.error.HTTPError as error:
            status = error.code
            try:
                raw = error.read(65537)
                value = _decode_json(raw) if len(raw) <= 65536 else {}
            except (OSError, ValueError):
                value = {}
            finally:
                error.close()
            code = value.get("error") if isinstance(value, dict) else None
            if not isinstance(code, str) or not re.fullmatch(r"[a-z][a-z0-9_]{0,79}", code):
                code = {401: "unauthorized", 403: "forbidden", 404: "not_found"}.get(status, "service_http_error")
            # The Gateway's error flag only describes this HTTP request. It
            # cannot prove a prior operation under the same stable ID did not
            # execute. Only a correlated operation record can establish that.
            prior = value.get("prior_operation_may_have_executed") if isinstance(value, dict) else None
            raise _NetworkFailure(code, http_status=status,
                                  current_request_not_dispatched=True if isinstance(value, dict) and value.get("not_dispatched") is True else None,
                                  dispatch_scope="this_http_request" if isinstance(value, dict) and value.get("dispatch_scope") == "this_http_request" else None,
                                  prior_operation_may_have_executed=prior if type(prior) is bool else None) from None
        except (urllib.error.URLError, OSError, ValueError):
            raise _NetworkFailure("transport_or_invalid_response") from None

    def _context(self, deadline, required_tools):
        value = self._http("GET", "/context", deadline)
        if any(value.get(key) != self.scope[key] for key in SCOPES):
            raise _NetworkFailure("scope_mismatch", not_dispatched=True)
        if type(value.get("online")) is not bool:
            raise _NetworkFailure("invalid_online_state", not_dispatched=True)
        if value["online"] is False:
            raise _NetworkFailure("device_offline", not_dispatched=True)
        try:
            identifier(value.get("session_id"), "session_id")
        except DeviceError:
            raise _NetworkFailure("invalid_session_id", not_dispatched=True) from None
        try:
            self._catalog(value.get("catalog_version"))
        except ValueError:
            raise _NetworkFailure("invalid_catalog_version", not_dispatched=True) from None
        epoch = value.get("connection_epoch")
        if isinstance(epoch, bool) or not isinstance(epoch, int) or not 1 <= epoch < 2**64:
            raise _NetworkFailure("invalid_connection_epoch", not_dispatched=True)
        for field in ("last_seen_at", "observed_at", "catalog_observed_at"):
            observed = _timestamp(value.get(field))
            if observed is None or not 0 <= time.time() - observed <= self.max_age:
                raise _NetworkFailure("stale_" + field, not_dispatched=True)
        tools = value.get("tools")
        if not isinstance(tools, list) or any(sum(isinstance(t, dict) and t.get("name") == name for t in tools) != 1
                                              for name in required_tools):
            raise _NetworkFailure("unsupported_tool", not_dispatched=True)
        return value

    def _check_voice_context(self, value):
        if any(value.get(key) != self.scope[key] for key in SCOPES):
            raise _NetworkFailure("scope_mismatch", not_dispatched=True)
        if value.get("online") is not True:
            raise _NetworkFailure("device_offline", not_dispatched=True)
        try:
            identifier(value.get("session_id"), "session_id")
            _validate_capture_context(value)
            if (type(value.get("connection_epoch")) is not int or not 1 <= value["connection_epoch"] < 2**64 or
                    not isinstance(value.get("voice_context_version"), str) or
                    not re.fullmatch(r"[a-f0-9]{64}", value["voice_context_version"]) or
                    not isinstance(value.get("catalog_version"), str) or len(value["catalog_version"]) > 256 or
                    any(ord(c) < 32 for c in value["catalog_version"])):
                raise ValueError
        except (ValueError, TypeError, DeviceError):
            raise _NetworkFailure("invalid_voice_context", not_dispatched=True) from None
        for field, max_age in (("last_seen_at", self.max_age), ("observed_at", min(self.max_age, 5))):
            observed = _timestamp(value.get(field))
            if observed is None or not 0 <= time.time() - observed <= max_age:
                raise _NetworkFailure("stale_" + field, not_dispatched=True)
        capabilities = value.get("capabilities")
        if (value.get("voice_enabled") is not True or value.get("say_supported") is not True or
                not isinstance(capabilities, dict) or
                any(capabilities.get(key) is not True for key in VOICE_CAPABILITIES) or
                type(capabilities.get("playback_feedback_control")) is not bool or
                value.get("max_text_runes") != 80 or type(value.get("max_text_runes")) is not int or
                value.get("max_text_bytes") != 320 or type(value.get("max_text_bytes")) is not int or
                value.get("max_deadline_seconds") != 20 or type(value.get("max_deadline_seconds")) is not int):
            raise _NetworkFailure("unsupported_voice_contract", not_dispatched=True)
        if type(value.get("busy")) is not bool:
            raise _NetworkFailure("invalid_voice_context", not_dispatched=True)
        if value["busy"]:
            raise _NetworkFailure("voice_busy", not_dispatched=True)
        return value

    def _voice_context(self, deadline):
        if not self.voice_enabled:
            raise _NetworkFailure("voice_disabled", not_dispatched=True)
        value = self._http("GET", "/context", deadline, voice=True)
        try:
            return self._check_voice_context(value)
        except _NetworkFailure as error:
            # This projection explains the refusal; it never changes admission,
            # creates an ActionID, or permits another attempt. Raw context and
            # account scope must not be copied into diagnostic evidence.
            error.voice_context_diagnostic = self._voice_context_diagnostic(value)
            raise

    def _voice_context_diagnostic(self, value):
        if not isinstance(value, dict) or any(value.get(key) != self.scope[key] for key in SCOPES):
            return None
        times = {key: _timestamp(value.get(key)) for key in ("observed_at", "last_seen_at")}
        now = time.time()
        if any(stamp is None or not 0 <= now - stamp <= (min(self.max_age, 5) if key == "observed_at" else self.max_age)
               for key, stamp in times.items()):
            return None
        result = {"source": "fresh_protected_voice_context", **{key: utc(stamp) for key, stamp in times.items()}}
        for key in ("online", "voice_enabled", "say_supported", "busy", "cold_idle_supported"):
            if type(value.get(key)) is bool:
                result[key] = value[key]
        session = value.get("session_id")
        if isinstance(session, str) and re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", session) and session not in {".", ".."}:
            result["session_id"] = session
        for key in ("connection_epoch", *VOICE_EPOCHS):
            if type(value.get(key)) is int and 0 <= value[key] < 2**64:
                result[key] = value[key]
        if value.get("audio_epoch_semantics") == AUDIO_EPOCH_SEMANTICS:
            result["audio_epoch_semantics"] = AUDIO_EPOCH_SEMANTICS
        version = value.get("voice_context_version")
        if isinstance(version, str) and re.fullmatch(r"[a-f0-9]{64}", version):
            result["voice_context_version"] = version
        reason = value.get("say_unavailable_reason")
        if isinstance(reason, str) and reason in VOICE_UNAVAILABLE_REASONS:
            result["say_unavailable_reason"] = reason
        capabilities = value.get("capabilities")
        if isinstance(capabilities, dict):
            result["capabilities"] = {key: capabilities[key] for key in sorted(VOICE_CAPABILITIES | {"playback_feedback_control"})
                                      if type(capabilities.get(key)) is bool}
        readiness = value.get("readiness")
        if isinstance(readiness, dict):
            safe = {key: readiness[key] for key in ("capture_active", "audio_awaiting", "audio_started",
                                                   "standalone_admissible", "external_standalone", "debug_voice_blocked", "quiet_voice_blocked")
                    if type(readiness.get(key)) is bool}
            for key in ("canonical_audio_epoch", "retired_audio_epoch"):
                if type(readiness.get(key)) is int and -(2**63) <= readiness[key] < 2**63:
                    safe[key] = readiness[key]
            for key in ("external_input_fence", "control_epoch", "media_epoch"):
                if type(readiness.get(key)) is int and 0 <= readiness[key] < 2**64:
                    safe[key] = readiness[key]
            for key, allowed in (("session_state", {"INACTIVE", "ACTIVE", "ENDING", "ENDED", "UNKNOWN"}),
                                 ("control_state", {"DOWN", "CONNECTING", "UP", "UNKNOWN"}),
                                 ("media_state", {"DOWN", "CONNECTING", "UP", "UNKNOWN"})):
                if isinstance(readiness.get(key), str) and readiness[key] in allowed:
                    safe[key] = readiness[key]
            result["readiness"] = safe
        return result

    def verify_voice_capability(self, deadline):
        """Read only the protected current handshake; never register or speak."""
        self.commands.discard("speaker.say")
        self.voice_handshake = None
        try:
            self.voice_handshake = self._voice_context(deadline)
        except _NetworkFailure as error:
            raise DeviceError("unsupported", "A current protected speech handshake is required: " + error.reason) from None
        self.commands.add("speaker.say")
        return {"voice_context_version": self.voice_handshake["voice_context_version"],
                "observed_at": self.voice_handshake["observed_at"], "speech_capability_verified": True}

    def speech_capability_ready(self):
        if not self.voice_enabled or self.voice_handshake is None:
            return False
        try:
            self._check_voice_context(self.voice_handshake)
            return True
        except _NetworkFailure:
            return False

    def _operation(self, response, row):
        record = response.get("operation")
        body = _decode_json(row["body_json"])
        if not isinstance(record, dict) or any(record.get(key) != self.scope[key] for key in SCOPES):
            raise _NetworkFailure("operation_scope_mismatch")
        if any(record.get(key) != body[key] for key in body_fields(row)):
            raise _NetworkFailure("operation_correlation_mismatch")
        if row["phase"] == VOICE_PHASE:
            return self._voice_operation(record, row, body)
        status = record.get("status")
        if status == "device_received":
            if body["tool_name"] != VOLUME_WRITE or record.get("device_received") is not True:
                raise _NetworkFailure("invalid_device_receipt")
        elif status == "completed":
            volume = record.get("reported_volume")
            if (body["tool_name"] != VOLUME_READ or record.get("device_received") is not True or
                    record.get("execution_completed") is not True or record.get("completion_scope") != "device_volume_read" or
                    isinstance(volume, bool) or not isinstance(volume, int) or not 0 <= volume <= 100):
                raise _NetworkFailure("invalid_device_volume_read")
        elif status not in {"unknown", "failed", "offline", "expired", "unsupported"}:
            raise _NetworkFailure("invalid_operation_status")
        self._store(row, record)
        return record

    def _voice_operation(self, record, row, body):
        try:
            validate_speech_record(record, body, self.scope, _decode_json(row["result_json"]))
        except (ValueError, TypeError, KeyError):
            raise _NetworkFailure("invalid_speech_receipt") from None
        self._store(row, record)
        return record

    def _lookup(self, row, deadline=None):
        # Read-only recovery has a separate finite budget; it never extends the
        # immutable effect deadline or resubmits an old operation body.
        self._validate_row(row)
        response = self._http("GET", "/operations/" + urllib.parse.quote(row["action_id"], safe=""),
                              time.time() + self.recovery_timeout if deadline is None else deadline,
                              voice=row["phase"] == VOICE_PHASE)
        return self._operation(response, row)

    def _submit(self, row, deadline):
        body = _decode_json(row["body_json"])
        # Once this point is entered, transport ambiguity means unknown until
        # the exact operation record proves its result. There is only one POST.
        try:
            response = self._http("POST", "/operations", deadline, body, voice=row["phase"] == VOICE_PHASE)
            return self._operation(response, row)
        except _NetworkFailure as error:
            if error.not_dispatched is True:
                raise
            try:
                return self._lookup(row)
            except _NetworkFailure:
                raise _NetworkFailure("dispatch_outcome_unknown", http_status=error.http_status,
                                      current_request_not_dispatched=error.current_request_not_dispatched,
                                      dispatch_scope=error.dispatch_scope,
                                      prior_operation_may_have_executed=error.prior_operation_may_have_executed,
                                      gateway_error=error.reason) from None

    @staticmethod
    def _state(reason):
        if reason == "device_offline":
            return "offline"
        if reason == "deadline_expired":
            return "expired"
        if reason in {"unsupported_tool", "unsupported_voice_contract", "voice_disabled"}:
            return "unsupported"
        return "failed"

    def _evidence(self, request_id):
        return {"source": "lifelike_network_gateway", "physical_device_id": self.device_id,
                **self.scope, "invoke_id": request_id, "request_id": request_id,
                "queried_at": utc(), "not_retried": True, "usb_fallback_used": False,
                "device_received": None, "execution_started": None, "execution_completed": None,
                "audible_effect": "not_observed", "hardware_gain_observed": False}

    @staticmethod
    def _error_evidence(error):
        result = {"reason": error.reason, "http_status": error.http_status,
                "gateway_error": error.gateway_error,
                "current_http_request_not_dispatched": error.current_request_not_dispatched,
                "dispatch_scope": error.dispatch_scope,
                "prior_operation_may_have_executed": error.prior_operation_may_have_executed}
        if error.voice_context_diagnostic is not None:
            result["voice_context_diagnostic"] = error.voice_context_diagnostic
        return result

    def _result(self, record, evidence):
        if record["tool_name"] == "speaker.say":
            return self._voice_result(record, evidence)
        evidence.update(project_request_id=record["request_id"], gateway_action_id=record["action_id"],
                        session_id=record["session_id"], connection_epoch=record["connection_epoch"],
                        catalog_version=record["catalog_version"], deadline_at=record["deadline_at"],
                        gateway_status=record["status"], device_received=record.get("device_received"),
                        not_dispatched=record.get("not_dispatched"),
                        dispatch_intent_recorded=record.get("dispatch_intent_recorded"))
        if record.get("reason"):
            reason = record["reason"]
            evidence["reason"] = reason if isinstance(reason, str) and re.fullmatch(r"[a-z0-9_]{1,80}", reason) else "gateway_operation_failed"
        if record["status"] == "completed":
            evidence.update(volume=record["reported_volume"], volume_source="device_mcp_reply",
                            volume_read_recorded_at=record.get("updated_at"),
                            volume_time_semantics="gateway_record_update_not_device_sample", execution_completed=True,
                            completion_scope="read_only_device_volume_query")
        state = record["status"]
        if state == "failed" and record.get("not_dispatched") is True:
            state = self._state(record.get("reason"))
        return state, evidence

    def _voice_result(self, record, evidence):
        speech = record.get("speech") or {}
        evidence.update(project_request_id=record["request_id"], gateway_action_id=record["action_id"],
                        session_id=record["session_id"], connection_epoch=record["connection_epoch"],
                        catalog_version=record["catalog_version"], deadline_at=record["deadline_at"],
                        gateway_status=record["status"], text_sha256=record["text_sha256"],
                        device_received=record.get("device_received"), execution_started=record.get("execution_started"),
                        execution_completed=True if record["status"] == "completed" else record.get("execution_completed"),
                        not_dispatched=record.get("not_dispatched"),
                        dispatch_intent_recorded=record.get("dispatch_intent_recorded"),
                        service_accepted=record.get("dispatch_intent_recorded") is True,
                        completion_scope=record.get("completion_scope"),
                        gateway_record_updated_at=record.get("updated_at"),
                        receipt_scope="exact_gateway_delivery_session_epochs_and_playback_generation",
                        **{key: speech.get(key) for key in SPEECH_IMMUTABLE if key not in {"owner", "text_sha256"}},
                        **{key: speech.get(key) for key in SPEECH_PROGRESS})
        if record.get("reason"):
            reason = record["reason"]
            evidence["reason"] = reason if isinstance(reason, str) and re.fullmatch(r"[a-z0-9_]{1,80}", reason) else "gateway_speech_failed"
        state = {"accepted": "submitted", "device_started": "started", "cancelled": "failed"}.get(record["status"], record["status"])
        if record["status"] == "cancelled":
            evidence["reason"] = "device_playback_cancelled"
        return state, evidence

    def query_operation(self, request_id, deadline):
        """Read original remote records; never dispatch, retry, or change IDs.

        request_id is the original Impo invoke/local journal request ID. This
        does not overwrite the Controller journal or imply a new observation
        of the physical device. Returned volume evidence retains the original
        read operation's server record time.
        """
        identifier(request_id, "invoke_id")
        if isinstance(deadline, bool) or not isinstance(deadline, (int, float)) or not math.isfinite(deadline):
            raise DeviceError("invalid_parameters", "A finite query deadline is required")
        with self._db() as db:
            rows = [dict(row) for row in db.execute("SELECT * FROM network_operations WHERE invoke_id=?", (request_id,))]
        if not rows:
            raise DeviceError("operation_not_found", "No original network operation is recorded for this request")
        for row in rows:
            self._validate_row(row)
        primary = next((row for row in rows if row["phase"] in {"set_volume", "health_volume", VOICE_PHASE}), None)
        if primary is None or sum(row["phase"] in {"set_volume", "health_volume", VOICE_PHASE} for row in rows) != 1:
            raise DeviceError("operation_record_conflict", "Original primary operation is ambiguous")
        evidence = dict(self._evidence(request_id), recovered_original_operation=True, read_only_result_query=True,
                        project_request_id=primary["request_id"], gateway_action_id=primary["action_id"],
                        operation_body_sha256=primary["body_sha256"], not_dispatched=None)
        if primary["phase"] == VOICE_PHASE:
            params = saved_parameters(primary["command"], _decode_json(primary["parameters_json"]))
            evidence.update(text_facts(params["text"]))
        if deadline <= time.time():
            return "expired", dict(evidence, reason="query_deadline_expired", query_sent=False)
        try:
            record = self._lookup(primary, deadline)
            if primary["phase"] == "set_volume" and record["status"] == "device_received":
                readback = next((row for row in rows if row["phase"] == "volume_readback"), None)
                if readback is not None:
                    return self._finish_volume(record, self._lookup(readback, deadline), evidence,
                                               json.loads(primary["parameters_json"])["volume"])
                evidence["independent_readback"] = "not_recorded"
            return self._result(record, evidence)
        except _NetworkFailure as error:
            return "unknown", dict(evidence, **self._error_evidence(error), not_dispatched=None)

    def execute(self, command, params, *, request_id, deadline):
        if command not in self.commands:
            raise DeviceError("unsupported", "Network provider does not enable this capability")
        validate(command, params)
        identifier(request_id, "invoke_id")
        if isinstance(deadline, bool) or not isinstance(deadline, (int, float)) or not math.isfinite(deadline):
            raise DeviceError("invalid_parameters", "A finite deadline is required")
        if command == "speaker.say":
            return self._execute_say(params, request_id, deadline)
        if command == "speaker.set_volume" and params["volume"] < 10:
            raise DeviceError("invalid_parameters", "Verified network volume range is 10 through 100")
        evidence = self._evidence(request_id)
        phase = "set_volume" if command == "speaker.set_volume" else "health_volume"
        previous = self._find(request_id, phase, command, params)
        if previous:
            evidence.update(project_request_id=previous["request_id"], gateway_action_id=previous["action_id"],
                            recovered_original_operation=True, not_dispatched=None)
            try:
                record = self._lookup(previous)
                if command == "speaker.set_volume" and record["status"] == "device_received":
                    readback = self._find(request_id, "volume_readback", command, params)
                    if readback:
                        return self._finish_volume(record, self._lookup(readback), evidence, params["volume"])
                    evidence["independent_readback"] = "not_recorded"
                return self._result(record, evidence)
            except _NetworkFailure as error:
                return "unknown", dict(evidence, **self._error_evidence(error), not_dispatched=None)
        if deadline <= time.time():
            return "expired", dict(evidence, reason="deadline_expired", not_dispatched=True)
        deadline = min(deadline, time.time() + 29)
        tools = {VOLUME_READ, VOLUME_WRITE} if command == "speaker.set_volume" else {VOLUME_READ}
        try:
            context = self._context(deadline, tools)
        except _NetworkFailure as error:
            return self._state(error.reason), dict(evidence, **self._error_evidence(error),
                                                  not_dispatched=True, physical_online=False if error.reason == "device_offline" else None)
        evidence.update(physical_online=True, last_seen_at=context["last_seen_at"], context_queried_at=context["observed_at"],
                        catalog_observed_at=context["catalog_observed_at"], catalog_fresh=True,
                        session_id=context["session_id"], connection_epoch=context["connection_epoch"],
                        catalog_version=context["catalog_version"], status_fresh=True)
        row = self._prepare(request_id, phase, command, params, context, deadline,
                            VOLUME_WRITE if command == "speaker.set_volume" else VOLUME_READ,
                            {"intent": "set", "value": str(params["volume"]), "unit": "百分比"}
                            if command == "speaker.set_volume" else {"fields": ["volume"]})
        evidence.update(project_request_id=row["request_id"], gateway_action_id=row["action_id"])
        try:
            record = self._submit(row, deadline)
            if command == "device.health" or record["status"] != "device_received":
                return self._result(record, evidence)
            self._result(record, evidence)
            # Independent actual getter, following a second current-context
            # validation. Never read a replacement session after reconnect.
            current = self._context(deadline, {VOLUME_READ})
            if any(current[key] != context[key] for key in ("session_id", "connection_epoch", "catalog_version")):
                raise _NetworkFailure("readback_session_or_catalog_changed")
            readback = self._prepare(request_id, "volume_readback", command, params, context, deadline,
                                     VOLUME_READ, {"fields": ["volume"]})
            return self._finish_volume(record, self._submit(readback, deadline), evidence, params["volume"])
        except _NetworkFailure as error:
            state = self._state(error.reason) if error.not_dispatched is True and evidence.get("device_received") is not True else "unknown"
            return state, dict(evidence, **self._error_evidence(error),
                               not_dispatched=error.not_dispatched if evidence.get("device_received") is not True else False)

    def _execute_say(self, params, request_id, deadline):
        evidence = dict(self._evidence(request_id), **text_facts(params["text"]),
                        operation_kind="literal_device_speech", physical_effect_semantics="at_most_one_submission_not_exactly_once")
        previous = self._find(request_id, VOICE_PHASE, "speaker.say", params)
        if previous is not None:
            return self._recover_say(previous, evidence)
        if deadline <= time.time():
            return "expired", dict(evidence, reason="deadline_expired", not_dispatched=True)
        deadline = min(deadline, time.time() + 20)
        try:
            context = self._voice_context(deadline)
        except _NetworkFailure as error:
            return self._state(error.reason), dict(evidence, **self._error_evidence(error), not_dispatched=True)
        evidence.update(voice_context_version=context["voice_context_version"],
                        context_queried_at=context["observed_at"], last_seen_at=context["last_seen_at"],
                        physical_online=True, speech_capability_verified=True)
        try:
            row = self._prepare(request_id, VOICE_PHASE, "speaker.say", params, context, deadline, "speaker.say", params)
        except DeviceError as error:
            # Another process may have reserved this exact ID after our GET.
            # Resolve the immutable original; never turn that race into a POST.
            if error.code != "request_conflict":
                raise
            previous = self._find(request_id, VOICE_PHASE, "speaker.say", params)
            if previous is None:
                raise
            return self._recover_say(previous, evidence)
        evidence.update(project_request_id=row["request_id"], gateway_action_id=row["action_id"],
                        operation_body_sha256=row["body_sha256"])
        try:
            return self._result(self._submit(row, deadline), evidence)
        except _NetworkFailure as error:
            state = self._state(error.reason) if error.not_dispatched is True else "unknown"
            return state, dict(evidence, **self._error_evidence(error), not_dispatched=error.not_dispatched)

    def _recover_say(self, row, evidence):
        evidence.update(project_request_id=row["request_id"], gateway_action_id=row["action_id"],
                        operation_body_sha256=row["body_sha256"], recovered_original_operation=True,
                        read_only_result_query=True, not_dispatched=None)
        try:
            return self._result(self._lookup(row), evidence)
        except _NetworkFailure as error:
            return "unknown", dict(evidence, **self._error_evidence(error), not_dispatched=None)

    def _finish_volume(self, setter, readback, evidence, requested):
        _, evidence = self._result(setter, evidence)
        evidence.update(requested_volume=requested, readback_action_id=readback["action_id"],
                        independent_readback=readback["status"], execution_completed=None)
        if readback["status"] != "completed":
            return "unknown", dict(evidence, reason="independent_volume_readback_unconfirmed")
        evidence.update(stored_volume=readback["reported_volume"], volume_source="device_mcp_reply",
                        volume_read_recorded_at=readback.get("updated_at"),
                        volume_time_semantics="gateway_record_update_not_device_sample",
                        completion_scope="device_set_ack_and_independent_volume_readback")
        if readback["reported_volume"] != requested:
            return "unknown", dict(evidence, reason="volume_readback_mismatch")
        return "device_received", evidence

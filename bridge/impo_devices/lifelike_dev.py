"""Opt-in loopback diagnostic control of an existing development gateway.

This is not a public/production LifeLike control API. It uses the verified
dev_v2 da182d6e debug contract. The caller must journal request_id before
calling execute: the gateway debug endpoint generates its own action ID and
cannot deduplicate a second HTTP submission using our request_id.
"""
from __future__ import annotations

from datetime import datetime
import ipaddress
import json
import math
import os
import re
import time
import urllib.error
from urllib.parse import quote, urlsplit
import urllib.request

from .core import DeviceError, identifier, validate
from .lifelike import LifeLikeProvider, NoRedirect


class _PreflightError(Exception):
    def __init__(self, reason, *, http_status=None):
        self.reason, self.http_status = reason, http_status


class LifeLikeDevProvider(LifeLikeProvider):
    commands = {"device.health", "speaker.set_volume", "speaker.stop"}

    def __init__(self, config, physical_device_id):
        if config.get("development_control") is not True:
            raise DeviceError("invalid_config", "Development control requires explicit opt-in")
        base = config.get("base_url", "")
        if not isinstance(base, str) or any(c.isspace() for c in base):
            raise DeviceError("invalid_config", "Invalid development gateway origin")
        try:
            origin = urlsplit(base)
            host = origin.hostname
            if origin.port is not None and not 1 <= origin.port <= 65535:
                raise ValueError("Invalid port")
            local = host == "localhost" or ipaddress.ip_address(host).is_loopback
        except (ValueError, TypeError):
            local = False
        if not local:
            raise DeviceError("invalid_config", "Development controls require a loopback gateway")
        super().__init__(config, physical_device_id)
        # A loopback control origin must also bypass ambient outbound proxies.
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
        self.device_id = identifier(physical_device_id, "physical_device_id")
        self.tenant_id = identifier(config.get("tenant_id"), "tenant_id")
        self.product_id = identifier(config.get("product_id"), "product_id")
        self.debug_token_env = config.get("debug_token_env", "IMPO_LIFELIKE_DEBUG_TOKEN")
        if (not isinstance(self.debug_token_env, str) or
                not re.fullmatch(r"[A-Z][A-Z0-9_]{0,63}", self.debug_token_env) or
                self.debug_token_env == self.token_env):
            raise DeviceError("invalid_config", "Use a separate debug credential environment name")
        self.max_age = self._number(config.get("status_max_age_seconds", 90), 1, 3600,
                                    "status_max_age_seconds")
        self.timeout = self._number(config.get("request_timeout_seconds", 8), .05, 10,
                                   "request_timeout_seconds")
        self.base = base.rstrip("/")

    @staticmethod
    def _number(value, low, high, name):
        if (isinstance(value, bool) or not isinstance(value, (float, int)) or
                not math.isfinite(value) or not low <= value <= high):
            raise DeviceError("invalid_config", name + " is outside its allowed range")
        return value

    def execute(self, command, params, *, request_id, deadline):
        if command not in self.commands:
            raise DeviceError("unsupported", "This provider has no verified implementation for this command")
        validate(command, params)
        identifier(request_id, "request_id")
        if isinstance(deadline, bool) or not isinstance(deadline, (float, int)) or not math.isfinite(deadline):
            raise DeviceError("invalid_parameters", "A finite deadline is required")
        if command == "device.health":
            return super().execute(command, params, request_id=request_id, deadline=deadline)
        evidence = {"request_id": request_id, "physical_device_id": self.device_id,
                    "development_only": True, "not_retried": True,
                    "device_received": None, "execution_started": None,
                    "execution_completed": None}
        if command == "speaker.set_volume" and params["volume"] < 10:
            return "failed", dict(evidence, reason="volume_below_verified_minimum", not_dispatched=True,
                                  minimum_volume=10)
        # One bounded operation covers all preflight reads and the single effect POST.
        deadline = min(deadline, time.time() + 30)
        tool, arguments = (("ls.set_volume", {"intent": "set", "value": str(params["volume"]), "unit": "百分比"})
                           if command == "speaker.set_volume" else
                           ("ls.playback_control", {"intent": "STOP"}))
        try:
            internal = self._credential(self.token_env)
            debug = self._credential(self.debug_token_env)
            session = self._runtime_status(internal, deadline)
            twin = self._http("GET", "/debug/twin/" + quote(self.tenant_id, safe="") + "/" +
                              quote(self.device_id, safe=""), debug, "X-Debug-Token", deadline)
            self._identity(twin, session, tenant=True)
            if twin.get("connection_status") != "online" or not self._fresh(twin.get("last_seen_at")):
                raise _PreflightError("stale_or_offline_twin")
            preflight = self._http("POST", "/debug/mcp/call", debug, "X-Debug-Token", deadline,
                                   {"session_id": session, "tool_name": tool, "arguments": {}, "execute": False})
            catalog = self._catalog(preflight.get("capabilities"), session, tool)
            # Re-read immediately before dispatch; never redirect to a replacement session.
            if self._runtime_status(internal, deadline) != session:
                raise _PreflightError("session_changed")
            if deadline <= time.time():
                raise _PreflightError("deadline_expired")
        except _PreflightError as error:
            details = dict(evidence, reason=error.reason, not_dispatched=True)
            if error.http_status is not None:
                details["http_status"] = error.http_status
            return "failed", details
        evidence.update(session_id=session, product_id=self.product_id, catalog_version=catalog,
                        tool_name=tool)
        try:
            reply = self._http("POST", "/debug/mcp/call", debug, "X-Debug-Token", deadline,
                               {"session_id": session, "tool_name": tool, "arguments": arguments, "execute": True})
            returned_catalog = self._catalog(reply.get("capabilities"), session, tool)
            result = reply.get("result")
            self._identity(result, session)
            if (returned_catalog != catalog or result.get("catalog_version") != catalog or
                    result.get("status") != "ack_success" or result.get("error_code") or
                    not self._timestamp(result.get("completed_at"))):
                raise _PreflightError("uncorrelated_device_ack")
            try:
                action_id = identifier(result.get("action_id"), "gateway_action_id")
            except DeviceError:
                raise _PreflightError("uncorrelated_device_ack") from None
            payload = result.get("result")
            payload = payload.get("mcp") if isinstance(payload, dict) else None
            if (not isinstance(payload, dict) or payload.get("tool") != tool or
                    payload.get("isError") not in (None, False)):
                raise _PreflightError("uncorrelated_device_ack")
            if command == "speaker.set_volume":
                content = payload.get("content")
                if not isinstance(content, list) or len(content) != 1 or not isinstance(content[0], dict):
                    raise _PreflightError("invalid_volume_receipt")
                match = re.fullmatch(r"已设置音量为([0-9]{1,3})%", str(content[0].get("text", "")))
                if content[0].get("type") != "text" or not match or not 0 <= int(match.group(1)) <= 100:
                    raise _PreflightError("invalid_volume_receipt")
                evidence["reported_volume"] = int(match.group(1))
            elif payload.get("content") != "执行成功":
                raise _PreflightError("invalid_stop_receipt")
            evidence.update(device_received=True, gateway_action_id=action_id,
                            acknowledged_at=result["completed_at"], gateway_status="ack_success",
                            completion_scope="device_tool_ack_only", not_dispatched=False)
            return "device_received", evidence
        except _PreflightError as error:
            if error.reason == "deadline_expired":
                return "failed", dict(evidence, reason=error.reason, not_dispatched=True)
            details = dict(evidence, reason=error.reason, not_dispatched=None)
            if error.http_status is not None:
                details["http_status"] = error.http_status
            return "unknown", details

    @staticmethod
    def _credential(env):
        value = os.environ.get(env, "")
        if not value or "\n" in value or "\r" in value:
            raise _PreflightError("service_credential_missing")
        return value

    def _runtime_status(self, token, deadline):
        data = self._http("GET", "/internal/consumer/v1/devices/" + quote(self.device_id, safe="") +
                          "/runtime-status", token, "X-Internal-Token", deadline)
        if data.get("device_id") != self.device_id or data.get("source") != "device-gateway-runtime":
            raise _PreflightError("runtime_identity_mismatch")
        if (data.get("online") is not True or data.get("connection_status") != "online" or
                not self._fresh(data.get("last_seen_at"))):
            raise _PreflightError("stale_or_offline_runtime_status")
        try:
            return identifier(data.get("session_id"), "session_id")
        except DeviceError:
            raise _PreflightError("invalid_session") from None

    def _identity(self, data, session, *, tenant=False):
        if (not isinstance(data, dict) or data.get("device_id") != self.device_id or
                data.get("product_id") != self.product_id or data.get("session_id") != session or
                (tenant and data.get("tenant_id") != self.tenant_id)):
            raise _PreflightError("device_session_identity_mismatch")

    def _catalog(self, data, session, tool):
        self._identity(data, session)
        if not self._fresh(data.get("observed_at")):
            raise _PreflightError("stale_capability_catalog")
        tools = data.get("tools")
        if not isinstance(tools, list) or sum(isinstance(t, dict) and t.get("name") == tool for t in tools) != 1:
            raise _PreflightError("device_tool_not_supported")
        catalog = data.get("catalog_version")
        if not isinstance(catalog, str) or not catalog or len(catalog) > 256:
            raise _PreflightError("invalid_capability_catalog")
        return catalog

    @staticmethod
    def _timestamp(value):
        if not isinstance(value, str):
            return None
        try:
            parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
            return parsed.timestamp() if parsed.tzinfo is not None else None
        except (ValueError, OverflowError):
            return None

    def _fresh(self, value):
        observed = self._timestamp(value)
        return observed is not None and 0 <= time.time() - observed <= self.max_age

    def _http(self, method, path, token, header, deadline, payload=None):
        remaining = deadline - time.time()
        if remaining <= 0:
            raise _PreflightError("deadline_expired")
        body = json.dumps(payload, ensure_ascii=False, allow_nan=False).encode() if payload is not None else None
        request = urllib.request.Request(self.base + path, data=body, method=method,
                                         headers={header: token, "Accept": "application/json",
                                                  "Content-Type": "application/json"})
        try:
            with self.opener.open(request, timeout=min(self.timeout, remaining)) as response:
                raw = response.read(65537)
                if len(raw) > 65536:
                    raise _PreflightError("service_response_too_large")
                data = json.loads(raw)
                if not isinstance(data, dict):
                    raise _PreflightError("invalid_service_response")
                return data
        except urllib.error.HTTPError as error:
            # Do not expose a private response body, origin or credential.
            status = error.code
            error.close()
            raise _PreflightError("service_http_error", http_status=status) from None
        except (urllib.error.URLError, OSError, ValueError):
            raise _PreflightError("service_transport_or_invalid_response") from None

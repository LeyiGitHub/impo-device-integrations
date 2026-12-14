"""Read-only adapter for the existing LifeLike gateway runtime-status contract.

Source: device-gateway da182d6e, internal/httpapi/device_runtime_status.go
and server.go. This deliberately registers no unverified control endpoint.
"""
from __future__ import annotations

from datetime import datetime, timezone
import ipaddress
import json
import os
import re
import time
import urllib.error
from urllib.parse import quote, urlsplit
import urllib.request

from .core import DeviceError, utc


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None  # never forward a credential to a different endpoint


class LifeLikeProvider:
    commands = {"device.health"}

    def __init__(self, config, physical_device_id):
        self.config = config
        self.device_id = physical_device_id
        parts = urlsplit(config.get("base_url", ""))
        if not parts.hostname or parts.username or parts.password or parts.query or parts.fragment or parts.path not in ("", "/"):
            raise DeviceError("invalid_config", "LifeLike base_url must be a service origin")
        if parts.scheme != "https":
            try:
                local = ipaddress.ip_address(parts.hostname).is_loopback
            except ValueError:
                local = parts.hostname == "localhost"
            if parts.scheme != "http" or not local:
                raise DeviceError("invalid_config", "Use HTTPS, or a loopback HTTP port-forward")
        env_name = config.get("token_env", "IMPO_LIFELIKE_TOKEN")
        if not isinstance(env_name, str) or not re.fullmatch(r"[A-Z][A-Z0-9_]{0,63}", env_name):
            raise DeviceError("invalid_config", "Invalid LifeLike token environment name")
        self.token_env = env_name
        self.opener = urllib.request.build_opener(NoRedirect())

    def execute(self, command, params, *, request_id, deadline):
        if command not in self.commands or params:
            raise DeviceError("unsupported", "Only read-only device.health is verified for this provider")
        if deadline <= time.time():
            return "failed", {"reason": "deadline_expired", "execution_completed": False}
        token = os.environ.get(self.token_env, "")
        if not token or "\n" in token or "\r" in token:
            raise DeviceError("not_configured", "LifeLike internal service credential is missing")
        endpoint = self.config["base_url"].rstrip("/") + "/internal/consumer/v1/devices/" + quote(self.device_id, safe="") + "/runtime-status"
        req = urllib.request.Request(endpoint, headers={"X-Internal-Token": token, "Accept": "application/json"})
        try:
            with self.opener.open(req, timeout=min(10, max(.01, deadline-time.time()))) as response:
                raw = response.read(65537)
                if len(raw) > 65536:
                    raise DeviceError("invalid_result", "Runtime status exceeded its size limit")
                data = json.loads(raw)
        except urllib.error.HTTPError as error:
            reason = {401: "service_auth_rejected", 403: "service_auth_rejected", 404: "device_or_route_unavailable"}.get(error.code, "service_http_error")
            return "failed", {"service_reachable": True, "http_status": error.code, "reason": reason,
                              "physical_online": None, "execution_completed": False}
        except (urllib.error.URLError, OSError, ValueError):
            return "failed", {"service_reachable": False, "physical_online": None,
                              "reason": "transport_tls_or_invalid_response", "execution_completed": False}
        if not isinstance(data, dict) or data.get("device_id") != self.device_id or type(data.get("online")) is not bool:
            raise DeviceError("invalid_result", "Runtime response does not match configured physical device")
        last_seen = data.get("last_seen_at")
        age = None
        if isinstance(last_seen, str):
            try:
                observed = datetime.fromisoformat(last_seen.replace("Z", "+00:00"))
                if observed.tzinfo is not None:
                    age = time.time() - observed.timestamp()
            except ValueError:
                pass
        max_age = self.config.get("status_max_age_seconds", 90)
        if isinstance(max_age, bool) or not isinstance(max_age, (float, int)) or not 1 <= max_age <= 3600:
            raise DeviceError("invalid_config", "status_max_age_seconds must be 1 to 3600")
        fresh = age is not None and 0 <= age <= max_age
        return "completed", {"execution_completed": True, "operation_kind": "read_only_status_query",
                             "service_reachable": True, "source": "device-gateway-runtime",
                             "physical_online": data["online"] if fresh else None,
                             "reported_online": data["online"], "connection_status": data.get("connection_status"),
                             "last_seen_at": last_seen, "status_fresh": fresh, "queried_at": utc(),
                             "status_age_seconds": age, "supported_commands": sorted(self.commands)}

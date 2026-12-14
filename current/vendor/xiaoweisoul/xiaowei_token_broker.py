#!/usr/bin/env python3
"""Small device-authenticated broker. Run behind HTTPS or supply TLS cert/key.

Platform Access Keys stay in this process; the device receives only a short-lived
ws_session_token. App and soul routing are server-owned and cannot be overridden
by a device request. This reference service does not manage production enrollment.
"""
from __future__ import annotations

import hmac
import json
import os
import re
import ssl
import uuid
from dataclasses import dataclass
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import HTTPError
from urllib.request import Request, urlopen


@dataclass(frozen=True)
class Config:
    key_id: str
    key_secret: str
    app_id: str
    soul_id: str
    devices: dict[str, str]
    api_url: str = "https://api.xiaoweisoul.vip/api/open/v1/ws-session-tokens"

    @classmethod
    def from_env(cls) -> "Config":
        value = cls(
            os.environ["XIAOWEI_ACCESS_KEY_ID"],
            os.environ["XIAOWEI_ACCESS_KEY_SECRET"],
            os.environ["XIAOWEI_INTEGRATION_APP_ID"],
            os.environ["XIAOWEI_SOUL_ID"],
            json.loads(os.environ["XIAOWEI_DEVICE_TOKENS_JSON"]),
        )
        if not all((value.key_id, value.key_secret, value.app_id, value.soul_id)):
            raise ValueError("Broker configuration is incomplete")
        if not isinstance(value.devices, dict) or not value.devices:
            raise ValueError("At least one enrolled device is required")
        for device, credential in value.devices.items():
            if not isinstance(device, str) or not 1 <= len(device) <= 100:
                raise ValueError("Invalid enrolled device id")
            if (not isinstance(credential, str) or len(credential) < 32 or
                    any(ord(ch) < 33 or ord(ch) >= 127 for ch in credential)):
                raise ValueError("Device credentials must contain at least 32 characters")
        return value


class BrokerError(Exception):
    def __init__(self, status: int):
        self.status = status


def issue_token(config: Config, device_id: str, opener=urlopen) -> dict:
    # Identity and role selection belong exclusively to the server config.
    body = json.dumps({"integration_app_id": config.app_id, "soul_id": config.soul_id,
                       "trace_id": str(uuid.uuid4())}).encode()
    request = Request(config.api_url, data=body, method="POST", headers={
        "X-Access-Key-Id": config.key_id,
        "X-Access-Key-Secret": config.key_secret,
        "Content-Type": "application/json",
    })
    try:
        with opener(request, timeout=10) as response:
            raw = response.read(16385)
        if len(raw) > 16384:
            raise ValueError("Oversize token response")
        result = json.loads(raw)
        data = result["data"]
        token, expires = data["ws_session_token"], data["expires_at"]
        if result.get("code") != 0 or not isinstance(token, str) or not 1 <= len(token) < 2048:
            raise ValueError("Invalid token response")
        if not isinstance(expires, str):
            raise ValueError("Invalid expiry")
        if any(ord(ch) < 33 or ord(ch) >= 127 for ch in token):
            raise ValueError("Invalid token")
        # Python 3.9 accepts only 3/6 fractional digits; the platform returns
        # RFC3339 nanoseconds. Truncate only for the local lifetime check and
        # forward the original timestamp unchanged to the device.
        match = re.fullmatch(r"(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])", expires)
        if not match:
            raise ValueError("Invalid expiry")
        fraction = "." + match[2][:6].ljust(6, "0") if match[2] else ""
        offset = "+00:00" if match[3] == "Z" else match[3]
        expiry = datetime.fromisoformat(match[1] + fraction + offset)
        if expiry.tzinfo is None or (expiry - datetime.now(timezone.utc)).total_seconds() <= 60:
            raise ValueError("Unusable token expiry")
        # Forward only the two protocol fields. Never reflect upstream headers,
        # metadata or error bodies, which may contain private diagnostics.
        return {"code": 0, "message": "ok", "data": {
            "ws_session_token": token, "expires_at": expires,
        }}
    except HTTPError as error:
        status = error.code if error.code in (400, 401, 403, 429, 500, 502, 503, 504) else 502
        raise BrokerError(status) from None
    except (ValueError, KeyError, TypeError, OSError):
        raise BrokerError(502) from None


def handler_for(config: Config, issuer=issue_token):
    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *_args):
            # BaseHTTPRequestHandler normally logs request paths. No request
            # header, credential, token, or arbitrary path is logged here.
            pass

        def send_json(self, status, value):
            raw = json.dumps(value, separators=(",", ":")).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.send_header("Cache-Control", "no-store")
            self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(raw)
            self.close_connection = True

        def do_POST(self):
            self.connection.settimeout(5)
            if self.path != "/v1/device/session-token":
                return self.send_json(404, {"code": 404, "message": "Not found"})
            ids = self.headers.get_all("Device-Id", [])
            auth = self.headers.get_all("Authorization", [])
            if len(ids) != 1 or len(auth) != 1 or not auth[0].startswith("Bearer "):
                return self.send_json(401, {"code": 401, "message": "Device authentication required"})
            expected = config.devices.get(ids[0])
            if (expected is None or not auth[0][7:].isascii() or
                    not hmac.compare_digest(auth[0][7:], expected)):
                return self.send_json(403, {"code": 403, "message": "Device not authorized"})
            if self.headers.get("Transfer-Encoding") or self.headers.get_all("Content-Length", []) != ["2"]:
                return self.send_json(400, {"code": 400, "message": "Expected an empty JSON object"})
            if self.rfile.read(2) != b"{}":
                return self.send_json(400, {"code": 400, "message": "Expected an empty JSON object"})
            try:
                result = issuer(config, ids[0])
                return self.send_json(200, result)
            except BrokerError as error:
                return self.send_json(error.status, {"code": error.status, "message": "Token issuance unavailable"})

        def do_GET(self):
            return self.send_json(405, {"code": 405, "message": "Use POST"})

    return Handler


def main():
    config = Config.from_env()
    host = os.environ.get("XIAOWEI_BROKER_HOST", "127.0.0.1")
    cert, key = os.environ.get("XIAOWEI_BROKER_CERT_FILE"), os.environ.get("XIAOWEI_BROKER_KEY_FILE")
    if host not in ("127.0.0.1", "::1", "localhost") and not (cert and key):
        raise SystemExit("A non-loopback listener requires TLS certificate and key")
    server = ThreadingHTTPServer((host, int(os.environ.get("XIAOWEI_BROKER_PORT", "8765"))), handler_for(config))
    if cert and key:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        context.load_cert_chain(cert, key)
        server.socket = context.wrap_socket(server.socket, server_side=True)
    print("Xiaowei token broker ready; fixed app/soul routing; request logging disabled", flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()

"""Pair this box's optional official Xiaoling MCP connector, without changing firmware.

Protocol reference: LISTENAI/ha-mcp-for-xiaoling, tree b1eeae0a3df54e1d370a54289f7b45c027c5a20c.
This only prepares connector credentials. It never starts audio, registers tools,
changes native device binding, or starts a second device conversation socket.
"""
from __future__ import annotations

import argparse
import getpass
import json
from pathlib import Path
import re
import sys
import time
import urllib.error
import urllib.request
import uuid

from .authorize import save_private
from .runtime import process_lock

ORIGINS = {
    "production": "https://api.listenai.com",
    "staging": "https://staging-api.listenai.com",
}
VERSION = 1


class PairingError(ValueError):
    pass


def private_read(path):
    path = Path(path)
    if path.is_symlink() or path.stat().st_mode & 0o077:
        raise PairingError("private_file_required")
    value = json.loads(path.read_text())
    if not isinstance(value, dict):
        raise PairingError("invalid_private_state")
    return value


def request_exchange(origin, payload):
    if origin not in ORIGINS.values():
        raise PairingError("official_origin_required")

    class NoRedirect(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, *_args, **_kwargs):
            return None

    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    request = urllib.request.Request(
        origin + "/external/mcp/auth/exchange",
        data=json.dumps(payload).encode(), method="POST",
        headers={"Content-Type": "application/json", "User-Agent": "Impo-Xiaoling/0.1.0",
                 "X-Connector-Type": "impo"},
    )
    try:
        response = opener.open(request, timeout=15)
    except urllib.error.HTTPError as error:
        response = error
    with response:
        raw = response.read(16385)
        if len(raw) > 16384:
            raise PairingError("oversized_exchange_response")
        try:
            value = json.loads(raw)
        except ValueError:
            raise PairingError("invalid_exchange_response") from None
        if not isinstance(value, dict):
            raise PairingError("invalid_exchange_response")
        if response.status not in {200, 201} or value.get("code") not in {None, "SUCCESS"}:
            code = value.get("code")
            if not isinstance(code, str) or not re.fullmatch(r"MCP_[A-Z_]{1,64}", code):
                code = "exchange_not_confirmed"
            raise PairingError(code)
        return value


def pair(directory, environment, pairing_code, *, exchange=request_exchange):
    """Consume a code once, keeping uncertain issuance and independent identity."""
    directory = Path(directory)
    if directory.is_symlink() or directory.stat().st_mode & 0o077:
        raise PairingError("private_state_directory_required")
    if environment not in ORIGINS:
        raise PairingError("explicit_official_environment_required")
    if (not isinstance(pairing_code, str) or not 1 <= len(pairing_code) <= 128
            or any(ord(c) < 33 or ord(c) > 126 for c in pairing_code)):
        raise PairingError("invalid_pairing_code")
    stable = private_read(directory / "identity.json")
    native = private_read(directory / "native-identity.json")
    if native.get("device_id") != stable.get("physical_device_id"):
        raise PairingError("physical_identity_mismatch")
    destination = directory / "xiaoling-connector.json"
    intent = directory / "xiaoling-exchange-intent.json"
    with process_lock(directory / "xiaoling-pairing"):
        if destination.exists() or destination.is_symlink():
            raise PairingError("existing_connector_preserved")
        if intent.exists() or intent.is_symlink():
            raise PairingError("previous_exchange_requires_reconciliation")
        instance = str(uuid.uuid4())
        expected = {"physical_device_id": stable["physical_device_id"],
                    "product_id": native["product_id"], "origin": ORIGINS[environment],
                    "connector_instance_id": instance, "protocol_version": VERSION}
        save_private(intent, {**expected, "state": "issuance_unknown", "attempted_at": time.time()})
        result = exchange(expected["origin"], {"pairing_code": pairing_code,
                          "connector_instance_id": instance, "protocol_version": VERSION})
        data = result.get("data", result)
        if not isinstance(data, dict):
            raise PairingError("invalid_exchange_response")
        required = ("device_id", "product_id", "binding_id", "connector_id", "api_token")
        if any(not isinstance(data.get(k), str) or not data[k] or len(data[k]) > 8192 for k in required):
            raise PairingError("missing_connector_identity")
        if (data["device_id"].casefold() != expected["physical_device_id"].casefold()
                or data["product_id"] != expected["product_id"]):
            save_private(directory / "xiaoling-exchange-quarantine.json", data)
            raise PairingError("paired_device_mismatch_no_activation")
        save_private(destination, {**expected, **{k: data[k] for k in required},
                                   "manifest_version": 0, "tools_activated": False})
        save_private(intent, {**expected, "state": "paired", "confirmed_at": time.time()})
    return {"paired": True, "device_id": data["device_id"],
            "connector_id": data["connector_id"], "tools_activated": False}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state-dir", required=True)
    parser.add_argument("--environment", required=True, choices=ORIGINS)
    args = parser.parse_args()
    try:
        if not sys.stdin.isatty():
            raise PairingError("interactive_terminal_required")
        code = getpass.getpass("小聆 AI 个人 MCP 配对码（输入不回显）: ").strip()
        print(json.dumps(pair(args.state_dir, args.environment, code), ensure_ascii=False))
        return 0
    except Exception as error:
        # Neither HTTP bodies nor supplied codes enter terminal output.
        print(str(error) if isinstance(error, PairingError) else type(error).__name__)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())

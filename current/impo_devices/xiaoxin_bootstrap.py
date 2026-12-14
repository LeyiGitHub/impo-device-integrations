"""OTA configuration relay for an original A02 application with a URL patch.

Native mode returns the original media endpoint. IMPO mode uses a separate
gateway. Mode changes take effect on the next device bootstrap/restart.
This service never serves a firmware image and pins automatic update versions.
"""
from __future__ import annotations

import argparse
import asyncio
import copy
import hmac
import json
from pathlib import Path
import secrets
import ssl
from datetime import datetime, timezone
from urllib.parse import urlsplit

from .authorize import save_private
from .xiaoxin_service import private_json

UPSTREAM_OTA = "https://databerrypi.com/xiaozhi/ota"
LIMIT = 20480
PREFIX = "/impo-xiaoxin"


def public_origin(value):
    p = urlsplit(value)
    try:
        port = p.port
        value.encode("ascii")
    except (ValueError, UnicodeError):
        raise ValueError("invalid_public_origin") from None
    if (any(ord(c) <= 32 or ord(c) > 126 for c in value) or
            p.scheme != "https" or not p.hostname or p.username or p.password or
            p.query or p.fragment or p.path not in ("", "/") or port not in (None, 443)):
        raise ValueError("public_origin_requires_HTTPS_port_443")
    return value.rstrip("/")


def initialize(directory, origin):
    directory = Path(directory)
    if directory.exists() and (directory.is_symlink() or any(directory.iterdir())):
        raise ValueError("use_a_new_bootstrap_directory")
    origin = public_origin(origin)
    boot, media = secrets.token_urlsafe(24), secrets.token_urlsafe(32)
    endpoints = {"ota_url": origin + PREFIX + "/" + boot,
                 "media_url": "wss://" + urlsplit(origin).netloc + PREFIX + "/media/" + media}
    if len(endpoints["ota_url"]) > 125 or len(endpoints["media_url"]) > 125:
        raise ValueError("endpoint_exceeds_firmware_126_byte_field")
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    directory.chmod(0o700)
    save_private(directory / "bootstrap.json", {"origin": origin, "boot_token": boot, "media_token": media})
    save_private(directory / "endpoints.json", endpoints)
    save_private(directory / "mode.json", {"mode": "native"})
    return {"state": "native_default", "private_endpoints_saved": True}


def response_for_mode(upstream, *, version, mode, media_url, allow_legacy_ws=False):
    if mode not in {"native", "impo"}:
        raise ValueError("unknown_mode")
    if (not isinstance(version, str) or not 1 <= len(version) <= 31 or
            not version.isascii() or any(c <= " " for c in version)):
        raise ValueError("invalid_current_version")
    if not isinstance(upstream, dict) or not isinstance(upstream.get("websocket"), dict):
        raise ValueError("invalid_upstream_OTA")
    native = upstream["websocket"].get("url", "")
    if not isinstance(native, str) or urlsplit(native).scheme not in {"ws", "wss"} or not urlsplit(native).hostname:
        raise ValueError("invalid_native_media_endpoint")
    result = copy.deepcopy(upstream)
    if mode == "impo":
        permitted = {"wss", "ws"} if allow_legacy_ws else {"wss"}
        if urlsplit(media_url).scheme not in permitted or not urlsplit(media_url).hostname:
            raise ValueError("invalid_IMPO_media_endpoint")
        result["websocket"] = {"url": media_url}
    # A01 checks versions before URL; empty version/URL could start an update.
    # Pin to the exact version the original application sent in this request.
    for key in list(result):
        if key.startswith("firmware"):
            del result[key]
    result["firmware"] = {"version": version, "url": "https://no-update.invalid/"}
    if len(json.dumps(result, ensure_ascii=False).encode()) > LIMIT:
        raise ValueError("upstream_response_too_large")
    return result


class Bootstrap:
    def __init__(self, directory, *, media_state=None, media_port=8769, fetch=None):
        self.directory = Path(directory)
        import os
        if (self.directory.is_symlink() or not self.directory.is_dir() or
                self.directory.stat().st_uid != os.getuid() or self.directory.stat().st_mode & 0o077):
            raise ValueError("private_bootstrap_directory_required")
        self.config = private_json(self.directory / "bootstrap.json")
        self.endpoints = private_json(self.directory / "endpoints.json")
        public_origin(self.config["origin"])
        if len(self.config["boot_token"]) < 32 or len(self.config["media_token"]) < 32:
            raise ValueError("invalid_bootstrap_capability")
        pin = self.config.get("upstream_certificate_sha256")
        if pin is not None:
            import re
            if not isinstance(pin, str) or not re.fullmatch("[0-9a-f]{64}", pin):
                raise ValueError("invalid_explicit_upstream_certificate_pin")
        self.media_state = Path(media_state) if media_state else None
        self.media_port = int(media_port)
        if not 1 <= self.media_port <= 65535:
            raise ValueError("invalid_media_port")
        self.fetch = fetch
        self.bind_lock = asyncio.Lock()
        self.media_busy = False

    def device(self):
        path = self.directory / "observed-device.json"
        return private_json(path)["device_id"] if path.exists() else None

    def mode(self):
        value = private_json(self.directory / "mode.json")["mode"]
        if value not in {"native", "impo"}:
            raise ValueError("unknown_mode")
        return value

    def media_credentials(self, device_id):
        if not self.media_state:
            raise ValueError("IMPO_gateway_not_configured")
        scope = private_json(self.media_state / "xiaoxin-scope.json")
        if scope.get("scope") != "xiaoxin-ec800m-v1" or scope.get("device_id") != device_id:
            raise ValueError("IMPO_device_scope_mismatch")
        return {"Device-Id": device_id,
                "Authorization": "Bearer " + private_json(self.media_state / "media-token.json")["token"]}

    async def ota(self, request):
        from aiohttp import web, ClientSession, ClientTimeout, Fingerprint
        if (request.query_string or not hmac.compare_digest(request.match_info["token"], self.config["boot_token"])):
            raise web.HTTPNotFound()
        if len(request.headers.getall("Device-Id", [])) != 1:
            raise web.HTTPUnauthorized(text="device_required")
        device = request.headers["Device-Id"]
        if not device.isascii() or not 1 <= len(device) <= 80 or any(ord(c) <= 32 for c in device):
            raise web.HTTPUnauthorized(text="invalid_device")
        try:
            body = await request.json()
            if body["board"]["mac"] != device or body["application"]["name"] != "xiaozhi":
                raise ValueError()
            version = body["application"]["version"]
            if not isinstance(version, str) or not 1 <= len(version) <= 31:
                raise ValueError()
        except (ValueError, KeyError, TypeError):
            raise web.HTTPBadRequest(text="invalid_bootstrap_body") from None
        async with self.bind_lock:
            expected = self.device()
            if expected is not None and expected != device:
                raise web.HTTPUnauthorized(text="different_device")
            # Possession of the per-image 192-bit URL authenticates first boot.
            # Never copy an IMEI/MAC from another gadget's identity.
            if expected is None:
                save_private(self.directory / "observed-device.json", {"device_id": device,
                    "source": "authenticated_original_firmware_bootstrap", "physical_voice_verified": False})
        try:
            mode = self.mode()
            if mode == "impo":
                self.media_credentials(device)
            headers = {key: request.headers[key] for key in ("Device-Id", "Client-Id", "User-Agent")
                       if key in request.headers}
            if self.fetch:
                upstream = await self.fetch(body, headers)
            else:
                async with ClientSession(timeout=ClientTimeout(total=15)) as client:
                    # A configured SHA256 pin is an explicit compatibility
                    # policy for this one legacy host, whose cert may be expired.
                    # Rotation fails closed. No global TLS verification switch.
                    pin = self.config.get("upstream_certificate_sha256")
                    policy = Fingerprint(bytes.fromhex(pin)) if pin else True
                    async with client.post(UPSTREAM_OTA, json=body, headers=headers,
                                           allow_redirects=False, ssl=policy) as response:
                        if response.status != 200:
                            raise ValueError("upstream_OTA_unavailable")
                        raw = await response.content.read(LIMIT + 1)
                        if len(raw) > LIMIT:
                            raise ValueError("upstream_OTA_too_large")
                        upstream = json.loads(raw)
            result = response_for_mode(upstream, version=version, mode=mode,
                                       media_url=self.endpoints["media_url"],
                                       allow_legacy_ws=self.config.get("allow_legacy_cellular_ws") is True)
            save_private(self.directory / "native-upstream.json", {
                "websocket": upstream["websocket"], "device_id": device,
                "source": "authenticated_original_firmware_bootstrap"})
            save_private(self.directory / "last-bootstrap.json", {"mode": mode,
                "current_version": version, "automatic_updates_pinned": True,
                "original_registration_endpoint_modified": False, "physical_voice_verified": False})
            return web.json_response(result, headers={"Cache-Control": "no-store"})
        except (ValueError, OSError, KeyError, TypeError, json.JSONDecodeError):
            raise web.HTTPServiceUnavailable(text="bootstrap_unavailable") from None
        except Exception:
            raise web.HTTPBadGateway(text="upstream_unavailable") from None

    async def media(self, request):
        from aiohttp import web, ClientSession, ClientTimeout, WSMsgType
        def record(state, **fields):
            save_private(self.directory / "media-status.json", {
                "state": state, "updated_at": datetime.now(timezone.utc).isoformat(), **fields})
        if (request.query_string or not hmac.compare_digest(request.match_info["token"], self.config["media_token"])):
            raise web.HTTPNotFound()
        record("request_received")
        if self.media_busy:
            raise web.HTTPConflict(text="device_connection_in_use")
        try:
            device = self.device()
            if not device or request.headers.getall("Device-Id", []) != [device]:
                raise ValueError()
            credentials = self.media_credentials(device)
            # Only authenticated device headers, never the internal IMPO token,
            # may be used by the future native-service adapter.
            for name in ("Client-Id", "Protocol-Version", "Authorization"):
                if len(request.headers.getall(name, [])) > 1:
                    raise ValueError("duplicate_device_header")
                if name in request.headers:
                    credentials["X-Xiaoxin-Original-" + name] = request.headers[name]
        except (ValueError, KeyError, OSError):
            record("device_identity_rejected")
            raise web.HTTPUnauthorized(text="device_required") from None
        self.media_busy = True
        try:
            async with ClientSession(timeout=ClientTimeout(total=None, sock_connect=5)) as client:
                try:
                    upstream = await client.ws_connect(f"http://127.0.0.1:{self.media_port}/xiaoxin/v1/",
                        headers=credentials, max_msg_size=16384, heartbeat=20, compress=0)
                except Exception as error:
                    record("internal_gateway_unavailable", error_type=type(error).__name__)
                    raise web.HTTPServiceUnavailable(text="IMPO_gateway_unavailable") from None
                async with upstream:
                    downstream = web.WebSocketResponse(max_msg_size=16384, heartbeat=20, compress=False)
                    await downstream.prepare(request)
                    record("connected")
                    async def copy_frames(source, destination):
                        async for message in source:
                            if message.type == WSMsgType.TEXT:
                                await destination.send_str(message.data)
                            elif message.type == WSMsgType.BINARY:
                                await destination.send_bytes(message.data)
                            else:
                                break
                    tasks = [asyncio.create_task(copy_frames(downstream, upstream)),
                             asyncio.create_task(copy_frames(upstream, downstream))]
                    try:
                        await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
                    finally:
                        for task in tasks:
                            task.cancel()
                        await asyncio.gather(*tasks, return_exceptions=True)
                        await downstream.close(code=1012, message=b"media_link_closed")
                    return downstream
        finally:
            self.media_busy = False
            record("disconnected")

    def application(self):
        from aiohttp import web
        app = web.Application(client_max_size=8192)
        async def health(request):
            return web.json_response({"ok": True, "component": "xiaoxin-bootstrap"})
        app.router.add_get(PREFIX + "/healthz", health)
        app.router.add_post(PREFIX + "/{token}", self.ota)
        app.router.add_get(PREFIX + "/media/{token}", self.media)
        return app


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("init", "run", "mode"))
    parser.add_argument("--state-dir", required=True)
    parser.add_argument("--public-origin")
    parser.add_argument("--mode", choices=("native", "impo"))
    parser.add_argument("--media-state")
    parser.add_argument("--media-port", type=int, default=8769)
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=8770)
    parser.add_argument("--cert")
    parser.add_argument("--key")
    args = parser.parse_args()
    if args.command == "init":
        if not args.public_origin:
            parser.error("init requires a stable --public-origin")
        print(json.dumps(initialize(args.state_dir, args.public_origin)))
    elif args.command == "mode":
        if not args.mode:
            parser.error("mode requires --mode native|impo")
        private_json(Path(args.state_dir) / "bootstrap.json")
        save_private(Path(args.state_dir) / "mode.json", {"mode": args.mode})
        print(json.dumps({"mode": args.mode, "effective": "next_device_bootstrap", "device_restarted": False}))
    else:
        from aiohttp import web
        from .runtime import process_lock
        tls = None
        if bool(args.cert) != bool(args.key):
            parser.error("provide both --cert and --key")
        if args.cert:
            tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            tls.minimum_version = ssl.TLSVersion.TLSv1_2
            tls.load_cert_chain(args.cert, args.key)
        if args.host not in {"127.0.0.1", "::1", "localhost"} and tls is None:
            parser.error("public listener requires TLS or a TLS tunnel to loopback")
        bootstrap = Bootstrap(args.state_dir, media_state=args.media_state, media_port=args.media_port)
        with process_lock(Path(args.state_dir)):
            web.run_app(bootstrap.application(), host=args.host, port=args.port,
                        ssl_context=tls, access_log=None, print=None)


if __name__ == "__main__":
    main()

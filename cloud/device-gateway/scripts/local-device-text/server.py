#!/usr/bin/env python3
"""Loopback-only text console for one authenticated physical Gateway session."""
import argparse
from collections import OrderedDict
import hashlib
import hmac
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import secrets
import threading
import urllib.error
import urllib.parse
import urllib.request

ROOT = Path(__file__).resolve().parent
MAX_BODY = 8192


class Problem(Exception):
    def __init__(self, status, code):
        self.status, self.code = status, code


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate field")
        result[key] = value
    return result


class Gateway:
    def __init__(self, url, token, tenant, device):
        parsed = urllib.parse.urlsplit(url)
        if (parsed.scheme != "http" or parsed.hostname != "127.0.0.1"
                or not parsed.port or parsed.path or parsed.query or parsed.fragment
                or parsed.username or parsed.password or not token):
            raise ValueError("a loopback HTTP Gateway and nonempty debug token are required")
        if not all(re.fullmatch(r"[A-Za-z0-9_-]{1,128}", x) for x in (tenant, device)):
            raise ValueError("invalid fixed target")
        self.url, self.token, self.tenant, self.device = url, token, tenant, device
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())

    def request(self, path, payload=None, timeout=4):
        data = None if payload is None else json.dumps(payload, ensure_ascii=False).encode()
        request = urllib.request.Request(self.url + path, data=data, headers={
            "X-Debug-Token": self.token, "Content-Type": "application/json"})
        try:
            response = self.opener.open(request, timeout=timeout)
        except urllib.error.HTTPError as error:
            response = error
        except (OSError, urllib.error.URLError):
            raise Problem(502, "gateway_unreachable") from None
        with response:
            try:
                raw = response.read(65537)
            except OSError:
                raise Problem(502, "gateway_unreachable") from None
            if len(raw) > 65536:
                raise Problem(502, "invalid_gateway_response")
            try:
                body = json.loads(raw)
            except (ValueError, UnicodeError):
                raise Problem(502, "invalid_gateway_response") from None
            if not isinstance(body, dict):
                raise Problem(502, "invalid_gateway_response")
            if response.status >= 300:
                known = {"agent turn is busy": "device_busy",
                         "agent runtime unavailable": "agent_unavailable",
                         "agent turn coordinator rejected": "device_busy",
                         "invalid_debug_token": "gateway_auth_failed",
                         "not_found": "twin_not_found" if path.startswith("/debug/twin/") else "gateway_rejected",
                         "chat_history_unavailable": "chat_history_unavailable",
                         "chat_history_scope_mismatch": "invalid_chat_response"}
                code = known.get(body.get("error"), "gateway_rejected")
                raise Problem(response.status if response.status in (401, 404, 409, 503) else 502, code)
            return response.status, body

    def state(self):
        state = self.connection_state()
        state["text_only"] = None
        if state["online"]:
            try:
                state["text_only"] = self.input_mode(state["session_id"])["enabled"]
            except Problem:
                pass  # Older Gateway remains usable; never claim the filter is off.
        return state

    def connection_state(self):
        try:
            _, twin = self.request("/debug/twin/" + self.tenant + "/" + self.device)
        except Problem as error:
            # The in-memory twin disappears when Gateway restarts while this
            # fixed device is offline. Keep the console usable for a read-only
            # watch target instead of treating that expected state as failure.
            if error.status != 404 or error.code != "twin_not_found":
                raise
            return {"device_id": self.device, "tenant_id": self.tenant,
                    "online": False, "session_id": "", "last_seen_at": ""}
        if twin.get("tenant_id") != self.tenant or twin.get("device_id") != self.device:
            raise Problem(502, "target_mismatch")
        state = {"device_id": self.device, "tenant_id": self.tenant,
                "online": twin.get("connection_status") == "online" and bool(twin.get("session_id")),
                "session_id": twin.get("session_id", ""),
                "last_seen_at": twin.get("last_seen_at", "")}
        return state

    def input_mode(self, session_id, enabled=None):
        # Enable ingress protection first; failure must never reopen speech.
        # Restore the device before releasing the Gateway filter on disable.
        if enabled is True:
            self.gateway_input_mode(session_id, True)
        device = self.device_input_mode(session_id, enabled)
        gateway = self.gateway_input_mode(session_id, False if enabled is False else None)
        if device["enabled"] != gateway["enabled"]:
            raise Problem(409, "input_mode_mismatch")
        return {"session_id": session_id, "enabled": device["enabled"],
                "capture_paused": device["capture_paused"], "scope": "device_recording"}

    def gateway_input_mode(self, session_id, enabled=None):
        path = "/debug/agent/input-mode"
        payload = None
        if enabled is None:
            path += "?session_id=" + urllib.parse.quote(session_id, safe="")
        else:
            payload = {"session_id": session_id, "enabled": enabled}
        status, body = self.request(path, payload, timeout=8)
        if (status != 200 or body.get("session_id") != session_id or
                body.get("device_id") != self.device or body.get("tenant_id") != self.tenant or
                type(body.get("enabled")) is not bool or body.get("scope") != "gateway_ingress" or
                body.get("hardware_microphone_muted") is not False):
            raise Problem(502, "invalid_input_mode_response")
        return {"session_id": session_id, "enabled": body["enabled"]}

    def device_input_mode(self, session_id, enabled=None):
        result = self.device_tool(session_id, "ls.built_in.text_only",
                                  {} if enabled is None else {"enabled": enabled})
        state = parse_capture(result)
        if state is None or (enabled is not None and state["enabled"] != enabled):
            raise Problem(502, "device_capture_unconfirmed")
        return state

    def device_tool(self, session_id, name, arguments):
        status, body = self.request("/debug/mcp/call", {
            "session_id": session_id, "tool_name": name, "arguments": arguments}, timeout=8)
        result = body.get("result")
        if (status != 200 or not isinstance(result, dict) or
                result.get("device_id") != self.device or result.get("session_id") != session_id or
                result.get("status") != "ack_success"):
            raise Problem(502, "device_control_unconfirmed")
        return result.get("result")

    def exit_dialogue(self, session_id):
        # Device ACK only confirms command acceptance. Still retire Runtime
        # work explicitly: a bare device cancel is not a logical Session end.
        self.device_tool(session_id, "ls.built_in.exit", {})
        status, body = self.request("/debug/agent/exit", {"session_id": session_id}, timeout=12)
        if (status != 200 or body.get("session_id") != session_id or
                body.get("device_id") != self.device or body.get("tenant_id") != self.tenant or
                body.get("status") != "ended"):
            raise Problem(502, "exit_unconfirmed")
        return {"session_id": session_id, "status": "ended", "device_idle_confirmed": False}

    def submit(self, text, session_id, interrupt=False):
        path = "/debug/agent/interrupt" if interrupt else "/debug/agent/turn"
        status, body = self.request(path, {"text": text, "session_id": session_id})
        if (status != 202 or body.get("status") != "accepted" or
                body.get("session_id") != session_id or not body.get("client_turn_id")):
            raise Problem(502, "invalid_gateway_response")
        return {key: body[key] for key in ("status", "session_id", "client_turn_id")}

    def presentation(self, session_id):
        _, body = self.request("/debug/agent/presentation?session_id=" + urllib.parse.quote(session_id, safe=""))
        if (body.get("session_id") != session_id or body.get("device_id") != self.device or
                body.get("tenant_id") != self.tenant or not isinstance(body.get("events"), list) or
                len(body["events"]) > 96):
            raise Problem(502, "invalid_presentation_response")
        allowed = {"at_unix_ms", "stage", "client_turn_id", "run_id", "output_segment_id",
                   "output_lane", "delivery_id", "command_id", "cue_id", "intent",
                   "action_constraint", "screen_expression", "phase", "state",
                   "receipt_status", "reason_code"}
        events = []
        for event in body["events"]:
            if (not isinstance(event, dict) or type(event.get("at_unix_ms")) is not int or
                    event.get("stage") not in {"runtime_output", "prepare_sent", "prepare_not_sent",
                                               "schedule_sent", "schedule_not_sent", "schedule_unconfirmed",
                                               "media_start_failed", "device_execution"} or
                    any(not isinstance(value, str) or len(value) > 160 for key, value in event.items()
                        if key in allowed and key != "at_unix_ms")):
                raise Problem(502, "invalid_presentation_response")
            events.append({key: event[key] for key in allowed if key in event})
        return {"session_id": session_id, "events": events}

    def chat(self, session_id):
        _, body = self.request("/debug/agent/presentation-chat?session_id=" + urllib.parse.quote(session_id, safe=""))
        if (body.get("session_id") != session_id or body.get("device_id") != self.device or
                body.get("tenant_id") != self.tenant or not isinstance(body.get("messages"), list) or
                len(body["messages"]) > 24):
            raise Problem(502, "invalid_chat_response")
        messages = []
        fields = {"role", "text", "created_at", "run_id", "client_turn_id", "partial"}
        for item in body["messages"]:
            if (not isinstance(item, dict) or item.get("role") not in ("user", "assistant") or
                    not isinstance(item.get("text"), str) or len(item["text"]) > 1500 or
                    any(not isinstance(item[key], str) or len(item[key]) > 160
                        for key in ("created_at", "run_id", "client_turn_id") if key in item) or
                    ("partial" in item and type(item["partial"]) is not bool)):
                raise Problem(502, "invalid_chat_response")
            messages.append({key: item[key] for key in fields if key in item})
        return {"session_id": session_id, "messages": messages}

    def volume(self, session_id, value=None):
        # Fixed LS26 tools only. Never accept tool names/arguments from the browser.
        tool = "ls.get_device_info" if value is None else "ls.set_volume"
        arguments = {"fields": ["volume"]} if value is None else {
            "intent": "set", "value": str(value), "unit": "百分比"}
        status, body = self.request("/debug/mcp/call", {
            "session_id": session_id, "tool_name": tool, "arguments": arguments}, timeout=8)
        result = body.get("result")
        if (status != 200 or not isinstance(result, dict) or
                result.get("device_id") != self.device or result.get("session_id") != session_id or
                result.get("status") != "ack_success"):
            raise Problem(502, "invalid_volume_response")
        volume = parse_volume(result.get("result"))
        if volume is None:
            raise Problem(502, "invalid_volume_response")
        return {"session_id": session_id, "volume": volume, "muted": volume == 0}


def parse_capture(payload, depth=0):
    if depth > 5 or not isinstance(payload, dict) or payload.get("isError"):
        return None
    if "mcp" in payload:
        return parse_capture(payload["mcp"], depth + 1)
    if (payload.get("scope") == "device_recording" and
            type(payload.get("enabled")) is bool and
            type(payload.get("capture_paused")) is bool and
            payload["enabled"] == payload["capture_paused"]):
        return {"enabled": payload["enabled"], "capture_paused": payload["capture_paused"]}
    content = payload.get("content", [])
    if not isinstance(content, list): return None
    for item in content:
        if not isinstance(item, dict) or item.get("type") != "text": continue
        try:
            state = parse_capture(json.loads(item.get("text", "")), depth + 1)
            if state is not None: return state
        except (ValueError, TypeError): pass
    return None


def parse_volume(payload, depth=0):
    """Accept only known LS26 numeric/JSON/text replies, never arbitrary digits."""
    if depth > 5 or not isinstance(payload, dict) or payload.get("isError"):
        return None
    if "mcp" in payload:
        return parse_volume(payload["mcp"], depth + 1)
    value = payload.get("volume")
    if type(value) is int and 0 <= value <= 100:
        return value
    content = payload.get("content", [])
    if not isinstance(content, list):
        return None
    for item in content:
        if not isinstance(item, dict) or item.get("type") != "text":
            continue
        text = item.get("text")
        if not isinstance(text, str):
            continue
        try:
            value = parse_volume(json.loads(text), depth + 1)
            if value is not None:
                return value
        except ValueError:
            pass
        match = re.fullmatch(r"(?:已设置音量为|当前音量为)\s*(\d{1,3})%?", text.strip())
        if match and int(match[1]) <= 100:
            return int(match[1])
    return None


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


class Console(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, port, gateway, watch_gateway=None):
        self.gateway = gateway
        self.watch_gateway = watch_gateway
        self.csrf = secrets.token_urlsafe(32)
        self.send_lock = threading.Lock()
        self.results = OrderedDict()
        self.volume_lock = threading.Lock()
        self.volume_results = OrderedDict()
        self.input_mode_lock = threading.Lock()
        self.exit_results = OrderedDict()
        super().__init__(("127.0.0.1", port), Handler)
        self.origin = "http://127.0.0.1:" + str(self.server_port)

    def input_mode(self, body):
        if (not isinstance(body, dict) or set(body) != {"session_id", "enabled"} or
                type(body["enabled"]) is not bool or not isinstance(body["session_id"], str) or
                not 0 < len(body["session_id"]) <= 128):
            raise Problem(400, "invalid_request")
        if not self.input_mode_lock.acquire(blocking=False):
            raise Problem(409, "input_mode_in_progress")
        try:
            current = self.gateway.state()
            if not current["online"]:
                raise Problem(409, "device_offline")
            if current["session_id"] != body["session_id"]:
                raise Problem(409, "session_changed")
            result = self.gateway.input_mode(body["session_id"], body["enabled"])
            current = self.gateway.state()
            if not current["online"] or current["session_id"] != body["session_id"]:
                raise Problem(409, "session_changed")
            if current.get("text_only") != result["enabled"]:
                raise Problem(409, "input_mode_changed")
            return 200, result
        finally:
            self.input_mode_lock.release()

    def exit_dialogue(self, body):
        if (not isinstance(body, dict) or set(body) != {"session_id", "request_id"} or
                not isinstance(body["session_id"], str) or not 0 < len(body["session_id"]) <= 128 or
                not isinstance(body["request_id"], str) or
                not re.fullmatch(r"[a-zA-Z0-9-]{16,80}", body["request_id"])):
            raise Problem(400, "invalid_request")
        if not self.send_lock.acquire(blocking=False):
            raise Problem(409, "submission_in_progress")
        try:
            session, request_id = body["session_id"], body["request_id"]
            if request_id in self.exit_results:
                previous, status, result = self.exit_results[request_id]
                if previous != session: raise Problem(409, "request_id_conflict")
                return status, result
            current = self.gateway.state()
            if not current["online"]: raise Problem(409, "device_offline")
            if current["session_id"] != session: raise Problem(409, "session_changed")
            try:
                result = self.gateway.exit_dialogue(session)
                current = self.gateway.state()
                if not current["online"] or current["session_id"] != session:
                    raise Problem(409, "session_changed")
                status = 200
            except Problem as error:
                status, result = error.status, {"error": "exit_unconfirmed"}
            self.exit_results[request_id] = (session, status, result)
            while len(self.exit_results) > 128: self.exit_results.popitem(last=False)
            return status, result
        finally:
            self.send_lock.release()

    def volume(self, body, read=False):
        fields = {"session_id"} if read else {"session_id", "volume", "request_id"}
        if not isinstance(body, dict) or set(body) != fields:
            raise Problem(400, "invalid_request")
        session = body["session_id"]
        if not isinstance(session, str) or not session or len(session) > 128:
            raise Problem(400, "invalid_session")
        value, request_id = body.get("volume"), body.get("request_id")
        if not read:
            if type(value) is not int or not 0 <= value <= 100:
                raise Problem(400, "invalid_volume")
            if not isinstance(request_id, str) or not re.fullmatch(r"[a-zA-Z0-9-]{16,80}", request_id):
                raise Problem(400, "invalid_request_id")
        if not self.volume_lock.acquire(blocking=False):
            raise Problem(409, "volume_in_progress")
        try:
            signature = (session, value)
            if not read and request_id in self.volume_results:
                previous, status, result = self.volume_results[request_id]
                if previous != signature:
                    raise Problem(409, "request_id_conflict")
                return status, result
            current = self.gateway.state()
            if not current["online"]:
                raise Problem(409, "device_offline")
            if current["session_id"] != session:
                raise Problem(409, "session_changed")
            try:
                result = self.gateway.volume(session, value)
                # Do not display a reply from a connection that has since changed.
                current = self.gateway.state()
                if not current["online"] or current["session_id"] != session:
                    raise Problem(409, "session_changed")
                status = 200
            except Problem as error:
                status = error.status
                result = {"error": error.code if read or status in (401, 404, 409, 503) else "volume_unknown"}
            if not read:
                self.volume_results[request_id] = (signature, status, result)
                while len(self.volume_results) > 128:
                    self.volume_results.popitem(last=False)
            return status, result
        finally:
            self.volume_lock.release()

    def submit(self, body, interrupt=False):
        if not isinstance(body, dict) or set(body) != {"text", "request_id", "session_id"}:
            raise Problem(400, "invalid_request")
        text, request_id, expected_session = body["text"], body["request_id"], body["session_id"]
        if not isinstance(text, str) or not text.strip() or len(text) > 1500:
            raise Problem(400, "invalid_text")
        if not isinstance(request_id, str) or not re.fullmatch(r"[a-zA-Z0-9-]{16,80}", request_id):
            raise Problem(400, "invalid_request_id")
        if not isinstance(expected_session, str) or not expected_session or len(expected_session) > 128:
            raise Problem(400, "invalid_session")
        digest = hashlib.sha256(json.dumps([text.strip(), expected_session, interrupt]).encode()).digest()
        if not self.send_lock.acquire(blocking=False):
            raise Problem(409, "submission_in_progress")
        try:
            if request_id in self.results:
                old_digest, status, result = self.results[request_id]
                if not hmac.compare_digest(old_digest, digest):
                    raise Problem(409, "request_id_conflict")
                return status, result
            current = self.gateway.state()
            if not current["online"]:
                raise Problem(409, "device_offline")
            if expected_session != current["session_id"]:
                raise Problem(409, "session_changed")
            # No automatic retry after a potentially accepted upstream POST.
            try:
                if interrupt:
                    result = self.gateway.submit(text.strip(), current["session_id"], interrupt=True)
                else:
                    result = self.gateway.submit(text.strip(), current["session_id"])
                status = 202
            except Problem as error:
                status = error.status
                code = error.code if status in (401, 404, 409, 503) else "submission_unknown"
                result = {"error": code}
            self.results[request_id] = (digest, status, result)
            while len(self.results) > 128:
                self.results.popitem(last=False)
            return status, result
        finally:
            self.send_lock.release()

    def presentation(self):
        current = self.gateway.state()
        if not current["online"]:
            raise Problem(409, "device_offline")
        session = current["session_id"]
        result = self.gateway.presentation(session)
        current = self.gateway.state()
        if not current["online"] or current["session_id"] != session:
            raise Problem(409, "session_changed")
        return result

    def watch_presentation(self):
        if self.watch_gateway is None:
            raise Problem(404, "not_found")
        current = self.watch_gateway.connection_state()
        if not current["online"]:
            raise Problem(409, "device_offline")
        session = current["session_id"]
        result = self.watch_gateway.presentation(session)
        after = self.watch_gateway.connection_state()
        if not after["online"] or after["session_id"] != session:
            raise Problem(409, "session_changed")
        return {**result, "device_id": self.watch_gateway.device}

    def chat(self, watch=False):
        gateway = self.watch_gateway if watch else self.gateway
        if gateway is None:
            raise Problem(404, "not_found")
        current = gateway.connection_state()
        if not current["online"]:
            raise Problem(409, "device_offline")
        session = current["session_id"]
        result = gateway.chat(session)
        after = gateway.connection_state()
        if not after["online"] or after["session_id"] != session:
            raise Problem(409, "session_changed")
        return {**result, "device_id": current["device_id"]}


class Handler(BaseHTTPRequestHandler):
    server_version = "LocalDeviceText"

    def setup(self):
        super().setup()
        self.connection.settimeout(8)

    def log_message(self, *_):
        pass  # Never log user text, tokens, URL parameters or raw upstream bodies.

    def send_result(self, status, value, content_type="application/json; charset=utf-8"):
        data = json.dumps(value, ensure_ascii=False).encode() if isinstance(value, dict) else value
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Content-Type-Options", "nosniff")
        self.send_header("Referrer-Policy", "no-referrer")
        self.send_header("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'none'")
        self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(data)

    def check_local(self, post=False):
        if self.headers.get_all("Host") != [self.server.origin.removeprefix("http://")]:
            raise Problem(403, "host_rejected")
        if self.headers.get("Sec-Fetch-Site") == "cross-site":
            raise Problem(403, "origin_rejected")
        origin = self.headers.get("Origin")
        if (origin and origin != self.server.origin) or (post and origin != self.server.origin):
            raise Problem(403, "origin_rejected")
        if post and not hmac.compare_digest(self.headers.get("X-Console-Token", "").encode(), self.server.csrf.encode()):
            raise Problem(403, "csrf_rejected")

    def do_GET(self):
        try:
            self.check_local()
            if self.path == "/api/state":
                state = self.server.gateway.state()
                state["console_token"] = self.server.csrf
                state["presentation_available"] = True
                state["watch_device_id"] = self.server.watch_gateway.device if self.server.watch_gateway else None
                self.send_result(200, state)
                return
            if self.path == "/api/presentation":
                self.send_result(200, self.server.presentation())
                return
            if self.path == "/api/watch/presentation":
                self.send_result(200, self.server.watch_presentation())
                return
            if self.path == "/api/chat":
                self.send_result(200, self.server.chat())
                return
            if self.path == "/api/watch/chat":
                self.send_result(200, self.server.chat(watch=True))
                return
            assets = {"/": ("index.html", "text/html; charset=utf-8"),
                      "/app.js": ("app.js", "text/javascript; charset=utf-8"),
                      "/style.css": ("style.css", "text/css; charset=utf-8")}
            if self.path not in assets:
                raise Problem(404, "not_found")
            name, kind = assets[self.path]
            self.send_result(200, (ROOT / name).read_bytes(), kind)
        except Problem as error:
            self.send_result(error.status, {"error": error.code})

    def do_POST(self):
        try:
            self.check_local(post=True)
            if self.path not in ("/api/turn", "/api/interrupt", "/api/volume", "/api/volume/read", "/api/input-mode", "/api/exit"):
                raise Problem(404, "not_found")
            if self.headers.get_content_type() != "application/json" or self.headers.get("Transfer-Encoding"):
                raise Problem(400, "invalid_request")
            lengths = self.headers.get_all("Content-Length", [])
            if len(lengths) != 1 or not lengths[0].isdigit() or not 0 < int(lengths[0]) <= MAX_BODY:
                raise Problem(413, "invalid_body_size")
            raw = self.rfile.read(int(lengths[0]))
            if len(raw) != int(lengths[0]):
                raise Problem(400, "invalid_request")
            try:
                body = json.loads(raw, object_pairs_hook=unique_object)
            except (ValueError, UnicodeError):
                raise Problem(400, "invalid_json") from None
            if self.path in ("/api/turn", "/api/interrupt"):
                status, result = self.server.submit(body, interrupt=self.path == "/api/interrupt")
            elif self.path == "/api/input-mode":
                status, result = self.server.input_mode(body)
            elif self.path == "/api/exit":
                status, result = self.server.exit_dialogue(body)
            else:
                status, result = self.server.volume(body, read=self.path.endswith("/read"))
            self.send_result(status, result)
        except Problem as error:
            self.send_result(error.status, {"error": error.code})


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=28084)
    parser.add_argument("--gateway", default="http://127.0.0.1:28080")
    parser.add_argument("--tenant", required=True)
    parser.add_argument("--device", required=True)
    parser.add_argument("--watch-device", help="optional read-only presentation target")
    parser.add_argument("--watch-tenant", help="watch tenant; defaults to --tenant")
    args = parser.parse_args()
    gateway = Gateway(args.gateway, os.environ.get("DEVICE_GATEWAY_DEBUG_TOKEN", ""), args.tenant, args.device)
    watch_gateway = (Gateway(args.gateway, gateway.token, args.watch_tenant or args.tenant, args.watch_device)
                     if args.watch_device else None)
    with Console(args.port, gateway, watch_gateway) as server:
        print("Local device text console: " + server.origin, flush=True)
        server.serve_forever()


if __name__ == "__main__":
    main()

"""Authenticated, fixed-upstream Xiaowei relay hosting finite MCP tasks.

Audio bytes pass through unchanged. Tool waits never run on either audio pump.
No credentials, user audio, transcripts or assistant text are logged.
"""
from __future__ import annotations

import asyncio
import hashlib
import json
import logging
import sqlite3
import threading
import time
import uuid

from .xiaowei_tasks import TaskError, compact, tools, validate_request, VERSION
from .xiaowei_story import STORY_TOOL, SESSION_PROMPT, story_tools

UPSTREAM = "wss://soul.xiaoweisoul.vip/"


class TokenRegistry:
    """Only tokens issued by this device-authenticated broker may use relay."""
    def __init__(self, path, clock=time.time):
        self.path, self.clock, self.lock = path, clock, threading.Lock()
        with self.lock, sqlite3.connect(path) as db:
            db.execute("CREATE TABLE IF NOT EXISTS tokens (digest TEXT PRIMARY KEY, device TEXT NOT NULL, expires REAL NOT NULL)")
        path.chmod(0o600)

    def add(self, device, token, expires):
        digest = hashlib.sha256(token.encode()).hexdigest()
        with self.lock, sqlite3.connect(self.path) as db:
            db.execute("DELETE FROM tokens WHERE expires<?", (self.clock(),))
            db.execute("INSERT OR REPLACE INTO tokens VALUES (?,?,?)", (digest, device, expires))

    def accepts(self, device, token):
        with self.lock, sqlite3.connect(self.path) as db:
            row = db.execute("SELECT device,expires FROM tokens WHERE digest=?", (hashlib.sha256(token.encode()).hexdigest(),)).fetchone()
        return bool(row and row[0] == device and row[1] > self.clock())


class RelaySession:
    def __init__(self, manager, source, *, tool_wait_seconds=9, observe=None, story_store=None, playback=None):
        self.manager, self.source = manager, source
        self.tool_wait_seconds, self.observe = tool_wait_seconds, observe
        self.connection = uuid.uuid4().hex
        self.session, self.turn = "", ""
        self.input_text = None
        self.last_input_turn = 0
        self.input_blocked = False
        self.cache = {}
        self.jobs = set()
        self.alive = True
        self.hello_sent = False
        self.story_store, self.loaded_story = story_store, None
        self.playback, self.send_upstream = playback, None
        self.control_input_ids = set()
        self.delegation_allowed = True
        self.hosted_tools = tools() + (story_tools() if story_store is not None else [])
        self.declared_tools = self.hosted_tools

    @property
    def scope(self):
        return self.connection + ":" + self.session

    def client_message(self, raw):
        if isinstance(raw, bytes):
            return raw
        value = json.loads(raw)
        if value.get("type") == "hello":
            if self.hello_sent:
                raise TaskError("repeated_hello")
            self.hello_sent = True
            cfg = value.setdefault("session_config", {})
            original = cfg.get("mcp_tools", [])
            reserved = {t["name"] for t in self.hosted_tools} | {"impo_device_status", "impo_office_presence", STORY_TOOL}
            if not isinstance(original, list) or any(not isinstance(t, dict) or t.get("name") in reserved for t in original):
                raise TaskError("tool_name_collision")
            self.declared_tools = original + self.hosted_tools
            cfg["mcp_tools"] = self.declared_tools
            if self.playback is not None:
                welcome = self.playback.welcome_for(self)
                if welcome is not None:
                    cfg["welcome_message"] = welcome
            if self.story_store is not None:
                prompt = cfg.get("prompt", "")
                if not isinstance(prompt, str) or len(prompt + "\n" + SESSION_PROMPT) > 3000:
                    raise TaskError("story_prompt_too_large")
                cfg["prompt"] = (prompt + "\n" + SESSION_PROMPT).strip()
            value.setdefault("features", {})["mcp"] = True
            return compact(value)
        if value.get("type") in {"abort", "goodbye"}:
            self.invalidate()
            self.input_blocked = True
        return raw

    def invalidate(self):
        if self.session:
            self.manager.cancel(self.source, self.scope)
        for job in list(self.jobs):
            job.cancel()
        self.turn = ""
        self.input_text = None

    async def send_control(self, value):
        if not self.alive or not self.session or self.send_upstream is None:
            raise TaskError("control_session_closed")
        # These are explicit native Gadget controls, not microphone input.
        self.invalidate()
        await self.send_upstream(compact(value))

    async def server_message(self, raw, send_upstream):
        if isinstance(raw, bytes):
            return raw
        value = json.loads(raw)
        kind = value.get("type")
        if kind == "hello":
            sid = value.get("session_id")
            if not isinstance(sid, str) or not 1 <= len(sid) <= 128 or self.session:
                raise TaskError("invalid_session_hello")
            self.session = sid
        elif value.get("session_id") and value["session_id"] != self.session:
            raise TaskError("session_mismatch")
        elif kind == "stt":
            turn = value.get("turn_id")
            if self.alive and not self.input_blocked and type(turn) is int and self.last_input_turn < turn < 2**32:
                self.invalidate()
                self.turn = str(turn)
                self.last_input_turn = turn
                self.delegation_allowed = (value.get("source") not in {"text", "input_text"} and
                                           value.get("client_input_id") not in self.control_input_ids)
                try:
                    self.input_text = validate_request(value.get("text"))
                except TaskError:
                    self.input_text = None
        elif kind in {"goodbye", "error"}:
            self.invalidate()
            self.alive = False
        elif kind == "mcp":
            payload = value.get("payload", {})
            method = payload.get("method")
            name = payload.get("params", {}).get("name")
            if method in {"initialize", "tools/list"}:
                tool_id = payload.get("id")
                if payload.get("jsonrpc") != "2.0" or type(tool_id) not in (str, int):
                    raise TaskError("invalid_discovery_request")
                result = ({"protocolVersion": "2024-11-05", "serverInfo": {"name": "xiaowei-impo-task-bridge", "version": VERSION}, "capabilities": {"tools": {}}}
                          if method == "initialize" else {"tools": self.declared_tools})
                await send_upstream(compact({"type": "mcp", "session_id": self.session,
                                            "payload": {"jsonrpc": "2.0", "id": tool_id, "result": result}}))
                return None
            if method == "tools/call" and name in {"impo_device_status", "impo_office_presence"}:
                await send_upstream(compact({"type": "mcp", "session_id": self.session,
                                            "payload": {"jsonrpc": "2.0", "id": payload.get("id"),
                                                        "error": {"code": -32601, "message": "tool_removed_use_impo_delegate"}}}))
                return None
            if method == "tools/call" and name in {t["name"] for t in self.hosted_tools}:
                if len(self.jobs) >= 4:
                    raise TaskError("tool_queue_full")
                job = asyncio.create_task(self._tool(payload, send_upstream))
                self.jobs.add(job)
                job.add_done_callback(self._finished)
                return None
        if self.playback is not None:
            self.playback.observe(self, value)
        return raw

    def _finished(self, job):
        self.jobs.discard(job)
        if not job.cancelled():
            job.exception()

    async def _tool(self, payload, send):
        tool_id = payload.get("id")
        if (payload.get("jsonrpc") != "2.0" or type(tool_id) not in (str, int) or
                isinstance(tool_id, str) and not 1 <= len(tool_id) <= 128 or
                type(tool_id) is int and not -(2**63) <= tool_id < 2**63):
            raise TaskError("invalid_tool_id")
        fingerprint = compact(payload)
        cache_key = compact(tool_id)
        original_turn, original_scope = self.turn, self.scope
        try:
            old = self.cache.get(cache_key)
            if old:
                if old[0] != fingerprint or old[2] != original_turn:
                    raise TaskError("tool_id_conflict")
                response = old[1]
            else:
                if len(self.cache) >= 1024:
                    raise TaskError("tool_history_full")
                if not self.alive or not original_turn:
                    raise TaskError("no_active_input_turn")
                params = payload["params"]
                args = params.get("arguments", {})
                if not isinstance(args, dict):
                    raise TaskError("invalid_arguments")
                if params["name"] == STORY_TOOL:
                    if args:
                        raise TaskError("invalid_arguments")
                    # Content is pinned only for this connection, never a
                    # persisted playback cursor. Q&A/continuation use history.
                    if self.loaded_story is None:
                        self.loaded_story = await asyncio.to_thread(self.story_store.read)
                    result = {"state": "story_ready" if self.loaded_story else "no_story",
                              "story": self.loaded_story, "resume_mode": "conversation_context",
                              "playback_tracked": False}
                elif params["name"] == "impo_delegate":
                    if args:
                        raise TaskError("invalid_arguments")
                    if not self.delegation_allowed:
                        raise TaskError("playback_control_cannot_delegate_devices")
                    # The model selects delegation, but cannot substitute its
                    # own target, command or rewritten request for actual STT.
                    request = validate_request(self.input_text)
                    result = self.manager.start(self.source, original_scope, original_turn, request)
                    task_id = result["task_id"]
                else:
                    if set(args) != {"task_id"} or not isinstance(args["task_id"], str) or len(args["task_id"]) > 40:
                        raise TaskError("invalid_arguments")
                    task_id = args["task_id"]
                # Each tool may wait below the cloud's 12-second deadline.
                # Waiting on the initial call as well as later polls leaves
                # room for Impo's actual agent latency without blocking audio.
                if params["name"] != STORY_TOOL:
                    end = time.monotonic() + self.tool_wait_seconds
                    while True:
                        result = self.manager.query(task_id, self.source, original_scope, original_turn)
                        if result["state"] not in {"pending", "submitting"} or time.monotonic() >= end:
                            break
                        await asyncio.sleep(.1)
                if result["state"] in {"pending", "submitting"}:
                    result["summary"] = "Impo 还在处理，尚未收到结果。请继续调用 impo_task_result，不要重发委托，也不要把状态代码读给用户。"
                response = {"jsonrpc": "2.0", "id": tool_id, "result": {"content": [{"type": "text", "text": compact(result)}], "isError": False}}
                self.cache[cache_key] = (fingerprint, response, original_turn)
        except TaskError as error:
            response = {"jsonrpc": "2.0", "id": tool_id, "error": {"code": -32602, "message": str(error)}}
        if self.alive and self.turn == original_turn and self.scope == original_scope:
            await send(compact({"type": "mcp", "session_id": self.session, "payload": response}))
            if self.observe:
                content = response.get("result", {}).get("content", [])
                result_state = json.loads(content[0]["text"]).get("state") if content else None
                self.observe({"event": "tool_result_sent", "tool_name": payload["params"]["name"],
                              "state": result_state, "observed_at": time.time()})

    async def close(self):
        self.alive = False
        self.invalidate()
        await asyncio.gather(*list(self.jobs), return_exceptions=True)
        self.loaded_story = None


async def serve_relay(*, host, port, ssl_context, device_id, registry, manager, stop, observe=None, tool_wait_seconds=9, story_store=None, playback=None, public_host=None, session_path="/session"):
    from websockets.asyncio.client import connect
    from websockets.asyncio.server import serve
    # websockets' debug logs include handshake Authorization headers. Disable
    # their logger even when the enclosing program enables debugging.
    logger = logging.getLogger("xiaowei.private.websocket")
    logger.disabled = True
    current = asyncio.Lock()
    # The bind address differs from the device-visible host behind an ALB.
    # Never derive trusted origins from request Host / forwarded headers.
    origin_host = public_host or host

    def event(kind, **fields):
        if observe:
            observe({"event": kind, "observed_at": time.time(), **fields})

    def auth(connection, request):
        try:
            if request.path == "/impo-xiaowei/healthz":
                return connection.respond(200, "ok\n")
            headers = request.headers
            devices, tokens = headers.get_all("Device-Id"), headers.get_all("Authorization")
            origins = headers.get_all("Origin")
            # ARCS noPoll automatically emits http://<configured host> even
            # over WSS. Admit that exact native origin, never a caller's Host
            # or an arbitrary web origin. Issued bearer auth remains required.
            native_origin = len(origins) == 1 and origins[0] in {"http://" + origin_host, "https://" + origin_host}
            if request.path != session_path or (origins and not native_origin) or len(devices) != 1 or len(tokens) != 1:
                event("auth_rejected", reason="path_origin_or_headers", origin_present=bool(headers.get_all("Origin")))
                return connection.respond(403, "Device authentication required\n")
            if devices[0] != device_id or not tokens[0].startswith("Bearer "):
                event("auth_rejected", reason="device_or_bearer")
                return connection.respond(403, "Device authentication required\n")
            if not registry.accepts(device_id, tokens[0][7:]):
                event("auth_rejected", reason="fresh_token_required")
                return connection.respond(401, "Fresh device session token required\n")
        except Exception:
            return connection.respond(403, "Device authentication required\n")

    async def handle(device):
        if current.locked():
            await device.close(1013, "Device session already active")
            return
        async with current:
            event("device_authenticated")
            session = RelaySession(manager, device_id, tool_wait_seconds=tool_wait_seconds, observe=observe, story_store=story_store, playback=playback)
            headers = {k: device.request.headers[k] for k in ("Device-Id", "Client-Id", "Authorization", "Protocol-Version") if k in device.request.headers}
            try:
                async with connect(UPSTREAM, additional_headers=headers, compression=None, max_size=16384,
                                   max_queue=32, open_timeout=12, close_timeout=3, logger=logger, proxy=None) as upstream:
                    session.send_upstream = upstream.send
                    if playback is not None:
                        playback.attach(session)
                    async def uplink():
                        async for raw in device:
                            await upstream.send(session.client_message(raw))
                    async def downlink():
                        async for raw in upstream:
                            forwarded = await session.server_message(raw, upstream.send)
                            if isinstance(raw, str):
                                kind = json.loads(raw).get("type")
                                if kind in {"hello", "stt", "mcp", "goodbye", "error"}:
                                    fields = {}
                                    if kind == "mcp":
                                        payload = json.loads(raw).get("payload", {})
                                        method = payload.get("method")
                                        if method in {"initialize", "tools/list", "tools/call"}:
                                            fields["method"] = method
                                        name = payload.get("params", {}).get("name")
                                        if name in {t["name"] for t in session.hosted_tools} | {"impo_device_status", "impo_office_presence"}:
                                            fields["tool_name"] = name
                                    event("cloud_" + kind, **fields)
                            if forwarded is not None:
                                await device.send(forwarded)
                    pumps = [asyncio.create_task(uplink()), asyncio.create_task(downlink())]
                    try:
                        await asyncio.wait(pumps, return_when=asyncio.FIRST_COMPLETED)
                    finally:
                        for pump in pumps:
                            pump.cancel()
                        await asyncio.gather(*pumps, return_exceptions=True)
            except Exception as error:
                event("connection_failed", error_type=type(error).__name__)
            finally:
                if playback is not None:
                    playback.detach(session)
                await session.close()
                await device.close()
                event("device_disconnected")

    async with serve(handle, host, port, ssl=ssl_context, process_request=auth, compression=None,
                     max_size=16384, max_queue=32, close_timeout=3, logger=logger):
        await stop.wait()

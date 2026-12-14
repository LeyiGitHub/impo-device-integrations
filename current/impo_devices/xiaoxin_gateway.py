"""Authenticated, single-device Xiaozhi v1 gateway. No original-cloud proxy.

Backend is an independently paired ImpoVoiceWorker, never another device's
pairing. Transport writes are explicitly NOT physical playback receipts.
"""
import asyncio
from array import array
import base64
import contextlib
import hmac
import json
import math
import re
import time
import uuid

from .xiaoxin_audio import OpusInput, encode_reply, pages

PROFILE = {"format": "opus", "sample_rate": 16000, "channels": 1, "frame_duration": 60}


class Peer:
    def __init__(self, websocket, backend, *, pace=True):
        self.ws, self.backend, self.pace = websocket, backend, pace
        self.session_id = str(uuid.uuid4())
        self.generation, self.ready = 0, False
        self.decoder = None
        self.task = None
        self.speech = self.quiet = 0
        self.listen_mode = None
        self.phase = "hello"
        self.last = None
        self.send_lock = asyncio.Lock()
        self.mcp_pending = {}
        self.mcp_requests = {}
        self.mcp_counter = 900000000
        self.legacy_exit_replies = 0
        self.playback_metrics = None

    def expected_exit_reply(self, key):
        return self.mcp_requests.get(key) == ("tools/call", "self.chat.exit")

    def decode_control(self, raw):
        try:
            return json.loads(raw)
        except json.JSONDecodeError:
            # Stock A02 interpolates this one Chinese exit result without JSON
            # quotes. Repair only its exact bytes and an outstanding exit ID.
            # Never generally accept bare values, or turn text into commands.
            match = re.fullmatch(r'(?P<prefix>.*"result"\s*:\s*)'
                r'(?P<text>聊天会话即将退出。设备将返回空闲状态。)'
                r'(?P<suffix>\s*}\s*}\s*)', raw)
            if match is None:
                raise
            value = json.loads(match["prefix"] + json.dumps(match["text"]) + match["suffix"])
            if not isinstance(value, dict) or not isinstance(value.get("payload"), dict):
                raise ValueError("unexpected_legacy_exit_reply")
            payload = value.get("payload", {})
            if (set(value) - {"type", "session_id", "payload"}
                    or value.get("type") != "mcp" or payload.get("jsonrpc") != "2.0"
                    or set(payload) != {"jsonrpc", "id", "result"}
                    or type(payload.get("id")) is not int
                    or not self.expected_exit_reply(payload["id"])
                    or value.get("session_id", self.session_id) != self.session_id):
                raise ValueError("unexpected_legacy_exit_reply")
            self.legacy_exit_replies += 1
            return value

    def resolve_mcp(self, message):
        payload = message.get("payload")
        if not isinstance(payload, dict) or type(payload.get("id")) is not int:
            return False
        future = self.mcp_pending.get(payload["id"])
        if future is None:
            return False
        if not future.done():
            if "error" in payload:
                future.set_exception(ValueError("device_MCP_error"))
            else:
                future.set_result(payload.get("result"))
        return True

    async def read_mcp(self, method, params, *, timeout=5):
        # This interface is intentionally limited to discovery and status.
        if not (method == "tools/list" or (method == "tools/call" and
                params.get("name") == "self.get_device_status")):
            raise ValueError("read_only_MCP_required")
        return await self._request_mcp(method, params, timeout=timeout)

    async def exit_chat(self):
        # Fixed local action, only called after explicit user exit intent.
        # Keep arbitrary mutating calls out of the read-only status interface.
        return await self._request_mcp("tools/call", {"name": "self.chat.exit", "arguments": {}}, timeout=5)

    async def _request_mcp(self, method, params, *, timeout):
        self.mcp_counter += 1
        key = self.mcp_counter
        future = asyncio.get_running_loop().create_future()
        self.mcp_pending[key] = future
        self.mcp_requests[key] = (method, params.get("name"))
        try:
            await self.send("mcp", payload={"jsonrpc": "2.0", "id": key, "method": method, "params": params})
            return await asyncio.wait_for(future, timeout)
        finally:
            self.mcp_pending.pop(key, None)
            self.mcp_requests.pop(key, None)

    async def send(self, kind, **fields):
        async with self.send_lock:
            await self.ws.send(json.dumps({"type": kind, "session_id": self.session_id, **fields}, ensure_ascii=False))

    async def abort(self):
        self.generation += 1
        self.decoder = None
        self.listen_mode = None
        if self.task:
            self.task.cancel()
            await asyncio.gather(self.task, return_exceptions=True)
            self.task = None
        self.phase = "ready" if self.ready else "hello"

    async def control(self, message):
        if not isinstance(message, dict):
            raise ValueError("expected_control_object")
        kind = message.get("type")
        if kind == "hello":
            if self.ready or message.get("version") != 1 or message.get("transport") != "websocket":
                raise ValueError("invalid_hello")
            if message.get("audio_params") != PROFILE:
                raise ValueError("unsupported_audio_profile")
            self.ready, self.phase = True, "ready"
            await self.send("hello", version=1, transport="websocket", audio_params=PROFILE)
            return
        if not self.ready:
            raise ValueError("hello_required")
        if kind == "abort":
            await self.abort()
            await self.send("tts", state="stop")
        elif kind == "listen":
            state = message.get("state")
            if state == "detect":
                return  # Wake event contains no final user utterance.
            if state == "start":
                mode = message.get("mode", "auto")
                if mode not in {"auto", "manual"}:
                    raise ValueError("unsupported_listening_mode")
                await self.abort()
                self.decoder, self.listen_mode = OpusInput(), mode
                self.speech = self.quiet = 0
                self.phase = "listening"
            elif state == "stop":
                self.dispatch()
            else:
                raise ValueError("invalid_listen_state")
        elif kind in {"ping", "heartbeat"}:
            await self.send("pong")
        elif kind == "mcp" and self.resolve_mcp(message):
            return
        elif kind == "cml_message_bridge":
            payload = message.get("payload")
            if (not isinstance(payload, dict) or payload.get("jsonrpc") != "2.0" or
                    payload.get("method") != "greeting_request" or
                    payload.get("destination") != "cml_server"):
                raise ValueError("unsupported_native_bridge_message")
            # Original firmware emits a boot greeting after hello. It is not
            # user speech or an IMPO command; preserve the connection and wait.
        else:
            raise ValueError("unsupported_control")

    def audio(self, packet):
        if self.listen_mode == "auto" and self.decoder is None and self.phase in {"thinking", "speaking", "ready"}:
            return  # Bounded frames already in flight after the VAD stop.
        if self.decoder is None or self.phase != "listening":
            raise ValueError("listen_start_required")
        chunk = self.decoder.feed(packet)
        samples = array("h", chunk)
        rms = math.sqrt(sum(value * value for value in samples) / max(1, len(samples)))
        if rms >= 85:
            self.speech += len(samples)
            self.quiet = 0
        elif self.speech:
            self.quiet += len(samples)
        # Only auto mode ends on silence; manual requires explicit stop.
        if self.listen_mode == "auto" and self.speech >= 3200 and self.quiet >= 11520:
            self.dispatch()

    def dispatch(self):
        if self.decoder is None:
            return  # Duplicate stop cannot submit another task.
        data = self.decoder.wav()
        self.decoder = None
        self.phase = "thinking"
        generation = self.generation
        self.task = asyncio.create_task(self.respond(generation, data))

    async def respond(self, generation, data, *, transcript=None):
        request_id = str(uuid.uuid4())
        started = time.monotonic()
        self.playback_metrics = None
        try:
            segmented = (getattr(self.backend, "segmented_speech_enabled", False) is True
                and callable(getattr(self.backend, "reply_text", None)))
            reply = self.backend.reply_text if segmented else self.backend.reply
            async with asyncio.timeout(105):
                if transcript is None:
                    result = await reply(request_id, data)
                else:
                    result = await reply(request_id, data, transcript=transcript)
            if generation != self.generation:
                return
            if not result.get("ok"):
                self.last = {"request_id": request_id, "state": "unconfirmed", "physical_playback_verified": False}
                await self.send("tts", state="start")
                await self.send("tts", state="sentence_start", text="IMPO 暂不可用，本次结果未确认。")
                await self.send("tts", state="stop")
                return
            if segmented:
                if result.get("synthesis_deferred") is not True:
                    raise ValueError("final_text_reply_required")
                from .xiaoxin_speech import play_segmented
                async with asyncio.timeout(100):
                    packets_written = await play_segmented(self, generation, result["text"])
            else:
                packets_written = await self.play_reply(generation, result["text"], result["audio_base64"])
            if packets_written is None:
                return
            self.last = {"request_id": request_id, "state": "written_to_socket", "opus_packets": packets_written,
                         "elapsed_ms": round((time.monotonic() - started) * 1000), "physical_playback_verified": False}
            if self.playback_metrics:
                self.last.update(first_audio_ms=round((self.playback_metrics["first_audio_sent_at"] - started) * 1000),
                    opus_encode_ms=self.playback_metrics["opus_encode_ms"], audio_duration_ms=packets_written * 60)
                if segmented:
                    self.last.update({k: self.playback_metrics[k] for k in ("tts_segments", "tts_request_ms", "tts_gap_ms")})
            timing = result.get("metadata", {}).get("timing_ms", {})
            self.last["backend_timing_ms"] = {k: timing[k] for k in ("subscribe", "ack", "agent", "tts")
                if type(timing.get(k)) is int}
        except asyncio.CancelledError:
            self.last = {"request_id": request_id, "state": "cancelled_local_wait", "remote_cancel_confirmed": False}
            raise
        except Exception as error:
            self.last = {"request_id": request_id, "state": "unknown", "error": type(error).__name__,
                         "physical_playback_verified": False}
            if self.playback_metrics and self.playback_metrics.get("opus_packets"):
                self.last.update(partial_audio_written=True, opus_packets=self.playback_metrics["opus_packets"], task_retried=False)
            if generation == self.generation:
                with contextlib.suppress(Exception):
                    await self.send("tts", state="stop")
        finally:
            if generation == self.generation:
                self.phase = "ready"

    async def play_reply(self, generation, text, audio_base64):
        subtitles = pages(text)
        encoded = base64.b64decode(audio_base64, validate=True)
        encoding_started = time.monotonic()
        packets = await asyncio.to_thread(encode_reply, encoded)
        if generation != self.generation:
            return None
        self.phase = "speaking"
        self.playback_metrics = {"opus_encode_ms": round((time.monotonic() - encoding_started) * 1000)}
        await self.send("tts", state="start")
        await self.send("llm", emotion="neutral")
        shown = -1
        next_packet = asyncio.get_running_loop().time()
        for index, packet in enumerate(packets):
            if generation != self.generation:
                return None
            page = min(len(subtitles) - 1, index * len(subtitles) // len(packets))
            if page != shown:
                await self.send("tts", state="sentence_start", text=subtitles[page])
                shown = page
            async with self.send_lock:
                await self.ws.send(packet)
            if index == 0:
                self.playback_metrics["first_audio_sent_at"] = time.monotonic()
            next_packet += .06
            if self.pace:
                await asyncio.sleep(max(0, next_packet - asyncio.get_running_loop().time()))
        await self.send("tts", state="stop")
        return len(packets)

    async def run(self):
        from websockets.exceptions import ConnectionClosed
        try:
            async with asyncio.timeout(10):
                first = await self.ws.recv()
                if not isinstance(first, str):
                    raise ValueError("hello_required")
                await self.control(self.decode_control(first))
            async for message in self.ws:
                if isinstance(message, bytes):
                    self.audio(message)
                else:
                    await self.control(self.decode_control(message))
        except (ValueError, TypeError, KeyError) as error:
            self.last = {"state": "protocol_rejected", "reason": str(error)[:80]}
            await self.ws.close(1008, "invalid_xiaoxin_protocol")
        except ConnectionClosed:
            pass
        finally:
            await self.abort()
            for future in self.mcp_pending.values():
                if not future.done():
                    future.cancel()
            self.mcp_pending.clear()


class Gateway:
    def __init__(self, *, device_id, token, peer_factory=Peer):
        if not isinstance(device_id, str) or not 1 <= len(device_id) <= 80:
            raise ValueError("invalid_device_id")
        if not isinstance(token, str) or len(token) < 32 or not token.isascii() or any(c.isspace() for c in token):
            raise ValueError("use_a_separate_random_device_token")
        self.device_id, self.token = device_id, token
        self.peer_factory = peer_factory
        self.backend, self.peer = None, None
        self.last_closed_peer = None

    def authenticate(self, connection, request):
        headers = request.headers
        try:
            valid = (request.path == "/xiaoxin/v1/" and headers.get("Device-Id") == self.device_id and
                     hmac.compare_digest(headers.get("Authorization", ""), "Bearer " + self.token))
        except (ValueError, TypeError):
            valid = False
        if not valid:
            return connection.respond(401, "unauthorized\n")
        if self.backend is None:
            return connection.respond(503, "impo_not_connected\n")
        if self.peer is not None:
            return connection.respond(409, "device_connection_in_use\n")
        return None

    async def handle(self, websocket):
        # Claim synchronously before the first await to close handshake races.
        if self.peer is not None or self.backend is None:
            await websocket.close(1013, "device_busy_or_impo_offline")
            return
        peer = self.peer = self.peer_factory(websocket, self.backend)
        try:
            await peer.run()
        finally:
            self.last_closed_peer = {"hello_completed": peer.ready, "last_result": peer.last}
            if self.peer is peer:
                self.peer = None

    async def detach(self):
        self.backend = None
        peer = self.peer
        if peer:
            await peer.abort()
            await peer.ws.close(1012, "impo_link_changed")

    def status(self):
        return {"impo_connected": self.backend is not None, "media_connected": self.peer is not None,
                "phase": self.peer.phase if self.peer else "disconnected", "original_cloud_modified": False,
                "physical_playback_verified": False, "last_result": self.peer.last if self.peer else None,
                "last_closed_peer": self.last_closed_peer,
                "routing": self.peer.route_status() if self.peer and hasattr(self.peer, "route_status") else {"mode": "impo", "device_idle": "unknown"}}

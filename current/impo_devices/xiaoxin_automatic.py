"""Single device channel; native protocol relay plus pre-ASR IMPO routing."""
import asyncio
import contextlib
import json
import time
import uuid
from collections import deque

from .xiaoxin_gateway import Peer, PROFILE
from .xiaoxin_duplex import TurnPolicy, IdleEvidence, normalize_impo_name
from .xiaoxin_native import NativeSession, native_headers


class AutomaticPeer(Peer):
    def __init__(self, websocket, backend, *, native_config, device_id,
                 native_factory=NativeSession, pace=True, route_diagnostic=None, state_polling=False):
        super().__init__(websocket, backend, pace=pace)
        self.native_config, self.device_id = native_config, device_id
        self.native_factory = native_factory
        self.policy = TurnPolicy()
        self.idle = IdleEvidence()
        self.idle.connect(self.session_id)
        self.native = self.native_task = None
        self.native_ready = asyncio.Event()
        self.native_error = None
        self.native_turn_active = False
        self.pending_greeting = None
        self.owner = "native"
        self.packet_buffer = []
        self.listen_control = None
        self.pending_detect = None
        self.route = None
        self.native_audio_packets = 0
        self.native_mcp_ids = {}
        self.native_mcp_counter = 0
        self.wake_waiting = self.wake_playing = self.wake_inflight = False
        self.pending_wake = None
        self.input_resumes_at = 0.0
        self.wake_replies = 0
        self.route_history = deque(maxlen=16)
        self.route_diagnostic = route_diagnostic
        self.route_transcript = None
        self.native_started = asyncio.Event()
        self.auto_input_enabled = False
        self.dropped_inflight_audio = 0
        self.state_polling = state_polling
        self.state_task = None
        self.hardware_state = None
        self.hardware_received = 0.0
        self.hardware_error = None
        self.state_poll_after = 0.0
        self.native_reply_started = False
        self.native_sent_at = None
        self.orphan_playback_recovered = False

    def route_status(self):
        hardware = self.hardware_state if time.monotonic() - self.hardware_received <= 5 else None
        return {"mode": "automatic", "owner": self.owner,
                "native_connected": self.native_ready.is_set(),
                "native_error": self.native_error, "device_idle": self.idle.status(),
                "idle_evidence": "firmware_telemetry" if self.idle.report else
                    "partial_device_mcp" if hardware else "not_available",
                "device_application_state": hardware, "hardware_state_error": self.hardware_error,
                "last_route": self.route, "recent_routes": list(self.route_history),
                "wake_reply_pending": self.wake_waiting, "native_wake_replies": self.wake_replies,
                "legacy_exit_replies": self.legacy_exit_replies,
                "dropped_inflight_audio": self.dropped_inflight_audio}

    def expected_exit_reply(self, key):
        if super().expected_exit_reply(key):
            return True
        request = self.native_mcp_ids.get(key)
        return bool(request and request[0] is self.native and len(request) > 2 and request[2] == "self.chat.exit")

    async def read_hardware_state(self):
        while True:
            # The original A02 audio worker refreshes its playback watchdog
            # for ANY text message, including MCP. Polling during a silent
            # stalled TTS would otherwise prevent its timeout from firing.
            if self.phase in {"thinking", "speaking"} or time.monotonic() < self.state_poll_after:
                await asyncio.sleep(.25)
                continue
            try:
                result = await self.read_mcp("tools/call", {"name": "self.get_device_status", "arguments": {}}, timeout=3)
                data = result.get("text", {}).get("impo_state", {})
                if (data.get("version") != 1 or type(data.get("fsm")) is not int
                        or data["fsm"] not in range(8)
                        or any(type(data.get(k)) is not int or data[k] not in (0, 1)
                               for k in ("net_playing", "listening", "stable"))
                        or data.get("local_audio_covered") is not False):
                    raise ValueError("unsupported_device_state_schema")
                self.hardware_state = {**data, "source": "authenticated_device_mcp",
                    "received_at": time.time(), "full_idle_coverage": False}
                self.hardware_received = time.monotonic()
                self.hardware_error = None
                if (data["fsm"] == 7 and data["net_playing"] == 1 and self.phase == "ready"
                        and not self.native_turn_active and not self.orphan_playback_recovered):
                    self.orphan_playback_recovered = True
                    await self.send("tts", state="stop")
                    self.state_poll_after = time.monotonic() + .35
                # Partial application state is deliberately not fed into
                # IdleEvidence: local prompts/recorder remain unobserved.
            except asyncio.CancelledError:
                raise
            except Exception as error:
                self.hardware_error = type(error).__name__
                self.hardware_state = None
            await asyncio.sleep(1)

    def start_native(self):
        if self.native_task is None or self.native_task.done():
            self.native_ready.clear()
            self.native_error = None
            headers = native_headers(self.device_id, self.ws.request.headers)
            self.native = self.native_factory(self.native_config["websocket"]["url"], headers)
            self.native_task = asyncio.create_task(self.read_native(self.native))

    async def read_native(self, native):
        try:
            hello = await native.connect({"type": "hello", "version": 1, "transport": "websocket",
                                          "features": {"mcp": True}, "audio_params": PROFILE})
            if hello.get("audio_params") != PROFILE:
                raise ValueError("native_audio_profile_not_verified")
            self.native_ready.set()
            if self.pending_greeting is not None:
                greeting, self.pending_greeting = self.pending_greeting, None
                await native.send(greeting)
            if self.pending_wake is not None:
                wake, self.pending_wake = self.pending_wake, None
                self.wake_inflight = True
                await native.send(wake)
            frames = native.frames().__aiter__()
            while True:
                try:
                    if self.native_turn_active:
                        async with asyncio.timeout(25):
                            frame = await anext(frames)
                    else:
                        frame = await anext(frames)
                except StopAsyncIteration:
                    break
                if native is not self.native:
                    return
                if isinstance(frame, bytes):
                    if self.owner == "native":
                        self.native_audio_packets += 1
                        async with self.send_lock:
                            await self.ws.send(frame)
                    continue
                message = json.loads(frame)
                if message.get("type") == "tts" and self.wake_inflight:
                    if message.get("state") == "start" and self.wake_waiting:
                        self.wake_playing = True
                        self.owner = "native"
                        self.decoder = None
                        self.packet_buffer.clear()
                        self.speech = self.quiet = 0
                    elif message.get("state") == "stop":
                        self.wake_inflight = False
                        if self.wake_playing:
                            self.wake_waiting = self.wake_playing = False
                            self.wake_replies += 1
                if (self.owner == "impo" and self.phase == "ready" and
                        self.policy.clock() >= self.policy.impo_until):
                    self.owner = "native"
                if message.get("type") == "hello":
                    continue
                if message.get("type") == "mcp":
                    payload = message.get("payload", {})
                    # Native initialization/read-only discovery can proceed
                    # while classifying; an old native action cannot seize an
                    # IMPO-owned turn through the native MCP channel.
                    if payload.get("method") == "tools/call" and self.owner != "native":
                        await native.send({"type": "mcp", "payload": {"jsonrpc": "2.0", "id": payload.get("id"),
                            "error": {"code": -32000, "message": "device_turn_owned_by_other_source"}}})
                        continue
                    if "method" in payload and "id" in payload:
                        self.native_mcp_counter += 1
                        key = self.native_mcp_counter
                        name = payload.get("params", {}).get("name")
                        self.native_mcp_ids[key] = (native, payload["id"], name)
                        message["payload"] = {**payload, "id": key}
                elif self.owner != "native":
                    continue
                if (message.get("type") == "stt" and isinstance(message.get("text"), str)
                        and self.route and self.route["target"] == "native" and self.route_transcript is not None):
                    self.route.update(native_stt_chars=len(message["text"]),
                        native_stt_matches_asr=message["text"].strip() == self.route_transcript.strip())
                    if self.route_history and self.route_history[-1]["generation"] == self.generation:
                        self.route_history[-1].update(self.route)
                    if self.route_diagnostic is not None:
                        self.route_diagnostic({**self.route, "generation": self.generation,
                            "transcript": self.route_transcript, "native_transcript": message["text"], "recorded_at": time.time()})
                if "session_id" in message:
                    message["session_id"] = self.session_id
                if message.get("type") == "tts":
                    if message.get("state") == "start":
                        self.phase = "speaking"
                        self.native_turn_active = True
                        self.native_started.set()
                        self.native_reply_started = True
                        if self.native_sent_at is not None and self.route and self.route["target"] == "native":
                            self.route["native_first_tts_ms"] = round((time.monotonic() - self.native_sent_at) * 1000)
                            if self.route_history and self.route_history[-1]["generation"] == self.generation:
                                self.route_history[-1].update(native_first_tts_ms=self.route["native_first_tts_ms"])
                    elif message.get("state") == "stop":
                        self.phase = "ready"
                        self.native_turn_active = False
                        self.input_resumes_at = time.monotonic() + .05
                        self.state_poll_after = time.monotonic() + .35
                        if self.listen_mode is None:
                            self.listen_mode = "auto"
                        self.auto_input_enabled = self.listen_mode == "auto"
                        self.last = {"state": "native_reply_forwarded", "opus_packets": self.native_audio_packets,
                                     "physical_playback_verified": False}
                        # This is a server stop, never a hardware idle receipt.
                async with self.send_lock:
                    await self.ws.send(json.dumps(message, ensure_ascii=False))
        except asyncio.CancelledError:
            raise
        except Exception as error:
            self.native_error = type(error).__name__
        finally:
            if native is self.native:
                self.native_ready.clear()
                if self.owner == "native" and (self.native_turn_active or self.phase in {"thinking", "speaking"}):
                    with contextlib.suppress(Exception):
                        await self.send("tts", state="stop")
                    self.phase = "ready"
                    self.state_poll_after = time.monotonic() + .35
                    self.last = {"state": "native_channel_closed", "task_retried": False}
                self.native_turn_active = False
                self.native_started.set()  # Release a waiter on a closed stream.
            await native.close()

    async def stop_native(self):
        task, native = self.native_task, self.native
        self.native_task = self.native = None
        self.native_ready.clear()
        self.native_turn_active = False
        self.native_mcp_ids.clear()
        self.wake_waiting = self.wake_playing = self.wake_inflight = False
        self.pending_wake = None
        self.native_sent_at = None
        if task is not None:
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        if native is not None:
            await native.close()

    async def abort(self):
        native_busy = self.native_turn_active or (self.owner == "native" and self.phase == "speaking")
        await super().abort()
        self.owner = None
        self.route_transcript = None
        self.packet_buffer.clear()
        if native_busy:
            if self.native_ready.is_set():
                with contextlib.suppress(Exception):
                    async with asyncio.timeout(1):
                        await self.native.send({"type": "abort", "reason": "wake_word_detected"})
            # Reconnection fences late frames from a native turn which was
            # interrupted; session IDs cannot disambiguate successive TTS.
            await self.stop_native()

    async def control(self, message):
        kind = message.get("type") if isinstance(message, dict) else None
        if kind == "hello":
            await super().control(message)
            self.start_native()
            if self.state_polling:
                self.state_task = asyncio.create_task(self.read_hardware_state())
            return
        if not self.ready:
            raise ValueError("hello_required")
        if kind == "device.state":
            self.idle.update(self.session_id, message.get("payload", {}))
            return
        if kind == "listen" and message.get("state") == "detect":
            wakeword = str(message.get("text", "")).replace("，", "").replace(",", "").replace(" ", "")
            if wakeword == "你好小新":
                # This fixed wake event contains no user business request. Let
                # the original service give its normal wake acknowledgement
                # before routing the subsequent utterance through ASR.
                # Fence the previous business turn before sending a new wake.
                # Otherwise the following listen/start aborts that old turn
                # and accidentally closes the freshly sent wake event too.
                await self.abort()
                self.native_sent_at = None
                self.policy.finish()
                self.wake_waiting = True
                self.owner = "native"
                self.pending_detect = None
                self.pending_wake = dict(message)
                self.start_native()
                if self.native_ready.is_set():
                    wake, self.pending_wake = self.pending_wake, None
                    self.wake_inflight = True
                    await self.native.send(wake)
                return
            self.pending_detect = dict(message)
            return
        if kind == "listen" and message.get("state") == "start":
            self.auto_input_enabled = message.get("mode", "auto") == "auto"
            if self.wake_playing:
                self.listen_control = dict(message)
                self.listen_mode = message.get("mode", "auto")
                return  # Initial listen/start can race the wake TTS/start.
            waiting = self.wake_waiting
            await super().control(message)
            self.listen_control = dict(message)
            if waiting and self.wake_waiting:
                self.owner = "native"
            return
        if kind == "mcp":
            if self.resolve_mcp(message):
                return
            payload = message.get("payload", {})
            record = self.native_mcp_ids.pop(payload.get("id"), None)
            if record and self.native_ready.is_set() and record[0] is self.native:
                message = {**message, "payload": {**payload, "id": record[1]}}
                await self.native.send(message)
            return
        if kind == "cml_message_bridge":
            if self.native_ready.is_set():
                await self.native.send(message)
            else:
                self.pending_greeting = dict(message)
            return
        if kind in {"listen", "abort", "ping", "heartbeat"}:
            if kind == "abort" and self.wake_inflight:
                self.wake_waiting = False
                self.native_turn_active = True
            await super().control(message)
        elif self.native_ready.is_set() and self.owner == "native":
            await self.native.send(message)
        else:
            raise ValueError("native_control_unavailable")

    def audio(self, packet):
        if self.wake_playing:
            return
        if self.listen_mode is None and self.auto_input_enabled and self.phase in {"ready", "listening"}:
            self.listen_mode = "auto"
        if self.decoder is None and self.listen_mode == "auto" and self.phase in {"ready", "listening"}:
            if time.monotonic() < self.input_resumes_at:
                return
            # A02 can resume sending microphone frames after TTS without a
            # second listen/start. Only actual resumed input opens this turn.
            from .xiaoxin_audio import OpusInput
            self.generation += 1
            self.decoder = OpusInput()
            self.packet_buffer.clear()
            self.speech = self.quiet = 0
            self.phase, self.owner = "listening", None
        if self.decoder is None:
            # Recorder/4G frames already in flight may arrive between abort,
            # wake, TTS and the next listen/start. They cannot open a task by
            # themselves, and must not tear down the device connection.
            self.dropped_inflight_audio += 1
            return
        if self.decoder is not None and self.phase == "listening":
            self.packet_buffer.append(packet)
        super().audio(packet)
        if self.decoder is not None and self.listen_mode == "auto" and not self.speech:
            # A02 keeps sending silence while waiting for the user. Bound the
            # pre-roll, not the listening session; otherwise twenty seconds of
            # silence trips the utterance cap and disconnects the device.
            self.decoder.pcm[:] = self.decoder.pcm[-6 * 960 * 2:]
            self.packet_buffer[:] = self.packet_buffer[-6:]
        if self.wake_waiting and not self.wake_playing and self.speech >= 3200:
            # A user who speaks through the acknowledgement has priority.
            self.wake_waiting = False
            self.owner = None

    async def play_reply(self, generation, text, audio_base64):
        result = await super().play_reply(generation, text, audio_base64)
        if result is not None:
            self.input_resumes_at = time.monotonic() + .05
            self.state_poll_after = time.monotonic() + .35
        return result

    def dispatch(self):
        if self.decoder is None:
            return
        if self.listen_mode == "auto" and not self.speech:
            self.decoder = None
            self.packet_buffer.clear()
            self.phase = "ready"
            return
        audio = self.decoder.wav()
        input_info = {"buffer_audio_ms": len(self.decoder.pcm) // 32, "opus_packets": len(self.packet_buffer),
            "above_threshold_ms": self.speech // 16, "ending_silence_ms": self.quiet // 16,
            "dispatch": "silence" if self.listen_mode == "auto" and self.quiet >= 11520 else "device_stop"}
        self.decoder = None
        self.phase = "thinking"
        packets = tuple(self.packet_buffer)
        self.packet_buffer.clear()
        detect, self.pending_detect = self.pending_detect, None
        self.task = asyncio.create_task(self.route_turn(self.generation, audio, packets,
            dict(self.listen_control or {"type": "listen", "state": "start", "mode": self.listen_mode or "auto"}), detect, input_info))

    async def route_turn(self, generation, audio, packets, listen, detect, input_info=None):
        started = time.monotonic()
        try:
            async with asyncio.timeout(30):
                text = await self.backend.transcribe(audio)
            if generation != self.generation:
                return
            decision = self.policy.decide(text)
            self.route = {"target": decision.target, "reason": decision.reason,
                          "transcript_chars": len(text), "asr_ms": round((time.monotonic() - started) * 1000)}
            self.route_transcript = text
            if input_info is not None:
                self.route["input"] = input_info
            self.route_history.append({**self.route, "generation": generation, "recorded_at": time.time()})
            if self.route_diagnostic is not None:
                self.route_diagnostic({**self.route, "generation": generation,
                                       "transcript": text, "recorded_at": time.time()})
            if decision.target == "unavailable":
                raise ValueError("transcription_required")
            if self.wake_inflight:
                await self.stop_native()  # Fence a superseded wake reply.
            self.owner = decision.target
            if self.owner == "device":
                await self.stop_native()
                self.decoder = None
                self.listen_mode = None
                self.auto_input_enabled = False
                await self.send("stt", text=text)
                await self.send("tts", state="stop")
                result = await self.exit_chat()
                if isinstance(result, dict) and result.get("isError") is True:
                    raise ValueError("device_chat_exit_rejected")
                self.phase = "ready"
                self.state_poll_after = time.monotonic() + .35
                self.last = {"state": "device_chat_exit_acknowledged", "task_backends_invoked": False,
                             "hardware_idle_verified": False}
            elif self.owner == "impo":
                if decision.reason == "explicit_impo_invocation":
                    text = normalize_impo_name(text)
                await self.send("stt", text=text)
                await super().respond(generation, audio, transcript=text)
                if generation == self.generation and self.route_history and self.route_history[-1]["generation"] == generation:
                    # Retain bounded, text-free timing evidence even if a later
                    # empty microphone turn overwrites the current result.
                    self.route_history[-1]["result"] = dict(self.last or {})
                if generation == self.generation and (self.last or {}).get("state") == "written_to_socket":
                    # Give the user the full followup window after the reply,
                    # even when agent work and speech took longer than 45s.
                    self.policy.impo_until = self.policy.clock() + self.policy.followup_seconds
            else:
                self.start_native()
                async with asyncio.timeout(16):
                    await self.native_ready.wait()
                if generation != self.generation:
                    return
                self.native_turn_active = True
                self.native_started.clear()
                self.native_reply_started = False
                self.native_sent_at = time.monotonic()
                self.native_audio_packets = 0
                if detect:
                    await self.native.send(detect)
                await self.native.send(listen or {"type": "listen", "state": "start", "mode": "manual"})
                for packet in packets:
                    if generation != self.generation:
                        return
                    await self.native.send(packet)
                await self.native.send({"type": "listen", "state": "stop"})
                # A silent native backend must not leave the microphone and
                # all future requests stuck in 'thinking' indefinitely.
                async with asyncio.timeout(25):
                    await self.native_started.wait()
                if not self.native_reply_started:
                    raise ConnectionError("native_closed_before_reply")
        except asyncio.CancelledError:
            raise
        except Exception as error:
            if self.owner == "native":
                await self.stop_native()
            self.last = {"state": "route_failed", "error": type(error).__name__, "task_retried": False}
            if generation == self.generation:
                self.phase = "ready"
                with contextlib.suppress(Exception):
                    notice = "暂时无法处理这句话，请稍后再试。"
                    result = await self.backend.tts(str(uuid.uuid4()), notice)
                    if result.get("ok"):
                        await self.play_reply(generation, notice, result["audio_base64"])
                    self.phase = "ready"

    async def run(self):
        try:
            await super().run()
        finally:
            if self.state_task is not None:
                self.state_task.cancel()
                await asyncio.gather(self.state_task, return_exceptions=True)
            self.idle.disconnect()
            await self.stop_native()

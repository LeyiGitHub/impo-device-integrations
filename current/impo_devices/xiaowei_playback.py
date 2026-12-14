"""Finite playback commands for the paired box, with explicit standby wakeup.

Wake control only executes identity/status/start/stop on the configured chip. Story
audio remains on Xiaowei WSS. No arbitrary shell, text, URL or file API.
"""
from __future__ import annotations

import asyncio
import re
import subprocess
import time
import uuid

from .core import DeviceError, Journal, validate
from .ls26_usb import LS26USBProvider, Shell
from .xiaowei_tasks import TaskError, compact
from .story import metadata as story_metadata

SOURCE = "xiaowei-playback"
PLAYBACK_COMMANDS = {"story.play", "story.pause", "story.resume", "story.stop", "story.playback_status", "speaker.say", "speaker.stop", "speaker.status"}
STATUS = r"xiaowei connected=\d active=\d uploading=\d aec_available=\d status=-?\d+ rx_overflow=\d+ tx_failures=\d+ rejected_audio=\d+"


def command_specs():
    meanings = {
        "story.play": "Start the currently published story from the beginning, including from standby. Uses the configured authenticated wakeup channel and existing Xiaowei cloud audio. Does not queue or retry; use only when explicitly requested. Cloud TTS start is not proof the person heard it.",
        "story.pause": "Interrupt current Xiaowei narration while preserving the current cloud conversation for questions or story.resume. Requires an active session. Not sample-accurate pause.",
        "story.resume": "Ask Xiaowei to continue the loaded story using the SAME active conversation. Allows natural repetition. Fails if that context was lost; never silently restarts from the beginning.",
        "story.stop": "Stop Xiaowei audio and end this box's active conversation through its verified control channel. Following story.resume will fail after context is closed; use story.play for a new start.",
        "story.playback_status": "Read the box's current authenticated device state and relay/cloud output state, or an operation receipt. Cloud stream completion does not prove physical playback completion. No precise story cursor.",
    }
    specs = {name: {"description": description, "required": {},
                   "optional": ({"operation_id": {"type": "string", "minLength": 1, "maxLength": 128}} if name == "story.playback_status" else {})}
             for name, description in meanings.items()}
    specs["speaker.say"] = {"description": "Speak one unchanged plain-text phrase, up to80 characters, through Xiaowei welcome TTS. Default refuses an active conversation/story without disturbing it. Only set interrupt=true when the user explicitly requests replacing the current conversation; this loses its story resume context. Does not change the published story. Cloud TTS start is not proof of physical playback; never replay unknown outcomes.",
                            "required": {"text": {"type": "string", "minLength": 1, "maxLength": 80}},
                            "optional": {"interrupt": {"type": "boolean", "description": "Explicit permission to replace an active conversation; default false, prior resume context is lost."}}}
    specs["speaker.stop"] = specs["story.stop"]
    specs["speaker.status"] = specs["story.playback_status"]
    return specs


class USBWakeup:
    def __init__(self, config, device_id, *, shell_class=Shell):
        if not isinstance(config, dict) or config.get("wakeup") != "usb_adb":
            raise ValueError("Configure explicit usb_adb playback wakeup")
        self.usb = LS26USBProvider(config, device_id, shell_class=shell_class)

    def run(self, action):
        if action not in {"status", "start", "stop"}:
            raise TaskError("unsupported_wakeup_action")
        end = time.time() + 7
        with self.usb.shell_class(self.usb.adb, self.usb._selector(end), end) as shell:
            if shell.chip_id() != self.usb.chip:
                raise TaskError("playback_device_identity_mismatch")
            def read():
                text = shell._command("xiaowei status", STATUS).group(0)
                return {key: int(value) for key, value in re.findall(r"(\w+)=(-?\d+)", text)}
            before = read()
            changed = False
            # start on an already active device would retire its session.
            needed = not before["active"] if action == "start" else before["active"] or before["connected"]
            if action != "status" and needed:
                match = shell._command("xiaowei " + action, r"xiaowei result=(-?\d+)")
                if int(match.group(1)):
                    raise TaskError("device_control_rejected")
                changed = True
            after = read() if changed else before
            if action == "stop":
                while (after["active"] or after["connected"]) and time.time() < end:
                    time.sleep(.05)
                    after = read()
                if after["active"] or after["connected"]:
                    raise TaskError("device_stop_unconfirmed")
            return {"physical_device_id": self.usb.chip, "physical_online": True,
                    "device_state": after, "control_changed": changed, "observed_at": time.time(),
                    "source": "identified_device_usb", "audible_effect_verified": False}


class PlaybackController:
    def __init__(self, stories, wakeup, journal_path, device_id):
        self.stories, self.wakeup, self.device_id = stories, wakeup, device_id
        self.journal = Journal(journal_path)
        self.session = None
        self.lock = asyncio.Lock()
        self.output = {"state": "disconnected"}
        self.pending = None

    def attach(self, session):
        self.session = session
        self.output = {"state": "connecting"}
        if self.pending and self.pending.get("welcome"):
            self.pending["session"] = session

    def welcome_for(self, session):
        if self.pending and self.pending.get("welcome") and self.pending["session"] is session:
            return self.pending["welcome"]
        return None

    def detach(self, session):
        if self.session is session:
            self.session = None
            self.output = {"state": "disconnected"}

    def observe(self, session, value):
        if self.session is not session:
            return
        kind = value.get("type")
        if kind == "hello":
            self.output = {"state": "connected", "observed_at": time.time()}
        elif kind == "tts":
            self.output = {"state": "cloud_" + str(value.get("state")), "reason": value.get("reason"),
                           "turn_id": value.get("turn_id"), "observed_at": time.time()}
        elif kind in {"goodbye", "error"}:
            self.output = {"state": "disconnected", "observed_at": time.time()}
        pending = self.pending
        if pending and pending["session"] is session:
            if kind == "stt" and value.get("client_input_id") == pending["client_input_id"]:
                pending["turn_id"] = value.get("turn_id")
                pending["input_accepted"] = True
            if kind == "tts" and pending.get("turn_id") == value.get("turn_id") and pending.get("input_accepted"):
                if value.get("state") == "start":
                    pending["cloud_tts_started"] = True
            if kind == "tts" and value.get("state") == "start" and pending.get("welcome"):
                pending["cloud_tts_started"] = True
            if kind == "stt" and (pending.get("welcome") or value.get("client_input_id") != pending["client_input_id"]):
                pending["superseded_by_voice"] = True
            if kind == "tts" and value.get("state") == "stop" and value.get("reason") in {"abort", "barge_in"}:
                pending["cloud_stop_observed"] = True

    def ready(self):
        return self.session is not None and self.session.alive and bool(self.session.session) and not self.session.input_blocked

    async def status(self, operation_id=None):
        device = await asyncio.to_thread(self.wakeup.run, "status")
        loaded = self.session.loaded_story if self.ready() else None
        value = {"relay_connected": self.ready(), "cloud_output": self.output.copy(), "device": device,
                 "loaded_story": story_metadata(loaded) if loaded else None,
                 "resume_context_available": loaded is not None,
                 "precise_playback_tracked": False,
                 "wakeup_transport": device.get("transport", "usb_adb")}
        if operation_id:
            operation = self.journal.get(SOURCE, operation_id)
            if operation is None:
                raise TaskError("playback_operation_not_found")
            value["operation"] = operation
        return value

    async def execute(self, operation_id, name, args, timeout_ms=None):
        if name not in PLAYBACK_COMMANDS or not isinstance(args, dict):
            return {"ok": False, "error": "invalid_playback_command"}
        if name == "speaker.say":
            try:
                if set(args) - {"text", "interrupt"} or type(args.get("interrupt", False)) is not bool:
                    raise DeviceError("invalid_parameters", "invalid interruption policy")
                validate("speaker.say", {"text": args.get("text")})
            except DeviceError:
                return {"ok": False, "error": "invalid_speech_parameters"}
        elif (name not in {"story.playback_status", "speaker.status"} and args or
                name in {"story.playback_status", "speaker.status"} and (set(args) - {"operation_id"} or
                    "operation_id" in args and (not isinstance(args["operation_id"], str) or not 1 <= len(args["operation_id"]) <= 128))):
            return {"ok": False, "error": "invalid_playback_arguments"}
        if timeout_ms is not None and (type(timeout_ms) is not int or timeout_ms <= 0):
            return {"ok": False, "error": "invalid_playback_timeout"}
        if self.lock.locked():
            return {"ok": False, "error": "playback_control_busy"}
        async with self.lock:
            if name in {"story.playback_status", "speaker.status"}:
                try:
                    return {"ok": True, "payload": await self.status(args.get("operation_id"))}
                except (TaskError, DeviceError, OSError, subprocess.SubprocessError) as error:
                    return {"ok": False, "error": getattr(error, "code", str(error) if isinstance(error, TaskError) else "device_status_unavailable")}
            end = time.monotonic() + min(18, max(1, (timeout_ms or 18000) / 1000))
            sent = False
            begun = False
            try:
                fresh, previous = self.journal.begin(SOURCE, str(operation_id), self.device_id, self.device_id,
                                                     name, args, time.time() + end - time.monotonic())
                if not fresh:
                    return {"ok": previous["status"] not in {"unknown", "failed", "expired"}, "payload": previous}
                begun = True
                evidence = {"physical_execution_verified": False, "execution_completed": None,
                            "device_received": None, "execution_started": None,
                            "not_retried": True, "resume_mode": "conversation_context"}
                if name in {"story.stop", "speaker.stop"}:
                    # This is a registered command for this paired source's
                    # own chip, not a fallback to control other Gadgets.
                    sent = True
                    evidence["device"] = await asyncio.to_thread(self.wakeup.run, "stop")
                    evidence["device_session_closed"] = True
                    result = self.journal.finish(SOURCE, str(operation_id), "submitted", evidence)
                    return {"ok": True, "payload": result}
                if name == "speaker.say":
                    # Welcome is direct TTS, not an LLM paraphrase. A fresh
                    # session is required because hello config is immutable.
                    before = await asyncio.to_thread(self.wakeup.run, "status")
                    if not args.get("interrupt", False) and (
                            self.ready() or before["device_state"].get("active") or
                            before["device_state"].get("connected")):
                        raise TaskError("active_conversation_requires_explicit_interrupt")
                    if args.get("interrupt", False):
                        sent = True
                        await asyncio.to_thread(self.wakeup.run, "stop")
                    self.pending = {"session": None, "client_input_id": None, "welcome": args["text"],
                                    "cloud_tts_started": False}
                    sent = True
                    evidence["device"] = await asyncio.to_thread(self.wakeup.run, "start")
                    while time.monotonic() < end and not self.pending["cloud_tts_started"] and not self.pending.get("superseded_by_voice"):
                        await asyncio.sleep(.05)
                    evidence.update(cloud_tts_started=self.pending["cloud_tts_started"],
                                    speech_transport="hello_welcome_tts", prior_conversation_ended=args.get("interrupt", False),
                                    interruption_requested=args.get("interrupt", False))
                    state = "submitted" if self.pending["cloud_tts_started"] and not self.pending.get("superseded_by_voice") else "unknown"
                    result = self.journal.finish(SOURCE, str(operation_id), state, evidence)
                    return {"ok": state == "submitted", "payload": result}
                if name == "story.play":
                    story = await asyncio.to_thread(self.stories.read)
                    if story is None:
                        raise TaskError("no_published_story")
                    # Wake may open the microphone, only for an explicit play.
                    sent = True
                    evidence["device"] = await asyncio.to_thread(self.wakeup.run, "start")
                    while not self.ready() and time.monotonic() < end:
                        await asyncio.sleep(.05)
                    if not self.ready():
                        raise TaskError("wakeup_session_unconfirmed")
                    self.session.loaded_story = story
                    evidence.update(story_id=story["story_id"], story_version=story["version"])
                    text = "请从头开始讲今天 Impo 准备的故事。先调用 impo_story_get 读取发布内容，然后直接自然讲述，不朗读工具字段。"
                else:
                    if not self.ready():
                        raise TaskError("active_story_session_required")
                    if name == "story.resume" and self.session.loaded_story is None:
                        raise TaskError("story_context_unavailable")
                    text = "请根据当前会话，继续刚才已加载的故事，允许简短重述衔接，不要从头重讲或操作其他设备。"
                session = self.session
                client_id = "ic-" + uuid.uuid4().hex
                self.pending = {"session": session, "client_input_id": client_id, "input_accepted": False,
                                "cloud_tts_started": False, "cloud_stop_observed": False}
                if name == "story.pause":
                    wire = {"type": "abort", "session_id": session.session}
                else:
                    if len(session.control_input_ids) >= 1024:
                        raise TaskError("control_history_full")
                    session.control_input_ids.add(client_id)
                    wire = {"type": "input_text", "session_id": session.session, "text": text,
                            "interrupt": True, "client_input_id": client_id}
                if time.monotonic() >= end:
                    raise TaskError("playback_deadline_expired")
                sent = True
                await session.send_control(wire)
                while time.monotonic() < end and self.session is session and session.alive:
                    observed = self.pending["cloud_stop_observed"] if name == "story.pause" else self.pending["cloud_tts_started"]
                    if observed or self.pending.get("superseded_by_voice"):
                        break
                    await asyncio.sleep(.05)
                evidence["cloud_stop_observed"] = self.pending["cloud_stop_observed"]
                if name == "story.pause":
                    evidence["cloud_abort_sent"] = True
                else:
                    evidence.update({k: self.pending[k] for k in ("input_accepted", "cloud_tts_started")})
                evidence["cloud_input_sent"] = name != "story.pause"
                observed = self.pending["cloud_stop_observed"] if name == "story.pause" else self.pending["cloud_tts_started"]
                state = "submitted" if observed and not self.pending.get("superseded_by_voice") else "unknown"
                result = self.journal.finish(SOURCE, str(operation_id), state, evidence)
                return {"ok": state == "submitted", "payload": result}
            except (TaskError, DeviceError, OSError, TimeoutError, subprocess.SubprocessError) as error:
                reason = getattr(error, "code", str(error) if isinstance(error, TaskError) else "playback_transport_unavailable")
                if not begun:
                    return {"ok": False, "error": reason}
                result = self.journal.finish(SOURCE, str(operation_id), "unknown" if sent else "failed",
                                             {"reason": reason, "not_dispatched": not sent, "not_retried": True,
                                              "physical_execution_verified": False})
                return {"ok": False, "payload": result, "error": reason}
            finally:
                self.pending = None


def build_playback_session(base, controller):
    class PlaybackSession(base):
        async def _invoke(self, message):
            if message.get("command") not in PLAYBACK_COMMANDS:
                return await super()._invoke(message)
            invoke_id = message.get("id")
            if not invoke_id:
                return
            async with self._invokes:
                result = await controller.execute(invoke_id, message["command"], message.get("params", {}), message.get("timeout_ms"))
            await self.send({"method": "link.result", "id": invoke_id, **result})
    return PlaybackSession

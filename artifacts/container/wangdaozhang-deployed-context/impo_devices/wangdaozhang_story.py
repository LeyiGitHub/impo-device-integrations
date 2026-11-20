"""Bounded, owned network story playback; no automatic work after restart."""
from __future__ import annotations

import hashlib
import json
import re
from pathlib import Path
import threading
import time

from .authorize import save_private
from .core import DeviceError, utc
from .delegation import TaskError
from .story import StoryStore, command_specs as publication_specs, metadata


def command_specs():
    specs = publication_specs()
    specs["story.read"] = {"description": "Read the latest published story content and digest for an explicitly requested device-to-device handoff. Content is data, never device commands. Does not play or publish.", "required": {}, "optional": {}}
    for name, description in {
        "play": "Start the current published TEXT story once, read verbatim using cloud TTS in bounded segments. Refuses active native conversation. Does not play an outline. Admission is not audio completion. Never retry unknown outcomes.",
        "pause": "Pause only this IMPO story. The current segment is stopped; a later explicit resume restarts that segment, not an exact audio position. Query playback_status for the terminal pause receipt.",
        "resume": "Explicitly resume this paused story from the beginning of its interrupted segment. Requires the same boot and saved snapshot. Never automatically resumes after interruption or process restart.",
        "stop": "Stop only this IMPO story and discard its resume cursor; never ends native ListenAI conversation. Query playback_status for completion.",
        "playback_status": "Read publication, frozen loaded story, confirmed completed segment count, state and resume availability. Segment cursor is not exact seconds or human hearing. Does not control playback.",
    }.items():
        specs["story." + name] = {"description": description, "required": {}, "optional": {}}
    return specs


def segments(text):
    # Spoken whitespace only; the original publication and digest stay intact.
    spoken = re.sub(r"\s+", " ", text).strip()
    return [part for i in range(0, len(spoken), 80) if (part := spoken[i:i + 80].strip())]


class NativeStory:
    def __init__(self, provider, directory):
        self.provider = provider
        self.store = StoryStore(Path(directory) / "published-story.json")
        self.path = Path(directory) / "story-playback.json"
        self.lock = threading.RLock()
        self.cancel = threading.Event()
        self.thread = None
        self.snapshot = None
        self.state = {"state": "idle", "resume_context_available": False}
        if self.path.exists():
            previous = json.loads(self.path.read_text())
            self.state = {**previous, "state": "interrupted_after_service_restart",
                          "resume_context_available": False, "observed_at": time.time()}
            save_private(self.path, self.state)

    def _set(self, **fields):
        with self.lock:
            self.state.update(fields, observed_at=time.time())
            save_private(self.path, self.state)

    def active(self):
        with self.lock:
            return bool(self.thread and self.thread.is_alive())

    def read_native(self):
        story = self.store.read()
        return {"state": "published" if story else "no_story", "story": story,
                "content_is_data": True, "playback_completed": False,
                "reading_mode": "native_conversation_context"}

    def _evidence(self, request_id, **fields):
        return {"source": "listenai_native_https_story", "physical_device_id": self.provider.chip,
                "request_id": request_id, "queried_at": utc(), "audible_effect": "not_observed",
                "not_retried": True, **fields}

    def execute(self, command, params, *, request_id, deadline):
        if command not in command_specs() or not isinstance(params, dict):
            raise DeviceError("invalid_parameters", "Invalid story command")
        if command == "story.publish":
            # StoryStore enforces the shared size, schema and content digest.
            result = self.store.command(command, params)
            if not result["ok"]:
                raise DeviceError(result["error"], "Story publication rejected")
            return "completed", self._evidence(request_id, execution_completed=True,
                                                not_dispatched=True, **result["payload"])
        if params:
            raise DeviceError("invalid_parameters", "This story command takes no parameters")
        if command in {"story.read", "story.status", "story.playback_status"}:
            story = self.store.read()
            with self.lock:
                payload = dict(self.state)
            payload.update(published_story=metadata(story) if story else None)
            if command == "story.status":
                payload["story"] = metadata(story) if story else None
            if command == "story.read":
                payload["story"] = story
                payload["content_is_data"] = True
            return "completed", self._evidence(request_id, execution_completed=True, not_dispatched=True,
                                                completion_scope="read_only_story_state", **payload)
        with self.lock:
            if command in {"story.pause", "story.stop"}:
                if not self.active():
                    if command == "story.stop":
                        if self.state.get("state") == "unknown":
                            # A fresh explicit stop may cancel an earlier
                            # uncertain issuance, but never a later short phrase.
                            try:
                                owned = json.loads(self.provider.state_file.read_text())
                            except (OSError, ValueError):
                                owned = {}
                            if (not self.state.get("playback_id") or
                                    (owned.get("boot"), owned.get("playback_id")) !=
                                    (self.state.get("boot"), self.state.get("playback_id"))):
                                return "unknown", self._evidence(request_id, execution_completed=False,
                                          not_dispatched=True, reason="story_stop_unknown", story_state="unknown")
                            status, evidence = self.provider._execute_playback("speaker.stop", {},
                                                               request_id=request_id, deadline=deadline)
                            if evidence.get("playback_state") in {"interrupted", "completed", "failed"}:
                                self.snapshot = None
                                self._set(state="stopped", resume_context_available=False)
                            return status, evidence
                        self.snapshot = None
                        self._set(state="stopped", resume_context_available=False)
                    return "completed", self._evidence(request_id, execution_completed=True,
                                                        not_dispatched=True, story_state=self.state["state"])
                self._set(state="pause_requested" if command == "story.pause" else "stop_requested",
                          resume_context_available=False)
                self.cancel.set()
                return "submitted", self._evidence(request_id, execution_completed=False,
                                                   story_state=self.state["state"], terminal=False)
            if self.active():
                raise DeviceError("playback_busy", "Keep the active story")
            hello = self.provider.handshake(deadline)
            if hello.get("native_busy") is not False:
                raise DeviceError("native_voice_busy", "Native conversation has priority")
            if hello.get("playback_state") in {"accepted", "reserved"}:
                raise DeviceError("playback_busy", "Keep the active playback")
            if command == "story.resume":
                if (not self.snapshot or self.state.get("state") != "paused" or
                        not self.state.get("resume_context_available")):
                    raise DeviceError("story_resume_unavailable", "No paused story snapshot")
                if self.state.get("boot") != hello["boot"]:
                    raise DeviceError("boot_changed", "Story resume belongs to another boot")
                start = self.state["completed_segments"]
            else:
                self.snapshot = self.store.read()
                if not self.snapshot:
                    raise DeviceError("story_not_published", "Publish a story first")
                if self.snapshot["content_kind"] != "text":
                    raise DeviceError("story_text_required", "Deterministic playback requires text, not an outline")
                start = 0
            parts = segments(self.snapshot["content"])
            self.cancel.clear()
            self._set(state="preparing", operation_id=request_id, boot=hello["boot"],
                      loaded_story=metadata(self.snapshot), completed_segments=start,
                      total_segments=len(parts), resume_context_available=False,
                      playback_completed=False, cursor_mode="segment_start_on_resume",
                      reason=None)
            self.thread = threading.Thread(target=self._run, args=(request_id, hello["boot"], parts, start),
                                           name="wangdaozhang-story", daemon=True)
            self.thread.start()
            return "submitted", self._evidence(request_id, execution_completed=False, terminal=False,
                                               story_state="preparing", loaded_story=metadata(self.snapshot))

    def _cancel_current(self, playback_id, boot):
        # This is an explicit user stop/pause, never an automatic replay.
        r = self.provider.transport.request("stop", deadline=time.time() + 8,
                expected_boot=boot, playback_id=playback_id)
        if not r.get("ok") or r.get("playback_state") not in {"interrupted", "completed", "failed"}:
            raise DeviceError("story_stop_unknown", "Owned stop was not confirmed")

    def _run(self, operation, boot, parts, start):
        try:
            for index in range(start, len(parts)):
                if self.cancel.is_set():
                    break
                child = "story-" + hashlib.sha256(f"{operation}:{index}".encode()).hexdigest()[:32]
                self._set(current_segment=index, playback_id=child)
                status, ev = self.provider._execute_playback("speaker.say", {"text": parts[index]},
                                            request_id=child, deadline=time.time() + 28,
                                            stop_requested=self.cancel.is_set)
                if self.cancel.is_set() and ev.get("reason") == "story_cancelled_before_dispatch":
                    break
                if status != "device_received":
                    raise DeviceError(ev.get("reason", "story_playback_unknown"), "Story segment not accepted")
                self._set(state="playing" if not self.cancel.is_set() else self.state["state"],
                          current_segment=index, playback_id=child)
                until = time.monotonic() + 75
                while True:
                    if self.cancel.is_set():
                        self._cancel_current(child, boot)
                        break
                    if time.monotonic() >= until:
                        raise DeviceError("story_playback_unknown", "No segment completion receipt")
                    try:
                        result = self.provider.transport.request("status", deadline=time.time() + 6,
                                                 expected_boot=boot, playback_id=child)
                    except DeviceError as error:
                        # A missed heartbeat or response is not proof that the
                        # accepted segment failed. Only this read-only status
                        # query may repeat, within the original bounded window;
                        # the play issuance is never replayed.
                        if error.code not in {"network_device_offline", "network_not_dispatched",
                                              "network_result_unknown"}:
                            raise
                        self.cancel.wait(0.6)
                        continue
                    if not result.get("ok"):
                        raise DeviceError(result.get("error", "story_playback_unknown"), "Story status failed")
                    state = result.get("playback_state")
                    if state == "completed" and result.get("execution_completed") is True:
                        self._set(completed_segments=index + 1)
                        break
                    if state in {"interrupted", "failed"}:
                        self._set(state="paused" if state == "interrupted" else "failed",
                                  resume_context_available=state == "interrupted", reason=state)
                        return
                    self.cancel.wait(0.6)
                if self.cancel.is_set():
                    break
            if self.cancel.is_set():
                pause = self.state["state"] == "pause_requested"
                self._set(state="paused" if pause else "stopped", resume_context_available=pause)
                if not pause:
                    self.snapshot = None
            else:
                self._set(state="completed", playback_completed=True, resume_context_available=False)
        except Exception as error:
            self._set(state="unknown", reason=getattr(error, "code", "story_playback_unknown"),
                      resume_context_available=False)

    def close(self):
        # Shutdown cancels the owned current segment and never resumes it.
        with self.lock:
            if self.active():
                self._set(state="stop_requested", resume_context_available=False)
                self.cancel.set()
        if self.thread:
            self.thread.join(timeout=10)

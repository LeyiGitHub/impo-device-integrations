"""Single-TV foreground command channel, called by the authenticated HTTPS adapter."""
import base64
from dataclasses import dataclass
import hashlib
import threading
import time

from .core import DeviceError, Journal, identifier, validate


@dataclass
class Delivery:
    request_id: str
    command: str
    media: bytes
    session: str
    deadline: float
    delivered: bool = False
    started: bool = False
    outcome: str = ""


class TVChannel:
    """One foreground session, one outstanding delivery, durable invoke-id deduplication."""
    def __init__(self, directory, synthesize, device_id):
        self.directory = directory
        self.log = Journal(directory / "tv-invokes.sqlite3")
        self.synthesize = synthesize
        self.device_id = device_id
        self.session = ""
        self.last_seen = 0.0
        self.active = None
        self.condition = threading.Condition()

    def _online(self):
        return bool(self.session) and time.monotonic() - self.last_seen < 12

    def poll(self, session):
        identifier(session, "foreground session")
        with self.condition:
            if self.session != session and self._online():
                raise DeviceError("session_busy", "Another foreground session is active")
            self.session = session
            self.last_seen = time.monotonic()
            task = self.active
            if not task or task.session != session or task.delivered or task.outcome or time.time() >= task.deadline:
                return {}
            task.delivered = True
            return {"id": task.request_id, "command": task.command,
                    "ttl_ms": int((task.deadline - time.time()) * 1000),
                    "media": base64.b64encode(task.media).decode("ascii")}

    def leave(self, session):
        with self.condition:
            if self.session == session:
                self.session = ""
                if self.active and not self.active.outcome:
                    self.active.outcome = "unknown" if self.active.delivered else "offline"
                self.condition.notify_all()

    def receipt(self, session, request_id, state):
        with self.condition:
            task = self.active
            if (not task or task.request_id != request_id or task.session != session or
                    not task.delivered or time.time() > task.deadline):
                raise DeviceError("stale_receipt", "No matching live request")
            terminal = {"failed", "interrupted", "muted"}
            terminal.add("displayed" if task.command == "display.show_image" else "completed")
            if state == "started" and task.command == "speaker.say" and not task.outcome:
                task.started = True
            elif state in terminal and (not task.outcome or state == task.outcome):
                task.outcome = state
            else:
                raise DeviceError("invalid_receipt", "Unexpected playback transition")
            self.condition.notify_all()

    def execute(self, source, target, command, params, request_id, deadline):
        if source != self.device_id or target != source:
            raise DeviceError("forbidden", "Target does not match this TV")
        image = None
        if command == "display.show_image":
            if not isinstance(params, dict) or set(params) != {"jpeg_base64"}:
                raise DeviceError("invalid_parameters", "Supply a JPEG")
            value = params["jpeg_base64"]
            if not isinstance(value, str) or not 1 <= len(value) <= 349528:
                raise DeviceError("invalid_parameters", "JPEG must fit within 256 KiB")
            try:
                image = base64.b64decode(value, validate=True)
            except ValueError:
                raise DeviceError("invalid_parameters", "Invalid base64 JPEG") from None
            if len(image) > 262144 or not image.startswith(b"\xff\xd8\xff") or not image.endswith(b"\xff\xd9"):
                raise DeviceError("invalid_parameters", "Invalid JPEG framing")
            summary = {"sha256": hashlib.sha256(image).hexdigest()}
        elif command in {"device.health", "speaker.say"}:
            validate(command, params)
            summary = params
        else:
            raise DeviceError("unsupported", "TV command is not supported")

        fresh, previous = self.log.begin(source, request_id, target, self.device_id, command, summary, deadline)
        if not fresh:
            return previous

        with self.condition:
            session = self.session
            if not self._online():
                return self.log.finish(source, request_id, "offline", {"foreground": False})
            if command == "device.health":
                return self.log.finish(source, request_id, "completed", {
                    "execution_completed": True, "foreground_heartbeat_age_s": round(time.monotonic()-self.last_seen, 2),
                    "busy": self.active is not None})
            if self.active:
                return self.log.finish(source, request_id, "failed", {"reason": "busy"})
            # Reserve the slot during synthesis without making an empty task available to poll.
            task = Delivery(request_id, command, b"", session, deadline, outcome="preparing")
            self.active = task
        try:
            media = image if image is not None else self.synthesize(params["text"], self.directory, deadline)
            with self.condition:
                if self.session != session or not self._online():
                    state = "offline"
                else:
                    task.media = media
                    task.outcome = ""
                    while not task.outcome and time.time() < deadline:
                        self.condition.wait(max(0, deadline - time.time()))
                    if task.outcome in {"completed", "displayed"}:
                        state = "completed"
                    elif task.outcome in {"muted", "failed", "interrupted"}:
                        state = "failed"
                    else:
                        state = task.outcome or ("unknown" if task.delivered else "expired")
                return self.log.finish(source, request_id, state, {
                    "dispatched": task.delivered, "started_reported": task.started,
                    "execution_completed": state == "completed", "device_receipt": task.outcome or None})
        except Exception:
            return self.log.finish(source, request_id, "unknown" if task.delivered else "failed",
                                   {"reason": "media_or_delivery_failure", "dispatched": task.delivered})
        finally:
            with self.condition:
                self.active = None

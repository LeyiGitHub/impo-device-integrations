"""Paired story controls, using Reachy's existing native voice owner only."""
import asyncio
import json
import time
import urllib.error
import urllib.request

from impo_devices.core import DeviceError, Journal

COMMANDS = {"story.play", "story.pause", "story.resume", "story.stop", "story.playback_status"}


def command_specs():
    meanings = {
        "story.play": "Start the published story from the beginning through existing LifeLike voice. Explicit play may wake voice, raise the head and start microphone capture. Default refuses an active conversation; interrupt=true only for explicit replacement. Does not publish or overwrite a story. Submitted is not physical playback completion.",
        "story.pause": "Cancel current story output while preserving the native conversation for questions and context continuation. Not a precise playback cursor; do not retry unknown outcomes.",
        "story.resume": "Continue the story loaded in the SAME active native conversation; allows a short recap. If context was lost, fail without restarting or switching to the latest publication.",
        "story.stop": "End this device's active story conversation and return native voice to standby. Not a mechanical emergency stop. Loses story resume context; a later play is a new start.",
        "story.playback_status": "Read native loaded story, context availability and story-control support; optional operation_id reads the original receipt. Not precise progress or proof a human heard the story.",
    }
    return {name: {"description": description, "required": {},
                  "optional": ({"interrupt": {"type": "boolean", "description": "Explicitly allow replacing the active conversation; default false."}} if name == "story.play" else
                               {"operation_id": {"type": "string", "minLength": 1, "maxLength": 128}} if name == "story.playback_status" else {}),
                  "timeout_ms": 10000 if name == "story.playback_status" else 65000}
            for name, description in meanings.items()}


class StoryController:
    def __init__(self, path, *, request=None):
        self.journal = Journal(path)
        self.request = request or self._request

    @staticmethod
    def _request(body=None):
        req = urllib.request.Request("http://127.0.0.1:8042/api/story",
            data=json.dumps(body).encode() if body is not None else None,
            headers={"X-Reachy-Local": "1", "Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=58 if body is not None else 5) as response:
            return json.load(response)

    def execute(self, operation_id, name, args):
        if name not in COMMANDS or not isinstance(args, dict):
            return {"ok": False, "error": "invalid_story_control"}
        spec = command_specs()[name]
        if (set(args) - set(spec["optional"]) or
                "interrupt" in args and type(args["interrupt"]) is not bool or
                "operation_id" in args and (not isinstance(args["operation_id"], str) or not 1 <= len(args["operation_id"]) <= 128)):
            return {"ok": False, "error": "invalid_story_control"}
        source = "reachy-story"
        if name == "story.playback_status":
            try:
                result = self.request()
                if "operation_id" in args:
                    result["operation"] = self.journal.get(source, args["operation_id"])
                    if result["operation"] is None:
                        return {"ok": False, "error": "story_operation_not_found"}
                return {"ok": True, "payload": result}
            except (OSError, ValueError):
                return {"ok": False, "error": "native_story_status_unavailable"}
        try:
            fresh, previous = self.journal.begin(source, operation_id, "reachy", "reachy",
                                                 name, args, time.time() + 60)
            if not fresh:
                return {"ok": previous["status"] not in {"dispatching", "unknown", "failed", "expired"}, "payload": previous}
        except (DeviceError, OSError) as error:
            return {"ok": False, "error": getattr(error, "code", "story_journal_unavailable")}
        try:
            native = self.request({"action": name.split(".")[1], "operation_id": operation_id, **args})
            state = "failed" if native.get("state") == "failed" else "submitted" if native.get("state") in {"submitted", "stopped"} else "unknown"
            evidence = {"native": native, "physical_execution_verified": False, "not_retried": True}
        except (OSError, ValueError, TimeoutError):
            state, evidence = "unknown", {"reason": "native_story_outcome_unknown", "not_retried": True,
                                           "physical_execution_verified": False}
        return {"ok": state == "submitted", "payload": self.journal.finish(source, operation_id, state, evidence)}


def build_story_session(base, controller):
    class StorySession(base):
        async def _invoke(self, message):
            if message.get("command") not in COMMANDS:
                return await super()._invoke(message)
            operation = message.get("id")
            if not isinstance(operation, str) or not 1 <= len(operation) <= 128:
                return
            # Native controller serializes play; stop never queues behind it.
            result = await asyncio.to_thread(controller.execute, operation, message["command"], message.get("params", {}))
            await self.send({"method": "link.result", "id": operation, **result})
    return StorySession

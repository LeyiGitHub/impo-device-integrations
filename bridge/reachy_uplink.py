"""Local LifeLike task port on Reachy's original Impo connection.

The trusted LifeLike client must keep one Unix connection per control session.
Only that client may bind server-frozen final ASR context; never use model
arguments as context. LifeLike's optional native tools provide the server-bound
contract; ordinary voice/audio remains independent of this port.
"""
from __future__ import annotations

import asyncio
import hashlib
import json
import os
from pathlib import Path
import socket
import stat
import struct
import time

from impo_devices.authorize import save_private
from impo_devices.delegation import BRIDGE_VERSION, TaskError, TaskManager, TaskStore, validate_request
from impo_devices.delegation_link import TaskChannelWorker
from impo_devices.story import StoryStore

CONTRACT = "lifelike-impo-delegation/v1"
MAX_LINE = 16000


def account_directory(directory, vm_id):
    account_ref = "vm-" + hashlib.sha256(str(vm_id).encode()).hexdigest()[:32]
    state = Path(directory) / "uplink" / account_ref
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    return account_ref, state


def identifier(value):
    if not isinstance(value, str) or not 1 <= len(value) <= 160 or any(ord(c) < 33 for c in value):
        raise TaskError("invalid_voice_identity")
    return value


class VoiceScope:
    def __init__(self, manager, node_id, control_session, *, clock=time.time):
        self.manager, self.node_id = manager, node_id
        self.session, self.clock = identifier(control_session), clock
        self.sequence, self.fingerprint, self.turn = -1, None, None

    def accept(self, context):
        fields = {"contract", "control_session_id", "turn_id", "turn_sequence", "request", "deadline_unix_ms"}
        if not isinstance(context, dict) or set(context) != fields or context["contract"] != CONTRACT:
            raise TaskError("trusted_voice_context_required")
        if context["control_session_id"] != self.session:
            raise TaskError("voice_session_mismatch")
        sequence, deadline = context["turn_sequence"], context["deadline_unix_ms"]
        if type(sequence) is not int or sequence < 1 or type(deadline) is not int:
            raise TaskError("invalid_voice_context")
        remaining = deadline / 1000 - self.clock()
        if not 0 < remaining <= 120:
            raise TaskError("voice_deadline_expired")
        turn = identifier(context["turn_id"])
        request = validate_request(context["request"])
        fingerprint = hashlib.sha256((turn + "\0" + request).encode()).hexdigest()
        if sequence < self.sequence:
            raise TaskError("stale_voice_turn")
        if sequence == self.sequence and fingerprint != self.fingerprint:
            raise TaskError("voice_turn_changed")
        if sequence > self.sequence:
            self.manager.cancel(self.node_id, self.session)
            self.sequence, self.fingerprint, self.turn = sequence, fingerprint, turn
        return turn, request

    async def call(self, name, arguments, context, *, wait_seconds=9):
        turn, request = self.accept(context)
        if name == "impo_delegate" and arguments == {}:
            value = self.manager.start(self.node_id, self.session, turn, request,
                                       deadline=context["deadline_unix_ms"] / 1000)
        elif name == "impo_task_result" and isinstance(arguments, dict) and set(arguments) == {"task_id"}:
            task_id = arguments["task_id"]
            if not isinstance(task_id, str) or not 1 <= len(task_id) <= 40:
                raise TaskError("invalid_task_id")
            value = self.manager.query(task_id, self.node_id, self.session, turn)
        else:
            raise TaskError("invalid_task_tool_arguments")
        sequence = self.sequence
        job = self.manager.jobs.get(value["task_id"])
        if job is not None:
            await asyncio.wait({job}, timeout=min(wait_seconds, max(0, context["deadline_unix_ms"] / 1000 - self.clock())))
        if sequence != self.sequence:
            raise TaskError("stale_voice_turn")
        if self.clock() * 1000 >= context["deadline_unix_ms"]:
            self.close()
            raise TaskError("voice_deadline_expired")
        return self.manager.query(value["task_id"], self.node_id, self.session, turn)

    def close(self):
        if self.turn is not None:
            self.manager.cancel(self.node_id, self.session, turn=self.turn)


class TaskPort:
    """Private Linux same-UID IPC; no TCP listener or general execution."""
    def __init__(self, path, manager, node_id, *, on_binding=None, stories=None):
        self.path, self.manager, self.node_id = Path(path), manager, node_id
        self.owner = None
        self.connections = set()
        self.server = None
        self.on_binding = on_binding
        self.voice_enabled = False
        self.stories = stories

    async def start(self):
        if self.path.exists() or self.path.is_symlink():
            info = self.path.lstat()
            if not stat.S_ISSOCK(info.st_mode) or info.st_uid != os.getuid():
                raise TaskError("unsafe_task_socket")
            # Never unlink a live peer, including an earlier copy of ourselves.
            probe = socket.socket(socket.AF_UNIX)
            probe.settimeout(.25)
            try:
                probe.connect(str(self.path))
            except ConnectionRefusedError:
                self.path.unlink()
            else:
                raise TaskError("task_socket_in_use")
            finally:
                probe.close()
        self.server = await asyncio.start_unix_server(self.client, str(self.path), limit=MAX_LINE)
        self.path.chmod(0o600)

    async def client(self, reader, writer):
        task = asyncio.current_task()
        self.connections.add(task)
        scope, jobs = None, set()
        async def reply(packet):
            nonlocal scope
            request_id = packet.get("id")
            if not isinstance(request_id, str) or not 1 <= len(request_id) <= 80:
                raise TaskError("invalid_ipc_id")
            try:
                method = packet.get("method")
                if method == "status" and set(packet) == {"id", "method"}:
                    value = {"bridge_core_version": BRIDGE_VERSION, "chat_subscribed": self.manager.runner is not None,
                             "voice_context_contract": CONTRACT, "native_voice_enabled": self.voice_enabled,
                             "voice_client_bound": self.owner is not None}
                elif method == "bind" and set(packet) == {"id", "method", "control_session_id"}:
                    if scope is not None or self.owner is not None:
                        raise TaskError("voice_session_already_bound")
                    scope = VoiceScope(self.manager, self.node_id, packet["control_session_id"])
                    self.owner = writer
                    self.voice_enabled = True
                    if self.on_binding:
                        self.on_binding()
                    value = {"bound": True, "contract": CONTRACT}
                elif method == "call" and set(packet) == {"id", "method", "tool", "arguments", "context"} and scope is not None:
                    value = await scope.call(packet["tool"], packet["arguments"], packet["context"])
                elif method == "story_get" and set(packet) == {"id", "method"} and scope is not None and self.stories:
                    story = self.stories.read()
                    value = {"state": "published" if story else "no_story", "story": story,
                             "playback_tracked": False, "resume_mode": "conversation_context"}
                else:
                    raise TaskError("trusted_voice_session_required")
                result = {"id": request_id, "result": value}
            except TaskError as error:
                result = {"id": request_id, "error": str(error)}
            writer.write(json.dumps(result, ensure_ascii=False, allow_nan=False).encode() + b"\n")
            await writer.drain()
        try:
            peer = writer.get_extra_info("socket").getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12)
            if struct.unpack("3i", peer)[1] != os.getuid() or len(self.connections) > 4:
                return
            while raw := await reader.readline():
                packet = json.loads(raw)
                if not isinstance(packet, dict) or len(jobs) >= 8:
                    raise TaskError("invalid_or_busy_ipc")
                job = asyncio.create_task(reply(packet))
                jobs.add(job)
                def done(future):
                    jobs.discard(future)
                    if not future.cancelled() and future.exception() is not None:
                        writer.close()
                job.add_done_callback(done)
        except (OSError, ValueError, asyncio.LimitOverrunError):
            pass
        finally:
            for job in jobs:
                job.cancel()
            await asyncio.gather(*jobs, return_exceptions=True)
            if scope is not None:
                scope.close()
            if self.owner is writer:
                self.owner = None
                if self.on_binding:
                    self.on_binding()
            writer.close()
            self.connections.discard(task)
            try:
                await writer.wait_closed()
            except OSError:
                pass

    async def close(self):
        if self.server:
            self.server.close()
        tasks = list(self.connections)
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        if self.server:
            await self.server.wait_closed()
            self.path.unlink(missing_ok=True)


class ReachyTaskWorker(TaskChannelWorker):
    def __init__(self, session, *, vm_id, node_id, directory):
        # VM scope comes from authenticated SDK discovery, never a tool argument.
        self.directory = Path(directory)
        account_ref, state = account_directory(directory, vm_id)
        self.store = TaskStore(state / "tasks.sqlite3", task_prefix="rb-")
        manager = TaskManager(self.store, retain_cancelled_results=True)
        self.port = TaskPort(self.directory / "task.sock", manager, node_id,
                             on_binding=lambda: self.record(manager.runner is not None),
                             stories=StoryStore(state / "published-story.json"))
        self.closed = False
        super().__init__(session, manager, account_ref=account_ref, node_id=node_id,
                         session_id="reachy-impo-tasks-v1", state_path=state / "chat.json",
                         source_kind="reachy_lifelike", on_ready=self.record)

    def record(self, ready):
        save_private(self.directory / "uplink-status.json", {"bridge_core_version": BRIDGE_VERSION,
                     "chat_subscribed": ready, "native_voice_enabled": self.port.voice_enabled,
                     "voice_client_bound": self.port.owner is not None,
                     "voice_context_contract": CONTRACT, "observed_at": time.time()})

    async def run(self, stop):
        self.record(False)
        await self.port.start()
        await super().run(stop)

    async def close(self):
        if self.closed:
            return
        self.closed = True
        try:
            await self.port.close()
        finally:
            try:
                await super().close()
            finally:
                self.store.db.close()

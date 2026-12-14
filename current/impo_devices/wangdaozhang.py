"""Finite playback over an optional native firmware extension.

The factory 3.0.2 build does NOT implement this protocol. This provider must
pass the real extension handshake before it can advertise any new capability.
Audio files are synthesized locally and fetched by the box, never played by
the Mac. The existing official device conversation socket stays untouched.
"""
from __future__ import annotations

import base64
from contextlib import contextmanager
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import tempfile
import threading
import time
import uuid
import wave

from .authorize import save_private
from .core import DeviceError, identifier, utc, validate
from .ls26_usb import LS26USBProvider, Shell
from .runtime import process_lock
from .speech_text import text_facts

VERSION = "0.3.6"
PROTOCOL = 1


def private_ipv4(value):
    try:
        ip = ipaddress.IPv4Address(value)
    except (ValueError, TypeError):
        raise DeviceError("invalid_config", "Use the inspected private IPv4 address") from None
    if not ip.is_private or ip.is_unspecified or ip.is_multicast or ip.is_loopback:
        raise DeviceError("invalid_config", "Use a non-loopback private IPv4 address")
    return str(ip)


class NativeShell(Shell):
    """Keep bounded tool delivery metadata, never transcripts or credentials."""
    event_path = None

    def _until(self, predicate):
        try:
            return super()._until(predicate)
        finally:
            if self.event_path is not None:
                from .ls26_usb import ANSI
                events = []
                for line in ANSI.sub("", self.buffer).splitlines():
                    event = None
                    if "MCP message received:" in line or "MCP call response received:" in line:
                        try:
                            value = json.loads(line[line.index("{"):])
                            result = value.get("result", {})
                            name = value.get("params", {}).get("name") or result.get("name")
                            call = value.get("id")
                            if name in {"impo_delegate", "impo_task_result"} and isinstance(call, str) and re.fullmatch(r"[A-Za-z0-9_.:-]{1,96}", call):
                                event = {"event": "native_call" if "MCP message received:" in line else "native_response",
                                         "call_id": call, "tool": name}
                                if "isError" in result:
                                    event["isError"] = result["isError"] is True
                                try:
                                    state = json.loads(result["content"][0]["text"]).get("state")
                                    if state in {"pending", "submitting", "reply_received", "unknown", "cancelled", "error"}:
                                        event["state"] = state
                                except (ValueError, KeyError, IndexError, TypeError):
                                    pass
                        except (ValueError, TypeError, AttributeError):
                            pass
                    elif "MCP async response sent successfully to cloud" in line:
                        event = {"event": "native_async_sent"}
                    elif "mcp_call_resp_send_sync," in line and "failed" in line:
                        event = {"event": "native_async_send_failed"}
                    if event:
                        event["observed_at"] = time.time()
                        events.append(event)
                if events:
                    try:
                        old = json.loads(self.event_path.read_text()) if self.event_path.exists() else []
                        save_private(self.event_path, (old + events)[-100:])
                    except (OSError, ValueError, TypeError):
                        pass  # Diagnostics never change an operation's outcome.


class NativeTransport:
    def __init__(self, config, chip, directory, *, shell_class=NativeShell):
        self.usb = LS26USBProvider(config, chip, shell_class=shell_class)
        self.chip, self.directory, self.shell_class = chip, Path(directory), shell_class
        self.lock = threading.RLock()
        self.session, self.lease = None, None
        (self.directory / "native-usb").mkdir(mode=0o700, exist_ok=True)

    def _open(self, deadline):
        if self.session is not None and self.session.process.poll() is None:
            self.session.deadline = deadline
            return self.session
        self._close()
        selector = self.usb._selector(deadline)
        lease = process_lock(self.directory / "native-usb")
        lease.__enter__()
        self.lease = lease
        try:
            self.session = self.shell_class(self.usb.adb, selector, deadline)
            if isinstance(self.session, NativeShell):
                self.session.event_path = self.directory / "native-wire-events.json"
            self.session.__enter__()
            return self.session
        except BaseException:
            self._close()
            raise

    def _close(self):
        try:
            if self.session is not None:
                self.session.__exit__(None, None, None)
        finally:
            self.session = None
            if self.lease is not None:
                self.lease.__exit__(None, None, None)
                self.lease = None

    def close(self):
        with self.lock:
            self._close()

    def _exchange(self, shell, request, deadline):
        raw = json.dumps(request, ensure_ascii=False, separators=(",", ":")).encode()
        encoded = base64.b64encode(raw)
        if len(encoded) > 1900:
            raise DeviceError("invalid_parameters", "Native request exceeds its firmware limit")
        if time.time() >= deadline:
            raise DeviceError("expired", "Native request deadline expired before dispatch")
        shell.deadline = deadline
        shell.buffer = ""
        shell.process.stdin.write(b"impo " + encoded + b"\r")
        shell.process.stdin.flush()
        found = []

        def matching(text):
            for line in re.findall(r"IMPO_NATIVE (\{[^\r\n]+\})", text):
                try:
                    value = json.loads(line)
                except ValueError:
                    continue
                if isinstance(value, dict) and value.get("id") == request["id"]:
                    found.append(value)
                    return True
            if "Command not Found" in text:
                raise DeviceError("native_extension_missing", "The firmware has no native IMPO extension")
            if "Command is too long" in text:
                raise DeviceError("native_command_too_long", "Firmware console rejected this RPC length; request not replayed")
            return False

        shell._until(matching)
        value = found[-1]
        if (value.get("chip") != self.chip or type(value.get("protocol")) is not int
                or value["protocol"] != PROTOCOL or not isinstance(value.get("boot"), str)
                or value.get("extension") != "wangdaozhang-native/0.2.3"
                or not re.fullmatch("[0-9a-f]{32}", value["boot"])):
            raise DeviceError("identity_conflict", "Native response identity or protocol mismatch")
        if "boot" in request and value["boot"] != request["boot"]:
            raise DeviceError("boot_changed", "Native device rebooted during the operation")
        return value

    def request(self, op, *, deadline, request_id=None, expected_boot=None, **fields):
        identifier(request_id or "read", "native request id")
        if request_id is not None and len(request_id) > 96:
            raise DeviceError("invalid_parameters", "Native request id exceeds the firmware limit")
        with self.lock:
            try:
                shell = self._open(deadline)
                shell.observations = []
                # hello obtains sys_chip_id_get() in the native firmware and
                # _exchange validates that exact chip before any operation.
                # Do not precede every RPC with a second legacy shell command:
                # asynchronous console redraw can corrupt its visible echo.
                hello = self._exchange(shell, {"id": uuid.uuid4().hex, "op": "hello"}, deadline)
                if hello.get("ok") is not True:
                    raise DeviceError("native_extension_missing", "The real native handshake did not pass")
                if hello.get("command_encoded_max") != 1900:
                    raise DeviceError("native_capacity_mismatch", "Firmware does not advertise the inspected command capacity")
                if expected_boot is not None and hello["boot"] != expected_boot:
                    raise DeviceError("boot_changed", "Saved playback belongs to a different boot")
                if op == "hello":
                    return hello
                return self._exchange(shell, {"id": request_id or uuid.uuid4().hex,
                                             "op": op, "boot": hello["boot"], **fields}, deadline)
            except BaseException:
                self._close()
                raise

    def execute_usb(self, command, params, *, request_id, deadline):
        # Polling, playback and health/volume must never open simultaneous shells.
        class Borrowed:
            def __init__(self, shell): self.shell = shell
            def __enter__(self): return self.shell
            def __exit__(self, *args): pass
        with self.lock:
            previous = self.usb.shell_class
            try:
                shell = self._open(deadline)
                shell.observations = []
                self.usb.shell_class = lambda *_: Borrowed(shell)
                result = self.usb.execute(command, params, request_id=request_id, deadline=deadline)
                if result[1].get("reason", "").startswith(("usb_", "adb_")):
                    self._close()
                return result
            except BaseException:
                self._close()
                raise
            finally:
                self.usb.shell_class = previous


class AudioServer:
    """Only short, expiring in-memory WAVs for this one inspected device IP."""
    def __init__(self, host, port, device_ip, recorder=None):
        self.host, self.device_ip = private_ipv4(host), private_ipv4(device_ip)
        if type(port) is not int or not 1024 <= port <= 65535:
            raise DeviceError("invalid_config", "Use an unprivileged media port")
        self.port, self.assets, self.lock = port, {}, threading.Lock()
        self.server = None
        self.recorder = recorder

    @property
    def origin(self):
        return f"http://{self.host}:{self.port}"

    def start(self):
        if self.server is not None:
            return
        owner = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_HEAD(self):
                self.serve(head_only=True)

            def do_GET(self):
                self.serve(head_only=False)

            def serve(self, head_only):
                with owner.lock:
                    asset = owner.assets.get(self.path)
                    if owner.recorder:
                        byte_range = self.headers.get("Range", "")
                        try:
                            owner.recorder({"observed_at": time.time(), "method": self.command,
                                            "expected_peer": self.client_address[0] == owner.device_ip,
                                            "live_asset": bool(asset and time.time() < asset["expires"]),
                                            "range": byte_range if re.fullmatch(r"bytes=[0-9]{0,12}-[0-9]{0,12}", byte_range) else "none_or_invalid"})
                        except OSError:
                            pass
                    if (self.client_address[0] != owner.device_ip or not asset
                            or time.time() >= asset["expires"]):
                        self.send_error(404)
                        return
                    data = asset["bytes"]
                    asset["fetch_observed"] = True
                start, end, status = 0, len(data)-1, 200
                value = self.headers.get("Range")
                if value:
                    match = re.fullmatch(r"bytes=([0-9]+)-([0-9]*)", value)
                    if not match:
                        self.send_error(416); return
                    start, end = int(match[1]), int(match[2]) if match[2] else end
                    if not 0 <= start < len(data) or end < start:
                        self.send_error(416); return
                    # RFC byte ranges may request beyond EOF; the server sends
                    # the remaining bytes, which embedded readers commonly do.
                    end = min(end, len(data)-1)
                    status = 206
                self.send_response(status)
                self.send_header("Content-Type", "audio/wav")
                self.send_header("Content-Length", str(end-start+1))
                self.send_header("Connection", "close")
                self.send_header("Cache-Control", "no-store")
                self.send_header("Accept-Ranges", "bytes")
                if status == 206:
                    self.send_header("Content-Range", f"bytes {start}-{end}/{len(data)}")
                self.end_headers()
                if head_only:
                    return
                try:
                    self.wfile.write(data[start:end+1])
                except (BrokenPipeError, ConnectionResetError):
                    pass

            def log_message(self, *_args):
                pass  # Never log bearer paths or spoken text.

        self.server = ThreadingHTTPServer((self.host, self.port), Handler)
        self.server.daemon_threads = True
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def add(self, data):
        self.start()
        path = "/" + secrets.token_hex(32) + ".wav"
        with self.lock:
            self.assets = {k: v for k, v in self.assets.items() if v["expires"] > time.time()}
            if len(self.assets) >= 8:
                raise DeviceError("playback_busy", "Too many unexpired media leases")
            self.assets[path] = {"bytes": data, "expires": time.time()+90, "fetch_observed": False}
        return self.origin + path

    def close(self):
        if self.server:
            self.server.shutdown()
            self.server.server_close()
            self.server = None
        with self.lock:
            self.assets.clear()


def synthesize(text, directory, deadline):
    text_facts(text)
    for exe in ("/usr/bin/say", "/usr/bin/afconvert"):
        if not os.access(exe, os.X_OK):
            raise DeviceError("synthesis_not_configured", "Local macOS speech synthesis is unavailable")
    with tempfile.TemporaryDirectory(dir=directory, prefix="speech-") as td:
        td = Path(td)
        source, aiff, wav = td/"input.txt", td/"speech.aiff", td/"speech.wav"
        source.write_text(text); source.chmod(0o600)
        for args in (["/usr/bin/say", "-v", "Tingting", "-f", str(source), "-o", str(aiff)],
                     ["/usr/bin/afconvert", "-f", "WAVE", "-d", "LEI16@16000", "-c", "1", str(aiff), str(wav)]):
            remaining = deadline-time.time()
            if remaining <= 0:
                raise DeviceError("expired", "Speech preparation exceeded the request deadline")
            r = subprocess.run(args, capture_output=True, timeout=min(12, remaining))
            if r.returncode:
                raise DeviceError("synthesis_not_configured", "Local synthesis did not produce audio")
        data = wav.read_bytes()
    with wave.open(io.BytesIO(data)) as audio:
        if (audio.getnchannels(), audio.getsampwidth(), audio.getframerate()) != (1, 2, 16000):
            raise DeviceError("invalid_result", "Unexpected synthesized audio format")
        if not 0 < audio.getnframes() <= 16000*60 or len(data) > 2_000_000:
            raise DeviceError("invalid_result", "Speech exceeds the bounded playback duration")
        frames = audio.readframes(audio.getnframes())
    # afconvert adds alignment/metadata chunks. Use a plain PCM WAV header for
    # the embedded decoder; the synthesized PCM samples remain unchanged.
    output = io.BytesIO()
    with wave.open(output, "wb") as audio:
        audio.setparams((1, 2, 16000, 0, "NONE", "not compressed"))
        audio.writeframes(frames)
    return output.getvalue()


class NativeProvider:
    from .wangdaozhang_story import command_specs as _story_specs
    commands = {"device.health", "speaker.set_volume", "speaker.say", "speaker.stop", "speaker.playback_status"} | set(_story_specs())

    def __init__(self, config, chip, directory, *, transport=None, audio=None, synthesizer=synthesize):
        self.directory, self.chip = Path(directory), chip
        if transport is None:
            from .wangdaozhang_network import NetworkTransport, cloud_synthesize
            if config.get("transport") != "https_outbound":
                raise DeviceError("invalid_config", "This service requires the device-initiated HTTPS transport")
            transport = NetworkTransport(config, chip, directory)
            synthesizer = cloud_synthesize
        self.transport = transport
        self.audio = audio or transport
        self.synthesizer = synthesizer
        self.state_file = self.directory / "native-playback.json"
        from .wangdaozhang_story import NativeStory
        self.story = NativeStory(self, self.directory)

    def handshake(self, deadline):
        hello = self.transport.request("hello", deadline=deadline)
        if hello.get("media_origin") != self.audio.origin:
            raise DeviceError("invalid_config", "Firmware and companion media origins must match")
        return hello

    def execute(self, command, params, *, request_id, deadline):
        if command.startswith("story."):
            return self.story.execute(command, params, request_id=request_id, deadline=deadline)
        if command == "speaker.say" and self.story.active():
            raise DeviceError("playback_busy", "Keep the active story")
        if command == "speaker.stop" and self.story.active():
            return self.story.execute("story.stop", params, request_id=request_id, deadline=deadline)
        return self._execute_playback(command, params, request_id=request_id, deadline=deadline)

    def _execute_playback(self, command, params, *, request_id, deadline, stop_requested=None):
        if command == "speaker.playback_status":
            if params:
                raise DeviceError("invalid_parameters", "Playback status takes no parameters")
        else:
            validate(command, params)
        evidence = {"source": "listenai_native_https", "physical_device_id": self.chip,
                    "request_id": request_id, "queried_at": utc(), "device_received": None,
                    "execution_started": None, "execution_completed": None, "not_retried": True,
                    "audible_effect": "not_observed"}
        dispatched = False
        try:
            if command in {"device.health", "speaker.set_volume"}:
                dispatched = command == "speaker.set_volume"
                return self.transport.execute_control(command, params, request_id=request_id, deadline=deadline)
            hello = self.handshake(deadline)
            if command == "speaker.say":
                if hello.get("native_busy") is not False:
                    raise DeviceError("native_voice_busy", "The original conversation has priority")
                if hello.get("playback_state") in {"accepted", "reserved"}:
                    raise DeviceError("playback_busy", "Keep the current owned playback and receipt")
                data = self.synthesizer(params["text"], self.directory, deadline)
                if stop_requested is not None and stop_requested():
                    raise DeviceError("story_cancelled_before_dispatch", "Story was stopped during synthesis")
                url = self.audio.add(data)
                # Write durable intent before the first native playback request.
                save_private(self.state_file, {"boot": hello["boot"], "playback_id": request_id,
                                               "state": "issuance_unknown", **text_facts(params["text"])})
                dispatched = True
                r = self.transport.request("play", request_id=request_id, expected_boot=hello["boot"],
                                           deadline=deadline, url=url)
            else:
                if command not in {"speaker.stop", "speaker.playback_status"}:
                    raise DeviceError("unsupported", "No native playback implementation for that command")
                if not self.state_file.exists():
                    return "completed", dict(evidence, execution_completed=True, playback_state="not_owned", not_dispatched=True,
                                             completion_scope="read_only_playback_state")
                old = json.loads(self.state_file.read_text())
                dispatched = command == "speaker.stop"
                r = self.transport.request("stop" if dispatched else "status", request_id=request_id,
                                           expected_boot=old["boot"], deadline=deadline,
                                           playback_id=old["playback_id"])
            if r.get("ok") is not True:
                reason = r.get("error", "invalid_response")
                return "failed", dict(evidence, not_dispatched=True, reason=reason)
            observed = {k: r[k] for k in ("boot", "playback_id", "playback_state") if k in r}
            save_private(self.state_file, dict(observed, observed_at=time.time()))
            evidence.update(observed, device_received=True, not_dispatched=False,
                            playback_completed=r.get("execution_completed") is True)
            if command == "speaker.playback_status":
                return "completed", dict(evidence, execution_completed=True,
                                         completion_scope="read_only_playback_state")
            return "device_received", dict(evidence, completion_scope="owned_playback_request_accepted")
        except Exception as error:
            return ("unknown" if dispatched else "failed"), dict(
                evidence, not_dispatched=not dispatched,
                reason=getattr(error, "code", "native_transport_failure"), failure_type=type(error).__name__)

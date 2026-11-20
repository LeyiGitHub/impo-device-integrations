"""Finite local USB control for the physically identified LS26.

Use a single interactive ADB shell per operation, with graceful ETX shutdown.
Only identity/version/volume reads and one bounded volume setter exist here.
No caller-controlled shell text, reboot, binding, firmware or arbitrary KV API.
"""
from __future__ import annotations

import contextlib
import os
from pathlib import Path
import plistlib
import re
import selectors
import subprocess
import time

from .core import DeviceError, utc, validate

ANSI = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")
PROMPT = "ListenAI:/$"


class Shell:
    def __init__(self, adb, selector, deadline):
        self.adb, self.selector, self.deadline = adb, selector, deadline
        self.process = None
        self.reader = None
        self.buffer = ""
        self.observations = []

    def __enter__(self):
        self.process = subprocess.Popen([self.adb, *self.selector, "shell"], stdin=subprocess.PIPE,
                                        stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.reader = selectors.DefaultSelector()
        self.reader.register(self.process.stdout, selectors.EVENT_READ)
        try:
            # Stock firmware may attach to a quiet console without replaying
            # its prompt. A blank line requests one without executing a command.
            self.process.stdin.write(b"\r")
            self.process.stdin.flush()
            self._until(lambda text: PROMPT in text)
        except BaseException:
            self.__exit__(None, None, None)
            raise
        return self

    def _until(self, predicate):
        while time.time() < self.deadline:
            if self.reader.select(min(.1, max(0, self.deadline-time.time()))):
                chunk = os.read(self.process.stdout.fileno(), 4096)
                if not chunk:
                    raise DeviceError("usb_disconnected", "USB shell closed before confirmation")
                self.buffer = (self.buffer + chunk.decode(errors="replace"))[-65536:]
                cleaned = ANSI.sub("", self.buffer)
                if predicate(cleaned):
                    return cleaned
            elif self.process.poll() is not None:
                raise DeviceError("usb_disconnected", "USB shell exited before confirmation")
        raise DeviceError("usb_timeout", "USB confirmation deadline expired; command not retried")

    def _command(self, command, response_pattern):
        if time.time() >= self.deadline:
            raise DeviceError("expired", "USB operation deadline expired")
        self.buffer = ""
        self.process.stdin.write((command+"\r").encode())
        self.process.stdin.flush()
        # Ignore logs predating this command's echo, including old success lines.
        def confirmed(text):
            return command in text and re.search(response_pattern, text.split(command, 1)[1])
        text = self._until(confirmed).split(command, 1)[1]
        match = re.search(response_pattern, text)
        # Preserve only fixed-command matched responses, never ambient logs or
        # unrestricted shell output that might contain unrelated credentials.
        self.observations.append({"command": command, "response": match.group(0).strip()})
        return match

    def chip_id(self):
        return self._command("device get_device_id", r"Chip ID:\s*([a-fA-F0-9]{16})\b").group(1).lower()

    def version(self):
        return self._command("version", r"(?:\r?\n)([0-9]+\.[0-9]+\.[0-9]+[^\r\n]*)[\r\n]").group(1).strip()

    def volume(self):
        match = self._command("kv get int user.volume", r"flash get user\.volume(?::([0-9]{1,3}) success| failed)")
        if match.group(1) is None:
            raise DeviceError("volume_unknown", "Stored volume is absent; do not assume a default")
        value = int(match.group(1))
        if not 0 <= value <= 100:
            raise DeviceError("invalid_result", "Device returned invalid volume")
        return value

    def set_volume(self, volume):
        # The only write that can enter this transport, with validated integer.
        if isinstance(volume, bool) or not isinstance(volume, int) or not 10 <= volume <= 100:
            raise DeviceError("invalid_parameters", "USB volume must be an integer 10 through 100")
        result = self._command("kv set int user.volume "+str(volume),
                               r"set volume success:\s*([0-9]{1,3})\b")
        return int(result.group(1))

    def __exit__(self, *unused):
        if self.process is not None:
            if self.process.poll() is None:
                with contextlib.suppress(OSError):
                    self.process.stdin.write(b"\x03")
                    self.process.stdin.flush()
                try:
                    self.process.communicate(timeout=2)
                except subprocess.TimeoutExpired:
                    self.process.terminate()
                    try:
                        self.process.communicate(timeout=1)
                    except subprocess.TimeoutExpired:
                        self.process.kill()
                        self.process.communicate()
            if self.reader:
                self.reader.close()
            self.process.stdin.close()
            self.process.stdout.close()


class LS26USBProvider:
    commands = {"device.health", "speaker.set_volume"}

    def __init__(self, config, physical_device_id, *, shell_class=Shell, expected_volume=None):
        self.adb = config.get("adb_path", "/Users/wyg/Library/Android/sdk/platform-tools/adb")
        if not isinstance(self.adb, str) or not Path(self.adb).is_absolute() or not os.access(self.adb, os.X_OK):
            raise DeviceError("invalid_config", "Configure an installed absolute macOS ADB executable")
        self.serial = config.get("usb_serial", "")
        self.chip = physical_device_id.lower() if isinstance(physical_device_id, str) else ""
        if not re.fullmatch(r"[a-f0-9]{16}", self.chip) or self.serial.lower() != self.chip:
            raise DeviceError("identity_conflict", "USB serial must match the physically inspected 16-hex chip ID")
        # Some stock builds advertise a factory USB serial instead of the chip
        # ID. This is only a transport locator: every operation still reads and
        # verifies the physical chip before reading state or writing volume.
        transport = config.get("adb_serial", self.serial)
        if not isinstance(transport, str) or not re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", transport):
            raise DeviceError("invalid_config", "ADB serial must be an explicitly inspected bounded identifier")
        self.serial = transport
        self.shell_class = shell_class
        if expected_volume is not None and (isinstance(expected_volume, bool) or not isinstance(expected_volume, int) or not 0 <= expected_volume <= 100):
            raise DeviceError("invalid_config", "Expected volume must be an integer 0 through 100")
        self.expected_volume = expected_volume

    def _selector(self, deadline):
        if time.time() >= deadline:
            raise DeviceError("expired", "USB operation deadline expired")
        result = subprocess.run([self.adb, "devices", "-l"], capture_output=True, timeout=min(5, max(.01, deadline-time.time())))
        if result.returncode:
            raise DeviceError("adb_transport_error", "ADB host service failed; physical online status is unknown")
        # Never log raw ADB output. Exact stable serial is required, not first online device.
        matches = [fields for line in result.stdout.decode(errors="replace").splitlines()
                   if len(fields := line.split()) >= 2 and fields[0] == self.serial]
        if len(matches) > 1:
            raise DeviceError("adb_target_ambiguous", "Configured ADB serial matches multiple transports")
        if matches:
            if matches[0][1] != "device":
                raise DeviceError("adb_transport_offline", "Configured ADB transport is not ready")
            return ["-s", self.serial]
        raise DeviceError("adb_target_not_found", "Configured ADB target is not available; USB enumeration is separate")

    def _usb_presence(self, deadline):
        """OS enumeration is separate evidence from a responsive firmware shell."""
        try:
            result = subprocess.run(["/usr/sbin/ioreg", "-r", "-c", "IOUSBHostDevice", "-l", "-a"],
                                    capture_output=True, timeout=min(2, max(.01, deadline-time.time())))
            if result.returncode:
                return None
            if not result.stdout.strip():
                return False  # ioreg emits no plist when there are no matches
            tree = plistlib.loads(result.stdout)
            def matches(value):
                if isinstance(value, dict):
                    if (str(value.get("USB Serial Number", "")).casefold() == self.serial.casefold()
                            and value.get("idVendor") == 0x0483 and value.get("idProduct") == 0x0adb):
                        return True
                    return any(matches(v) for v in value.values())
                if isinstance(value, list):
                    return any(matches(v) for v in value)
                return False
            return matches(tree) if result.returncode == 0 else None
        except (OSError, ValueError, subprocess.SubprocessError):
            return None

    def execute(self, command, params, *, request_id, deadline):
        validate(command, params)
        if command not in self.commands:
            raise DeviceError("unsupported", "This USB adapter supports only health and volume")
        if command == "speaker.set_volume" and params["volume"] < 10:
            raise DeviceError("invalid_parameters", "Verified minimum volume is 10")
        evidence = {"source": "ls26_local_usb_adb", "physical_device_id": self.chip,
                    "request_id": request_id, "queried_at": utc(), "device_received": None,
                    "execution_started": None, "execution_completed": None, "not_retried": True,
                    "usb_enumerated": self._usb_presence(deadline), "adb_transport_ready": False}
        dispatched = False
        try:
            selector = self._selector(deadline)
            evidence["adb_transport_ready"] = True
            with self.shell_class(self.adb, selector, deadline) as shell:
                if shell.chip_id() != self.chip:
                    raise DeviceError("identity_conflict", "Shell identity does not match configured physical device")
                version = shell.version()
                before = shell.volume()
                evidence.update(physical_online=True, firmware_version=version, previous_volume=before,
                                volume_source="device_persistent_kv", hardware_gain_observed=False,
                                usb_observations=getattr(shell, "observations", []))
                if command == "device.health":
                    return "completed", dict(evidence, execution_completed=True, completion_scope="read_only_usb_query", volume=before)
                if self.expected_volume is not None and before != self.expected_volume:
                    return "failed", dict(evidence, not_dispatched=True, reason="volume_precondition_changed",
                                          expected_volume=self.expected_volume)
                if time.time() >= deadline:
                    return "expired", dict(evidence, not_dispatched=True)
                dispatched = True
                reported = shell.set_volume(params["volume"])
                readback = shell.volume()
                if reported != params["volume"] or readback != reported:
                    return "unknown", dict(evidence, reason="volume_readback_mismatch", reported_volume=reported, stored_volume=readback)
                return "device_received", dict(evidence, device_received=True, reported_volume=reported,
                                               stored_volume=readback, completion_scope="service_volume_ack_and_kv_readback",
                                               audible_effect="not_observed", acknowledged_at=utc())
        except (DeviceError, OSError, subprocess.SubprocessError) as error:
            return "unknown" if dispatched else "failed", dict(evidence, not_dispatched=not dispatched,
                         reason=getattr(error, "code", "usb_transport_failure"), failure_type=type(error).__name__)

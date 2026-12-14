"""USB protocol simulations; physical inspection is recorded separately."""
from pathlib import Path
import subprocess
import tempfile
import time
import unittest
from unittest.mock import patch

from impo_devices.core import Controller, DeviceError, Journal, Registry
from impo_devices.ls26_usb import LS26USBProvider, Shell

CHIP = "f17c0a1a033ed4ad"
SERIAL = CHIP.upper()


class FakeShell:
    chip = CHIP
    value = 40
    calls = []
    fail_after_write = False

    def __init__(self, *args):
        pass

    def __enter__(self):
        return self

    def __exit__(self, *args):
        pass

    def chip_id(self):
        return self.chip

    def version(self):
        return "2.5.1-"

    def volume(self):
        return self.value

    def set_volume(self, volume):
        self.calls.append(volume)
        if self.fail_after_write:
            raise DeviceError("usb_timeout", "test only")
        self.value = volume
        return volume


class USBTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.cfg = {"adb_path": "/usr/bin/true", "usb_serial": SERIAL}
        self.provider = LS26USBProvider(self.cfg, CHIP, shell_class=FakeShell)
        FakeShell.chip, FakeShell.value, FakeShell.calls, FakeShell.fail_after_write = CHIP, 40, [], False
        self.mock = patch.object(self.provider, "_selector", return_value=["-s", SERIAL])
        self.mock.start()
        self.addCleanup(self.mock.stop)
        self.presence = patch.object(self.provider, "_usb_presence", return_value=None)
        self.presence.start()
        self.addCleanup(self.presence.stop)

    def call(self, command="device.health", params=None):
        return self.provider.execute(command, params or {}, request_id="test-1", deadline=time.time()+5)

    def test_query_confirms_physical_identity_without_cloud_claims(self):
        state, evidence = self.call()
        self.assertEqual(state, "completed")
        self.assertEqual(evidence["volume"], 40)
        self.assertEqual(evidence["completion_scope"], "read_only_usb_query")
        self.assertNotIn("cloud_online", evidence)
        self.assertFalse(FakeShell.calls)

    def test_wrong_chip_and_invalid_parameters_cannot_write(self):
        FakeShell.chip = "a"*16
        self.assertEqual(self.call("speaker.set_volume", {"volume": 30})[0], "failed")
        for params in [{"volume": True}, {"volume": 9}, {"volume": 101}, {"volume": 30, "shell": "reboot"}]:
            with self.assertRaises(DeviceError):
                self.call("speaker.set_volume", params)
        self.assertFalse(FakeShell.calls)

    def test_volume_ack_and_readback_are_not_audible_completion(self):
        state, evidence = self.call("speaker.set_volume", {"volume": 30})
        self.assertEqual(state, "device_received")
        self.assertEqual(evidence["previous_volume"], 40)
        self.assertEqual(evidence["stored_volume"], 30)
        self.assertIsNone(evidence["execution_completed"])
        self.assertEqual(evidence["audible_effect"], "not_observed")
        self.assertEqual(FakeShell.calls, [30])

    def test_changed_prewrite_volume_rejects_prepared_operation(self):
        self.provider.expected_volume = 80
        state, evidence = self.call("speaker.set_volume", {"volume": 75})
        self.assertEqual(state, "failed")
        self.assertTrue(evidence["not_dispatched"])
        self.assertEqual(evidence["reason"], "volume_precondition_changed")
        self.assertFalse(FakeShell.calls)

    def test_unknown_effect_is_not_retried_after_journal_restart(self):
        FakeShell.fail_after_write = True
        d = {"id": "usb", "owner_ref": "local", "physical_device_id": CHIP, "enabled": True,
             "commands": ["device.health", "speaker.set_volume"]}
        p = Path(self.tmp.name)/"ops.sqlite3"
        for _ in range(2):
            controller = Controller(Registry([d]), Journal(p), {"usb": self.provider})
            result = controller.execute("usb", "usb", "speaker.set_volume", {"volume": 30}, "test-1", time.time()+5)
            self.assertEqual(result["status"], "unknown")
        self.assertEqual(FakeShell.calls, [30])

    def test_no_shell_stop_reboot_or_credential_commands(self):
        for cmd in ["system.run", "speaker.say", "speaker.stop", "device.reboot"]:
            with self.assertRaises(DeviceError):
                self.call(cmd)
        with self.assertRaises(DeviceError):
            LS26USBProvider(dict(self.cfg, usb_serial="OTHER"), CHIP)

    def test_transport_selection_never_picks_another_online_device(self):
        self.mock.stop()
        rows = "List of devices attached\nOTHER device transport_id:1\n"+SERIAL+" offline transport_id:2\n"
        with patch("impo_devices.ls26_usb.subprocess.run", return_value=subprocess.CompletedProcess([], 0, rows.encode(), b"")):
            with self.assertRaises(DeviceError) as caught:
                self.provider._selector(time.time()+5)
            self.assertEqual(caught.exception.code, "adb_transport_offline")
        with patch("impo_devices.ls26_usb.subprocess.run", return_value=subprocess.CompletedProcess([], 1, b"", b"private host error")):
            with self.assertRaises(DeviceError) as caught:
                self.provider._selector(time.time()+5)
            self.assertEqual(caught.exception.code, "adb_transport_error")

    def test_os_usb_absence_is_separate_from_failed_enumeration(self):
        self.presence.stop()
        for code, output, expected in [(0, b"", False), (0, b"invalid", None), (1, b"", None)]:
            with patch("impo_devices.ls26_usb.subprocess.run", return_value=subprocess.CompletedProcess([], code, output, b"")):
                self.assertIs(self.provider._usb_presence(time.time()+5), expected)

    def test_factory_transport_serial_still_requires_matching_chip_before_write(self):
        factory = "FFBBCCDDEE001124"
        provider = LS26USBProvider(dict(self.cfg, adb_serial=factory), CHIP, shell_class=FakeShell)
        rows = ("List of devices attached\n" + factory + " device transport_id:21\n").encode()
        with patch("impo_devices.ls26_usb.subprocess.run", return_value=subprocess.CompletedProcess([], 0, rows, b"")):
            self.assertEqual(provider._selector(time.time()+5), ["-s", factory])
            FakeShell.chip = "a" * 16
            state, evidence = provider.execute("speaker.set_volume", {"volume": 30},
                                               request_id="factory-mismatch", deadline=time.time()+5)
        self.assertEqual(state, "failed")
        self.assertEqual(evidence["reason"], "identity_conflict")
        self.assertTrue(evidence["not_dispatched"])
        self.assertFalse(FakeShell.calls)

    def test_duplicate_factory_serial_is_rejected_before_opening_shell(self):
        factory = "FFBBCCDDEE001124"
        provider = LS26USBProvider(dict(self.cfg, adb_serial=factory), CHIP, shell_class=FakeShell)
        rows = ("List of devices attached\n" + factory + " device transport_id:21\n" +
                factory + " device transport_id:22\n").encode()
        with patch("impo_devices.ls26_usb.subprocess.run", return_value=subprocess.CompletedProcess([], 0, rows, b"")):
            with self.assertRaises(DeviceError) as caught:
                provider._selector(time.time()+5)
        self.assertEqual(caught.exception.code, "adb_target_ambiguous")
        self.assertFalse(FakeShell.calls)

    def test_interactive_pipe_reads_only_after_echo_and_closes_gracefully(self):
        adb = Path(self.tmp.name)/"fake-adb"
        adb.write_text('''#!/usr/bin/env python3
import sys
print("set volume success: 99\\nListenAI:/$ ",flush=True)
buf=b""
while True:
 c=sys.stdin.buffer.read(1)
 if not c or c==b"\\x03": break
 if c!=b"\\r": buf+=c;continue
 cmd=buf.decode();buf=b""
 print(cmd,flush=True)
 if cmd=="device get_device_id":print("Chip ID: f17c0a1a033ed4ad",flush=True)
 elif cmd=="version":print("2.5.1-",flush=True)
 elif cmd=="kv get int user.volume":print("flash get user.volume:40 success",flush=True)
 elif cmd=="kv set int user.volume 30":print("set volume success: 30",flush=True)
 print("ListenAI:/$ ",flush=True)
''')
        adb.chmod(0o700)
        with Shell(str(adb), ["-s", SERIAL], time.time()+5) as shell:
            self.assertEqual(shell.chip_id(), CHIP)
            self.assertEqual(shell.version(), "2.5.1-")
            self.assertEqual(shell.volume(), 40)
            self.assertEqual(shell.set_volume(30), 30)
            self.assertEqual(shell.observations[-1], {"command": "kv set int user.volume 30", "response": "set volume success: 30"})
        self.assertEqual(shell.process.returncode, 0)

    def test_quiet_stock_console_is_prompted_with_a_blank_line(self):
        adb = Path(self.tmp.name) / "quiet-adb"
        adb.write_text('''#!/usr/bin/env python3
import sys
while True:
 c=sys.stdin.buffer.read(1)
 if not c or c==b"\\x03":break
 if c==b"\\r":print("ListenAI:/$ ",flush=True)
''')
        adb.chmod(0o700)
        with Shell(str(adb), ["-s", SERIAL], time.time()+3) as shell:
            self.assertIn("ListenAI:/$", shell.buffer)
        self.assertEqual(shell.process.returncode, 0)


if __name__ == "__main__":
    unittest.main()
